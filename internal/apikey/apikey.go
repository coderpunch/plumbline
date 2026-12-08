// Package apikey is the Plumbline API key (Spec 8.3): the format
// plb_<id>_<secret>, the SHA-256 of the secret, the scope grammar, the rule
// of the held scopes and the api_key rows. The Store is the key check of
// the authentication chain (Spec 8.2 step 2) and the store of the key
// operations of the extension API (Spec 7.4 "API keys").
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// ErrNotFound is the error of Revoke for an id without a row (Spec 7.4:
// 404 api-key-not-found).
var ErrNotFound = errors.New("apikey: no API key has this id")

// ErrInvalidScope is the error of a scope that fails the grammar of
// Spec 8.3 (Spec 7.4: 400 invalid-body).
var ErrInvalidScope = errors.New("apikey: the scope does not match the grammar")

// Key is a new API key (Spec 8.3 "Format and storage").
type Key struct {
	ID     string   // 16 lower-case hex characters (64 random bits)
	Secret string   // 43 base64url characters without padding (256 random bits)
	Full   string   // plb_<id>_<secret>: shown one time, in the create answer
	Hash   [32]byte // SHA-256 of Secret: api_key.secret_hash
}

// Generate returns a new random key (Spec 8.3).
func Generate() (Key, error) {
	var id [8]byte
	var secret [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Key{}, err
	}
	if _, err := rand.Read(secret[:]); err != nil {
		return Key{}, err
	}
	k := Key{ID: hex.EncodeToString(id[:]), Secret: base64.RawURLEncoding.EncodeToString(secret[:])}
	k.Full = auth.KeyPrefix + k.ID + "_" + k.Secret
	k.Hash = sha256.Sum256([]byte(k.Secret))
	return k, nil
}

// Parse returns the id and the secret of a plb_ value; ok is false for
// another form (Spec 8.3).
func Parse(v string) (id, secret string, ok bool) { return auth.SplitKey(v) }

// ScopeSystem is the scope "system" (Spec 8.3).
const ScopeSystem = "system"

// The scope grammar of Spec 8.3:
//
//	scope      = "system" / org-scope / repo-scope
//	org-scope  = ( "org:read" / "org:write" ) "@" ( org / "*" )
//	repo-scope = ( "repo:read" / "repo:write" ) "@" ( org / "*" ) "/" ( repo / "*" )
//	org        = segment *( "/" segment )
//	repo       = segment
//	segment    = 1*( ALPHA / DIGIT / "-" / "_" / "." )
var (
	orgScopeRe  = regexp.MustCompile(`^(org:read|org:write)@(\*|[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)$`)
	repoScopeRe = regexp.MustCompile(`^(repo:read|repo:write)@(\*|[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)/(\*|[A-Za-z0-9._-]+)$`)
)

var scopeNames = map[string]auth.Scope{
	"org:read": auth.ScopeOrgRead, "org:write": auth.ScopeOrgWrite,
	"repo:read": auth.ScopeRepoRead, "repo:write": auth.ScopeRepoWrite,
}

// ParseScope parses one scope with the grammar of Spec 8.3. system is true
// for the scope "system"; else g is the grant. In a repo-scope, the last
// segment is the repository and the segments before it are the org.
func ParseScope(s string) (g auth.Grant, system bool, err error) {
	if s == ScopeSystem {
		return auth.Grant{}, true, nil
	}
	if m := orgScopeRe.FindStringSubmatch(s); m != nil {
		return auth.Grant{Scope: scopeNames[m[1]], Org: m[2]}, false, nil
	}
	if m := repoScopeRe.FindStringSubmatch(s); m != nil {
		return auth.Grant{Scope: scopeNames[m[1]], Org: m[2], Repo: m[3]}, false, nil
	}
	return auth.Grant{}, false, fmt.Errorf("%w: %q", ErrInvalidScope, s)
}

// Dedupe removes duplicate scopes and keeps the order of the first
// occurrences (Spec 7.4).
//
// Design choice: two scopes are duplicates when the strings are equal; the
// grammar has one spelling for each scope, except the case of a name.
func Dedupe(scopes []string) []string {
	out := make([]string, 0, len(scopes))
	seen := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ParseScopes parses the scopes of a key with the grammar of Spec 8.3. It
// removes duplicates and keeps the order. system is true for the scope
// "system". An empty list is an error: a key has one or more scopes.
func ParseScopes(s []string) (grants []auth.Grant, system bool, err error) {
	if len(s) == 0 {
		return nil, false, fmt.Errorf("%w: a key has one or more scopes", ErrInvalidScope)
	}
	for _, v := range Dedupe(s) {
		g, sys, err := ParseScope(v)
		if err != nil {
			return nil, false, err
		}
		if sys {
			system = true
			continue
		}
		grants = append(grants, g)
	}
	return grants, system, nil
}

// FormatScope is the wire form of a grant (Spec 8.3 grammar).
func FormatScope(g auth.Grant) string {
	if g.Repo != "" {
		return g.Scope.String() + "@" + g.Org + "/" + g.Repo
	}
	return g.Scope.String() + "@" + g.Org
}

// MaxNameLength is the longest name of a key in Unicode code points
// (Spec 7.4).
const MaxNameLength = 100

// CheckName applies the name rule of Spec 7.4: 1 to 100 Unicode code
// points, valid UTF-8, without a control character.
func CheckName(name string) error {
	n := utf8.RuneCountInString(name)
	switch {
	case !utf8.ValidString(name):
		return errors.New("the name is not valid UTF-8")
	case n == 0:
		return errors.New("the name is empty")
	case n > MaxNameLength:
		return fmt.Errorf("the name has %d code points; at most %d", n, MaxNameLength)
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return errors.New("the name has a control character")
	}
	return nil
}

// Covers reports whether the principal p holds every scope of a new key:
// "A caller can give only scopes that it holds" (Spec 8.3 "Held scopes"):
//
//   - system needs the system grant of the caller;
//   - another scope is held when a static grant of the caller has an equal
//     or higher scope on each organization and repository that the scope
//     can name: org:write@<org> covers org:read@<org> and each repo scope in
//     <org>; * is covered only by *;
//   - the server API secret, and a caller with system and org:write@*, hold
//     all scopes;
//   - platform RBAC scopes do not count: only p.Grants is read.
func Covers(p *auth.Principal, grants []auth.Grant, system bool) bool {
	if p == nil {
		return false
	}
	if p.Kind == auth.KindServerSecret {
		return true
	}
	if system && !p.System {
		return false
	}
	if p.System && heldBy(p.Grants, auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any}) {
		return true
	}
	for _, g := range grants {
		if !heldBy(p.Grants, g) {
			return false
		}
	}
	return true
}

// heldBy reports whether one grant of held covers want (Spec 8.3).
func heldBy(held []auth.Grant, want auth.Grant) bool {
	for _, h := range held {
		if !namesCover(h.Org, want.Org) {
			continue
		}
		switch want.Scope {
		case auth.ScopeOrgRead:
			if h.Scope == auth.ScopeOrgRead || h.Scope == auth.ScopeOrgWrite {
				return true
			}
		case auth.ScopeOrgWrite:
			if h.Scope == auth.ScopeOrgWrite {
				return true
			}
		case auth.ScopeRepoRead, auth.ScopeRepoWrite:
			if h.Scope == auth.ScopeOrgWrite {
				return true
			}
			if h.Repo == "" || !namesCover(h.Repo, want.Repo) {
				continue
			}
			if h.Scope == auth.ScopeRepoWrite || (want.Scope == auth.ScopeRepoRead && h.Scope == auth.ScopeRepoRead) {
				return true
			}
		}
	}
	return false
}

// namesCover reports whether the name held covers the name want: * covers
// every name, a name covers the same name (case-insensitive, Spec 7.2 rule
// 6), and * is covered only by *.
func namesCover(held, want string) bool {
	if held == auth.Any {
		return true
	}
	return want != auth.Any && strings.EqualFold(held, want)
}

// Store keeps the api_key rows (Spec 3.2, Spec 8.3) for plumbline-api.
type Store struct {
	Pool *pgxpool.Pool
	Now  func() time.Time // nil: time.Now; the expiry and the revoke time
	Log  *slog.Logger     // nil: slog.Default(); never gets a secret
}

// Record is one api_key row without secret_hash (Spec 7.4 ApiKey).
type Record struct {
	ID, Name, CreatedBy   string
	Scopes                []string
	CreatedAt, ExpiresAt  time.Time
	LastUsedAt, RevokedAt *time.Time
}

var _ auth.KeyChecker = (*Store)(nil)

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

const recordColumns = `id, name, scopes, created_by, created_at, expires_at, last_used_at, revoked_at`

const insertSQL = `INSERT INTO plumbline.api_key (id, name, secret_hash, scopes, created_by, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING ` + recordColumns

// Create inserts a new key in tx and returns its row and the key. The
// scopes must match the grammar (ErrInvalidScope); the row keeps them
// without duplicates, in the order of the first occurrences (Spec 7.4). The
// row holds only the SHA-256 of the secret (Spec 8.3). The caller checks
// the name (CheckName), the lifetime and the held scopes (Covers), and
// writes the audit row api-key.create in the same tx (Spec 8.3).
func (s *Store) Create(ctx context.Context, tx pgx.Tx, name string, scopes []string, expiresAt time.Time, createdBy string) (Record, Key, error) {
	if _, _, err := ParseScopes(scopes); err != nil {
		return Record{}, Key{}, err
	}
	k, err := Generate()
	if err != nil {
		return Record{}, Key{}, err
	}
	rec, err := scanRecord(tx.QueryRow(ctx, insertSQL, k.ID, name, k.Hash[:], Dedupe(scopes), createdBy, s.now(), expiresAt))
	if err != nil {
		return Record{}, Key{}, fmt.Errorf("insert api_key: %w", err)
	}
	return rec, k, nil
}

// List returns every key, the newest createdAt first (Spec 7.4).
//
// Design choice: the id orders two keys with the same created_at, so the
// order is stable.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+recordColumns+` FROM plumbline.api_key ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list api_key: %w", err)
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("list api_key: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list api_key: %w", err)
	}
	return out, nil
}

// Revoke sets revoked_at in tx. changed is false for a key that was already
// revoked; its revoked_at stays (Spec 7.4: 204 also for a revoked key). An
// id without a row gives ErrNotFound. The effect is immediate on each
// replica, because each check reads the row (Spec 8.3).
func (s *Store) Revoke(ctx context.Context, tx pgx.Tx, id string) (Record, bool, error) {
	var revokedAt *time.Time
	err := tx.QueryRow(ctx, `SELECT revoked_at FROM plumbline.api_key WHERE id = $1 FOR UPDATE`, id).Scan(&revokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, ErrNotFound
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("revoke api_key: %w", err)
	}
	rec, err := scanRecord(tx.QueryRow(ctx, `UPDATE plumbline.api_key SET revoked_at = COALESCE(revoked_at, $2)
WHERE id = $1 RETURNING `+recordColumns, id, s.now()))
	if err != nil {
		return Record{}, false, fmt.Errorf("revoke api_key: %w", err)
	}
	return rec, revokedAt == nil, nil
}

func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	err := row.Scan(&r.ID, &r.Name, &r.Scopes, &r.CreatedBy, &r.CreatedAt, &r.ExpiresAt, &r.LastUsedAt, &r.RevokedAt)
	return r, err
}

// Causes of api-key.check-failed (Spec 8.3 "Audit catalogue").
const (
	CauseUnknown = "unknown"
	CauseExpired = "expired"
	CauseRevoked = "revoked"
	CauseSecret  = "secret"
)

// TargetUnknown is the audit target of a check of an id without a row
// (Spec 8.3).
const TargetUnknown = "api-key:unknown"

// dummyHash is the fixed value that the check compares against for an
// unknown id, so the time is the same (Spec 8.3 "Check").
var dummyHash = sha256.Sum256([]byte("plumbline api key check: no row has this id"))

const checkSQL = `SELECT secret_hash, scopes, expires_at, revoked_at FROM plumbline.api_key WHERE id = $1`

// lastUsedSQL is the statement of Spec 8.3 "last_used_at": at most one
// write each minute for each key, on all replicas together.
const lastUsedSQL = `UPDATE plumbline.api_key SET last_used_at = now()
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`

// checkFailedLockSQL serializes the writers of the api-key.check-failed row
// of one target on all replicas together, so that checkFailedSQL holds the
// limit of Spec 8.3 "Audit catalogue" also for checks that run at the same
// time. The transaction is READ COMMITTED, where each statement takes its
// own snapshot: the conditional INSERT runs as the next statement after the
// lock is granted, so it sees the row that the transaction before it
// committed. (A lock in the same statement as the INSERT would not do
// this: its snapshot is taken before the lock is granted.)
//
// Spec 8.3 "Audit catalogue" (ADR-037): the two-key form
// pg_advisory_xact_lock(int4, int4), with the first key 1886151019 (the bytes "plak") and the second hashtext of
// the target. It needs no table grant. The transaction holds no other lock,
// so it adds no deadlock. Two targets with the same hash only wait for each
// other.
const checkFailedLockSQL = `SELECT pg_advisory_xact_lock(1886151019, hashtext($1::text))`

// checkFailedSQL writes at most one api-key.check-failed row each minute
// for each target, on all replicas together (Spec 8.3 "Audit catalogue"),
// after checkFailedLockSQL in the same transaction: the actor is unknown
// with the actor kind api-key for each cause, and the result is denied.
// details has only the key cause; never the secret.
const checkFailedSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
SELECT 'unknown', 'api-key', 'api-key.check-failed', $1::text, 'denied', jsonb_build_object('cause', $2::text)
WHERE NOT EXISTS (
	SELECT 1 FROM plumbline.audit_log
	WHERE action = 'api-key.check-failed' AND target = $1::text AND at > now() - interval '1 minute')`

// CheckKey implements auth.KeyChecker (Spec 8.2 step 2, Spec 8.3 "Check").
// It reads the row of id and compares the SHA-256 of secret with
// crypto/subtle.ConstantTimeCompare; for an unknown id it compares against
// a fixed value. An unknown, revoked or expired key or a wrong secret is
// auth.ErrUnauthenticated and writes the audit row api-key.check-failed
// (with the limit of Spec 8.3). A good key writes last_used_at (with the
// limit of Spec 8.3) and gives the principal of its scopes: Kind api-key,
// the audit actor api-key:<id> with the actor kind api-key. A key never
// resolves platform RBAC (Spec 8.3).
//
// The id "" is a plb_ value of the wrong form (auth.KeyChecker): no row
// can have it, so the check reads nothing and writes the row
// api-key:unknown with the cause unknown (Spec 8.3 "Audit catalogue": "A
// failed check of a plb_ value"). A failed read of the row and stored
// scopes that do not match the grammar are faults, not refusals: the error
// is not auth.ErrUnauthenticated and names only the key id, so the REST
// layer answers 500 internal and logs it (Spec 7.2, Spec 10.6 rule 6).
//
// Design choice: a wrong secret gives the cause secret also for a revoked
// or expired key, because the caller does not hold the key; with the right
// secret, revoked comes before expired.
func (s *Store) CheckKey(ctx context.Context, id, secret string) (*auth.Principal, error) {
	sum := sha256.Sum256([]byte(secret))
	var (
		hash      []byte
		scopes    []string
		expiresAt time.Time
		revokedAt *time.Time
	)
	err := pgx.ErrNoRows
	if id != "" {
		err = s.Pool.QueryRow(ctx, checkSQL, id).Scan(&hash, &scopes, &expiresAt, &revokedAt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		_ = subtle.ConstantTimeCompare(sum[:], dummyHash[:])
		s.checkFailed(ctx, TargetUnknown, CauseUnknown)
		return nil, auth.ErrUnauthenticated
	}
	if err != nil {
		return nil, fmt.Errorf("read api_key %s: %w", id, err)
	}
	cause := ""
	switch {
	case subtle.ConstantTimeCompare(sum[:], hash) != 1:
		cause = CauseSecret
	case revokedAt != nil:
		cause = CauseRevoked
	case !s.now().Before(expiresAt):
		cause = CauseExpired
	}
	if cause != "" {
		s.checkFailed(ctx, "api-key:"+id, cause)
		return nil, auth.ErrUnauthenticated
	}
	grants, system, err := ParseScopes(scopes)
	if err != nil {
		return nil, fmt.Errorf("stored scopes of api_key %s: %w", id, err)
	}
	if _, err := s.Pool.Exec(ctx, lastUsedSQL, id); err != nil {
		s.log().Warn("api key last_used_at not written", "keyId", id, "error", err.Error())
	}
	return &auth.Principal{
		Kind:      auth.KindAPIKey,
		Subject:   "api-key:" + id,
		ActorKind: auth.KindAPIKey,
		System:    system,
		Grants:    grants,
	}, nil
}

// auditTimeout bounds the write of an api-key.check-failed row.
const auditTimeout = 5 * time.Second

// checkFailed writes the audit row of a failed check. A failed write goes
// to the log; the answer stays 401.
func (s *Store) checkFailed(ctx context.Context, target, cause string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, checkFailedLockSQL, target); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, checkFailedSQL, target, cause)
		return err
	})
	if err != nil {
		s.log().Error("audit row api-key.check-failed not written", "target", target, "cause", cause, "error", err.Error())
	}
}
