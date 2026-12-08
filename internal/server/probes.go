package server

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coderpunch/plumbline/internal/webhook"
)

// Probes serves /livez, /readyz and /health of a role (Spec 7.10, Spec
// 10.1.4, U-44). The checks of webhook.Health (start-up done, a database ping
// within 2 s and a schema version that the binary supports) decide the
// readiness; Probes adds two rules of the roles:
//
//   - a role that stops answers "not ready" at once (Group.Shutdown);
//   - a gate of the role, for example the certificate of port 8444 of
//     plumbline-api (Spec 7.10), answers "not ready" while it fails.
//
// Liveness never touches the database: a CNPG failover then restarts no Pod.
type Probes struct {
	health *webhook.Health
	// check replaces health in a role without a database (depot-http,
	// Spec 7.10): NewProbesFunc.
	check    func(ctx context.Context) (int, string)
	stopping atomic.Bool

	mu    sync.RWMutex
	gates []func() error
}

// NewProbes returns the probes over h.
func NewProbes(h *webhook.Health) *Probes { return &Probes{health: h} }

// NewProbesFunc returns the probes of a role without a database: check
// gives the status and the body of /readyz while the role does not stop
// and no gate fails. depot-http uses it (Spec 7.10: the store is writable,
// the index is loaded, the certificate is loaded).
func NewProbesFunc(check func(ctx context.Context) (int, string)) *Probes {
	return &Probes{check: check}
}

// Health returns the health checks of the probes; nil for NewProbesFunc.
func (p *Probes) Health() *webhook.Health { return p.health }

// AddGate adds a readiness condition: /readyz answers "not ready" while
// gate returns an error.
func (p *Probes) AddGate(gate func() error) {
	p.mu.Lock()
	p.gates = append(p.gates, gate)
	p.mu.Unlock()
}

// SetStopping turns readiness off for good: the first step of the stop
// order (Group.Shutdown).
func (p *Probes) SetStopping() { p.stopping.Store(true) }

// Register adds GET /livez and GET /readyz to mux, and GET /health when
// withHealth is true: port 8080 of plumbline-webhook and port 9090
// (Spec 7.10, EE-111).
func (p *Probes) Register(mux *http.ServeMux, withHealth bool) {
	mux.Handle("GET /livez", WithWriteDeadline(http.HandlerFunc(live)))
	mux.Handle("GET /readyz", WithWriteDeadline(http.HandlerFunc(p.ready)))
	if withHealth {
		// U-44: /health is the same check as /readyz.
		mux.Handle("GET /health", WithWriteDeadline(http.HandlerFunc(p.ready)))
	}
}

// Route serves the probes of Register on their exact paths (GET and HEAD)
// and hands every other request to next as it is: port 8080 of
// plumbline-api (Spec 7.10). It sets Request.Pattern of a probe request to
// the pattern of Register ("GET /livez"), so the route label is the same as
// with a mux.
//
// Design choice: no http.ServeMux in front of the API. A mux redirects a
// path with an empty segment, "." or ".." to the cleaned path; the router of
// Spec 7.2 ("Paths and the orgRepo parameter" rules 1 and 5) must see the
// path unchanged and answer 400 invalid-org-repo itself.
func (p *Probes) Route(withHealth bool, next http.Handler) http.Handler {
	liveH := WithWriteDeadline(http.HandlerFunc(live))
	readyH := WithWriteDeadline(http.HandlerFunc(p.ready))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			var h http.Handler
			switch r.URL.EscapedPath() {
			case "/livez":
				h = liveH
			case "/readyz":
				h = readyH
			case "/health":
				if withHealth {
					h = readyH
				}
			}
			if h != nil {
				r.Pattern = http.MethodGet + " " + r.URL.EscapedPath()
				h.ServeHTTP(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func live(w http.ResponseWriter, _ *http.Request) { writeText(w, http.StatusOK, webhook.BodyOK) }

// handlerWriteDeadline is the write deadline of the handlers that have no
// server WriteTimeout on plumbline-api (Spec 7.1: "Write deadline that the
// handler sets: 30 s for the full response"); a test shortens it.
var handlerWriteDeadline = 30 * time.Second

// WithWriteDeadline sets the write deadline of Spec 7.1 (30 s for the full
// response) before h runs: the probes, GET /metrics and the start-up
// placeholder of plumbline-api, whose server has no WriteTimeout (ADR-030).
// On the other roles the server WriteTimeout of 30 s is the same bound.
func WithWriteDeadline(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(handlerWriteDeadline))
		h.ServeHTTP(w, r)
	})
}

// Check returns the status code and the body of /readyz.
func (p *Probes) Check(ctx context.Context) (int, string) {
	if p.stopping.Load() {
		return http.StatusServiceUnavailable, webhook.BodyNotReady
	}
	p.mu.RLock()
	gates := p.gates
	p.mu.RUnlock()
	for _, g := range gates {
		if g() != nil {
			return http.StatusServiceUnavailable, webhook.BodyNotReady
		}
	}
	if p.health == nil {
		return p.check(ctx)
	}
	return p.health.Check(ctx)
}

func (p *Probes) ready(w http.ResponseWriter, r *http.Request) {
	status, body := p.Check(r.Context())
	writeText(w, status, body)
}

func writeText(w http.ResponseWriter, status int, s string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, s)
}
