package appsync

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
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

// flood is a Redeliverer with n deliveries, perSecond in each second, from
// the time start on. The deliveries of failed did not get an answer; all
// others are OK. A redelivery is OK. The list makes its pages itself, so that
// the memory of the process is the memory of the step. heap is the largest
// live memory at a page or at a redelivery.
type flood struct {
	start       time.Time
	n           int
	perSecond   int
	failed      []int
	redelivered []int64
	heap        int64
}

func (f *flood) delivery(i int) github.HookDelivery {
	return delivery(int64(i), fmt.Sprintf("%08x-0000-11f1-8000-000000000000", i), f.start.Add(time.Duration(i/f.perSecond)*time.Second), "OK")
}

func (f *flood) ListDeliveries(_ context.Context, visit func([]github.HookDelivery) (bool, error)) error {
	var page []github.HookDelivery
	for _, id := range slices.Backward(f.redelivered) {
		d := f.delivery(int(id))
		d.ID, d.DeliveredAt = int64(2*f.n)+id, f.start.Add(72*time.Hour)
		page = append(page, d)
	}
	for i := f.n - 1; i >= 0; i-- {
		d := f.delivery(i)
		if slices.Contains(f.failed, i) {
			d.Status = "timed out"
		}
		if page = append(page, d); len(page) >= 100 || i == 0 {
			if more, err := visit(page); err != nil || !more {
				return err
			}
			page = nil
		}
		if i%50_000 == 0 {
			f.heap = max(f.heap, liveHeap())
		}
	}
	return nil
}

func (f *flood) Redeliver(_ context.Context, id int64) error {
	f.redelivered = append(f.redelivered, id)
	f.heap = max(f.heap, liveHeap())
	return nil
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// TestRedeliveryFlood: Spec 4.2.6 step 2: many deliveries in the window of 3
// days. One sync does them all when the inbox has the events of the others,
// because it keeps only the GUIDs that have no row. Without the rows, it
// keeps at most 100,000 GUIDs, the oldest ones, and writes one warning. The
// next syncs do the others, so no failed delivery is lost, also not one that
// has the time of the last GUID that the sync kept.
func TestRedeliveryFlood(t *testing.T) {
	t.Run("rows in the inbox", func(t *testing.T) { redeliverFlood(t, true, 1, 5<<20) })
	t.Run("no rows", func(t *testing.T) { redeliverFlood(t, false, 3, 30<<20) })
}

func redeliverFlood(t *testing.T, rows bool, wantSyncs int, maxHeap int64) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	want := []int64{0, 1, 90_999, 91_999, 92_999, 93_999, 94_999, 95_999, 96_999, 97_999, 98_999, 99_999, 125_000, 249_998, 249_999}
	f := &flood{start: now.Add(-71 * time.Hour), n: 250_000, perSecond: 1000}
	for _, i := range want {
		f.failed = append(f.failed, int(i))
	}
	if rows {
		ev.e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body)
SELECT lpad(to_hex(i), 8, '0') || '-0000-11f1-8000-000000000000', 'push', '\x7b7d' FROM generate_series(0, 249999) i WHERE i <> ALL($1)`, want)
	}
	var logs strings.Builder
	s, err := New(Options{Config: baseConfig(), Discoverer: ev.disc, Redeliverer: f, Fencer: ev.fencer, Queue: ev.q,
		Tasks: ev.tq, Metrics: ev.m, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	base := liveHeap()
	syncs := 0
	for len(f.redelivered) < len(f.failed) && syncs < 10 {
		logs.Reset()
		if _, err := s.Sync(ctx, ev.fence, Request{FireAt: &now}); err != nil {
			t.Fatal(err)
		}
		syncs++
		warnings := 1
		if len(f.redelivered) == len(f.failed) {
			warnings = 0 // the last sync reads all deliveries that are left
		}
		if n := strings.Count(logs.String(), "too many deliveries"); n != warnings {
			t.Errorf("sync %d: %d warnings, want %d: %s", syncs, n, warnings, logs.String())
		}
	}
	if !slices.Equal(f.redelivered, want) || syncs != wantSyncs {
		t.Errorf("%d syncs redelivered %v, want %v in %d syncs", syncs, f.redelivered, want, wantSyncs)
	}
	t.Logf("%d deliveries: %d syncs, %.1f MiB", f.n, syncs, float64(f.heap-base)/(1<<20))
	if used := f.heap - base; used > maxHeap {
		t.Errorf("the step holds %d bytes, want at most %d", used, maxHeap)
	}
}

// TestRedeliveryPages: Spec 4.2.6 step 3: an OK delivery without a row in
// webhook_inbox completes its GUID, also when the older deliveries of the
// GUID are on a later page of the list.
func TestRedeliveryPages(t *testing.T) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	ev.redel.deliveries = append(ev.redel.deliveries, delivery(99, "G", now.Add(-time.Minute), "OK"))
	for i := 2; i <= 12; i++ {
		ev.redel.deliveries = append(ev.redel.deliveries, delivery(int64(i), fmt.Sprint("F", i), now.Add(-time.Duration(i)*time.Minute), "OK"))
	}
	ev.redel.deliveries = append(ev.redel.deliveries, delivery(1, "G", now.Add(-time.Hour), "timed out"))
	if _, err := ev.syncer(baseConfig()).Sync(ctx, ev.fence, Request{FireAt: &now}); err != nil {
		t.Fatal(err)
	}
	var after time.Time
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if len(ev.redel.redelivered) != 0 || !after.Equal(now.Add(-2*time.Minute)) {
		t.Errorf("redelivered %v (want none), redelivery_after %s (want %s)", ev.redel.redelivered, after, now.Add(-2*time.Minute))
	}
}

// TestRedeliveryAllComplete: Spec 4.2.6 step 5: when each delivery of the list
// has its row in webhook_inbox, redelivery_after moves on to the last one. The
// next sync then does not list them again.
func TestRedeliveryAllComplete(t *testing.T) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	last := now.Add(-time.Minute)
	ev.redel.deliveries = []github.HookDelivery{delivery(2, "G2", last, "OK"), delivery(1, "G1", now.Add(-time.Hour), "timed out")}
	ev.e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body) VALUES ('G1', 'push', '\x7b7d'), ('G2', 'push', '\x7b7d')`)
	if _, err := ev.syncer(baseConfig()).Sync(ctx, ev.fence, Request{FireAt: &now}); err != nil {
		t.Fatal(err)
	}
	var after *time.Time
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if len(ev.redel.redelivered) != 0 || after == nil || !after.Equal(last) {
		t.Errorf("redelivered %v (want none), redelivery_after %v (want %s)", ev.redel.redelivered, after, last)
	}
}

// TestRedeliverySameTime: Spec 4.2.6 step 5: GitHub can give many deliveries
// the same delivered_at. The stop after 100 redeliveries does not split such
// a group, because the next sync lists only later deliveries. A later GUID
// that is complete does not move the time on.
func TestRedeliverySameTime(t *testing.T) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	f := &flood{start: now.Add(-time.Hour), n: 160, perSecond: 3}
	var want []int64
	for i := range 150 {
		f.failed, want = append(f.failed, i), append(want, int64(i))
	}
	for i := 150; i < f.n; i++ {
		ev.e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body) VALUES ($1, 'push', '\x7b7d')`, f.delivery(i).GUID)
	}
	s, err := New(Options{Config: baseConfig(), Discoverer: ev.disc, Redeliverer: f, Fencer: ev.fencer, Queue: ev.q,
		Tasks: ev.tq, Metrics: ev.m, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{102, 150} {
		if _, err := s.Sync(ctx, ev.fence, Request{FireAt: &now}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.redelivered, want[:n]) {
			t.Errorf("redelivered %v, want the first %d, one time each", f.redelivered, n)
		}
	}
}
