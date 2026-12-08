package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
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
	if c.rt == nil || c.rt.audit == "" || c.p == nil {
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
	if c.rt == nil || c.rt.audit == "" || c.p == nil || h.pool == nil {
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
			"requestId", c.requestID())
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

// The audit targets of Spec 8.3 that G2 and G5 set on c.target before the
// checks of the operation, so that the denied and failed rows have them.

// queueTargetRe is the queue name pattern of Spec 4.8 (OA QueueName).
var queueTargetRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// queueTarget is the target queue:<name> of Spec 8.3: the name of the
// request if it matches the queue name pattern, else "" (NULL).
func queueTarget(name string) string {
	if !queueTargetRe.MatchString(name) {
		return ""
	}
	return "queue:" + name
}

// storableOrgRe is the CHECK of org.name (migration 0001, Spec 3.2.4).
var storableOrgRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// orgTarget is the target org:<org> of Spec 8.3: the stored name when the
// row exists (stored is not ""), else the spelling of the request if an org
// row can have it, else "" (NULL).
func orgTarget(stored, requested string) string {
	switch {
	case stored != "":
		return "org:" + stored
	case storableOrgRe.MatchString(requested):
		return "org:" + requested
	}
	return ""
}

// repoTarget is the target repo:<org>/<repo> of Spec 8.3: the stored
// repo.full_name when the row exists (stored is not ""), else the spelling
// of the request if a repo row can have it, else "" (NULL).
func repoTarget(stored, requested string) string {
	switch {
	case stored != "":
		return "repo:" + stored
	case storableRepoName(requested):
		return "repo:" + requested
	}
	return ""
}
