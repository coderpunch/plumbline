package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/events/kafkatest"
	"github.com/coderpunch/plumbline/internal/events/sinks/kafkasink"
)

func recordHeader(r *kgo.Record, k string) string {
	for _, h := range r.Headers {
		if h.Key == k {
			return string(h.Value)
		}
	}
	return ""
}

// TestIT21SinksFleet is the fleet part of IT-21 (Spec 7.9 "Streams",
// "Kafka sink"; FR-EVT-003, FR-EVT-004, FR-EVT-005); the sink-level cases
// (keys, headers, HMAC, absent topic, outage of each sink) are in
// internal/events/publisher (TestIT21Sinks, TestIT21AbsentTopic,
// TestIT21BrokerOutage). Here the roles run with the sink kafka against the
// pinned local broker:
//   - the controller stores the log chunks of a job with raw_pending; the
//     publisher of plumbline-api sends only the lines with level 30 or
//     higher, with the field org of the organization and the key of
//     partitionKeyCandidates, to the configured topic;
//   - the typed events of the run arrive on the same topic;
//   - while the broker is stopped, a new event stays in the outbox and the
//     api counts plumbline_events_sink_errors_total{sink="kafka"}; a job
//     pushed during the outage runs and ends with success while the broker
//     is still down (FR-EVT-004: a sink outage never stops or delays a
//     job), its typed events stay pending and its log chunks keep
//     raw_pending; after the broker starts again the events and the raw
//     lines of that job arrive;
//   - the 7-day bound of the raw stream (M5 Q-63): chunks with raw_pending
//     older than 7 days are skipped without a send and counted in
//     plumbline_events_dropped_total{stream="raw",sink="kafka"} of the api.
func TestIT21SinksFleet(t *testing.T) {
	t.Parallel()
	b := kafkatest.Start(t)
	const topic = "plumbline-it21"
	b.CreateTopic(t, topic)
	f := newFleet(t, fleetOptions{YAML: apiYAML + fmt.Sprintf(`events:
  sinks: [kafka]
  kafka:
    producerGlobalConfig:
      metadata.broker.list: %s
    topic: %s
    partitionKeyCandidates: ["repository"]
`, b.Addr, topic)})
	_, api, hook := f.startAll()
	f.waitPoolCheck()

	lines := []string{
		`{"level":30,"msg":"it21 info line","repository":"coderpunch/app","org":"spoofed"}`,
		`{"level":20,"msg":"it21 debug line"}`,
		`it21 plain text line`,
		`{"level":40,"msg":"it21 warn line","repository":"coderpunch/app"}`,
	}
	id, _ := f.pushJob(hook, repoAppID, repoApp, "it21-a", script{Stdout: lines})
	if h := f.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job: outcome %s", h.Outcome)
	}
	eventually(t, 90*time.Second, "raw chunks and typed events published", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, id) > 0 &&
			f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`) == 0 &&
			f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`) == 0
	})
	typed := f.count(`SELECT count(*) FROM plumbline.event_outbox`)
	recs := b.Consume(t, topic, typed+2, 60*time.Second)
	var raw []*kgo.Record
	types := map[string]bool{}
	for _, r := range recs {
		switch recordHeader(r, kafkasink.HeaderStream) {
		case "raw":
			// The simulator adds its own lines (Repository started and
			// finished); the test counts the lines of its script.
			if recordHeader(r, kafkasink.HeaderJobID) == id && strings.Contains(string(r.Value), "it21 ") {
				raw = append(raw, r)
			}
		case "typed":
			var env struct{ Type string }
			_ = json.Unmarshal(r.Value, &env)
			types[env.Type] = true
		}
	}
	if len(raw) != 2 {
		var vals []string
		for _, r := range raw {
			vals = append(vals, string(r.Value))
		}
		t.Fatalf("raw records of the job: %d %v, want the info and the warn line", len(raw), vals)
	}
	for _, r := range raw {
		var line map[string]any
		if err := json.Unmarshal(r.Value, &line); err != nil {
			t.Fatalf("raw record is not JSON: %s", r.Value)
		}
		if line["org"] != org {
			t.Errorf("raw record org %v, want %s: %s", line["org"], org, r.Value)
		}
		if string(r.Key) != repoApp {
			t.Errorf("raw record key %q, want %s (partitionKeyCandidates)", r.Key, repoApp)
		}
		if r.Topic != topic {
			t.Errorf("raw record on topic %s", r.Topic)
		}
	}
	for _, typ := range []string{"job.queued", "job.started", "job.finished"} {
		if !types[typ] {
			t.Errorf("no typed record %s on the topic (got %v)", typ, types)
		}
	}

	// The outage of the broker.
	b.Stop(t)
	if c, body := apiCall(t, api, http.MethodPost, "/system/v1/queues", `{"name":"it21-outage"}`, systemAuth); c != http.StatusCreated {
		t.Fatalf("create queue: %d %s", c, body)
	}
	eventually(t, 90*time.Second, "sink errors counted while the broker is down", func() bool {
		return sinkErrors(api.metrics(t), "kafka") > 0
	})
	if n := f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`); n == 0 {
		t.Fatal("the event of the outage is not pending")
	}
	// A job during the outage (FR-EVT-004; M5 plan G9 item 4): it is
	// queued, runs and is finalized while the broker is still down.
	// pushJob finds the job by its repository, so this job is of another
	// repository than the first one.
	outageLines := []string{
		`{"level":30,"msg":"it21 outage info line"}`,
		`{"level":20,"msg":"it21 outage debug line"}`,
		`{"level":50,"msg":"it21 outage error line"}`,
	}
	outageID, _ := f.pushJob(hook, repoLibID, repoLib, "it21-b", script{Stdout: outageLines})
	if h := f.historyOf(outageID, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job during the outage: outcome %s, want success (FR-EVT-004)", h.Outcome)
	}
	for _, typ := range []string{"job.queued", "job.started", "job.finished"} {
		if n := f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE type = $1 AND payload->>'jobId' = $2 AND pending_sinks <> '{}'`, typ, outageID); n != 1 {
			t.Errorf("job during the outage: %d pending %s events, want 1", n, typ)
		}
	}
	eventually(t, 60*time.Second, "the log chunks of the job during the outage are stored", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, outageID) > 0
	})
	if n := f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1 AND NOT raw_pending`, outageID); n != 0 {
		t.Errorf("job during the outage: %d log chunks without raw_pending while the broker is down", n)
	}
	b.Resume(t)
	eventually(t, 120*time.Second, "outbox and raw stream drained after the broker came back", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`) == 0 &&
			f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`) == 0
	})

	// The 7-day bound of the raw stream (Spec 7.9 "Raw drops"; Design
	// choice: M5 Q-63): copies of the chunks of the first job with
	// raw_pending and a last_time 8 days back. The publisher skips them
	// without a send and counts them in
	// plumbline_events_dropped_total{stream="raw",sink="kafka"}.
	droppedRaw := func() float64 {
		v, _ := metricValue(api.metrics(t), "plumbline_events_dropped_total", `sink="kafka",stream="raw"`)
		return v
	}
	dropped0 := droppedRaw()
	aged := f.count(`WITH c AS (
    INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
    SELECT job_id, attempt, seq + 1000, data, raw_bytes, line_count, now() - interval '8 days', now() - interval '8 days', true
      FROM plumbline.job_log_chunk WHERE job_id = $1
    RETURNING 1)
SELECT count(*) FROM c`, id)
	if aged == 0 {
		t.Fatal("no aged chunk was written")
	}
	eventually(t, 60*time.Second, "the publisher skips the aged chunks", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`) == 0
	})
	if d := droppedRaw() - dropped0; d != float64(aged) {
		t.Errorf("api: plumbline_events_dropped_total{raw,kafka} grew by %v, want %d (the aged chunks)", d, aged)
	}
	// Every record is on the broker now: read the whole topic.
	found := false
	outageTypes := map[string]bool{}
	var outageRaw []string
	firstRaw := 0
	for _, r := range b.Consume(t, topic, int(^uint(0)>>1), 20*time.Second) {
		switch recordHeader(r, kafkasink.HeaderStream) {
		case "typed":
			if strings.Contains(string(r.Value), "it21-outage") {
				found = true
			}
			var env struct{ Type, JobID string }
			_ = json.Unmarshal(r.Value, &env)
			if env.JobID == outageID {
				outageTypes[env.Type] = true
			}
		case "raw":
			switch job := recordHeader(r, kafkasink.HeaderJobID); {
			case job == outageID && strings.Contains(string(r.Value), "it21 outage"):
				outageRaw = append(outageRaw, string(r.Value))
			case job == id && strings.Contains(string(r.Value), "it21 "):
				firstRaw++
			}
		}
	}
	if firstRaw != 2 {
		t.Errorf("raw records of the first job: %d, want 2: the aged copies of its chunks must not be sent (Spec 7.9 \"Raw drops\")", firstRaw)
	}
	if !found {
		t.Error("the event of the outage did not arrive after the broker came back")
	}
	for _, typ := range []string{"job.queued", "job.started", "job.finished"} {
		if !outageTypes[typ] {
			t.Errorf("the %s event of the job during the outage did not arrive after the broker came back (got %v)", typ, outageTypes)
		}
	}
	if len(outageRaw) != 2 || !strings.Contains(strings.Join(outageRaw, "\n"), "it21 outage info line") ||
		!strings.Contains(strings.Join(outageRaw, "\n"), "it21 outage error line") {
		t.Errorf("raw records of the job during the outage: %d %v, want the info and the error line", len(outageRaw), outageRaw)
	}
}
