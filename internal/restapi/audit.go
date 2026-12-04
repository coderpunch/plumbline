package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// Audit results (Spec 8.3 "Audit catalogue").
const (
	auditOK     = "ok"
	auditDenied = "denied"
	auditFailed = "failed"
)

const auditInsertSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
VALUES ($1, $2, $3, $4, $5, $6::jsonb)`

// auditTimeout bounds the separate write of a denied or failed row.
const auditTimeout = 5 * time.Second

// audit writes one audit row of the action of the route of c in tx
// (Spec 8.3). The ok row of an action commits with the action itself.
// details holds only the keys of the catalogue; it never holds a token, a
// secret, a request body or a URL query.
func (h *Handler) audit(ctx context.Context, tx pgx.Tx, c *call, result string, details map[string]any) error {
	if c.rt.audit == "" || c.p == nil {
		return nil
	}
	if details == nil {
		details = map[string]any{}
	}
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, auditInsertSQL, c.p.Subject, c.p.ActorKind, c.rt.audit, nullText(c.target), result, string(b))
	return err
}

// auditOutside writes the denied or failed row of an action in its own
// transaction. details has the catalogue keys that the handler knew at the
// refusal or the error (c.details, Spec 8.3, design choice M2 Q-68), and
// the key code with the plumblineCode of the answer, only when the answer
// has one (Spec 8.3). A failed write goes to the log; the answer of the
// request does not change.
//
// Design choice: Spec 8.3 gives no rule for a 401; a caller without a valid
// credential writes no row, because no row names an actor that Plumbline
// cannot identify except the API key checks of M3.
func (h *Handler) auditOutside(c *call, result string, code apierr.Code) {
	if c.rt.audit == "" || c.p == nil || h.pool == nil {
		return
	}
	details := map[string]any{}
	for k, v := range c.details {
		details[k] = v
	}
	if code != "" {
		details["code"] = string(code)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx()), auditTimeout)
	defer cancel()
	err := h.inTx(ctx, func(tx pgx.Tx) error { return h.audit(ctx, tx, c, result, details) })
	if err != nil {
		h.log.Error("audit row not written", "action", c.rt.audit, "result", result, "error", err.Error(),
			"requestId", apierr.RequestID(c.w))
	}
}

func asAPIError(err error) (*apierr.Error, bool) {
	var e *apierr.Error
	ok := errors.As(err, &e)
	return e, ok
}

// nullText maps "" to SQL NULL.
func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
