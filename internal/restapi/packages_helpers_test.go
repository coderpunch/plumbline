package restapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Test helpers of the G3 package operation tests (M5 plan Section 1.5; M3
// critic addition C-11: each group has its own helpers file).

// pkgStore is a pkgindex.Store fake: MatchingRepos returns repos (or err)
// and records the scope, the filter and whether it ran in a transaction;
// the searches page over packages and usages by their keyset.
type pkgStore struct {
	mu       sync.Mutex
	repos    []pkgindex.RepoRef
	err      error
	packages []pkgindex.PackageSummary
	usages   []pkgindex.Usage
	calls    []pkgCall
}

// pkgCall is one recorded Store call.
type pkgCall struct {
	op      string
	scope   pkgindex.Scope
	trigger pkgindex.TriggerFilter
	inTx    bool
	first   int
	targets bool
}

func (s *pkgStore) record(c pkgCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
}

func (s *pkgStore) recorded() []pkgCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]pkgCall(nil), s.calls...)
}

func (s *pkgStore) MatchingRepos(_ context.Context, q pkgindex.Querier, sc pkgindex.Scope, f pkgindex.TriggerFilter) ([]pkgindex.RepoRef, error) {
	_, tx := q.(pgx.Tx)
	s.record(pkgCall{op: "MatchingRepos", scope: sc, trigger: f, inTx: tx})
	return s.repos, s.err
}

func (s *pkgStore) SearchPackages(_ context.Context, _ pkgindex.Querier, sc pkgindex.Scope, _ pkgindex.PackageFilter, after *pkgindex.PackageKey, first int) (pkgindex.Page[pkgindex.PackageSummary], error) {
	s.record(pkgCall{op: "SearchPackages", scope: sc, first: first})
	var out pkgindex.Page[pkgindex.PackageSummary]
	start := 0
	for i, p := range s.packages {
		if after != nil && (pkgindex.PackageKey{Datasource: p.Datasource, PackageName: p.PackageName, RegistryURL: p.RegistryURL}) == *after {
			start = i + 1
		}
	}
	for _, p := range s.packages[start:] {
		if len(out.Items) == first {
			out.HasNext = true
			break
		}
		out.Items = append(out.Items, p)
	}
	return out, s.err
}

func (s *pkgStore) SearchUsages(_ context.Context, _ pkgindex.Querier, sc pkgindex.Scope, _ pkgindex.UsageFilter, after *pkgindex.UsageKey, first int, withTargets bool) (pkgindex.Page[pkgindex.Usage], error) {
	s.record(pkgCall{op: "SearchUsages", scope: sc, first: first, targets: withTargets})
	var out pkgindex.Page[pkgindex.Usage]
	for _, u := range s.usages {
		if after != nil && (u.Repository < after.FullName || (u.Repository == after.FullName && u.ID <= after.ID)) {
			continue
		}
		if len(out.Items) == first {
			out.HasNext = true
			break
		}
		out.Items = append(out.Items, u)
	}
	return out, s.err
}

func (s *pkgStore) UsedDatasources(context.Context, pkgindex.Querier) ([]string, error) {
	return nil, errors.New("not used")
}

func (s *pkgStore) MatchByName(context.Context, pkgindex.Querier, []pkgindex.NameKey) ([]pkgindex.NameMatch, error) {
	return nil, errors.New("not used")
}

func (s *pkgStore) DeleteRepos(context.Context, pkgindex.Querier, []int64) (int64, error) {
	return 0, errors.New("not used")
}

// gqlEngine is a pkgindex.GraphQL fake: it records each call and the
// deadline of the request context, and answers 200 {"data":{}}.
type gqlEngine struct {
	mu       sync.Mutex
	calls    []pkgindex.GraphQLCall
	deadline time.Duration
}

func (g *gqlEngine) Serve(w http.ResponseWriter, r *http.Request, c pkgindex.GraphQLCall) {
	g.mu.Lock()
	g.calls = append(g.calls, c)
	if d, ok := r.Context().Deadline(); ok {
		g.deadline = time.Until(d)
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", pkgindex.ResponseContentType(r))
	_, _ = w.Write([]byte(`{"data":{}}`))
}

func (g *gqlEngine) last() (pkgindex.GraphQLCall, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return pkgindex.GraphQLCall{}, false
	}
	return g.calls[len(g.calls)-1], true
}

func (g *gqlEngine) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

// pkgHandler is a handler in mode with the package parts st and gql, for the
// principal p (nil: the server API secret) and the Authorizer az (nil:
// StaticAuthorizer), with the changes of mod.
func (e *env) pkgHandler(mode string, st pkgindex.Store, gql pkgindex.GraphQL, p *auth.Principal, az auth.Authorizer, mod ...func(*config.Config)) http.Handler {
	cfg := testConfig(mode)
	cfg.RBAC.Enabled = p != nil && p.Kind == auth.KindPlatformToken
	for _, m := range mod {
		m(cfg)
	}
	o := testOptions(e.API, cfg)
	if p != nil {
		o.Authenticator = seamAuth{p: p}
	}
	o.Authorizer = az
	o.Packages, o.PackageGraphQL = st, gql
	return New(o)
}

// auditResults returns the number of audit rows of action for each result.
func (e *env) auditResults(t *testing.T, action string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, a := range e.audits(t, action) {
		out[a.Result]++
	}
	return out
}

// pkgTask is one package-fanout task row.
type pkgTask struct {
	Type, Executor, Reason, DedupKey string
	OrgID                            *int64
	Repositories                     []string
	Payload                          map[string]any
	Priority                         int
}

// pkgTasks returns the package-fanout task rows.
func (e *env) pkgTasks(t interface {
	Helper()
	Fatal(...any)
}) []pkgTask {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT type, executor, reason, coalesce(dedup_key, ''), org_id,
       repositories, payload, priority FROM plumbline.task WHERE action = 'package-fanout' ORDER BY added_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []pkgTask
	for rows.Next() {
		var k pkgTask
		if err := rows.Scan(&k.Type, &k.Executor, &k.Reason, &k.DedupKey, &k.OrgID, &k.Repositories, &k.Payload, &k.Priority); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}
