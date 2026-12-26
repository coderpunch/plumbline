package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

const (
	testImage = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	caFile    = "/etc/plumbline/ca/ca.crt"
	caPEM     = "-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----\n"
	testNode  = "h3xsrv01"
)

// baseYAML is a cut-down configuration of Spec 9.7 with one tenant and one pool.
const baseYAML = `schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: 123456
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    presetRepositories: [coderpunch/renovate-config]
pools:
  - name: default
    class: m
    image: ` + testImage + `
limits:
  clusterMaxJobs: 6
`

type memFS map[string]string

func (m memFS) read(p string) ([]byte, error) {
	s, ok := m[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return []byte(s), nil
}

func loadConfig(t *testing.T, yaml string) (*config.Config, memFS) {
	t.Helper()
	files := memFS{"/etc/plumbline/config.yaml": yaml, caFile: caPEM}
	cfg, problems := config.LoadWith("/etc/plumbline/config.yaml", config.Options{
		Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}, ReadFile: files.read,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	cfg.Server.InternalCAFile = caFile
	cfg.Limits.IngestTimeout = 300 * time.Millisecond
	return cfg, files
}

// fakeQueue is the job queue in memory. A write with another epoch than
// epoch fails with ErrNotLeader and changes nothing (the fence of Spec 3.4.3).
// A fenced write with an ended context fails with the context error and
// changes nothing, as queue.PG does (its transaction does not begin).
type fakeQueue struct {
	mu       sync.Mutex
	epoch    int64
	rows     map[uuid.UUID]*queue.ActiveJob
	results  map[uuid.UUID]*queue.JobResultRow
	ingest   map[uuid.UUID]bool
	infra    map[int64]int
	writes   []string
	tokens   []queue.JobTokenRow
	starting []queue.Starting
	running  []string // node names
	runAt    []time.Time
	chunks   []storedChunk
	finished []finishing
	finals   []queue.Final
	retries  []queue.RetryRequest
	releases []bool // quota
	onAdd    func(queue.ActiveJob)
	// followUp, when set, makes Release run case B of Spec 3.3.14: the
	// repository has a follow-up entry, so the release finalizes the job
	// with infra-failure (a history row) and returns the follow-up ID.
	followUp *uuid.UUID
	// lateCancel, when set, is a cancel request that lands just before the
	// next Release or Retry, after the last read of the row (Spec 3.3.9,
	// Spec 5.10.1).
	lateCancel model.CancelRequestReason
	// startingFaults are the answers of the next MarkStarting calls: err,
	// after the write when commit is true (the commit succeeded, the answer
	// was lost).
	startingFaults []startingFault
	// chunkFaults are the answers of the next StoreChunk calls, as
	// startingFaults.
	chunkFaults []startingFault
	// finishingErrs are the answers of the next MarkFinishing calls, before
	// any change (a database error that is no fence failure).
	finishingErrs []error
	// onList, when set, runs once after the next ListActive has taken its
	// snapshot, without the lock: the rows can change before the caller
	// acts on the snapshot.
	onList func()
}

type startingFault struct {
	err    error
	commit bool
}

type storedChunk struct {
	at time.Time
	c  queue.Chunk
}

type finishing struct {
	exit   *int
	reason string
	grace  time.Duration // the job API token grace of the write
}

func newFakeQueue(epoch int64) *fakeQueue {
	return &fakeQueue{
		epoch: epoch, rows: map[uuid.UUID]*queue.ActiveJob{}, results: map[uuid.UUID]*queue.JobResultRow{},
		ingest: map[uuid.UUID]bool{}, infra: map[int64]int{},
	}
}

func (q *fakeQueue) fence(ctx context.Context, f queue.Fence, op string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.Epoch != q.epoch {
		return queue.ErrNotLeader
	}
	q.writes = append(q.writes, op)
	return nil
}

func (q *fakeQueue) Release(ctx context.Context, f queue.Fence, id uuid.UUID, quota bool) (*uuid.UUID, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "release"); err != nil {
		return nil, err
	}
	r := q.rows[id]
	if r == nil || r.State != model.JobClaimed {
		return nil, queue.ErrStateChanged
	}
	if err := q.cancelRequested(r); err != nil {
		return nil, err
	}
	delete(q.rows, id)
	q.releases = append(q.releases, quota)
	if q.followUp != nil {
		// Case B: the history row with infra-failure (Spec 3.3.14).
		o := model.OutcomeInfraFailure
		q.finals = append(q.finals, queue.Final{
			JobID: id, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName(), RetriedInto: q.followUp,
		})
		q.infra[r.RepoID]++
		return q.followUp, nil
	}
	return nil, nil
}

// cancelRequested is the check of Release and Retry (Spec 3.3.9): a row
// with a cancel request does not go back to pending. q.mu is held.
func (q *fakeQueue) cancelRequested(r *queue.ActiveJob) error {
	if q.lateCancel != "" {
		r.Cancel, q.lateCancel = q.lateCancel, ""
	}
	if r.Cancel != "" {
		return &queue.CancelRequestedError{Reason: r.Cancel}
	}
	return nil
}

func (q *fakeQueue) AddJobToken(ctx context.Context, f queue.Fence, t queue.JobTokenRow) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "token"); err != nil {
		return err
	}
	q.tokens = append(q.tokens, t)
	return nil
}

func (q *fakeQueue) MarkStarting(ctx context.Context, f queue.Fence, s queue.Starting) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "starting"); err != nil {
		return err
	}
	var fault *startingFault
	if len(q.startingFaults) > 0 {
		fault, q.startingFaults = &q.startingFaults[0], q.startingFaults[1:]
		if !fault.commit {
			return fault.err
		}
	}
	r := q.rows[s.JobID]
	if r == nil || r.State != model.JobClaimed {
		return queue.ErrStateChanged
	}
	r.State, r.PodName, r.SizeClass = model.JobStarting, s.PodName, s.SizeClass
	q.starting = append(q.starting, s)
	if fault != nil {
		return fault.err
	}
	return nil
}

func (q *fakeQueue) MarkRunning(ctx context.Context, f queue.Fence, id uuid.UUID, _ int, at time.Time, node string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "running"); err != nil {
		return err
	}
	r := q.rows[id]
	if r == nil || r.State != model.JobStarting {
		return queue.ErrStateChanged
	}
	r.State, r.StartedAt, r.NodeName = model.JobRunning, &at, node
	q.running = append(q.running, node)
	q.runAt = append(q.runAt, at)
	return nil
}

func (q *fakeQueue) StoreChunk(ctx context.Context, f queue.Fence, c queue.Chunk) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "chunk"); err != nil {
		return err
	}
	var fault *startingFault
	if len(q.chunkFaults) > 0 {
		fault, q.chunkFaults = &q.chunkFaults[0], q.chunkFaults[1:]
		if !fault.commit {
			return fault.err
		}
	}
	// UNIQUE (job_id, attempt, seq) of Spec 3.2.9: one transaction, so a
	// row that exists stores none of the rows.
	for _, r := range c.Rows {
		for _, s := range q.chunks {
			if s.c.JobID == c.JobID && s.c.Attempt == c.Attempt && slices.ContainsFunc(s.c.Rows, func(o queue.ChunkRow) bool { return o.Seq == r.Seq }) {
				return fmt.Errorf("duplicate key value violates unique constraint (seq %d)", r.Seq)
			}
		}
	}
	q.chunks = append(q.chunks, storedChunk{at: time.Now(), c: c})
	if fault != nil {
		return fault.err
	}
	return nil
}

// resume is the ChunkResume of the stored chunks (logstore.Resume): the seq
// after the highest stored seq of the job (all attempts, Spec 5.11.1), the
// last time of the newest row and the stored bytes of the attempt.
func (q *fakeQueue) resume(_ context.Context, id uuid.UUID, attempt int) (int, time.Time, int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	next, last, top, stored := 0, time.Time{}, -1, int64(0)
	for _, s := range q.chunks {
		if s.c.JobID != id {
			continue
		}
		for _, r := range s.c.Rows {
			next = max(next, r.Seq+1)
			if s.c.Attempt == attempt {
				stored += int64(r.RawBytes)
			}
			if s.c.Attempt == attempt && r.Seq > top {
				top, last = r.Seq, r.LastTime
			}
		}
	}
	return next, last, stored, nil
}

func (q *fakeQueue) MarkFinishing(ctx context.Context, f queue.Fence, id uuid.UUID, exit *int, reason string, grace time.Duration) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "finishing"); err != nil {
		return err
	}
	if len(q.finishingErrs) > 0 {
		err := q.finishingErrs[0]
		q.finishingErrs = q.finishingErrs[1:]
		return err
	}
	r := q.rows[id]
	if r == nil || (r.State != model.JobStarting && r.State != model.JobRunning) {
		return queue.ErrStateChanged
	}
	r.State = model.JobFinishing
	q.finished = append(q.finished, finishing{exit, reason, grace})
	return nil
}

func (q *fakeQueue) Finalize(ctx context.Context, f queue.Fence, r queue.Final) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "finalize"); err != nil {
		return err
	}
	if q.rows[r.JobID] == nil {
		return queue.ErrStateChanged
	}
	delete(q.rows, r.JobID)
	q.finals = append(q.finals, r)
	return nil
}

func (q *fakeQueue) Retry(ctx context.Context, f queue.Fence, r queue.RetryRequest) (*uuid.UUID, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.fence(ctx, f, "retry"); err != nil {
		return nil, err
	}
	row := q.rows[r.Final.JobID]
	if row == nil {
		return nil, queue.ErrStateChanged
	}
	if err := q.cancelRequested(row); err != nil {
		return nil, err
	}
	delete(q.rows, r.Final.JobID)
	q.retries = append(q.retries, r)
	return nil, nil
}

func (q *fakeQueue) ListActive(context.Context) ([]queue.ActiveJob, error) {
	q.mu.Lock()
	var out []queue.ActiveJob
	for _, r := range q.rows {
		out = append(out, *r)
	}
	hook := q.onList
	q.onList = nil
	q.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

func (q *fakeQueue) GetActive(_ context.Context, id uuid.UUID) (*queue.ActiveJob, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if r := q.rows[id]; r != nil {
		c := *r
		return &c, nil
	}
	return nil, nil
}

func (q *fakeQueue) JobResult(_ context.Context, id uuid.UUID, _ int) (*queue.JobResultRow, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.results[id], nil
}

func (q *fakeQueue) IngestPending(_ context.Context, id uuid.UUID) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.ingest[id], nil
}

func (q *fakeQueue) InfraInARow(_ context.Context, repo int64) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.infra[repo], nil
}

func (q *fakeQueue) RepositorySelection(context.Context, int64) (string, error) {
	return "selected", nil
}

func (q *fakeQueue) setCancel(id uuid.UUID, r model.CancelRequestReason) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.rows[id].Cancel = r
}

func (q *fakeQueue) setResult(id uuid.UUID, r *queue.JobResultRow) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.results[id] = r
}

func (q *fakeQueue) snapshot() fakeQueue {
	q.mu.Lock()
	defer q.mu.Unlock()
	return fakeQueue{
		writes: append([]string(nil), q.writes...), tokens: append([]queue.JobTokenRow(nil), q.tokens...),
		starting: append([]queue.Starting(nil), q.starting...), running: append([]string(nil), q.running...),
		runAt:  append([]time.Time(nil), q.runAt...),
		chunks: append([]storedChunk(nil), q.chunks...), finished: append([]finishing(nil), q.finished...),
		finals: append([]queue.Final(nil), q.finals...), retries: append([]queue.RetryRequest(nil), q.retries...),
		releases: append([]bool(nil), q.releases...),
	}
}

// retryableErr is a network error of the revoke (Spec 5.5.3).
type retryableErr struct{ retry bool }

func (e retryableErr) Error() string   { return fmt.Sprintf("revoke failed (retryable %v)", e.retry) }
func (e retryableErr) Retryable() bool { return e.retry }

// fakeIssuer is the platform.CredentialIssuer of the tests.
type fakeIssuer struct {
	mu         sync.Mutex
	n          int
	mintErr    error
	presetErr  error
	revokeErrs []error // the answers of the revokes in order; then nil
	revoked    []string
	presets    [][]string
	onMint     func()       // runs at each mint, without the lock
	onRevoke   func(string) // runs at each revoke, without the lock
	// hangTry is the number of the revoke try (1 for the first) that waits
	// until its context ends, as a request to a GitHub that does not answer.
	hangTry int
	tries   int
}

func (i *fakeIssuer) MintJobToken(ctx context.Context, _ platform.InstallationRef, _ platform.Repository, _ string) (platform.JobToken, error) {
	if i.onMint != nil {
		i.onMint()
	}
	// As the HTTP client: a request with an ended context fails.
	if err := ctx.Err(); err != nil {
		return platform.JobToken{}, &url.Error{Op: "Post", URL: "https://api.github.com/app/installations/1/access_tokens", Err: err}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.mintErr != nil {
		return platform.JobToken{}, i.mintErr
	}
	i.n++
	return platform.JobToken{Value: fmt.Sprintf("ghs_jobtoken%04d", i.n), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (i *fakeIssuer) MintPresetToken(_ context.Context, _ platform.InstallationRef, repos []string) (platform.JobToken, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.presets = append(i.presets, repos)
	if i.presetErr != nil {
		return platform.JobToken{}, i.presetErr
	}
	i.n++
	return platform.JobToken{Value: fmt.Sprintf("ghs_preset%04d", i.n), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (i *fakeIssuer) RevokeJobToken(ctx context.Context, _ platform.Repository, _ string, t platform.JobToken) error {
	if i.onRevoke != nil {
		i.onRevoke(t.Value)
	}
	i.mu.Lock()
	i.tries++
	hang := i.tries == i.hangTry
	i.mu.Unlock()
	if hang {
		<-ctx.Done()
	}
	// As the HTTP client: a request with an ended context does not reach
	// GitHub.
	if err := ctx.Err(); err != nil {
		return &url.Error{Op: "Delete", URL: "https://api.github.com/installation/token", Err: err}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.revoked = append(i.revoked, t.Value)
	if len(i.revokeErrs) > 0 {
		err := i.revokeErrs[0]
		i.revokeErrs = i.revokeErrs[1:]
		return err
	}
	return nil
}

func (i *fakeIssuer) JobPlatformConfig(_ platform.Repository, bot platform.Bot, _ platform.JobToken) platform.JobPlatformConfig {
	return platform.JobPlatformConfig{
		Platform: "github", Endpoint: "https://api.github.com/", Username: bot.Login, GitAuthor: bot.GitAuthor,
	}
}

func (i *fakeIssuer) revokedTokens() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.revoked...)
}

type fakeBot struct{}

func (fakeBot) Bot(context.Context) (platform.Bot, error) {
	return platform.Bot{UserID: 42, Login: "coderpunch-plumbline[bot]",
		GitAuthor: "coderpunch-plumbline[bot] <42+coderpunch-plumbline[bot]@users.noreply.github.com>"}, nil
}

// fakeLogs serves the log streams of the tests: a stream registered with
// pipe, else an empty stream.
type fakeLogs struct {
	mu     sync.Mutex
	pipes  map[string]*io.PipeReader
	since  []time.Time
	follow int
}

func (l *fakeLogs) pipe(pod string) *io.PipeWriter {
	r, w := io.Pipe()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pipes == nil {
		l.pipes = map[string]*io.PipeReader{}
	}
	l.pipes[pod] = r
	return w
}

func (l *fakeLogs) Follow(ctx context.Context, _, pod string, since time.Time) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.follow++
	l.since = append(l.since, since)
	if r := l.pipes[pod]; r != nil {
		delete(l.pipes, pod)
		go func() {
			<-ctx.Done()
			_ = r.CloseWithError(ctx.Err())
		}()
		return r, nil
	}
	return io.NopCloser(strings.NewReader("")), nil
}

type fakeWaker struct {
	mu sync.Mutex
	n  int
}

func (w *fakeWaker) Wake() { w.mu.Lock(); w.n++; w.mu.Unlock() }

type fakeAfter struct {
	mu    sync.Mutex
	repos []int64
}

func (a *fakeAfter) AfterJobEnd(_ context.Context, _ queue.Fence, repo int64, _ time.Time) (model.Reason, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.repos = append(a.repos, repo)
	return "", nil
}

// harness is one controller with fakes and a running term.
type harness struct {
	t      *testing.T
	c      *Controller
	q      *fakeQueue
	iss    *fakeIssuer
	kube   *fake.Clientset
	logs   *fakeLogs
	wake   *fakeWaker
	after  *fakeAfter
	reg    *prometheus.Registry
	m      *metrics.Controller
	f      queue.Fence
	cfg    *config.Config
	runErr chan error
	cancel context.CancelFunc
	nextID int64
}

func testTimings() Timings {
	return Timings{
		RevokeFirstBackoff: 10 * time.Millisecond, RevokeMaxBackoff: 40 * time.Millisecond,
		SecondRead: 50 * time.Millisecond, NodeLostAfter: 100 * time.Millisecond,
		AccessTokenRetry: time.Minute, DeleteWait: 300 * time.Millisecond, HoldRepeat: 100 * time.Millisecond,
		CancelPoll: 50 * time.Millisecond, Resync: time.Hour, Tick: 20 * time.Millisecond,
		IngestPoll: 10 * time.Millisecond, LogFlush: time.Second, CaptureDrain: 500 * time.Millisecond,
		DeadlineSlack: time.Minute, GonePoll: 10 * time.Millisecond,
	}
}

func newHarness(t *testing.T, mod func(*Options)) *harness {
	t.Helper()
	cfg, files := loadConfig(t, baseYAML)
	kube := fake.NewClientset()
	// The API server sets the UID of a created Pod; the fake does not.
	kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		if p.UID == "" {
			p.UID = types.UID(uuid.NewString())
		}
		p.CreationTimestamp = metav1.Now()
		return false, nil, nil
	})
	reg := prometheus.NewRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.TakeLease(1, metrics.LeaderSets{Pools: []string{"default"}})
	h := &harness{
		t: t, q: newFakeQueue(1), iss: &fakeIssuer{}, kube: kube, logs: &fakeLogs{}, wake: &fakeWaker{},
		after: &fakeAfter{}, reg: reg, m: m, cfg: cfg,
		f: queue.Fence{Lease: "controller", Holder: "test/0123456789abcdef", Epoch: 1}, nextID: 100,
	}
	o := Options{
		Config: cfg, Queue: h.q, Facts: h.q, Kube: kube, Logs: h.logs, Issuer: h.iss, Bot: fakeBot{},
		ReadFile: files.read, Scheduler: h.after, Wake: h.wake, Metrics: m, Timings: testTimings(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mod != nil {
		mod(&o)
	}
	h.c, err = New(o)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// run starts the term of h.f and waits until the watch synced.
func (h *harness) run() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.runErr = make(chan error, 1)
	go func() { h.runErr <- h.c.Run(ctx, h.f) }()
	h.t.Cleanup(h.stop)
	h.eventually("the term starts", func() bool { return h.c.currentTerm() != nil })
	// The first adoption of the term ends a claimed row without a Pod that
	// is not inside Start (Spec 5.10.6). It runs after the informers sync,
	// so a test that starts a job waits for it.
	h.waitAdopted()
}

func (h *harness) stop() {
	if h.cancel != nil {
		h.cancel()
		select {
		case <-h.runErr:
		case <-time.After(5 * time.Second):
			h.t.Error("Run did not return after the term end")
		}
		h.cancel = nil
	}
}

// addRow adds an active row of the repository coderpunch/<name> in state st.
func (h *harness) addRow(name string, st model.JobState, attempt int) queue.ActiveJob {
	h.nextID++
	a := queue.ActiveJob{
		JobID: uuid.New(), RepoID: h.nextID, OrgID: 7, TenantID: "coderpunch", RepoFullName: "coderpunch/" + name,
		InstallationID: 1001, Reason: string(model.ReasonMainCommit), Priority: 30, State: st, Attempt: attempt,
		Pool: "default", Queue: "main", LogKey: "coderpunch/" + name + "/x.log", ClaimedEpoch: h.f.Epoch,
	}
	h.q.mu.Lock()
	h.q.rows[a.JobID] = &a
	onAdd := h.q.onAdd
	h.q.mu.Unlock()
	if onAdd != nil {
		onAdd(a)
	}
	return a
}

// claim adds a claimed row and returns its claim.
func (h *harness) claim(name string, attempt int) *queue.Claimed {
	a := h.addRow(name, model.JobClaimed, attempt)
	return &queue.Claimed{
		JobID: a.JobID, RepoID: a.RepoID, OrgID: a.OrgID, TenantID: a.TenantID, Reason: a.Reason,
		Priority: a.Priority, Attempt: attempt, Queue: "main", LogKey: a.LogKey,
	}
}

func (h *harness) start(cl *queue.Claimed) dispatch.StartResult {
	h.t.Helper()
	res, err := h.c.Start(context.Background(), h.f, cl, "default")
	if err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	return res
}

func podName(id uuid.UUID) string { return jobpod.JobName(id.String()) }

func (h *harness) pod(id uuid.UUID) *corev1.Pod {
	p, err := h.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), podName(id), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) secret(id uuid.UUID) *corev1.Secret {
	s, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), podName(id), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

// setStatus changes the status of the Pod of the job, as the kubelet does.
func (h *harness) setStatus(id uuid.UUID, mut func(*corev1.Pod)) {
	h.t.Helper()
	p := h.pod(id)
	if p == nil {
		h.t.Fatalf("no Pod of job %s", id)
	}
	mut(p)
	if _, err := h.kube.CoreV1().Pods(jobpod.Namespace).UpdateStatus(context.Background(), p, metav1.UpdateOptions{}); err != nil {
		h.t.Fatal(err)
	}
}

func running(p *corev1.Pod) {
	p.Spec.NodeName = testNode
	p.Status.Phase = corev1.PodRunning
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: jobpod.ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
	}}
}

// ended sets the end of the container renovate.
func ended(phase corev1.PodPhase, code int32, reason string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.NodeName = testNode
		p.Status.Phase = phase
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: jobpod.ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: code, Reason: reason, StartedAt: metav1.Now(), FinishedAt: metav1.Now(),
			}},
		}}
	}
}

func (h *harness) eventually(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ended job: a final or a retry exists for the job.
func (h *harness) waitEnd(id uuid.UUID) (fin *queue.Final, retry *queue.RetryRequest) {
	h.t.Helper()
	h.eventually("the end of job "+id.String(), func() bool {
		s := h.q.snapshot()
		for i := range s.finals {
			if s.finals[i].JobID == id {
				fin = &s.finals[i]
				return true
			}
		}
		for i := range s.retries {
			if s.retries[i].Final.JobID == id {
				retry = &s.retries[i]
				return true
			}
		}
		return false
	})
	return fin, retry
}

// counter sums the counter series of the registry that match labels.
func (h *harness) counter(name string, labels map[string]string) float64 {
	h.t.Helper()
	mfs, err := h.reg.Gather()
	if err != nil {
		h.t.Fatal(err)
	}
	sum := 0.0
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.Metric {
			if matchLabels(m, labels) {
				sum += m.GetCounter().GetValue()
			}
		}
	}
	return sum
}

func matchLabels(m *dto.Metric, want map[string]string) bool {
	got := map[string]string{}
	for _, l := range m.Label {
		got[l.GetName()] = l.GetValue()
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

var errBoom = errors.New("boom")

// histogramCount is the sample count of all series of the histogram name.
func (h *harness) histogramCount(name string) uint64 {
	h.t.Helper()
	mfs, err := h.reg.Gather()
	if err != nil {
		h.t.Fatal(err)
	}
	var n uint64
	for _, mf := range mfs {
		if mf.GetName() == name {
			for _, m := range mf.Metric {
				n += m.GetHistogram().GetSampleCount()
			}
		}
	}
	return n
}
