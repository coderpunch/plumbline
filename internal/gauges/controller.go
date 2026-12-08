package gauges

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
)

// TableBytesEvery is the read interval of plumbline_db_table_bytes (Spec
// 10.1.3, Spec 10.4.5: each 10 min, initial).
const TableBytesEvery = 10 * time.Minute

// tableSizeSQL is the size query of Spec 3.9.2, verbatim.
const tableSizeSQL = `SELECT c.relname                              AS table_name,
       pg_total_relation_size(c.oid)          AS total_bytes,
       pg_relation_size(c.oid)                AS heap_bytes,
       pg_indexes_size(c.oid)                 AS index_bytes,
       c.reltuples::bigint                    AS rows_estimate
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'plumbline' AND c.relkind = 'r'
 ORDER BY total_bytes DESC`

// ReadTableBytes returns pg_total_relation_size of each table of the
// schema plumbline (Spec 3.9.2).
func ReadTableBytes(ctx context.Context, q Querier) (map[string]float64, error) {
	out := map[string]float64{}
	err := scan(ctx, q, tableSizeSQL, func(r pgx.Rows) error {
		var name string
		var total, heap, index, rows int64
		if err := r.Scan(&name, &total, &heap, &index, &rows); err != nil {
			return err
		}
		out[name] = float64(total)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Controller sets the gauges of the controller leader. One value lives for
// the process: metrics.Controller.LoseLease clears the vectors and Reset
// clears the series of the last apply; the first apply of the next term sets
// them again. It is safe for concurrent use: the governor of Spec 6.7
// refreshes organizations from several goroutines (internal/governance).
type Controller struct {
	m      *metrics.Controller
	tables series

	mu   sync.Mutex // guards rate and hold
	rate [3]series  // remaining, limit, reset
	hold series
}

// Reset forgets the series of the last apply. The controller role calls it
// at the end of each term, next to metrics.Controller.LoseLease: a later
// term of this process must not export values that it kept from an earlier
// term (the other leader may have stored newer snapshots in between).
func (c *Controller) Reset() {
	c.tables.prev = nil
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold.prev = nil
	for i := range c.rate {
		c.rate[i].prev = nil
	}
}

// NewController returns the setter of the leader gauges of m.
func NewController(m *metrics.Controller) *Controller {
	return &Controller{
		m: m, tables: series{vec: m.DBTableBytes}, hold: series{vec: m.RateHoldActive},
		rate: [3]series{{vec: m.GitHubRateRemaining}, {vec: m.GitHubRateLimit}, {vec: m.GitHubRateReset}},
	}
}

// ApplyTableBytes sets plumbline_db_table_bytes{table}.
func (c *Controller) ApplyTableBytes(sizes map[string]float64) { c.tables.apply(labels1(sizes)) }

// RateResources are the values of the label resource of the rate-limit
// gauges (Spec 10.4.5: core, graphql).
var RateResources = []string{"core", "graphql"}

// SetRateSnapshot sets plumbline_github_rate_remaining, _limit and
// _reset_timestamp_seconds{org,resource} of one organization from a new
// snapshot (Spec 10.4.5: "Last GET /rate_limit value").
func (c *Controller) SetRateSnapshot(org string, s platform.RateLimitSnapshot) {
	values := [3]map[string]labeled{{}, {}, {}}
	setSnapshot(values, org, s)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.rate {
		c.rate[i].setOne(values[i])
	}
}

// SetRateHold sets plumbline_rate_hold_active{org} (Spec 10.4.5: 1 while
// the budget hold applies).
func (c *Controller) SetRateHold(org string, active bool) {
	v := 0.0
	if active {
		v = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold.setOne(map[string]labeled{org: {values: []string{org}, v: v}})
}

// ApplyRateHolds sets plumbline_rate_hold_active{org} for each organization
// of active and deletes the series of the other organizations.
func (c *Controller) ApplyRateHolds(active map[string]bool) {
	values := make(map[string]labeled, len(active))
	for org, on := range active {
		v := 0.0
		if on {
			v = 1
		}
		values[org] = labeled{values: []string{org}, v: v}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold.apply(values)
}

// rateOrgsSQL selects the organizations of the rate-limit gauges: an org
// row with an installation that is enabled, not suspended and not removed,
// with its hold and its stored snapshot of the same installation (Spec 6.7:
// table rate_limit_snapshot(org_id, snapshot jsonb, updated_at)).
const rateOrgsSQL = `SELECT o.name, o.rate_hold_until, s.snapshot
  FROM plumbline.org o
  LEFT JOIN plumbline.rate_limit_snapshot s ON s.org_id = o.id AND s.installation_id = o.installation_id
 WHERE o.installation_id IS NOT NULL AND o.enabled AND NOT o.suspended AND o.removed_at IS NULL
 ORDER BY o.id`

// LoadRate sets the rate-limit gauges of all organizations from the
// database: the stored snapshot of each organization (Spec 6.7: "the last
// snapshot stays") and its hold (org.rate_hold_until after now). It makes
// no GET /rate_limit call: Spec 6.7 has no periodic refresh (design choice
// M2 Q-47); the governor of internal/governance refreshes. An organization
// without a stored snapshot has no snapshot series; a removed organization
// loses its series. Each stored row is written by a leader before it
// changes its gauges, so the row is never older than the values of this
// process.
func (c *Controller) LoadRate(ctx context.Context, q Querier, now time.Time) error {
	values := [3]map[string]labeled{{}, {}, {}}
	hold := map[string]labeled{}
	err := scan(ctx, q, rateOrgsSQL, func(rows pgx.Rows) error {
		var name string
		var until *time.Time
		var body []byte
		if err := rows.Scan(&name, &until, &body); err != nil {
			return err
		}
		v := 0.0
		if until != nil && until.After(now) {
			v = 1
		}
		hold[name] = labeled{values: []string{name}, v: v}
		if body == nil {
			return nil
		}
		var s platform.RateLimitSnapshot
		if err := json.Unmarshal(body, &s); err != nil {
			return fmt.Errorf("stored rate-limit snapshot of %s: %w", name, err)
		}
		setSnapshot(values, name, s)
		return nil
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.rate {
		c.rate[i].apply(values[i])
	}
	c.hold.apply(hold)
	return nil
}

// setSnapshot puts the gauge values of the resources core and graphql of s
// into values.
func setSnapshot(values [3]map[string]labeled, org string, s platform.RateLimitSnapshot) {
	for _, res := range RateResources {
		rr, ok := s.Resources[res]
		if !ok {
			continue
		}
		k := org + "\x00" + res
		lv := []string{org, res}
		values[0][k] = labeled{values: lv, v: float64(rr.Remaining)}
		values[1][k] = labeled{values: lv, v: float64(rr.Limit)}
		values[2][k] = labeled{values: lv, v: float64(rr.Reset)}
	}
}
