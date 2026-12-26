package publisher

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/events/kafkacfg"
	"github.com/coderpunch/plumbline/internal/events/kafkatest"
	"github.com/coderpunch/plumbline/internal/events/sinks/httpsink"
	"github.com/coderpunch/plumbline/internal/events/sinks/kafkasink"
	"github.com/coderpunch/plumbline/internal/leader"
)

// hookServer is the HTTPS endpoint of the sink http: it checks the
// signature of each request (constant-time compare) and answers 503, then
// 429, then 2xx (IT-21: an outage of the receiver).
type hookServer struct {
	srv    *httptest.Server
	secret []byte
	mu     sync.Mutex
	plan   []int // the status of each request in turn; then 204
	reqs   []hookRequest
}

type hookRequest struct {
	delivery, timestamp string
	signed              bool
	status              int
	body                []byte
}

func newHookServer(t *testing.T, secret string, plan ...int) *hookServer {
	h := &hookServer{secret: []byte(secret), plan: plan}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ts := r.Header.Get(httpsink.HeaderTimestamp)
		want := receiverSignature(h.secret, ts, body)
		got := r.Header.Get(httpsink.HeaderSignature)
		req := hookRequest{delivery: r.Header.Get(httpsink.HeaderDelivery), timestamp: ts, body: body,
			signed: hmac.Equal([]byte(want), []byte(got)) && r.Method == http.MethodPost && r.Header.Get("Content-Type") == "application/json"}
		h.mu.Lock()
		req.status = http.StatusNoContent
		if !req.signed {
			req.status = http.StatusUnauthorized
		} else if len(h.plan) > 0 {
			req.status, h.plan = h.plan[0], h.plan[1:]
		}
		h.reqs = append(h.reqs, req)
		h.mu.Unlock()
		w.WriteHeader(req.status)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hookServer) requests() []hookRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reqs)
}

func header(r *kgo.Record, k string) (string, bool) {
	for _, h := range r.Headers {
		if h.Key == k {
			return string(h.Value), true
		}
	}
	return "", false
}

func kafkaSink(t *testing.T, b *kafkatest.Broker, topic string, publish time.Duration) *kafkasink.Sink {
	t.Helper()
	s := newKafkaSink(t, b, topic, publish, nil)
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// newKafkaSink builds the sink with the real wiring (kafkacfg.Build, then
// kafkasink.New) and the extra keys of producerGlobalConfig; the caller
// closes it.
func newKafkaSink(t *testing.T, b *kafkatest.Broker, topic string, publish time.Duration, extra map[string]string) *kafkasink.Sink {
	t.Helper()
	s, _ := newKafkaSinkClient(t, b, topic, publish, extra)
	return s
}

// newKafkaSinkClient is newKafkaSink that also returns the client of the
// sink.
func newKafkaSinkClient(t *testing.T, b *kafkatest.Broker, topic string, publish time.Duration, extra map[string]string) (*kafkasink.Sink, *kgo.Client) {
	t.Helper()
	global := map[string]string{"bootstrap.servers": b.Addr}
	for k, v := range extra {
		global[k] = v
	}
	cfg := config.EventsKafka{Topic: topic, ProducerGlobalConfig: global,
		PartitionKeyCandidates: []string{" no_such_key, repository"}}
	opts, err := kafkacfg.Build(cfg, config.KafkaSecrets{}, kafkacfg.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	s, err := kafkasink.New(kafkasink.Options{Producer: cl, KeyCandidates: cfg.PartitionKeyCandidates, PublishTimeout: publish})
	if err != nil {
		t.Fatal(err)
	}
	return s, cl
}

// IT-21 (Spec 13.2; Spec 7.9 "Streams", "Kafka sink", "HTTP sink", "Raw
// key"; FR-EVT-003, FR-EVT-004, FR-EVT-005), at the sink level: the whole
// publisher on the database with the sink kafka against the pinned local
// broker and the sink http against a TLS test server.
//   - typed: one record per row on the configured topic, key event_key,
//     value the envelope, the headers of 7.9;
//   - raw: only the lines with level >= 30 of the stored chunk, the field org
//     replaced by the organization of the job, the key from
//     partitionKeyCandidates (the EE example " no_such_key, repository"),
//     null without a candidate;
//   - http: the HMAC of each attempt checks out; 503 and 429 are retried with
//     the same Plumbline-Delivery and the events arrive.
func TestIT21Sinks(t *testing.T) {
	b := kafkatest.Start(t)
	const topic = "plumbline-events-it21"
	b.CreateTopic(t, topic)
	hook := newHookServer(t, "it21-hmac-key", http.StatusServiceUnavailable, http.StatusTooManyRequests)

	e := newPG(t)
	ctx := context.Background()
	if err := leader.NewStore(e.pool).Release(ctx, e.fence); err != nil {
		t.Fatal(err)
	}
	e.outbox(t, 3, "kafka", "http")
	lines := `{"level":20,"msg":"debug","repository":"acme/one"}` + "\n" +
		`{"level":30,"msg":"info","org":"spoof","repository":"acme/one"}` + "\n" +
		`{"level":50,"msg":"error"}` + "\n"
	e.chunk(t, e.jobLive, 0, zframe(t, lines), time.Minute)

	hs, err := httpsink.New(httpsink.Options{URL: hook.srv.URL, Secret: config.NewSecret("it21-hmac-key"),
		BatchMaxEvents: 2, Timeout: 5 * time.Second, Client: hook.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ks := kafkaSink(t, b, topic, 30*time.Second)
	ev := config.Events{Sinks: []string{"kafka", "http"}, Typed: true, RawStream: true,
		HTTP: config.EventsHTTP{BatchMaxEvents: 2}}
	p, err := New(Options{Store: e.store, Lease: leader.NewStore(e.pool), Holder: "api-0/0123456789abcdef",
		Timings: leader.Timings{TTL: 5 * time.Second, RenewEvery: time.Second, TakeEvery: 100 * time.Millisecond, LockTimeout: time.Second},
		Sinks:   []events.Sink{ks, hs}, Events: ev, Metrics: newMetrics(t, []string{"kafka", "http"}, true), Idle: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Run(runCtx) }()
	defer func() { cancel(); <-done }()

	recs := b.Consume(t, topic, 5, 60*time.Second)
	if len(recs) != 5 {
		t.Fatalf("%d records on the topic, want 3 typed and 2 raw", len(recs))
	}
	var typed, raw []*kgo.Record
	for _, r := range recs {
		if r.Topic != topic {
			t.Errorf("record on topic %s", r.Topic)
		}
		switch s, _ := header(r, kafkasink.HeaderStream); s {
		case events.StreamTyped:
			typed = append(typed, r)
		case events.StreamRaw:
			raw = append(raw, r)
		default:
			t.Errorf("record without the stream header: %v", r.Headers)
		}
	}
	for _, r := range typed {
		var env map[string]any
		if err := json.Unmarshal(r.Value, &env); err != nil {
			t.Fatal(err)
		}
		if string(r.Key) != "acme/one" || env["type"] != events.TypeJobQueued || env["org"] != "acme" || env["jobId"] != e.jobLive.String() {
			t.Errorf("typed record key %q value %s", r.Key, r.Value)
		}
		for k, want := range map[string]string{kafkasink.HeaderEventType: events.TypeJobQueued, kafkasink.HeaderJobID: e.jobLive.String(),
			kafkasink.HeaderOrg: "acme", kafkasink.HeaderRepository: "acme/one"} {
			if got, _ := header(r, k); got != want {
				t.Errorf("typed header %s = %q, want %q", k, got, want)
			}
		}
	}
	if len(raw) != 2 {
		t.Fatalf("%d raw records, want the 2 lines with level >= 30", len(raw))
	}
	var info, errLine map[string]any
	_ = json.Unmarshal(raw[0].Value, &info)
	_ = json.Unmarshal(raw[1].Value, &errLine)
	if info["msg"] != "info" || info["org"] != "acme" || string(raw[0].Key) != "acme/one" {
		t.Errorf("raw line %s key %q", raw[0].Value, raw[0].Key)
	}
	if strings.Count(string(raw[0].Value), `"org"`) != 1 {
		t.Errorf("the org field is not replaced in place: %s", raw[0].Value)
	}
	if errLine["msg"] != "error" || errLine["org"] != "acme" || raw[1].Key != nil {
		t.Errorf("raw line %s key %q (want null)", raw[1].Value, raw[1].Key)
	}
	if _, ok := header(raw[0], kafkasink.HeaderEventType); ok {
		t.Error("a raw record has plumbline-event-type")
	}
	// Spec 7.9 "Kafka sink" headers and "Streams" (a record header also
	// carries the organization): the organization and the repository of
	// the job on each raw record (M5 review kafka-raw-headers-untested).
	for i, r := range raw {
		for k, want := range map[string]string{kafkasink.HeaderJobID: e.jobLive.String(),
			kafkasink.HeaderOrg: "acme", kafkasink.HeaderRepository: "acme/one"} {
			if got, _ := header(r, k); got != want {
				t.Errorf("raw record %d: header %s = %q, want %q", i, k, got, want)
			}
		}
	}

	// http: 3 events in POSTs of 2; the first POST gets 503, 429, 204.
	deadline := time.Now().Add(60 * time.Second)
	for {
		delivered := 0
		for _, r := range hook.requests() {
			if r.status < 300 {
				var body struct {
					Events []json.RawMessage `json:"events"`
				}
				if err := json.Unmarshal(r.body, &body); err != nil {
					t.Fatalf("body %s: %v", r.body, err)
				}
				delivered += len(body.Events)
			}
		}
		if delivered >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	reqs := hook.requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests, want 3 attempts of the first POST and 1 of the second", len(reqs))
	}
	if reqs[0].status != 503 || reqs[1].status != 429 || reqs[2].status != 204 || reqs[3].status != 204 {
		t.Errorf("statuses %d %d %d %d", reqs[0].status, reqs[1].status, reqs[2].status, reqs[3].status)
	}
	for i, r := range reqs {
		if !r.signed {
			t.Errorf("request %d: the signature does not check out", i)
		}
	}
	if reqs[0].delivery == "" || reqs[1].delivery != reqs[0].delivery || reqs[2].delivery != reqs[0].delivery || reqs[3].delivery == reqs[0].delivery {
		t.Errorf("deliveries %q %q %q %q", reqs[0].delivery, reqs[1].delivery, reqs[2].delivery, reqs[3].delivery)
	}
	open := 1
	for time.Now().Before(deadline) {
		_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`).Scan(&open)
		if open == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if open != 0 {
		t.Errorf("%d rows still pending", open)
	}
}

// IT-21, Spec 7.9 "Poison items" (only a record that the broker refuses
// is skipped), U-25, M5 review kafka-poison-batch: on a topic whose
// max.message.bytes is below the size of a batch of the client, the broker
// refuses whole batches; the publisher still delivers each valid event, and
// only the event that the broker refuses alone is dropped and counted.
func TestIT21PoisonBatch(t *testing.T) {
	b := kafkatest.Start(t)
	const topic = "plumbline-small-messages"
	b.CreateTopic(t, topic, "max.message.bytes=4000")

	e := newPG(t)
	ctx := context.Background()
	if err := leader.NewStore(e.pool).Release(ctx, e.fence); err != nil {
		t.Fatal(err)
	}
	const valid = 20
	e.outbox(t, valid+1, events.SinkKafka)
	// About 700 bytes for each valid event (20 of them exceed 4000 bytes in
	// one batch, each fits alone); the last row does not fit alone.
	e.exec(t, `UPDATE plumbline.event_outbox SET payload = jsonb_set(payload, '{data,pad}', to_jsonb(repeat('x', 600)))`)
	var big int64
	if err := e.admin.QueryRow(ctx, `UPDATE plumbline.event_outbox SET payload = jsonb_set(payload, '{data,pad}', to_jsonb(repeat('y', 5000)))
WHERE id = (SELECT max(id) FROM plumbline.event_outbox) RETURNING id`).Scan(&big); err != nil {
		t.Fatal(err)
	}

	ks := kafkaSink(t, b, topic, 30*time.Second)
	m := newMetrics(t, []string{events.SinkKafka}, false)
	p, err := New(Options{Store: e.store, Lease: leader.NewStore(e.pool), Holder: "api-0/0123456789abcdef",
		Timings: leader.Timings{TTL: 5 * time.Second, RenewEvery: time.Second, TakeEvery: 100 * time.Millisecond, LockTimeout: time.Second},
		Sinks:   []events.Sink{ks}, Events: config.Events{Sinks: []string{events.SinkKafka}, Typed: true}, Metrics: m, Idle: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Run(runCtx) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(60 * time.Second)
	open := 1
	for time.Now().Before(deadline) {
		_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`).Scan(&open)
		if open == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if open != 0 {
		t.Fatalf("%d rows still pending", open)
	}
	ids := map[string]bool{}
	for _, r := range b.Consume(t, topic, valid, 30*time.Second) {
		var env struct{ ID string }
		if err := json.Unmarshal(r.Value, &env); err != nil {
			t.Fatal(err)
		}
		ids[env.ID] = true
	}
	var want []string
	_ = e.admin.QueryRow(ctx, `SELECT array_agg(id::text ORDER BY id) FROM plumbline.event_outbox WHERE id <> $1`, big).Scan(&want)
	for _, id := range want {
		if !ids[id] {
			t.Errorf("the valid event %s is not on the topic", id)
		}
	}
	if len(want) != valid || ids[strconv.FormatInt(big, 10)] {
		t.Errorf("valid rows %d, the oversized event on the topic %v", len(want), ids[strconv.FormatInt(big, 10)])
	}
	var lastErr *string
	_ = e.admin.QueryRow(ctx, `SELECT last_error FROM plumbline.event_outbox WHERE id = $1`, big).Scan(&lastErr)
	if lastErr == nil || *lastErr != "message_too_large" {
		t.Errorf("last_error of the oversized row %v, want message_too_large", lastErr)
	}
	for _, c := range []struct {
		vec    *prometheus.CounterVec
		labels []string
		want   float64
	}{
		{m.EventsDropped, []string{events.StreamTyped, events.SinkKafka}, 1},
		{m.EventsSinkErrors, []string{events.SinkKafka, "message_too_large"}, 1},
		{m.EventsPublished, []string{events.StreamTyped, events.SinkKafka}, valid},
	} {
		if v := testutil.ToFloat64(c.vec.WithLabelValues(c.labels...)); v != c.want {
			t.Errorf("%v = %v, want %v", c.labels, v, c.want)
		}
	}
}

// IT-21, Spec 7.9 "Kafka sink": Plumbline does not create topics; a
// record for an absent topic fails (the publisher keeps it), and the broker
// still has no such topic afterwards, though it would create one on a
// client request (auto.create.topics.enable keeps its default).
func TestIT21AbsentTopic(t *testing.T) {
	b := kafkatest.Start(t)
	const topic = "plumbline-absent"
	s := kafkaSink(t, b, topic, 3*time.Second)
	err := s.PublishTyped(context.Background(), []events.TypedEvent{{ID: "1", Type: events.TypeJobQueued, SchemaVersion: 1,
		Time: time.Now(), Key: "acme/one", Data: json.RawMessage(`{}`)}})
	var se *events.SinkError
	if err == nil || !errors.As(err, &se) {
		t.Fatalf("publish to an absent topic: %v", err)
	}
	t.Logf("code %s", events.ErrorCode(err))
	if b.TopicExists(t, topic) {
		t.Error("the sink created the topic")
	}
}

// IT-21 "an outage", Spec 7.9 "Failure records": with the broker down a
// call fails with the code network or timeout; after the broker comes back
// the same sink delivers.
func TestIT21BrokerOutage(t *testing.T) {
	b := kafkatest.Start(t)
	const topic = "plumbline-outage"
	b.CreateTopic(t, topic)
	s := kafkaSink(t, b, topic, 5*time.Second)
	ev := func(id string) []events.TypedEvent {
		return []events.TypedEvent{{ID: id, Type: events.TypeJobQueued, SchemaVersion: 1, Time: time.Now(),
			Key: "acme/one", Data: json.RawMessage(`{}`)}}
	}
	ctx := context.Background()
	if err := s.PublishTyped(ctx, ev("1")); err != nil {
		t.Fatal(err)
	}
	b.Stop(t)
	err := s.PublishTyped(ctx, ev("2"))
	if code := events.ErrorCode(err); err == nil || (code != events.CodeNetwork && code != events.CodeTimeout) {
		t.Fatalf("publish with the broker down: %v (code %q)", err, code)
	}
	b.Resume(t)
	deadline := time.Now().Add(60 * time.Second)
	for {
		err = s.PublishTyped(ctx, ev("3"))
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Fatalf("publish after the broker came back: %v", err)
	}
	var ids []string
	for _, r := range b.Consume(t, topic, 2, 30*time.Second) {
		var env struct{ ID string }
		_ = json.Unmarshal(r.Value, &env)
		ids = append(ids, env.ID)
	}
	if !slices.Contains(ids, "1") || !slices.Contains(ids, "3") {
		t.Errorf("ids on the topic %v", ids)
	}
}

// IT-21 "an outage" with enable.idempotence true (Spec 7.9 "Defaults":
// each publish call keeps a context deadline, so the publisher backs off; a
// broker fault does not stop the API), M5 review kafka-idempotent-ctx: with
// the broker frozen after a request went out, the call ends at its bound
// with the code timeout, and a publisher that stops returns from Run (its
// loops end and the sinks are closed), so the lease is released at a
// graceful stop. The client ends the records of the call with it too, so
// each new send of a batch does not add records to the client (Spec 10.2.3;
// M5 review m5s4 raw-batch-oom).
func TestIT21IdempotentHungBroker(t *testing.T) {
	b := kafkatest.Start(t)
	const topic = "plumbline-hung"
	b.CreateTopic(t, topic)
	idem := map[string]string{"enable.idempotence": "true"}
	s, cl := newKafkaSinkClient(t, b, topic, 5*time.Second, idem)
	defer func() { _ = s.Close(context.Background()) }()
	ev := func(id string) []events.TypedEvent {
		return []events.TypedEvent{{ID: id, Type: events.TypeJobQueued, SchemaVersion: 1, Time: time.Now(),
			Key: "acme/one", Data: json.RawMessage(`{}`)}}
	}
	if err := s.PublishTyped(context.Background(), ev("1")); err != nil {
		t.Fatal(err)
	}
	// A second sink for the publisher, connected before the broker hangs.
	ps := newKafkaSink(t, b, topic, 5*time.Second, idem)
	if err := ps.PublishTyped(context.Background(), ev("2")); err != nil {
		t.Fatal(err)
	}
	b.Pause(t)
	start := time.Now()
	err := s.PublishTyped(context.Background(), ev("3"))
	if code := events.ErrorCode(err); code != events.CodeTimeout {
		t.Errorf("publish with the broker hung: %v (code %q), want timeout", err, code)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("the call took %v with a bound of 5s", d)
	}
	for deadline := time.Now().Add(5 * time.Second); cl.BufferedProduceRecords() > 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("the client keeps %d records 5 s after the end of the call", cl.BufferedProduceRecords())
			break
		}
	}

	st := newStore()
	st.addRows(1, events.SinkKafka)
	p, err := New(Options{Store: st, Lease: &fakeLease{}, Holder: "api-0/0123456789abcdef", Timings: timings(),
		Sinks: []events.Sink{ps}, Events: config.Events{Sinks: []string{events.SinkKafka}, Typed: true},
		Idle: 10 * time.Millisecond, BackoffMin: 10 * time.Millisecond, BackoffMax: 50 * time.Millisecond, CloseTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	time.Sleep(7 * time.Second) // at least one call ends at its bound; the next one is under way
	st.mu.Lock()
	fails := len(st.fails)
	st.mu.Unlock()
	if fails == 0 {
		t.Error("no failure record after a call to the hung broker")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after the stop with the broker hung (the sinks are not closed, the lease is kept)")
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
