// Package ext holds test CT-05 (Spec 13.2, Spec 7.11): the conformance of
// the extension API under /plumbline/v1/ with its own contract file
// api/plumbline-v1.yaml (Spec 7.4). The profile has no allowed difference
// and no extension field: each member that the file does not declare
// fails. The extension API is strict in both compatibility modes and never
// sends Renovate-EE-Version (Spec 7.2).
package ext

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
)

// suite is one compatibility mode of a run.
type suite struct {
	h    *harness.Harness
	e    *ctenv.Env
	mode harness.Mode
	hs   ctenv.Handlers
	dp   depotHandlers
}

// depotHandlers are the handlers of the depot operations (Spec 7.4
// "Depot administration").
type depotHandlers struct {
	OK      http.Handler // depot.http and depot.kv enabled, every replica answers
	Partial http.Handler // one replica does not answer (502 depot-partial)
	Off     http.Handler // depot.http.enabled and depot.kv.enabled false (404 depot-disabled)
	NoAdmin http.Handler // depot.http.enabled without an admin client: an internal fault
	Broken  http.Handler // depot on, a database that does not answer
}

// knownDomains are the trust domains of the configuration of the depot
// handlers (Spec 7.4: each tenant ID).
var knownDomains = map[string]struct{}{"coderpunch": {}}

func depotOn(c *config.Config)  { c.Depot.HTTP.Enabled, c.Depot.KV.Enabled = true, true }
func depotOff(c *config.Config) { c.Depot.HTTP.Enabled, c.Depot.KV.Enabled = false, false }

// cred is one credential with its scheme label.
type cred struct{ auth, scheme string }

type creds struct {
	sec, plain, bad, allow, bypass, reader, outsider, gsys, grbac, limited cred
}

func (s *suite) creds() creds {
	c := s.e.Creds
	return creds{cred{c.Secret, harness.SchemeSecret}, cred{c.SecretPlain, harness.SchemeSecretPlain},
		cred{c.Bad, harness.SchemeInvalid}, cred{c.Allow, harness.SchemeAllowlist}, cred{c.Bypass, harness.SchemeBypass},
		cred{c.Reader, harness.SchemeRBAC}, cred{c.Outsider, harness.SchemeRBAC}, cred{c.GSystem, harness.SchemeGrant},
		cred{c.GRBAC, harness.SchemeGrant}, cred{c.Limited, harness.SchemeGrant}}
}

// do sends rq in the mode of the suite with the credential c.
func (s *suite) do(t *testing.T, handler http.Handler, c cred, rq harness.Request) *httptest.ResponseRecorder {
	t.Helper()
	rq.Mode = s.mode
	rq.Auth, rq.Scheme = c.auth, c.scheme
	return s.h.Do(t, handler, rq)
}

func withExpect(rq harness.Request, status int, valid bool) harness.Request {
	rq.Expect, rq.Valid = status, valid
	return rq
}

// authCases: 401 without a credential and with a refused one (no body,
// Spec 8.2), 403 for a valid key without the grant (Spec 8.1), 500 for a
// database fault.
func (s *suite) authCases(t *testing.T, rq harness.Request, broken http.Handler) {
	t.Helper()
	c := s.creds()
	s.do(t, s.hs.OK, cred{}, withExpect(rq, 401, false))
	s.do(t, s.hs.OK, c.bad, withExpect(rq, 401, false))
	s.do(t, s.hs.OK, c.limited, withExpect(rq, 403, false))
	if broken != nil {
		s.do(t, broken, c.sec, withExpect(rq, 500, rq.Valid))
	}
}

// code asserts the plumblineCode of an error answer.
func code(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	var b struct {
		Code string `json:"plumblineCode"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Code != want {
		t.Errorf("plumblineCode %q, want %q (Spec 7.4); body %s", b.Code, want, harness.Truncate(w.Body.String()))
	}
}

// object decodes a JSON object answer.
func object(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %s: %v", harness.Truncate(w.Body.String()), err)
	}
	return m
}

// array decodes a JSON array answer.
func array(t *testing.T, w *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var a []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatalf("body %s: %v", harness.Truncate(w.Body.String()), err)
	}
	return a
}

// nullRule asserts the null rule of one field of a 7.4 table: want true
// means the value must be null, false that it must not be null. Each field
// is always present.
func nullRule(t *testing.T, where string, m map[string]any, field string, wantNull bool) {
	t.Helper()
	v, ok := m[field]
	switch {
	case !ok:
		t.Errorf("%s: field %s is absent; Spec 7.4: each field is always present", where, field)
	case wantNull && v != nil:
		t.Errorf("%s: %s is %v, the null rule of Spec 7.4 says null", where, field, v)
	case !wantNull && v == nil:
		t.Errorf("%s: %s is null, the null rule of Spec 7.4 says not null", where, field)
	}
}

// auditCount counts the audit rows of action.
func (s *suite) auditCount(t *testing.T, action string) int64 {
	t.Helper()
	return s.e.Int(t, `SELECT count(*) FROM plumbline.audit_log WHERE action = $1`, action)
}

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v
}

func p(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func contains(w *httptest.ResponseRecorder, s string) bool {
	return strings.Contains(w.Body.String(), s)
}

// fakeDepot is a local DepotAdmin with two replicas (Spec 7.4: the admin
// client calls the replicas of the expected set in parallel). With fail,
// depot-http-1 does not answer.
type fakeDepot struct{ fail bool }

func (f fakeDepot) Stats(context.Context) (depotwire.Stats, []depotwire.ReplicaResult, bool) {
	one := depotwire.Stats{Hosts: map[string]depotwire.Counts{"nodejs.org": {Entries: 2, Bytes: 100, Hit: 5, Miss: 1}},
		Total: depotwire.Counts{Entries: 2, Bytes: 100, Hit: 5, Miss: 1}}
	two := depotwire.Stats{Hosts: map[string]depotwire.Counts{"nodejs.org": {Entries: 1, Bytes: 40, Hit: 1, Error: 2},
		"registry.npmjs.org": {Entries: 3, Bytes: 60, Miss: 4}}, Total: depotwire.Counts{Entries: 4, Bytes: 100, Hit: 1, Miss: 4, Error: 2}}
	if f.fail {
		return depotwire.Stats{}, []depotwire.ReplicaResult{{Replica: "depot-http-0", Stats: &one},
			{Replica: "depot-http-1", Error: depotwire.ErrTimeout}}, false
	}
	total := depotwire.Stats{Hosts: map[string]depotwire.Counts{}}
	for _, st := range []depotwire.Stats{one, two} {
		for h, c := range st.Hosts {
			sum := total.Hosts[h]
			sum.Add(c)
			total.Hosts[h] = sum
		}
		total.Total.Add(st.Total)
	}
	return total, []depotwire.ReplicaResult{{Replica: "depot-http-0", Stats: &one}, {Replica: "depot-http-1", Stats: &two}}, true
}

func (f fakeDepot) Purge(context.Context, depotwire.PurgeRequest) (int64, []depotwire.ReplicaResult, bool) {
	three, zero := int64(3), int64(0)
	if f.fail {
		return 3, []depotwire.ReplicaResult{{Replica: "depot-http-0", Deleted: &three},
			{Replica: "depot-http-1", Error: depotwire.ErrTimeout}}, false
	}
	return 3, []depotwire.ReplicaResult{{Replica: "depot-http-0", Deleted: &three}, {Replica: "depot-http-1", Deleted: &zero}}, true
}
