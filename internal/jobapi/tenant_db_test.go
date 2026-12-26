package jobapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/dbtest"
)

// Spec 6.3 rule I9, Spec 4.2.2 (finding m2r1-security-SEC-M2-02): "a copy
// of one trust domain never goes to a job of another domain". A job that
// started before App Sync moved its repository to another tenant holds a
// token of the old tenant (job_token.tenant_id). Its PUT /job/v1/repo-cache
// gets 409 attempt-not-active and stores nothing; its GET
// /job/v1/repo-cache does not get a copy of the new tenant (404).
func TestRepoCacheTenantChange(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "movedorg/app")
	e.Exec(t, `INSERT INTO plumbline.tenant (id) VALUES ('t2') ON CONFLICT (id) DO NOTHING`)
	e.Exec(t, `UPDATE plumbline.org SET tenant_id = 't2' WHERE id = $1`, job.OrgID)

	body := cacheFile(job.FullName, 1, "p")
	expect(t, e.put(PathRepoCache, job.Token, body, nil), 409, apierr.CodeAttemptNotActive)
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 0 {
		t.Errorf("an upload of the old tenant stored %d rows", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_result WHERE job_id = $1 AND repo_cache_stored`, job.ID); n != 0 {
		t.Error("repo_cache_stored set")
	}
	if got := value(e.m.Ingest.WithLabelValues(KindRepoCache, "conflict")); got != 1 {
		t.Errorf("conflict %v, want 1", got)
	}

	// A copy that a job of the new tenant stored is not restored to the job
	// of the old tenant.
	e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x01', 1, 1, $2, $3)`, job.RepoID, bytes.Repeat([]byte{7}, 32), uuid.New())
	expect(t, e.do(req{method: http.MethodGet, path: PathRepoCache, token: job.Token}), 404, apierr.CodeRepoCacheNotFound)

	// The repository back in the tenant of the token: the checks pass again.
	e.Exec(t, `UPDATE plumbline.org SET tenant_id = 'default' WHERE id = $1`, job.OrgID)
	e.Exec(t, `DELETE FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID)
	expect(t, e.put(PathRepoCache, job.Token, body, nil), 204, "")
	if w := e.do(req{method: http.MethodGet, path: PathRepoCache, token: job.Token}); w.Code != http.StatusOK {
		t.Fatalf("restore %d %s", w.Code, w.Body.String())
	}

	// The repository moves after the size read of a restore. A copy with the
	// same generation and sizes is now a copy of the new tenant.
	e.after(t, restoreSizeSQL, func() {
		e.Exec(t, `UPDATE plumbline.org SET tenant_id = 't2' WHERE id = $1`, job.OrgID)
	})
	expect(t, e.do(req{method: http.MethodGet, path: PathRepoCache, token: job.Token}), 404, apierr.CodeRepoCacheNotFound)
}

// Spec 6.3 rule I9, Spec 4.2.2: the upload and the tenant change of App
// Sync do not race. App Sync locks the repo rows of the organization
// before it deletes their repo_cache rows and writes the new tenant; the
// write transaction of the upload locks the repo row FOR SHARE before it
// reads the tenant. An upload whose write starts while App Sync holds the
// lock waits, reads the new tenant after the commit and gets 409; nothing
// is stored. (The other order, an upload that commits first and App Sync
// that deletes its row, is TestTenantMoveWaitsForUpload in appsync.)
func TestRepoCacheUploadWaitsForTenantMove(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	job := e.ActiveJob(t, "racingorg/app")
	e.Exec(t, `INSERT INTO plumbline.tenant (id) VALUES ('t2') ON CONFLICT (id) DO NOTHING`)

	move, err := dbtest.Conn(t, e.URL).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = move.Rollback(ctx) }()
	for _, q := range []string{
		`SELECT id FROM plumbline.repo WHERE org_id = $1 ORDER BY id FOR NO KEY UPDATE`,
		`DELETE FROM plumbline.repo_cache c USING plumbline.repo r WHERE c.repo_id = r.id AND r.org_id = $1`,
		`UPDATE plumbline.org SET tenant_id = 't2' WHERE id = $1`,
	} {
		if _, err := move.Exec(ctx, q, job.OrgID); err != nil {
			t.Fatal(err)
		}
	}

	body := cacheFile(job.FullName, 1, "p")
	uploaded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		hr := httptest.NewRequest(http.MethodPut, PathRepoCache, bytes.NewReader(body))
		hr.Header.Set("Authorization", "Bearer "+job.Token)
		hr.Header.Set(HeaderContentSHA256, sha(body))
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, hr)
		uploaded <- w
	}()
	for deadline := time.Now().Add(10 * time.Second); e.Int(t, `SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FROM plumbline.repo%FOR SHARE%'`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("timeout: the upload does not wait for the lock of the tenant move")
		}
		select {
		case w := <-uploaded:
			t.Fatalf("the upload did not wait for the tenant move: %d %s", w.Code, w.Body.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expect(t, <-uploaded, 409, apierr.CodeAttemptNotActive)
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 0 {
		t.Errorf("an upload of the old tenant stored %d rows after the move", n)
	}
}
