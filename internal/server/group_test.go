package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// TestShutdownDrainDelay: Spec 10.1.1 ("One API replica stops | No failed
// request except the requests in flight") and Spec 10.1.2 ("The Service
// uses the other replica"). After SIGTERM the endpoint removal reaches the
// Service proxies and the gateway some time later. A group with a client
// listener therefore turns readiness off and keeps accepting new
// connections for DrainDelay(grace) before the drain of Spec 9.2
// server.shutdownGrace; the whole stop stays within the grace. A group with
// only the metrics listener (plumbline-controller) has no delay.
func TestShutdownDrainDelay(t *testing.T) {
	if d := DrainDelay(20 * time.Second); d != 5*time.Second {
		t.Errorf("DrainDelay(20s) = %v, want 5s", d)
	}
	if d := DrainDelay(2 * time.Second); d != 500*time.Millisecond {
		t.Errorf("DrainDelay(2s) = %v, want 500ms (a quarter of the grace)", d)
	}

	p := NewProbes(webhook.NewHealth(downDB{}, store.RequiredSchemaAPI, nil))
	g := NewGroup(nil)
	g.WithProbes(p)
	mux := http.NewServeMux()
	p.Register(mux, false)
	mux.HandleFunc("GET /hook", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	srv, _ := New(config.RoleWebhook, "127.0.0.1:0", mux, nil)
	addr, err := g.Listen(ListenerAPI, srv)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	get := func(path string) (int, error) {
		resp, err := client.Get("http://" + addr.String() + path)
		if err != nil {
			return 0, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	const grace = 2 * time.Second
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- g.Shutdown(grace) }()
	for {
		if c, _ := p.Check(context.Background()); c == http.StatusServiceUnavailable {
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("readiness did not go off at the stop")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Within the delay: a new connection is still served, and /readyz
	// answers 503 so that the Service takes the Pod out.
	if c, err := get("/hook"); err != nil || c != http.StatusAccepted {
		t.Errorf("a new request in the drain delay: %d %v, want 202", c, err)
	}
	if c, err := get("/readyz"); err != nil || c != http.StatusServiceUnavailable {
		t.Errorf("/readyz in the drain delay: %d %v, want 503", c, err)
	}
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
	if took := time.Since(start); took < DrainDelay(grace) || took > grace {
		t.Errorf("shutdown took %v, want the drain delay %v and less than the grace %v", took, DrainDelay(grace), grace)
	}
	if _, err := get("/hook"); err == nil {
		t.Error("the listener accepts requests after the shutdown")
	}

	// Only the metrics listener: no delay.
	m := NewGroup(nil)
	msrv, _ := New(config.RoleController, "127.0.0.1:0", http.NotFoundHandler(), nil)
	if _, err := m.Listen(ListenerMetrics, msrv); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := m.Shutdown(grace); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took >= DrainDelay(grace) {
		t.Errorf("a metrics-only group waited %v at the stop", took)
	}
}
