package jobapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

// Spec 3.8.4 data-safety rule 1 (ADR-036), Spec 7.4: a roll back locks the
// repo row FOR UPDATE and deletes the newest generation. An upload whose
// write transaction starts while the roll back holds the lock waits at its
// FOR SHARE of the repo row (the tenant check of Spec 6.3 rule I9), before
// it reads the stored copies, and inserts after the commit of the roll
// back. Its trim keeps the newest two rows: the copy that the roll back
// made current stays as the previous copy (DS-3, IT-09 extension).
func TestRollbackDuringUploadKeepsNewestTwo(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	job := e.ActiveJob(t, "coderpunch/rollbackrace")
	for rev := 1; rev <= 2; rev++ {
		b := cacheFile(job.FullName, rev, "p")
		expect(t, e.put(PathRepoCache, job.Token, b, map[string]string{HeaderContentSHA256: sha(b)}), 204, "")
	}

	// The roll back of Spec 7.4: lock the repo row, delete the newest generation.
	rollback, err := dbtest.Conn(t, e.URL).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rollback.Rollback(ctx) }()
	if _, err := rollback.Exec(ctx, `SELECT id FROM plumbline.repo WHERE id = $1 FOR UPDATE`, job.RepoID); err != nil {
		t.Fatal(err)
	}
	if _, err := rollback.Exec(ctx, `DELETE FROM plumbline.repo_cache WHERE repo_id = $1 AND generation = 2`, job.RepoID); err != nil {
		t.Fatal(err)
	}

	body := cacheFile(job.FullName, 3, "q")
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
 WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FROM plumbline.repo WHERE id = $1 FOR SHARE%'`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("timeout: the upload does not wait for the lock of the roll back")
		}
		select {
		case w := <-uploaded:
			t.Fatalf("the upload did not wait for the roll back: %d %s", w.Code, w.Body.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := rollback.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if w := <-uploaded; w.Code != http.StatusNoContent {
		t.Fatalf("upload %d %s", w.Code, w.Body.String())
	}
	// Generation 1 (current after the roll back) stays as the previous copy;
	// the upload reads the copies after the roll back and is generation 2.
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1 AND generation IN (1, 2)`, job.RepoID); n != 2 {
		t.Fatalf("generations 1 and 2: %d rows", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 2 {
		t.Fatalf("%d rows, want 2", n)
	}
	rc, err := e.svc.GetRepoCache(ctx, JobIdentity{JobID: job.ID.String(), Attempt: 1, RepoID: job.RepoID, FullName: job.FullName, TenantID: "default"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != string(body) {
		t.Fatalf("restore %s", got)
	}
}

// Spec 7.5 (memory budget of the restore), Spec 3.8.4: the data read of a
// restore takes the generation only with the sizes that the restore
// reserved. A generation number that a roll back and a new upload reused
// with other sizes gives no row, so the restore reads the sizes again
// instead of a body above its reservation (DS-3).
func TestRestoreReadsOnlyTheReservedSizes(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	job := e.ActiveJob(t, "coderpunch/restoresize")
	b := cacheFile(job.FullName, 1, "p")
	expect(t, e.put(PathRepoCache, job.Token, b, map[string]string{HeaderContentSHA256: sha(b)}), 204, "")
	raw := e.Int(t, `SELECT raw_size_bytes FROM plumbline.repo_cache WHERE repo_id = $1 AND generation = 1`, job.RepoID)
	size := e.Int(t, `SELECT size_bytes FROM plumbline.repo_cache WHERE repo_id = $1 AND generation = 1`, job.RepoID)
	id := JobIdentity{JobID: job.ID.String(), Attempt: 1, RepoID: job.RepoID, FullName: job.FullName, TenantID: "default"}
	for _, tc := range []struct {
		raw, size int64
		ok        bool
	}{
		{raw, size, true},
		{raw - 1, size, false},
		{raw, size - 1, false},
	} {
		r, err := e.svc.restore(ctx, id, 1, tc.raw, tc.size)
		switch {
		case tc.ok && (err != nil || r.Len() != len(b)):
			t.Fatalf("sizes %d/%d: %v", tc.raw, tc.size, err)
		case !tc.ok && !errors.Is(err, pgx.ErrNoRows):
			t.Fatalf("sizes %d/%d: %v, want no row", tc.raw, tc.size, err)
		}
	}
}
