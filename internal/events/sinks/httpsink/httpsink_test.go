package httpsink

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
)

const testKey = "0123456789abcdef0123456789abcdef"

type received struct {
	delivery, timestamp, signature string
	body                           []byte
}

type receiver struct {
	mu       sync.Mutex
	reqs     []received
	statuses []int // the answer of each request in order; then 204
	header   http.Header
	delay    time.Duration
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.reqs = append(r.reqs, received{req.Header.Get(HeaderDelivery), req.Header.Get(HeaderTimestamp), req.Header.Get(HeaderSignature), b})
	status := http.StatusNoContent
	if n := len(r.reqs) - 1; n < len(r.statuses) {
		status = r.statuses[n]
	}
	for k, v := range r.header {
		w.Header()[k] = v
	}
	delay := r.delay
	r.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if status >= 300 && status < 400 {
		w.Header().Set("Location", "/elsewhere")
	}
	w.WriteHeader(status)
}

func (r *receiver) all() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.reqs...)
}

func typed(n int) []events.TypedEvent {
	out := make([]events.TypedEvent, n)
	for i := range out {
		out[i] = events.TypedEvent{ID: strconv.Itoa(i + 1), Type: events.TypeQueueChanged, SchemaVersion: 1,
			Time: time.Unix(1764325304, 0), Data: json.RawMessage(`{"queue":"q","action":"created","target":null}`), Key: "q"}
	}
	return out
}

func newSink(t *testing.T, srv *httptest.Server, mod func(*Options)) *Sink {
	t.Helper()
	o := Options{URL: srv.URL + "/plumbline-events", Secret: config.NewSecret(testKey), Client: srv.Client(), Timeout: 2 * time.Second}
	if mod != nil {
		mod(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// receiverSignature is the check of a receiver that follows Spec 7.9 "HTTP
// sink": sha256=<hex of HMAC-SHA256(key, timestamp + "." + body)>. It is
// written here without Sign, so that a change of the format in Sign fails
// the tests (M5 review httpsink-signature-test).
func receiverSignature(key, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(timestamp + "." + string(body)))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// UT-15 (Spec 7.9 "HTTP sink"): a known answer of the signature, worked
// out outside the code:
//
//	printf '%s' '1764325304.{"events":[]}' | openssl dgst -sha256 -hmac key
func TestSignKnownAnswer(t *testing.T) {
	const want = "sha256=e009f9404fe07d32a5fd484a6eade528926457b0c50ec6934e80d626b5a2f395"
	if got := Sign([]byte("key"), "1764325304", []byte(`{"events":[]}`)); got != want {
		t.Errorf("Sign = %q, want %q", got, want)
	}
	if got := receiverSignature("key", "1764325304", []byte(`{"events":[]}`)); got != want {
		t.Errorf("the receiver check of the test = %q, want %q", got, want)
	}
}

// UT-15 / IT-21 sink level (Spec 7.9 "HTTP sink"): the body is
// {"events":[...]}, the signature is sha256=<hex of HMAC-SHA256(key,
// timestamp + "." + body)>, and the receiver can check it.
func TestSignature(t *testing.T) {
	rcv := &receiver{}
	srv := httptest.NewTLSServer(rcv)
	defer srv.Close()
	s := newSink(t, srv, func(o *Options) { o.Now = func() time.Time { return time.Unix(1764325304, 0) } })
	if err := s.PublishTyped(context.Background(), typed(2)); err != nil {
		t.Fatal(err)
	}
	reqs := rcv.all()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if r.timestamp != "1764325304" {
		t.Errorf("timestamp %q", r.timestamp)
	}
	if want := receiverSignature(testKey, r.timestamp, r.body); r.signature != want || len(want) != len("sha256=")+64 {
		t.Errorf("signature %q, want %q", r.signature, want)
	}
	var body struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil || len(body.Events) != 2 || body.Events[0]["id"] != "1" || body.Events[0]["time"] != "2025-11-28T10:21:44.000Z" {
		t.Errorf("body %s (%v)", r.body, err)
	}
	if len(r.delivery) != 36 {
		t.Errorf("delivery %q", r.delivery)
	}
}

// Spec 7.9 "HTTP sink details": one POST has at most batchMaxEvents events,
// and each POST has its own delivery UUID.
func TestBatchSplit(t *testing.T) {
	rcv := &receiver{}
	srv := httptest.NewTLSServer(rcv)
	defer srv.Close()
	s := newSink(t, srv, func(o *Options) { o.BatchMaxEvents = 2 })
	if err := s.PublishTyped(context.Background(), typed(5)); err != nil {
		t.Fatal(err)
	}
	reqs := rcv.all()
	if len(reqs) != 3 {
		t.Fatalf("%d POSTs, want 3", len(reqs))
	}
	seen := map[string]bool{}
	for i, want := range []int{2, 2, 1} {
		var body struct{ Events []json.RawMessage }
		_ = json.Unmarshal(reqs[i].body, &body)
		if len(body.Events) != want {
			t.Errorf("POST %d has %d events, want %d", i, len(body.Events), want)
		}
		seen[reqs[i].delivery] = true
	}
	if len(seen) != 3 {
		t.Errorf("delivery UUIDs %v, want 3 different", seen)
	}
}

// IT-21 sink level, Spec 7.9 "HTTP sink": 503 and 429 are retried with the
// rule of the prototype; the delivery UUID stays for the retries of one
// POST, and the timestamp and the signature are computed for each attempt.
func TestRetryKeepsDelivery(t *testing.T) {
	rcv := &receiver{statuses: []int{503, 429, 200}, header: http.Header{"Retry-After": {"0"}}}
	srv := httptest.NewTLSServer(rcv)
	defer srv.Close()
	clock := int64(1764325304)
	var mu sync.Mutex
	s := newSink(t, srv, func(o *Options) {
		o.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); clock++; return time.Unix(clock, 0) }
	})
	if err := s.PublishTyped(context.Background(), typed(1)); err != nil {
		t.Fatal(err)
	}
	reqs := rcv.all()
	if len(reqs) != 3 {
		t.Fatalf("%d attempts, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.delivery != reqs[0].delivery {
			t.Errorf("attempt %d has a new delivery UUID", i)
		}
		if r.signature != receiverSignature(testKey, r.timestamp, r.body) {
			t.Errorf("attempt %d: bad signature", i)
		}
	}
	if reqs[0].timestamp == reqs[1].timestamp {
		t.Error("the timestamp is not computed again for the retry")
	}
	// A new Publish call (after the backoff of the publisher) has a new UUID.
	if err := s.PublishTyped(context.Background(), typed(1)); err != nil {
		t.Fatal(err)
	}
	if got := rcv.all(); got[3].delivery == reqs[0].delivery {
		t.Error("a new call keeps the old delivery UUID")
	}
}

// Spec 7.9 and Spec 10.4.7: the codes of the failed POSTs; a redirect is
// not followed.
func TestCodes(t *testing.T) {
	cases := []struct {
		statuses []int
		want     string
		attempts int
	}{
		{[]int{503, 503, 503}, "503", 3},
		{[]int{500, 500, 500}, "500", 3},
		{[]int{502, 502, 502}, "502", 3},
		{[]int{504, 504, 504}, "504", 3},
		{[]int{429, 429, 429}, "429", 3},
		{[]int{501}, "5xx", 1},
		{[]int{400}, "4xx", 1},
		{[]int{401}, "4xx", 1},
		{[]int{302}, "3xx", 1},
		{[]int{307}, "3xx", 1},
		// An answer with a status outside 200 to 599 is the code network
		// (M5 Q-55; M5 review m5s4 http-sink-code-other).
		{[]int{600}, "network", 1},
		{[]int{999}, "network", 1},
	}
	for _, c := range cases {
		t.Run(c.want+"-"+strconv.Itoa(c.statuses[0]), func(t *testing.T) {
			rcv := &receiver{statuses: c.statuses, header: http.Header{"Retry-After": {"0"}}}
			srv := httptest.NewTLSServer(rcv)
			defer srv.Close()
			err := newSink(t, srv, nil).PublishTyped(context.Background(), typed(1))
			if events.ErrorCode(err) != c.want {
				t.Fatalf("error %v, want code %s", err, c.want)
			}
			if n := len(rcv.all()); n != c.attempts {
				t.Errorf("%d attempts, want %d", n, c.attempts)
			}
		})
	}
}

// Spec 10.4.7 (M5 Q-55; M5 review m5s4 http-sink-code-other): the code of
// each status that is not 2xx is in the set of the http sink; a status
// outside 200 to 599 (an answer that is not HTTP as the sink expects it) is
// the code network, as an answer whose status Go cannot read.
func TestStatusCodeSet(t *testing.T) {
	set := []string{"429", "500", "502", "503", "504", "3xx", "4xx", "5xx", "network", "timeout"}
	var outside []string
	for status := range 1000 {
		if status >= 200 && status <= 299 {
			continue
		}
		if c := StatusCode(status); !slices.Contains(set, c) {
			outside = append(outside, fmt.Sprintf("%d: %s", status, c))
		}
	}
	if len(outside) > 0 {
		t.Errorf("%d statuses have a code outside the set of the http sink %v, first %v", len(outside), set, outside[:min(3, len(outside))])
	}
	for _, status := range []int{0, 99, 100, 101, 199, 600, 999} {
		if c := StatusCode(status); c != events.CodeNetwork {
			t.Errorf("StatusCode(%d) = %q, want network", status, c)
		}
	}
}

// Spec 10.4.7 (M5 Q-55; M5 review m5s4 http-sink-code-other): a batch that
// the sink cannot encode (data that is not JSON; event_outbox.data is
// jsonb, so only a caller can give one) fails with the code network of the
// set, and no request goes out.
func TestEncodeErrorCode(t *testing.T) {
	rcv := &receiver{}
	srv := httptest.NewTLSServer(rcv)
	defer srv.Close()
	evs := typed(2)
	evs[1].Data = json.RawMessage(`{"queue":`)
	err := newSink(t, srv, nil).PublishTyped(context.Background(), evs)
	var se *events.SinkError
	if !errors.As(err, &se) || se.Code != events.CodeNetwork {
		t.Fatalf("error %v, want a SinkError with the code network", err)
	}
	if n := len(rcv.all()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

// Spec 7.9 "HTTP sink details": events.http.timeout applies to each
// attempt (code timeout); a refused connection is the code network.
func TestTimeoutAndNetwork(t *testing.T) {
	rcv := &receiver{delay: 300 * time.Millisecond}
	srv := httptest.NewTLSServer(rcv)
	defer srv.Close()
	s := newSink(t, srv, func(o *Options) { o.Timeout = 50 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.PublishTyped(ctx, typed(1)); events.ErrorCode(err) != events.CodeTimeout {
		t.Errorf("timeout: %v", err)
	}
	url := srv.URL
	client := srv.Client()
	srv.Close()
	s2, err := New(Options{URL: url, Secret: config.NewSecret(testKey), Client: client})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel2()
	if err := s2.PublishTyped(ctx2, typed(1)); events.ErrorCode(err) != events.CodeNetwork {
		t.Errorf("network: %v", err)
	}
}

// Spec 7.9 "Run rules of the publisher", Call bound: "For the http sink it
// is 3 × events.http.timeout + 2 × 60 s + 10 s, so that the 3 attempts of
// the retry rule fit" (3 attempts; a Retry-After of up to 60 s replaces the
// wait; events.http.timeout applies to each attempt). The value is exact:
// the rule is never cut by the deadline of the publisher, also with a long
// events.http.timeout, and the deadline is not longer than the spec states
// (M5 review m5s3 httpsink-bound-test).
func TestPublishBound(t *testing.T) {
	for _, c := range []struct {
		timeout time.Duration // events.http.timeout; 0 gives the initial 10 s
		want    time.Duration
	}{
		{0, 3*10*time.Second + 2*60*time.Second + 10*time.Second},
		{10 * time.Second, 3*10*time.Second + 2*60*time.Second + 10*time.Second},
		{60 * time.Second, 3*60*time.Second + 2*60*time.Second + 10*time.Second},
		{5 * time.Minute, 3*5*time.Minute + 2*60*time.Second + 10*time.Second},
	} {
		s, err := New(Options{URL: "https://sink.example/x", Secret: config.NewSecret(testKey), Timeout: c.timeout})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.PublishBound(); got != c.want {
			t.Errorf("timeout %v: PublishBound %v, want %v (3 × timeout + 2 × 60 s + 10 s)", c.timeout, got, c.want)
		}
	}
}

// Spec 7.9 "HTTP sink": with the deadline of PublishBound, a receiver that
// hangs past events.http.timeout on two attempts gets the third attempt,
// and the batch is accepted.
func TestPublishBoundFitsThreeAttempts(t *testing.T) {
	var mu sync.Mutex
	n := 0
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		hang := n <= 2
		mu.Unlock()
		if hang {
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer close(release) // before the server closes
	s := newSink(t, srv, func(o *Options) { o.Timeout = 100 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), s.PublishBound())
	defer cancel()
	if err := s.PublishTyped(ctx, typed(1)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 3 {
		t.Errorf("%d attempts, want 3", n)
	}
}

// Spec 7.9 "HTTP sink": https:// only, http:// with PLUMBLINE_DEV_MODE; the
// key is required; the sink takes no raw lines.
func TestNew(t *testing.T) {
	key := config.NewSecret(testKey)
	if _, err := New(Options{URL: "http://sink.example/x", Secret: key}); err == nil {
		t.Error("http:// without dev mode accepted")
	}
	if _, err := New(Options{URL: "http://sink.example/x", Secret: key, DevMode: true}); err != nil {
		t.Errorf("dev mode: %v", err)
	}
	if _, err := New(Options{URL: "https://sink.example/x"}); err == nil {
		t.Error("no key accepted")
	}
	s, err := New(Options{URL: "https://sink.example/x", Secret: key})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.PublishRaw(context.Background(), nil), events.ErrStreamOff) || s.Name() != events.SinkHTTP {
		t.Error("raw lines or name")
	}
	if s.Close(context.Background()) != nil {
		t.Error("close")
	}
}
