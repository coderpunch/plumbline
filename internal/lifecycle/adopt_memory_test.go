package lifecycle

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typedv1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// secretServer has the job Secrets and gives them in pages, as the API server
// does; the fake of client-go gives each list in one answer. It adds blocks
// of text to one key of each Secret while it writes the answer, so it holds
// almost nothing.
type secretServer struct {
	key, block string // block is base64
	blocks     int

	mu      sync.Mutex
	secrets []*corev1.Secret
	pages   int
}

func (s *secretServer) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages++
	from, _ := strconv.Atoi(r.FormValue("continue"))
	page, next := s.secrets[from:], ""
	if n, _ := strconv.Atoi(r.FormValue("limit")); n > 0 && n < len(page) {
		page, next = page[:n], strconv.Itoa(from+n)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"kind":"SecretList","apiVersion":"v1","metadata":{"continue":%q},"items":[`, next)
	for i, sec := range page {
		if i > 0 {
			_, _ = io.WriteString(w, ",")
		}
		b, _ := json.Marshal(sec)
		text := base64.StdEncoding.EncodeToString(sec.Data[s.key])
		start, end, _ := strings.Cut(string(b), text)
		_, _ = io.WriteString(w, start+text)
		for range s.blocks {
			_, _ = io.WriteString(w, s.block)
		}
		_, _ = io.WriteString(w, end)
	}
	_, _ = io.WriteString(w, "]}")
}

func (s *secretServer) delete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets = slices.DeleteFunc(s.secrets, func(sec *corev1.Secret) bool { return sec.Name == r.PathValue("name") })
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Success"}`)
}

// secretAPI is the fake API with the Secrets of a secretServer.
type secretAPI struct {
	*fake.Clientset
	secrets kubernetes.Interface
}

type secretCore struct {
	typedv1.CoreV1Interface
	secrets kubernetes.Interface
}

func (a secretAPI) CoreV1() typedv1.CoreV1Interface {
	return secretCore{a.Clientset.CoreV1(), a.secrets}
}

func (c secretCore) Secrets(ns string) typedv1.SecretInterface { return c.secrets.CoreV1().Secrets(ns) }

// peakBody measures the live memory at the end of an answer. The client then
// holds the parts of the text, and it makes one slice of them (io.ReadAll).
type peakBody struct {
	io.ReadCloser
	n    int64
	peak *int64
}

func (b *peakBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err == io.EOF {
		*b.peak = max(*b.peak, liveHeap()+b.n)
	}
	return n, err
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestAdoptionMemory (Spec 5.10.6, Spec 10.2.5): the adoption of jobs whose
// Secrets have 1 MiB each needs less than 20 MiB at one time, beside the
// redact lines that a job keeps for its log. It handles the Secrets of each
// page, also those without a job. The resync, which finds the jobs tracked,
// needs no more. The number of the jobs does not change the need: 50 jobs give
// the same 15.5 MiB as these 18, but the test then takes 3 times as long.
func TestAdoptionMemory(t *testing.T) {
	const mib, jobs = 1 << 20, 18
	for _, tc := range []struct {
		key, block string
		keep       int64 // what the jobs keep, in MiB
	}{
		{jobconfig.KeyConfig, strings.Repeat(" ", 48<<10), 0},
		{jobconfig.KeyRedact, strings.Repeat(strings.Repeat("x", 1023)+"\n", 48), jobs},
	} {
		t.Run(tc.key, func(t *testing.T) {
			srv := &secretServer{key: tc.key, block: base64.StdEncoding.EncodeToString([]byte(tc.block)), blocks: mib / len(tc.block)}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/namespaces/"+jobpod.Namespace+"/secrets", srv.list)
			mux.HandleFunc("DELETE /api/v1/namespaces/"+jobpod.Namespace+"/secrets/{name}", srv.delete)
			web := httptest.NewServer(mux)
			defer web.Close()
			var peak int64
			client, err := kubernetes.NewForConfig(&rest.Config{Host: web.URL, QPS: 1000, Burst: 1000,
				WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
					return roundTrip(func(r *http.Request) (*http.Response, error) {
						resp, err := rt.RoundTrip(r)
						if err == nil {
							resp.Body = &peakBody{ReadCloser: resp.Body, peak: &peak}
						}
						return resp, err
					})
				}})
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, func(o *Options) { o.Kube = secretAPI{o.Kube.(*fake.Clientset), client} })
			h.run()

			// A Secret without a job is on the first and on the last page.
			var secrets []*corev1.Secret
			add := func(id string, pod *corev1.Pod) {
				sec := oldSecret(id, pod)
				for len(sec.Data[tc.key])%3 != 0 { // base64 without padding
					sec.Data[tc.key] = append(sec.Data[tc.key], '\n')
				}
				secrets = append(secrets, sec)
			}
			const first, last = "0f8fad5b-d9cb-469f-a165-70867728950e", "1f8fad5b-d9cb-469f-a165-70867728950e"
			var rows []queue.ActiveJob
			add(first, nil)
			for i := range jobs {
				a := h.addRow(fmt.Sprintf("app-%d", i), model.JobRunning, 1)
				pod := adoptablePod(t, h, a)
				h.create(pod)
				add(a.JobID.String(), pod)
				rows = append(rows, a)
			}
			add(last, nil)
			srv.mu.Lock()
			srv.secrets, srv.pages = secrets, 0
			srv.mu.Unlock()

			base := liveHeap()
			for _, pass := range []string{"first adoption", "resync"} {
				peak = 0
				if err := h.c.Adopt(context.Background(), h.f.Epoch); err != nil {
					t.Fatal(err)
				}
				kept := liveHeap() - base
				used := peak - base - kept
				t.Logf("%s: %.1f MiB, the jobs keep %.1f MiB", pass, float64(used)/mib, float64(kept)/mib)
				if used > 20*mib || kept > (tc.keep+2)*mib {
					t.Errorf("%s: %.1f MiB, the jobs keep %.1f MiB; want at most 20 and %d",
						pass, float64(used)/mib, float64(kept)/mib, tc.keep+2)
				}
			}
			for _, a := range rows {
				js, id := h.c.tracked(a.JobID), a.JobID.String()
				if js == nil {
					t.Fatalf("job %s is not adopted", id)
				}
				if len(js.tokens) != 2 || js.tokens[0].Value != "ghs_old_"+id[:4] || len(js.secrets) < 2 {
					t.Errorf("job %s has %d tokens and %d redact lines", id, len(js.tokens), len(js.secrets))
				}
			}
			srv.mu.Lock()
			defer srv.mu.Unlock()
			if len(srv.secrets) != len(rows) {
				t.Errorf("%d Secrets after the adoption, want those of the %d jobs", len(srv.secrets), len(rows))
			}
			for _, id := range []string{first, last} {
				if !slices.Contains(h.iss.revokedTokens(), "ghs_old_"+id[:4]) {
					t.Errorf("the token of the Secret of %s, which has no job, is not revoked", id)
				}
			}
			if srv.pages != 8 {
				t.Errorf("%d list calls, want 4 pages in each pass", srv.pages)
			}
		})
	}
}
