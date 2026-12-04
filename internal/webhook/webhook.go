// Package webhook is the intake of plumbline-webhook (Spec 4.5.1, ADR-013,
// ADR-029): POST /webhook checks the size, the signature and the headers of
// a delivery and inserts the raw body into webhook_inbox. It does not parse
// the body and does not enqueue; the inbox worker of plumbline-api maps the
// row later (package inbox).
//
// The package replaces the webhook handler and the health rules of
// prototype:internal/httpserver (Spec 2.8.3): the 25 MiB cap, the split of
// liveness and readiness, and no database error text in a response.
// VerifySignature moved to the GitHub adapter (internal/platform/github).
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// MaxBodyBytes is the body cap of Spec 4.5.1 step 1: GitHub caps payloads at
// 25 MB (prototype:internal/httpserver/httpserver.go:L32).
const MaxBodyBytes = 25 << 20

// DefaultBodyBudget is the number of request body bytes that one process
// holds in memory at the same time (Spec 11.5.1 TM-03).
//
// Design choice: the body read comes before the signature check (Spec
// 4.5.1), so a client without the secret can make the role hold bodies.
// The cap of 25 MiB limits one body, the budget limits all bodies together.
// Spec 12 gives plumbline-webhook a memory limit of 256Mi. A held body can
// have one more copy in the buffer of the database driver during the
// insert, and the garbage collector can let the heap grow to about twice
// the live bytes before it frees the bodies of ended requests. A quarter
// of the limit keeps these inside it, and two bodies at the cap fit at
// the same time. GitHub deliveries are mostly much smaller.
const DefaultBodyBudget = 64 << 20

// DefaultBudgetWait is the longest wait of a request for its part of the
// body budget.
//
// Design choice: 2 s leaves most of the 10 s of GitHub (Spec 4.5.1) for the
// read and the insert. A request that waits longer gets 503 with the
// result unavailable. GitHub does not send a failed delivery again by
// itself: the redelivery of App Sync (Spec 4.2.6) and the schedules find
// the change later.
const DefaultBudgetWait = 2 * time.Second

// maxDeliveryID is the CHECK of webhook_inbox.delivery_id (Spec 3.2.8).
const maxDeliveryID = 128

// InsertTimeout bounds the inbox insert. GitHub wants a 2XX answer within
// 10 seconds (Spec 4.5.1, P1 §4.3).
//
// Design choice: 5 s leaves half of the GitHub limit for the network and
// the body read.
const InsertTimeout = 5 * time.Second

// insertSQL is the statement of Spec 3.3.11, verbatim. The notify runs in
// the same transaction (I-06), so the inbox worker wakes at the commit.
const (
	insertSQL = `INSERT INTO plumbline.webhook_inbox (delivery_id, platform, event, body)
VALUES ($1, $2, $3, $4)
ON CONFLICT (delivery_id) DO NOTHING`
	notifySQL = `SELECT pg_notify('` + queue.ChannelInbox + `', '')`
)

// Results of plumbline_webhook_deliveries_total (Spec 10.4.3).
const (
	ResultAccepted     = "accepted"
	ResultDuplicate    = "duplicate"
	ResultBadSignature = "bad-signature"
	ResultTooLarge     = "too-large"
	ResultBadRequest   = "bad-request"
	ResultUnavailable  = "unavailable"
)

// EventOther is the event label of a delivery whose X-GitHub-Event header
// is absent or not in MetricEvents.
const EventOther = "other"

// MetricEvents is the fixed set of the label event of
// plumbline_webhook_deliveries_total: the events of the map of Spec 4.5.4
// and EventOther. The caller passes it to metrics.NewWebhook.
//
// Design choice: the header comes from the internet, before and after the
// signature check, so a value outside this set gets EventOther. Thus the
// label has a fixed set of values (Spec 10.4.1). The names are the event
// values of the GitHub map; the package does not import the GitHub adapter
// (only the platform contract), and a test of internal/platform/github
// checks that the list holds each event of its map.
var MetricEvents = []string{
	"ping", "installation", "installation_repositories",
	"repository", "push", "pull_request", "issues",
	"issue_comment", "check_suite", "check_run", "status",
	"security_advisory", EventOther,
}

// DB is the part of a pgx pool that the webhook role uses: the inbox insert
// and the readiness check. *pgxpool.Pool implements it.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Ping(ctx context.Context) error
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Options configure the intake handler.
type Options struct {
	// Verifier checks the signature and the headers (Spec 4.5.1 steps 2 and 3).
	Verifier platform.WebhookVerifier
	// DB logs in as plumbline_webhook (Spec 3.2.12, NFR-SEC-005).
	DB DB
	// Platform is the value of webhook_inbox.platform and of the metric label
	// platform: platform.type (Spec 9.2), for example "github".
	Platform string
	// Deliveries is plumbline_webhook_deliveries_total of metrics.Webhook; nil
	// counts nothing.
	Deliveries *prometheus.CounterVec
	// Health gives the readiness of /readyz and /health; nil serves only
	// POST /webhook.
	Health *Health
	// Log receives the rejections and the insert errors; nil discards them.
	Log *slog.Logger
	// BodyBudget is the number of body bytes that the handler holds at the
	// same time; 0 gives DefaultBodyBudget. It must be at least
	// MaxBodyBytes.
	BodyBudget int64
	// BudgetWait is the longest wait for the body budget; 0 gives
	// DefaultBudgetWait.
	BudgetWait time.Duration
}

// Handler is the intake handler of plumbline-webhook on port 8080.
type Handler struct {
	verifier   platform.WebhookVerifier
	peeker     platform.DeliveryPeeker // nil if the verifier has no Peek
	db         DB
	platform   string
	deliveries *prometheus.CounterVec
	log        *slog.Logger
	budget     *semaphore.Weighted // the body budget (reserve)
	budgetWait time.Duration
}

// New returns the handler of POST /webhook.
func New(o Options) (*Handler, error) {
	if o.Verifier == nil || o.DB == nil || o.Platform == "" {
		return nil, errors.New("webhook: verifier, database and platform are required")
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if o.BodyBudget == 0 {
		o.BodyBudget = DefaultBodyBudget
	}
	if o.BodyBudget < MaxBodyBytes {
		return nil, errors.New("webhook: the body budget is smaller than the body cap")
	}
	if o.BudgetWait <= 0 {
		o.BudgetWait = DefaultBudgetWait
	}
	peeker, _ := o.Verifier.(platform.DeliveryPeeker)
	return &Handler{verifier: o.Verifier, peeker: peeker, db: o.DB, platform: o.Platform, deliveries: o.Deliveries, log: log,
		budget: semaphore.NewWeighted(o.BodyBudget), budgetWait: o.BudgetWait}, nil
}

// Mux returns the routes of port 8080 of plumbline-webhook (Spec 7.1):
// POST /webhook and, with h, /livez, /readyz and /health (Spec 7.10).
func Mux(wh *Handler, h *Health) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("POST /webhook", wh)
	if h != nil {
		h.Register(mux, true)
	}
	return mux
}

// ServeHTTP runs the steps of Spec 4.5.1 for one request.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	peek := h.peek(r.Header)
	event := eventLabel(peek.Event)

	// Step 1: the body up to 25 MiB; a larger body gets 413. A declared
	// length above the cap gets 413 before the read (Spec 11.5.1 TM-03).
	if r.ContentLength > MaxBodyBytes {
		h.answer(w, http.StatusRequestEntityTooLarge, event, ResultTooLarge, "payload too large")
		return
	}
	release, ok := h.reserve(r.Context(), r.ContentLength)
	if !ok {
		h.log.Warn("webhook refused: the body memory budget is in use",
			"delivery_id", truncate(peek.ID, maxDeliveryID), "event", event, "content_length", r.ContentLength)
		h.answer(w, http.StatusServiceUnavailable, event, ResultUnavailable, "intake busy")
		return
	}
	defer release()
	body, err := readBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.answer(w, http.StatusRequestEntityTooLarge, event, ResultTooLarge, "payload too large")
			return
		}
		// Design choice: a body that cannot be read (the client went away)
		// is a bad request; no row exists.
		h.answer(w, http.StatusBadRequest, event, ResultBadRequest, "cannot read the request body")
		return
	}

	// Steps 2 and 3: signature (401), then the headers (400). The body is
	// not parsed (ADR-029).
	d, err := h.verifier.Verify(r.Header, body)
	if err != nil {
		if errors.Is(err, platform.ErrMissingHeader) {
			h.answer(w, http.StatusBadRequest, event, ResultBadRequest, "missing event or delivery header")
			return
		}
		// platform.ErrBadSignature and each other verify error are a bad or
		// absent signature (fail closed).
		h.log.Warn("webhook rejected: invalid signature",
			"delivery_id", truncate(peek.ID, maxDeliveryID), "event", event)
		h.answer(w, http.StatusUnauthorized, event, ResultBadSignature, "invalid signature")
		return
	}
	// Design choice: a delivery ID above the CHECK of webhook_inbox (128
	// characters, Spec 3.2.8) is a bad header (400), not a failed insert (503).
	if len(d.ID) > maxDeliveryID {
		h.answer(w, http.StatusBadRequest, event, ResultBadRequest, "delivery header too long")
		return
	}

	// Steps 4 to 6: the insert of the raw body; 202 also for a duplicate; 503
	// if the insert fails. No database error text in the answer (Spec 2.8.3).
	inserted, err := h.insert(r.Context(), d, body)
	if err != nil {
		h.log.Error("webhook inbox insert failed", "delivery_id", d.ID, "event", d.Event, "error", err.Error())
		h.answer(w, http.StatusServiceUnavailable, event, ResultUnavailable, "inbox unavailable")
		return
	}
	result := ResultAccepted
	if !inserted {
		result = ResultDuplicate
	}
	h.log.Debug("webhook accepted", "delivery_id", d.ID, "event", d.Event, "duplicate", !inserted)
	h.count(event, result)
	writeJSON(w, http.StatusAccepted, struct{}{})
}

// reserve takes the part of the body budget for a body of the declared
// length n (Spec 11.5.1 TM-03): n bytes, or MaxBodyBytes for a body without
// a Content-Length. It waits at most budgetWait. ok is false if the budget
// stays in use; release gives the part back after the request.
func (h *Handler) reserve(ctx context.Context, n int64) (release func(), ok bool) {
	if n < 0 {
		n = MaxBodyBytes
	}
	ctx, cancel := context.WithTimeout(ctx, h.budgetWait)
	defer cancel()
	if err := h.budget.Acquire(ctx, n); err != nil {
		return nil, false
	}
	return func() { h.budget.Release(n) }, true
}

// readBody reads the body up to MaxBodyBytes. A body with a Content-Length
// gets one buffer of that size, so the read makes no larger copies than
// the part of the budget that reserve took.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var buf bytes.Buffer
	if r.ContentLength >= 0 {
		buf.Grow(int(r.ContentLength) + bytes.MinRead)
	}
	_, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	return buf.Bytes(), err
}

// insert runs the statement of Spec 3.3.11 in one transaction. inserted is
// false for a repeated delivery ID (command tag INSERT 0 0).
func (h *Handler) insert(ctx context.Context, d platform.Delivery, body []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, InsertTimeout)
	defer cancel()
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, insertSQL, d.ID, h.platform, d.Event, body)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, notifySQL); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (h *Handler) answer(w http.ResponseWriter, status int, event, result, msg string) {
	h.count(event, result)
	writeJSON(w, status, errorBody{Error: msg})
}

func (h *Handler) count(event, result string) {
	if h.deliveries != nil {
		h.deliveries.WithLabelValues(h.platform, event, result).Inc()
	}
}

// peek reads the unchecked event and delivery ID of a request for the
// metric label and the log; without a DeliveryPeeker both are empty.
func (h *Handler) peek(hd http.Header) platform.Delivery {
	if h.peeker == nil {
		return platform.Delivery{}
	}
	return h.peeker.Peek(hd)
}

func eventLabel(header string) string {
	if header != EventOther && slices.Contains(MetricEvents, header) {
		return header
	}
	return EventOther
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
