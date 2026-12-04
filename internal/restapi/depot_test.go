package restapi

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/depot/replicas"
)

// fakeDepot is a DepotAdmin with fixed answers that records each call.
type fakeDepot struct {
	mu      sync.Mutex
	stats   []depotwire.ReplicaResult
	purge   []depotwire.ReplicaResult
	calls   int
	lastReq depotwire.PurgeRequest
}

func (f *fakeDepot) Stats(context.Context) (depotwire.Stats, []depotwire.ReplicaResult, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	total := depotwire.Stats{Hosts: map[string]depotwire.Counts{}}
	ok := true
	for _, r := range f.stats {
		if r.Stats == nil {
			ok = false
			continue
		}
		for h, n := range r.Stats.Hosts {
			s := total.Hosts[h]
			s.Add(n)
			total.Hosts[h] = s
		}
		total.Total.Add(r.Stats.Total)
	}
	return total, f.stats, ok
}

func (f *fakeDepot) Purge(_ context.Context, req depotwire.PurgeRequest) (int64, []depotwire.ReplicaResult, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastReq = req
	var n int64
	ok := true
	for _, r := range f.purge {
		if r.Deleted == nil {
			ok = false
			continue
		}
		n += *r.Deleted
	}
	return n, f.purge, ok
}

func (f *fakeDepot) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func i64(v int64) *int64 { return &v }

func replicaStats(name string, hosts map[string]depotwire.Counts) depotwire.ReplicaResult {
	s := depotwire.Stats{Hosts: hosts}
	for _, n := range hosts {
		s.Total.Add(n)
	}
	return depotwire.ReplicaResult{Replica: name, Stats: &s}
}

// checkContract validates the answer w of the operation op against the
// contract file api/plumbline-v1.yaml (CT-05 in part, Spec 7.4).
func checkContract(t *testing.T, op string, w *httptest.ResponseRecorder) {
	t.Helper()
	doc, err := openapi.Load(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	if kw := doc.UnsupportedKeywords(); len(kw) > 0 {
		t.Fatalf("the contract file has keywords that the validator does not know: %v", kw)
	}
	o, err := doc.Operation(op)
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := o.Response(w.Code)
	if !ok {
		t.Fatalf("%s: status %d is not in the contract", op, w.Code)
	}
	schema, ok := resp.Schema("application/json")
	if !ok {
		t.Fatalf("%s %d: no JSON schema", op, w.Code)
	}
	if r := doc.ValidateJSON(schema, w.Body.Bytes()); !r.OK() {
		t.Fatalf("%s %d: %v; body %s", op, w.Code, r.Problems, w.Body.String())
	}
}

// Spec 6.6 "Admin API and deletion", Spec 7.4: the checks of the purge
// body; the audit details hold the url without its query (Spec 8.3).
func TestParsePurge(t *testing.T) {
	for _, tc := range []struct {
		body    string
		ok      bool
		host    string
		details map[string]any
	}{
		{`{"url": "https://nodejs.org/dist/index.json"}`, true, "nodejs.org", map[string]any{"url": "https://nodejs.org/dist/index.json"}},
		{`{"url": "https://Nodejs.org/dist/index.json?a=1&token=x"}`, true, "nodejs.org", map[string]any{"url": "https://Nodejs.org/dist/index.json"}},
		{`{"url": "https://github.com:443/x"}`, true, "github.com", map[string]any{"url": "https://github.com:443/x"}},
		{`{"host": "nodejs.org"}`, true, "nodejs.org", map[string]any{"host": "nodejs.org"}},
		{`{"host": "removed-host.example"}`, true, "removed-host.example", map[string]any{"host": "removed-host.example"}},
		{``, false, "", nil},
		{`{}`, false, "", nil},
		{`null`, false, "", nil},
		{`{"url": "https://a.org/", "host": "a.org"}`, false, "", nil},
		{`{"url": "https://a.org/", "other": 1}`, false, "", nil},
		{`{"url": ""}`, false, "", nil},
		{`{"url": "http://a.org/x"}`, false, "", nil},
		{`{"url": "/relative"}`, false, "", nil},
		{`{"url": "https:///x"}`, false, "", nil},
		{`{"url": "https://user:pw@a.org/x"}`, false, "", nil},
		{`{"url": "https://a.org/x#frag"}`, false, "", nil},
		{`{"url": "https://a.org/x#"}`, false, "", nil},
		{`{"url": 3}`, false, "", nil},
		{`{"host": ""}`, false, "", nil},
		{`{"host": "Nodejs.org"}`, false, "", nil},
		{`{"host": "nodejs.org:443"}`, false, "", nil},
		{`{"host": "10.0.0.1"}`, false, "", nil},
		{`{"host": "::1"}`, false, "", nil},
		{`{"host": "-a.org"}`, false, "", nil},
		{`{"host": "a..org"}`, false, "", nil},
		{`[1]`, false, "", nil},
		// Spec 6.6 "Admin API and deletion": "exactly one of the keys url
		// and host ... both keys or no key gives 400 invalid-body". A key
		// whose value is null is a key (finding m2r1-admin-G3-R1-02).
		{`{"url": null, "host": "nodejs.org"}`, false, "", nil},
		{`{"host": "nodejs.org", "url": null}`, false, "", nil},
		{`{"url": "https://nodejs.org/x", "host": null}`, false, "", nil},
		{`{"host": null}`, false, "", nil},
		{`{"url": null}`, false, "", nil},
		{`{"Host": "nodejs.org"}`, false, "", nil},
		{`{"host": "nodejs.org"} {}`, false, "", nil},
		{`{"host": ["nodejs.org"]}`, false, "", nil},
	} {
		pt, err := parsePurge([]byte(tc.body))
		if !tc.ok {
			e, isAPI := asAPIError(err)
			if err == nil || !isAPI || e.Code != apierr.CodeInvalidBody {
				t.Errorf("%s: %v, want invalid-body", tc.body, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
			continue
		}
		if pt.host != tc.host || len(pt.details) != len(tc.details) {
			t.Errorf("%s: %+v", tc.body, pt)
		}
		for k, v := range tc.details {
			if pt.details[k] != v {
				t.Errorf("%s: details %v", tc.body, pt.details)
			}
		}
	}
}

// Spec 7.4: the routes of the five depot operations: 405 with Allow for
// another method; api-disabled with the extension switch off; 401 without
// a credential.
func TestDepotRoutes(t *testing.T) {
	cfg := testConfig("ee")
	h := noDBHandler(t, cfg)
	for _, tc := range []struct{ method, path, allow string }{
		{"POST", "/plumbline/v1/depot/stats", "GET"},
		{"GET", "/plumbline/v1/depot/purge", "POST"},
		{"DELETE", "/plumbline/v1/depot/kv/purge", "POST"},
		{"GET", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "POST"},
		{"POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache", "DELETE"},
	} {
		w := do(h, tc.method, tc.path, "", authBearer)
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: %d Allow %q", tc.method, tc.path, w.Code, w.Header().Get("Allow"))
		}
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/plumbline/v1/depot/stats"},
		{"POST", "/plumbline/v1/depot/purge"},
		{"POST", "/plumbline/v1/depot/kv/purge"},
		{"POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback"},
		{"DELETE", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache"},
	} {
		if w := do(h, tc.method, tc.path, "", ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a credential: %d", tc.method, tc.path, w.Code)
		}
		if w := do(h, tc.method, tc.path, "", authBad); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with a bad credential: %d", tc.method, tc.path, w.Code)
		}
	}
	off := testConfig("strict")
	off.API.EnableExtension = false
	ho := noDBHandler(t, off)
	wantError(t, do(ho, "GET", "/plumbline/v1/depot/stats", "", authBearer), 404, "api-disabled")
	wantError(t, do(ho, "DELETE", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache", "", authBearer), 404, "api-disabled")
	// Spec 7.2 rule 5: a bad orgRepo gets 400 invalid-org-repo.
	wantError(t, do(h, "DELETE", "/plumbline/v1/repos/coderpunch/-/repo-cache", "", authBearer), 400, "invalid-org-repo")
	wantError(t, do(h, "POST", "/plumbline/v1/repos/a//b/-/repo-cache/rollback", "", authBearer), 400, "invalid-org-repo")
}

// Spec 7.4, ADR-036: with depot.http.enabled false the stats read and the
// purge get 404 depot-disabled and the API sends no call; with
// depot.kv.enabled false the depot-kv purge gets 404 depot-disabled.
func TestDepotDisabled(t *testing.T) {
	cfg := testConfig("strict")
	cfg.Depot.HTTP.Enabled = false
	cfg.Depot.KV.Enabled = false
	f := &fakeDepot{}
	o := testOptions(nil, cfg)
	o.Depot = f
	h := New(o)
	for _, tc := range []struct{ method, path, body, op string }{
		{"GET", "/plumbline/v1/depot/stats", "", opDepotStats},
		{"POST", "/plumbline/v1/depot/purge", `{"host": "nodejs.org"}`, opDepotPurge},
		{"POST", "/plumbline/v1/depot/kv/purge", `{"domain": "default"}`, opDepotKVPurge},
	} {
		w := do(h, tc.method, tc.path, tc.body, authBearer)
		wantError(t, w, 404, "depot-disabled")
		checkContract(t, tc.op, w)
	}
	if f.count() != 0 {
		t.Fatalf("%d calls to the replicas", f.count())
	}
}

// Spec 7.4 "Depot administration": stats of each replica; 200 with total
// (DepotStats; the sum is at total.total) and replicas in the order of the
// Pod names; 502 depot-partial with the list replicas and without total
// when a replica did not answer. The answers match the contract file.
func TestDepotStats(t *testing.T) {
	f := &fakeDepot{stats: []depotwire.ReplicaResult{
		replicaStats("depot-http-0", map[string]depotwire.Counts{"nodejs.org": {Entries: 1, Bytes: 10, Hit: 3, Miss: 1}}),
		replicaStats("depot-http-1", map[string]depotwire.Counts{"nodejs.org": {Entries: 2, Bytes: 20, Hit: 1, Miss: 2, Error: 1},
			"github.com": {Entries: 4, Bytes: 40}}),
	}}
	o := testOptions(nil, testConfig("ee"))
	o.Depot = f
	h := New(o)
	w := do(h, "GET", "/plumbline/v1/depot/stats", "", authBearer)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opDepotStats, w)
	b := decode[DepotStatsResponse](t, w)
	if b.Total.Total != (depotwire.Counts{Entries: 7, Bytes: 70, Hit: 4, Miss: 3, Error: 1}) ||
		b.Total.Hosts["nodejs.org"] != (depotwire.Counts{Entries: 3, Bytes: 30, Hit: 4, Miss: 3, Error: 1}) ||
		len(b.Replicas) != 2 || b.Replicas[0].Replica != "depot-http-0" || b.Replicas[1].Stats == nil {
		t.Fatalf("%+v", b)
	}

	f.stats[1] = depotwire.ReplicaResult{Replica: "depot-http-1", Error: depotwire.ErrTimeout}
	w = do(h, "GET", "/plumbline/v1/depot/stats", "", authBearer)
	e := wantError(t, w, 502, "depot-partial")
	checkContract(t, opDepotStats, w)
	if e.Reason != "Bad Gateway" || e.Message != "1 of 2 depot-http replicas did not answer" {
		t.Fatalf("%+v", e)
	}
	m := decode[map[string]any](t, w)
	reps, _ := m["replicas"].([]any)
	if _, hasTotal := m["total"]; hasTotal || len(reps) != 2 {
		t.Fatalf("502 body %v", m)
	}
	r0, r1 := reps[0].(map[string]any), reps[1].(map[string]any)
	if r0["stats"] == nil || r0["error"] != nil || r1["error"] != "timeout" || r1["stats"] != nil || r1["replica"] != "depot-http-1" {
		t.Fatalf("replicas %v", reps)
	}
}

// Spec 7.4: the depot-kv purge refuses a body without domain (400), a
// domain that fails the pattern of Spec 6.3 or is not known (404
// domain-not-found), before any task.
func TestDepotKVPurgeRefusals(t *testing.T) {
	h := noDBHandler(t, testConfig("strict"))
	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{``, "invalid-body", 400},
		{`{}`, "invalid-body", 400},
		{`{"domain": "default", "x": 1}`, "invalid-body", 400},
		{`{"domain": 3}`, "invalid-body", 400},
		{`{"domain": ""}`, "domain-not-found", 404},
		{`{"domain": "Default"}`, "domain-not-found", 404},
		{`{"domain": "plb:*"}`, "domain-not-found", 404},
		{`{"domain": "default.cs0123"}`, "domain-not-found", 404},
		{`{"domain": "other"}`, "domain-not-found", 404},
		{`{"domain": "` + strings.Repeat("a", 40) + `"}`, "domain-not-found", 404},
	} {
		w := do(h, "POST", "/plumbline/v1/depot/kv/purge", tc.body, authBearer)
		wantError(t, w, tc.status, tc.code)
		checkContract(t, opDepotKVPurge, w)
	}
}

// Spec 7.4, Spec 6.6: with the real admin client and replicas that have no
// DNS record, the stats read answers 502 depot-partial with each replica
// of the expected set unreachable, in the order of the Pod names.
func TestDepotStatsUnreachable(t *testing.T) {
	cfg := testConfig("strict")
	set, err := replicas.Expected(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := replicas.NewClient(replicas.Options{Set: set, Token: "t",
		RootCAs: func() (*x509.CertPool, error) { return x509.NewCertPool(), nil },
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "no such host", Name: addr, IsNotFound: true}
		}})
	o := testOptions(nil, cfg)
	o.Depot = c
	w := do(New(o), "GET", "/plumbline/v1/depot/stats", "", authBearer)
	wantError(t, w, 502, "depot-partial")
	checkContract(t, opDepotStats, w)
	var b struct {
		Replicas []depotwire.ReplicaResult `json:"replicas"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Replicas) != 2 || b.Replicas[0] != (depotwire.ReplicaResult{Replica: "depot-http-0", Error: "unreachable"}) ||
		b.Replicas[1] != (depotwire.ReplicaResult{Replica: "depot-http-1", Error: "unreachable"}) {
		t.Fatalf("%+v", b.Replicas)
	}
}

// purgeURLOfBody returns an https URL whose purge body, as the admin client
// encodes it for the replicas, has exactly n bytes; each "<" of the path
// takes six bytes in the encoded body (<) and one in the url.
func purgeURLOfBody(t *testing.T, n int, escaped bool) string {
	t.Helper()
	base := "https://nodejs.org/"
	unit, cost := "a", 1
	if escaped {
		unit, cost = "<", 6
	}
	fixed := len(`{"url":""}`) + len(base)
	rest := n - fixed
	u := base + strings.Repeat(unit, rest/cost) + strings.Repeat("a", rest%cost)
	b, err := json.Marshal(depotwire.PurgeRequest{URL: u})
	if err != nil || len(b) != n {
		t.Fatalf("encoded body has %d bytes, want %d (%v)", len(b), n, err)
	}
	return u
}

// Spec 7.4 "Depot administration": "A body that fails them gets 400
// invalid-body"; a 502 depot-partial means that replicas did not answer
// and that a retry can work. Each depot-http replica refuses a purge body
// above depotwire.MaxPurgeBody (Spec 6.6), so the API refuses a url whose
// forwarded body is larger with 400 invalid-body before any replica call,
// and measures the encoded body, not the url (finding m2r3-admin-M2R3-DA-01).
func TestDepotPurgeBodyLimit(t *testing.T) {
	f := &fakeDepot{purge: []depotwire.ReplicaResult{
		{Replica: "depot-http-0", Deleted: i64(0)}, {Replica: "depot-http-1", Deleted: i64(0)},
	}}
	o := testOptions(nil, testConfig("ee"))
	o.Depot = f
	h := New(o)
	for _, escaped := range []bool{false, true} {
		u := purgeURLOfBody(t, depotwire.MaxPurgeBody+1, escaped)
		body, err := json.Marshal(map[string]string{"url": u})
		if err != nil {
			t.Fatal(err)
		}
		w := do(h, "POST", "/plumbline/v1/depot/purge", string(body), authBearer)
		wantError(t, w, 400, "invalid-body")
		checkContract(t, opDepotPurge, w)
		if f.count() != 0 {
			t.Fatalf("escaped %v: %d calls to the replicas", escaped, f.count())
		}
	}
	// A url whose forwarded body has exactly MaxPurgeBody bytes passes the
	// checks and goes to the replicas unchanged.
	for _, escaped := range []bool{false, true} {
		u := purgeURLOfBody(t, depotwire.MaxPurgeBody, escaped)
		pt, err := parsePurge([]byte(`{"url": ` + strconvQuote(t, u) + `}`))
		if err != nil || pt.req.URL != u || pt.host != "nodejs.org" {
			t.Fatalf("escaped %v: %v", escaped, err)
		}
	}
}

func strconvQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
