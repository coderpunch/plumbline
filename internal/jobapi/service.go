package jobapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/ingest"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Upload kinds: the label kind of plumbline_ingest_total (Spec 10.4.4).
const (
	KindStats     = "stats"
	KindLog       = "log"
	KindReport    = "report"
	KindRepoCache = "repo-cache"
)

// Initial values of Spec 7.5 and Spec 7.1. The three Default caps are the
// initial values of limits.uploads.logMaxBytes, reportMaxBytes and
// depot.state.maxBytes (Spec 9.2); the configuration gives the caps that
// the service uses (LimitsFrom).
const (
	StatsMaxBytes         = 64 << 10 // fixed
	DefaultLogMaxBytes    = 128 << 20
	DefaultReportMaxBytes = 16 << 20
	DefaultCacheMaxBytes  = 32 << 20
	UploadReadDeadline    = 300 * time.Second
	ResponseWriteDeadline = 30 * time.Second
)

// Limits are the caps of the uploads (Spec 7.5, Spec 9.2).
type Limits struct {
	LogMaxBytes    int64 // limits.uploads.logMaxBytes
	ReportMaxBytes int64 // limits.uploads.reportMaxBytes
	CacheMaxBytes  int64 // depot.state.maxBytes
	// DiskWarnThreshold is limits.diskUsage.warnThresholdPercent; 0 turns
	// the warning off (U-52).
	DiskWarnThreshold int
	// DiskFilters is limits.diskUsage.filter: globs, or a regular expression
	// for an entry that starts with ^ (Spec 5.3.5).
	DiskFilters []string
}

// LimitsFrom reads the limits of the configuration (Spec 9.2).
func LimitsFrom(c *config.Config) Limits {
	return Limits{
		LogMaxBytes:       c.Limits.Uploads.LogMaxBytes.Bytes(),
		ReportMaxBytes:    c.Limits.Uploads.ReportMaxBytes.Bytes(),
		CacheMaxBytes:     c.Depot.State.MaxBytes.Bytes(),
		DiskWarnThreshold: c.Limits.DiskUsage.WarnThresholdPercent,
		DiskFilters:       c.Limits.DiskUsage.Filter,
	}
}

// check refuses a cap that is not positive. The wrapper and the API apply
// the same caps (Spec 7.5, Spec 5.2): the job gets the configured values
// (Spec 5.3), so the service never replaces one (M2 review round 5). The
// load refuses a cap of 0 bytes (Spec 9.2); this check guards a caller
// that does not use LimitsFrom.
func (l Limits) check() error {
	for _, c := range []struct {
		key string
		v   int64
	}{
		{"limits.uploads.logMaxBytes", l.LogMaxBytes},
		{"limits.uploads.reportMaxBytes", l.ReportMaxBytes},
		{"depot.state.maxBytes", l.CacheMaxBytes},
	} {
		if c.v <= 0 {
			return fmt.Errorf("jobapi: %s is %d bytes; the cap must be 1 byte or more", c.key, c.v)
		}
	}
	return nil
}

// maxStoredCacheBytes bounds the decoded size of a stored repository cache
// at the restore. A stored copy is at most depot.state.maxBytes of the
// upload time; the bound allows a later, lower limit.
const maxStoredCacheBytes = 1 << 30

// Service implements JobAPI on PostgreSQL. It runs as the role
// plumbline_api (Spec 3.2.12).
type Service struct {
	pool      *pgxpool.Pool
	artifacts *logstore.Artifacts
	tasks     queue.Tasks
	limits    Limits
	filters   []diskFilter
	metrics   *metrics.API // optional
	log       *slog.Logger
	zenc      *zstd.Encoder
	zdec      *zstd.Decoder

	mu      sync.Mutex
	running map[uploadKey]struct{} // the uploads of this process that run

	uploadMem     *semaphore.Weighted // the upload memory budget (reserveMemory)
	uploadMemSize int64

	logWriteTimeout time.Duration // logWriteBound
}

var _ JobAPI = (*Service)(nil)

// Options are the dependencies of the Service.
type Options struct {
	Pool      *pgxpool.Pool
	Artifacts *logstore.Artifacts
	Tasks     queue.Tasks // inserts the ingest task in the upload transaction
	Limits    Limits
	Metrics   *metrics.API // nil: no metrics
	Log       *slog.Logger
	// UploadMemoryBytes is the upload memory budget of the process
	// (reserveMemory); 0 gives DefaultUploadMemoryBytes.
	UploadMemoryBytes int64
	// LogWriteTimeout is the bound of the store write of an empty debug
	// log (logWriteBound); 0 gives DefaultLogWriteTimeout.
	LogWriteTimeout time.Duration
}

// DefaultUploadMemoryBytes is the upload memory budget of one process: the
// sum of the upload bodies that it holds in memory at one time.
//
// Design choice: the spec gives no bound on the uploads that one replica
// holds at the same time. The chart limit of plumbline-api is 1 GiB; half
// of it is for the upload bodies, the rest for the REST API, the api task
// workers (an ingest decodes a report of up to 16 MiB) and the Go heap.
const DefaultUploadMemoryBytes = 512 << 20

// DefaultLogWriteTimeout is the bound of the store write of an empty debug
// log; logWriteBound adds the time of the body at logWriteMinRate (Spec 7.5
// "Upload rules": 30 s plus 1 s for each MiB, then 500).
//
// Spec 10.1.2 row "The s3 log store is down" limits the
// effect of an S3 outage to the log uploads ("Log uploads get 5xx"). An S3
// endpoint that accepts the connection and never answers would otherwise
// hold each log upload until the wrapper gives up (the upload deadline of
// 300 s, Spec 7.1). The bound of a debug log at limits.uploads.logMaxBytes
// (128 MiB) is 158 s, so the API answers 5xx before that deadline and the
// wrapper retries (Spec 5.11).
const DefaultLogWriteTimeout = 30 * time.Second

// logWriteMinRate is the lowest write rate of the store that logWriteBound
// allows: 1 MiB/s.
const logWriteMinRate = 1 << 20

// spoolReadMemory is the upload memory that the write of a debug log uses
// besides its spool: the zstd decoders of the two reads of the spool
// (window spoolWindow each, Spec 3.5.4 two passes) and the buffers of the
// store client.
//
// Design choice: 4 x spoolWindow; the spec gives no figure.
const spoolReadMemory = 4 * spoolWindow

// NewService returns the job API service.
func NewService(o Options) (*Service, error) {
	if o.Pool == nil || o.Artifacts == nil || o.Tasks == nil {
		return nil, errors.New("jobapi: the service needs a pool, the artifacts and the task queue")
	}
	if err := o.Limits.check(); err != nil {
		return nil, err
	}
	filters, err := compileFilters(o.Limits.DiskFilters)
	if err != nil {
		return nil, err
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, err
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxStoredCacheBytes))
	if err != nil {
		return nil, err
	}
	if o.UploadMemoryBytes <= 0 {
		o.UploadMemoryBytes = DefaultUploadMemoryBytes
	}
	if o.LogWriteTimeout <= 0 {
		o.LogWriteTimeout = DefaultLogWriteTimeout
	}
	return &Service{pool: o.Pool, artifacts: o.Artifacts, tasks: o.Tasks, limits: o.Limits, filters: filters,
		metrics: o.Metrics, log: o.Log, zenc: enc, zdec: dec, running: map[uploadKey]struct{}{},
		uploadMem: semaphore.NewWeighted(o.UploadMemoryBytes), uploadMemSize: o.UploadMemoryBytes,
		logWriteTimeout: o.LogWriteTimeout}, nil
}

// logWriteBound is the time limit of the store write of a debug log of
// size raw bytes: LogWriteTimeout plus the time of the body at
// logWriteMinRate (DefaultLogWriteTimeout).
func (s *Service) logWriteBound(size int64) time.Duration {
	return s.logWriteTimeout + time.Duration(max(size, 0))*time.Second/logWriteMinRate
}

// reserveMemory reserves n bytes of the upload memory budget before the
// body read of an upload. n is the worst case of the kind: logMaxBytes for
// the debug log (the spool, Spec 7.5), reportMaxBytes for the report, and
// two times the cache limit for the repository cache (the body and its
// compressed copy). A restore of the repository cache (GetRepoCache)
// reserves its stored and decoded size from the same budget. The call
// waits while the budget is used, in the order of the calls, until ctx
// ends (the upload deadline of Spec 7.1). A
// reservation above the budget is cut to the budget: that upload then
// runs alone. release ends the reservation.
//
// Design choice: the upload waits and gets no new answer of the job API
// (Spec 7.5 has no 503); the reservation is the worst case, taken in one
// step, so two waiting uploads never hold parts of the budget each.
func (s *Service) reserveMemory(ctx context.Context, n int64) (release func(), err error) {
	r, err := s.reserve(ctx, n)
	if err != nil {
		return nil, err
	}
	return r.release, nil
}

// reserve is reserveMemory with a reservation that can shrink.
func (s *Service) reserve(ctx context.Context, n int64) (*reservation, error) {
	n = min(max(n, 1), s.uploadMemSize)
	if err := s.uploadMem.Acquire(ctx, n); err != nil {
		return nil, err
	}
	return &reservation{sem: s.uploadMem, n: n}, nil
}

// reservation is a part of the upload memory budget. One goroutine uses it.
type reservation struct {
	sem *semaphore.Weighted
	n   int64
}

// shrink returns the part of the reservation above n bytes to the budget.
func (r *reservation) shrink(n int64) {
	if n = max(n, 1); n < r.n {
		r.sem.Release(r.n - n)
		r.n = n
	}
}

// release ends the reservation; a second call does nothing.
func (r *reservation) release() {
	if r.n > 0 {
		r.sem.Release(r.n)
		r.n = 0
	}
}

// Limits returns the caps of the service.
func (s *Service) Limits() Limits { return s.limits }

// ---------------------------------------------------------------------------
// Credential (Spec 7.5, Spec 5.5)

const authSQL = `
SELECT t.token_hash, t.job_id::text, t.attempt, t.repo_id, t.tenant_id, r.full_name,
       t.revoked_at IS NULL AND t.expires_at > now()
  FROM plumbline.job_token t
  JOIN plumbline.repo r ON r.id = t.repo_id
 WHERE t.token_hash = $1`

// Auth results: the label result of plumbline_auth_requests_total with
// scheme job-token (Spec 10.4.4).
const (
	authOK      = "ok"
	authDenied  = "denied"  // a known token that is expired or revoked
	authInvalid = "invalid" // no token, a text that is not a token, an unknown token
)

// Authenticate checks the header Authorization: Bearer <job API token>
// (Spec 7.5): it hashes the token and reads the job_token row of the hash;
// the row is valid if revoked_at is empty and expires_at is in the future.
// The stored hash and the computed hash are compared in constant time.
// Each failure gives ErrUnauthorized. The token value is never logged.
//
// A refusal is an *AuthError that wraps ErrUnauthorized: its result and,
// for a denied token, the identity of the known row, for the log line of
// Spec 10.10.14 step 1.
func (s *Service) Authenticate(ctx context.Context, authorization string) (JobIdentity, error) {
	id, result, err := s.authenticate(ctx, authorization)
	if s.metrics != nil && (err == nil || errors.Is(err, ErrUnauthorized)) {
		s.metrics.AuthRequests.WithLabelValues("job-token", result).Inc()
	}
	if errors.Is(err, ErrUnauthorized) {
		ae := &AuthError{Result: result}
		if result == authDenied {
			ae.Job = &id
		}
		return JobIdentity{}, ae
	}
	return id, err
}

// AuthError is a refused job API token (Spec 7.5 "Credential"). It wraps
// ErrUnauthorized. It never holds the token or its hash.
type AuthError struct {
	Result string       // invalid or denied (Spec 10.4.4)
	Job    *JobIdentity // the known row of a denied token; nil for invalid
}

func (e *AuthError) Error() string { return ErrUnauthorized.Error() + " (" + e.Result + ")" }

func (e *AuthError) Unwrap() error { return ErrUnauthorized }

func (s *Service) authenticate(ctx context.Context, authorization string) (JobIdentity, string, error) {
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok {
		return JobIdentity{}, authInvalid, ErrUnauthorized
	}
	want, ok := HashToken(strings.TrimSpace(token))
	if !ok {
		return JobIdentity{}, authInvalid, ErrUnauthorized
	}
	var (
		stored []byte
		id     JobIdentity
		valid  bool
	)
	err := s.pool.QueryRow(ctx, authSQL, want[:]).Scan(&stored, &id.JobID, &id.Attempt, &id.RepoID,
		&id.TenantID, &id.FullName, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return JobIdentity{}, authInvalid, ErrUnauthorized
	}
	if err != nil {
		return JobIdentity{}, "", err
	}
	if subtle.ConstantTimeCompare(stored, want[:]) != 1 {
		return JobIdentity{}, authInvalid, ErrUnauthorized
	}
	if !valid {
		return id, authDenied, ErrUnauthorized
	}
	return id, authOK, nil
}

// ---------------------------------------------------------------------------
// GET /job/v1/repo-cache (Spec 7.5, Spec 6.2)

const (
	// restoreTenant is the predicate of both restore reads: the repository
	// is in the tenant $2 of the token. A job that started before App Sync
	// moved the repository to another tenant gets no copy of the new tenant
	// (Spec 6.3 rule I9, Spec 4.2.2). The tenant and the rows come from the
	// snapshot of one statement, and App Sync changes both in one
	// transaction.
	restoreTenant = `
   AND EXISTS (SELECT 1 FROM plumbline.repo r JOIN plumbline.org o ON o.id = r.org_id
                WHERE r.id = $1 AND o.tenant_id = $2)`
	restoreSizeSQL = `
SELECT generation, raw_size_bytes, size_bytes
  FROM plumbline.repo_cache
 WHERE repo_id = $1` + restoreTenant + `
 ORDER BY generation DESC
 LIMIT 1`
	// restoreSQL reads the generation only with the sizes of restoreSizeSQL:
	// a roll back and a new upload can reuse a generation number with other
	// sizes (Spec 7.4, Spec 3.8.4); then no row comes back, and the restore
	// reads the sizes again, so it never holds more than it reserved
	// (Spec 7.5, M2 plan DS-3).
	restoreSQL = `
SELECT data, sha256
  FROM plumbline.repo_cache
 WHERE repo_id = $1 AND generation = $3 AND raw_size_bytes = $4 AND size_bytes = $5` + restoreTenant
)

// restoreTries bounds the restarts of a restore whose generation an upload,
// a roll back or a delete removes or replaces between the size read and the
// data read.
const restoreTries = 3

// GetRepoCache implements JobAPI: the newest generation of the repository
// of the token, decoded from zstd, without other change (Spec 6.2). The
// restore checks the stored SHA-256; a stored copy that does not match is
// an internal error, never a body.
//
// The restore holds the stored and the decoded copy in memory, so it uses
// the memory budget of the uploads (Spec 7.5, Spec 11.5.4 TM-20): it
// reads the sizes of the newest generation first, reserves them, and only
// then reads the stored copy. The reservation ends when the caller closes
// the returned body, after the response. Like an upload, a restore waits
// while the budget is used, until ctx ends.
//
// Design choice: the reservation is the decoded size plus two times the
// stored size: pgx reads the bytea into its message buffer and copies it
// into the scanned slice.
func (s *Service) GetRepoCache(ctx context.Context, job JobIdentity) (io.ReadCloser, error) {
	for range restoreTries {
		var gen, rawSize, size int64
		err := s.pool.QueryRow(ctx, restoreSizeSQL, job.RepoID, job.TenantID).Scan(&gen, &rawSize, &size)
		if errors.Is(err, pgx.ErrNoRows) {
			s.countCache("miss")
			return nil, ErrNoCache
		}
		if err != nil {
			return nil, err
		}
		free, err := s.reserveMemory(ctx, rawSize+2*size)
		if err != nil {
			return nil, err
		}
		body, err := s.restore(ctx, job, gen, rawSize, size)
		if errors.Is(err, pgx.ErrNoRows) {
			free() // the generation went or changed its sizes: read the newest again
			continue
		}
		if err != nil {
			free()
			return nil, err
		}
		s.countCache("hit")
		return &restoreBody{Reader: body, free: free}, nil
	}
	return nil, fmt.Errorf("jobapi: repository cache of repository %d changed during %d restores", job.RepoID, restoreTries)
}

// restore reads and decodes generation gen of the repository cache with
// the sizes rawSize and size; another size gives pgx.ErrNoRows.
func (s *Service) restore(ctx context.Context, job JobIdentity, gen, rawSize, size int64) (*bytes.Reader, error) {
	var data, sum []byte
	if err := s.pool.QueryRow(ctx, restoreSQL, job.RepoID, job.TenantID, gen, rawSize, size).Scan(&data, &sum); err != nil {
		return nil, err
	}
	raw, err := s.zdec.DecodeAll(data, make([]byte, 0, min(rawSize, maxStoredCacheBytes)))
	if err != nil {
		return nil, fmt.Errorf("jobapi: stored repository cache of repository %d does not decode: %w", job.RepoID, err)
	}
	if got := sha256.Sum256(raw); !bytes.Equal(got[:], sum) {
		return nil, fmt.Errorf("jobapi: stored repository cache of repository %d does not match its SHA-256", job.RepoID)
	}
	return bytes.NewReader(raw), nil
}

// restoreBody is the body of a restore. Close ends the reservation of the
// memory budget once.
type restoreBody struct {
	*bytes.Reader
	once sync.Once
	free func()
}

func (b *restoreBody) Close() error {
	b.once.Do(func() {
		b.Reader = nil // the decoded copy is garbage from here
		b.free()
	})
	return nil
}

func (s *Service) countCache(result string) {
	if s.metrics != nil {
		s.metrics.RepoCacheRequests.WithLabelValues(result).Inc()
	}
}

// ---------------------------------------------------------------------------
// Upload lock (rule upload-in-progress, Spec 7.5)

// lockKey is the advisory lock key of the uploads of one kind and attempt.
//
// Design choice: Spec 7.5 does not say how the replicas of plumbline-api
// see an upload of the other replica. A PostgreSQL advisory lock on a
// 64-bit FNV hash of kind, job and attempt holds for the write of an
// upload, after its body is read. A hash collision only gives a false 409
// that the wrapper retries.
func lockKey(kind string, job JobIdentity) int64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "plumbline-upload\x00%s\x00%s\x00%d", kind, job.JobID, job.Attempt)
	return int64(h.Sum64())
}

// uploadKey names the uploads of one kind and attempt in this process.
type uploadKey struct {
	kind, jobID string
	attempt     int
}

// startUpload is the rule upload-in-progress (Spec 7.5) before the body
// read. The read holds no connection of the pool and no transaction: the
// pool of plumbline-api has 16 connections (Spec 3.1.1) and a read takes up
// to 300 s (Spec 7.1). An upload of the same kind and attempt that runs in
// this process, or that holds the lock of lockKey in its write on another
// replica, gives ErrUploadInProgress. release ends the upload.
//
// Design choice: an upload of another replica that is still in its body
// read is not seen; the later write replaces the earlier one, as a second
// upload does (Spec 7.5). withLock refuses an overlapping write; the write
// of a debug log takes the lock in each of its transactions (uploadDB).
func (s *Service) startUpload(ctx context.Context, kind string, job JobIdentity) (release func(), err error) {
	k := uploadKey{kind: kind, jobID: job.JobID, attempt: job.Attempt}
	s.mu.Lock()
	if _, ok := s.running[k]; ok {
		s.mu.Unlock()
		return nil, ErrUploadInProgress
	}
	s.running[k] = struct{}{}
	s.mu.Unlock()
	release = func() {
		s.mu.Lock()
		delete(s.running, k)
		s.mu.Unlock()
	}
	// One statement, one transaction: the lock ends with it.
	var free bool
	if err := s.pool.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey(kind, job)).Scan(&free); err != nil {
		release()
		return nil, err
	}
	if !free {
		release()
		return nil, ErrUploadInProgress
	}
	return release, nil
}

// withLock runs fn on one connection that holds the upload lock of kind
// for the attempt. A held lock gives ErrUploadInProgress. The lock ends
// with the session, so a connection whose unlock fails is closed. fn must
// not read from the network: the body of an upload is read before, and
// the write of a debug log, which can send it to S3, uses uploadDB.
func (s *Service) withLock(ctx context.Context, kind string, job JobIdentity, fn func(conn *pgxpool.Conn) error) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	key := lockKey(kind, job)
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		conn.Release()
		return err
	}
	if !ok {
		conn.Release()
		return ErrUploadInProgress
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
			_ = conn.Hijack().Close(uctx)
			return
		}
		conn.Release()
	}()
	return fn(conn)
}

// uploadDB is the database of the write of a debug log (logstore.DB). Each
// transaction is a short use of the pool that first takes the upload lock
// of the attempt for the transaction; a held lock gives
// ErrUploadInProgress. Between the transaction of step 2 and the final
// transaction of Spec 3.5.4 the store writes the data, for the store s3 a
// request to S3: during it the upload holds no connection of the pool.
//
// Spec 7.5 "Upload rules": the write of a debug log holds no database
// connection during its request to the log store. Spec 10.1.2 row "The s3
// log store is down" limits the effect of an S3 outage to the log uploads;
// a write that held one of the 16 connections of plumbline-api (Spec
// 3.1.1) for the whole S3 request would take the pool from the other
// uploads and the EE API. A write of
// another replica is thus seen during the transactions of the write, not
// during its S3 request; in this process the rule upload-in-progress holds
// for the whole upload (startUpload). The wrapper sends one upload of a
// kind at a time and retries only after its request ended (Spec 5.11).
type uploadDB struct {
	pool *pgxpool.Pool
	key  int64
}

var _ logstore.DB = uploadDB{}

func (d uploadDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, d.key).Scan(&free); err != nil || !free {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err == nil {
			err = ErrUploadInProgress
		}
		return nil, err
	}
	return tx, nil
}

func (d uploadDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return d.pool.Exec(ctx, sql, args...)
}

func (d uploadDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.pool.Query(ctx, sql, args...)
}

func (d uploadDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.pool.QueryRow(ctx, sql, args...)
}

// ---------------------------------------------------------------------------
// PUT /job/v1/stats (Spec 7.5 "Upload rules", Spec 5.3.5)

const statsSQL = `
INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported, disk_use, disk_used_bytes)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (job_id, attempt) DO UPDATE
   SET exit_code_reported = EXCLUDED.exit_code_reported,
       disk_use           = EXCLUDED.disk_use,
       disk_used_bytes    = EXCLUDED.disk_used_bytes`

// maxDisks bounds the disk entries of one stats upload.
//
// Design choice: Spec 7.5 gives no bound; the wrapper measures two disks.
const maxDisks = 16

// maxDiskText bounds the length of source and target.
const maxDiskText = 4096

// checkStats checks a decoded JobStats: a value outside its range makes the
// body not a JobStats object (400 invalid-body).
func checkStats(st JobStats) error {
	if len(st.Disks) > maxDisks {
		return invalidBody{msg: fmt.Sprintf("more than %d disks", maxDisks)}
	}
	for i, d := range st.Disks {
		switch {
		case len(d.Source) > maxDiskText || len(d.Target) > maxDiskText:
			return invalidBody{msg: fmt.Sprintf("disks[%d]: source or target is too long", i)}
		case d.SizeBytes < 0 || d.UsedBytes < 0:
			return invalidBody{msg: fmt.Sprintf("disks[%d]: negative size", i)}
		case d.UsedPercent < 0 || d.UsedPercent > 100:
			return invalidBody{msg: fmt.Sprintf("disks[%d]: usedPercent is not 0 to 100", i)}
		}
	}
	return nil
}

// PutStats implements JobAPI. It stores the disk data in job_result.disk_use
// and the largest usedBytes in job_result.disk_used_bytes, applies the disk
// warning rule of Spec 5.3.5 (EE-068, U-52) and inserts the ingest task.
//
// Design choice: job_result.exit_code_reported is the only column of
// Spec 7.6 that comes from JobStats, and no other row keeps the stats; the
// stats upload thus writes it, with the check of Spec 7.6 (0 to 255, else
// NULL and a warning). sigterm goes to the log of plumbline-api only.
func (s *Service) PutStats(ctx context.Context, job JobIdentity, st JobStats) error {
	if err := checkStats(st); err != nil {
		return err
	}
	return s.withLock(ctx, KindStats, job, func(conn *pgxpool.Conn) error {
		return s.putStats(ctx, conn, job, st)
	})
}

func (s *Service) putStats(ctx context.Context, conn *pgxpool.Conn, job JobIdentity, st JobStats) error {
	jobID, err := uuid.Parse(job.JobID)
	if err != nil {
		return err
	}
	var exit *int
	if st.ExitCode >= 0 && st.ExitCode <= 255 {
		exit = &st.ExitCode
	} else {
		s.log.Warn("job stats: exitCode is not 0 to 255; stored as NULL", "job_id", job.JobID, "attempt", job.Attempt)
	}
	disks := st.Disks
	if disks == nil {
		disks = []DiskUse{}
	}
	diskJSON, err := json.Marshal(disks)
	if err != nil {
		return err
	}
	var used *int64
	for _, d := range st.Disks {
		if used == nil || d.UsedBytes > *used {
			v := d.UsedBytes
			used = &v
		}
	}
	var class *string
	err = s.inTx(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, statsSQL, jobID, job.Attempt, job.RepoID, exit, diskJSON, used); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT size_class FROM plumbline.job WHERE id = $1`, jobID).Scan(&class); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return s.addIngest(ctx, tx, job)
	})
	if err != nil {
		return err
	}
	if st.Sigterm {
		s.log.Info("job stats: the wrapper got SIGTERM; the debug log is partial", "job_id", job.JobID, "attempt", job.Attempt)
	}
	s.diskRule(job, st, used, class)
	return nil
}

// diskRule is the disk warning rule of Spec 5.3.5 on the untrusted stats:
// a warning for each disk whose source matches a filter and whose use is
// above the threshold. The metrics have the size class of the job.
func (s *Service) diskRule(job JobIdentity, st JobStats, used *int64, class *string) {
	for _, d := range st.Disks {
		if s.limits.DiskWarnThreshold <= 0 || d.UsedPercent <= s.limits.DiskWarnThreshold || !matchDisk(s.filters, d.Source) {
			continue
		}
		s.log.Warn("job disk use is above the threshold", "job_id", job.JobID, "attempt", job.Attempt,
			"target", d.Target, "usedPercent", d.UsedPercent, "threshold", s.limits.DiskWarnThreshold)
		if s.metrics != nil && class != nil {
			s.metrics.JobDiskWarnings.WithLabelValues(*class).Inc()
		}
	}
	if s.metrics != nil && class != nil && used != nil {
		s.metrics.JobPeakDisk.WithLabelValues(*class).Observe(float64(*used))
	}
}

// diskFilter is one entry of limits.diskUsage.filter.
type diskFilter struct {
	re *regexp.Regexp
}

// compileFilters compiles the filters of Spec 5.3.5: an entry that starts
// with ^ is a regular expression; another entry is a glob. The load checks
// each entry, and config.DiskFilterExpr is the one translation that the
// load and this package share (Spec 9.2 limits.diskUsage.filter).
func compileFilters(entries []string) ([]diskFilter, error) {
	out := make([]diskFilter, 0, len(entries))
	for _, e := range entries {
		re, err := regexp.Compile(config.DiskFilterExpr(e))
		if err != nil {
			return nil, fmt.Errorf("jobapi: disk usage filter %q: %w", e, err)
		}
		out = append(out, diskFilter{re: re})
	}
	return out, nil
}

func matchDisk(filters []diskFilter, source string) bool {
	for _, f := range filters {
		if f.re.MatchString(source) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// PUT /job/v1/log and PUT /job/v1/report (Spec 7.5, Spec 3.5.4)

// PutLog implements JobAPI: the debug log goes to the log store under the
// key of the attempt (ADR-023). A body above the limit is not refused: the
// store keeps the first part up to the limit and records the cut. A hash
// mismatch is a warning; the store keeps its own SHA-256 (Spec 7.5
// "Content hash"). truncated is the header Plumbline-Truncated: the wrapper
// cut the log before it computed the hash, so the hash is still checked;
// only a cut of the API itself skips the check.
func (s *Service) PutLog(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string, truncated bool) error {
	release, err := s.startUpload(ctx, KindLog, job)
	if err != nil {
		return err
	}
	defer release()
	mem, err := s.reserve(ctx, s.limits.LogMaxBytes)
	if err != nil {
		return err
	}
	defer mem.release()
	sp, err := spoolBody(body, s.limits.LogMaxBytes)
	if err != nil {
		return err
	}
	// The write keeps only the spool and its reads: the rest of the worst
	// case goes back to the budget, so a slow store does not hold it from
	// the other uploads (Spec 10.1.2).
	mem.shrink(sp.memBytes() + spoolReadMemory)
	r, err := sp.reader()
	if err != nil {
		return err
	}
	defer r.Close()
	// Spec 10.1.2 "The s3 log store is down": the write ends within its
	// bound with an error, a 5xx answer that the wrapper retries.
	wctx, cancel := context.WithTimeout(ctx, s.logWriteBound(sp.size))
	defer cancel()
	// The spool cuts at LogMaxBytes, the Max of the store, so the store
	// cuts nothing more: sp.truncated is the only cut of the API.
	return s.putArtifact(wctx, uploadDB{pool: s.pool, key: lockKey(KindLog, job)}, job, logstore.KindDebugLog, r,
		s.limits.LogMaxBytes, contentSHA256, truncated || sp.truncated, sp.truncated)
}

// PutReport implements JobAPI: the report goes to the postgres store as a
// job artifact. A body that is not JSON gets ErrInvalidBody; the API does
// not parse the report further (the ingest task does). body must stop with
// ErrTooLarge above the limit (the handler's reader does).
func (s *Service) PutReport(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error {
	release, err := s.startUpload(ctx, KindReport, job)
	if err != nil {
		return err
	}
	defer release()
	free, err := s.reserveMemory(ctx, s.limits.ReportMaxBytes)
	if err != nil {
		return err
	}
	defer free()
	data, err := io.ReadAll(io.LimitReader(body, s.limits.ReportMaxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > s.limits.ReportMaxBytes {
		return ErrTooLarge
	}
	if !json.Valid(data) {
		return invalidBody{msg: "the report is not JSON"}
	}
	return s.withLock(ctx, KindReport, job, func(conn *pgxpool.Conn) error {
		return s.putArtifact(ctx, conn, job, logstore.KindReport, bytes.NewReader(data), int64(len(data)), contentSHA256, false, false)
	})
}

// putArtifact stores an upload. truncated goes to job_artifact.truncated
// (a cut of the wrapper or of the API); serverCut is true only when the API
// cut the body: then the body differs from the one the wrapper hashed, and
// the hash is not checked. In all other cases a hash mismatch is a warning
// (Spec 7.5 "Content hash").
func (s *Service) putArtifact(ctx context.Context, conn logstore.DB, job JobIdentity, kind string, body io.Reader,
	max int64, contentSHA256 string, truncated, serverCut bool) error {
	jobID, err := uuid.Parse(job.JobID)
	if err != nil {
		return err
	}
	var logKey string
	if err := conn.QueryRow(ctx, `SELECT log_key FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = $2`,
		jobID, job.Attempt).Scan(&logKey); err != nil {
		return fmt.Errorf("jobapi: log key of job %s attempt %d: %w", job.JobID, job.Attempt, err)
	}
	stored, err := s.artifacts.Put(ctx, conn, logstore.PutRequest{
		JobID: jobID, Attempt: job.Attempt, RepoID: job.RepoID, Kind: kind, LogKey: logKey,
		Body: body, Max: max, Truncated: truncated,
		InTx: func(ctx context.Context, tx pgx.Tx) error { return s.addIngest(ctx, tx, job) },
	})
	if err != nil {
		return err
	}
	switch {
	case serverCut:
		s.log.Warn("job upload above the limit: the store kept the first part; the content hash is not checked",
			"kind", kind, "job_id", job.JobID, "attempt", job.Attempt, "limit", max)
	case !hashMatches(contentSHA256, stored.SHA256[:]):
		s.log.Warn("job upload: Plumbline-Content-SHA256 does not match the body; stored with its own SHA-256",
			"kind", kind, "job_id", job.JobID, "attempt", job.Attempt)
	}
	return nil
}

// ---------------------------------------------------------------------------
// PUT /job/v1/repo-cache (Spec 7.5 "Upload rules", Spec 6.2, Spec 3.8.4)

// Check 1 (the newest attempt: the job row is active with this attempt and
// no job_attempt row has a higher number) and check 2 (no job_cancel row).
const activeSQL = `
SELECT EXISTS (SELECT 1 FROM plumbline.job j
                WHERE j.id = $1 AND j.state <> 'pending' AND j.attempts = $2)
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_attempt a WHERE a.job_id = $1 AND a.attempt > $2),
       EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = $1)`

// The write of data-safety rule 1 (Spec 3.8.4), verbatim.
const (
	cacheInsertSQL = `
WITH next AS (
    SELECT coalesce(max(generation), 0) + 1 AS g
      FROM plumbline.repo_cache WHERE repo_id = $1
)
INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
SELECT $1::bigint, g, $2::bytea, $3::bigint, $4::bigint, $5::bytea, $6::uuid FROM next`
	// cacheTrimSQL keeps only the newest two rows (Spec 3.8.4 data-safety
	// rule 1): after a roll back, the generations need not be consecutive.
	cacheTrimSQL = `
DELETE FROM plumbline.repo_cache
 WHERE repo_id = $1
   AND generation NOT IN (SELECT generation FROM plumbline.repo_cache
                           WHERE repo_id = $1
                           ORDER BY generation DESC LIMIT 2)`
	cacheNewestSHASQL = `
SELECT sha256 FROM plumbline.repo_cache WHERE repo_id = $1 ORDER BY generation DESC LIMIT 1`
	// cacheRepoLockSQL and cacheTenantSQL give the current tenant of the
	// repository in the write transaction of an upload (Spec 6.3 rule I9,
	// Spec 4.2.2). The FOR SHARE lock of the repo row makes a tenant change
	// of App Sync, which locks the repo rows before it deletes their
	// repo_cache rows, wait for the commit of the upload; an upload that
	// waits for App Sync reads the tenant in a second statement, so it sees
	// the committed change (READ COMMITTED takes a new snapshot for each
	// statement).
	cacheRepoLockSQL = `SELECT org_id FROM plumbline.repo WHERE id = $1 FOR SHARE`
	cacheTenantSQL   = `SELECT tenant_id FROM plumbline.org WHERE id = $1`
	cacheStoredSQL   = `
INSERT INTO plumbline.job_result (job_id, attempt, repo_id, repo_cache_stored)
VALUES ($1, $2, $3, true)
ON CONFLICT (job_id, attempt) DO UPDATE SET repo_cache_stored = true`
)

// PutRepoCache implements JobAPI.
func (s *Service) PutRepoCache(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error {
	_, err := s.putRepoCache(ctx, job, body, contentSHA256)
	return err
}

// putRepoCache applies the checks of Spec 7.5 in order; a refused upload
// never replaces the stored copy. kept is true when the body equals the
// newest stored generation: no new generation is written.
//
// Design choice: an upload equal to the newest generation keeps the stored
// copies (result kept-old of plumbline_ingest_total), so a repeated upload
// never pushes out the previous copy, the one that a roll back needs.
func (s *Service) putRepoCache(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) (kept bool, err error) {
	jobID, err := uuid.Parse(job.JobID)
	if err != nil {
		return false, err
	}
	// Checks 1 and 2.
	if err := s.checkActive(ctx, s.pool, jobID, job.Attempt); err != nil {
		return false, err
	}
	// Check 3.
	release, err := s.startUpload(ctx, KindRepoCache, job)
	if err != nil {
		return false, err
	}
	defer release()
	free, err := s.reserveMemory(ctx, 2*s.limits.CacheMaxBytes)
	if err != nil {
		return false, err
	}
	defer free()
	// Check 4: the encoding and the size (the reader of the handler).
	data, err := io.ReadAll(io.LimitReader(body, s.limits.CacheMaxBytes+1))
	if err != nil {
		return false, err
	}
	if int64(len(data)) > s.limits.CacheMaxBytes {
		return false, ErrTooLarge
	}
	// Check 5.
	sum := sha256.Sum256(data)
	if !hashMatches(contentSHA256, sum[:]) {
		return false, ErrContentHash
	}
	// Check 6.
	if err := checkCacheFile(data, job.FullName); err != nil {
		return false, err
	}
	compressed := s.zenc.EncodeAll(data, nil)
	err = s.withLock(ctx, KindRepoCache, job, func(conn *pgxpool.Conn) error {
		return s.inTx(ctx, conn, func(tx pgx.Tx) error {
			// Checks 1 and 2 again: a retry or a cancel can commit during the body read
			// (Spec 7.5 "Cancel and the job API": from that commit the upload gets 409).
			// The job lock makes a cancel that comes after this check wait for the
			// commit of the upload.
			if err := queue.LockJob(ctx, tx, jobID); err != nil {
				return err
			}
			if err := s.checkActive(ctx, tx, jobID, job.Attempt); err != nil {
				return err
			}
			if err := checkTenant(ctx, tx, job); err != nil {
				return err
			}
			var newest []byte
			if err := tx.QueryRow(ctx, cacheNewestSHASQL, job.RepoID).Scan(&newest); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if bytes.Equal(newest, sum[:]) {
				kept = true
			} else {
				if _, err := tx.Exec(ctx, cacheInsertSQL, job.RepoID, compressed, int64(len(data)),
					int64(len(compressed)), sum[:], jobID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, cacheTrimSQL, job.RepoID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, cacheStoredSQL, jobID, job.Attempt, job.RepoID); err != nil {
				return err
			}
			return s.addIngest(ctx, tx, job)
		})
	})
	return kept, err
}

// checkTenant refuses an upload of a job whose repository is now in
// another tenant than the tenant of its token (job_token.tenant_id): App
// Sync deleted the repo_cache rows of the repository at the tenant change,
// and a copy of the old trust domain must not go to a job of the new one
// (Spec 6.3 rule I9, Spec 4.2.2; ADR-036).
//
// Design choice: the refusal is 409 attempt-not-active, the refusal of a
// token that no longer belongs to the run that may write the copy; the
// API stores nothing.
func checkTenant(ctx context.Context, tx pgx.Tx, job JobIdentity) error {
	var orgID int64
	if err := tx.QueryRow(ctx, cacheRepoLockSQL, job.RepoID).Scan(&orgID); err != nil {
		return err
	}
	var tenant string
	if err := tx.QueryRow(ctx, cacheTenantSQL, orgID).Scan(&tenant); err != nil {
		return err
	}
	if tenant != job.TenantID {
		return ErrAttemptNotActive
	}
	return nil
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Service) checkActive(ctx context.Context, q querier, jobID uuid.UUID, attempt int) error {
	var active, cancelled bool
	if err := q.QueryRow(ctx, activeSQL, jobID, attempt).Scan(&active, &cancelled); err != nil {
		return err
	}
	if !active {
		return ErrAttemptNotActive
	}
	if cancelled {
		return ErrJobCancelled
	}
	return nil
}

// checkCacheFile is check 6: the body is not empty and it is the CLI cache
// format {revision, repository, fingerprint, payload, hash}
// (renovate/lib/util/cache/repository/impl/base.ts:L80-L101): a JSON
// object, revision an integer, payload a non-empty string, fingerprint and
// hash strings, and repository the repository of the job (Spec 6.2).
//
// Design choice: the repository compare ignores case, because GitHub
// compares names without case (Spec 7.2 rule 6).
func checkCacheFile(data []byte, fullName string) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return invalidBody{msg: "the repository cache is empty"}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	var rec map[string]json.RawMessage
	if err := d.Decode(&rec); err != nil || rec == nil {
		return invalidBody{msg: "the repository cache is not a JSON object"}
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return invalidBody{msg: "the repository cache has data after the JSON object"}
	}
	// A JSON integer, not a string with digits.
	if _, err := strconv.ParseInt(string(bytes.TrimSpace(rec["revision"])), 10, 64); err != nil {
		return invalidBody{msg: "revision is not an integer"}
	}
	str := func(name string) (string, error) {
		var v string
		raw, ok := rec[name]
		if !ok {
			return "", invalidBody{msg: name + " is absent"}
		}
		if err := json.Unmarshal(raw, &v); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return "", invalidBody{msg: name + " is not a string"}
		}
		return v, nil
	}
	repo, err := str("repository")
	if err != nil {
		return err
	}
	if !strings.EqualFold(repo, fullName) {
		return invalidBody{msg: "repository is not the repository of the job"}
	}
	payload, err := str("payload")
	if err != nil {
		return err
	}
	if payload == "" {
		return invalidBody{msg: "payload is empty"}
	}
	for _, name := range []string{"fingerprint", "hash"} {
		if _, err := str(name); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Helpers

// addIngest inserts the ingest task of the job in tx (Spec 7.5 "Ingest task").
func (s *Service) addIngest(ctx context.Context, tx pgx.Tx, job JobIdentity) error {
	var orgID int64
	if err := tx.QueryRow(ctx, `SELECT org_id FROM plumbline.repo WHERE id = $1`, job.RepoID).Scan(&orgID); err != nil {
		return err
	}
	_, _, err := s.tasks.Add(ctx, tx, ingest.Task(job.JobID, orgID, job.FullName))
	return err
}

func (s *Service) inTx(ctx context.Context, conn *pgxpool.Conn, fn func(pgx.Tx) error) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
