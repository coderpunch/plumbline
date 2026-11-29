package webhook

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coderpunch/plumbline/internal/store"
)

// ReadyTimeout is the bound of the database ping of /readyz (Spec 7.10).
const ReadyTimeout = 2 * time.Second

// Bodies of the health endpoints (Spec 7.10). All are text/plain.
const (
	BodyOK                  = "ok"
	BodyReady               = "ready"
	BodyNotReady            = "not ready"
	BodyDatabaseUnavailable = "database unavailable"
	BodySchemaBehind        = "schema behind"
)

// Health serves /livez, /readyz and /health (Spec 7.10, U-44; the health
// split of prototype:internal/httpserver/httpserver.go:L68-L86). Liveness
// never touches the database, so a CNPG failover restarts no Pod. Readiness
// needs the end of the start-up, a database ping within 2 s and a schema
// version that the binary supports (Spec 3.7.3).
type Health struct {
	db       DB
	required int
	started  atomic.Bool
	log      *slog.Logger
}

// NewHealth returns the health endpoints of a role with the requiredSchema
// of Spec 3.7.3: store.RequiredSchemaAPI for plumbline-webhook. log may be
// nil.
func NewHealth(db DB, requiredSchema int, log *slog.Logger) *Health {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Health{db: db, required: requiredSchema, log: log}
}

// SetStarted marks the end of the start-up. /readyz answers "not ready"
// before it.
func (h *Health) SetStarted() { h.started.Store(true) }

// Register adds GET /livez and GET /readyz to mux, and GET /health when
// withHealth is true: the public listener of port 8080 (Spec 7.10, EE-111).
// Port 9090 has /livez and /readyz only (Spec 7.1).
func (h *Health) Register(mux *http.ServeMux, withHealth bool) {
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, BodyOK)
	})
	mux.HandleFunc("GET /readyz", h.ready)
	if withHealth {
		// U-44: /health is the same check as /readyz.
		mux.HandleFunc("GET /health", h.ready)
	}
}

func (h *Health) ready(w http.ResponseWriter, r *http.Request) {
	status, body := h.Check(r.Context())
	writeText(w, status, body)
}

// Check returns the status code and the body of /readyz. A database error
// is logged, never written into the answer (Spec 2.8.3).
func (h *Health) Check(ctx context.Context) (int, string) {
	if !h.started.Load() {
		return http.StatusServiceUnavailable, BodyNotReady
	}
	ctx, cancel := context.WithTimeout(ctx, ReadyTimeout)
	defer cancel()
	if err := h.db.Ping(ctx); err != nil {
		h.log.Warn("readiness: database ping failed", "error", err.Error())
		return http.StatusServiceUnavailable, BodyDatabaseUnavailable
	}
	if err := store.CheckSchema(ctx, h.db, h.required); err != nil {
		if errors.Is(err, store.ErrSchemaBehind) || errors.Is(err, store.ErrSchemaTooNew) {
			h.log.Warn("readiness: schema not compatible", "error", err.Error())
			return http.StatusServiceUnavailable, BodySchemaBehind
		}
		h.log.Warn("readiness: schema check failed", "error", err.Error())
		return http.StatusServiceUnavailable, BodyDatabaseUnavailable
	}
	return http.StatusOK, BodyReady
}

func writeText(w http.ResponseWriter, status int, s string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, s)
}

// Listener timeouts of plumbline-webhook (Spec 7.1, "HTTP server limits";
// ported from the prototype server, OD-1). They apply to each listener of
// the role. The handler sets no write deadline.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 60 * time.Second
	WriteTimeout      = 30 * time.Second
	IdleTimeout       = 90 * time.Second
)

// NewServer returns an http.Server for one listener of plumbline-webhook
// with the timeouts of Spec 7.1. The caller sets the TLS configuration of
// Spec 11.8 if any.
func NewServer(addr string, h http.Handler, errorLog *slog.Logger) *http.Server {
	s := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}
	if errorLog != nil {
		s.ErrorLog = slog.NewLogLogger(errorLog.Handler(), slog.LevelWarn)
	}
	return s
}
