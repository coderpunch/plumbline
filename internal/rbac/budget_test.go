package rbac

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// Spec 8.4 ("No cache keeps the result" of a lookup without an answer),
// Spec 10.4.2 (plumbline_github_requests_total code error: a call without
// an answer of GitHub), M3 round 4 R4-FP-03: a call that the context of the
// caller ends (the lookup budget of the request, or a client that went
// away) is not a GitHub failure. It returns the context error, counts no
// code error and keeps no cache entry.
func TestCallerContextEnds(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	e.fake.FailNextWith("GET /user", fakegh.Failure{Delay: 5 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := e.g.Resolve(ctx, bob.Token)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	if _, ok := errors.AsType[*auth.UnavailableError](err); ok {
		t.Fatal("the end of the caller's context is a platform failure")
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, codeError)); got != 0 {
		t.Fatalf("code error counted %v times", got)
	}
	if u, err := e.g.Resolve(context.Background(), bob.Token); err != nil || u.Login != "bob" {
		t.Fatalf("resolve: %v %v", u, err)
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, "200")); got != 1 {
		t.Fatalf("GET /user 200 counted %v times: an entry was kept", got)
	}
}
