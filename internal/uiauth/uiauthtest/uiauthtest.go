// Package uiauthtest has test doubles of the uiauth contract (M4 plan
// Section 2.5): a Sealer with fixed keys and an in-memory Store. Tests of
// groups G2, G3 and G6 use them; production code never imports this
// package.
package uiauthtest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// sealVersion is the first byte of a sealed value: 0x01 | nonce(12) | ct
// (M4 plan SI-2).
const sealVersion = 0x01

// Sealer is a uiauth.Sealer with fixed keys: the session key for the
// HMACs and the encryption key for AES-256-GCM.
type Sealer struct {
	SessionKey    [32]byte
	EncryptionKey [32]byte
}

var _ uiauth.Sealer = (*Sealer)(nil)

// NewSealer returns a Sealer whose keys are the bytes b and b+1.
func NewSealer(b byte) *Sealer {
	s := &Sealer{}
	for i := range s.SessionKey {
		s.SessionKey[i] = b
		s.EncryptionKey[i] = b + 1
	}
	return s
}

func (s *Sealer) mac(msg string) []byte {
	m := hmac.New(sha256.New, s.SessionKey[:])
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// IDHash implements uiauth.Sealer (Spec 8.5).
func (s *Sealer) IDHash(cookie string) []byte { return s.mac(cookie) }

// CSRFToken implements uiauth.Sealer (Spec 8.7).
func (s *Sealer) CSRFToken(cookie string) string {
	return base64.RawURLEncoding.EncodeToString(s.mac("csrf:" + cookie))
}

func (s *Sealer) aead() cipher.AEAD {
	b, err := aes.NewCipher(s.EncryptionKey[:])
	if err != nil {
		panic(err) // a 32-byte key always gives a cipher
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		panic(err)
	}
	return g
}

// Seal implements uiauth.Sealer.
func (s *Sealer) Seal(purpose string, plaintext []byte) ([]byte, error) {
	g := s.aead()
	out := make([]byte, 1+g.NonceSize(), 1+g.NonceSize()+len(plaintext)+g.Overhead())
	out[0] = sealVersion
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, err
	}
	return g.Seal(out, out[1:], plaintext, []byte(purpose)), nil
}

// Open implements uiauth.Sealer.
func (s *Sealer) Open(purpose string, sealed []byte) ([]byte, error) {
	g := s.aead()
	if len(sealed) < 1+g.NonceSize()+g.Overhead() || sealed[0] != sealVersion {
		return nil, uiauth.ErrUndecryptable
	}
	n := 1 + g.NonceSize()
	pt, err := g.Open(nil, sealed[1:n], sealed[n:], []byte(purpose))
	if err != nil {
		return nil, uiauth.ErrUndecryptable
	}
	return pt, nil
}

type row struct {
	s     auth.Session
	token *uiauth.PlatformTokenData
	csrf  []byte
}

// Store is an in-memory uiauth.Store. Audit holds the audit rows that a
// real Store writes (Spec 8.3). It is safe for concurrent use.
type Store struct {
	Sealer uiauth.Sealer
	Now    func() time.Time // nil: time.Now

	mu    sync.Mutex
	rows  map[string]*row
	Audit []audit.Row
}

var _ uiauth.Store = (*Store)(nil)

// NewStore returns an empty Store with the keys of s.
func NewStore(s uiauth.Sealer) *Store {
	return &Store{Sealer: s, rows: map[string]*row{}}
}

func (st *Store) now() time.Time {
	if st.Now != nil {
		return st.Now()
	}
	return time.Now()
}

func copySession(s auth.Session) *auth.Session {
	s.IDHash = bytes.Clone(s.IDHash)
	s.Groups = slices.Clone(s.Groups)
	s.Roles = slices.Clone(s.Roles)
	return &s
}

// audit records an ok row of a session action with the target
// session:<subject> and the details keys of Spec 8.3.
func (st *Store) audit(actor, kind, action, subject string, details map[string]any) {
	st.Audit = append(st.Audit, audit.Row{Actor: actor, ActorKind: kind, Action: action,
		Target: audit.SessionTarget(subject), Result: audit.ResultOK, Details: details})
}

// newCookie returns a new cookie value and its id_hash and csrf_hash.
func (st *Store) newCookie() (string, []byte, []byte, error) {
	c, err := uiauth.NewSessionValue()
	if err != nil {
		return "", nil, nil, err
	}
	return c, st.Sealer.IDHash(c), uiauth.CSRFHash(st.Sealer.CSRFToken(c)), nil
}

// Create implements uiauth.Store.
func (st *Store) Create(_ context.Context, ns uiauth.NewSession) (string, *auth.Session, error) {
	c, id, csrf, err := st.newCookie()
	if err != nil {
		return "", nil, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if ns.ReplaceCookie != "" {
		delete(st.rows, string(st.Sealer.IDHash(ns.ReplaceCookie)))
	}
	now := st.now()
	r := &row{s: auth.Session{IDHash: id, Mode: ns.Mode, Subject: ns.Subject, DisplayName: ns.DisplayName,
		Groups: slices.Clone(ns.Groups), Roles: slices.Clone(ns.Roles), CreatedAt: now, LastSeenAt: now, ExpiresAt: ns.ExpiresAt}, csrf: csrf}
	if ns.Token != nil {
		t := *ns.Token
		r.token = &t
		r.s.PlatformLogin, r.s.HasPlatformToken = t.Login, true
	}
	st.rows[string(id)] = r
	st.audit(ns.Subject, ns.Mode, audit.ActionSessionSignIn, ns.Subject, map[string]any{"mode": ns.Mode})
	return c, copySession(r.s), nil
}

// Lookup implements uiauth.Store.
func (st *Store) Lookup(_ context.Context, cookie string) (*auth.Session, *uiauth.PlatformTokenData, []byte, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.rows[string(st.Sealer.IDHash(cookie))]
	if !ok || !st.now().Before(r.s.ExpiresAt) {
		return nil, nil, nil, uiauth.ErrNoSession
	}
	var t *uiauth.PlatformTokenData
	if r.token != nil {
		c := *r.token
		t = &c
	}
	return copySession(r.s), t, bytes.Clone(r.csrf), nil
}

// Touch implements uiauth.Store: at most once a minute.
func (st *Store) Touch(_ context.Context, idHash []byte, now time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if r, ok := st.rows[string(idHash)]; ok && now.Sub(r.s.LastSeenAt) >= time.Minute {
		r.s.LastSeenAt = now
	}
	return nil
}

// UpdateGroups implements uiauth.Store.
func (st *Store) UpdateGroups(_ context.Context, idHash []byte, groups, roles []string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if r, ok := st.rows[string(idHash)]; ok {
		r.s.Groups, r.s.Roles = slices.Clone(groups), slices.Clone(roles)
	}
	return nil
}

// SetToken implements uiauth.Store: it rotates id_hash and csrf_hash
// (Spec 8.5 account link).
func (st *Store) SetToken(_ context.Context, idHash []byte, t uiauth.PlatformTokenData) (string, error) {
	c, id, csrf, err := st.newCookie()
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.rows[string(idHash)]
	if !ok {
		return "", uiauth.ErrNoSession
	}
	delete(st.rows, string(idHash))
	r.s.IDHash, r.csrf, r.token = id, csrf, &t
	r.s.PlatformLogin, r.s.HasPlatformToken = t.Login, true
	st.rows[string(id)] = r
	st.audit(r.s.Subject, r.s.Mode, audit.ActionAccountLink, r.s.Subject, map[string]any{"platformLogin": t.Login})
	return c, nil
}

// ClearToken implements uiauth.Store.
func (st *Store) ClearToken(_ context.Context, idHash []byte, cause string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.rows[string(idHash)]
	if !ok {
		return uiauth.ErrNoSession
	}
	if !r.s.HasPlatformToken {
		return nil // nothing to unlink: no audit row
	}
	d := map[string]any{"platformLogin": r.s.PlatformLogin}
	if cause != "" {
		d["cause"] = cause
	}
	r.token, r.s.PlatformLogin, r.s.HasPlatformToken = nil, "", false
	st.audit(r.s.Subject, r.s.Mode, audit.ActionAccountUnlink, r.s.Subject, d)
	return nil
}

func actorOf(actor *auth.Principal) (string, string) {
	if actor == nil || actor.Subject == "" {
		return "unknown", "system"
	}
	return actor.Subject, actor.ActorKind
}

// Delete implements uiauth.Store. A session.delete of a handle without a
// row writes a failed row with the target NULL (Spec 8.3).
func (st *Store) Delete(_ context.Context, idHash []byte, actor *auth.Principal, action string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	who, kind := actorOf(actor)
	r, ok := st.rows[string(idHash)]
	if !ok {
		if action == audit.ActionSessionDelete {
			st.Audit = append(st.Audit, audit.Row{Actor: who, ActorKind: kind, Action: action, Result: audit.ResultFailed})
		}
		return uiauth.ErrNoSession
	}
	delete(st.rows, string(idHash))
	var d map[string]any
	if action == audit.ActionSessionSignOut {
		d = map[string]any{"mode": r.s.Mode}
	}
	st.audit(who, kind, action, r.s.Subject, d)
	return nil
}

// EndSession implements uiauth.Store: session.sign-out with the cause for
// the session subject (Spec 8.3).
func (st *Store) EndSession(_ context.Context, idHash []byte, cause string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.rows[string(idHash)]
	if !ok {
		return uiauth.ErrNoSession
	}
	delete(st.rows, string(idHash))
	st.audit(r.s.Subject, r.s.Mode, audit.ActionSessionSignOut, r.s.Subject, map[string]any{"mode": r.s.Mode, "cause": cause})
	return nil
}

// Remove implements uiauth.Store: no audit row.
func (st *Store) Remove(_ context.Context, idHash []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.rows, string(idHash))
	return nil
}

// DenyDelete implements uiauth.Store: the denied session.delete row.
func (st *Store) DenyDelete(_ context.Context, idHash []byte, actor *auth.Principal) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	who, kind := actorOf(actor)
	target := ""
	if r, ok := st.rows[string(idHash)]; ok {
		target = audit.SessionTarget(r.s.Subject)
	}
	st.Audit = append(st.Audit, audit.Row{Actor: who, ActorKind: kind, Action: audit.ActionSessionDelete,
		Target: target, Result: audit.ResultDenied})
	return nil
}

// List implements uiauth.Store: newest first; the cursor is the offset.
func (st *Store) List(_ context.Context, cursor string, limit int) ([]auth.Session, string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	all := make([]auth.Session, 0, len(st.rows))
	now := st.now()
	for _, r := range st.rows {
		if now.Before(r.s.ExpiresAt) {
			all = append(all, *copySession(r.s))
		}
	}
	slices.SortFunc(all, func(a, b auth.Session) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return bytes.Compare(a.IDHash, b.IDHash)
	})
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, "", uiauth.ErrInvalidCursor
		}
		off = min(n, len(all))
	}
	if limit <= 0 {
		limit = len(all)
	}
	end := min(off+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[off:end], next, nil
}

// Count implements uiauth.Store.
func (st *Store) Count(context.Context) (int64, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	n, now := int64(0), st.now()
	for _, r := range st.rows {
		if now.Before(r.s.ExpiresAt) {
			n++
		}
	}
	return n, nil
}

// AuditDenied implements uiauth.Store: a denied session.sign-in row with
// the actor unknown (Spec 8.3).
func (st *Store) AuditDenied(_ context.Context, mode, cause, subject string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	target := ""
	if subject != "" {
		target = audit.SessionTarget(subject)
	}
	st.Audit = append(st.Audit, audit.Row{Actor: "unknown", ActorKind: mode, Action: audit.ActionSessionSignIn,
		Target: target, Result: audit.ResultDenied, Details: map[string]any{"mode": mode, "cause": cause}})
	return nil
}
