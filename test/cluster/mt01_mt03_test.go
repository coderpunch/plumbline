//go:build cluster

package cluster

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

// mt01Delivery is a recorded delivery in the form of the GitHub API
// GET /app/hook/deliveries/{delivery_id}: the event and the payload of the
// request.
type mt01Delivery struct {
	Event   string `json:"event"`
	Request struct {
		Headers map[string]string `json:"headers"`
		Payload json.RawMessage   `json:"payload"`
	} `json:"request"`
}

// TestMT01WebhookAnswerTime replays recorded deliveries to plumbline-webhook
// and reads plumbline_http_request_duration_seconds of the webhook role
// (MT-01, NFR-PERF-001). Target: 202 at p99 below 1 s. Each JSON file of
// H3X_MT01_DELIVERIES is one recorded delivery. The test signs the payload
// with the webhook secret (X-Hub-Signature-256, Spec 4.5) and sends it with a
// new delivery ID, one after the other. Design choice: a new ID makes each
// replay a new inbox row, so the answer time covers the whole path of Spec
// 4.5.1 and not the duplicate case. The inbox worker then processes the
// replays like new deliveries: record only deliveries of the sandbox
// repositories (README.md). Each answer must be 202, and the p99 of the
// histogram over the replay must be below 1 s.
func TestMT01WebhookAnswerTime(t *testing.T) {
	v := need(t, envWebhookURL, envWebhookSecret, envMT01Dir, envPromURL)
	files, err := filepath.Glob(filepath.Join(v[envMT01Dir], "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%s holds no *.json delivery", envMT01Dir)
	}
	start := time.Now()
	var took []float64
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d mt01Delivery
		if err := json.Unmarshal(raw, &d); err != nil || len(d.Request.Payload) == 0 {
			t.Fatalf("%s: not a recorded delivery (request.payload)", filepath.Base(f))
		}
		event := d.Request.Headers["X-GitHub-Event"]
		if event == "" {
			event = d.Event
		}
		var body bytes.Buffer
		if err := json.Compact(&body, d.Request.Payload); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		mac := hmac.New(sha256.New, []byte(v[envWebhookSecret]))
		mac.Write(body.Bytes())
		h := http.Header{
			"Content-Type":        {"application/json"},
			"X-GitHub-Event":      {event},
			"X-GitHub-Delivery":   {"mt01-" + uuid.NewString()},
			"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
		}
		s := time.Now()
		status, out, err := doHTTP(http.MethodPost, v[envWebhookURL], h, body.Bytes())
		took = append(took, time.Since(s).Seconds())
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		if status != http.StatusAccepted {
			t.Errorf("%s (%s): %d %.200s, want 202", filepath.Base(f), event, status, out)
		}
	}
	// Prometheus scrapes each 30 s: wait for the last scrape.
	time.Sleep(time.Minute)
	q := `histogram_quantile(0.99, sum by (le) (increase(plumbline_http_request_duration_seconds_bucket{role="webhook", route="/webhook", method="POST"}[` +
		promRange(start, time.Now()) + `])))`
	p99, ok := promValue(t, v[envPromURL], q)
	if !ok {
		t.Fatalf("no plumbline_http_request_duration_seconds series of the webhook role")
	}
	if p99 >= 1 {
		t.Errorf("p99 of the webhook answer time is %.3f s, want below 1 s (NFR-PERF-001)", p99)
	}
	t.Logf("MT-01 record: %d deliveries, p99 %.3f s (Prometheus), client p99 %.3f s, client max %.3f s",
		len(files), p99, quantile(took, 0.99), quantile(took, 1))
}

// TestMT03PendingToPod measures the time from job.added_at to the Pod
// creationTimestamp with a free slot (MT-03, NFR-PERF-003). Target: p95
// below 5 s. Each sandbox repository runs H3X_MT03_ROUNDS times (default 1),
// one job at a time: the test enqueues a job, waits for its Pod, reads the
// creation time and cancels the job, so that the next job has a free slot.
// No other job may run during the test. The Pod creationTimestamp has whole
// seconds.
func TestMT03PendingToPod(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repos := sandboxRepos(t, 1)
	rounds, err := strconv.Atoi(getenvDefault(envMT03Rounds, "1"))
	if err != nil || rounds < 1 {
		t.Fatalf("%s: want a positive integer", envMT03Rounds)
	}
	var delays []float64
	for r := 0; r < rounds; r++ {
		for _, repo := range repos {
			id := a.enqueue(t, repo)
			a.cancelAtEnd(t, id)
			d := a.waitJob(t, id, 10*time.Minute, "a Pod", func(j jobDetail) bool {
				if j.State == "finished" {
					t.Fatalf("job %s ended (outcome %q) before the test saw its Pod", id, j.outcome())
				}
				return j.PodName != nil
			})
			p := k.pod(t, jobNS, *d.PodName)
			if p == nil {
				t.Fatalf("job %s: Pod %s does not exist", id, *d.PodName)
			}
			delay := p.CreationTimestamp.Sub(d.AddedAt).Seconds()
			delays = append(delays, delay)
			t.Logf("job %s of %s: added %s, Pod created %s: %.1f s", id, repo,
				d.AddedAt.UTC().Format(time.RFC3339Nano), p.CreationTimestamp.UTC().Format(time.RFC3339), delay)
			status, body := a.call(t, http.MethodPost, "/plumbline/v1/jobs/"+id+"/cancel", nil)
			if status != http.StatusAccepted && status != http.StatusOK {
				t.Fatalf("cancel of job %s: %d %.200s", id, status, body)
			}
			a.waitFinished(t, id, 15*time.Minute)
		}
	}
	sort.Float64s(delays)
	p95 := quantile(delays, 0.95)
	if p95 >= 5 {
		t.Errorf("p95 from pending to Pod is %.1f s, want below 5 s (NFR-PERF-003)", p95)
	}
	t.Logf("MT-03 record: %d jobs, p95 %.1f s, max %.1f s", len(delays), p95, quantile(delays, 1))
}
