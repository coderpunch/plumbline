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
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/places"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/store"
)

// MaxBodyBytes is the body cap of Spec 4.5.1 step 1: GitHub caps payloads at
// 25 MB (prototype:internal/httpserver/httpserver.go:L32).
const MaxBodyBytes = 25 << 20

// firstPart is the part of a body that each request reads before it takes
// bytes from the body budget (Spec 4.5.1 step 1). With bytes.MinRead it makes
// a buffer of 64 KiB.
//
// Design choice: a client without the secret can declare a length and then
// send nothing. Such a client holds only its connection, so it does not stop
// the deliveries of other clients. The listeners of the role have at most
// 144 connections (Spec 7.1), so all first parts need at most 9 MiB.
const firstPart = 64<<10 - bytes.MinRead

// The body budget is the number of request body bytes that one process holds
// in memory at the same time (Spec 4.5.1 step 1, Spec 11.5.1 TM-03), without
// the first parts. It has two parts.
//
// Design choice: the body read comes before the signature check (Spec
// 4.5.1), so a client without the secret can make the role hold bodies.
// The cap of 25 MiB limits one body, the budget limits all bodies together.
// The insert makes one copy of a body, the write buffer of the database
// driver (insertRow), and the pool has 4 connections (Spec 3.1.1). So the
// bodies and their copies need at most 9 + 57 + 2 x 25 + 2 x 1 = 118 MiB, and
// the role has 256Mi (Spec 10.2.3, Spec 12).
const (
	// DefaultBodyBudget is the part for the bodies above smallBody and for
	// those without a Content-Length: two bodies at the cap.
	DefaultBodyBudget = 2 * MaxBodyBytes
	// smallBudget is the part for the bodies up to smallBody. GitHub
	// deliveries are mostly much smaller, so a few slow requests with large
	// bodies do not stop them.
	smallBudget = 7 << 20
	smallBody   = 1 << 20
)

// BodyReadTimeout is the read deadline of a body, from the start of the
// handler, which is the end of the header (Spec 4.5.1 step 1, Spec 7.1).
//
// Design choice: GitHub gives up after 10 s, so a longer read has no use. A
// slow client then holds its part of the body budget for 10 s and not for the
// 60 s of the ReadTimeout. The header has 10 s of its own, so such a client
// holds its connection for at most 20 s.
const BodyReadTimeout = 10 * time.Second

// DefaultBudgetWait is the longest wait of a request for its part of the
// body budget.
//
// Design choice: 2 s leaves most of the 10 s of GitHub (Spec 4.5.1) for the
// read and the insert. A request that waits longer gets 503 with the
// result unavailable. GitHub does not send a failed delivery again by
// itself: the redelivery of App Sync (Spec 4.2.6) and the schedules find
// the change later.
const DefaultBudgetWait = 2 * time.Second

// maxWaiting is the number of requests with a large body that wait for their
// part of the body budget at the same time (Spec 4.5.1 step 1). The next one
// gets 503 at once.
//
// Design choice: only the connections limit the requests that wait for the
// part for small bodies. GitHub can send many deliveries at the same moment,
// and each of them gets its bytes in a short time. A request that waits holds
// only its first part.
const maxWaiting = 16

// busyRetryAfter is the Retry-After, in seconds, of the 503 for a body budget
// that is in use (Spec 4.5.1 step 1).
const busyRetryAfter = "5"

// maxDeliveryID is the CHECK of webhook_inbox.delivery_id (Spec 3.2.8).
const maxDeliveryID = 128

// maxLogText is the longest value of a header in a log line. The client
// chooses the value.
const maxLogText = 256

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
	// BodyBudget is the part of the body budget for large bodies; 0 gives
	// DefaultBodyBudget. It must be at least MaxBodyBytes.
	BodyBudget int64
	// BudgetWait is the longest wait for the body budget; 0 gives
	// DefaultBudgetWait.
	BudgetWait time.Duration
}

// Handler is the intake handler of plumbline-webhook on port 8080.
type Handler struct {
	verifier    platform.WebhookVerifier
	peeker      platform.DeliveryPeeker // nil if the verifier has no Peek
	db          DB
	platform    string
	deliveries  *prometheus.CounterVec
	log         *slog.Logger
	large       *semaphore.Weighted // the two parts of the body budget (reserve)
	small       *semaphore.Weighted
	waiting     *places.Places // the requests that wait for the large part
	budgetWait  time.Duration
	bodyTimeout time.Duration // BodyReadTimeout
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
		large: semaphore.NewWeighted(o.BodyBudget), small: semaphore.NewWeighted(smallBudget),
		waiting: places.New(maxWaiting, 0), budgetWait: o.BudgetWait, bodyTimeout: BodyReadTimeout}, nil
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
	body, release, err := h.readBody(w, r)
	defer release()
	if errors.Is(err, errBusy) {
		h.log.Warn("webhook refused: the body memory budget is in use",
			"delivery_id", truncate(peek.ID, maxDeliveryID), "event", event, "content_length", r.ContentLength)
		w.Header().Set("Retry-After", busyRetryAfter)
		h.answer(w, http.StatusServiceUnavailable, event, ResultUnavailable, "intake busy")
		return
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.answer(w, http.StatusRequestEntityTooLarge, event, ResultTooLarge, "payload too large")
			return
		}
		// Design choice: a body that cannot be read (the client went away, or
		// it was slower than BodyReadTimeout) is a bad request; no row exists.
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
		h.log.Error("webhook inbox insert failed", "delivery_id", d.ID, "event", truncate(d.Event, maxLogText), "error", err.Error())
		h.answer(w, http.StatusServiceUnavailable, event, ResultUnavailable, "inbox unavailable")
		return
	}
	result := ResultAccepted
	if !inserted {
		result = ResultDuplicate
	}
	h.log.Debug("webhook accepted", "delivery_id", d.ID, "event", truncate(d.Event, maxLogText), "duplicate", !inserted)
	h.count(event, result)
	writeJSON(w, http.StatusAccepted, struct{}{})
}

// errBusy: a body got no bytes of the body budget.
var errBusy = errors.New("webhook: the body memory budget is in use")

// readBody reads the body up to MaxBodyBytes (Spec 4.5.1 step 1): first at
// most firstPart bytes, then, for a longer body, its bytes from the body
// budget and the rest. release gives the bytes back after the request; it is
// never nil.
func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) (body []byte, release func(), err error) {
	release = func() {}
	// net/http ends the deadline with the body, so it does not cut the insert.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.bodyTimeout))
	n := r.ContentLength
	if n < 0 {
		n = MaxBodyBytes
	}
	src := http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	body, err = readAll(io.LimitReader(src, firstPart), min(n, firstPart))
	if err != nil || len(body) < firstPart || n == firstPart {
		return body, release, err
	}
	free, ok := h.reserve(r.Context(), n)
	if !ok {
		return nil, release, errBusy
	}
	body, err = readAll(io.MultiReader(bytes.NewReader(body), src), n)
	return body, free, err
}

// readAll reads r, which has at most n bytes, to its end. The buffer has its
// full size from the start: a buffer that grows holds its old and its new
// bytes at the same time, more than the request took from the body budget.
func readAll(r io.Reader, n int64) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(int(n) + bytes.MinRead)
	_, err := buf.ReadFrom(r)
	return buf.Bytes(), err
}

// reserve takes n bytes for a body from its part of the body budget (Spec
// 4.5.1 step 1). While this part is in use, the request waits at most
// budgetWait, and at most maxWaiting requests wait for the large part at the
// same time. ok is false for a request that gets no bytes; release gives them
// back after the request.
func (h *Handler) reserve(ctx context.Context, n int64) (release func(), ok bool) {
	budget := h.large
	if n <= smallBody {
		budget = h.small
	}
	if !budget.TryAcquire(n) {
		if budget == h.large {
			if !h.waiting.Take(ctx) {
				return nil, false
			}
			defer h.waiting.Leave()
		}
		ctx, cancel := context.WithTimeout(ctx, h.budgetWait)
		defer cancel()
		if err := budget.Acquire(ctx, n); err != nil {
			return nil, false
		}
	}
	return func() { budget.Release(n) }, true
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
	defer store.Rollback(ctx, tx)
	rows, err := insertRow(ctx, tx.Conn(), []byte(d.ID), []byte(h.platform), []byte(d.Event), body)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, notifySQL); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return rows == 1, nil
}

// insertRow runs insertSQL on conn, inside the transaction of insert. values
// are its parameters in the binary format, which for a text is its bytes. It
// returns the number of new rows.
//
// Design choice (Spec 3.3.11, ADR-040): it uses the protocol level of the
// driver. Exec of pgx keeps the last parameters of a statement in the idle
// connection, up to 25 MiB for each connection of the pool. ExecParams keeps
// nothing, and its write buffer is the only copy of the body. The room for
// all messages of the statement comes first: without it, a body can fill the
// buffer to its end, and then the few bytes after the body make a second,
// larger copy.
func insertRow(ctx context.Context, conn *pgx.Conn, values ...[]byte) (int64, error) {
	n := room(len(insertSQL) + 256) // the bytes of the messages around the values
	for _, v := range values {
		n += room(len(v))
	}
	conn.PgConn().Frontend().Send(n)
	res := conn.PgConn().ExecParams(ctx, insertSQL, values, nil, []int16{pgx.BinaryFormatCode}, nil).Read()
	if res.Err != nil {
		// pgx does not see this statement, so the role counts its error
		// through the tracer of the pool (Spec 10.4.2).
		if t := conn.Config().Tracer; t != nil {
			tctx := t.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: insertSQL})
			t.TraceQueryEnd(tctx, conn, pgx.TraceQueryEndData{Err: res.Err})
		}
		if pgconn.SafeToRetry(res.Err) {
			// The statement did not start, so the empty write buffer is still
			// in the connection.
			_ = conn.Close(ctx)
		}
	}
	return res.CommandTag.RowsAffected(), res.Err
}

// room is a message of 0 bytes. Its encoding gives the write buffer of a
// connection room for the next messages.
type room int

func (room) Frontend()           {}
func (room) Decode([]byte) error { return nil }
func (n room) Encode(dst []byte) ([]byte, error) {
	return slices.Grow(dst, int(n)), nil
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
