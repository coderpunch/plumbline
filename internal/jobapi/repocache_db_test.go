package jobapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/logstore"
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

// Spec 3.2.10: PostgreSQL does not compress a repository cache again. A
// restore reads the stored copy in parts. For a value that PostgreSQL
// compressed, the read of each part starts at the first byte again, so the
// time of a restore grows with the square of the size, and the restore
// holds a connection of the pool for that time. The job selects the content.
func TestCacheIsNotCompressedAgain(t *testing.T) {
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/words")
	file := hostileCache{end: "}", fill: longText(`,"payload":"`, words, `"`)}.file(j.FullName, 1<<20)
	expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")
	const compressed = ` WHERE pg_column_compression(data) IS NOT NULL`
	if e.Int(t, `SELECT count(*) FROM plumbline.repo_cache`+compressed) != 0 {
		t.Error("PostgreSQL compressed the stored copy")
	}
	// The content is hostile: a column with the default storage compresses it.
	e.Exec(t, `CREATE TEMP TABLE default_storage AS SELECT data FROM plumbline.repo_cache`)
	if e.Int(t, `SELECT count(*) FROM default_storage`+compressed) != 1 {
		t.Error("PostgreSQL does not compress the content of the test")
	}
	if w := e.do(req{method: http.MethodGet, path: PathRepoCache, token: j.Token}); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), file) {
		t.Errorf("restore: status %d, %d bytes", w.Code, w.Body.Len())
	}
}

// afterQuery calls do after each statement sql of its pool.
type afterQuery struct {
	sql string
	do  func()
}

func (a *afterQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, a, d.SQL)
}

func (a *afterQuery) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(a) == a.sql {
		a.do()
	}
}

// after calls do after each statement sql of the service.
func (e *tenv) after(t *testing.T, sql string, do func()) {
	t.Helper()
	cfg := e.API.Config()
	cfg.ConnConfig.Tracer = &afterQuery{sql, do}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.svc.pool = pool
}

// Spec 6.2, Spec 7.5: uploads or a roll back can remove the generation of a
// restore after its size read, for example while the restore waits for the
// memory budget. The restore then gives its memory back and tries again with
// the newest generation. It makes at most three tries.
func TestRestoreGenerationGoes(t *testing.T) {
	const budget = 200 << 20
	for changes := 1; changes <= 3; changes++ {
		t.Run(fmt.Sprint(changes), func(t *testing.T) {
			e := newEnvMemory(t, Limits{}, budget)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			j := e.ActiveJob(t, "coderpunch/generation-goes")
			file := cacheFile(j.FullName, 1, "p")
			expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")
			left := changes
			e.after(t, restoreSizeSQL, func() {
				if left > 0 {
					left--
					e.Exec(t, `UPDATE plumbline.repo_cache SET generation = generation + 1`)
				}
			})
			restore := func() error {
				rc, err := e.svc.GetRepoCache(ctx, identity(j))
				if err != nil {
					return err
				}
				defer rc.Close()
				if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, file) {
					t.Errorf("restore: %q, %v", got, err)
				}
				return nil
			}
			if err := restore(); (err != nil) != (changes == 3) || left != 0 {
				t.Errorf("restore: %v, %d changes left", err, left)
			}
			if !e.svc.uploadMem.TryAcquire(budget) {
				t.Fatal("a try of the restore keeps its memory")
			}
			e.svc.uploadMem.Release(budget)
			if err := restore(); err != nil {
				t.Errorf("the next restore: %v", err)
			}
		})
	}
}

// Spec 7.5: all parts of a restore come from one snapshot. Two uploads
// remove the generation after the first part; the restore still gives it.
func TestRestoreReadsOneSnapshot(t *testing.T) {
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/snapshot")
	file := hostileCaches[0].file(j.FullName, 3*logstore.PartSize)
	expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")
	parts := 0
	e.after(t, restorePartSQL, func() {
		if parts++; parts > 1 {
			return
		}
		for rev := 2; rev <= 3; rev++ {
			expect(t, e.put(PathRepoCache, j.Token, cacheFile(j.FullName, rev, "p"), nil), http.StatusNoContent, "")
		}
		if e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE generation = 1`) != 0 {
			t.Error("the generation of the restore is still there")
		}
	})
	if w := e.do(req{method: http.MethodGet, path: PathRepoCache, token: j.Token}); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), file) {
		t.Errorf("restore: status %d, %d bytes", w.Code, w.Body.Len())
	}
	if parts < 3 {
		t.Errorf("the restore read %d parts", parts)
	}
}
