package uiauth

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// ErrInvalidCursor is the error of Store.List for a cursor that it did not
// give (the Sessions screen answers 400).
var ErrInvalidCursor = errors.New("uiauth: invalid cursor")

// DBStore is the Store of the table ui_session in PostgreSQL (Spec 3.2,
// Spec 8.5 "Sessions") with the audit rows of Spec 8.3. plumbline-api
// holds SELECT, INSERT, UPDATE and DELETE on ui_session and SELECT, INSERT
// on audit_log (Spec 3.2 grants).
type DBStore struct {
	pool *pgxpool.Pool
	keys Sealer
	now  func() time.Time
}

var _ Store = (*DBStore)(nil)

// NewDBStore returns the Store of pool. now is the clock of created_at,
// last_seen_at and the expiry checks (nil: time.Now), so that a test clock
// and the expires_at that the caller computes with it agree.
func NewDBStore(pool *pgxpool.Pool, keys Sealer, now func() time.Time) *DBStore {
	if now == nil {
		now = time.Now
	}
	return &DBStore{pool: pool, keys: keys, now: now}
}

// newCookie returns a new cookie value with its id_hash and csrf_hash
// (Spec 8.5 session table, Spec 8.7).
func newCookie(k Sealer) (cookie string, idHash, csrfHash []byte, err error) {
	c, err := NewSessionValue()
	if err != nil {
		return "", nil, nil, err
	}
	return c, k.IDHash(c), CSRFHash(k.CSRFToken(c)), nil
}

// sessionRow is the audit view of a row that an action read or deleted.
type sessionRow struct{ subject, mode, login string }

// actorOf is the audit actor of p (Spec 8.3): its Subject and ActorKind,
// or unknown with the kind system for no principal.
func actorOf(p *auth.Principal) (string, string) {
	if p == nil || p.Subject == "" {
		return "unknown", "system"
	}
	return p.Subject, p.ActorKind
}

// Create implements Store (Spec 8.5 mode oidc step 5): one transaction
// deletes the row of the presented cookie (Design choice: M4 Q-28),
// inserts the new row with a new session ID, and writes session.sign-in ok
// with the actor and target of the session subject and details {mode}
// (Spec 8.3).
func (s *DBStore) Create(ctx context.Context, ns NewSession) (string, *auth.Session, error) {
	c, id, csrf, err := newCookie(s.keys)
	if err != nil {
		return "", nil, err
	}
	now := s.now()
	sess := &auth.Session{IDHash: id, Mode: ns.Mode, Subject: ns.Subject, DisplayName: ns.DisplayName,
		Groups: nonNil(ns.Groups), Roles: nonNil(ns.Roles), CreatedAt: now, LastSeenAt: now, ExpiresAt: ns.ExpiresAt}
	var login *string
	var enc []byte
	if ns.Token != nil {
		if enc, err = SealToken(s.keys, id, *ns.Token); err != nil {
			return "", nil, err
		}
		login = &ns.Token.Login
		sess.PlatformLogin, sess.HasPlatformToken = ns.Token.Login, true
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if ns.ReplaceCookie != "" {
			if _, err := tx.Exec(ctx, `DELETE FROM plumbline.ui_session WHERE id_hash = $1`,
				s.keys.IDHash(ns.ReplaceCookie)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO plumbline.ui_session
  (id_hash, subject, display_name, groups, roles, platform_login, platform_token_enc, mode, csrf_hash,
   created_at, last_seen_at, expires_at)
VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9, $10, $10, $11)`,
			id, ns.Subject, ns.DisplayName, sess.Groups, sess.Roles, login, enc, ns.Mode, csrf, now, ns.ExpiresAt); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Row{Actor: ns.Subject, ActorKind: ns.Mode, Action: audit.ActionSessionSignIn,
			Target: audit.SessionTarget(ns.Subject), Result: audit.ResultOK, Details: map[string]any{"mode": ns.Mode}})
	})
	if err != nil {
		return "", nil, fmt.Errorf("uiauth: create session: %w", err)
	}
	return c, sess, nil
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

const selectSession = `SELECT id_hash, mode, subject, COALESCE(display_name, ''), groups, roles,
       COALESCE(platform_login, ''), platform_token_enc, csrf_hash, created_at, last_seen_at, expires_at
  FROM plumbline.ui_session`

// scanSession reads one row of selectSession.
func scanSession(r pgx.Row) (*auth.Session, []byte, []byte, error) {
	var sess auth.Session
	var enc, csrf []byte
	err := r.Scan(&sess.IDHash, &sess.Mode, &sess.Subject, &sess.DisplayName, &sess.Groups, &sess.Roles,
		&sess.PlatformLogin, &enc, &csrf, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt)
	sess.HasPlatformToken = enc != nil
	return &sess, enc, csrf, err
}

// Lookup implements Store: the row of the cookie whose expires_at is
// after now (Spec 8.5: the lifetime is absolute). A stored token that no
// key line opens gives a nil token with Session.HasPlatformToken true; the
// Service then removes it (Spec 8.5, cause token-decrypt).
func (s *DBStore) Lookup(ctx context.Context, cookie string) (*auth.Session, *PlatformTokenData, []byte, error) {
	sess, enc, csrf, err := scanSession(s.pool.QueryRow(ctx, selectSession+` WHERE id_hash = $1 AND expires_at > $2`,
		s.keys.IDHash(cookie), s.now()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, ErrNoSession
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("uiauth: session lookup: %w", err)
	}
	if enc == nil {
		return sess, nil, csrf, nil
	}
	t, err := OpenToken(s.keys, sess.IDHash, enc)
	if err != nil {
		return sess, nil, csrf, nil
	}
	return sess, &t, csrf, nil
}

// Touch implements Store: last_seen_at at most one time each minute (Spec
// 8.5 session table), with one conditional UPDATE.
func (s *DBStore) Touch(ctx context.Context, idHash []byte, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE plumbline.ui_session SET last_seen_at = $2
WHERE id_hash = $1 AND last_seen_at <= $2::timestamptz - interval '1 minute'`, idHash, now)
	return err
}

// UpdateGroups implements Store: groups and roles only when they differ
// (Spec 8.5 mode gateway; Design choice: M4 Q-30).
func (s *DBStore) UpdateGroups(ctx context.Context, idHash []byte, groups, roles []string) error {
	_, err := s.pool.Exec(ctx, `UPDATE plumbline.ui_session SET groups = $2, roles = $3
WHERE id_hash = $1 AND (groups IS DISTINCT FROM $2 OR roles IS DISTINCT FROM $3)`, idHash, nonNil(groups), nonNil(roles))
	return err
}

// SetToken implements Store (Spec 8.5 "GitHub account link"): one UPDATE
// sets the new id_hash, the new csrf_hash, platform_login and the token
// sealed for the new id_hash (M4 critic C-16), in the transaction of the
// account.link row. It returns the new cookie value.
func (s *DBStore) SetToken(ctx context.Context, idHash []byte, t PlatformTokenData) (string, error) {
	c, id, csrf, err := newCookie(s.keys)
	if err != nil {
		return "", err
	}
	enc, err := SealToken(s.keys, id, t)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var r sessionRow
		err := tx.QueryRow(ctx, `UPDATE plumbline.ui_session
   SET id_hash = $2, csrf_hash = $3, platform_login = $4, platform_token_enc = $5
 WHERE id_hash = $1 AND expires_at > $6
RETURNING subject, mode`, idHash, id, csrf, t.Login, enc, s.now()).Scan(&r.subject, &r.mode)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		if err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Row{Actor: r.subject, ActorKind: r.mode, Action: audit.ActionAccountLink,
			Target: audit.SessionTarget(r.subject), Result: audit.ResultOK, Details: map[string]any{"platformLogin": t.Login}})
	})
	if err != nil {
		return "", err
	}
	return c, nil
}

// ClearToken implements Store: it removes the token and writes
// account.unlink ok with the actor of the session subject and details
// platformLogin, plus cause when Plumbline removed the token (Spec 8.3).
// A row without a stored token has nothing to unlink: no change and no
// audit row (Spec 8.3 lists account.unlink with platformLogin).
func (s *DBStore) ClearToken(ctx context.Context, idHash []byte, cause string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var r sessionRow
		var linked bool
		err := tx.QueryRow(ctx, `SELECT subject, mode, COALESCE(platform_login, ''), platform_token_enc IS NOT NULL
  FROM plumbline.ui_session WHERE id_hash = $1 FOR UPDATE`, idHash).Scan(&r.subject, &r.mode, &r.login, &linked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		if err != nil || !linked {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE plumbline.ui_session SET platform_login = NULL, platform_token_enc = NULL
 WHERE id_hash = $1`, idHash); err != nil {
			return err
		}
		d := map[string]any{}
		if r.login != "" {
			d["platformLogin"] = r.login
		}
		if cause != "" {
			d["cause"] = cause
		}
		return audit.Insert(ctx, tx, audit.Row{Actor: r.subject, ActorKind: r.mode, Action: audit.ActionAccountUnlink,
			Target: audit.SessionTarget(r.subject), Result: audit.ResultOK, Details: d})
	})
}

// deleteRow deletes the row of idHash in tx and returns its subject and
// mode; ErrNoSession when there is none.
func deleteRow(ctx context.Context, tx pgx.Tx, idHash []byte) (sessionRow, error) {
	var r sessionRow
	err := tx.QueryRow(ctx, `DELETE FROM plumbline.ui_session WHERE id_hash = $1 RETURNING subject, mode`, idHash).
		Scan(&r.subject, &r.mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNoSession
	}
	return r, err
}

// Delete implements Store: the sign-out (session.sign-out with details
// {mode}) or the delete of the Sessions screen (session.delete, no
// details), with the actor of actor (Spec 8.3). A session.delete of a
// handle without a row writes a failed row with the target NULL and no
// code (Spec 8.3, ADR-038) and returns ErrNoSession; a sign-out without a
// row writes nothing.
func (s *DBStore) Delete(ctx context.Context, idHash []byte, actor *auth.Principal, action string) error {
	who, kind := actorOf(actor)
	var missing bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := deleteRow(ctx, tx, idHash)
		if errors.Is(err, ErrNoSession) {
			missing = true
			if action != audit.ActionSessionDelete {
				return nil
			}
			return audit.Insert(ctx, tx, audit.Row{Actor: who, ActorKind: kind, Action: action, Result: audit.ResultFailed})
		}
		if err != nil {
			return err
		}
		row := audit.Row{Actor: who, ActorKind: kind, Action: action, Target: audit.SessionTarget(r.subject), Result: audit.ResultOK}
		if action == audit.ActionSessionSignOut {
			row.Details = map[string]any{"mode": r.mode}
		}
		return audit.Insert(ctx, tx, row)
	})
	if err != nil {
		return err
	}
	if missing {
		return ErrNoSession
	}
	return nil
}

// EndSession implements Store: Plumbline ends the session itself (Spec
// 8.5: a github session whose token GitHub refused or no key line
// decrypts). It writes session.sign-out ok with the actor and actor kind
// of the session and details {mode, cause} (Spec 8.3, ADR-038).
func (s *DBStore) EndSession(ctx context.Context, idHash []byte, cause string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := deleteRow(ctx, tx, idHash)
		if err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Row{Actor: r.subject, ActorKind: r.mode, Action: audit.ActionSessionSignOut,
			Target: audit.SessionTarget(r.subject), Result: audit.ResultOK, Details: map[string]any{"mode": r.mode, "cause": cause}})
	})
}

// Remove implements Store: it deletes the row without an audit row (Spec
// 8.5: a session whose mode is no longer in ui.signInModes is not valid;
// Spec 8.3 lists no action for it).
func (s *DBStore) Remove(ctx context.Context, idHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM plumbline.ui_session WHERE id_hash = $1`, idHash)
	return err
}

// DenyDelete implements Store: the denied session.delete row of a caller
// without system (Spec 8.3, ADR-038): the target is session:<subject> of
// the handle's row, or NULL when it has none; no code.
func (s *DBStore) DenyDelete(ctx context.Context, idHash []byte, actor *auth.Principal) error {
	who, kind := actorOf(actor)
	_, err := s.pool.Exec(ctx, `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
VALUES ($1, $2, $3, (SELECT 'session:' || subject FROM plumbline.ui_session WHERE id_hash = $4), 'denied', '{}')`,
		who, kind, audit.ActionSessionDelete, idHash)
	return err
}

// List implements Store: the sessions that did not expire, newest first
// (Spec 8.6 Sessions screen), with a keyset cursor over (created_at,
// id_hash) in the opaque form of Spec 7.2.
func (s *DBStore) List(ctx context.Context, cursor string, limit int) ([]auth.Session, string, error) {
	if limit <= 0 {
		limit = 20
	}
	q := selectSession + ` WHERE expires_at > $1`
	args := []any{s.now()}
	if cursor != "" {
		at, id, err := parseCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		q += ` AND (created_at, id_hash) < ($2, $3)`
		args = append(args, at, id)
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC, id_hash DESC LIMIT %d`, limit+1)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []auth.Session{}
	for rows.Next() {
		sess, _, _, err := scanSession(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *sess)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(
			strconv.FormatInt(last.CreatedAt.UnixMicro(), 10) + "." + hex.EncodeToString(last.IDHash)))
	}
	return out, next, nil
}

// parseCursor reads a cursor of List.
func parseCursor(c string) (time.Time, []byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, nil, ErrInvalidCursor
	}
	ts, h, ok := strings.Cut(string(b), ".")
	us, err1 := strconv.ParseInt(ts, 10, 64)
	id, err2 := hex.DecodeString(h)
	if !ok || err1 != nil || err2 != nil || len(id) == 0 {
		return time.Time{}, nil, ErrInvalidCursor
	}
	return time.UnixMicro(us), id, nil
}

// Count implements Store: the sessions that did not expire
// (plumbline_ui_sessions, Spec 10.4.4).
func (s *DBStore) Count(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM plumbline.ui_session WHERE expires_at > $1`, s.now()).Scan(&n)
	return n, err
}

// AuditDenied implements Store: a denied session.sign-in row with the
// actor unknown, the actor kind of the mode, the target session:<subject>
// or NULL, and details {mode, cause}; at most one row each minute for each
// target and cause on all replicas (Spec 8.3, audit.InsertLimited).
func (s *DBStore) AuditDenied(ctx context.Context, mode, cause, subject string) error {
	target := ""
	if subject != "" {
		target = audit.SessionTarget(subject)
	}
	_, err := audit.InsertLimited(ctx, s.pool, audit.Row{Actor: "unknown", ActorKind: mode, Action: audit.ActionSessionSignIn,
		Target: target, Result: audit.ResultDenied, Details: map[string]any{"mode": mode, "cause": cause}})
	return err
}
