package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events/sinks/httpsink"
	"github.com/coderpunch/plumbline/internal/roles"
)

// eventsHMACKey is the key of the sink http in the tests (32 bytes or more,
// Spec 9.3); the leak scan of IT-10 looks for it.
const eventsHMACKey = "evhmac-e2e-0123456789abcdefghijklmnopqrstu"

// eventReceiver is the HTTPS receiver of the sink http: it checks the
// signature of each POST with a constant-time compare (Spec 7.9 "HTTP
// sink") and records the events of the accepted POSTs.
type eventReceiver struct {
	srv *httptest.Server

	mu      sync.Mutex
	ids     map[string]int    // delivery count by event ID
	types   map[string]string // type by event ID
	badSigs int
}

func newEventReceiver(t *testing.T) *eventReceiver {
	r := &eventReceiver{ids: map[string]int{}, types: map[string]string{}}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		ts := req.Header.Get(httpsink.HeaderTimestamp)
		want := receiverSignature([]byte(eventsHMACKey), ts, body)
		if !hmac.Equal([]byte(want), []byte(req.Header.Get(httpsink.HeaderSignature))) {
			r.mu.Lock()
			r.badSigs++
			r.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var b struct {
			Events []struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"events"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		for _, e := range b.Events {
			r.ids[e.ID]++
			r.types[e.ID] = e.Type
		}
		r.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// seen returns the IDs that arrived at least once and the count of bad
// signatures.
func (r *eventReceiver) seen() (map[string]int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.ids))
	for k, v := range r.ids {
		out[k] = v
	}
	return out, r.badSigs
}

func (r *eventReceiver) hasType(typ string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.types {
		if t == typ {
			return true
		}
	}
	return false
}

// metricValue returns the value of one series of a metrics text; labels is
// the label part as the exposition writes it (sorted names), "" for none.
func metricValue(text, name, labels string) (float64, bool) {
	series := name
	if labels != "" {
		series += "{" + labels + "}"
	}
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`).FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	return v, err == nil
}

// sinkErrors is the sum of plumbline_events_sink_errors_total of a sink
// over all codes.
func sinkErrors(text, sink string) float64 {
	var sum float64
	for _, m := range regexp.MustCompile(`(?m)^plumbline_events_sink_errors_total\{([^}]*)\} (\S+)$`).FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], `sink="`+sink+`"`) {
			v, _ := strconv.ParseFloat(m[2], 64)
			sum += v
		}
	}
	return sum
}

// eventsFleet is a fleet with the sink http to an eventReceiver.
func eventsFleet(t *testing.T, sinks string, o fleetOptions) (*fleet, *eventReceiver) {
	t.Helper()
	rec := newEventReceiver(t)
	o.YAML += fmt.Sprintf("events:\n  sinks: %s\n  http:\n    url: %s/events\n    batchMaxEvents: 5\n    timeout: 5s\n", sinks, rec.srv.URL)
	f := newFleet(t, o)
	p := filepath.Join(t.TempDir(), "events-hmac")
	if err := os.WriteFile(p, []byte(eventsHMACKey), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE"] = p
	return f, rec
}

// TestIT20EventOutboxAndPublisher is IT-20 (Spec 3.6, Spec 7.9; FR-EVT-001,
// FR-EVT-002, FR-EVT-004, FR-EVT-007): the writers of the queue, the
// finalize, the REST API, App Sync and the ingest write the outbox (the
// event types org.installed, job.queued, job.started, job.finished,
// repo.status_changed, pr.created and queue.changed must arrive); two api
// replicas run the publisher under the lease events with the short lease
// timings of the fleet. The test takes the lease from the holder as a
// crashed replica that does not release it would hold it, and stops the
// holder; the events written in the gap wait in the outbox. After the
// lease time the other replica takes the lease. Each event of the outbox
// arrives at the receiver one or more times (at-least-once, by ID). The
// 7-day bound (Design choice: M5 Q-63; Spec 3.6.3): the retention of the
// controller deletes an event older than 7 days and counts it in
// plumbline_events_dropped_total{stream="typed",sink="http"}; it also
// deletes a log chunk with raw_pending whose last_time is older than 7
// days (not one of 6 days), and does not count it, because the
// configuration has no raw stream (Spec 3.6.2, M5 Q-40, C-16). The cleanup
// of the configuration changes at a take changes only the items that
// existed when the replica started (Spec 7.9 "Configuration changes"): the
// take of the survivor leaves the raw chunks with raw_pending of the test,
// which came after its start, and a replica that starts after them drops
// them at its take with
// {stream="raw",sink="kafka"}. The 7-day skip of the publisher with the
// raw stream on is in IT-21 (TestIT21SinksFleet).
func TestIT20EventOutboxAndPublisher(t *testing.T) {
	t.Parallel()
	f, rec := eventsFleet(t, "[http]", fleetOptions{YAML: apiYAML, Sync: "sync:\n  enqueueOnStartup: disabled\n"})
	seam := func(d *roles.Deps) { d.HTTPClient = rec.srv.Client() }
	ctrl := f.start("controller-0", config.RoleController, nil)
	apis := map[string]*running{
		"api-0": f.start("api-0", config.RoleAPI, seam),
		"api-1": f.start("api-1", config.RoleAPI, seam),
	}
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	f.sim.setJobAPI(apis["api-0"].addr("job-api"))
	f.waitPoolCheck()

	// Writers: App Sync at the start (org.installed), a push (job.queued),
	// the run and the finalize (job.started, job.finished, and
	// repo.status_changed from unknown to activated), the ingest of the
	// report (pr.created of its branch with a pull request), a queue of the
	// REST API (queue.changed).
	id, _ := f.pushJob(hook, repoAppID, repoApp, "it20-a", script{
		Branches: `[{"branchName":"renovate/it20-lodash-4.x","prNo":31,"prTitle":"Update dependency lodash to v4.17.21","result":"done"}]`,
	})
	if h := f.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job: outcome %s", h.Outcome)
	}
	f.waitIngested(id, 60*time.Second)
	if c, b := apiCall(t, apis["api-0"], http.MethodPost, "/system/v1/queues", `{"name":"it20-one"}`, systemAuth); c != http.StatusCreated {
		t.Fatalf("create queue: %d %s", c, b)
	}
	eventually(t, 60*time.Second, "first events delivered", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`) == 0 &&
			rec.hasType("job.queued") && rec.hasType("queue.changed")
	})
	// The holder is the replica name and a suffix of the process
	// (leader.NewHolder).
	lease, _ := f.scalar(`SELECT holder FROM plumbline.leader_lease WHERE name = 'events'`).(string)
	holder, _, _ := strings.Cut(lease, "/")
	survivor := map[string]string{"api-0": "api-1", "api-1": "api-0"}[holder]
	if survivor == "" {
		t.Fatalf("the lease events is held by %q, want api-0 or api-1", lease)
	}
	if v, _ := metricValue(apis[holder].metrics(t), "plumbline_leader", `lease="events"`); v != 1 {
		t.Errorf("%s holds the lease but plumbline_leader{lease=\"events\"} is %v", holder, v)
	}

	// The crash: the lease stays with a holder that no longer renews it
	// (a new epoch fences the old holder at its next write); the holder
	// replica stops.
	f.exec(`UPDATE plumbline.leader_lease SET holder = 'api-crashed', epoch = epoch + 1, expires_at = now() + interval '1 hour'
 WHERE name = 'events'`)
	f.stopRole(apis[holder])

	// The gap: new events wait in the outbox.
	if c, b := apiCall(t, apis[survivor], http.MethodPost, "/system/v1/queues", `{"name":"it20-two"}`, systemAuth); c != http.StatusCreated {
		t.Fatalf("create queue in the gap: %d %s", c, b)
	}
	if c, b := apiCall(t, apis[survivor], http.MethodPatch, "/system/v1/queues/it20-one", `{"locked":false}`, systemAuth); c/100 != 2 {
		t.Fatalf("update queue in the gap: %d %s", c, b)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`); n < 2 {
		t.Fatalf("%d pending events in the gap, want 2 or more", n)
	}
	// The 7-day bound of the typed stream: an event older than 7 days that
	// the sink http never got.
	f.exec(`INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, created_at, pending_sinks)
VALUES ('queue.changed', 1, 'it20-old', '{"data":{"queue":"it20-old","change":"created"}}', now() - interval '8 days', '{http}')`)
	// Raw chunks with raw_pending: the configuration has no raw stream (no
	// sink kafka), so the take of a replica that started after them drops
	// them.
	chunks := f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, id)
	if chunks == 0 {
		t.Fatal("the job has no log chunks")
	}
	f.exec(`UPDATE plumbline.job_log_chunk SET raw_pending = true WHERE job_id = $1`, id)
	// The 7-day bound of the raw stream (Spec 3.6.3, Spec 7.9 "Raw drops"):
	// copies of the chunks with raw_pending, one set 8 days old and one set
	// 6 days old. The job has a debug log, so the chunk TTL is
	// retention.liveLogChunkDays (2 days): the retention of the controller
	// deletes the 8-day set, and keeps the 6-day set, which the publisher
	// never reached.
	f.exec(`INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
SELECT k.job_id, k.attempt, k.seq + o.n, k.data, k.raw_bytes, k.line_count, now() - o.age, now() - o.age, true
  FROM plumbline.job_log_chunk k, (VALUES (1000, interval '8 days'), (2000, interval '6 days')) AS o (n, age)
 WHERE k.job_id = $1`, id)
	f.exec(`INSERT INTO plumbline.task (executor, type, action, reason, priority) VALUES ('controller', 'internal', 'retention', 'test', 10)`)
	f.exec(`SELECT pg_notify('plumbline_tasks', 'controller')`)
	eventually(t, 60*time.Second, "retention drops the old event and the chunks older than 7 days", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE event_key = 'it20-old'`) == 0 &&
			f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1 AND seq >= 1000 AND seq < 2000`, id) == 0
	})
	m := ctrl.metrics(t)
	if v, _ := metricValue(m, "plumbline_events_dropped_total", `sink="http",stream="typed"`); v != 1 {
		t.Errorf("controller: plumbline_events_dropped_total{typed,http} %v, want 1", v)
	}
	// Spec 3.6.2 (M5 Q-40, C-16): the controller counts the deleted chunks
	// with raw_pending only while the raw stream is on.
	if v, _ := metricValue(m, "plumbline_events_dropped_total", `sink="kafka",stream="raw"`); v != 0 {
		t.Errorf("controller: plumbline_events_dropped_total{raw,kafka} %v, want 0: the configuration has no raw stream", v)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1 AND seq >= 2000 AND raw_pending`, id); n != chunks {
		t.Errorf("%d chunks of 6 days with raw_pending are left, want %d: the retention keeps them until 7 days (Spec 3.6.3)", n, chunks)
	}

	// The lease time ends: the survivor takes the lease.
	f.exec(`UPDATE plumbline.leader_lease SET expires_at = now() WHERE name = 'events'`)
	eventually(t, 60*time.Second, survivor+" takes the lease and drains the outbox", func() bool {
		h, _ := f.scalar(`SELECT holder FROM plumbline.leader_lease WHERE name = 'events'`).(string)
		return strings.HasPrefix(h, survivor+"/") && f.count(`SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`) == 0
	})
	m = apis[survivor].metrics(t)
	if v, _ := metricValue(m, "plumbline_leader", `lease="events"`); v != 1 {
		t.Errorf("%s: plumbline_leader{lease=\"events\"} %v, want 1", survivor, v)
	}
	// Spec 7.9 "Configuration changes": the chunks of the job and the 6-day
	// copies came after the start of the survivor; its take leaves them.
	if n := f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`); n != 2*chunks {
		t.Errorf("%s: %d chunks with raw_pending after its take, want %d: the take changes only the items before the start", survivor, n, 2*chunks)
	}
	if v, _ := metricValue(m, "plumbline_events_dropped_total", `sink="kafka",stream="raw"`); v != 0 {
		t.Errorf("%s: plumbline_events_dropped_total{raw,kafka} %v, want 0", survivor, v)
	}

	// At-least-once: every event of the outbox arrived one or more times.
	got, bad := rec.seen()
	if bad != 0 {
		t.Errorf("%d POSTs with a bad signature", bad)
	}
	rows, err := f.admin.Query(t.Context(), `SELECT id, type FROM plumbline.event_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var missing []string
	total := 0
	for rows.Next() {
		var (
			eid int64
			typ string
		)
		if err := rows.Scan(&eid, &typ); err != nil {
			t.Fatal(err)
		}
		total++
		if got[strconv.FormatInt(eid, 10)] == 0 {
			missing = append(missing, fmt.Sprintf("%d (%s)", eid, typ))
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of %d events never arrived: %s", len(missing), total, strings.Join(missing, ", "))
	}
	for _, typ := range []string{"org.installed", "job.queued", "job.started", "job.finished", "repo.status_changed", "pr.created", "queue.changed"} {
		if !rec.hasType(typ) {
			t.Errorf("no event %s arrived", typ)
		}
	}

	// Spec 7.9 "Configuration changes": a replica that starts after the
	// chunks drops them at its take, with the count of the chunks of the
	// job and the 6-day copies. The stop of the survivor releases the lease.
	late := f.start("api-2", config.RoleAPI, seam)
	f.stopRole(apis[survivor])
	eventually(t, 60*time.Second, "api-2 takes the lease and clears raw_pending", func() bool {
		h, _ := f.scalar(`SELECT holder FROM plumbline.leader_lease WHERE name = 'events'`).(string)
		return strings.HasPrefix(h, "api-2/") && f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`) == 0
	})
	// The publisher counts the drops after the commit of the cleanup.
	var dropped float64
	eventually(t, 10*time.Second, "api-2 counts the dropped chunks", func() bool {
		dropped, _ = metricValue(late.metrics(t), "plumbline_events_dropped_total", `sink="kafka",stream="raw"`)
		return dropped > 0
	})
	if dropped != float64(2*chunks) {
		t.Errorf("api-2: plumbline_events_dropped_total{raw,kafka} %v, want %d", dropped, 2*chunks)
	}
}

// receiverSignature is the check of a receiver that follows Spec 7.9 "HTTP
// sink", written without httpsink.Sign (IT-21: the test checks the format,
// not the code against itself): sha256=<hex of HMAC-SHA256(key, timestamp +
// "." + body)>.
func receiverSignature(key []byte, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(timestamp + "." + string(body)))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}
