package tasks

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
)

// TestCatalogue: the task actions of Spec 4.10.2 with their type, executor,
// trigger reason, dedup key and initial priority.
func TestCatalogue(t *testing.T) {
	org := int64(5)
	fixed := func(a model.TaskAction) func() (string, string, string, int, string) {
		return func() (string, string, string, int, string) {
			n, ok := Fixed(a, model.TaskReasonCron)
			if !ok {
				t.Fatalf("Fixed(%s) not ok", a)
			}
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}
	}
	cases := []struct {
		name string
		got  func() (typ, executor, key string, prio int, reason string)
		want [5]any
	}{
		{"app-sync all", func() (string, string, string, int, string) {
			n := AppSync(model.TaskReasonAPIRequest, AppSyncPayload{}, nil)
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"internal", "controller", "app-sync:all", 80, "api-request"}},
		// Spec 4.10.2 row depot-kv-purge; Spec 7.4: payload {"domain": ...}.
		{"depot-kv-purge", func() (string, string, string, int, string) {
			n := DepotKVPurge("coderpunch.cs0123456789ab")
			if string(n.Payload) != `{"domain":"coderpunch.cs0123456789ab"}` || n.Action != model.TaskDepotKVPurge {
				t.Errorf("depot-kv-purge %+v %s", n, n.Payload)
			}
			var p DepotKVPurgePayload
			if err := Decode(n.Payload, &p); err != nil || p.Domain != "coderpunch.cs0123456789ab" {
				t.Errorf("decode %+v %v", p, err)
			}
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"internal", "controller", "depot-kv-purge:coderpunch.cs0123456789ab", 70, "api-request"}},
		{"app-sync webhook", func() (string, string, string, int, string) {
			n := WebhookAppSync(77, &org)
			if n.OrgID == nil || *n.OrgID != 5 || string(n.Payload) != `{"installationId":77,"fromWebhook":true}` {
				t.Errorf("webhook app-sync %+v %s", n, n.Payload)
			}
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"external", "controller", "app-sync:77", 80, "webhook"}},
		{"app-sync batch group", func() (string, string, string, int, string) {
			n := AppSyncBatchChild([]int64{1, 2}, nil, time.Date(2026, 11, 30, 4, 0, 0, 1500, time.UTC))
			// Spec 4.2.5, Spec 10.4.5: the child names its parent fire, at
			// the microsecond precision of timestamptz.
			if want := `{"installations":[1,2],"parentFireAt":"2026-11-30T04:00:00.000001Z"}`; string(n.Payload) != want {
				t.Errorf("batch child payload %s, want %s", n.Payload, want)
			}
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"internal", "controller", "app-sync:batch:1,2", 80, "parent-task"}},
		// Spec 4.10.2: a periodic sync never absorbs a webhook sync, so a
		// batch child of one installation has a key of its own.
		{"app-sync batch group of one", func() (string, string, string, int, string) {
			n := AppSyncBatchChild([]int64{77}, &org, time.Now())
			if n.OrgID == nil || *n.OrgID != 5 || n.DedupKey == WebhookAppSync(77, &org).DedupKey {
				t.Errorf("batch child of one %+v", n)
			}
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"external", "controller", "app-sync:batch:77", 80, "parent-task"}},
		{"purge", func() (string, string, string, int, string) {
			n := Purge("server-secret")
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"internal", "api", "purge", 60, "api-request"}},
		{"ingest", func() (string, string, string, int, string) {
			n := Ingest("job-1", &org, []string{"acme/a"}, nil)
			return string(n.Type), string(n.Executor), n.DedupKey, n.Priority, n.Reason
		}, [5]any{"external", "api", "ingest:job-1", 90, "api-request"}},
		{"retention", fixed(model.TaskRetention), [5]any{"internal", "controller", "retention", 10, "cron"}},
		{"log-expire", fixed(model.TaskLogExpire), [5]any{"internal", "api", "log-expire", 10, "cron"}},
		{"session-expire", fixed(model.TaskSessionExpire), [5]any{"internal", "api", "session-expire", 10, "cron"}},
		{"rollup-repair", fixed(model.TaskRollupRepair), [5]any{"internal", "controller", "rollup-repair", 20, "cron"}},
		{"remediate-scan", fixed(model.TaskRemediateScan), [5]any{"internal", "api", "remediate-scan", 50, "cron"}},
	}
	for _, c := range cases {
		typ, ex, key, prio, reason := c.got()
		got := [5]any{typ, ex, key, prio, reason}
		if got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if _, ok := Fixed(model.TaskIngest, "x"); ok {
		t.Error("ingest has a scoped key")
	}
	if FixedKey(model.TaskAppSync) != "app-sync:all" || FixedKey(model.TaskScheduleFire) != "" {
		t.Error("FixedKey")
	}
	if WebhookReconcileKey(9) != "webhook-reconcile:9" || DepotKVPurgeKey("d") != "depot-kv-purge:d" || PackageFanoutKey("r") != "package-fanout:r" {
		t.Error("scoped keys")
	}
}

// TestDecode: payloads decode strictly; the fire payload of Spec 3.4.4
// (jsonb_build_object with a timestamptz) decodes into FirePayload and
// AppSyncPayload.
func TestDecode(t *testing.T) {
	raw := json.RawMessage(`{"scheduler": "app-sync", "fireAt": "2026-11-29T16:00:00+00:00"}`)
	var f FirePayload
	if err := Decode(raw, &f); err != nil || f.Scheduler != "app-sync" || !f.FireAt.Equal(time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)) {
		t.Errorf("FirePayload %+v %v", f, err)
	}
	var a AppSyncPayload
	if err := Decode(raw, &a); err != nil || a.FireAt == nil || a.Scheduler != "app-sync" {
		t.Errorf("AppSyncPayload %+v %v", a, err)
	}
	if err := Decode(json.RawMessage(`{"unknown": 1}`), &a); err == nil {
		t.Error("an unknown key must fail")
	}
	if err := Decode(nil, &a); err != nil {
		t.Errorf("empty payload: %v", err)
	}
}
