package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

func decodeChunks(t *testing.T, chunks []storedChunk) string {
	t.Helper()
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	var b strings.Builder
	for _, c := range chunks {
		for _, r := range c.c.Rows {
			raw, err := dec.DecodeAll(r.Data, nil)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(raw)
		}
	}
	return b.String()
}

func stamp(t time.Time, line string) string {
	return t.UTC().Format(time.RFC3339Nano) + " " + line + "\n"
}

// TestLiveCapture is KT-04 at unit level and the controller part of UT-09
// (Spec 5.11.1, ADR-023): a stdout line is in a stored chunk within 1 s,
// and each exact secret value of the job (the job token, the preset token
// and the job API token) is replaced with **redacted** before the store.
func TestLiveCapture(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	w := h.logs.pipe(podName(cl.JobID))
	h.start(cl)
	sec := h.secret(cl.JobID)
	apiToken := strings.TrimSpace(string(sec.Data[jobconfig.KeyJobToken]))
	h.setStatus(cl.JobID, running)

	written := time.Now()
	line := fmt.Sprintf(`{"msg":"token ghs_jobtoken0001 preset ghs_preset0002 api %s"}`, apiToken)
	if _, err := w.Write([]byte(stamp(written, line))); err != nil {
		t.Fatal(err)
	}
	h.eventually("the first chunk", func() bool { return len(h.q.snapshot().chunks) > 0 })
	s := h.q.snapshot()
	if lat := s.chunks[0].at.Sub(written); lat > time.Second {
		t.Fatalf("the line was stored after %s; Spec 5.11.1 wants about 1 s", lat)
	}
	text := decodeChunks(t, s.chunks)
	for _, secret := range []string{"ghs_jobtoken0001", "ghs_preset0002", apiToken} {
		if strings.Contains(text, secret) {
			t.Fatalf("the stored chunk holds a secret: %q", text)
		}
	}
	if strings.Count(text, "**redacted**") != 3 {
		t.Fatalf("stored text %q, want three redactions", text)
	}

	// A second line within the same second waits for the next flush: at
	// most one flush each second (Spec 5.11.1).
	second := time.Now()
	if _, err := w.Write([]byte(stamp(second, "line two"))); err != nil {
		t.Fatal(err)
	}
	h.eventually("the second chunk", func() bool { return len(h.q.snapshot().chunks) > 1 })
	s = h.q.snapshot()
	if gap := s.chunks[1].at.Sub(s.chunks[0].at); gap < 900*time.Millisecond {
		t.Fatalf("two flushes %s apart; at most one each second", gap)
	}
	if lat := s.chunks[1].at.Sub(second); lat > 1100*time.Millisecond {
		t.Fatalf("line two stored after %s", lat)
	}
	if c := s.chunks[1].c; c.Rows[0].Seq != 1 || c.Attempt != 1 || c.JobID != cl.JobID {
		t.Fatalf("second chunk %+v", c)
	}
	_ = w.Close()
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.waitEnd(cl.JobID)
	if v := h.counter("plumbline_log_capture_bytes_total", nil); v == 0 {
		t.Fatal("plumbline_log_capture_bytes_total did not count")
	}
}

// TestCaptureResume (Spec 5.11.1, Spec 5.10.6): after a leader change the
// new leader follows the log with sinceTime and drops the lines that are
// not later than the last stored line; the seq goes on.
func TestCaptureResume(t *testing.T) {
	last := time.Now().Add(-time.Minute).Truncate(time.Second)
	h := newHarness(t, func(o *Options) {
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, error) { return 7, last, nil }
	})
	a := h.addRow("app", model.JobRunning, 1)
	pod := adoptablePod(t, h, a)
	running(pod)
	if _, err := h.kube.CoreV1().Pods(jobpod.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	w := h.logs.pipe(pod.Name)
	h.run()
	go func() {
		_, _ = w.Write([]byte(stamp(last.Add(-time.Second), "old line")))
		_, _ = w.Write([]byte(stamp(last, "last stored line")))
		_, _ = w.Write([]byte(stamp(last.Add(time.Millisecond), "new line")))
	}()
	h.eventually("a chunk", func() bool { return len(h.q.snapshot().chunks) > 0 })
	s := h.q.snapshot()
	if text := decodeChunks(t, s.chunks); text != "new line\n" {
		t.Fatalf("stored %q, want only the new line", text)
	}
	if s.chunks[0].c.Rows[0].Seq != 7 {
		t.Fatalf("seq %d, want 7", s.chunks[0].c.Rows[0].Seq)
	}
	h.logs.mu.Lock()
	since := h.logs.since[0]
	h.logs.mu.Unlock()
	if !since.Equal(last) {
		t.Fatalf("sinceTime %v, want %v", since, last)
	}
}

// TestLongLineCut (Spec 5.11.1): the controller cuts a line longer than
// 1 MiB.
func TestLongLineCut(t *testing.T) {
	r := bytes.NewReader([]byte(strings.Repeat("x", 3<<20) + "\nshort\n"))
	br := bufio.NewReaderSize(r, 64<<10)
	l, truncated, err := readLine(br, 1<<20)
	if err != nil || len(l) != 1<<20 || !truncated {
		t.Fatalf("first line %d bytes, truncated %v, %v", len(l), truncated, err)
	}
	if l, truncated, _ := readLine(br, 1<<20); string(l) != "short" || truncated {
		t.Fatalf("second line %q, truncated %v", l, truncated)
	}
}

// TestRevokeBackoff (Spec 5.5.3): a network error or a 5xx answer makes the
// controller try again with a back-off until it passes; each failed try
// counts result="error" (alert PlumblineTokenRevokeFailed). A 4xx answer is
// final; a token that expires first counts result="expired".
func TestRevokeBackoff(t *testing.T) {
	t.Run("retry until done", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.revokeErrs = []error{retryableErr{true}, retryableErr{true}}
		h.c.revoke(context.Background(), platform.Repository{FullName: "coderpunch/app"}, "j",
			platform.JobToken{Value: "ghs_x", ExpiresAt: time.Now().Add(time.Hour)})
		h.eventually("the revoke passes", func() bool { return len(h.iss.revokedTokens()) == 3 })
		h.eventually("ok counted", func() bool {
			return h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "ok"}) == 1
		})
		if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}); v != 2 {
			t.Fatalf("revoke error = %v, want 2", v)
		}
	})
	t.Run("4xx is final", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.revokeErrs = []error{retryableErr{false}}
		h.c.revoke(context.Background(), platform.Repository{}, "j", platform.JobToken{Value: "ghs_x"})
		time.Sleep(100 * time.Millisecond)
		if n := len(h.iss.revokedTokens()); n != 1 {
			t.Fatalf("%d tries, want 1", n)
		}
	})
	t.Run("expired", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.revokeErrs = []error{retryableErr{true}, retryableErr{true}, retryableErr{true}, retryableErr{true}}
		h.c.revoke(context.Background(), platform.Repository{}, "j",
			platform.JobToken{Value: "ghs_x", ExpiresAt: time.Now().Add(50 * time.Millisecond)})
		h.eventually("expired counted", func() bool {
			return h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "expired"}) == 1
		})
	})
	t.Run("backoff doubles to the maximum", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.revokeErrs = []error{retryableErr{true}, retryableErr{true}, retryableErr{true}, retryableErr{true}}
		start := time.Now()
		h.c.revoke(context.Background(), platform.Repository{}, "j", platform.JobToken{Value: "ghs_x", ExpiresAt: time.Now().Add(time.Hour)})
		h.eventually("five tries", func() bool { return len(h.iss.revokedTokens()) == 5 })
		// Waits 10, 20, 40, 40 ms (first 10 ms, maximum 40 ms).
		if d := time.Since(start); d < 110*time.Millisecond {
			t.Fatalf("five tries after %s; the back-off is too short", d)
		}
	})
}

// adoptablePod builds the Pod of an active row as an old leader made it.
func adoptablePod(t *testing.T, h *harness, a queue.ActiveJob) *corev1.Pod {
	t.Helper()
	p, err := jobpod.BuildJobPod(jobpod.JobPod{
		JobID: a.JobID.String(), Tenant: a.TenantID, Pool: a.Pool, Repository: a.RepoFullName, Attempt: a.Attempt,
		Epoch: 0, Egress: "public443", Class: "m", Size: h.cfg.Limits.Classes["m"], Image: testImage,
		TimeoutMinutes: 30, TerminationGrace: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.UID = types.UID("uid-" + a.JobID.String()[:8])
	return p
}

// TestLongLineRedaction (Spec 5.11.1, Spec 11.3.2 rule 10, KT-04 and UT-09
// at unit level): a secret that crosses the read limit of a line longer than
// 1 MiB is not stored in part. The cases: a secret across the 1 MiB mark,
// and a secret further on that an earlier long secret (whose replacement is
// shorter) moves below the mark.
func TestLongLineRedaction(t *testing.T) {
	const mib = logstore.DefaultLineBytes
	secret := strings.Repeat("0123456789abcdef", 144) // 2304 bytes, like a service-account JSON
	long := strings.Repeat("Q", 4000)
	cases := []struct {
		name    string
		secrets []string
		body    string
	}{
		{"secret across the read limit", []string{secret},
			strings.Repeat("x", mib-2000) + secret + strings.Repeat("y", mib)},
		{"an earlier long secret shifts the text", []string{secret, long},
			long + strings.Repeat("x", mib-4000+3000) + secret + strings.Repeat("y", mib)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.run()
			cl := h.claim("app", 1)
			w := h.logs.pipe(podName(cl.JobID))
			h.start(cl)
			js := h.c.tracked(cl.JobID)
			js.mu.Lock()
			for _, s := range c.secrets {
				js.secrets = append(js.secrets, []byte(s))
			}
			js.mu.Unlock()
			h.setStatus(cl.JobID, running)
			go func() {
				_, _ = w.Write([]byte(stamp(time.Now(), c.body) + stamp(time.Now(), "after")))
			}()
			h.eventually("the stored lines", func() bool {
				return strings.Contains(decodeChunks(t, h.q.snapshot().chunks), "after\n")
			})
			text := decodeChunks(t, h.q.snapshot().chunks)
			if strings.Contains(text, "0123456789abcdef") {
				t.Fatal("the stored line holds a part of the secret")
			}
			first, _, _ := strings.Cut(text, "\n")
			if len(first) > mib || len(first) < mib-len(long) {
				t.Fatalf("stored line of %d bytes; want the cut at 1 MiB", len(first))
			}
			if len(c.secrets) > 1 && !strings.HasPrefix(first, logstore.Redacted) {
				t.Fatal("the long secret is not redacted")
			}
			_ = w.Close()
		})
	}
}
