package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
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
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, int64, error) { return 7, last, 0, nil }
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

// TestCaptureResumeRetried (Spec 5.11.1: "The controller follows pods/log
// of the container renovate ... from the Pod start" and stores each chunk
// within about 1 s; the chunks are the fallback log of Spec 5.11.2). A read
// of the stored chunks that fails once at the container start is tried
// again: the capture still stores the lines, and the failure counts in
// plumbline_log_capture_errors_total{kind="store"}.
func TestCaptureResumeRetried(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, func(o *Options) {
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, int64, error) {
			if calls.Add(1) == 1 {
				return 0, time.Time{}, 0, errBoom
			}
			return 0, time.Time{}, 0, nil
		}
	})
	h.run()
	cl := h.claim("app", 1)
	w := h.logs.pipe(podName(cl.JobID))
	h.start(cl)
	h.setStatus(cl.JobID, running)
	go func() { _, _ = w.Write([]byte(stamp(time.Now(), "a line after the database blip"))) }()
	h.eventually("a chunk after the failed read", func() bool { return len(h.q.snapshot().chunks) > 0 })
	if text := decodeChunks(t, h.q.snapshot().chunks); text != "a line after the database blip\n" {
		t.Fatalf("stored %q", text)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("Resume calls = %d, want 2", n)
	}
	if v := h.counter("plumbline_log_capture_errors_total", map[string]string{"kind": "store"}); v != 1 {
		t.Fatalf("plumbline_log_capture_errors_total{kind=store} = %v, want 1", v)
	}
}

// TestLongLineCut (Spec 5.11.1): the controller cuts a line longer than
// 1 MiB.
func TestLongLineCut(t *testing.T) {
	r := bytes.NewReader([]byte(strings.Repeat("x", 3<<20) + "\nshort\n"))
	br := bufio.NewReaderSize(r, 64<<10)
	room := func() error { return nil }
	l, truncated, err := readLine(br, 1<<20, room)
	if err != nil || len(l) != 1<<20 || !truncated {
		t.Fatalf("first line %d bytes, truncated %v, %v", len(l), truncated, err)
	}
	if cap(l) != 1<<20 {
		t.Errorf("the line has a buffer of %d bytes, want the bytes of its room", cap(l))
	}
	if l, truncated, _ := readLine(br, 1<<20, room); string(l) != "short" || truncated {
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

// TestCaptureStreamCutInLine (Spec 5.11.1: "Before it stores a chunk, it
// replaces the exact bytes of the secrets that it knows with **redacted**"
// and "the new leader follows the log again with sinceTime. It drops the
// lines whose timestamp is not later than the last stored line"; Spec
// 11.3.2 rule 10): a pods/log stream that breaks in the middle of a line
// cuts a secret, so the exact replace cannot match the part that came. The
// part is not stored and does not move sinceTime: after the reconnect the
// full line comes again and is stored once, redacted. At the end of the
// log, a last line without its end is stored only without the bytes where a
// part of a secret can be, unless the stream ended normally (io.EOF).
func TestCaptureStreamCutInLine(t *testing.T) {
	const secretLine = `{"msg":"token ghs_jobtoken0001 end"}`
	cutLine := secretLine[:strings.Index(secretLine, "ghs_jobtoken0001")+8] // `... ghs_jobt`
	t0 := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	cases := []struct {
		name string
		// do writes the log of the job; w is the first stream.
		do func(h *harness, id uuid.UUID, w *io.PipeWriter)
		// want is the stored text; it never holds a part of the token.
		want string
	}{
		{"reconnect after a cut in a line", func(h *harness, id uuid.UUID, w *io.PipeWriter) {
			_, _ = w.Write([]byte(stamp(t0, "before") + strings.TrimSuffix(stamp(t0.Add(time.Second), cutLine), "\n")))
			h.eventually("the line before the cut", func() bool {
				return strings.Contains(decodeChunks(h.t, h.q.snapshot().chunks), "before\n")
			})
			w2 := h.logs.pipe(podName(id)) // the stream of the reconnect
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
			_, _ = w2.Write([]byte(stamp(t0.Add(time.Second), secretLine) + stamp(t0.Add(2*time.Second), "after")))
			h.eventually("the line after the reconnect", func() bool {
				return strings.Contains(decodeChunks(h.t, h.q.snapshot().chunks), "after\n")
			})
		}, "before\n" + `{"msg":"token ` + logstore.Redacted + ` end"}` + "\nafter\n"},
		{"cut in the last line", func(h *harness, id uuid.UUID, w *io.PipeWriter) {
			_, _ = w.Write([]byte(stamp(t0, "before") + strings.TrimSuffix(stamp(t0.Add(time.Second), cutLine), "\n")))
			h.endContainer(id)
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
		}, "before\n"},
		{"last line without its end at io.EOF", func(h *harness, id uuid.UUID, w *io.PipeWriter) {
			_, _ = w.Write([]byte(stamp(t0, "before") + strings.TrimSuffix(stamp(t0.Add(time.Second), "the last line"), "\n")))
			h.endContainer(id)
			_ = w.Close()
		}, "before\nthe last line\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(o *Options) { o.Timings.CaptureDrain = 3 * time.Second })
			h.run()
			cl := h.claim("app", 1)
			w := h.logs.pipe(podName(cl.JobID))
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("the capture follows", func() bool {
				h.logs.mu.Lock()
				defer h.logs.mu.Unlock()
				return h.logs.follow > 0
			})
			tc.do(h, cl.JobID, w)
			if strings.Contains(tc.name, "last line") {
				h.waitEnd(cl.JobID)
			}
			got := decodeChunks(t, h.q.snapshot().chunks)
			if strings.Contains(got, "ghs_jobt") {
				t.Fatalf("a stored chunk holds a part of the token: %q", got)
			}
			if got != tc.want {
				t.Fatalf("stored %q, want %q", got, tc.want)
			}
		})
	}
}

// endContainer ends the container of a running job and waits until the
// controller sees the end, while the log stream is still open.
func (h *harness) endContainer(id uuid.UUID) {
	h.t.Helper()
	js := h.c.tracked(id)
	h.setStatus(id, ended(corev1.PodSucceeded, 0, "Completed"))
	h.eventually("the controller sees the end", func() bool { return h.c.containerEnded(js) })
}

// TestRevokeAfterContextEnd (Spec 5.5.3: revoke on cancel and before every
// release; result="error" counts only failed revokes): a revoke whose
// caller context ended (the term ended at a rollout or a step-down) still
// reaches GitHub, and counts no error (alert PlumblineTokenRevokeFailed).
// The cases: revokeTokens with an ended context, and a Start whose Secret
// create fails because the term context ends during it (Spec 5.1.5 failure
// table, step 5).
func TestRevokeAfterContextEnd(t *testing.T) {
	errorCount := map[string]string{"op": "revoke", "result": "error"}
	okCount := map[string]string{"op": "revoke", "result": "ok"}
	t.Run("revokeTokens", func(t *testing.T) {
		h := newHarness(t, nil)
		js := newJobState(ClaimedJob{ID: "j", Repository: "coderpunch/app"}, uuid.New())
		js.tokens = []platform.JobToken{{Value: "ghs_a", ExpiresAt: time.Now().Add(time.Hour)}, {Value: "ghs_b"}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		h.c.revokeTokens(ctx, js)
		if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_a", "ghs_b"}) {
			t.Fatalf("revoked %v, want both tokens", got)
		}
		if v := h.counter("plumbline_token_operations_total", errorCount); v != 0 {
			t.Fatalf("revoke error = %v, want 0", v)
		}
		if v := h.counter("plumbline_token_operations_total", okCount); v != 2 {
			t.Fatalf("revoke ok = %v, want 2", v)
		}
	})
	t.Run("Secret create at the term end", func(t *testing.T) {
		h := newHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			cancel()
			return true, nil, &url.Error{Op: "Post", URL: "https://kube/api/v1/secrets", Err: context.Canceled}
		})
		h.run()
		cl := h.claim("app", 1)
		_, _ = h.c.Start(ctx, h.f, cl, "default")
		if got := h.iss.revokedTokens(); len(got) != 2 {
			t.Fatalf("revoked %v, want both tokens", got)
		}
		if v := h.counter("plumbline_token_operations_total", errorCount); v != 0 {
			t.Fatalf("revoke error = %v, want 0", v)
		}
	})
}

// captureHarness is a harness with a short LogFlush whose capture reads the
// stored chunks of the fake queue at a resume (logstore.Resume).
func captureHarness(t *testing.T, faults ...startingFault) (*harness, *queue.Claimed, *io.PipeWriter) {
	t.Helper()
	h := newHarness(t, func(o *Options) {
		o.Timings.LogFlush = 50 * time.Millisecond
		o.Resume = o.Queue.(*fakeQueue).resume
	})
	h.q.chunkFaults = faults
	h.run()
	cl := h.claim("app", 1)
	w := h.logs.pipe(podName(cl.JobID))
	h.start(cl)
	h.setStatus(cl.JobID, running)
	return h, cl, w
}

// writeLines writes n lines "line <i>", one each 20 ms, and returns the text
// that the stored chunks must hold.
func writeLines(t *testing.T, w io.Writer, from, n int) string {
	t.Helper()
	var want strings.Builder
	for i := from; i < from+n; i++ {
		if _, err := w.Write([]byte(stamp(time.Now(), fmt.Sprintf("line %d", i)))); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "line %d\n", i)
		time.Sleep(20 * time.Millisecond)
	}
	return want.String()
}

// storedSeqs returns the seqs of the stored rows of the job in store order.
func storedSeqs(chunks []storedChunk) []int {
	var out []int
	for _, c := range chunks {
		for _, r := range c.c.Rows {
			out = append(out, r.Seq)
		}
	}
	return out
}

// TestCaptureStoreOutage (Spec 5.11.1: each chunk is stored "within
// approximately 1 s" and the chunks are the fallback log of Spec 5.11.2;
// Spec 10.1.2: writes fail until CNPG promotes the replica): the stores fail
// for longer than three flushes, as in a short outage of the database
// while the leader keeps its lease. The rows wait and are stored after the
// outage: no line is missing, each line is stored once, and each failure
// counts in plumbline_log_capture_errors_total{kind="store"}.
func TestCaptureStoreOutage(t *testing.T) {
	var faults []startingFault
	for range 8 {
		faults = append(faults, startingFault{err: errBoom})
	}
	h, _, w := captureHarness(t, faults...)
	want := writeLines(t, w, 0, 30)
	h.eventually("all lines stored", func() bool { return decodeChunks(t, h.q.snapshot().chunks) == want })
	seqs := storedSeqs(h.q.snapshot().chunks)
	if !slices.IsSorted(seqs) || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("stored seqs %v, want each seq once in order", seqs)
	}
	if v := h.counter("plumbline_log_capture_errors_total", map[string]string{"kind": "store"}); v != 8 {
		t.Fatalf("plumbline_log_capture_errors_total{kind=store} = %v, want 8", v)
	}
}

// TestCaptureStoreLostCommit (Spec 5.11.1, Spec 3.2.9 UNIQUE (job_id,
// attempt, seq)): the first store commits, but its answer is an error. The
// next flush holds these rows and new ones; it must not fail on the unique
// key forever. All lines are stored exactly once.
func TestCaptureStoreLostCommit(t *testing.T) {
	h, _, w := captureHarness(t, startingFault{err: errBoom, commit: true})
	want := writeLines(t, w, 0, 20)
	h.eventually("all lines stored", func() bool { return decodeChunks(t, h.q.snapshot().chunks) == want })
	seqs := storedSeqs(h.q.snapshot().chunks)
	if len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("stored seqs %v, want each seq once", seqs)
	}
}

// TestCapturePendingCap (Spec 5.11.1 "Memory"): during a long outage of the
// database a capture holds at most 4 MiB of the log of its job. It reads no
// more, the rest of the log waits on the node, and no line is dropped: after
// the outage all lines are stored.
func TestCapturePendingCap(t *testing.T) {
	for _, tc := range []struct {
		name        string
		lines, size int
	}{
		{"lines of 60 KiB", 200, 60 << 10},
		// Two such lines wait in the writer: one alone is below flushBytes.
		{"lines of almost 1 MiB", 12, flushBytes - 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &blockLogs{block: logBlock(1, tc.size, true)}
			logs.size = tc.lines * len(logs.block)
			q := &outageQueue{jobs: 1, outage: storeError, lines: map[uuid.UUID]int{}}
			h := newHarness(t, func(o *Options) {
				o.Logs = logs
				q.Queue = o.Queue
				o.Queue = q
			})
			stop := startCaptures(t, h, 1)
			waitStill(t, "the read during the outage", func() int64 { return int64(q.stored())<<32 + logs.read.Load() })
			waits := logs.read.Load() - int64(q.stored()*len(logs.block))
			if waits < flushBytes || waits > 4<<20 {
				t.Errorf("the capture holds %d bytes of the log, want 1 MiB to 4 MiB", waits)
			}
			if h.c.logRoom.TryAcquire(captureBytes - flushBytes) {
				t.Error("the text that waits does not count in the room of all captures")
			}
			q.end()
			h.eventually("all lines stored after the outage", func() bool { return q.stored() == tc.lines })
			if v := h.counter("plumbline_log_capture_errors_total", map[string]string{"kind": "store"}); v < 1 {
				t.Errorf("plumbline_log_capture_errors_total{kind=store} = %v, want each failed store", v)
			}
			stop()
			h.eventually("the room is free after the capture", func() bool { return h.c.logRoom.TryAcquire(captureBytes) })
		})
	}
}

// TestCaptureLimit (Spec 5.11.1): the code of a job prints far more than
// limits.uploads.logMaxBytes. The controller stores the lines up to the limit
// and one marker line. It reads on, and one warning has the count of the
// lines that are not stored. A new leader stores nothing more, also no second
// marker. The next attempt has its own limit.
func TestCaptureLimit(t *testing.T) {
	const lines, limit = 3000, 1 << 20
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	text := strings.Repeat("x", 999) // 1000 bytes with the line end
	var logged bytes.Buffer
	h := newHarness(t, func(o *Options) {
		o.Logs = logSourceFunc(func(context.Context) (io.ReadCloser, error) {
			var b bytes.Buffer
			for i := range lines {
				b.WriteString(stamp(t0.Add(time.Duration(i)*time.Millisecond), text))
			}
			return io.NopCloser(&b), nil
		})
		o.Config.Limits.Uploads.LogMaxBytes = "1Mi"
		o.Resume = o.Queue.(*fakeQueue).resume
		o.Log = slog.New(slog.NewTextHandler(&logged, nil))
	})
	id := uuid.New()
	// capture runs the capture of a container that ended, to the end of its log.
	capture := func(attempt int) {
		js := newJobState(ClaimedJob{ID: id.String(), Attempt: attempt, Repository: "coderpunch/app"}, id)
		cp := &capture{done: make(chan struct{})}
		cp.ended.Store(true)
		h.c.runCapture(t.Context(), &term{ctx: t.Context(), f: h.f}, js, cp)
	}
	stored := (limit + 999) / 1000 // the last line is the one that reaches the limit
	for _, attempt := range []int{1, 2} {
		for leader := range 2 {
			capture(attempt)
			var chunks []storedChunk
			for _, c := range h.q.snapshot().chunks {
				if c.c.Attempt == attempt {
					chunks = append(chunks, c)
				}
			}
			got := strings.Split(strings.TrimSuffix(decodeChunks(t, chunks), "\n"), "\n")
			if len(got) != stored+1 {
				t.Fatalf("attempt %d, leader %d: %d lines stored, want %d and the marker", attempt, leader, len(got), stored)
			}
			if got[stored-1] != text || !strings.Contains(got[stored], "limits.uploads.logMaxBytes") {
				t.Errorf("the last two lines are %.40q and %q, want a line of the job and the marker", got[stored-1], got[stored])
			}
			if n := strings.Count(logged.String(), fmt.Sprintf("lines=%d", lines-stored)); n != 2*(attempt-1)+leader+1 {
				t.Errorf("attempt %d, leader %d: %d warnings with the count of the lines that are not stored:\n%s", attempt, leader, n, logged.String())
			}
		}
	}
}

// TestCaptureRetryObservesStartup (Spec 5.11.1, M4 Q-43, ADR-038; Spec
// 10.4.5): the chunk seq of a retry goes on after the largest stored seq of
// the job, so a seq above 0 no longer means a resumed capture. A retry has
// no stored line of its own attempt (zero time): its capture starts at the
// first CLI line, observes plumbline_job_startup_seconds and writes its
// first chunk with the next seq of the job.
func TestCaptureRetryObservesStartup(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, int64, error) { return 5, time.Time{}, 0, nil }
	})
	h.run()
	cl := h.claim("app", 1)
	w := h.logs.pipe(podName(cl.JobID))
	h.start(cl)
	h.setStatus(cl.JobID, running)
	go func() { _, _ = w.Write([]byte(stamp(time.Now().Add(time.Second), "first line of the retry"))) }()
	h.eventually("a chunk", func() bool { return len(h.q.snapshot().chunks) > 0 })
	if c := h.q.snapshot().chunks[0].c; c.Rows[0].Seq != 5 {
		t.Fatalf("seq %d, want 5", c.Rows[0].Seq)
	}
	h.eventually("the startup observation", func() bool { return h.histogramCount("plumbline_job_startup_seconds") == 1 })
}

// TestCaptureRawPending: Spec 7.9 "Streams" (EV-10): the captured chunks
// get raw_pending only when the sink kafka and events.rawStream are both
// configured (events.RawStreamOn).
func TestCaptureRawPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   config.Events
		want bool
	}{
		{"no sink", config.Events{}, false},
		{"kafka without rawStream", config.Events{Sinks: []string{"kafka"}, Typed: true}, false},
		{"rawStream without kafka", config.Events{Sinks: []string{"http", "log"}, RawStream: true}, false},
		{"kafka and rawStream", config.Events{Sinks: []string{"log", "kafka"}, RawStream: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(o *Options) { o.Config.Events = tc.ev })
			h.run()
			cl := h.claim("app", 1)
			w := h.logs.pipe(podName(cl.JobID))
			h.start(cl)
			h.setStatus(cl.JobID, running)
			if _, err := w.Write([]byte(stamp(time.Now(), "line one"))); err != nil {
				t.Fatal(err)
			}
			h.eventually("the first chunk", func() bool { return len(h.q.snapshot().chunks) > 0 })
			if got := h.q.snapshot().chunks[0].c.Rows[0].RawPending; got != tc.want {
				t.Fatalf("raw_pending %v, want %v", got, tc.want)
			}
			_ = w.Close()
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			h.waitEnd(cl.JobID)
		})
	}
}
