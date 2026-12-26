// Package logstore keeps the logs and the artifacts of the jobs (Spec 3.5,
// Spec 5.11): the stores of the debug log of record (postgres, s3,
// filesystem), the job_artifact rows and their parts, the key layout
// of EE-097, the stdout chunks of job_log_chunk, and the read path of the
// log operations of the System API (Spec 7.3.4).
//
// Only plumbline-api writes, reads and deletes debug logs and reports
// (Spec 3.5.2). The controller uses only the ChunkWriter of this package: it
// builds the job_log_chunk rows of the live capture (Spec 5.11.1); the
// queue stores them in the fenced flush of Spec 3.3.6.
package logstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
)

// Rewinder lets a store read an upload body two times: the checksum and
// the body of an s3 PutObject (Spec 3.5.4). The spool of the job API
// implements it.
type Rewinder interface {
	// Rewind returns a reader of the body from its first byte.
	Rewind() (io.Reader, error)
}

// StoresOptions are the inputs of the stores that the configuration does
// not hold (M3 plan Section 2.9): the S3 keys from the secret files of
// logStore.s3 (Spec 9.8), the client HTTPS transport of the s3 store (nil:
// the default transport of the client library) and the development mode
// (PLUMBLINE_DEV_MODE, Spec 9.3).
type StoresOptions struct {
	S3AccessKeyID, S3SecretAccessKey config.Secret
	Transport                        http.RoundTripper // the reloading transport of the client HTTPS options
	DevMode                          bool
}

// Store keeps debug logs. Only plumbline-api uses it (Spec 3.5.6, verbatim).
type Store interface {
	// Type returns "postgres", "s3" or "filesystem".
	Type() string
	// Location returns the full address of a key (Section 3.5.3).
	Location(key string) string
	// Put writes r at key. It returns the raw size, the stored size and the SHA-256.
	Put(ctx context.Context, artifactID int64, key string, r io.Reader, max int64) (PutResult, error)
	// Open returns the raw log. It returns ErrNotFound if the object does not exist.
	Open(ctx context.Context, artifactID int64, key string) (io.ReadCloser, error)
	// Delete deletes the object. A missing object is not an error.
	Delete(ctx context.Context, artifactID int64, key string) error
}

// PutResult is the result of Store.Put (Spec 3.5.4 step 3 and step 5).
//
// Design choice: Spec 3.5.6 names the type; its fields are the values that
// step 4 of Spec 3.5.4 writes into job_artifact.
type PutResult struct {
	RawBytes    int64    // raw_size_bytes: the bytes of the log that the store kept
	StoredBytes int64    // size_bytes: the bytes in the store (zstd for postgres)
	SHA256      [32]byte // sha256: of the raw bytes that the store kept
	Truncated   bool     // the body had more than max bytes; the store kept the first max bytes
}

// The store types of Spec 3.5.2 (job_artifact.store).
const (
	TypePostgres   = "postgres"
	TypeS3         = "s3"
	TypeFilesystem = "filesystem"
)

// Encodings of job_artifact.encoding (Spec 3.2.9).
const (
	EncodingIdentity = "identity"
	EncodingZstd     = "zstd"
)

// Kinds of job_artifact.kind (Spec 3.2.9).
const (
	KindDebugLog = "debug-log"
	KindReport   = "report"
)

// PartSize is the size of one job_artifact_part row, and of one read of a
// larger stored value (Spec 3.2.9, Spec 3.5.5).
const PartSize = 256 << 10

// DefaultFilesystemDir is the default of PLUMBLINE_LOG_HISTORY_DIR (Spec 3.5.2).
const DefaultFilesystemDir = "/var/lib/plumbline/logs"

var (
	// ErrNotFound is the error of Open for an object that does not exist.
	ErrNotFound = errors.New("logstore: object not found")
	// ErrInvalidKey is the error for a key that does not have the layout of Spec 3.5.3.
	ErrInvalidKey = errors.New("logstore: the key does not have the layout of Section 3.5.3")
)

// DB is the part of pgx that this package uses. A *pgxpool.Pool, a
// *pgxpool.Conn and a pgx.Tx satisfy it.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// segmentRe is the rule of each segment of <org>/<repo> (Spec 3.5.3, the
// CHECK of repo.full_name).
var segmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// keyFileRe is the file part of a log key: <YYYYMMDD_HHmmss>_<logContext>.log,
// with the job ID (a UUID) as the log context (Spec 3.5.3). A report has
// the suffix .report.json in place of .log (ReportKey).
var keyFileRe = regexp.MustCompile(`^[0-9]{8}_[0-9]{6}_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(log|report\.json)$`)

// Key returns the log key of an attempt: <org>/<repo>/<YYYYMMDD_HHmmss>_<jobID>.log
// with the claim time in UTC (Spec 3.5.3, EE-097, U-27). The claim of the
// queue writes the same text into job.log_key and job_attempt.log_key.
func Key(fullName string, claimedAt time.Time, jobID string) string {
	return fullName + "/" + claimedAt.UTC().Format("20060102_150405") + "_" + jobID + ".log"
}

// ReportKey is the location of the report artifact of an attempt.
//
// Design choice: Spec 3.5.3 gives the key of the debug log only; the report
// (always in the postgres store) has the logical name of the log key with
// the suffix .report.json in place of .log.
func ReportKey(logKey string) string {
	return strings.TrimSuffix(logKey, ".log") + ".report.json"
}

// CheckKey checks the layout of Spec 3.5.3: two or more <org>/<repo>
// segments that match ^[A-Za-z0-9._-]+$ and are not . or .., then the file
// name. A key that passes cannot leave the directory of the filesystem store.
func CheckKey(key string) error {
	parts := strings.Split(key, "/")
	if len(parts) < 3 {
		return fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	for _, s := range parts[:len(parts)-1] {
		if !segmentRe.MatchString(s) || s == "." || s == ".." {
			return fmt.Errorf("%w: %q", ErrInvalidKey, key)
		}
	}
	if !keyFileRe.MatchString(parts[len(parts)-1]) {
		return fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return nil
}

// copyLimited copies at most max bytes of r to dst and hashes them. It
// reports truncated when r has more than max bytes; it does not read past
// max+1 bytes, also as a guard against a compression bomb (Spec 7.5).
func copyLimited(dst io.Writer, r io.Reader, max int64) (n int64, truncated bool, sum [32]byte, err error) {
	if max < 0 {
		max = 0
	}
	h := sha256.New()
	n, err = io.Copy(io.MultiWriter(dst, h), io.LimitReader(r, max))
	if err != nil {
		return n, false, sum, err
	}
	var probe [1]byte
	m, perr := io.ReadFull(r, probe[:])
	if m > 0 {
		truncated = true
	} else if perr != nil && !errors.Is(perr, io.EOF) && !errors.Is(perr, io.ErrUnexpectedEOF) {
		return n, false, sum, perr
	}
	copy(sum[:], h.Sum(nil))
	return n, truncated, sum, nil
}
