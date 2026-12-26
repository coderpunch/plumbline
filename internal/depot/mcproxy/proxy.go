// Package mcproxy is the Merge Confidence pass-through proxy of depot-http
// (Spec 6.12, Spec 7.8; OD-4, ADR-024, ADR-039). It forwards the two read
// paths of the CLI below /mc/ to the Mend Merge Confidence API with the
// owner's Mend key, which never enters a job VM. It has no substitute
// algorithm: it passes the status and the body of Mend and never makes up
// a level.
package mcproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// MaxBodyBytes is the largest upstream body that the proxy passes (Spec
// 6.12 "Status pass-through": 64 KiB, initial). It reads at most one byte
// more to decide.
const MaxBodyBytes = 64 << 10

// The error codes of the answers that the proxy makes itself (Spec 6.6,
// Spec 6.12 "Status pass-through"). Each has the JSON body
// {"error":"<code>"}.
const (
	CodeMethodNotAllowed       = httpcache.CodeMethodNotAllowed       // 405
	CodeUpstreamError          = httpcache.CodeUpstreamError          // 502
	CodeUpstreamAddressRefused = httpcache.CodeUpstreamAddressRefused // 502
	CodeUpstreamTimeout        = httpcache.CodeUpstreamTimeout        // 504
	CodeBudgetExceeded         = httpcache.CodeBudgetExceeded         // 429
)

var codeStatus = map[string]int{
	CodeMethodNotAllowed:       http.StatusMethodNotAllowed,
	CodeUpstreamError:          http.StatusBadGateway,
	CodeUpstreamAddressRefused: http.StatusBadGateway,
	CodeUpstreamTimeout:        http.StatusGatewayTimeout,
	CodeBudgetExceeded:         http.StatusTooManyRequests,
}

// Options configure the proxy (Spec 6.12 "Configuration").
type Options struct {
	// Upstream is depot.mergeConfidence.upstream; the proxy adds a final
	// "/" as the CLI does.
	Upstream *url.URL
	// Key is the Mend key of depot.mergeConfidence.keyFile. The proxy sends
	// it only to Upstream, never logs it and never puts it in a metric.
	Key config.Secret
	// Datasources is depot.mergeConfidence.datasources.
	Datasources []string
	// UpstreamTimeout bounds each upstream request with its body.
	UpstreamTimeout time.Duration
	// MaxQueueWait is the longest wait over the budget before 429.
	MaxQueueWait time.Duration
	// ResponseCacheTTL > 0 stores 200 answers in memory (default 0s: no
	// store, OD-4).
	ResponseCacheTTL time.Duration
	// Budget is depot.mergeConfidence.budget.
	Budget config.Budget
	// Version is the version of User-Agent: plumbline/<version> (ADR-019).
	Version string
	// Metrics are the depot-http metrics; nil registers them on a registry
	// of their own.
	Metrics *metrics.DepotHTTP
	Log     *slog.Logger
	// Transport is the round tripper of the Mend client; nil is
	// NewTransport with the system roots and the reduced guard.
	Transport http.RoundTripper
	Now       func() time.Time
}

// Proxy serves the /mc/ paths of port 8443 while the proxy is on.
type Proxy struct {
	o      Options
	base   string // upstream with a final "/"
	host   string
	ds     map[string]bool
	client *http.Client
	budget *httpcache.HostBudget
	mu     sync.Mutex
	calls  map[string]*call // single flight: the calls in flight by key
	store  *store
	m      *metrics.DepotHTTP
	log    *slog.Logger
}

// New returns the proxy.
func New(o Options) (*Proxy, error) {
	if o.Upstream == nil || o.Upstream.Scheme != "https" || o.Upstream.Host == "" {
		return nil, errors.New("mcproxy: the upstream must be an https URL")
	}
	if o.Key.IsZero() {
		return nil, errors.New("mcproxy: the Mend key is empty")
	}
	if o.UpstreamTimeout <= 0 {
		return nil, errors.New("mcproxy: upstreamTimeout must be above 0")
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
	if o.Transport == nil {
		o.Transport = NewTransport(TransportOptions{ConnectTimeout: 10 * time.Second})
	}
	u := *o.Upstream
	u.RawQuery, u.Fragment, u.User = "", "", nil
	base := u.String()
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	p := &Proxy{o: o, base: base, host: u.Hostname(), ds: map[string]bool{}, m: o.Metrics, log: o.Log, calls: map[string]*call{},
		client: &http.Client{
			Transport: o.Transport,
			// Spec 6.12: the client follows no redirect; a 3xx gives 502.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
	for _, d := range o.Datasources {
		p.ds[d] = true
	}
	allow, err := httpcache.NewAllowlist(nil, o.Budget)
	if err != nil {
		return nil, err
	}
	p.budget = httpcache.NewHostBudget(allow, o.Budget, o.Now)
	if o.ResponseCacheTTL > 0 {
		p.store = newStore(o.ResponseCacheTTL, o.Now)
	}
	if p.m == nil {
		m, err := metrics.NewDepotHTTP(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		p.m = m
	}
	return p, nil
}

// answer is one answer to a job: a status of Mend with its headers and
// body, or an error code of the proxy.
type answer struct {
	status      int
	contentType string
	retryAfter  string
	body        []byte
	code        string        // "" for a status of Mend
	wait        time.Duration // Retry-After of budget-exceeded
}

// ServeHTTP answers one request of a job below /mc/ (Spec 6.12 "Paths").
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Spec 6.12 refusal rules: the method check comes first for each /mc/
	// path, also for HEAD.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		p.write(w, PathRefused, answer{code: CodeMethodNotAllowed})
		return
	}
	t, ok := parseTarget(r.RequestURI, p.ds)
	if !ok {
		p.count(PathRefused, http.StatusNotFound)
		http.NotFound(w, r)
		return
	}
	// Spec 6.12: build the upstream path from the escaped path, byte for
	// byte. A path that the URL type of Go would write in another form
	// (for example a raw byte that it escapes) is refused, so the proxy
	// never forwards a changed path.
	up, err := url.Parse(p.base + t.rest)
	if err != nil || up.EscapedPath() != strings.TrimPrefix(p.base, up.Scheme+"://"+up.Host)+t.rest {
		p.count(PathRefused, http.StatusNotFound)
		http.NotFound(w, r)
		return
	}
	key := "mc:GET:" + up.EscapedPath()
	if p.store != nil {
		if a, ok := p.store.get(key); ok {
			// Spec 6.12: a hit counts only in requests_total.
			p.write(w, t.kind, a)
			return
		}
	}
	c := p.join(r.Context(), key, up)
	select {
	case <-c.done:
		p.write(w, t.kind, c.ans)
	case <-r.Context().Done():
		// The client went away: no answer, no count. A sent request goes on
		// for the other waiters (Spec 6.12, M5 Q-99); a call that waits for
		// the budget ends with its last client.
		p.leave(c)
	}
}

// call is one upstream request of the single flight.
type call struct {
	key  string
	up   *url.URL
	done chan struct{} // closed when ans is set
	ans  answer
	// base keeps the values of the context of the first request, but not
	// its end (Spec 6.12, M5 Q-99). queue is base until the last client
	// leaves while the call waits for the budget: giveUp ends it then.
	base   context.Context
	queue  context.Context
	giveUp context.CancelFunc
	// waiters counts the requests that wait for done; sent says that the
	// call has its slot of the budget and sends its request. Proxy.mu
	// guards both.
	waiters int
	sent    bool
}

// newCall returns the call of key with one waiter.
func newCall(ctx context.Context, key string, up *url.URL) *call {
	base := context.WithoutCancel(ctx)
	queue, giveUp := context.WithCancel(base)
	return &call{key: key, up: up, done: make(chan struct{}), base: base, queue: queue, giveUp: giveUp, waiters: 1}
}

// join returns the call in flight for key, or starts one. A request that
// joins a call in flight counts in plumbline_mc_proxy_coalesced_total when
// it joins (Spec 6.12, M5 C-11). The first request starts the call in its
// own goroutine, so the call does not end with the client of the first
// request. Each request that stops its wait before the answer calls leave.
//
// Design choice: a small single flight of its own instead of
// golang.org/x/sync/singleflight, which tells a caller only after the end
// whether it shared a result; the count must show the joiners while the
// request is in flight, and a call must know its waiters.
func (p *Proxy) join(ctx context.Context, key string, up *url.URL) *call {
	p.mu.Lock()
	if c, ok := p.calls[key]; ok {
		c.waiters++
		p.mu.Unlock()
		p.m.MCProxyCoalesced.Inc()
		return c
	}
	c := newCall(ctx, key, up)
	p.calls[key] = c
	p.mu.Unlock()
	go p.run(c)
	return c
}

// run sends the request of c, stores a 200 answer and ends c.
func (p *Proxy) run(c *call) {
	defer c.giveUp()
	c.ans = p.fetch(c)
	if p.store != nil {
		p.store.put(c.key, c.ans)
	}
	p.mu.Lock()
	p.remove(c)
	p.mu.Unlock()
	close(c.done)
}

// leave ends the wait of one request for c. A call that has no slot of the
// budget yet and that nobody waits for ends at once: it leaves the queue of
// the budget and sends no request (Spec 6.12 "Single flight and the
// response store", ADR-039). Else each client that leaves would keep a
// call, a goroutine and a place in the queue for maxQueueWait (Spec 11
// TM-20). A sent call goes on without a client (M5 Q-99), and a new request
// for its key joins it.
func (p *Proxy) leave(c *call) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.waiters--
	if c.waiters == 0 && !c.sent {
		p.remove(c)
		c.giveUp()
	}
}

// remove takes c out of the calls in flight. The caller holds mu. A call
// that ends after its last client left can have a successor with the same
// key: the successor stays.
func (p *Proxy) remove(c *call) {
	if p.calls[c.key] == c {
		delete(p.calls, c.key)
	}
}

// send marks c as sent if a request still waits for it, and reports
// whether one does.
func (p *Proxy) send(c *call) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.sent = c.waiters > 0
	return c.sent
}

// fetch sends the upstream request of c on a context that does not end
// with the client of the first request (Spec 6.12 "Single flight"). The
// wait for the budget ends after maxQueueWait or when the last client
// leaves; upstreamTimeout bounds the request.
func (p *Proxy) fetch(c *call) answer {
	bctx, bcancel := context.WithTimeout(c.queue, p.o.MaxQueueWait)
	release, wait, err := p.budget.Acquire(bctx, p.host)
	bcancel()
	if err != nil {
		return answer{code: CodeBudgetExceeded, wait: wait}
	}
	defer release()
	// The last client can leave between the slot and the request.
	if !p.send(c) {
		return answer{code: CodeBudgetExceeded} // nobody reads it
	}

	ctx, cancel := context.WithTimeout(c.base, p.o.UpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.up.String(), nil)
	if err != nil {
		return answer{code: CodeUpstreamError}
	}
	// Spec 6.12 "Authentication swap": no header of the job; only these
	// three headers and Host reach Mend.
	req.Header = http.Header{
		"Authorization": {"Bearer " + p.o.Key.Value()},
		"Accept":        {"application/json"},
		"User-Agent":    {"plumbline/" + p.o.Version},
	}
	start := time.Now()
	a := p.do(req)
	d := time.Since(start)
	p.m.MCProxyUpstreamDuration.Observe(d.Seconds())
	status := a.status
	if a.code != "" {
		status = codeStatus[a.code]
	}
	// Spec 6.12 "Metrics": the escaped path, the status and the time; no
	// header.
	p.log.Info("merge confidence upstream request", "path", c.up.EscapedPath(), "status", status,
		"code", a.code, "duration_ms", d.Milliseconds())
	return a
}

// do sends req and maps the result with the table of Spec 6.12 "Status
// pass-through".
func (p *Proxy) do(req *http.Request) answer {
	resp, err := p.client.Do(req)
	if err != nil {
		return answer{code: errorCode(req.Context(), err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return answer{code: CodeUpstreamError}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes+1))
	if err != nil {
		return answer{code: errorCode(req.Context(), err)}
	}
	a := answer{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"),
		retryAfter: resp.Header.Get("Retry-After"), body: body}
	if len(body) > MaxBodyBytes {
		if resp.StatusCode == http.StatusOK {
			return answer{code: CodeUpstreamError}
		}
		// Design choice (Spec 6.12, ADR-039; M5 C-10): another status
		// keeps its status with an empty body and Content-Length: 0.
		a.body = nil
	}
	return a
}

// errorCode maps a transport error to its code of Spec 6.6. ctx is the
// request context, bounded by upstreamTimeout. Spec 6.12 "Status
// pass-through": only "No answer after upstreamTimeout" is 504
// upstream-timeout; a connection or TLS error is 502 upstream-error, also
// when its own timeout (the dialer and the TLS handshake, both
// depot.http.upstreamConnectTimeout) ends first and the error says
// Timeout() (M5 Q-91).
func errorCode(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, ErrAddressRefused):
		return CodeUpstreamAddressRefused
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return CodeUpstreamTimeout
	}
	return CodeUpstreamError
}

// write sends an answer and counts it in plumbline_mc_proxy_requests_total.
func (p *Proxy) write(w http.ResponseWriter, path string, a answer) {
	h := w.Header()
	if a.code != "" {
		status := codeStatus[a.code]
		h.Set("Content-Type", "application/json")
		if a.code == CodeBudgetExceeded {
			h.Set("Retry-After", strconv.Itoa(max(1, int((a.wait+time.Second-1)/time.Second))))
		}
		b, _ := json.Marshal(struct {
			Error string `json:"error"`
		}{a.code})
		b = append(b, '\n')
		h.Set("Content-Length", strconv.Itoa(len(b)))
		p.count(path, status)
		w.WriteHeader(status)
		_, _ = w.Write(b)
		return
	}
	if a.contentType != "" {
		h.Set("Content-Type", a.contentType)
	} else {
		// No Content-Type from Mend: send none (net/http would sniff one).
		h["Content-Type"] = nil
	}
	if a.retryAfter != "" {
		h.Set("Retry-After", a.retryAfter)
	}
	h.Set("Content-Length", strconv.Itoa(len(a.body)))
	p.count(path, a.status)
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body)
}

func (p *Proxy) count(path string, status int) {
	p.m.MCProxyRequests.WithLabelValues(path, fmt.Sprint(status)).Inc()
}
