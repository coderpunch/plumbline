// Package server builds the HTTP listeners of the Plumbline roles: the
// server limits of each role (Spec 7.1, "HTTP server limits"), the TLS of the
// job API and of the optional HTTPS listener (Spec 11.8), the probes
// (Spec 7.10, Spec 10.1.4), the metrics listener of port 9090 (Spec 10.4.1),
// the request metrics and the request logger (Spec 10.4.2, Spec 10.6), and
// the stop order of the listeners (Spec 9.2 server.shutdownGrace).
package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// Limits are the HTTP server limits of one role (Spec 7.1). A zero duration
// means no server limit: the handler sets its own deadline through
// http.ResponseController, or the request rules bound the time.
type Limits struct {
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
}

// LimitsFor returns the limits of the table of Spec 7.1. The values of a role
// apply to each listener of that role.
//
//	role                              ReadHeader  Read  Write  Idle
//	plumbline-webhook, -controller    10 s        60 s  30 s   90 s
//	plumbline-api                     10 s        60 s  none   90 s
//	depot-http                        10 s        none  none   90 s
func LimitsFor(role config.Role) (Limits, error) {
	l := Limits{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	switch role {
	case config.RoleWebhook, config.RoleController:
		// The prototype values (OD-1, prototype:cmd/renovate-orchestrator/main.go:L69-L75).
		l.ReadTimeout = 60 * time.Second
		l.WriteTimeout = 30 * time.Second
	case config.RoleAPI:
		// ADR-030: no server WriteTimeout; each handler sets its deadline.
		l.ReadTimeout = 60 * time.Second
	case config.RoleDepotHTTP:
		// The request rules of Spec 6.6 and Spec 6.8 bound the time.
	default:
		return Limits{}, fmt.Errorf("server: no HTTP limits for the role %q", role)
	}
	return l, nil
}

// New returns an http.Server for one listener of role: the time limits of
// LimitsFor, the header limit and the connection limit of ListenerLimitsFor,
// and HTTP/1.1 only. errorLog receives the server errors at level warn; nil
// keeps the standard logger.
func New(role config.Role, listener, addr string, h http.Handler, errorLog *slog.Logger) (*http.Server, error) {
	l, err := LimitsFor(role)
	if err != nil {
		return nil, err
	}
	m, err := ListenerLimitsFor(role, listener)
	if err != nil {
		return nil, err
	}
	s := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: l.ReadHeaderTimeout,
		ReadTimeout:       l.ReadTimeout,
		WriteTimeout:      l.WriteTimeout,
		IdleTimeout:       l.IdleTimeout,
		MaxHeaderBytes:    m.MaxHeaderBytes,
		Protocols:         new(http.Protocols),
	}
	// Spec 7.1: one connection carries one request at a time, so the
	// connection limit is also the limit of the request headers in memory.
	s.Protocols.SetHTTP1(true)
	if errorLog != nil {
		s.ErrorLog = slog.NewLogLogger(errorLog.Handler(), slog.LevelWarn)
	}
	return s, nil
}
