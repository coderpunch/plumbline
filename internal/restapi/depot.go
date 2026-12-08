package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// DepotAdmin is the admin client of the depot-http replicas (Spec 7.4
// "Depot administration"); replicas.Client implements it. Each method calls
// each replica of the expected set and gives the result of each replica in
// the order of the Pod names; ok is true when each replica answered.
type DepotAdmin interface {
	Stats(ctx context.Context) (total depotwire.Stats, results []depotwire.ReplicaResult, ok bool)
	Purge(ctx context.Context, req depotwire.PurgeRequest) (deleted int64, results []depotwire.ReplicaResult, ok bool)
}

// DepotStatsResponse is the 200 answer of GET /plumbline/v1/depot/stats
// (Spec 7.4): total is the sum over the replicas; replicas has one entry
// for each replica with its stats.
type DepotStatsResponse struct {
	Total    depotwire.Stats           `json:"total"`
	Replicas []depotwire.ReplicaResult `json:"replicas"`
}

// TaskIDResponse is the 202 answer of POST /plumbline/v1/depot/kv/purge
// (Spec 7.4).
type TaskIDResponse struct {
	TaskID string `json:"taskId"`
}

// errDepotDisabled is the answer of a depot operation whose depot part is
// off (Spec 7.2, Spec 7.4, ADR-036).
func errDepotDisabled(key string) *apierr.Error {
	return apierr.Newf(apierr.CodeDepotDisabled, "%s is false", key)
}

// errNoDepotAdmin is the fault of a role wiring that did not pass the admin
// client while depot.http.enabled is true.
var errNoDepotAdmin = errors.New("restapi: depot.http.enabled without a depot-http admin client")

// depotPartial is the 502 answer of Spec 7.4: the ErrorResponse with the
// list replicas. Err names the failed replicas for the log of plumbline-api.
func depotPartial(results []depotwire.ReplicaResult) *apierr.Error {
	var failed []string
	for _, r := range results {
		if r.Error != "" {
			failed = append(failed, r.Replica+": "+r.Error)
		}
	}
	return &apierr.Error{
		Code:     apierr.CodeDepotPartial,
		Message:  fmt.Sprintf("%d of %d depot-http replicas did not answer", len(failed), len(results)),
		Replicas: results,
		Err:      errors.New(strings.Join(failed, ", ")),
	}
}

// getDepotStats is GET /plumbline/v1/depot/stats (Spec 7.4): the stats of
// each replica and their sum. It needs system (route table) and writes no
// audit row.
func (h *Handler) getDepotStats(c *call) error {
	out, err := h.depotStats(c)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// depotStats is the core of getDepotStats and of the Rate limits and depot
// screen of the UI (M4 Q-1).
func (h *Handler) depotStats(c *call) (*DepotStatsResponse, error) {
	if !h.cfg.Depot.HTTP.Enabled {
		return nil, errDepotDisabled("depot.http.enabled")
	}
	if h.depot == nil {
		return nil, errNoDepotAdmin
	}
	total, results, ok := h.depot.Stats(c.ctx())
	if !ok {
		return nil, depotPartial(results)
	}
	return &DepotStatsResponse{Total: total, Replicas: results}, nil
}

// dnsName is a lowercase DNS name (Spec 6.6: "host is a lowercase DNS name
// without a port").
var dnsName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)

func validHost(h string) bool {
	return len(h) <= 253 && dnsName.MatchString(h) && net.ParseIP(h) == nil
}

// purgeTarget is a checked purge body: the request to the replicas, the
// audit target host and the audit details key.
type purgeTarget struct {
	req     depotwire.PurgeRequest
	host    string
	details map[string]any
}

// parsePurge applies the checks of Spec 6.6 "Admin API and deletion" to the
// body: exactly one of the keys url and host; an unknown key, both keys or
// no key gives 400 invalid-body. url is an absolute https URL with a host,
// without user information and without a fragment. host is a lowercase DNS
// name without a port, and not an IP address. The host does not have to be
// on the current allowlist.
//
// The audit details hold the url without its query, or the host (Spec 8.3:
// details never hold a URL query).
func parsePurge(body []byte) (purgeTarget, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, "the body must have exactly one of url and host")
	}
	// The body is read as a map, not into a struct with pointer fields: a
	// key whose value is null is a key, so {"url": null, "host": "a.org"}
	// has both keys (the depot-http admin decoder reads it the same way).
	var m map[string]json.RawMessage
	if err := apierr.DecodeStrictBytes(body, &m); err != nil {
		return purgeTarget{}, err
	}
	if len(m) != 1 {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, "the body must have exactly one of url and host")
	}
	var key string
	var value json.RawMessage
	for k, v := range m {
		key, value = k, v
	}
	if key != "url" && key != "host" {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, fmt.Sprintf("invalid JSON body: json: unknown field %q", key))
	}
	var s string
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &s) != nil {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, key+" must be a string")
	}
	if key == "host" {
		if !validHost(s) {
			return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, "host must be a lowercase DNS name without a port, not an IP address")
		}
		return purgeTarget{req: depotwire.PurgeRequest{Host: s}, host: s,
			details: map[string]any{"host": s}}, nil
	}
	raw := s
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" || u.User != nil ||
		strings.Contains(raw, "#") {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, "url must be an absolute https URL with a host, without user information and without a fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody, "url must have a host")
	}
	// Spec 7.4: a body that fails the checks gets 400 invalid-body. Each
	// replica refuses a body above depotwire.MaxPurgeBody, so a url whose
	// body for the replicas is larger can never succeed and must not reach
	// them (a 502 depot-partial would tell the caller to retry). The check
	// measures the body that the admin client sends (json.Marshal), not the
	// url: JSON escaping makes the body longer (< is \u003c).
	req := depotwire.PurgeRequest{URL: raw}
	if enc, err := json.Marshal(req); err != nil || len(enc) > depotwire.MaxPurgeBody {
		return purgeTarget{}, apierr.New(apierr.CodeInvalidBody,
			fmt.Sprintf("url must give a purge body of at most %d bytes for the depot-http replicas", depotwire.MaxPurgeBody))
	}
	noQuery := *u
	noQuery.RawQuery, noQuery.ForceQuery = "", false
	return purgeTarget{req: req, host: host,
		details: map[string]any{"url": noQuery.String()}}, nil
}

// purgeDepotHTTP is POST /plumbline/v1/depot/purge (Spec 7.4, Spec 6.6): it
// sends the purge to each replica. 200 has exactly {"deleted": n}, the sum
// over the replicas; a replica without an answer gives 502 depot-partial
// with replicas[].deleted and replicas[].error. One audit row depot.purge
// with the target depot-http:<host> and the details url (without its
// query) or host, and deleted (Spec 8.3); the failed row has the sum of
// the replicas that answered (design choice M2 Q-68).
func (h *Handler) purgeDepotHTTP(c *call) error {
	if !h.cfg.Depot.HTTP.Enabled {
		return errDepotDisabled("depot.http.enabled")
	}
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	out, err := h.purgeHTTP(c, body)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// purgeHTTP runs purgeDepotHttp for the request body: the core of the REST
// operation and of the depot purge of the UI (M4 Q-1).
func (h *Handler) purgeHTTP(c *call, body []byte) (depotwire.PurgeResponse, error) {
	pt, err := parsePurge(body)
	if err != nil {
		return depotwire.PurgeResponse{}, err
	}
	c.target = "depot-http:" + pt.host
	c.details = pt.details
	if h.depot == nil {
		return depotwire.PurgeResponse{}, errNoDepotAdmin
	}
	deleted, results, ok := h.depot.Purge(c.ctx(), pt.req)
	c.details["deleted"] = deleted
	if !ok {
		return depotwire.PurgeResponse{}, depotPartial(results)
	}
	// Spec 8.3: the replicas deleted their entries, so the action ran and
	// the row is ok. The purge cannot commit with its row as the other
	// three operations do, so the row is written on a context that does
	// not end with the client: a client that closes the connection after
	// the fan-out must not turn it into a failed row. A real database error
	// still gives a failed row through fail.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx()), auditTimeout)
	defer cancel()
	if err := h.inTx(ctx, func(tx pgx.Tx) error { return h.audit(ctx, tx, c, auditOK, c.details) }); err != nil {
		return depotwire.PurgeResponse{}, err
	}
	return depotwire.PurgeResponse{Deleted: deleted}, nil
}

// kvPurgeBody is the body of POST /plumbline/v1/depot/kv/purge.
type kvPurgeBody struct {
	Domain *string `json:"domain"`
}

// kvPurgeRounds bounds the inserts of a purge whose waiting task a
// controller claimed between the insert and the read of its ID.
const kvPurgeRounds = 3

// purgeDepotKv is POST /plumbline/v1/depot/kv/purge (Spec 7.4): one task
// depot-kv-purge with executor controller, the domain in the payload and
// the dedup ID of the domain. An equal waiting task absorbs the call, and
// the answer names it. A domain that does not match the pattern of Spec
// 6.3 or that is not a known domain gets 404 domain-not-found;
// depot.kv.enabled false gets 404 depot-disabled. The audit row
// depot.kv-purge (target depot-kv:<domainId>, details taskId) commits with
// the task (Spec 8.3).
//
// Design choice: a body without the key domain gets 400 invalid-body; the
// audit target of a domain that fails the pattern is NULL, so that no
// request text of any length reaches the audit table.
func (h *Handler) purgeDepotKv(c *call) error {
	if !h.cfg.Depot.KV.Enabled {
		return errDepotDisabled("depot.kv.enabled")
	}
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	var b kvPurgeBody
	if len(bytes.TrimSpace(body)) == 0 {
		return apierr.New(apierr.CodeInvalidBody, "the body must have the key domain")
	}
	if err := apierr.DecodeStrictBytes(body, &b); err != nil {
		return err
	}
	if b.Domain == nil {
		return apierr.New(apierr.CodeInvalidBody, "the body must have the key domain")
	}
	domain := *b.Domain
	if !jobconfig.ValidDomainID(domain) {
		return apierr.New(apierr.CodeDomainNotFound, "the domain ID does not match the pattern of trust domain IDs")
	}
	c.target = "depot-kv:" + domain
	if _, ok := h.knownDomains[domain]; !ok {
		return apierr.New(apierr.CodeDomainNotFound, "no trust domain of the configuration has this ID")
	}
	ctx := c.ctx()
	for range kvPurgeRounds {
		var id string
		err := h.inTx(ctx, func(tx pgx.Tx) error {
			var err error
			if id, _, err = h.tasks.Add(ctx, tx, tasks.DepotKVPurge(domain)); err != nil || id == "" {
				return err
			}
			return h.audit(ctx, tx, c, auditOK, map[string]any{"taskId": id})
		})
		if err != nil {
			return err
		}
		if id == "" {
			continue // the waiting task was claimed since the insert: insert again
		}
		h.writeJSON(c, http.StatusAccepted, TaskIDResponse{TaskID: id})
		return nil
	}
	return errors.New("restapi: the depot-kv-purge task changed its state in each round")
}
