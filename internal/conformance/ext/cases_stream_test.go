package ext

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/livelog"
)

// streamCases: Spec 7.4 "Live log stream" (M4, contract 1.3.0): a finished
// job gets its stored JSON lines and then end with the EE status; the
// stream continues after Last-Event-ID; an active job streams its lines
// (a line that is not JSON has no event but counts in the id) and the
// server closes it after MaxDuration without an event; 400 for a bad jobId
// or Last-Event-ID, 404 job-not-found, 403 without repo:read or org:write
// on the repository of the job, 503 too-many-streams with Retry-After
// above the cap of the replica.
func (s *suite) streamCases(t *testing.T) {
	c, e := s.creds(), s.e
	stream := func(id uuid.UUID) harness.Request {
		return harness.Request{Op: "streamJobLog", Path: p("jobId", id.String()), Valid: true, Expect: 200}
	}
	end := func(id uuid.UUID) string {
		return "event: end\ndata: {\"jobId\":\"" + id.String() + "\",\"status\":\"success\"}\n\n"
	}
	fin := e.Seed.Finished
	w := s.do(t, s.hs.OK, c.sec, stream(fin))
	want := "id: 0:0\nevent: log\ndata: {\"level\":30,\"msg\":\"Repository started\"}\n\n" +
		"id: 1:0\nevent: log\ndata: {\"level\":30,\"msg\":\"Repository finished\",\"result\":\"done\"}\n\n" + end(fin)
	if w.Body.String() != want {
		t.Errorf("finished job: %q, want %q (Spec 7.4)", w.Body.String(), want)
	}
	if w := s.do(t, s.hs.OK, c.plain, stream(fin)); w.Body.String() != want {
		t.Errorf("finished job, the secret without Bearer: %q", w.Body.String())
	}
	after := stream(fin)
	after.Header = map[string]string{"Last-Event-ID": "0:0"}
	if w := s.do(t, s.hs.OK, c.grbac, after); w.Body.String() != want[len("id: 0:0\nevent: log\ndata: {\"level\":30,\"msg\":\"Repository started\"}\n\n"):] {
		t.Errorf("after 0:0: %q (Spec 7.4: the stream continues after that line)", w.Body.String())
	}

	// An active job: the lines so far, then the close without end.
	short := e.Handler(t, ctenv.Options{Mode: s.mode,
		LiveLog: livelog.New(livelog.Options{DB: e.API, MaxDuration: 300 * time.Millisecond})})
	w = s.do(t, short, c.reader, stream(e.Seed.Running))
	if want := "id: 0:0\nevent: log\ndata: {\"level\":30,\"msg\":\"Repository started\"}\n\n" +
		"id: 0:2\nevent: log\ndata: {\"level\":20,\"msg\":\"debug\"}\n\n"; w.Body.String() != want {
		t.Errorf("active job: %q, want %q (Spec 7.4)", w.Body.String(), want)
	}

	bad := stream(fin)
	bad.Header, bad.Valid, bad.Expect = map[string]string{"Last-Event-ID": "17"}, false, 400
	code(t, s.do(t, s.hs.OK, c.sec, bad), "invalid-parameter")
	code(t, s.do(t, s.hs.OK, c.sec, harness.Request{Op: "streamJobLog", Path: p("jobId", "not-a-uuid"), Expect: 400}),
		"invalid-parameter")
	code(t, s.do(t, s.hs.OK, c.sec, withExpect(stream(uuid.New()), 404, true)), "job-not-found")
	s.do(t, s.hs.OK, c.outsider, withExpect(stream(fin), 403, true))
	// Spec 8.4: system gives no RBAC scope; a named object gets 403.
	s.do(t, s.hs.OK, c.gsys, withExpect(stream(fin), 403, true))
	s.authCases(t, stream(fin), s.hs.Broken)
	s.capCase(t, stream)
}

// capCase: Spec 7.4 and Spec 7.1: with one stream open at the cap of the
// replica, the next stream gets 503 too-many-streams with Retry-After: 10.
func (s *suite) capCase(t *testing.T, stream func(uuid.UUID) harness.Request) {
	e := s.e
	h := e.Handler(t, ctenv.Options{Mode: s.mode,
		LiveLog: livelog.New(livelog.Options{DB: e.API, MaxStreams: 1, KeepAlive: 20 * time.Millisecond})})
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/plumbline/v1/jobs/"+e.Seed.Running.String()+"/log/stream", nil)
	req.Header.Set("Authorization", s.creds().sec.auth)
	resp, err := srv.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("first stream: %v %v", resp, err)
	}
	defer resp.Body.Close()
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	w := s.do(t, h, s.creds().sec, withExpect(stream(e.Seed.Finished), 503, true))
	code(t, w, "too-many-streams")
	if ra := w.Header().Get("Retry-After"); ra != "10" {
		t.Errorf("Retry-After %q, Spec 7.4 says 10", ra)
	}
}
