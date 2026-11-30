package appsync

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/platform/github"
)

// Redelivery settings of Spec 4.2.6 (initial values).
const (
	// MaxRedeliveries stops the step after this many redeliveries (step 5).
	MaxRedeliveries = 100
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
	byGUID := map[string]*guid{}
	err := s.o.Redeliverer.ListDeliveries(ctx, func(page []github.HookDelivery) (bool, error) {
		for _, d := range page {
			if stop(d) {
				return false, nil
			}
			// Step 2: group by guid (the X-GitHub-Delivery value).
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
			if d.Status == github.DeliveryStatusOK {
				g.ok = true
			}
		}
		return true, nil
	})
	if err != nil {
		return 0, err
	}
	if len(byGUID) == 0 {
		return 0, nil
	}
	// Step 3: a GUID is complete with an OK delivery or a webhook_inbox row.
	ids := make([]string, 0, len(byGUID))
	for id := range byGUID {
		ids = append(ids, id)
	}
	if err := fenced(func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, inboxIDsSQL, ids)
		if err != nil {
			return err
		}
		var id string
		_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
			if g := byGUID[id]; g != nil {
				g.ok = true
			}
			return nil
		})
		return err
	}); err != nil {
		return 0, err
	}
	// Step 4: oldest first; one redelivery of each incomplete GUID with the
	// numeric id of its newest delivery.
	list := make([]*guid, 0, len(byGUID))
	for _, g := range byGUID {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].oldest.Equal(list[j].oldest) {
			return list[i].oldest.Before(list[j].oldest)
		}
		return list[i].id < list[j].id
	})
	n := 0
	var last, failedMin time.Time
	window := s.o.Now().Add(-RedeliveryWindow)
	for _, g := range list {
		if n >= MaxRedeliveries {
			break // step 5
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
			if !g.newestAt.Before(window) && (failedMin.IsZero() || g.oldest.Before(failedMin)) {
				failedMin = g.oldest
			}
			continue
		}
		n++
	}
	// Step 5: the delivered_at of the last examined GUID, or, after a
	// failed call, a time just before the oldest delivery of the oldest
	// failed GUID: one microsecond, the precision of timestamptz. That time
	// is later than the old pointer, because step 1 listed only deliveries
	// after it. The GUIDs after it that are complete now are listed again
	// and skipped by step 3.
	pointer := last
	if !failedMin.IsZero() {
		if p := failedMin.Add(-time.Microsecond); p.Before(pointer) {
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
