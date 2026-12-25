package ext

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// success returns a request of op that succeeds for a caller with the grant
// of the row, and the handler that serves it. A write gets fresh state.
func (s *suite) success(t *testing.T, op string) (harness.Request, http.Handler) {
	t.Helper()
	e := s.e
	ok := func(rq harness.Request) (harness.Request, http.Handler) {
		rq.Op, rq.Valid = op, true
		return rq, s.hs.OK
	}
	switch op {
	case "getPlumblineOpenAPI", "listPools", "listApiKeys", "listAuditLog":
		return ok(harness.Request{Expect: 200})
	case "getJobDetail":
		return ok(harness.Request{Path: p("jobId", e.Seed.Running.String()), Expect: 200})
	case "streamJobLog":
		// A finished job: the stream sends its lines and end, then closes.
		return ok(harness.Request{Path: p("jobId", e.Seed.Finished.String()), Expect: 200})
	case "cancelJob":
		_, repo := e.Repo(t, "coderpunch/cancel-m-"+uuid.NewString()[:8])
		id := uuid.New()
		e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ($1, $2, 'api-request', 50)`, id, repo)
		return ok(harness.Request{Path: p("jobId", id.String()), Expect: 200})
	case "getPostRunRepositoryInfo":
		return ok(harness.Request{Path: p("orgRepo", e.Seed.Reported), Expect: 200})
	case "getDepotStats":
		return harness.Request{Op: op, Valid: true, Expect: 200}, s.dp.OK
	case "purgeDepotHttp":
		return harness.Request{Op: op, Body: `{"host":"registry.npmjs.org"}`, Valid: true, Expect: 200}, s.dp.OK
	case "purgeDepotKv":
		return harness.Request{Op: op, Body: `{"domain":"coderpunch"}`, Valid: true, Expect: 202}, s.dp.OK
	case "rollbackRepoCache":
		repo := "coderpunch/cache-m-" + uuid.NewString()[:8]
		_, id := e.Repo(t, repo)
		e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x28b52ffd', 10, 4, sha256('x'::bytea), gen_random_uuid())`, id)
		return ok(harness.Request{Path: p("orgRepo", repo), Expect: 200})
	case "deleteRepoCache":
		return ok(harness.Request{Path: p("orgRepo", "coderpunch/status-new"), Expect: 200})
	case "createApiKey":
		return ok(harness.Request{Body: `{"name":"ct matrix","scopes":["org:read@coderpunch"]}`, Expect: 201})
	case "revokeApiKey":
		return ok(harness.Request{Path: p("id", s.storedKey(t)), Expect: 204})
	}
	t.Fatalf("no success request for %s", op)
	return harness.Request{}, nil
}

// storedKey inserts an API key row that no case uses and returns its ID.
func (s *suite) storedKey(t *testing.T) string {
	t.Helper()
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(id))
	s.e.Exec(t, `INSERT INTO plumbline.api_key (id, name, secret_hash, scopes, created_by, expires_at)
VALUES ($1, 'ct stored', $2, '{system}', 'server-secret', now() + interval '1 day')`, id, sum[:])
	return id
}

// platformCases: M3 critic addition C-6 (Spec 8.4 "Platform tokens can call
// only the scoped rows, with RBAC on"): a platform token gets 403 on each
// System row of /plumbline/v1, also a user of the allowlist, who has system
// on /system (an allowlist user cannot create an API key); with
// rbac.enabled false a platform token gets 403 also on the scoped rows.
func (s *suite) platformCases(t *testing.T) {
	c, e := s.creds(), s.e
	for _, op := range systemOperations {
		t.Run(op, func(t *testing.T) {
			for _, cr := range []cred{c.allow, c.reader, c.bypass} {
				rq, h := s.success(t, op)
				s.do(t, h, cr, withExpect(rq, 403, true))
				rq, _ = s.success(t, op)
				s.do(t, s.hs.RBACOff, cr, withExpect(rq, 403, true))
			}
		})
	}
	keys := e.Int(t, `SELECT count(*) FROM plumbline.api_key`)
	rq, _ := s.success(t, "createApiKey")
	s.do(t, s.hs.OK, c.allow, withExpect(rq, 403, true))
	if n := e.Int(t, `SELECT count(*) FROM plumbline.api_key`); n != keys {
		t.Errorf("an allowlist token created an API key (C-6, Spec 8.4)")
	}
	for _, op := range scopedOperations {
		t.Run(op, func(t *testing.T) {
			for _, cr := range []cred{c.reader, c.allow, c.bypass} {
				rq, _ := s.success(t, op)
				s.do(t, s.hs.RBACOff, cr, withExpect(rq, 403, true))
			}
			rq, _ := s.success(t, op)
			s.do(t, s.hs.OK, c.bypass, rq) // Spec 8.4: a bypass user has every RBAC scope with RBAC on
		})
	}
}

// unavailableCases: M3 critic addition C-5 (Spec 7.2: the extension API is
// always strict): a scoped row with a GitHub that does not answer gives 503
// rbac-unavailable with Retry-After, also in ee mode; no cache keeps the
// failure (Spec 8.4). The identity lookup of a platform token runs in the
// authentication step, before the C-6 refusal (Spec 8.1 order), so each
// System row gives the same 503, which the contract file declares (M3
// round 4 R4-API-01).
func (s *suite) unavailableCases(t *testing.T) {
	c := s.creds()
	for _, op := range append(scopedOperations, systemOperations...) {
		rq, _ := s.success(t, op)
		w := s.do(t, s.hs.Down, c.reader, withExpect(rq, 503, true))
		code(t, w, "rbac-unavailable")
		if w.Header().Get("Retry-After") == "" {
			t.Errorf("%s 503 without Retry-After (Spec 7.2)", op)
		}
	}
	h := s.e.Handler(t, ctenv.Options{Mode: s.mode})
	tok := strings.TrimPrefix(c.reader.auth, "Bearer ")
	before := s.e.GitHub.UserCalls(tok, "GET /user")
	s.e.GitHub.FailNextWith("GET /user", ghfake.Failure{Status: http.StatusServiceUnavailable, Header: map[string]string{"Retry-After": "7"}})
	rq, _ := s.success(t, "getPostRunRepositoryInfo")
	w := s.do(t, h, c.reader, withExpect(rq, 503, true))
	if w.Header().Get("Retry-After") != "7" {
		t.Errorf("Retry-After %q, want the value of the platform 7 (Spec 8.4)", w.Header().Get("Retry-After"))
	}
	s.do(t, h, c.reader, rq)
	if n := s.e.GitHub.UserCalls(tok, "GET /user") - before; n != 2 {
		t.Errorf("GET /user calls %d, want 2: no cache keeps the failure (Spec 8.4)", n)
	}
}
