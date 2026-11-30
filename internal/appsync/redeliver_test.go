package appsync

import (
	"fmt"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform/github"
)

// TestRedeliveryFailedCall: Spec 4.2.6 steps 1, 4 and 5 (R1-03). A failed
// POST .../attempts creates no new delivery, so the next sync lists the
// GUID again only if platform.redelivery_after stays before its oldest
// delivery. The other GUIDs are still redelivered; the next sync
// redelivers the failed GUID and skips the complete ones.
func TestRedeliveryFailedCall(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	g1, g2 := now.Add(-10*time.Minute), now.Add(-5*time.Minute)
	ev.redel.deliveries = []github.HookDelivery{ // newest first
		delivery(2, "G2", g2, "timed out"),
		delivery(1, "G1", g1, "Invalid HTTP Response: 503"),
	}
	ev.redel.fail = map[int64]bool{1: true}
	s := ev.syncer(cfg)
	fire := now
	res, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ev.redel.redelivered) != "[1 2]" || res.Redelivered != 1 {
		t.Errorf("calls %v (want [1 2]: G2 after the failed G1), redelivered %d (want 1)", ev.redel.redelivered, res.Redelivered)
	}
	var after time.Time
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if !after.Before(g1) || after.Before(g1.Add(-time.Second)) {
		t.Fatalf("redelivery_after %s, want just before the oldest delivery of the failed GUID G1 (%s)", after, g1)
	}

	// The next periodic sync lists G1 again and redelivers it. G2 is
	// complete through the inbox row of its redelivery.
	ev.redel.fail, ev.redel.redelivered = nil, nil
	ev.e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body) VALUES ('G2', 'push', '\x7b7d')`)
	res, err = s.Sync(ctx, ev.fence, Request{FireAt: &fire})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ev.redel.redelivered) != "[1]" || res.Redelivered != 1 {
		t.Errorf("next sync: calls %v, want [1] (G1 only)", ev.redel.redelivered)
	}
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if !after.Equal(g2) {
		t.Errorf("redelivery_after %s, want the last examined GUID G2 (%s)", after, g2)
	}
}

// TestRedeliveryFailedCallOutsideWindow: Spec 4.2.6: GitHub can redeliver
// only the deliveries of the past 3 days. A GUID whose call fails and
// whose newest delivery is older than that window does not hold
// platform.redelivery_after back, so it cannot block the step forever
// (R1-03).
func TestRedeliveryFailedCallOutsideWindow(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	ev.e.Exec(`UPDATE plumbline.platform SET redelivery_after = $1`, now.Add(-90*time.Hour))
	old, k := now.Add(-80*time.Hour), now.Add(-time.Minute)
	ev.redel.deliveries = []github.HookDelivery{
		delivery(2, "K", k, "timed out"),
		delivery(1, "H", old, "timed out"),
	}
	ev.redel.fail = map[int64]bool{1: true} // 422: too old to redeliver
	fire := now
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ev.redel.redelivered) != "[1 2]" {
		t.Errorf("calls %v, want [1 2]", ev.redel.redelivered)
	}
	var after time.Time
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if !after.Equal(k) {
		t.Errorf("redelivery_after %s, want the last examined GUID K (%s): H is older than 72 h", after, k)
	}
}
