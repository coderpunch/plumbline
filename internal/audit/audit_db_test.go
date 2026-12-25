package audit

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

// newDB is a scratch database with a pool that logs in as plumbline_api
// (the audit_log grants of Spec 3.2: SELECT, INSERT) and a superuser
// connection for the checks.
func newDB(t *testing.T) (*pgxpool.Pool, *pgx.Conn) {
	t.Helper()
	u := dbtest.New(t)
	pool, err := pgxpool.New(context.Background(), dbtest.URLAs(t, u, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, dbtest.Conn(t, u)
}

func count(t *testing.T, c *pgx.Conn, where string, args ...any) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), "SELECT count(*) FROM plumbline.audit_log WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Spec 8.3 "Audit catalogue": Insert writes one row with the columns of
// the row, a NULL target for "", and details as a JSON object; in a
// transaction the row commits with the action (rollback: no row).
func TestInsertDB(t *testing.T) {
	pool, admin := newDB(t)
	ctx := context.Background()
	r := Row{Actor: "github:7", ActorKind: "github", Action: ActionAccountLink, Target: SessionTarget("oidc:https://i#s"),
		Result: ResultOK, Details: map[string]any{"platformLogin": "alice"}}
	if err := Insert(ctx, pool, r); err != nil {
		t.Fatal(err)
	}
	var actor, kind, action, target, result, login string
	if err := admin.QueryRow(ctx, `SELECT actor, actor_kind, action, target, result, details->>'platformLogin'
		FROM plumbline.audit_log`).Scan(&actor, &kind, &action, &target, &result, &login); err != nil {
		t.Fatal(err)
	}
	if actor != "github:7" || kind != "github" || action != ActionAccountLink || target != "session:oidc:https://i#s" ||
		result != ResultOK || login != "alice" {
		t.Fatalf("row = %s %s %s %s %s %s", actor, kind, action, target, result, login)
	}
	if err := Insert(ctx, pool, Row{Actor: "unknown", ActorKind: "oidc", Action: ActionSessionDelete, Result: ResultFailed}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, admin, "action = $1 AND target IS NULL AND details = '{}'::jsonb", ActionSessionDelete); n != 1 {
		t.Fatalf("NULL target rows = %d", n)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Insert(ctx, tx, Row{Actor: "a", ActorKind: "oidc", Action: ActionSessionSignOut, Result: ResultOK}); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	if n := count(t, admin, "action = $1", ActionSessionSignOut); n != 0 {
		t.Fatalf("rolled back rows = %d", n)
	}
}

// Spec 8.3 (ADR-038, Design choice: M4 Q-26): at most one denied
// session.sign-in row each minute for each target and cause; a NULL target
// counts as one target; another cause or another target writes its own
// row; parallel writers on several connections write exactly one row (the
// lock form of api-key.check-failed).
func TestInsertLimitedDB(t *testing.T) {
	pool, admin := newDB(t)
	ctx := context.Background()
	row := func(target, cause string) Row {
		return Row{Actor: "unknown", ActorKind: "oidc", Action: ActionSessionSignIn, Target: target, Result: ResultDenied,
			Details: map[string]any{"mode": "oidc", "cause": cause}}
	}
	steps := []struct {
		r    Row
		want bool
	}{
		{row("", CauseState), true},
		{row("", CauseState), false},
		{row("", CauseNonce), true},
		{row(SessionTarget("oidc:https://i#s"), CauseState), true},
		{row(SessionTarget("oidc:https://i#s"), CauseState), false},
		{row(SessionTarget("oidc:https://i#t"), CauseState), true},
	}
	for i, s := range steps {
		got, err := InsertLimited(ctx, pool, s.r)
		if err != nil || got != s.want {
			t.Fatalf("step %d: InsertLimited = %v, %v; want %v", i, got, err, s.want)
		}
	}
	if n := count(t, admin, "action = $1", ActionSessionSignIn); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}
	// An older row does not hold the limit.
	if _, err := admin.Exec(ctx, `UPDATE plumbline.audit_log SET at = now() - interval '61 seconds'`); err != nil {
		t.Fatal(err)
	}
	if got, err := InsertLimited(ctx, pool, row("", CauseState)); err != nil || !got {
		t.Fatalf("after a minute: %v, %v", got, err)
	}
	// Flood: parallel writers of one (action, target, cause).
	const n = 16
	var wg sync.WaitGroup
	wrote := make(chan bool, n)
	for range n {
		wg.Go(func() {
			ok, err := InsertLimited(ctx, pool, row(SessionTarget("flood"), CauseIDToken))
			if err != nil {
				t.Error(err)
			}
			wrote <- ok
		})
	}
	wg.Wait()
	close(wrote)
	got := 0
	for ok := range wrote {
		if ok {
			got++
		}
	}
	if got != 1 || count(t, admin, "target = 'session:flood'") != 1 {
		t.Fatalf("parallel writers wrote %d rows", got)
	}
	if _, err := InsertLimited(ctx, pool, Row{Actor: "x", ActorKind: "nobody", Action: ActionSessionSignIn, Result: ResultDenied}); err == nil {
		t.Fatal("an invalid row was written")
	}
}

func TestSessionTarget(t *testing.T) {
	if got := SessionTarget("github:7"); got != "session:github:7" {
		t.Fatal(got)
	}
}
