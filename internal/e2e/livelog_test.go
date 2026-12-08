package e2e

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/queue"
)

// sseReader reads the events of one live log stream (Spec 7.4).
type sseReader struct {
	t    *testing.T
	resp *http.Response
	br   *bufio.Reader
}

// openStream opens GET /plumbline/v1/jobs/{jobId}/log/stream on srv with the
// server API secret and the header Last-Event-ID when it is not empty.
func openStream(t *testing.T, srv *httptest.Server, jobID, lastEventID string) *sseReader {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/plumbline/v1/jobs/"+jobID+"/log/stream", nil)
	req.Header.Set("Authorization", systemAuth)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
		_ = resp.Body.Close()
		t.Fatalf("stream: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return &sseReader{t: t, resp: resp, br: bufio.NewReader(resp.Body)}
}

// event reads the next event without the keep-alive comments: its id, its
// name and its data. eof is true when the stream ended first.
func (s *sseReader) event() (id, name, data string, eof bool) {
	s.t.Helper()
	for {
		line, err := s.br.ReadString('\n')
		if err == io.EOF && line == "" {
			return id, name, data, true
		}
		if err != nil {
			s.t.Fatalf("stream read: %v", err)
		}
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == "":
			if name != "" {
				return id, name, data, false
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}
}

// LL-11 pg part (M4 plan G9 item 4; Spec 7.4 "Live log stream", Spec 3.2.9,
// Spec 3.3.6; the browser part runs on kind): two plumbline-api replicas on
// one database, each with its own livelog.Streamer.
//   - A stream on replica A gets the lines of a chunk that the controller
//     stores with queue.StoreChunk, with the ids seq:line;
//   - the client connects again to replica B with Last-Event-ID and gets
//     only the later lines, also of a later chunk, then end with the status
//     after the finalize;
//   - a stream without an event closes after the MaxDuration of the
//     Streamer (4 minutes in production, 3 s in the test) without end.
func TestLL11LiveLogTwoReplicas(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"gateway"}})
	srvA := httptest.NewServer(e.h)
	t.Cleanup(srvA.Close)
	e.build() // replica B: a second BuildAPI with its own Streamer
	srvB := httptest.NewServer(e.h)
	t.Cleanup(srvB.Close)

	// The controller holds the lease; its chunk writes are fenced (Spec 3.4.3).
	e.db.Exec(t, `UPDATE plumbline.leader_lease SET holder = 'controller-0/ll11', epoch = 7, acquired_at = now(),
renewed_at = now(), expires_at = now() + interval '1 hour' WHERE name = 'controller'`)
	q := queue.New(e.db.Controller, leader.PoolFencer{Pool: e.db.Controller})
	fence := leader.Fence{Lease: leader.LeaseController, Holder: "controller-0/ll11", Epoch: 7}
	job := e.db.ActiveJob(t, repoApp)
	cw, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: job.ID, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	store := func(lines ...string) {
		t.Helper()
		for _, l := range lines {
			cw.WriteLine(time.Now(), []byte(l))
		}
		c, ok := cw.Flush()
		if !ok {
			t.Fatal("no chunk")
		}
		if err := q.StoreChunk(context.Background(), fence, c); err != nil {
			t.Fatal(err)
		}
	}

	a := openStream(t, srvA, job.ID.String(), "")
	store(`{"msg":"one"}`, `{"msg":"two"}`)
	for _, want := range []string{"0:0 " + `{"msg":"one"}`, "0:1 " + `{"msg":"two"}`} {
		id, name, data, eof := a.event()
		if eof || name != "log" || id+" "+data != want {
			t.Fatalf("replica A: %q %q %q eof %v, want log %q", id, name, data, eof, want)
		}
	}
	_ = a.resp.Body.Close()

	store(`{"msg":"three"}`)
	b := openStream(t, srvB, job.ID.String(), "0:1")
	id, name, data, eof := b.event()
	if eof || name != "log" || id != "1:0" || data != `{"msg":"three"}` {
		t.Fatalf("replica B after 0:1: %q %q %q eof %v, want log 1:0 three", id, name, data, eof)
	}
	e.db.Finish(t, job, 0)
	id, name, data, eof = b.event()
	if eof || name != "end" || id != "" || !strings.Contains(data, `"jobId":"`+job.ID.String()+`"`) ||
		!strings.Contains(data, `"status":"success"`) {
		t.Fatalf("replica B after the finalize: %q %q %q eof %v, want end", id, name, data, eof)
	}
	if _, _, _, eof := b.event(); !eof {
		t.Error("the stream did not close after end")
	}

	// The close after MaxDuration without an event (Spec 7.4).
	idle := e.db.ActiveJob(t, "coderpunch/lib")
	start := time.Now()
	s := openStream(t, srvB, idle.ID.String(), "")
	if id, name, _, eof := s.event(); !eof {
		t.Fatalf("idle stream: event %q %q, want a close without an event", id, name)
	}
	if d := time.Since(start); d < 2500*time.Millisecond || d > 15*time.Second {
		t.Errorf("idle stream closed after %v, want the MaxDuration of 3 s", d)
	}
}
