package livelog

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// storeLines writes one chunk of the lines as plumbline_controller, as the
// capture does (Spec 5.11.1).
func storeLines(t *testing.T, env *logstoretest.Env, job uuid.UUID, attempt, seq int, lines ...string) {
	t.Helper()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: job, Attempt: attempt, NextSeq: seq})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, l := range lines {
		w.WriteLine(now, []byte(l))
	}
	c, _ := w.Flush()
	for _, r := range c.Rows {
		if _, err := env.Controller.Exec(context.Background(), `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, job, attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStreamDB checks the stream of Spec 7.4 on the tables of Spec 3.2 as
// plumbline_api: keep-alives before the first chunk, new chunks while the
// stream is open, the chunks of a retry with the next seq (Spec 5.11.1,
// M4 Q-43), end with the EE status after the finalize, the resume in the
// middle of a chunk, the same events from two replicas, and a job that the
// retention removed.
func TestStreamDB(t *testing.T) {
	env := logstoretest.New(t)
	job := env.ActiveJob(t, "coderpunch/live")
	o := testOptions()
	o.KeepAlive = 50 * time.Millisecond
	o.DB = env.API
	srv := server(t, New(o))

	resp := get(t, srv, job.ID, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	readUntil(t, br, ": keep-alive\n\n")

	storeLines(t, env, job.ID, 1, 0, `{"msg":"one"}`, "plain text", `{"msg":"two"}`)
	got := readUntil(t, br, "id: 0:2\n")
	if !strings.Contains(got, "id: 0:0\nevent: log\ndata: {\"msg\":\"one\"}\n\n") || strings.Contains(got, "plain text") {
		t.Fatalf("first chunk: %q", got)
	}
	// The retry (case A keeps the job ID): attempt 2 goes on with seq 1.
	storeLines(t, env, job.ID, 2, 1, `{"msg":"retry"}`)
	readUntil(t, br, "id: 1:0\n")

	env.Finish(t, job, 0)
	end := readUntil(t, br, "event: end\n")
	line, _ := br.ReadString('\n')
	if want := fmt.Sprintf("data: {\"jobId\":%q,\"status\":\"success\"}\n", job.ID); line != want {
		t.Fatalf("end %q%q, want %q", end, line, want)
	}

	// The finished job from the line after 0:0, on two replicas: the same
	// bytes.
	a := readAll(t, get(t, srv, job.ID, "0:0"))
	o2 := o
	srv2 := server(t, New(o2))
	b := readAll(t, get(t, srv2, job.ID, "0:0"))
	want := "id: 0:2\nevent: log\ndata: {\"msg\":\"two\"}\n\n" +
		"id: 1:0\nevent: log\ndata: {\"msg\":\"retry\"}\n\n" +
		fmt.Sprintf("event: end\ndata: {\"jobId\":%q,\"status\":\"success\"}\n\n", job.ID)
	if a != want || b != want {
		t.Fatalf("replica one %q\nreplica two %q\nwant %q", a, b, want)
	}

	// The retention removed the job: no end (a reconnect gets 404 from the
	// handler).
	env.Exec(t, `DELETE FROM plumbline.job_history WHERE id = $1`, job.ID)
	env.Exec(t, `DELETE FROM plumbline.job_log_chunk WHERE job_id = $1`, job.ID)
	if body := readAll(t, get(t, srv, job.ID, "")); body != "" {
		t.Fatalf("removed job: %q", body)
	}
}

// TestStreamDBBeyondSeqRange checks Spec 7.4 ("An id after the stored
// chunks is valid: the stream waits for these lines") on the tables of Spec
// 3.2: a Last-Event-ID beyond the integer range of job_log_chunk.seq (Spec
// 3.2.9) gives a stream that waits with keep-alives, not a read fault and
// a close.
func TestStreamDBBeyondSeqRange(t *testing.T) {
	env := logstoretest.New(t)
	job := env.ActiveJob(t, "coderpunch/live")
	storeLines(t, env, job.ID, 1, 0, `{"msg":"one"}`)
	var logBuf syncBuffer
	o := testOptions()
	o.KeepAlive = 30 * time.Millisecond
	o.Log = slog.New(slog.NewTextHandler(&logBuf, nil))
	o.DB = env.API
	srv := server(t, New(o))
	resp := get(t, srv, job.ID, "3000000000:0")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	readUntil(t, br, ": keep-alive\n\n")
	got := readUntil(t, br, ": keep-alive\n\n")
	if strings.Contains(got, "event:") || logBuf.String() != "" {
		t.Fatalf("stream %q, log %q", got, logBuf.String())
	}
}
