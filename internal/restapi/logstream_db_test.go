package restapi

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// streamPath is the path of streamJobLog (Spec 7.4).
func streamPath(id string) string { return "/plumbline/v1/jobs/" + id + "/log/stream" }

// doStream sends one request with the header Last-Event-ID.
func doStream(h http.Handler, method, target, authz, lastEventID string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "plumbline.lan.example"
	r.Header.Set("Authorization", authz)
	if lastEventID != "" {
		r.Header.Set("Last-Event-ID", lastEventID)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(context.Background()))
	return w
}

// TestStreamJobLog checks the checks of Spec 7.4 "Live log stream" before
// the stream, in the order of Spec 8.1: 400 for a bad jobId, 404
// job-not-found, the authorization of getJobDetail (403), 400
// invalid-parameter for a bad Last-Event-ID; then the stream of a finished
// job (its stored lines, then end with the EE status) with the headers of
// Spec 7.2, the resume after Last-Event-ID and HEAD.
func TestStreamJobLog(t *testing.T) {
	e := newEnv(t)
	fin := e.ActiveJob(t, "coderpunch/finished")
	e.storeLines(t, fin.ID, `{"msg":"one"}`, "not json", `{"msg":"two"}`)
	e.Finish(t, fin, time.Minute)

	o := testOptions(e.API, testConfig("strict"))
	o.LiveLog = livelog.New(livelog.Options{DB: e.API})
	h := New(o)

	w := doStream(h, http.MethodGet, streamPath(fin.ID.String()), authBearer, "")
	want := "id: 0:0\nevent: log\ndata: {\"msg\":\"one\"}\n\n" +
		"id: 0:2\nevent: log\ndata: {\"msg\":\"two\"}\n\n" +
		"event: end\ndata: {\"jobId\":\"" + fin.ID.String() + "\",\"status\":\"success\"}\n\n"
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || w.Body.String() != want {
		t.Fatalf("stream: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	if w.Header().Get("Plumbline-Version") != testVersion || w.Header().Get("Plumbline-Request-Id") == "" {
		t.Fatalf("headers %v", w.Header())
	}
	w = doStream(h, http.MethodGet, streamPath(fin.ID.String()), authBearer, "0:0")
	if !strings.HasPrefix(w.Body.String(), "id: 0:2\n") {
		t.Fatalf("after 0:0: %q", w.Body.String())
	}
	if w = doStream(h, http.MethodHead, streamPath(fin.ID.String()), authBearer, ""); w.Code != 200 || w.Body.Len() != 0 ||
		w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("HEAD: %d %q", w.Code, w.Body.String())
	}

	wantError(t, doStream(h, http.MethodGet, streamPath("nope"), authBearer, ""), 400, "invalid-parameter")
	wantError(t, doStream(h, http.MethodGet, streamPath("fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb"), authBearer, ""), 404, "job-not-found")
	wantError(t, doStream(h, http.MethodGet, streamPath(fin.ID.String()), authBearer, "17"), 400, "invalid-parameter")
	if w := doStream(h, http.MethodGet, streamPath(fin.ID.String()), authBad, ""); w.Code != 401 {
		t.Fatalf("bad secret: %d", w.Code)
	}

	// Spec 8.4: repo:read or org:write on the repository of the job; a key
	// without them gets 403 before Last-Event-ID is read.
	o2 := testOptions(e.API, testConfig("strict"))
	o2.LiveLog = o.LiveLog
	o2.Authenticator = fakeAuthn{}
	o2.Authorizer = &fakeAuthz{err: auth.ErrForbidden}
	if w := doStream(New(o2), http.MethodGet, streamPath(fin.ID.String()), "key", "bad"); w.Code != 403 {
		t.Fatalf("denied: %d %s", w.Code, w.Body.String())
	}
}

// TestStreamJobLogCap checks Spec 7.4 and Spec 7.1: a stream above the cap
// of the replica gets 503 too-many-streams with Retry-After: 10 before the
// stream starts; an active job streams until its end.
func TestStreamJobLogCap(t *testing.T) {
	e := newEnv(t)
	run := e.ActiveJob(t, "coderpunch/running")
	o := testOptions(e.API, testConfig("strict"))
	o.LiveLog = livelog.New(livelog.Options{DB: e.API, MaxStreams: 1, KeepAlive: 20 * time.Millisecond})
	h := New(o)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+streamPath(run.ID.String()), nil)
	req.Header.Set("Authorization", authBearer)
	resp, err := srv.Client().Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("first stream: %v %v", resp, err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != ": keep-alive\n" {
		t.Fatalf("keep-alive %q %v", line, err)
	}

	w := doStream(h, http.MethodGet, streamPath(run.ID.String()), authBearer, "")
	if b := wantError(t, w, 503, "too-many-streams"); w.Header().Get("Retry-After") != "10" || b.Message == "" {
		t.Fatalf("cap: %v %+v", w.Header(), b)
	}

	e.storeLines(t, run.ID, `{"msg":"live"}`)
	e.Finish(t, run, 0)
	var got strings.Builder
	for !strings.Contains(got.String(), "event: end\n") {
		line, err := br.ReadString('\n')
		got.WriteString(line)
		if err != nil {
			t.Fatalf("stream %q: %v", got.String(), err)
		}
	}
	if !strings.Contains(got.String(), "id: 0:0\nevent: log\ndata: {\"msg\":\"live\"}\n") {
		t.Fatalf("stream %q", got.String())
	}
}
