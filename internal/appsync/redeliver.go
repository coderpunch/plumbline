package appsync

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/platform/github"
)

// Redelivery settings of Spec 4.2.6 (initial values).
const (
	// MaxRedeliveries stops the step after this many redeliveries (step 5).
	MaxRedeliveries = 100
	// maxGUIDs bounds the memory of the list (step 2): one sync keeps at
	// most this many GUIDs without a webhook_inbox row, about 200 bytes for
	// each.
	maxGUIDs = 100_000
	// RedeliveryWindow is the age limit of the first run, while
	// platform.redelivery_after is empty: GitHub keeps deliveries 3 days.
	RedeliveryWindow = 72 * time.Hour
)

// guid is one delivery GUID of the list with its deliveries (step 2).
type guid struct {
	id       string
	oldest   time.Time // delivered_at of the oldest delivery: the sort key of step 4
	newestAt time.Time
	newestID int64 // numeric id of the newest delivery: the redelivery takes it
	ok       bool  // one delivery has the status OK (step 3)
}

// redeliver runs the steps of Spec 4.2.6 after step 9 of a periodic sync
// on GitHub (P1 §4.1, ADR-026, IT-08). It returns the number of
// redeliveries.
func (s *Syncer) redeliver(ctx context.Context, f leader.Fence) (int, error) {
	fenced := func(fn func(pgx.Tx) error) error { return s.o.Fencer.WithFence(ctx, f, fn) }
	var after *time.Time
	if err := fenced(func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, redeliveryAfterSQL).Scan(&after)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil {
		return 0, err
	}
	// Step 1: list newest first; stop at the first delivery that is not
	// later than redelivery_after, or older than 3 days without a value.
	stop := func(d github.HookDelivery) bool {
		if after != nil {
			return !d.DeliveredAt.After(*after)
		}
		return d.DeliveredAt.Before(s.o.Now().Add(-RedeliveryWindow))
	}
	byGUID := map[string]*guid{} // the GUIDs without a webhook_inbox row
	var lastDone time.Time       // the oldest delivery of the last GUID with a row
	left := 0                    // GUIDs that this sync leaves for the next one
	// The next sync must list the deliveries from again on one more time.
	var again time.Time
	listAgain := func(g *guid) {
		if again.IsZero() || g.oldest.Before(again) {
			again = g.oldest
		}
	}
	err := s.o.Redeliverer.ListDeliveries(ctx, func(page []github.HookDelivery) (bool, error) {
		more := true
		ids := make([]string, 0, len(page))
		for _, d := range page {
			if stop(d) {
				more = false
				break
			}
			// Step 2: group by guid (the X-GitHub-Delivery value).
			ids = append(ids, d.GUID)
			g := byGUID[d.GUID]
			if g == nil {
				g = &guid{id: d.GUID, oldest: d.DeliveredAt, newestAt: d.DeliveredAt, newestID: d.ID}
				byGUID[d.GUID] = g
			}
			if d.DeliveredAt.Before(g.oldest) {
				g.oldest = d.DeliveredAt
			}
			if d.DeliveredAt.After(g.newestAt) {
				g.newestAt, g.newestID = d.DeliveredAt, d.ID
			}
			// Step 3: a GUID is complete with an OK delivery or a
			// webhook_inbox row. An OK delivery without a row stays: it
			// completes the older deliveries of its GUID on later pages.
			if d.Status == github.DeliveryStatusOK {
				g.ok = true
			}
		}
		if err := fenced(func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, inboxIDsSQL, ids)
			if err != nil {
				return err
			}
			var id string
			_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
				if g := byGUID[id]; g != nil && g.oldest.After(lastDone) {
					lastDone = g.oldest
				}
				delete(byGUID, id)
				return nil
			})
			return err
		}); err != nil {
			return false, err
		}
		if len(byGUID) > maxGUIDs {
			// GitHub deletes the oldest deliveries first, so the newest
			// GUIDs wait for the next sync: a tenth of the list at once.
			newest := oldestFirst(byGUID)[maxGUIDs-maxGUIDs/10:]
			for _, g := range newest {
				delete(byGUID, g.id)
			}
			listAgain(newest[0])
			left += len(newest)
		}
		return more, nil
	})
	if err != nil {
		return 0, err
	}
	if len(byGUID) == 0 && lastDone.IsZero() {
		return 0, nil
	}
	if left > 0 {
		s.o.Log.Warn("appsync: too many deliveries for one sync, the next sync goes on", "examined", len(byGUID), "left", left)
	}
	// Step 4: oldest first; one redelivery of each incomplete GUID with the
	// numeric id of its newest delivery.
	n := 0
	var last time.Time
	window := s.o.Now().Add(-RedeliveryWindow)
	for _, g := range oldestFirst(byGUID) {
		// Step 5. The next sync lists only later deliveries, so the stop
		// does not split the GUIDs of one time.
		if n >= MaxRedeliveries && g.oldest.After(last) {
			lastDone = last // the complete GUIDs after it are not examined
			break
		}
		last = g.oldest
		if g.ok {
			continue
		}
		if err := s.o.Redeliverer.Redeliver(ctx, g.newestID); err != nil {
			// Design choice: one failed call does not stop the others. A
			// failed call creates no new delivery at GitHub, so step 5
			// keeps the pointer before the oldest delivery of the GUID,
			// and the next sync lists it again. A GUID whose newest
			// delivery is older than the 3-day window of GitHub cannot be
			// redelivered any more: it does not hold the pointer back.
			s.o.Log.Warn("appsync: redelivery failed", "delivery_id", g.id, "error", err)
			if !g.newestAt.Before(window) {
				listAgain(g)
			}
			continue
		}
		n++
	}
	// Step 5: the delivered_at of the last examined GUID, or, after a
	// failed call or with too many GUIDs, a time just before the oldest
	// delivery that the next sync must list again: one microsecond, the
	// precision of timestamptz. That time is not before the old pointer,
	// because step 1 listed only deliveries after it. The GUIDs after it
	// that are complete now are listed again and skipped by step 3.
	pointer := last
	if lastDone.After(pointer) {
		pointer = lastDone
	}
	if !again.IsZero() {
		if p := again.Add(-time.Microsecond); p.Before(pointer) {
			pointer = p
		}
	}
	err = fenced(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, setRedeliverySQL, pointer)
		return err
	})
	if n > 0 {
		s.o.Log.Info("appsync: failed deliveries redelivered", "count", n)
	}
	return n, err
}

// oldestFirst returns the GUIDs in the order of step 4.
func oldestFirst(byGUID map[string]*guid) []*guid {
	list := slices.AppendSeq(make([]*guid, 0, len(byGUID)), maps.Values(byGUID))
	slices.SortFunc(list, func(a, b *guid) int {
		return cmp.Or(a.oldest.Compare(b.oldest), cmp.Compare(a.id, b.id))
	})
	return list
}
