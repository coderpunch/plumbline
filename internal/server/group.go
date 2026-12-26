package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// Group runs the listeners of one role and stops them in the stop order of
// Shutdown.
type Group struct {
	log    *slog.Logger
	probes []*Probes
	// onDrain runs at the start of the drain (step 3 of Shutdown).
	onDrain []func()
	// limits gives the limits of a listener; nil means no limits (tests).
	limits  func(listener string) (ListenerLimits, error)
	refused func(listener, reason string)

	mu        sync.Mutex
	listeners []*listener
	// counts has the open connections of each listener with limits, by the
	// name of the listener that they count with (ConnLimit.With).
	counts map[string]*connCount
	errc   chan error
}

type listener struct {
	name string
	srv  *http.Server
	addr net.Addr
}

// NewGroup returns an empty group. log may be nil.
func NewGroup(log *slog.Logger) *Group {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Group{log: log, counts: map[string]*connCount{}, errc: make(chan error, 8)}
}

// WithProbes adds probes whose readiness Shutdown turns off first.
func (g *Group) WithProbes(p *Probes) { g.probes = append(g.probes, p) }

// LimitConns gives each listener of the group the connection limit of the
// table of Spec 7.1 for role. refused counts each closed connection with its
// listener and its reason (total or address).
func (g *Group) LimitConns(role config.Role, refused func(listener, reason string)) {
	g.limits = func(listener string) (ListenerLimits, error) { return ListenerLimitsFor(role, listener) }
	g.refused = refused
}

// OnDrain adds fn to the start of the drain (step 3 of Shutdown), after the
// drain delay and before the listeners wait for their open requests:
// plumbline-api ends its open live log streams there (Spec 10.1, Spec 7.4).
// Call it before Shutdown.
func (g *Group) OnDrain(fn func()) { g.onDrain = append(g.onDrain, fn) }

// Listen binds srv.Addr at once, so that a port in use stops the start, and
// serves in its own goroutine. A server with TLSConfig serves TLS: the
// TLSConfig gives the certificate (GetCertificate or GetConfigForClient). It
// returns the bound address.
func (g *Group) Listen(name string, srv *http.Server) (net.Addr, error) {
	var limits ListenerLimits
	if g.limits != nil {
		var err error
		if limits, err = g.limits(name); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return nil, fmt.Errorf("listener %s on %s: %w", name, srv.Addr, err)
	}
	if g.limits != nil {
		ln = newLimitListener(ln, name, limits, g.connCount(name, limits.Conns), g.log, g.refused)
		if srv.TLSConfig != nil {
			srv.TLSConfig = limitHandshake(srv.TLSConfig)
		}
	}
	l := &listener{name: name, srv: srv, addr: ln.Addr()}
	g.mu.Lock()
	g.listeners = append(g.listeners, l)
	g.mu.Unlock()
	withTLS := srv.TLSConfig != nil
	go func() {
		var err error
		if withTLS {
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case g.errc <- fmt.Errorf("listener %s: %w", name, err):
			default:
			}
		}
	}()
	g.log.Info("listening", "listener", name, "address", l.addr.String(), "tls", withTLS)
	return l.addr, nil
}

// connCount returns the count of the listener name. Two listeners that
// count together get the same one.
func (g *Group) connCount(name string, l ConnLimit) *connCount {
	if l.With != "" {
		name = l.With
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.counts[name]
	if c == nil {
		c = newConnCount()
		g.counts[name] = c
	}
	return c
}

// Err returns the errors of listeners that stopped serving by themselves.
func (g *Group) Err() <-chan error { return g.errc }

// MaxDrainDelay is the upper bound of DrainDelay.
//
// Design choice (Spec 10.1.1 "No failed request except the requests in
// flight", Spec 10.1.2 "The Service uses the other replica"): after SIGTERM
// the endpoint removal of the Pod reaches kube-proxy or Cilium and the
// gateway some time later (about 1 to 2 s). The spec gives no value; 5 s
// covers that time with a margin.
const MaxDrainDelay = 5 * time.Second

// DrainDelay is the time between readiness off and the drain of the
// listeners: a quarter of the grace, at most MaxDrainDelay. It is a part of
// the grace, so the stop of a role stays within server.shutdownGrace and
// below the terminationGracePeriodSeconds of the Pod (initial 30 s).
func DrainDelay(grace time.Duration) time.Duration { return min(MaxDrainDelay, grace/4) }

// Shutdown is ShutdownAt with the stop now.
func (g *Group) Shutdown(grace time.Duration) error { return g.ShutdownAt(time.Now(), grace) }

// ShutdownAt is the stop order of a role after SIGTERM (Spec 9.2
// server.shutdownGrace, Spec 10.1, Spec 10.1.4), measured from stop, the
// time of the stop that the role took one time:
//
//  1. readiness off: /readyz and /health answer 503 "not ready", so the
//     Service takes the Pod out;
//  2. drain delay: a group with a client listener (any listener but
//     metrics) still accepts new connections until DrainDelay(grace) after
//     stop, while the endpoint removal reaches the Service proxies and the
//     gateway;
//  3. drain: the OnDrain functions run; each listener stops accepting and
//     waits for its open requests, until grace (server.shutdownGrace,
//     initial 20 s) after stop;
//  4. close: a listener whose requests did not end within grace is closed.
//
// A stop in the past shortens the delay and the drain by the time since
// stop, so other work of the role at the stop does not move them (Spec 10.1:
// "until server.shutdownGrace after SIGTERM"). Job Pods do not depend on it
// (U-15). It returns the error of a listener that had to be closed.
func (g *Group) ShutdownAt(stop time.Time, grace time.Duration) error {
	ctx, cancel := context.WithDeadline(context.Background(), stop.Add(grace))
	defer cancel()
	for _, p := range g.probes {
		p.SetStopping()
	}
	g.mu.Lock()
	ls := append([]*listener(nil), g.listeners...)
	g.mu.Unlock()
	for _, l := range ls {
		if l.name != ListenerMetrics {
			wait := time.Until(stop.Add(DrainDelay(grace)))
			g.log.Info("readiness off; waiting before the drain", "delay", max(wait, 0).String())
			time.Sleep(wait)
			break
		}
	}
	for _, fn := range g.onDrain {
		fn()
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, l := range ls {
		wg.Go(func() {
			if err := l.srv.Shutdown(ctx); err != nil {
				_ = l.srv.Close()
				mu.Lock()
				errs = append(errs, fmt.Errorf("listener %s: open requests after the shutdown grace: %w", l.name, err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
