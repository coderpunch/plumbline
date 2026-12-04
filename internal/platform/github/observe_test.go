package github

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/platform"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// TestRouteOf: the endpoint label is the route template, never the path, so
// that the label values are a closed set (Spec 10.4.1, Spec 10.4.2).
func TestRouteOf(t *testing.T) {
	tests := []struct{ path, want string }{
		{"/app", "/app"},
		{"/app/", "/app"},
		{"/app/installations", "/app/installations"},
		{"/app/installations/101/access_tokens", "/app/installations/{installation_id}/access_tokens"},
		{"/app/hook/deliveries", "/app/hook/deliveries"},
		{"/app/hook/deliveries/77/attempts", "/app/hook/deliveries/{delivery_id}/attempts"},
		{"/installation/repositories", "/installation/repositories"},
		{"/installation/token", "/installation/token"},
		{"/rate_limit", "/rate_limit"},
		{"/repos/acme/web/installation", "/repos/{owner}/{repo}/installation"},
		{"/users/plumbline%5Bbot%5D", "/users/{username}"},
		{"/users/", EndpointOther},
		{"/repos/acme/installation", EndpointOther},
		{"/", EndpointOther},
		{"/zen", EndpointOther},
	}
	for _, tt := range tests {
		if got := routeOf(tt.path); got != tt.want {
			t.Errorf("routeOf(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

type observation struct{ endpoint, code string }

type recorder struct {
	mu  sync.Mutex
	got []observation
}

func (r *recorder) observe(endpoint, code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, observation{endpoint, code})
}

func (r *recorder) all() []observation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// TestObserve: the hook gets each HTTP attempt of the client with the route
// template and the status code, also each retry, also on a GHES endpoint
// with a path (plumbline_github_requests_total, Spec 10.4.2, D-7).
func TestObserve(t *testing.T) {
	for _, prefix := range []string{"", "/api/v3"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			f := newFake(t, fakegh.Config{Prefix: prefix})
			rec := &recorder{}
			c := newTestClient(t, f, func(o *Options, _ *platform.ControllerCredentials) { o.Observe = rec.observe })
			ctx := context.Background()
			f.FailNext("GET /app", 502)
			if _, err := c.App(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := c.RateLimit(ctx, platform.InstallationRef{ID: 101}); err != nil {
				t.Fatal(err)
			}
			want := []observation{
				{"/app", "502"}, {"/app", "200"}, // the retry of httpx.DoWithRetry counts too
				{"/app/installations/{installation_id}/access_tokens", "201"},
				{"/rate_limit", "200"},
			}
			if got := rec.all(); !slices.Equal(got, want) {
				t.Errorf("observed %v, want %v", got, want)
			}
		})
	}
}

// TestObserveNoAnswer: a call without an answer has the code CodeError; the
// shared http.Client of the role keeps its transport.
func TestObserveNoAnswer(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	rec := &recorder{}
	shared := &http.Client{Transport: errTransport{}}
	c := newTestClient(t, f, func(o *Options, _ *platform.ControllerCredentials) {
		o.Observe, o.HTTPClient = rec.observe, shared
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.App(ctx); err == nil {
		t.Fatal("App: no error")
	}
	got := rec.all()
	if len(got) == 0 || got[0] != (observation{"/app", CodeError}) {
		t.Errorf("observed %v, want /app with code %s", got, CodeError)
	}
	if _, ok := shared.Transport.(errTransport); !ok {
		t.Errorf("the shared client got the transport %T", shared.Transport)
	}
}

type errTransport struct{}

func (errTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, context.Canceled }
