package uiauthtest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// Spec 8.5 (id_hash) and Spec 8.7 (CSRF token): the fixed-key Sealer uses
// the formulas of the spec.
func TestSealerHashes(t *testing.T) {
	s := NewSealer(3)
	m := hmac.New(sha256.New, s.SessionKey[:])
	m.Write([]byte("cookie"))
	if !bytes.Equal(s.IDHash("cookie"), m.Sum(nil)) {
		t.Fatal("IDHash is not HMAC-SHA-256(session key, cookie)")
	}
	m = hmac.New(sha256.New, s.SessionKey[:])
	m.Write([]byte("csrf:cookie"))
	if s.CSRFToken("cookie") != base64.RawURLEncoding.EncodeToString(m.Sum(nil)) {
		t.Fatal("CSRFToken is not base64url(HMAC-SHA-256(session key, \"csrf:\"+cookie))")
	}
	if bytes.Equal(s.IDHash("cookie"), NewSealer(4).IDHash("cookie")) {
		t.Fatal("another session key gives the same id_hash (Spec 8.5: a new key ends all sessions)")
	}
}

// Spec 8.7: AES-256-GCM with the purpose as additional data; a value of
// another purpose, another key or with changed bytes does not open.
func TestSealerSealOpen(t *testing.T) {
	s := NewSealer(1)
	v, err := s.Seal("__Host-plb_auth/oidc", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := s.Open("__Host-plb_auth/oidc", v); err != nil || string(pt) != "payload" {
		t.Fatalf("Open = %q, %v", pt, err)
	}
	bad := bytes.Clone(v)
	bad[len(bad)-1] ^= 1
	ver := bytes.Clone(v)
	ver[0] = 2
	for name, tc := range map[string]struct {
		s       *Sealer
		purpose string
		v       []byte
	}{
		"other purpose": {s, "__Host-plb_auth/link", v},
		"other key":     {NewSealer(9), "__Host-plb_auth/oidc", v},
		"changed":       {s, "__Host-plb_auth/oidc", bad},
		"version":       {s, "__Host-plb_auth/oidc", ver},
		"short":         {s, "__Host-plb_auth/oidc", v[:10]},
	} {
		if _, err := tc.s.Open(tc.purpose, tc.v); !errors.Is(err, uiauth.ErrUndecryptable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Spec 8.5 "Sessions", Spec 8.7, Spec 8.3: the in-memory Store keeps the
// rules of the uiauth.Store contract.
func TestStore(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	sealer := NewSealer(5)
	st := NewStore(sealer)
	st.Now = func() time.Time { return now }

	c1, s1, err := st.Create(ctx, uiauth.NewSession{Mode: auth.ActorKindOIDC, Subject: "oidc:i#a", Groups: []string{"g"}, Roles: []string{auth.RoleViewer}, ExpiresAt: now.Add(time.Hour)})
	if err != nil || !bytes.Equal(s1.IDHash, sealer.IDHash(c1)) {
		t.Fatalf("Create = %v, %v", s1, err)
	}
	got, tok, csrf, err := st.Lookup(ctx, c1)
	if err != nil || got.Subject != "oidc:i#a" || tok != nil || !uiauth.CheckCSRF(sealer.CSRFToken(c1), csrf) {
		t.Fatalf("Lookup = %v, %v, %v", got, tok, err)
	}
	if _, _, _, err := st.Lookup(ctx, "other"); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatalf("unknown cookie: %v", err)
	}

	// Q-28: ReplaceCookie deletes the row of the request.
	c2, _, _ := st.Create(ctx, uiauth.NewSession{Mode: auth.ActorKindOIDC, Subject: "oidc:i#a", ExpiresAt: now.Add(time.Hour), ReplaceCookie: c1})
	if _, _, _, err := st.Lookup(ctx, c1); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatal("the replaced row stays")
	}

	// Spec 8.5 account link: rotation of id_hash and csrf_hash.
	id2 := sealer.IDHash(c2)
	c3, err := st.SetToken(ctx, id2, uiauth.PlatformTokenData{Token: "ghu_x", UserID: 7, Login: "alice"})
	if err != nil || c3 == c2 {
		t.Fatalf("SetToken = %q, %v", c3, err)
	}
	if _, _, _, err := st.Lookup(ctx, c2); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatal("the old cookie stays valid after the link")
	}
	got, tok, csrf, _ = st.Lookup(ctx, c3)
	if tok == nil || tok.Token != "ghu_x" || got.PlatformLogin != "alice" || !got.HasPlatformToken || uiauth.CheckCSRF(sealer.CSRFToken(c2), csrf) {
		t.Fatalf("after link: %v %v", got, tok)
	}
	id3 := sealer.IDHash(c3)
	if err := st.ClearToken(ctx, id3, ""); err != nil {
		t.Fatal(err)
	}
	if got, tok, _, _ = st.Lookup(ctx, c3); tok != nil || got.HasPlatformToken {
		t.Fatal("ClearToken keeps the token")
	}
	// Spec 8.3 account.unlink: no stored token, no row.
	rows := len(st.Audit)
	if err := st.ClearToken(ctx, id3, ""); err != nil || len(st.Audit) != rows {
		t.Fatalf("ClearToken without a token: %v %+v", err, st.Audit[rows:])
	}

	// Touch at most once a minute; UpdateGroups.
	_ = st.Touch(ctx, id3, now.Add(30*time.Second))
	if got, _, _, _ = st.Lookup(ctx, c3); !got.LastSeenAt.Equal(now) {
		t.Fatal("Touch within a minute")
	}
	_ = st.Touch(ctx, id3, now.Add(2*time.Minute))
	_ = st.UpdateGroups(ctx, id3, []string{"h"}, []string{auth.RoleAdmin})
	if got, _, _, _ = st.Lookup(ctx, c3); !got.LastSeenAt.Equal(now.Add(2*time.Minute)) || got.Roles[0] != auth.RoleAdmin {
		t.Fatalf("after Touch/UpdateGroups: %+v", got)
	}

	// Expiry.
	now = now.Add(2 * time.Hour)
	if _, _, _, err := st.Lookup(ctx, c3); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatal("an expired row is valid")
	}
	now = now.Add(-2 * time.Hour)

	// List pages, Count, Delete.
	for i := range 3 {
		now = now.Add(time.Second)
		_, _, _ = st.Create(ctx, uiauth.NewSession{Mode: auth.ActorKindGitHub, Subject: "github:" + string(rune('1'+i)), ExpiresAt: now.Add(time.Hour)})
	}
	if n, _ := st.Count(ctx); n != 4 {
		t.Fatalf("Count = %d", n)
	}
	p1, next, _ := st.List(ctx, "", 3)
	p2, last, _ := st.List(ctx, next, 3)
	if len(p1) != 3 || next == "" || len(p2) != 1 || last != "" || p1[0].Subject != "github:3" {
		t.Fatalf("List: %d %q %d %q", len(p1), next, len(p2), last)
	}
	if _, _, err := st.List(ctx, "x", 3); err == nil {
		t.Fatal("List accepts a bad cursor")
	}
	admin := &auth.Principal{Subject: "oidc:i#root", ActorKind: auth.ActorKindOIDC}
	if err := st.Delete(ctx, id3, admin, audit.ActionSessionDelete); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(ctx, id3, admin, audit.ActionSessionDelete); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatal("Delete of a missing row")
	}
	_ = st.AuditDenied(ctx, auth.ActorKindOIDC, audit.CauseNonce, "")

	// Spec 8.3: the audit rows of the actions, target session:<subject>.
	want := []struct{ action, target, result string }{
		{audit.ActionSessionSignIn, "session:oidc:i#a", audit.ResultOK},
		{audit.ActionSessionSignIn, "session:oidc:i#a", audit.ResultOK},
		{audit.ActionAccountLink, "session:oidc:i#a", audit.ResultOK},
		{audit.ActionAccountUnlink, "session:oidc:i#a", audit.ResultOK},
		{audit.ActionSessionSignIn, "session:github:1", audit.ResultOK},
		{audit.ActionSessionSignIn, "session:github:2", audit.ResultOK},
		{audit.ActionSessionSignIn, "session:github:3", audit.ResultOK},
		{audit.ActionSessionDelete, "session:oidc:i#a", audit.ResultOK},
		{audit.ActionSessionDelete, "", audit.ResultFailed}, // Spec 8.3: unknown handle, target NULL
		{audit.ActionSessionSignIn, "", audit.ResultDenied},
	}
	if len(st.Audit) != len(want) {
		t.Fatalf("%d audit rows: %+v", len(st.Audit), st.Audit)
	}
	for i, w := range want {
		r := st.Audit[i]
		if r.Action != w.action || r.Target != w.target || r.Result != w.result {
			t.Errorf("row %d = %+v, want %+v", i, r, w)
		}
	}
	if st.Audit[2].Details["platformLogin"] != "alice" || st.Audit[7].Actor != "oidc:i#root" || st.Audit[9].Details["cause"] != audit.CauseNonce {
		t.Fatalf("details: %+v", st.Audit)
	}
}
