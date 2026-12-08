package uiauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// testClock is a settable clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newDBStore is a DBStore on a scratch database that logs in as
// plumbline_api (the grants of Spec 3.2), with a superuser connection for
// the checks.
func newDBStore(t *testing.T, k Sealer) (*DBStore, *pgxpool.Pool, *pgx.Conn, *testClock) {
	t.Helper()
	u := dbtest.New(t)
	pool, err := pgxpool.New(context.Background(), dbtest.URLAs(t, u, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	clk := &testClock{t: time.Now().UTC().Truncate(time.Microsecond)}
	return NewDBStore(pool, k, clk.Now), pool, dbtest.Conn(t, u), clk
}

type auditRow struct {
	actor, kind, action, target, result string
	details                             map[string]any
}

func auditRows(t *testing.T, c *pgx.Conn) []auditRow {
	t.Helper()
	rows, err := c.Query(context.Background(),
		`SELECT actor, actor_kind, action, COALESCE(target, ''), result, details FROM plumbline.audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		var d []byte
		if err := rows.Scan(&r.actor, &r.kind, &r.action, &r.target, &r.result, &d); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(d, &r.details); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func countSessions(t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM plumbline.ui_session`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Spec 8.5 "Sessions", Spec 8.7 "Cookies" and "CSRF", Spec 8.3: Create
// stores id_hash = HMAC of the cookie (the cookie value is not in the
// database), csrf_hash = SHA-256 of the derived token, and writes
// session.sign-in ok; a new sign-in deletes the row of the presented
// cookie in the same transaction (Design choice: M4 Q-28, ADR-038).
func TestDBStoreCreateLookup(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, clk := newDBStore(t, k)
	exp := clk.Now().Add(12 * time.Hour)
	c1, s1, err := st.Create(ctx, NewSession{Mode: auth.ActorKindOIDC, Subject: "oidc:https://idp#a", DisplayName: "alice",
		Groups: []string{"k8s-admins"}, Roles: []string{auth.RoleAdmin}, ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s1.IDHash, k.IDHash(c1)) {
		t.Fatal("the session id_hash is not the HMAC of the cookie")
	}
	var stored, csrf []byte
	var dump string
	if err := c.QueryRow(ctx, `SELECT id_hash, csrf_hash, row_to_json(s)::text FROM plumbline.ui_session s`).Scan(&stored, &csrf, &dump); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, k.IDHash(c1)) || !bytes.Equal(csrf, CSRFHash(k.CSRFToken(c1))) {
		t.Fatal("id_hash or csrf_hash is not the derivation of Spec 8.5/8.7")
	}
	if strings.Contains(dump, c1) || strings.Contains(dump, k.CSRFToken(c1)) {
		t.Fatal("the cookie value or the CSRF token is in the database")
	}
	got, tok, gotCSRF, err := st.Lookup(ctx, c1)
	if err != nil || tok != nil || !bytes.Equal(gotCSRF, csrf) {
		t.Fatalf("Lookup = %v %v %v", got, tok, err)
	}
	if got.Mode != "oidc" || got.Subject != "oidc:https://idp#a" || got.DisplayName != "alice" ||
		got.Groups[0] != "k8s-admins" || got.Roles[0] != auth.RoleAdmin || !got.ExpiresAt.Equal(exp) || got.HasPlatformToken {
		t.Fatalf("Lookup = %+v", got)
	}

	// A new sign-in with the cookie of c1: new ID, the old row is gone.
	c2, _, err := st.Create(ctx, NewSession{Mode: auth.ActorKindOIDC, Subject: "oidc:https://idp#a", ExpiresAt: exp, ReplaceCookie: c1})
	if err != nil || c2 == c1 {
		t.Fatal(err)
	}
	if _, _, _, err := st.Lookup(ctx, c1); !errors.Is(err, ErrNoSession) {
		t.Fatal("the row of the presented cookie survived the sign-in")
	}
	if n := countSessions(t, c); n != 1 {
		t.Fatalf("%d rows", n)
	}

	// Spec 8.5: the lifetime is absolute; expires_at ends the session.
	clk.Add(12*time.Hour + time.Second)
	if _, _, _, err := st.Lookup(ctx, c2); !errors.Is(err, ErrNoSession) {
		t.Fatal("an expired session is valid")
	}
	clk.Add(-12*time.Hour - time.Second)

	// Spec 8.5: a new session key ends all sessions.
	other := NewDBStore(st.pool, newTestKeys(t, hexKey(5), hexKey(2)), clk.Now)
	if _, _, _, err := other.Lookup(ctx, c2); !errors.Is(err, ErrNoSession) {
		t.Fatal("another session key finds the session")
	}

	rows := auditRows(t, c)
	if len(rows) != 2 {
		t.Fatalf("audit rows %+v", rows)
	}
	for _, r := range rows {
		if r.actor != "oidc:https://idp#a" || r.kind != "oidc" || r.action != audit.ActionSessionSignIn ||
			r.target != "session:oidc:https://idp#a" || r.result != "ok" || r.details["mode"] != "oidc" || len(r.details) != 1 {
			t.Errorf("audit row %+v", r)
		}
	}
}

// Spec 8.5 mode github: the token is sealed with AES-256-GCM, bound to
// id_hash; platform_login holds the login (M4 critic C-16); the two-line
// key file decrypts with line 2; a key that no line matches and a value
// copied to another row give a nil token with HasPlatformToken.
func TestDBStoreToken(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, clk := newDBStore(t, k)
	exp := clk.Now().Add(time.Hour)
	td := PlatformTokenData{Token: "ghu_secret_value", Expiry: exp, UserID: 7, Login: "octo"}
	cg, sg, err := st.Create(ctx, NewSession{Mode: auth.ActorKindGitHub, Subject: "github:7", DisplayName: "octo", Token: &td, ExpiresAt: exp})
	if err != nil || !sg.HasPlatformToken || sg.PlatformLogin != "octo" {
		t.Fatalf("Create = %+v %v", sg, err)
	}
	var login, dump string
	if err := c.QueryRow(ctx, `SELECT platform_login, row_to_json(s)::text FROM plumbline.ui_session s`).Scan(&login, &dump); err != nil {
		t.Fatal(err)
	}
	if login != "octo" || strings.Contains(dump, "ghu_secret_value") {
		t.Fatalf("platform_login %q; token in the row: %v", login, strings.Contains(dump, "ghu_"))
	}
	_, tok, _, err := st.Lookup(ctx, cg)
	if err != nil || tok == nil || tok.Token != "ghu_secret_value" || tok.UserID != 7 || !tok.Expiry.Equal(exp) {
		t.Fatalf("Lookup token = %v %v", tok, err)
	}
	// Two-line rotation: new key in line 1, old key in line 2.
	rot := NewDBStore(st.pool, newTestKeys(t, hexKey(1), hexKey(3), hexKey(2)), clk.Now)
	if _, tok, _, err := rot.Lookup(ctx, cg); err != nil || tok == nil {
		t.Fatalf("line 2 does not decrypt: %v %v", tok, err)
	}
	// No line matches: the session is found, the token is not.
	bad := NewDBStore(st.pool, newTestKeys(t, hexKey(1), hexKey(4)), clk.Now)
	if s, tok, _, err := bad.Lookup(ctx, cg); err != nil || tok != nil || !s.HasPlatformToken {
		t.Fatalf("undecryptable token: %+v %v %v", s, tok, err)
	}
	// A value copied to another row does not decrypt there.
	c2, _, err := st.Create(ctx, NewSession{Mode: auth.ActorKindGitHub, Subject: "github:8", ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `UPDATE plumbline.ui_session SET platform_token_enc = (SELECT platform_token_enc FROM plumbline.ui_session WHERE id_hash = $1) WHERE id_hash = $2`,
		k.IDHash(cg), k.IDHash(c2)); err != nil {
		t.Fatal(err)
	}
	if s, tok, _, err := st.Lookup(ctx, c2); err != nil || tok != nil || !s.HasPlatformToken {
		t.Fatalf("copied token row: %+v %v %v", s, tok, err)
	}
}

// Spec 8.5 "GitHub account link" and Spec 8.7: the link sets a new
// id_hash, csrf_hash and the token in one UPDATE (the old cookie stops
// working) and writes account.link; unlink removes the token and writes
// account.unlink with platformLogin (and cause when Plumbline removed it).
func TestDBStoreLinkUnlink(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, clk := newDBStore(t, k)
	exp := clk.Now().Add(time.Hour)
	c1, s1, err := st.Create(ctx, NewSession{Mode: auth.ActorKindGateway, Subject: "oidc:i#g", ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := st.SetToken(ctx, s1.IDHash, PlatformTokenData{Token: "ghu_l", UserID: 9, Login: "linker"})
	if err != nil || c2 == c1 {
		t.Fatal(err)
	}
	if _, _, _, err := st.Lookup(ctx, c1); !errors.Is(err, ErrNoSession) {
		t.Fatal("the old cookie stays valid after the link")
	}
	s2, tok, csrf, err := st.Lookup(ctx, c2)
	if err != nil || tok == nil || tok.Login != "linker" || s2.PlatformLogin != "linker" || !bytes.Equal(csrf, CSRFHash(k.CSRFToken(c2))) {
		t.Fatalf("after link: %+v %v %v", s2, tok, err)
	}
	if !s2.ExpiresAt.Equal(exp) {
		t.Fatal("the link changed expires_at")
	}
	if _, err := st.SetToken(ctx, s1.IDHash, PlatformTokenData{Token: "x"}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("link of a gone row: %v", err)
	}
	if err := st.ClearToken(ctx, s2.IDHash, ""); err != nil {
		t.Fatal(err)
	}
	if s3, tok, _, _ := st.Lookup(ctx, c2); tok != nil || s3.HasPlatformToken || s3.PlatformLogin != "" {
		t.Fatalf("after unlink: %+v %v", s3, tok)
	}
	// Spec 8.3 account.unlink (details platformLogin), Spec 8.5: a second
	// unlink finds no stored token; it removes nothing and writes no row
	// (the list of audit rows below has one unlink here).
	if err := st.ClearToken(ctx, s2.IDHash, ""); err != nil {
		t.Fatalf("unlink without a link: %v", err)
	}
	if err := st.ClearToken(ctx, []byte("no such row"), ""); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unlink of a gone row: %v", err)
	}
	_, _ = st.SetToken(ctx, s2.IDHash, PlatformTokenData{Token: "ghu_m", UserID: 9, Login: "linker"})
	var id []byte
	_ = c.QueryRow(ctx, `SELECT id_hash FROM plumbline.ui_session`).Scan(&id)
	if err := st.ClearToken(ctx, id, audit.CauseTokenRefused); err != nil {
		t.Fatal(err)
	}
	rows := auditRows(t, c)
	want := []struct {
		action string
		d      map[string]any
	}{
		{audit.ActionSessionSignIn, map[string]any{"mode": "gateway"}},
		{audit.ActionAccountLink, map[string]any{"platformLogin": "linker"}},
		{audit.ActionAccountUnlink, map[string]any{"platformLogin": "linker"}},
		{audit.ActionAccountLink, map[string]any{"platformLogin": "linker"}},
		{audit.ActionAccountUnlink, map[string]any{"platformLogin": "linker", "cause": "token-refused"}},
	}
	if len(rows) != len(want) {
		t.Fatalf("audit rows %+v", rows)
	}
	for i, w := range want {
		r := rows[i]
		js, _ := json.Marshal(r.details)
		wj, _ := json.Marshal(w.d)
		if r.action != w.action || string(js) != string(wj) || r.actor != "oidc:i#g" || r.kind != "gateway" ||
			r.target != "session:oidc:i#g" || r.result != "ok" {
			t.Errorf("row %d = %+v, want %s %s", i, r, w.action, wj)
		}
	}
}

// Spec 8.5 session table: last_seen_at at most one time each minute;
// mode gateway: groups and roles only when they differ (M4 Q-30).
func TestDBStoreTouchAndGroups(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, clk := newDBStore(t, k)
	start := clk.Now()
	ck, s, err := st.Create(ctx, NewSession{Mode: auth.ActorKindGateway, Subject: "oidc:i#t", Groups: []string{"a"},
		Roles: []string{auth.RoleViewer}, ExpiresAt: start.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	xmin := func() string {
		var x string
		if err := c.QueryRow(ctx, `SELECT xmin::text FROM plumbline.ui_session`).Scan(&x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	x0 := xmin()
	if err := st.Touch(ctx, s.IDHash, start.Add(59*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateGroups(ctx, s.IDHash, []string{"a"}, []string{auth.RoleViewer}); err != nil {
		t.Fatal(err)
	}
	if xmin() != x0 {
		t.Fatal("Touch within a minute or UpdateGroups without a change wrote the row")
	}
	_ = st.Touch(ctx, s.IDHash, start.Add(time.Minute))
	_ = st.UpdateGroups(ctx, s.IDHash, []string{"b"}, []string{auth.RoleAdmin})
	got, _, _, _ := st.Lookup(ctx, ck)
	if !got.LastSeenAt.Equal(start.Add(time.Minute)) || got.Groups[0] != "b" || got.Roles[0] != auth.RoleAdmin {
		t.Fatalf("after Touch/UpdateGroups: %+v", got)
	}
}

// Spec 8.3 (ADR-038, M4 critic C-6): sign-out writes session.sign-out
// {mode}; the Sessions screen writes session.delete ok, failed (unknown
// handle, target NULL) or denied (no system), all without code; a session
// that Plumbline ends writes session.sign-out {mode, cause}; Remove writes
// nothing.
func TestDBStoreDeleteRows(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, clk := newDBStore(t, k)
	exp := clk.Now().Add(time.Hour)
	mk := func(subject, mode string) *auth.Session {
		_, s, err := st.Create(ctx, NewSession{Mode: mode, Subject: subject, ExpiresAt: exp})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b, g, r := mk("oidc:i#a", "oidc"), mk("oidc:i#b", "oidc"), mk("github:5", "github"), mk("oidc:i#r", "oidc")
	self := &auth.Principal{Subject: "oidc:i#a", ActorKind: "oidc"}
	admin := &auth.Principal{Subject: "oidc:i#admin", ActorKind: "gateway"}
	viewer := &auth.Principal{Subject: "oidc:i#v", ActorKind: "oidc"}
	if err := st.Delete(ctx, a.IDHash, self, audit.ActionSessionSignOut); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(ctx, a.IDHash, self, audit.ActionSessionSignOut); !errors.Is(err, ErrNoSession) {
		t.Fatal("a second sign-out found the row")
	}
	if err := st.DenyDelete(ctx, b.IDHash, viewer); err != nil {
		t.Fatal(err)
	}
	if err := st.DenyDelete(ctx, []byte("nope"), viewer); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(ctx, b.IDHash, admin, audit.ActionSessionDelete); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(ctx, b.IDHash, admin, audit.ActionSessionDelete); !errors.Is(err, ErrNoSession) {
		t.Fatal("delete of a gone row")
	}
	if err := st.EndSession(ctx, g.IDHash, audit.CauseTokenDecrypt); err != nil {
		t.Fatal(err)
	}
	if err := st.EndSession(ctx, g.IDHash, audit.CauseTokenDecrypt); !errors.Is(err, ErrNoSession) {
		t.Fatal("EndSession of a gone row")
	}
	if err := st.Remove(ctx, r.IDHash); err != nil {
		t.Fatal(err)
	}
	if n := countSessions(t, c); n != 0 {
		t.Fatalf("%d rows left", n)
	}
	want := []auditRow{
		{"oidc:i#a", "oidc", audit.ActionSessionSignOut, "session:oidc:i#a", "ok", map[string]any{"mode": "oidc"}},
		{"oidc:i#v", "oidc", audit.ActionSessionDelete, "session:oidc:i#b", "denied", map[string]any{}},
		{"oidc:i#v", "oidc", audit.ActionSessionDelete, "", "denied", map[string]any{}},
		{"oidc:i#admin", "gateway", audit.ActionSessionDelete, "session:oidc:i#b", "ok", map[string]any{}},
		{"oidc:i#admin", "gateway", audit.ActionSessionDelete, "", "failed", map[string]any{}},
		{"github:5", "github", audit.ActionSessionSignOut, "session:github:5", "ok", map[string]any{"mode": "github", "cause": "token-decrypt"}},
	}
	rows := auditRows(t, c)[4:] // after the four sign-in rows
	if len(rows) != len(want) {
		t.Fatalf("audit rows %+v", rows)
	}
	for i, w := range want {
		g := rows[i]
		gj, _ := json.Marshal(g.details)
		wj, _ := json.Marshal(w.details)
		if g.actor != w.actor || g.kind != w.kind || g.action != w.action || g.target != w.target || g.result != w.result || string(gj) != string(wj) {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
	}
}

// Spec 8.6 Sessions screen and Spec 7.2: the list has the sessions that
// did not expire, newest first, with an opaque keyset cursor; Count is
// plumbline_ui_sessions (Spec 10.4.4).
func TestDBStoreListCount(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, _, clk := newDBStore(t, k)
	for i := range 5 {
		clk.Add(time.Second)
		exp := clk.Now().Add(time.Hour)
		if i == 0 {
			exp = clk.Now().Add(time.Minute) // expires first
		}
		if _, _, err := st.Create(ctx, NewSession{Mode: "oidc", Subject: "oidc:i#" + string(rune('a'+i)), ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
	}
	clk.Add(2 * time.Minute)
	if n, err := st.Count(ctx); err != nil || n != 4 {
		t.Fatalf("Count = %d %v", n, err)
	}
	var subjects []string
	cursor := ""
	for range 3 {
		page, next, err := st.List(ctx, cursor, 3)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range page {
			subjects = append(subjects, s.Subject)
		}
		if cursor = next; cursor == "" {
			break
		}
	}
	if strings.Join(subjects, ",") != "oidc:i#e,oidc:i#d,oidc:i#c,oidc:i#b" {
		t.Fatalf("List = %v", subjects)
	}
	for _, bad := range []string{"x", "%%", "MTIz"} {
		if _, _, err := st.List(ctx, bad, 3); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("cursor %q: err = %v", bad, err)
		}
	}
}

// Spec 8.3 (ADR-038): at most one denied session.sign-in row each minute
// for each target and cause, on all replicas together; a NULL target
// counts as one target. Sixteen parallel writers give one row.
func TestDBStoreAuditDeniedFlood(t *testing.T) {
	ctx := context.Background()
	k := newTestKeys(t, hexKey(1), hexKey(2))
	st, _, c, _ := newDBStore(t, k)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := st.AuditDenied(ctx, "oidc", audit.CauseState, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	_ = st.AuditDenied(ctx, "oidc", audit.CauseNonce, "")
	_ = st.AuditDenied(ctx, "oidc", audit.CauseState, "oidc:i#x")
	_ = st.AuditDenied(ctx, "oidc", audit.CauseState, "oidc:i#x")
	rows := auditRows(t, c)
	if len(rows) != 3 {
		t.Fatalf("audit rows %+v", rows)
	}
	for _, r := range rows {
		if r.actor != "unknown" || r.kind != "oidc" || r.action != audit.ActionSessionSignIn || r.result != "denied" || r.details["mode"] != "oidc" {
			t.Errorf("row %+v", r)
		}
	}
	if rows[0].target != "" || rows[0].details["cause"] != "state" || rows[2].target != "session:oidc:i#x" {
		t.Errorf("rows %+v", rows)
	}
}
