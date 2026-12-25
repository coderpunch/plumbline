package httpcache

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/singleflight"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// The values of the label result of plumbline_depot_http_requests_total
// (Spec 10.4.6) and of the header X-Plumbline-Depot (Spec 6.6).
const (
	ResultHit         = "hit"
	ResultMiss        = "miss"
	ResultRevalidated = "revalidated"
	ResultStale       = "stale"
	ResultCoalesced   = "coalesced"
	ResultBypass      = "bypass"
	ResultNegative    = "negative"
	ResultRefused     = "refused"
	ResultError       = "error"
)

// resultGone is the result of a request whose client went away before
// depot-http answered: no answer reached a client, so it counts no result.
//
// Design choice: Spec 10.4.6 counts error only for a client request that
// ended with 502 or 504, and Spec 6.6 step 8 gives 502 or 504 only for an
// upstream error or timeout. A canceled request is neither; it is not
// counted, and its log line is at debug.
const resultGone = ""

// HeaderDepot carries the result word of each mirror answer (Spec 6.6).
const HeaderDepot = "X-Plumbline-Depot"

// UncacheableFor is the life of the mark uncacheable of a key (Spec 6.6
// "Single flight": 60 s, initial).
const UncacheableFor = 60 * time.Second

// MaxHostLabels is the number of distinct values of the label host that the
// process keeps; it counts other hosts as other (Spec 6.10, initial 100).
const MaxHostLabels = 100

// HostOther is the label host of a host outside the allowlist or above
// MaxHostLabels (Spec 6.10, Spec 10.4.1).
const HostOther = "other"

// The route labels of port 8443 (Spec 10.4.2: the route template).
const (
	RouteMirror = "/m/{host}/{path...}"
	RouteMC     = "/mc/{path...}"
	RouteReadyz = "/readyz"
)

// credentialHeaders refuse a mirror request (Spec 6.6 step 2, rule I6,
// ADR-030). depot-http never logs their values.
var credentialHeaders = []string{"Authorization", "Cookie", "Proxy-Authorization", "Private-Token"}

// Options configure the mirror handler of port 8443.
type Options struct {
	Allowlist *Allowlist
	Store     *DiskStore
	// Budget is the per-host budget; nil gives NewHostBudget(Allowlist,
	// DefaultBudget, Now).
	Budget        Budget
	DefaultBudget config.Budget
	Upstream      *Upstream
	// Metrics are the depot-http metrics (Spec 10.4.6); nil registers them
	// on a registry of their own.
	Metrics *metrics.DepotHTTP
	// MaxObjectBytes is depot.http.maxObjectBytes: a larger body is sent and
	// not stored (Spec 6.6 "Store rules").
	MaxObjectBytes int64
	// MaxQueueWait is depot.http.maxQueueWait: the longest wait over the
	// budget before 429 budget-exceeded.
	MaxQueueWait time.Duration
	// RedirectMaxHops is depot.http.redirectMaxHops.
	RedirectMaxHops int
	// Version is the version of User-Agent: plumbline/<version> (ADR-019).
	Version string
	// Ready is the readiness check of GET /readyz on port 8443 (Spec 6.6);
	// nil answers 503 not ready.
	Ready func(ctx context.Context) (int, string)
	// MergeConfidence serves the /mc/ paths while
	// depot.mergeConfidence.enabled is true (the proxy of Spec 6.12,
	// mcproxy.Proxy). Nil: each /mc/ path gets the plain 404 of Spec 6.6.
	MergeConfidence http.Handler
	Now             func() time.Time
	Log             *slog.Logger
}

// Handler serves port 8443 of depot-http: GET and HEAD /m/<host>/<path>,
// /mc/ (the Merge Confidence proxy of Spec 6.12 while it is on, else 404)
// and GET /readyz (Spec 6.6 "Listeners and paths").
type Handler struct {
	o      Options
	budget Budget
	m      *metrics.DepotHTTP
	flight singleflight.Group
	stats  *hostStats
	labels *hostLabels

	mu          sync.Mutex
	uncacheable map[string]time.Time
}

// NewHandler returns the handler of port 8443.
func NewHandler(o Options) (*Handler, error) {
	if o.Allowlist == nil || o.Store == nil || o.Upstream == nil {
		return nil, errors.New("httpcache: Allowlist, Store and Upstream are required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	h := &Handler{o: o, budget: o.Budget, m: o.Metrics, stats: newHostStats(),
		labels: newHostLabels(o.Allowlist), uncacheable: map[string]time.Time{}}
	if h.budget == nil {
		h.budget = NewHostBudget(o.Allowlist, o.DefaultBudget, o.Now)
	}
	if h.m == nil {
		m, err := metrics.NewDepotHTTP(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		h.m = m
	}
	return h, nil
}

// ServeHTTP routes port 8443. It sets Request.Pattern to the route
// template, so the request metrics get it (server.PatternRoute).
//
// Design choice: no http.ServeMux in front of the mirror. A mux cleans a
// path with "//", "." or ".." and redirects; the mirror must keep the
// escaped path byte for byte (Spec 6.6).
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.RequestURI
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	switch {
	case path == "/readyz" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		r.Pattern = http.MethodGet + " " + RouteReadyz
		status, body := http.StatusServiceUnavailable, "not ready"
		if h.o.Ready != nil {
			status, body = h.o.Ready(r.Context())
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	case strings.HasPrefix(path, "/m/"):
		r.Pattern = RouteMirror
		h.mirror(w, r)
	case path == "/mc" || strings.HasPrefix(path, "/mc/"):
		// Spec 6.6: with depot.mergeConfidence.enabled: true, the /mc/
		// paths get the answers of the proxy of Spec 6.12 (it checks the
		// method, the path and the query itself); with the switch off,
		// each /mc/ path gets the plain 404.
		r.Pattern = RouteMC
		if h.o.MergeConfidence != nil {
			h.o.MergeConfidence.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// reply counts the result of one mirror request (Spec 10.4.6) and the
// bytes sent to the client.
type reply struct {
	http.ResponseWriter
	n int64
}

func (c *reply) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *reply) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// mirrorRequest is a parsed mirror request.
type mirrorRequest struct {
	host       string
	entry      *HostEntry
	class      Class
	normalized string // https://<host>/<path>?<query>
	accept     string
}

// parseMirror splits the request target /m/<host>/<path>?<query>. It keeps
// the escaped path and the query byte for byte (Spec 6.6).
func parseMirror(target string) (host, tail, path string) {
	rest := strings.TrimPrefix(target, "/m/")
	i := strings.IndexAny(rest, "/?")
	if i < 0 {
		return rest, "/", "/"
	}
	host, tail = rest[:i], rest[i:]
	if tail[0] == '?' {
		tail = "/" + tail
	}
	path = tail
	if j := strings.IndexByte(path, '?'); j >= 0 {
		path = path[:j]
	}
	return host, tail, path
}

// dotSegment reports whether the escaped path has a "." or ".." segment,
// also percent-encoded.
func dotSegment(path string) bool {
	for seg := range strings.SplitSeq(path, "/") {
		s := strings.ReplaceAll(strings.ToLower(seg), "%2e", ".")
		if s == "." || s == ".." {
			return true
		}
	}
	return false
}

func (h *Handler) mirror(w http.ResponseWriter, r *http.Request) {
	c := &reply{ResponseWriter: w}
	host, tail, path := parseMirror(r.RequestURI)
	label, result := HostOther, ResultRefused
	var entry *HostEntry
	defer func() {
		// A client that went away before its answer counts no result
		// (resultGone).
		if result != resultGone {
			h.count(label, host, entry != nil, result, c.n)
		}
	}()

	// Step 1: the host, the path and the method against the allowlist.
	if ValidHost(host) {
		entry = h.o.Allowlist.Lookup(host)
	}
	if entry == nil {
		refuse(c, CodeHostNotAllowed)
		return
	}
	label = h.labels.label(host)
	class, ok := entry.Classify(path)
	// Design choice: a "." or ".." segment, or a path that the Go client
	// cannot send byte for byte, gets path-not-allowed: the upstream would
	// resolve it to another path than the rule saw.
	if !ok || dotSegment(path) || !sendable(host, tail) {
		refuse(c, CodePathNotAllowed)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		refuse(c, CodeMethodNotAllowed)
		return
	}
	// Step 2: a credential header gets 400 and no upstream request (rule
	// I6, ADR-030).
	for _, k := range credentialHeaders {
		if _, has := r.Header[http.CanonicalHeaderKey(k)]; has {
			refuse(c, CodeCredentialsNotAllowed)
			return
		}
	}
	mr := mirrorRequest{host: host, entry: entry, class: class, normalized: "https://" + host + tail,
		accept: r.Header.Get("Accept")}
	result = h.serve(c, r, mr)
}

// sendable reports whether the Go client sends the path and the query of
// tail unchanged.
func sendable(host, tail string) bool {
	u, err := url.Parse("https://" + host + tail)
	if err != nil {
		return false
	}
	return u.RequestURI() == tail
}

func refuse(w http.ResponseWriter, code string) {
	w.Header().Set(HeaderDepot, ResultRefused)
	writeError(w, code, 0)
}

// serve runs steps 3 to 10 of Spec 6.6 "Request handling" and returns the
// result word.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request, mr mirrorRequest) string {
	ctx := r.Context()
	// Step 3: pass forwards and does not store.
	if mr.class == ClassPass {
		return h.forward(w, r, mr, false, nil)
	}
	// Step 4: a fresh entry is a hit, or negative for a stored 404 or 410.
	key := Key(mr.normalized, "")
	if h.o.Store.HasVariants(mr.normalized) {
		key = Key(mr.normalized, VaryHash(mr.accept))
	}
	e, body, err := h.o.Store.Get(ctx, key)
	if err == nil && h.o.Now().Before(e.FreshUntil) {
		res := ResultHit
		if e.Status != http.StatusOK {
			res = ResultNegative
		}
		serveEntry(w, r, e, body, res)
		return res
	}
	var old *Entry
	if err == nil {
		_ = body.Close()
		old = e
	}
	// A HEAD request uses the GET entry; a HEAD miss goes upstream as HEAD
	// and is not stored (Spec 6.6). A HEAD of an entry that is not fresh
	// goes upstream as HEAD too; an upstream failure serves the entry inside
	// stale-if-error (Spec 6.6 step 8, Spec 6.9).
	if r.Method == http.MethodHead {
		return h.forward(w, r, mr, true, old)
	}
	// The key of the flight and of the mark uncacheable is the key of step 4
	// (Spec 6.6 "Single flight": one flight for each key). Without stored
	// variants it is the plain key for each Accept value, so the
	// revalidation of a plain entry is one flight. Design choice (M2 review
	// DH-R1-02): an answer of a plain flight that names Accept in Vary is
	// stored under the variant of the Accept of the leader; a waiter with
	// another Accept does not take it (below).
	fk := key
	// again is the own fetch without validators of a request whose stored
	// or revalidated entry went before its read (finish).
	again := func(k string) func() outcome {
		return func() outcome { return h.fetch(ctx, mr, nil, k) }
	}
	if h.isUncacheable(fk) {
		// The mark uncacheable: no single flight, an own upstream request
		// under the host budget (Spec 6.6 "Single flight").
		return h.finish(w, r, h.fetch(ctx, mr, old, fk), true, again(fk))
	}
	// Step 5: the single flight of the key. The leader fetches; the flight
	// does not end with the client of the leader, so it uses a context
	// without its cancel (the upstream timeouts bound it).
	var mine *outcome
	v, _, _ := h.flight.Do(fk, func() (any, error) {
		o := h.fetch(context.WithoutCancel(ctx), mr, old, fk)
		mine = &o
		shared := o
		shared.stream = nil
		return shared, nil
	})
	if mine != nil {
		return h.finish(w, r, *mine, true, again(fk))
	}
	o := v.(outcome)
	if o.kind == kindNotStored {
		// The leader got an answer that depot-http does not store: each
		// waiter sends its own upstream request under the host budget.
		return h.finish(w, r, h.fetch(ctx, mr, old, fk), true, again(fk))
	}
	if own := Key(mr.normalized, VaryHash(mr.accept)); o.kind != kindError &&
		!strings.HasSuffix(o.key, ":") && o.key != own {
		// The leader stored the variant of another Accept value (Spec 6.4):
		// this waiter fetches its own variant. The leader replaced the
		// plain entry, so there is no entry to revalidate.
		return h.finish(w, r, h.fetch(ctx, mr, nil, own), true, again(own))
	}
	return h.finish(w, r, o, false, again(fk))
}

// serveEntry serves a stored answer: a 200 with http.ServeContent (Range,
// If-None-Match and If-Modified-Since of the client from the stored file),
// a negative entry with its status. It adds X-Plumbline-Depot (Spec 6.6).
func serveEntry(w http.ResponseWriter, r *http.Request, e *Entry, body io.ReadSeekCloser, result string) {
	defer func() { _ = body.Close() }()
	hd := w.Header()
	hd.Set(HeaderDepot, result)
	for _, k := range storedHeaders {
		if v := e.Header.Get(k); v != "" {
			hd.Set(k, v)
		}
	}
	if e.Status != http.StatusOK {
		w.WriteHeader(e.Status)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, body)
		}
		return
	}
	var mod time.Time
	if lm := e.Header.Get("Last-Modified"); lm != "" {
		mod, _ = http.ParseTime(lm)
	}
	http.ServeContent(w, r, "", mod, body)
}

// outcome is the result of one upstream fetch.
type outcome struct {
	kind       outcomeKind
	key        string // the entry to serve: kindStored, kindRevalidated, kindStale
	result     string // the result word of the leader
	code       string // kindError
	retryAfter time.Duration
	stream     *stream // kindNotStored: the answer for the leader only
}

type outcomeKind int

const (
	kindStored outcomeKind = iota
	kindRevalidated
	kindStale
	kindError
	kindNotStored
)

// finish sends the outcome to the client and returns the result word. A
// waiter of the flight counts coalesced when it gets the stored answer; a
// waiter of a failed flight gets the error of the leader and counts its
// result.
//
// Design choice: Spec 6.6 step 5 counts each other member coalesced, and
// Spec 10.4.6 counts each client request that ended with 502 or 504 as
// error; a waiter that got a 502 or 504 counts error, a waiter that got a
// stale entry counts stale.
//
// again is nil or the own fetch without validators of this request. A
// stored or revalidated entry that went between the fetch and the read (a
// purge, which is safe at any time, or the LRU; Spec 6.6 "Admin API and
// deletion") is no upstream error: the request runs again once and serves
// that answer (Spec 6.6 steps 6 and 7).
func (h *Handler) finish(w http.ResponseWriter, r *http.Request, o outcome, leader bool, again func() outcome) string {
	// The flight runs on a context without the cancel of the client, and a
	// waiter waits in the flight: the client of either can be gone when its
	// outcome comes. Then nothing is sent and no result is counted (Spec
	// 10.4.6: a request whose client goes away before depot-http answers is
	// not counted). The flight has already stored its answer.
	if r.Context().Err() != nil {
		if o.stream != nil {
			o.stream.discard()
		}
		h.o.Log.Debug("depot-http client went away before the answer", "path", r.URL.Path)
		return resultGone
	}
	switch o.kind {
	case kindStored, kindRevalidated, kindStale:
		e, body, err := h.o.Store.Get(r.Context(), o.key)
		if err != nil {
			if o.kind != kindStale && again != nil {
				return h.finish(w, r, again(), true, nil)
			}
			// A stale entry that went: the upstream failed (step 8), so
			// the answer is the error.
			w.Header().Set(HeaderDepot, ResultError)
			writeError(w, CodeUpstreamError, 0)
			return ResultError
		}
		res := o.result
		if !leader && o.kind != kindStale {
			res = ResultCoalesced
		}
		serveEntry(w, r, e, body, res)
		return res
	case kindNotStored:
		if o.stream == nil {
			w.Header().Set(HeaderDepot, ResultError)
			writeError(w, CodeUpstreamError, 0)
			return ResultError
		}
		h.writeStream(w, r, o.stream, ResultBypass)
		return ResultBypass
	}
	if o.code == codeClientGone {
		return resultGone
	}
	res := ResultError
	if o.code == CodeBudgetExceeded {
		// Design choice: a 429 of the budget is not an error (error counts
		// only 502 and 504, Spec 6.9); depot-http refused the request.
		res = ResultRefused
	}
	w.Header().Set(HeaderDepot, res)
	writeError(w, o.code, o.retryAfter)
	return res
}

// acquire takes a budget token of the host and observes the wait (Spec
// 6.6 "Per-host budgets"). The wait ends after depot.http.maxQueueWait.
func (h *Handler) acquire(ctx context.Context, host, label string) (func(), *outcome) {
	bctx, cancel := context.WithTimeout(ctx, h.o.MaxQueueWait)
	defer cancel()
	start := time.Now()
	release, retryAfter, err := h.budget.Acquire(bctx, host)
	h.m.BudgetWait.WithLabelValues(label).Observe(time.Since(start).Seconds())
	if err != nil {
		if ctx.Err() != nil {
			// The client went away while it waited for a token.
			return nil, &outcome{kind: kindError, code: codeClientGone}
		}
		return nil, &outcome{kind: kindError, code: CodeBudgetExceeded, retryAfter: retryAfter}
	}
	return release, nil
}

func (h *Handler) request(mr mirrorRequest, method string, follow bool, old *Entry) upstreamRequest {
	label := h.labels.label(mr.host)
	u := upstreamRequest{
		method: method, url: mr.normalized, accept: mr.accept, ua: "plumbline/" + h.o.Version,
		entry: mr.entry, follow: follow, maxHops: h.o.RedirectMaxHops,
		observe: func(code string, d time.Duration) {
			if code == "" {
				code = "error"
			}
			h.m.UpstreamRequests.WithLabelValues(label, code).Inc()
			h.m.UpstreamDuration.WithLabelValues(label).Observe(d.Seconds())
		},
		inflight: func(delta float64) { h.m.UpstreamInflight.WithLabelValues(label).Add(delta) },
	}
	if old != nil && old.Status == http.StatusOK {
		// Step 5: a stale entry is revalidated with its validators; they go
		// to the request of its stored final URL ("Redirects").
		u.etag, u.modified = old.Header.Get("ETag"), old.Header.Get("Last-Modified")
		u.validatorURL = h.o.Store.FinalURL(old.Key)
	}
	return u
}

// forward sends a pass request or a HEAD of a stored class upstream and
// sends the answer to the client without a store (Spec 6.6 step 3,
// "Redirects": a pass request returns the redirect unchanged; a HEAD of a
// stored class follows the allowed redirects). The result is bypass.
//
// old is the stored entry of a HEAD that is not fresh, else nil. An
// upstream error, a timeout or a 5xx serves it inside stale-if-error (Spec
// 6.6 step 8, Spec 6.9: a stale entry is not a miss). Design choice: a 5xx
// outside stale-if-error goes to the client unchanged, as for a HEAD miss.
func (h *Handler) forward(w http.ResponseWriter, r *http.Request, mr mirrorRequest, head bool, old *Entry) string {
	label := h.labels.label(mr.host)
	release, fail := h.acquire(r.Context(), mr.host, label)
	if fail != nil {
		return h.finish(w, r, *fail, true, nil)
	}
	resp, err := h.o.Upstream.do(r.Context(), h.request(mr, r.Method, head, nil))
	if err != nil {
		release()
		return h.finish(w, r, h.failure(mr, old, errorCode(err), err), true, nil)
	}
	if resp.StatusCode >= 500 && h.staleUsable(old) {
		drain(resp)
		release()
		return h.finish(w, r, h.failure(mr, old, CodeUpstreamError, errors.New(resp.Status)), true, nil)
	}
	h.writeStream(w, r, &stream{resp: resp, release: release, rest: true}, ResultBypass)
	return ResultBypass
}

// fetch is the upstream part of steps 5 to 10 for a class that depot-http
// stores. fk is the key of the flight and of the mark uncacheable.
func (h *Handler) fetch(ctx context.Context, mr mirrorRequest, old *Entry, fk string) outcome {
	label := h.labels.label(mr.host)
	release, fail := h.acquire(ctx, mr.host, label)
	if fail != nil {
		return *fail
	}
	resp, err := h.o.Upstream.do(ctx, h.request(mr, http.MethodGet, true, old))
	if err != nil {
		release()
		return h.failure(mr, old, errorCode(err), err)
	}
	ttl := ClassTTLs[mr.class]
	switch st := resp.StatusCode; {
	case st == http.StatusNotModified && old != nil && old.Status == http.StatusOK:
		// Step 6: a 304 refreshes the fresh time of the entry.
		drain(resp)
		release()
		fresh := h.o.Now().Add(ttl.Fresh)
		_, err := h.o.Store.Refresh(old.Key, fresh, fresh.Add(ttl.StaleIfError), resp.Header)
		switch {
		case errors.Is(err, ErrNotFound):
			// The entry went during the revalidation (a purge, which is
			// safe at any time, or the LRU; Spec 6.6 "Admin API and
			// deletion"): the 304 has no body to serve. The flight sends
			// the GET again without validators and stores its answer.
			return h.fetch(ctx, mr, nil, fk)
		case err != nil:
			// Spec 6.9 "depot-http disk full or write error": serve
			// without a store. The upstream confirmed the stored body; only
			// the new fresh time is lost.
			h.o.Log.Warn("depot-http store write failed; serving without a store", "host", mr.host, "error", err.Error())
		}
		return outcome{kind: kindRevalidated, key: old.Key, result: ResultRevalidated}
	case st >= 500:
		// Step 8: a 5xx serves a stale entry, else 502.
		drain(resp)
		release()
		return h.failure(mr, old, CodeUpstreamError, errors.New(resp.Status))
	case st == http.StatusOK, (st == http.StatusNotFound || st == http.StatusGone) && ttl.Negatives:
		// Step 7.
		return h.store(mr, old, fk, resp, release)
	}
	// Step 9 (429 and 403 with their Retry-After) and step 10 (each other
	// status): to the client unchanged, not stored, the key uncacheable.
	h.markUncacheable(fk)
	return outcome{kind: kindNotStored, result: ResultBypass, stream: &stream{resp: resp, release: release, rest: true}}
}

// failure is step 8: an upstream error or timeout serves the old entry
// inside stale-if-error; else the error code.
func (h *Handler) failure(mr mirrorRequest, old *Entry, code string, err error) outcome {
	if code == codeClientGone {
		h.o.Log.Debug("depot-http client went away before the answer", "host", mr.host, "path", logPath(mr))
		return outcome{kind: kindError, code: code}
	}
	if (code == CodeUpstreamError || code == CodeUpstreamTimeout) && h.staleUsable(old) {
		h.logUpstream(mr, code+" (served stale)", err)
		return outcome{kind: kindStale, key: old.Key, result: ResultStale}
	}
	h.logUpstream(mr, code, err)
	return outcome{kind: kindError, code: code}
}

// staleUsable reports whether old is a stored entry inside its
// stale-if-error time (Spec 6.6 step 8).
func (h *Handler) staleUsable(old *Entry) bool {
	return old != nil && h.o.Now().Before(old.StaleIfErrorUntil)
}

// logUpstream logs an upstream failure with the host and the path, never
// the query (Spec 10.6). The error of the Go client names the full URL; the
// log takes its cause only.
func (h *Handler) logUpstream(mr mirrorRequest, code string, err error) {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	h.o.Log.Warn("depot-http upstream request failed", "host", mr.host, "path", logPath(mr), "code", code, "error", err.Error())
}

// logPath is the path of mr without its query (Spec 10.6).
func logPath(mr mirrorRequest) string {
	path := strings.TrimPrefix(mr.normalized, "https://"+mr.host)
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return path
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// cacheControlBlocks reports Cache-Control: no-store or private (Spec 6.6
// "Store rules", rule I6).
func cacheControlBlocks(h http.Header) bool {
	for _, v := range h.Values("Cache-Control") {
		for d := range strings.SplitSeq(v, ",") {
			name, _, _ := strings.Cut(strings.TrimSpace(d), "=")
			if strings.EqualFold(name, "no-store") || strings.EqualFold(name, "private") {
				return true
			}
		}
	}
	return false
}

// store is step 7: the body goes to a temporary file; after the full body
// is on disk, depot-http renames it into the store. An answer that
// depot-http does not store goes to the client of the leader (Spec 6.6
// "Single flight"), and the key gets the mark uncacheable.
func (h *Handler) store(mr mirrorRequest, old *Entry, fk string, resp *http.Response, release func()) outcome {
	notStored := func(s *stream) outcome {
		h.markUncacheable(fk)
		return outcome{kind: kindNotStored, result: ResultBypass, stream: s}
	}
	accept, star := varyOf(resp.Header)
	// Design choice: Vary: * names headers that depot-http cannot know; the
	// answer is not stored.
	if cacheControlBlocks(resp.Header) || star {
		return notStored(&stream{resp: resp, release: release, rest: true})
	}
	// A body above maxObjectBytes with a Content-Length: no temporary file.
	limit := h.objectLimit()
	if resp.ContentLength > limit {
		return notStored(&stream{resp: resp, release: release, rest: true})
	}
	t, err := h.o.Store.NewTemp()
	if err != nil {
		h.o.Log.Warn("depot-http store write failed; serving without a store", "host", mr.host, "error", err.Error())
		return notStored(&stream{resp: resp, release: release, rest: true})
	}
	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if t.Size()+int64(n) > limit {
				// Without a Content-Length: the written part, then the rest.
				return notStored(&stream{resp: resp, release: release, rest: true, temp: t, pending: append([]byte(nil), buf[:n]...)})
			}
			w, werr := t.Write(buf[:n])
			if werr != nil {
				// A disk write failure: serve without a store (Spec 6.6).
				h.o.Log.Warn("depot-http store write failed; serving without a store", "host", mr.host, "error", werr.Error())
				return notStored(&stream{resp: resp, release: release, rest: true, temp: t, pending: append([]byte(nil), buf[w:n]...)})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Remove()
			_ = resp.Body.Close()
			release()
			return h.failure(mr, old, errorCode(rerr), rerr)
		}
	}
	_ = resp.Body.Close()
	release()
	ttl := ClassTTLs[mr.class]
	now := h.o.Now()
	e := &Entry{URL: mr.normalized, Status: resp.StatusCode, Header: resp.Header, StoredAt: now}
	e.Key = Key(mr.normalized, "")
	if accept {
		e.Key = Key(mr.normalized, VaryHash(mr.accept))
	}
	if resp.StatusCode == http.StatusOK {
		e.FreshUntil = now.Add(ttl.Fresh)
		e.StaleIfErrorUntil = e.FreshUntil.Add(ttl.StaleIfError)
	} else {
		e.FreshUntil = now.Add(NegativeTTL)
		e.StaleIfErrorUntil = e.FreshUntil
	}
	// The final URL of the chain without its query: the hop that gets the
	// validators at the next revalidation (Spec 6.6 "Redirects").
	if err := h.o.Store.Commit(e, t, withoutQuery(resp.Request.URL.String())); err != nil {
		h.o.Log.Warn("depot-http store write failed; serving without a store", "host", mr.host, "error", err.Error())
		resp.Body = io.NopCloser(strings.NewReader(""))
		return notStored(&stream{resp: resp, release: func() {}, temp: t})
	}
	return outcome{kind: kindStored, key: e.Key, result: ResultMiss}
}

// objectLimit is the largest body that the store can keep:
// depot.http.maxObjectBytes, or the store limit depot.http.cacheMaxBytes
// when that is smaller.
//
// Spec 6.6 "Store rules" (a design decision of the spec): a body above
// cacheMaxBytes cannot stay in the store; it takes the path of a body above
// maxObjectBytes (sent, not stored, bypass), and the LRU of "Storage and
// eviction" deletes no other entry for it.
func (h *Handler) objectLimit() int64 {
	limit := h.o.MaxObjectBytes
	if m := h.o.Store.MaxBytes(); m > 0 && m < limit {
		limit = m
	}
	return limit
}

// stream is an answer that goes to the client without the store: the
// written part of a temporary file, a pending chunk, then the rest of the
// upstream body.
type stream struct {
	resp    *http.Response
	release func()
	temp    *Temp
	pending []byte
	rest    bool
}

// hopHeaders are the headers that do not pass to the client: the hop-by-hop
// headers, and Set-Cookie (Spec 6.6: depot-http never forwards Set-Cookie).
var hopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Set-Cookie": true,
}

// discard closes the upstream body, deletes the temporary file and gives
// back the budget slot of an answer that goes to no client.
func (s *stream) discard() {
	_ = s.resp.Body.Close()
	if s.temp != nil {
		s.temp.Remove()
	}
	s.release()
}

// writeStream sends s to the client with the upstream status and headers.
func (h *Handler) writeStream(w http.ResponseWriter, r *http.Request, s *stream, result string) {
	defer s.discard()
	hd := w.Header()
	for k, vs := range s.resp.Header {
		if !hopHeaders[http.CanonicalHeaderKey(k)] {
			hd[k] = append([]string(nil), vs...)
		}
	}
	hd.Set(HeaderDepot, result)
	w.WriteHeader(s.resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	if s.temp != nil {
		f, err := os.Open(s.temp.Name())
		if err != nil {
			return
		}
		_, err = io.Copy(w, io.LimitReader(f, s.temp.Size()))
		_ = f.Close()
		if err != nil {
			return
		}
	}
	if len(s.pending) > 0 {
		if _, err := w.Write(s.pending); err != nil {
			return
		}
	}
	if s.rest {
		_, _ = io.Copy(w, s.resp.Body)
	}
}

func (h *Handler) markUncacheable(key string) {
	now := h.o.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.uncacheable) > 1024 {
		for k, t := range h.uncacheable {
			if !now.Before(t) {
				delete(h.uncacheable, k)
			}
		}
	}
	h.uncacheable[key] = now.Add(UncacheableFor)
}

func (h *Handler) isUncacheable(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.uncacheable[key]
	if ok && !h.o.Now().Before(t) {
		delete(h.uncacheable, key)
		return false
	}
	return ok
}

// count adds one mirror request to the metrics (Spec 10.4.6) and to the
// counts of the admin stats (Spec 6.6).
func (h *Handler) count(label, host string, allowed bool, result string, bytes int64) {
	h.m.Requests.WithLabelValues(label, result).Inc()
	if bytes > 0 {
		h.m.Bytes.WithLabelValues(label, result).Add(float64(bytes))
	}
	if allowed {
		h.stats.add(host, result)
	}
}
