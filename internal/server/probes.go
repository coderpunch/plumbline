package server

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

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
	health   *webhook.Health
	stopping atomic.Bool

	mu    sync.RWMutex
	gates []func() error
}

// NewProbes returns the probes over h.
func NewProbes(h *webhook.Health) *Probes { return &Probes{health: h} }

// Health returns the health checks of the probes.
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
// withHealth is true: port 8080 of plumbline-api and plumbline-webhook
// (Spec 7.10, EE-111).
func (p *Probes) Register(mux *http.ServeMux, withHealth bool) {
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, webhook.BodyOK)
	})
	mux.HandleFunc("GET /readyz", p.ready)
	if withHealth {
		// U-44: /health is the same check as /readyz.
		mux.HandleFunc("GET /health", p.ready)
	}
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
