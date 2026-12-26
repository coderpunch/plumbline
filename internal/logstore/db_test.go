package logstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/queue"
)

// logBody makes a JSON Lines body of about n bytes that zstd does not
// compress to almost nothing.
func logBody(n int) []byte {
	r := rand.New(rand.NewPCG(1, 2))
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, `{"level":20,"msg":"line %d","v":"%016x%016x"}`+"\n", i, r.Uint64(), r.Uint64())
	}
	return b.Bytes()
}

func readAll(t *testing.T, rc io.ReadCloser) []byte {
	t.Helper()
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLogStoreRoundTrip checks the write rules of Spec 3.5.4 and the read
// rules of Spec 3.5.5 for the stores postgres and filesystem, as the role
// plumbline_api: the row goes from writing to stored with the SHA-256 and
// the sizes, job_result.debug_log_present is set, the postgres store keeps
// parts of at most 1 MiB, and the reader returns the bytes unchanged.
func TestLogStoreRoundTrip(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	body := logBody(3 << 20)

	for _, typ := range []string{TypePostgres, TypeFilesystem} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			stores, err := NewStores(config.LogStore{Type: typ, Filesystem: config.LogStoreFilesystem{Dir: config.Path(dir)}}, env.API)
			if err != nil {
				t.Fatal(err)
			}
			arts := NewArtifacts(stores, 30, nil)
			job := env.ActiveJob(t, "coderpunch/"+typ)
			st, err := arts.Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID, Kind: KindDebugLog,
				LogKey: job.LogKey, Body: bytes.NewReader(body), Max: 128 << 20})
			if err != nil {
				t.Fatal(err)
			}
			if st.SHA256 != sha256.Sum256(body) || st.RawBytes != int64(len(body)) || st.Truncated {
				t.Errorf("put result %+v", st.PutResult)
			}
			var (
				state, store, loc, enc string
				size, raw              int64
				sum                    []byte
				truncated, present     bool
				expiresDays            float64
			)
			if err := env.Admin.QueryRow(ctx, `SELECT a.state, a.store, a.location, a.encoding, a.size_bytes,
       a.raw_size_bytes, a.sha256, a.truncated, r.debug_log_present,
       extract(epoch FROM a.expires_at - now()) / 86400
  FROM plumbline.job_artifact a JOIN plumbline.job_result r USING (job_id, attempt)
 WHERE a.job_id = $1`, job.ID).Scan(&state, &store, &loc, &enc, &size, &raw, &sum, &truncated, &present, &expiresDays); err != nil {
				t.Fatal(err)
			}
			if state != "stored" || store != typ || raw != int64(len(body)) || !bytes.Equal(sum, st.SHA256[:]) ||
				truncated || !present || expiresDays < 29.9 || expiresDays > 30.1 {
				t.Errorf("row %s %s %d %v %v %.2f", state, store, raw, truncated, present, expiresDays)
			}
			switch typ {
			case TypePostgres:
				if enc != EncodingZstd || loc != job.LogKey || size >= raw {
					t.Errorf("postgres row %s %s %d", enc, loc, size)
				}
				if n := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact_part p
  JOIN plumbline.job_artifact a ON a.id = p.artifact_id WHERE a.job_id = $1 AND length(p.data) <= 1048576`, job.ID); n < 1 {
					t.Errorf("parts %d", n)
				}
			case TypeFilesystem:
				path := filepath.Join(dir, filepath.FromSlash(job.LogKey))
				if enc != EncodingIdentity || loc != path || size != raw {
					t.Errorf("filesystem row %s %s %d", enc, loc, size)
				}
				fi, err := os.Stat(path)
				if err != nil || fi.Mode().Perm() != 0o640 {
					t.Errorf("file mode %v %v", fi, err)
				}
				di, err := os.Stat(filepath.Dir(path))
				if err != nil || di.Mode().Perm() != 0o750 {
					t.Errorf("dir mode %v %v", di, err)
				}
				if m, _ := filepath.Glob(path + ".tmp-*"); len(m) != 0 {
					t.Errorf("temp files left %v", m)
				}
			}

			reader := NewReader(env.API, stores, 30)
			jl, err := reader.Open(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if jl.Source != SourceDebugLog || jl.Location != loc || jl.RepoID != job.RepoID || jl.Attempt != 1 {
				t.Errorf("job log %+v", jl)
			}
			if got := readAll(t, jl.Body); !bytes.Equal(got, body) {
				t.Fatalf("read %d bytes, want %d", len(got), len(body))
			}

			// A second upload of the same kind replaces the first one (Spec 7.5).
			second := []byte(`{"msg":"second"}` + "\n")
			if _, err := arts.Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID, Kind: KindDebugLog,
				LogKey: job.LogKey, Body: bytes.NewReader(second), Max: 128 << 20, Truncated: true}); err != nil {
				t.Fatal(err)
			}
			jl, err = reader.Open(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := readAll(t, jl.Body); !bytes.Equal(got, second) {
				t.Errorf("after replace: %q", got)
			}
			if n := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND truncated`, job.ID); n != 1 {
				t.Errorf("the header Plumbline-Truncated is not recorded")
			}

			// The retention delete (task log-expire) by the location of the row.
			if err := stores.Delete(ctx, store, st.ArtifactID, loc); err != nil {
				t.Fatal(err)
			}
			if err := stores.Delete(ctx, store, st.ArtifactID, loc); err != nil {
				t.Errorf("second delete: %v", err)
			}
		})
	}
}

// TestLogStoreTruncates checks write rule 5 of Spec 3.5.4: a debug log
// above the cap keeps its first part, and the row has truncated = true.
func TestLogStoreTruncates(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, _ := NewStores(config.LogStore{}, env.API)
	job := env.ActiveJob(t, "coderpunch/big")
	body := logBody(PartSize + 1000)
	st, err := NewArtifacts(stores, 0, nil).Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID,
		Kind: KindDebugLog, LogKey: job.LogKey, Body: bytes.NewReader(body), Max: PartSize})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Truncated || st.RawBytes != PartSize || st.SHA256 != sha256.Sum256(body[:PartSize]) {
		t.Errorf("%+v", st.PutResult)
	}
	if n := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND truncated AND raw_size_bytes = $2`,
		job.ID, PartSize); n != 1 {
		t.Error("truncated row")
	}
	rc, err := NewReader(env.API, stores, 0).OpenArtifact(ctx, job.ID, 1, KindDebugLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, rc); !bytes.Equal(got, body[:PartSize]) {
		t.Errorf("read %d bytes", len(got))
	}
}

// TestReportArtifact checks that a report always goes to the postgres store
// (Spec 3.2.9), also with the filesystem store for logs.
func TestReportArtifact(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, _ := NewStores(config.LogStore{Type: TypeFilesystem, Filesystem: config.LogStoreFilesystem{Dir: config.Path(t.TempDir())}}, env.API)
	job := env.ActiveJob(t, "coderpunch/report")
	report := []byte(`{"repositories":{}}`)
	st, err := NewArtifacts(stores, 0, nil).Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID,
		Kind: KindReport, LogKey: job.LogKey, Body: bytes.NewReader(report), Max: int64(len(report))})
	if err != nil {
		t.Fatal(err)
	}
	if st.Store != TypePostgres || st.Location != ReportKey(job.LogKey) {
		t.Errorf("%+v", st)
	}
	if n := env.Int(t, `SELECT count(*) FROM plumbline.job_result WHERE job_id = $1`, job.ID); n != 0 {
		t.Error("a report sets job_result.debug_log_present")
	}
	rc, err := NewReader(env.API, stores, 0).OpenArtifact(ctx, job.ID, 1, KindReport)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, rc); !bytes.Equal(got, report) {
		t.Errorf("%q", got)
	}
	if _, err := NewReader(env.API, stores, 0).OpenArtifact(ctx, job.ID, 2, KindReport); !errors.Is(err, ErrNotFound) {
		t.Errorf("absent artifact: %v", err)
	}
}

// TestArtifactExpiry checks job_artifact.expires_at = now() +
// retention.jobLogDays for a stored debug log and a stored report (Spec
// 3.6.2, IT-18), and that logDays 0 gives DefaultLogDays: 30 days (Spec
// 9.2 retention.jobLogDays).
func TestArtifactExpiry(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, err := NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		logDays  int
		wantDays float64
	}{
		{"default", 0, 30},
		{"jobLogDays 7", 7, 7},
		{"jobLogDays 45", 45, 45},
	} {
		t.Run(c.name, func(t *testing.T) {
			arts := NewArtifacts(stores, c.logDays, nil)
			job := env.ActiveJob(t, "coderpunch/expiry-"+fmt.Sprint(c.logDays))
			for _, kind := range []string{KindDebugLog, KindReport} {
				body := []byte(`{"repositories":{}}` + "\n")
				if _, err := arts.Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID, Kind: kind,
					LogKey: job.LogKey, Body: bytes.NewReader(body), Max: 1 << 20}); err != nil {
					t.Fatalf("put %s: %v", kind, err)
				}
				var days float64
				if err := env.Admin.QueryRow(ctx, `SELECT extract(epoch FROM expires_at - now()) / 86400 FROM plumbline.job_artifact
 WHERE job_id = $1 AND kind = $2 AND state = 'stored'`, job.ID, kind).Scan(&days); err != nil {
					t.Fatalf("%s: %v", kind, err)
				}
				if days < c.wantDays-0.01 || days > c.wantDays+0.01 {
					t.Errorf("%s: expires_at is %.3f days on, want %v", kind, days, c.wantDays)
				}
			}
		})
	}
}

// TestReaderFallbackAndNotFound checks the read order of Spec 3.5.5: the
// stdout chunks when no debug log arrived (EE-100), for an active job and
// a finished one; then 404 with "log not found" or "log expired" (U-27).
// The chunks are written by the role plumbline_controller and read by the
// role plumbline_api (Spec 3.2.12).
func TestReaderFallbackAndNotFound(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, _ := NewStores(config.LogStore{}, env.API)
	reader := NewReader(env.API, stores, 30)

	job := env.ActiveJob(t, "coderpunch/chunks")
	if _, err := reader.Open(ctx, job.ID); !isNotFound(err, false, job.LogKey) {
		t.Fatalf("no log yet: %v", err)
	}

	w, _ := NewChunkWriter(ChunkWriterConfig{JobID: job.ID, Attempt: 1, MaxChunkBytes: 64})
	t0 := time.Date(2026, 11, 28, 10, 30, 1, 0, time.UTC)
	var want strings.Builder
	for i := range 40 {
		line := fmt.Sprintf(`{"msg":"line %d"}`, i)
		w.WriteLine(t0.Add(time.Duration(i)*time.Millisecond), []byte(line))
		want.WriteString(line + "\n")
	}
	c, _ := w.Flush()
	storeChunk(t, env, c)

	jl, err := reader.Open(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if jl.Source != SourceStdout || jl.Location != job.LogKey {
		t.Errorf("%+v", jl)
	}
	if got := readAll(t, jl.Body); string(got) != want.String() {
		t.Errorf("chunks %q", got)
	}

	// Resume after a leader change (Spec 5.11.1).
	next, last, stored, err := Resume(ctx, env.Controller, job.ID, 1)
	if err != nil || next != len(c.Rows) || !last.Equal(t0.Add(39*time.Millisecond)) || stored != int64(want.Len()) {
		t.Errorf("resume %d %v %d %v", next, last, stored, err)
	}

	// A finished job keeps its chunks as its log.
	env.Finish(t, job, time.Hour)
	if jl, err := reader.Open(ctx, job.ID); err != nil || jl.Source != SourceStdout {
		t.Errorf("finished: %v %v", jl, err)
	} else {
		_ = jl.Body.Close()
	}

	// No log, finished within the TTL: log not found.
	j2 := env.ActiveJob(t, "coderpunch/none")
	env.Finish(t, j2, time.Hour)
	if _, err := reader.Open(ctx, j2.ID); !isNotFound(err, false, j2.LogKey) {
		t.Errorf("not found: %v", err)
	}
	// Finished before the log TTL: log expired.
	j3 := env.ActiveJob(t, "coderpunch/old")
	env.Finish(t, j3, 31*24*time.Hour)
	if _, err := reader.Open(ctx, j3.ID); !isNotFound(err, true, j3.LogKey) {
		t.Errorf("expired: %v", err)
	}
	// A deleted artifact: log expired, with the location of the row.
	j4 := env.ActiveJob(t, "coderpunch/deleted")
	env.Exec(t, `INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding,
       state, expires_at, deleted_at)
VALUES ($1, 1, $2, 'debug-log', 'postgres', $3, 'zstd', 'deleted', now(), now())`, j4.ID, j4.RepoID, j4.LogKey)
	if _, err := reader.Open(ctx, j4.ID); !isNotFound(err, true, j4.LogKey) {
		t.Errorf("deleted: %v", err)
	}
	// An unknown job.
	if _, err := reader.Open(ctx, [16]byte{1}); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	// latest: the finished job of the repository with the newest completedAt.
	if id, err := reader.LatestJob(ctx, j2.RepoID); err != nil || id != j2.ID {
		t.Errorf("latest %v %v", id, err)
	}
	if _, err := reader.LatestJob(ctx, j4.RepoID); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("latest of a repository without history: %v", err)
	}
}

// TestAttemptsKeepTheirLogs checks Spec 3.5.3: each attempt of a job keeps
// its own log. Attempts 1 and 3 have a debug log and stdout, and attempt 2
// has nothing at first. Then the two uploads of attempt 2 change no other
// log.
func TestAttemptsKeepTheirLogs(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	stores, err := NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	arts, reader := NewArtifacts(stores, 30, nil), NewReader(env.API, stores, 30)
	job := env.ActiveJob(t, "coderpunch/attempts")
	env.Exec(t, `UPDATE plumbline.job SET attempts = 2 WHERE id = $1`, job.ID)
	put := func(attempt int, text string) {
		t.Helper()
		if _, err := arts.Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: attempt, RepoID: job.RepoID,
			Kind: KindDebugLog, LogKey: job.LogKey, Body: strings.NewReader(text), Max: 100}); err != nil {
			t.Fatal(err)
		}
	}
	for _, attempt := range []int{3, 1} {
		put(attempt, fmt.Sprintf("debug log %d", attempt))
		w, err := NewChunkWriter(ChunkWriterConfig{JobID: job.ID, Attempt: attempt, NextSeq: attempt})
		if err != nil {
			t.Fatal(err)
		}
		w.WriteLine(time.Now(), []byte("stdout"))
		c, _ := w.Flush()
		storeChunk(t, env, c)
	}

	if _, err := reader.OpenArtifact(ctx, job.ID, 2, KindDebugLog); !errors.Is(err, ErrNotFound) {
		t.Errorf("the debug log of attempt 2: %v", err)
	}
	if ok, err := HasChunks(ctx, env.API, job.ID, 2); ok || err != nil {
		t.Errorf("the stdout of attempt 2: %v, %v", ok, err)
	}
	if _, last, _, err := Resume(ctx, env.Controller, job.ID, 2); !last.IsZero() || err != nil {
		t.Errorf("the last line of attempt 2: %v, %v", last, err)
	}
	if _, err := reader.Open(ctx, job.ID); !isNotFound(err, false, job.LogKey) {
		t.Errorf("the log of the job in attempt 2: %v", err)
	}

	put(2, "the first upload")
	put(2, "debug log 2")
	for attempt := 1; attempt <= 3; attempt++ {
		rc, err := reader.OpenArtifact(ctx, job.ID, attempt, KindDebugLog)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(readAll(t, rc)); got != fmt.Sprintf("debug log %d", attempt) {
			t.Errorf("attempt %d has the log %q", attempt, got)
		}
	}
	jl, err := reader.Open(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(readAll(t, jl.Body)); got != "debug log 2" || jl.Attempt != 2 {
		t.Errorf("the log of the job in attempt 2: %q of attempt %d", got, jl.Attempt)
	}
}

func isNotFound(err error, expired bool, location string) bool {
	var nf *NotFoundError
	return errors.As(err, &nf) && nf.Expired == expired && nf.Location == location
}

// storeChunk inserts the rows of one flush as the controller does (Spec
// 3.3.6), as the role plumbline_controller.
func storeChunk(t *testing.T, env *logstoretest.Env, c queue.Chunk) {
	t.Helper()
	ctx := context.Background()
	for _, r := range c.Rows {
		if _, err := env.Controller.Exec(ctx, `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount,
			r.FirstTime, r.LastTime, r.RawPending); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRoleGrants checks the grants of Spec 3.2.12 that this package needs
// and the ones it must not have: plumbline_api cannot insert stdout chunks;
// plumbline_controller cannot read job_artifact_part (ADR-013).
func TestRoleGrants(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	job := env.ActiveJob(t, "coderpunch/grants")
	api := dbtest.ConnAs(t, env.URL, dbtest.RoleAPI)
	_, err := api.Exec(ctx, `INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count,
       first_time, last_time) VALUES ($1, 1, 0, '\x00', 1, 1, now(), now())`, job.ID)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("api inserts chunks: %v", err)
	}
	ctrl := dbtest.ConnAs(t, env.URL, dbtest.RoleController)
	var n int
	err = ctrl.QueryRow(ctx, `SELECT count(*) FROM plumbline.job_artifact_part`).Scan(&n)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("controller reads parts: %v", err)
	}
	// The api role reads job_log_chunk and writes artifacts and parts.
	var rows pgx.Rows
	if rows, err = api.Query(ctx, `SELECT seq FROM plumbline.job_log_chunk WHERE job_id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	stores, _ := NewStores(config.LogStore{}, api)
	if _, err := NewArtifacts(stores, 0, nil).Put(ctx, api, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID,
		Kind: KindDebugLog, LogKey: job.LogKey, Body: strings.NewReader("x\n"), Max: 10}); err != nil {
		t.Errorf("api writes a log: %v", err)
	}
}
