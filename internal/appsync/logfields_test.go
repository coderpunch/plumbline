package appsync

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that the log handler and the test can use at
// the same time.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(s.b.Bytes()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

// TestLogFieldOrg: Spec 10.6 rule 2: "A line for one object adds the
// applicable fields: job_id, repo, org, tenant, ...". The App Sync lines of
// an installation name the organization in the field org, never in a field
// account: the new installation, a per-installation step (suspend) and the
// removal.
func TestLogFieldOrg(t *testing.T) {
	ev := newEnv(t)
	buf := &syncBuffer{}
	s, err := New(Options{Config: baseConfig(), Discoverer: ev.disc, Redeliverer: ev.redel, Fencer: ev.fencer, Queue: ev.q,
		Tasks: ev.tq, Metrics: ev.m, Log: slog.New(slog.NewJSONHandler(buf, nil)),
		Jitter: func(max time.Duration) time.Duration { return max / 2 }})
	if err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	ev.disc.set(11, "beta", false, repo(10, "beta/x"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", true)
	ev.disc.drop(11)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{ // message -> org
		"appsync: new installation":       "acme",
		"appsync: installation suspended": "acme",
		"appsync: installation removed":   "beta",
	}
	seen := map[string]bool{}
	for _, l := range buf.lines(t) {
		if _, ok := l["account"]; ok {
			t.Errorf("line %q has the field account; Spec 10.6 rule 2 names it org", l["msg"])
		}
		msg, _ := l["msg"].(string)
		org, ok := want[msg]
		if !ok {
			continue
		}
		if msg == "appsync: new installation" && l["installation"] != float64(10) {
			continue // the line of beta
		}
		seen[msg] = true
		if l["org"] != org {
			t.Errorf("line %q: org = %v, want %q", msg, l["org"], org)
		}
	}
	for msg := range want {
		if !seen[msg] {
			t.Errorf("no line %q", msg)
		}
	}
}
