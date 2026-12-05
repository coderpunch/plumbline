package apikey

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// storeEnv is a scratch database with a Store that logs in as
// plumbline_api (the grants of Spec 3.2) and a superuser connection for the
// checks.
type storeEnv struct {
	store *Store
	admin *pgx.Conn
	now   time.Time
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	u := dbtest.New(t)
	pool, err := pgxpool.New(context.Background(), dbtest.URLAs(t, u, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &storeEnv{admin: dbtest.Conn(t, u), now: time.Now().UTC().Truncate(time.Microsecond)}
	e.store = &Store{Pool: pool, Now: func() time.Time { return e.now }}
	return e
}

func (e *storeEnv) create(t *testing.T, name string, scopes []string, life time.Duration) (Record, Key) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rec, k, err := e.store.Create(ctx, tx, name, scopes, e.now.Add(life), "server-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return rec, k
}

func (e *storeEnv) revoke(t *testing.T, id string) (Record, bool, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rec, changed, err := e.store.Revoke(ctx, tx, id)
	if err == nil {
		err = tx.Commit(ctx)
	}
	return rec, changed, err
}

type auditRow struct {
	actor, kind, action, target, result, cause string
}

func (e *storeEnv) audit(t *testing.T) []auditRow {
	t.Helper()
	rows, err := e.admin.Query(context.Background(),
		`SELECT actor, actor_kind, action, coalesce(target, ''), result, coalesce(details->>'cause', '') FROM plumbline.audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (auditRow, error) {
		var a auditRow
		return a, r.Scan(&a.actor, &a.kind, &a.action, &a.target, &a.result, &a.cause)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Spec 8.3 "Format and storage", Spec 7.4: the row holds the SHA-256 of
// the secret and never the secret; the scopes are kept without duplicates
// in the order of the first occurrences; List is newest first and has no
// hash; Revoke is idempotent and an unknown id is ErrNotFound.
func TestStoreCreateListRevoke(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	rec, k := e.create(t, "ci", []string{"org:read@a", "system", "org:read@a"}, 24*time.Hour)
	if rec.ID != k.ID || rec.Name != "ci" || rec.CreatedBy != "server-secret" || !rec.CreatedAt.Equal(e.now) ||
		!rec.ExpiresAt.Equal(e.now.Add(24*time.Hour)) || rec.LastUsedAt != nil || rec.RevokedAt != nil ||
		!slices.Equal(rec.Scopes, []string{"org:read@a", "system"}) {
		t.Fatalf("record %+v", rec)
	}
	var hash []byte
	var all string
	if err := e.admin.QueryRow(ctx, `SELECT secret_hash, row_to_json(k)::text FROM plumbline.api_key k WHERE id = $1`, k.ID).Scan(&hash, &all); err != nil {
		t.Fatal(err)
	}
	if string(hash) != string(k.Hash[:]) || strings.Contains(all, k.Secret) {
		t.Fatal("the row must hold the SHA-256 of the secret and never the secret")
	}

	e.now = e.now.Add(time.Second)
	rec2, _ := e.create(t, "second", []string{"repo:write@a/b"}, time.Hour)
	list, err := e.store.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != rec2.ID || list[1].ID != rec.ID {
		t.Fatalf("list %+v %v", list, err)
	}

	tx, _ := e.store.Pool.Begin(ctx)
	if _, _, err := e.store.Create(ctx, tx, "bad", []string{"org:admin@a"}, e.now.Add(time.Hour), "x"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("bad scope: %v", err)
	}
	_ = tx.Rollback(ctx)

	r1, changed, err := e.revoke(t, rec.ID)
	if err != nil || !changed || r1.RevokedAt == nil || !r1.RevokedAt.Equal(e.now) {
		t.Fatalf("revoke %+v %v %v", r1, changed, err)
	}
	e.now = e.now.Add(time.Minute)
	r2, changed, err := e.revoke(t, rec.ID)
	if err != nil || changed || !r2.RevokedAt.Equal(*r1.RevokedAt) {
		t.Fatalf("second revoke %+v %v %v", r2, changed, err)
	}
	if _, _, err := e.revoke(t, "0123456789abcdef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

// Spec 8.3 "Check" and "Failure", Spec 8.2 step 2 (UT-12 M3 part): a good
// key gives its static scopes, actor api-key:<id>; an unknown, expired or
// revoked key and a wrong secret give 401 and one api-key.check-failed row
// with actor unknown, actor kind api-key and the cause; api-key:unknown is
// the target of an id without a row.
func TestCheckKey(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	_, good := e.create(t, "good", []string{"system", "repo:read@a/b"}, time.Hour)
	_, expired := e.create(t, "expired", []string{"org:read@a"}, time.Minute)
	_, revoked := e.create(t, "revoked", []string{"org:read@a"}, time.Hour)
	if _, _, err := e.revoke(t, revoked.ID); err != nil {
		t.Fatal(err)
	}

	p, err := e.store.CheckKey(ctx, good.ID, good.Secret)
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:" + good.ID, ActorKind: auth.KindAPIKey, System: true,
		Grants: []auth.Grant{{Scope: auth.ScopeRepoRead, Org: "a", Repo: "b"}}}
	if p.Kind != want.Kind || p.Subject != want.Subject || p.ActorKind != want.ActorKind || p.System != want.System ||
		!slices.Equal(p.Grants, want.Grants) || p.Platform != nil {
		t.Fatalf("principal %#v %+v", p, p.Grants)
	}
	if _, _, ok := auth.PlatformToken(p); ok {
		t.Fatal("a key never resolves platform RBAC (Spec 8.3)")
	}

	e.now = e.now.Add(time.Minute) // the expiry is now
	other, _ := Generate()
	for _, tc := range []struct {
		name, id, secret, target, cause string
	}{
		{"unknown id", "0123456789abcdef", good.Secret, TargetUnknown, CauseUnknown},
		{"wrong secret", good.ID, other.Secret, "api-key:" + good.ID, CauseSecret},
		{"expired", expired.ID, expired.Secret, "api-key:" + expired.ID, CauseExpired},
		{"revoked", revoked.ID, revoked.Secret, "api-key:" + revoked.ID, CauseRevoked},
		{"wrong secret of a revoked key", revoked.ID, other.Secret, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(e.audit(t))
			if p, err := e.store.CheckKey(ctx, tc.id, tc.secret); !errors.Is(err, auth.ErrUnauthenticated) || p != nil {
				t.Fatalf("%v %v", p, err)
			}
			rows := e.audit(t)
			if tc.target == "" { // the same target within one minute: no row (throttle)
				if len(rows) != before {
					t.Fatalf("rows %+v", rows[before:])
				}
				return
			}
			if len(rows) != before+1 {
				t.Fatalf("rows %+v", rows[before:])
			}
			got := rows[len(rows)-1]
			if got != (auditRow{"unknown", "api-key", "api-key.check-failed", tc.target, "denied", tc.cause}) {
				t.Fatalf("row %+v", got)
			}
		})
	}
	var details string
	if err := e.admin.QueryRow(ctx, `SELECT string_agg(details::text, ' ') FROM plumbline.audit_log`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{good.Secret, other.Secret, expired.Secret, revoked.Secret} {
		if strings.Contains(details, s) {
			t.Fatal("an audit row holds a secret")
		}
	}
}

// Spec 8.3 "Audit catalogue": at most one api-key.check-failed row each
// minute for each target, on all replicas together (the conditional
// INSERT); another target gets its own row; after one minute a new row.
func TestCheckFailedThrottle(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	_, k := e.create(t, "k", []string{"org:read@a"}, time.Hour)
	other, _ := Generate()
	second := &Store{Pool: e.store.Pool, Now: e.store.Now} // another replica
	for range 3 {
		_, _ = e.store.CheckKey(ctx, k.ID, other.Secret)
		_, _ = second.CheckKey(ctx, k.ID, other.Secret)
		_, _ = e.store.CheckKey(ctx, "fedcba9876543210", other.Secret)
	}
	rows := e.audit(t)
	if len(rows) != 2 || rows[0].target != "api-key:"+k.ID || rows[1].target != TargetUnknown {
		t.Fatalf("rows %+v", rows)
	}
	if _, err := e.admin.Exec(ctx, `UPDATE plumbline.audit_log SET at = at - interval '61 seconds'`); err != nil {
		t.Fatal(err)
	}
	_, _ = second.CheckKey(ctx, k.ID, other.Secret)
	if rows := e.audit(t); len(rows) != 3 || rows[2].target != "api-key:"+k.ID {
		t.Fatalf("rows after one minute %+v", rows)
	}
}

// Spec 8.3 "Audit catalogue": "at most one api-key.check-failed row each
// minute for each target ... The limit applies to all replicas together"
// also holds for checks that run at the same time (finding m3r2
// DCO-R2-03): many goroutines on two pools (two replicas) check random
// unknown ids and a wrong secret of one key at the same moment; each
// target gets exactly one row.
func TestCheckFailedThrottleConcurrent(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	_, k := e.create(t, "k", []string{"org:read@a"}, time.Hour)
	cfg, err := pgxpool.ParseConfig(e.store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	const conns = 16
	cfg.MaxConns = conns
	var replicas []*Store
	for range 2 {
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		replicas = append(replicas, &Store{Pool: pool, Now: e.store.Now})
	}
	// Warm both pools so that the goroutines do not wait on the dials.
	for _, r := range replicas {
		var held []*pgxpool.Conn
		for range conns {
			c, err := r.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, c)
		}
		for _, c := range held {
			c.Release()
		}
	}
	other, _ := Generate()
	for round := range 5 {
		if _, err := e.admin.Exec(ctx, `DELETE FROM plumbline.audit_log`); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 4 * conns {
			r := replicas[i%2]
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				id := k.ID
				if i%4 >= 2 {
					random, _ := Generate()
					id = random.ID // no row has it: api-key:unknown
				}
				if p, err := r.CheckKey(ctx, id, other.Secret); !errors.Is(err, auth.ErrUnauthenticated) || p != nil {
					t.Errorf("%v %v", p, err)
				}
			}()
		}
		close(start)
		wg.Wait()
		count := map[string]int{}
		for _, row := range e.audit(t) {
			count[row.target]++
		}
		if count["api-key:"+k.ID] != 1 || count[TargetUnknown] != 1 || len(count) != 2 {
			t.Fatalf("round %d: rows per target %v, want exactly one each", round, count)
		}
	}
}

// Spec 8.3 "Audit catalogue" (api-key.check-failed: "A failed check of a
// plb_ value", api-key:unknown for an ID that has no row), Spec 8.2 step 2:
// a plb_ value of the wrong form reaches the store as the id "" and gives
// 401 with one api-key:unknown row with the cause unknown each minute,
// shared with the well-formed unknown ids.
func TestCheckKeyMalformed(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	for range 3 {
		if p, err := e.store.CheckKey(ctx, "", ""); !errors.Is(err, auth.ErrUnauthenticated) || p != nil {
			t.Fatalf("%v %v", p, err)
		}
	}
	_, _ = e.store.CheckKey(ctx, "fedcba9876543210", "x")
	rows := e.audit(t)
	want := auditRow{"unknown", "api-key", "api-key.check-failed", TargetUnknown, "denied", CauseUnknown}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows %+v", rows)
	}
	if _, err := e.admin.Exec(ctx, `UPDATE plumbline.audit_log SET at = at - interval '61 seconds'`); err != nil {
		t.Fatal(err)
	}
	_, _ = e.store.CheckKey(ctx, "", "")
	if rows := e.audit(t); len(rows) != 2 || rows[1] != want {
		t.Fatalf("rows after one minute %+v", rows)
	}
}

// Spec 7.2 (500 for "Any internal fault"), Spec 8.1 (401 only for a
// credential that Plumbline cannot verify): stored scopes that do not
// match the grammar are a fault, not a refusal, and write no audit row.
func TestCheckKeyBadStoredScopes(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	_, k := e.create(t, "k", []string{"org:read@a"}, time.Hour)
	if _, err := e.admin.Exec(ctx, `UPDATE plumbline.api_key SET scopes = '{"bogus"}' WHERE id = $1`, k.ID); err != nil {
		t.Fatal(err)
	}
	p, err := e.store.CheckKey(ctx, k.ID, k.Secret)
	if err == nil || p != nil || errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("%v %v", p, err)
	}
	if !strings.Contains(err.Error(), k.ID) || strings.Contains(err.Error(), k.Secret) {
		t.Fatalf("error %q: want the key id, never the secret", err)
	}
	if rows := e.audit(t); len(rows) != 0 {
		t.Fatalf("rows %+v", rows)
	}
}

// Spec 8.3 "last_used_at": a good check writes it at most one time each
// minute for each key, on all replicas together.
func TestLastUsedThrottle(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	_, k := e.create(t, "k", []string{"org:read@a"}, time.Hour)
	lastUsed := func() *time.Time {
		var v *time.Time
		if err := e.admin.QueryRow(ctx, `SELECT last_used_at FROM plumbline.api_key WHERE id = $1`, k.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if _, err := e.store.CheckKey(ctx, k.ID, k.Secret); err != nil {
		t.Fatal(err)
	}
	first := lastUsed()
	if first == nil {
		t.Fatal("last_used_at not written")
	}
	if _, err := e.store.CheckKey(ctx, k.ID, k.Secret); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); !got.Equal(*first) {
		t.Fatalf("last_used_at written again within one minute: %v, %v", got, first)
	}
	if _, err := e.admin.Exec(ctx, `UPDATE plumbline.api_key SET last_used_at = last_used_at - interval '61 seconds'`); err != nil {
		t.Fatal(err)
	}
	moved := lastUsed()
	if _, err := e.store.CheckKey(ctx, k.ID, k.Secret); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); !got.After(*moved) {
		t.Fatalf("last_used_at not written after one minute: %v", got)
	}
	recs, err := e.store.List(ctx)
	if err != nil || recs[0].LastUsedAt == nil {
		t.Fatalf("List lastUsedAt %+v %v", recs, err)
	}
}
