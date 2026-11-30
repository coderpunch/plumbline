package lifecycle

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// TestStopRevokes (Spec 5.5.3: "On a network error or a 5xx answer, retry
// with a back-off from 5 s to 60 s until expires_at"; "Revoke before the
// delete of the Pod and the Secret. Adoption reads the token from the
// Secret."; Spec 10.10.7): a revoke in back-off lives only in this process,
// because its Secret is gone. At the process stop, StopRevokes makes one
// last immediate try of each revoke in back-off, then ends the retries and
// waits for them. A revoke that is still open is logged at Error level with
// job_id and expires_at, never with the token, and no retry goes on.
func TestStopRevokes(t *testing.T) {
	expires := time.Now().Add(40 * time.Minute).UTC().Truncate(time.Second)
	cases := []struct {
		name string
		// errs are the answers of the revokes: the first try, the last try.
		errs []error
		// hang makes the last try wait until the context of StopRevokes ends.
		hang      bool
		ok, error float64
		abandoned bool
	}{
		{name: "the last try passes", errs: []error{retryableErr{true}}, ok: 1, error: 1},
		{name: "the last try fails", errs: []error{retryableErr{true}, retryableErr{true}}, error: 2, abandoned: true},
		{name: "the last try hangs past the stop grace", errs: []error{retryableErr{true}}, hang: true, error: 1, abandoned: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf syncBuffer
			h := newHarness(t, func(o *Options) {
				o.Log = slog.New(slog.NewJSONHandler(&buf, nil))
				o.Timings.RevokeFirstBackoff = time.Hour // the revoke waits in its back-off
				o.Timings.RevokeMaxBackoff = time.Hour
			})
			h.iss.revokeErrs = tc.errs
			if tc.hang {
				h.iss.hangTry = 2
			}
			tries := make(chan struct{}, 10)
			h.iss.onRevoke = func(string) { tries <- struct{}{} }
			const jobID = "0b6f4c1e-1111-4222-8333-944455556666"
			tok := platform.JobToken{Value: "ghs_backofftoken", ExpiresAt: expires}
			h.c.revoke(context.Background(), platform.Repository{FullName: "coderpunch/app", Organization: "coderpunch"}, jobID, tok)
			<-tries // the first try failed; the revoke waits in its back-off

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			done := make(chan struct{})
			go func() {
				h.c.StopRevokes(ctx)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("StopRevokes did not return: a revoke goroutine still runs")
			}
			if len(tries) != 1 {
				t.Fatalf("%d tries after the first, want 1 last try", len(tries))
			}
			// No retry goes on after StopRevokes returned.
			time.Sleep(50 * time.Millisecond)
			if len(tries) != 1 {
				t.Fatalf("a revoke tried again after StopRevokes returned")
			}
			for res, want := range map[string]float64{"ok": tc.ok, "error": tc.error, "expired": 0} {
				if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": res}); v != want {
					t.Errorf("revoke %s = %v, want %v", res, v, want)
				}
			}
			var abandoned bool
			for _, l := range buf.lines() {
				if strings.Contains(string(l), "ghs_backofftoken") {
					t.Fatalf("a log line holds the token: %s", l)
				}
				var m map[string]any
				if err := json.Unmarshal(l, &m); err != nil {
					t.Fatalf("line %q: %v", l, err)
				}
				if !strings.Contains(m["msg"].(string), "abandoned at process stop") {
					continue
				}
				abandoned = true
				if m["level"] != "ERROR" || m["job_id"] != jobID || m["expires_at"] != expires.Format(time.RFC3339) {
					t.Errorf("abandon line %s: want level ERROR, job_id %s, expires_at %s", l, jobID, expires.Format(time.RFC3339))
				}
			}
			if abandoned != tc.abandoned {
				t.Fatalf("abandon line logged %v, want %v; log:\n%s", abandoned, tc.abandoned, buf.lines())
			}
		})
	}
}

// TestRevokeAfterStop (Spec 5.5.3, Spec 10.10.7): a first try that fails
// after StopRevokes starts no background retry; the revoke is logged as
// abandoned at once.
func TestRevokeAfterStop(t *testing.T) {
	var buf syncBuffer
	h := newHarness(t, func(o *Options) { o.Log = slog.New(slog.NewJSONHandler(&buf, nil)) })
	h.c.StopRevokes(context.Background())
	h.iss.revokeErrs = []error{retryableErr{true}, nil}
	h.c.revoke(context.Background(), platform.Repository{FullName: "coderpunch/app"}, "job-1",
		platform.JobToken{Value: "ghs_late", ExpiresAt: time.Now().Add(time.Hour)})
	time.Sleep(100 * time.Millisecond) // the test back-off is 10 ms
	if got := len(h.iss.revokedTokens()); got != 1 {
		t.Fatalf("%d revoke tries, want 1 (no retry after the stop)", got)
	}
	if !strings.Contains(string(joinLines(buf.lines())), "abandoned at process stop") {
		t.Fatal("the open revoke is not logged as abandoned")
	}
}

func joinLines(ls [][]byte) []byte {
	var b []byte
	for _, l := range ls {
		b = append(append(b, l...), '\n')
	}
	return b
}

// TestRevokeCountsAfterLeaseLoss (Spec 10.4.5, D-13): a revoke in back-off
// goes on after the term ends, and its tries still count in
// plumbline_token_operations_total. The replica exports the counter also
// without the lease, so PlumblineTokenRevokeFailed and the revoke result
// stay visible (Spec 10.5.2).
func TestRevokeCountsAfterLeaseLoss(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	lost := make(chan struct{})
	tries := make(chan struct{}, 10)
	h.iss.revokeErrs = []error{retryableErr{true}, retryableErr{true}, nil}
	var n atomic.Int32
	h.iss.onRevoke = func(string) {
		if n.Add(1) > 1 {
			<-lost // every retry runs after the lease loss
		}
		tries <- struct{}{}
	}
	h.c.revoke(context.Background(), platform.Repository{FullName: "coderpunch/app", Organization: "coderpunch"},
		"job-lease-loss", platform.JobToken{Value: "ghs_leaseloss", ExpiresAt: time.Now().Add(time.Hour)})
	<-tries // the first try failed in the term

	h.stop()
	h.m.LoseLease()
	close(lost)
	h.eventually("the revoke passes after the lease loss", func() bool {
		return h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "ok"}) == 1
	})
	if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}); v != 2 {
		t.Errorf("revoke error = %v, want 2 (one try in the term, one after the lease loss)", v)
	}
	h.c.StopRevokes(context.Background())
}
