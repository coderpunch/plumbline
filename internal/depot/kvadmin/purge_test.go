package kvadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

func seed(f *Fake, prefix string, n int) {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("%sdatasource-npm:cache-provider-k%05d", prefix, i)
	}
	f.AddKeys(keys...)
}

// Spec 6.5 "Invalidation", Spec 10.10.16: the purge deletes only the keys of
// the prefix plb:<domainId>: with SCAN MATCH and UNLINK in batches of at
// most 1000; plb:<domainId>.cs<hex>: and plb:<domainId>x: stay.
func TestPurgePrefixOnly(t *testing.T) {
	f := NewFake()
	seed(f, "plb:a:", 2500)
	seed(f, "plb:a.cs0123456789ab:", 3)
	seed(f, "plb:ab:", 3)
	f.AddKeys("other:a:x", "plb:a")
	var checks int
	n, err := Purge(context.Background(), f, "a", PurgeBatch, func(context.Context) error { checks++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if n != 2500 {
		t.Errorf("deleted %d, want 2500", n)
	}
	left := f.KeyNames()
	if len(left) != 8 || slices.ContainsFunc(left, func(k string) bool { return strings.HasPrefix(k, "plb:a:") }) {
		t.Errorf("keys left: %v", left)
	}
	sizes := f.UnlinkSizes()
	if slices.ContainsFunc(sizes, func(s int) bool { return s > PurgeBatch || s == 0 }) || len(sizes) != 3 {
		t.Errorf("UNLINK sizes %v, want 3 batches of at most %d", sizes, PurgeBatch)
	}
	if checks != len(sizes) {
		t.Errorf("%d checks for %d batches: the check runs before each UNLINK", checks, len(sizes))
	}
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, "SCAN") && c != "SCAN plb:a:* 1000" {
			t.Errorf("call %q, want SCAN with MATCH plb:a:* COUNT 1000", c)
		}
	}
	if _, err := Purge(context.Background(), f, "a*", 0, nil); !errors.Is(err, ErrInvalidDomain) {
		t.Errorf("domain a*: %v", err)
	}
}

// The check between two batches stops the purge (a lost fence or a cancel).
func TestPurgeStopsBetweenBatches(t *testing.T) {
	f := NewFake()
	seed(f, "plb:a:", 2500)
	calls := 0
	stop := errors.New("stop")
	n, err := Purge(context.Background(), f, "a", PurgeBatch, func(context.Context) error {
		calls++
		if calls == 2 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 1000 || len(f.KeyNames()) != 1500 {
		t.Errorf("deleted %d, error %v, left %d", n, err, len(f.KeyNames()))
	}
}

type fenceFunc func() error

func (f fenceFunc) WithFence(_ context.Context, _ leader.Fence, fn func(pgx.Tx) error) error {
	if err := f(); err != nil {
		return err
	}
	return fn(nil)
}

func purgeRun(t *testing.T, payload string) tasks.Run {
	t.Helper()
	return tasks.Run{
		Task:  &queue.Task{ID: "task-0001", Action: model.TaskDepotKVPurge, Payload: json.RawMessage(payload)},
		Fence: &queue.Fence{Lease: "controller", Holder: "c-0/0123456789abcdef", Epoch: 3},
	}
}

func isPermanent(err error) bool {
	// tasks.Permanent wraps the error; its type is private, so compare with
	// a wrapped probe.
	return err != nil && fmt.Sprintf("%T", err) == fmt.Sprintf("%T", tasks.Permanent(errors.New("x")))
}

// Spec 4.10.2, Spec 7.4 (M2 Q-10, Q-11): the handler of depot-kv-purge
// decodes {"domain": ...} strictly, refuses a bad or unknown domain and a
// controller without depot-kv at once, checks the fence before each UNLINK,
// and logs the count, never a key name. Spec 10.6 rule 2: both result lines
// carry the task_id of the run.
func TestPurgeHandler(t *testing.T) {
	known := map[string]struct{}{"coderpunch": {}}
	f := NewFake()
	seed(f, "plb:coderpunch:", 1200)
	var logs bytes.Buffer
	fences := 0
	h := PurgeHandler(PurgeOptions{Admin: f, Known: known, Log: slog.New(slog.NewJSONHandler(&logs, nil)),
		Fencer: fenceFunc(func() error { fences++; return nil })})
	if err := h.Handle(context.Background(), purgeRun(t, `{"domain":"coderpunch"}`)); err != nil {
		t.Fatal(err)
	}
	if len(f.KeyNames()) != 0 || fences != 2 {
		t.Errorf("keys left %d, fence checks %d (want 0, 2)", len(f.KeyNames()), fences)
	}
	if !strings.Contains(logs.String(), `"deleted":1200`) || strings.Contains(logs.String(), "cache-provider") {
		t.Errorf("log: %s", logs.String())
	}
	if !strings.Contains(logs.String(), `"task_id":"task-0001"`) {
		t.Errorf("the line depot-kv purge done has no task_id (Spec 10.6 rule 2): %s", logs.String())
	}

	for name, tc := range map[string]struct {
		h       tasks.Handler
		payload string
	}{
		"unknown field":   {h, `{"domain":"coderpunch","x":1}`},
		"no JSON":         {h, `[`},
		"bad domain":      {h, `{"domain":"coder*"}`},
		"unknown domain":  {h, `{"domain":"other"}`},
		"empty domain":    {h, `{}`},
		"depot-kv is off": {PurgeHandler(PurgeOptions{Known: known}), `{"domain":"coderpunch"}`},
	} {
		if err := tc.h.Handle(context.Background(), purgeRun(t, tc.payload)); !isPermanent(err) {
			t.Errorf("%s: error %v (%T), want a permanent error", name, err, err)
		}
	}

	// A lost fence ends the term (leader.ErrNotLeader) between two batches.
	seed(f, "plb:coderpunch:", 10)
	logs.Reset()
	h = PurgeHandler(PurgeOptions{Admin: f, Known: known, Log: slog.New(slog.NewJSONHandler(&logs, nil)),
		Fencer: fenceFunc(func() error { return leader.ErrNotLeader })})
	if err := h.Handle(context.Background(), purgeRun(t, `{"domain":"coderpunch"}`)); !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("lost fence: %v", err)
	}
	if !strings.Contains(logs.String(), "depot-kv purge stopped") || !strings.Contains(logs.String(), `"task_id":"task-0001"`) {
		t.Errorf("the line depot-kv purge stopped has no task_id (Spec 10.6 rule 2): %s", logs.String())
	}
	if len(f.KeyNames()) != 10 {
		t.Error("keys were deleted without the fence")
	}
	// A SCAN error retries (not permanent).
	f.SetDown(true)
	h = PurgeHandler(PurgeOptions{Admin: f, Known: known})
	if err := h.Handle(context.Background(), purgeRun(t, `{"domain":"coderpunch"}`)); err == nil || isPermanent(err) {
		t.Errorf("SCAN error: %v", err)
	}
}
