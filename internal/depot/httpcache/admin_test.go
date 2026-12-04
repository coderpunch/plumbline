package httpcache

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/depot/depotwire"
)

const (
	token1 = "token-line-one-0123456789abcdef0123"
	token2 = "token-line-two-0123456789abcdef0123"
)

func newAdmin(t *testing.T, f *fixture) *httptest.Server {
	t.Helper()
	a, err := NewAdmin(AdminOptions{Handler: f.h, Tokens: []string{token1, token2, ""}, Metrics: f.m})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(PerWriteDeadline(WriteDeadline, a))
	t.Cleanup(srv.Close)
	return srv
}

func adminDo(t *testing.T, srv *httptest.Server, method, path, auth, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestAdminToken is Spec 6.6 "Admin API and deletion" and ADR-034: the
// token file can have two lines; depot-http accepts each line; a call
// without a valid token gets 401 unauthorized.
func TestAdminToken(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {})
	srv := newAdmin(t, f)
	for _, tc := range []struct {
		auth   string
		status int
	}{
		{"Bearer " + token1, 200},
		{"Bearer " + token2, 200},
		{"", 401},
		{"Bearer ", 401},
		{"Bearer wrong", 401},
		{"Basic " + token1, 401},
		{"Bearer " + token1 + "x", 401},
		{"bearer " + token1, 401},
	} {
		code, body := adminDo(t, srv, "GET", depotwire.PathStats, tc.auth, "")
		if code != tc.status {
			t.Errorf("%q: %d", tc.auth, code)
		}
		if code == 401 && body != `{"error":"unauthorized"}`+"\n" {
			t.Errorf("401 body %q", body)
		}
	}
	// The token check comes first, also for a wrong method or path.
	if code, _ := adminDo(t, srv, "POST", depotwire.PathStats, "", ""); code != 401 {
		t.Errorf("no token, POST stats: %d", code)
	}
	if code, body := adminDo(t, srv, "POST", depotwire.PathStats, "Bearer "+token1, ""); code != 405 || !strings.Contains(body, CodeMethodNotAllowed) {
		t.Errorf("POST stats: %d %q", code, body)
	}
	if code, _ := adminDo(t, srv, "GET", depotwire.PathPurge, "Bearer "+token1, ""); code != 405 {
		t.Errorf("GET purge: %d", code)
	}
}

// TestAdminStats is Spec 6.6 and IT-13 (stats part): the entry count, the
// stored bytes and the hit, miss and error counts of each host, and total.
// hit counts hit, revalidated, coalesced, negative and stale.
func TestAdminStats(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "missing") {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(r.URL.Path, "broken") {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, "12345")
	})
	srv := newAdmin(t, f)
	f.get(nodeIndex)                                         // miss
	f.get(nodeIndex)                                         // hit
	f.get("/m/nodejs.org/dist/v1/missing")                   // miss (negative stored)
	f.get("/m/nodejs.org/dist/v1/missing")                   // negative
	f.get("/m/nodejs.org/dist/v1/broken")                    // error
	f.get("/m/github.com/o/r/releases/download/v1/tool.tgz") // miss
	f.get("/m/evil.example/x")                               // refused, not in the stats
	code, body := adminDo(t, srv, "GET", depotwire.PathStats, "Bearer "+token1, "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var st depotwire.Stats
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		t.Fatal(err)
	}
	node := st.Hosts["nodejs.org"]
	// Bytes: the 5 bytes of the index and the 19 bytes of the stored 404
	// body "404 page not found\n".
	if node != (depotwire.Counts{Entries: 2, Bytes: 24, Hit: 2, Miss: 2, Error: 1}) {
		t.Errorf("nodejs.org %+v", node)
	}
	if gh := st.Hosts["github.com"]; gh != (depotwire.Counts{Entries: 1, Bytes: 5, Miss: 1}) {
		t.Errorf("github.com %+v", gh)
	}
	if st.Total != (depotwire.Counts{Entries: 3, Bytes: 29, Hit: 2, Miss: 3, Error: 1}) {
		t.Errorf("total %+v", st.Total)
	}
	if _, ok := st.Hosts["evil.example"]; ok || len(st.Hosts) != 2 {
		t.Errorf("hosts %v", st.Hosts)
	}
}

// TestAdminPurge is FR-DEPOT-011 and Spec 6.6: the purge of one URL deletes
// each varyHash variant; the purge of one host deletes each entry of the
// host, also of a host that is not on the allowlist; the answer is
// {"deleted": n}; plumbline_depot_http_purges_total counts the scope.
func TestAdminPurge(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dist/index.json" {
			w.Header().Set("Vary", "Accept")
		}
		_, _ = io.WriteString(w, "x")
	})
	srv := newAdmin(t, f)
	f.get(nodeIndex, "Accept", "a")
	f.get(nodeIndex, "Accept", "b")
	f.get(nodeTar)
	f.get("/m/github.com/o/r/releases/download/v1/tool.tgz")
	auth := "Bearer " + token2
	code, body := adminDo(t, srv, "POST", depotwire.PathPurge, auth, `{"url":"HTTPS://NodeJS.org:443/dist/index.json"}`)
	if code != 200 || body != `{"deleted":2}`+"\n" {
		t.Errorf("url purge: %d %q", code, body)
	}
	resp, _ := f.get(nodeIndex, "Accept", "a")
	expect(t, resp, 200, ResultMiss)
	code, body = adminDo(t, srv, "POST", depotwire.PathPurge, auth, `{"host":"nodejs.org"}`)
	if code != 200 || body != `{"deleted":2}`+"\n" {
		t.Errorf("host purge: %d %q", code, body)
	}
	code, body = adminDo(t, srv, "POST", depotwire.PathPurge, auth, `{"host":"removed.example"}`)
	if code != 200 || body != `{"deleted":0}`+"\n" {
		t.Errorf("removed host: %d %q", code, body)
	}
	if use, _ := f.store.Usage(); use["nodejs.org"].Entries != 0 || use["github.com"].Entries != 1 {
		t.Errorf("usage %v", use)
	}
	if counterValue(f.m.Purges.WithLabelValues("url")) != 1 || counterValue(f.m.Purges.WithLabelValues("host")) != 2 {
		t.Error("purges_total")
	}
}

// TestAdminPurgeInvalid is Spec 6.6: an unknown key, both keys or no key,
// a url that is not an absolute https URL with a host (or has user
// information or a fragment), and a host that is not a lowercase DNS name
// without a port give 400 invalid-body.
func TestAdminPurgeInvalid(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {})
	srv := newAdmin(t, f)
	for _, body := range []string{
		``, `{}`, `[]`, `null`, `{"url":"https://nodejs.org/x","host":"nodejs.org"}`, `{"path":"/x"}`,
		`{"url":""}`, `{"host":""}`, `{"url":1}`, `{"host":"nodejs.org"} {}`, `{"host":"nodejs.org"}x`,
		`{"url":"http://nodejs.org/x"}`, `{"url":"https:///x"}`, `{"url":"https://u:p@nodejs.org/x"}`,
		`{"url":"https://nodejs.org/x#frag"}`, `{"url":"nodejs.org/x"}`,
		`{"host":"NodeJS.org"}`, `{"host":"nodejs.org:443"}`, `{"host":"10.0.0.1"}`, `{"host":"a b"}`,
		`{"host":"nodejs.org","host":"x"} trailing`,
		`{"host":"` + strings.Repeat("a", depotwire.MaxPurgeBody) + `"}`,
	} {
		code, got := adminDo(t, srv, "POST", depotwire.PathPurge, "Bearer "+token1, body)
		if code != 400 || got != `{"error":"invalid-body"}`+"\n" {
			t.Errorf("%.60s: %d %q", body, code, got)
		}
	}
}
