//go:build integration

package apirole

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// TestBuildAPISystemIdentityFreshness: UT-11 and IT-22 through the wiring of
// the role (BuildAPI). Spec 8.4 "Caches": a System operation uses an
// identity entry only if the entry is younger than the rbac lifetime; else
// Plumbline calls GET /user again. Spec 8.2 systemApiAllowedUser: the list
// works with or without rbac.enabled. So with rbac.enabled false an
// allowlist token that GitHub revokes loses System access after the rbac
// lifetime (5m), not after the identity lifetime (1h or more).
func TestBuildAPISystemIdentityFreshness(t *testing.T) {
	for name, enabled := range map[string]bool{"rbac off": false, "rbac on": true} {
		t.Run(name, func(t *testing.T) {
			env := logstoretest.New(t)
			alice := ghfake.User{ID: 9201, Login: "fresh-alice", Token: "ghp_freshAlice0000000000000000000000000000"}
			gh := ghfake.New(t, ghfake.Config{Users: []ghfake.User{alice}})

			cfg := config.Defaults()
			cfg.API.Enabled, cfg.API.EnableSystem = true, true
			cfg.RBAC.Enabled = enabled
			cfg.RBAC.SystemAllowedUsers = []string{alice.Login}
			cfg.RBAC.CacheTTL.RBACIdentity = 8 * time.Hour // the longest identity lifetime (U-54)

			var mu sync.Mutex
			clock := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
			advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }

			api, err := BuildAPI(APIOptions{
				Config: cfg, Pool: env.API, HTTPClient: http.DefaultClient, GitHubBaseURL: gh.URL,
				Transport: http.DefaultTransport, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Version: "0.0.0-test", Now: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			call := func() int {
				req := httptest.NewRequest(http.MethodGet, "/system/v1/jobs/queue", nil)
				req.Header.Set("Authorization", "Bearer "+alice.Token)
				rec := httptest.NewRecorder()
				api.Handler.ServeHTTP(rec, req)
				return rec.Code
			}
			users := func() int { return gh.UserCalls(alice.Token, "GET /user") }

			if code := call(); code != http.StatusOK || users() != 1 {
				t.Fatalf("first call: status %d, GET /user calls %d", code, users())
			}
			advance(4 * time.Minute) // younger than the rbac lifetime: the entry counts
			if code := call(); code != http.StatusOK || users() != 1 {
				t.Fatalf("young entry: status %d, GET /user calls %d", code, users())
			}
			advance(time.Minute) // as old as the rbac lifetime: GET /user again
			if code := call(); code != http.StatusOK || users() != 2 {
				t.Fatalf("old entry: status %d, GET /user calls %d (Spec 8.4 Caches)", code, users())
			}

			revoked := alice
			revoked.Revoked = true
			gh.SetUser(revoked)
			// The identity entry (8h) still lives, so only a new GET /user
			// (the fake answers 401 and does not count calls of a revoked
			// token) can refuse the token.
			advance(5 * time.Minute)
			if code := call(); code != http.StatusUnauthorized {
				t.Fatalf("revoked token after the rbac lifetime: status %d, want 401 (Spec 8.4 Caches)", code)
			}
		})
	}
}
