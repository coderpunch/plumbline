// Package audit writes rows of the audit_log table (Spec 3.2, Spec 8.3
// "Audit catalogue"). The UI paths of milestone M4 (sign-in, sign-out,
// session delete, account link and unlink) use it.
//
// Design choice: M4 Q-5. The four audit writers of M1 to M3 (restapi,
// apikey, tasks/purge, declared) keep their own SQL; a later cleanup moves
// them here.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The results of a row (Spec 8.3 "result").
const (
	ResultOK     = "ok"
	ResultDenied = "denied"
	ResultFailed = "failed"
)

// The session actions of Spec 8.3 "Audit catalogue".
const (
	ActionSessionSignIn  = "session.sign-in"
	ActionSessionSignOut = "session.sign-out"
	ActionSessionDelete  = "session.delete"
	ActionAccountLink    = "account.link"
	ActionAccountUnlink  = "account.unlink"
)

// The cause values of the session actions (Spec 8.3, ADR-038; Design
// choice: M4 Q-26, Q-27): the key cause of details.
const (
	CauseState        = "state"
	CauseAuthCookie   = "auth-cookie"
	CauseIdPError     = "idp-error"
	CauseExchange     = "exchange"
	CauseIDToken      = "id-token"
	CauseNonce        = "nonce"
	CauseUserLookup   = "user-lookup"
	CauseTokenDecrypt = "token-decrypt"
	CauseTokenRefused = "token-refused"
)

// actorKinds are the actor_kind values of the CHECK of Spec 3.2.
var actorKinds = map[string]bool{
	"server-secret": true, "api-key": true, "oidc": true, "gateway": true, "github": true, "system": true,
}

// Row is one audit_log row (Spec 8.3). Details holds only the keys of the
// action table of Spec 8.3 (and code for a denied or failed row with a
// plumblineCode); it never holds a token, a secret, a request body or a
// URL query.
type Row struct {
	Actor     string // the Subject of the principal; "unknown" if none (Spec 8.3)
	ActorKind string // server-secret, api-key, oidc, gateway, github or system
	Action    string // <object>.<verb>
	Target    string // <kind>:<name>; "" is NULL
	Result    string // ResultOK, ResultDenied or ResultFailed
	Details   map[string]any
}

// Querier runs one statement: a pgx.Tx, a *pgxpool.Pool or a *pgx.Conn.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ErrInvalidRow is the error of a row that the CHECKs of Spec 3.2 or the
// rules of Spec 8.3 refuse; nothing is written.
var ErrInvalidRow = errors.New("audit: invalid row")

const insertSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
VALUES ($1, $2, $3, $4, $5, $6::jsonb)`

// limitLockSQL serializes the writers of a limited row on all replicas
// together (Spec 8.3: "the lock form of api-key.check-failed"): the
// two-key advisory lock with the first key 1886151019 and the second
// hashtext of a text that holds the action, the target and the cause.
const limitLockSQL = `SELECT pg_advisory_xact_lock(1886151019, hashtext($1::text))`

// limitedInsertSQL writes the row only if no row with the same action,
// target (NULL counts as one target) and details cause is younger than one
// minute (Spec 8.3). It runs as the next statement after limitLockSQL in a
// READ COMMITTED transaction, so its snapshot sees the row of a writer that
// committed before the lock was granted.
const limitedInsertSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
SELECT $1, $2, $3, $4, $5, $6::jsonb
WHERE NOT EXISTS (
	SELECT 1 FROM plumbline.audit_log
	WHERE action = $3 AND target IS NOT DISTINCT FROM $4::text
	  AND COALESCE(details->>'cause', '') = $7::text
	  AND at > now() - interval '1 minute')`

// args checks r and returns the statement arguments of insertSQL.
func (r Row) args() ([]any, error) {
	switch {
	case r.Actor == "", r.Action == "":
		return nil, fmt.Errorf("%w: actor and action are required", ErrInvalidRow)
	case !actorKinds[r.ActorKind]:
		return nil, fmt.Errorf("%w: actor kind %q", ErrInvalidRow, r.ActorKind)
	case r.Result != ResultOK && r.Result != ResultDenied && r.Result != ResultFailed:
		return nil, fmt.Errorf("%w: result %q", ErrInvalidRow, r.Result)
	}
	d := r.Details
	if d == nil {
		d = map[string]any{}
	}
	b, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("%w: details: %v", ErrInvalidRow, err)
	}
	var target any
	if r.Target != "" {
		target = r.Target
	}
	return []any{r.Actor, r.ActorKind, r.Action, target, r.Result, string(b)}, nil
}

// cause is the details key cause of r as text, "" when absent.
func (r Row) cause() string {
	if c, ok := r.Details["cause"].(string); ok {
		return c
	}
	return ""
}

// Insert writes r with q (Spec 8.3). An ok row of an action commits with
// the action, so q is then the transaction of the action.
func Insert(ctx context.Context, q Querier, r Row) error {
	args, err := r.args()
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, insertSQL, args...)
	return err
}

// InsertLimited writes r at most once each minute for each (action,
// target, details cause), on all replicas together (Spec 8.3: the denied
// session.sign-in rows, with the lock form of api-key.check-failed). It
// reports whether it wrote the row.
func InsertLimited(ctx context.Context, pool *pgxpool.Pool, r Row) (bool, error) {
	args, err := r.args()
	if err != nil {
		return false, err
	}
	cause := r.cause()
	key := r.Action + "\x1f" + r.Target + "\x1f" + cause
	wrote := false
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, limitLockSQL, key); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, limitedInsertSQL, append(args, cause)...)
		wrote = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, err
	}
	return wrote, nil
}

// SessionTarget is the target session:<subject> of the session actions
// (Spec 8.3).
func SessionTarget(subject string) string { return "session:" + subject }
