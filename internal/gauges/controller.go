package gauges

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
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
// the process: metrics.Controller.LoseLease clears the vectors, and the
// first apply of the next term sets them again.
type Controller struct {
	m      *metrics.Controller
	tables series
	rate   [3]series // remaining, limit, reset
	hold   series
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

// RateOrg is one organization of the rate-limit refresh: an org row with an
// installation that is enabled, not suspended and not removed.
type RateOrg struct {
	ID             int64
	Name           string // the label org
	InstallationID int64
	HoldUntil      *time.Time // org.rate_hold_until
}

// rateOrgsSQL selects the organizations of the refresh.
const rateOrgsSQL = `SELECT id, name, installation_id, rate_hold_until
  FROM plumbline.org
 WHERE installation_id IS NOT NULL AND enabled AND NOT suspended AND removed_at IS NULL
 ORDER BY id`

// snapshotSQL stores the snapshot of one organization (Spec 6.7: table
// rate_limit_snapshot(org_id, snapshot jsonb, updated_at)).
const snapshotSQL = `INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (org_id) DO UPDATE SET installation_id = EXCLUDED.installation_id,
  snapshot = EXCLUDED.snapshot, updated_at = EXCLUDED.updated_at`

// RateRefresh is the periodic GET /rate_limit snapshot of the controller
// leader (Spec 6.7, EE-013, FR-GOV-003) for the gauges of Spec 10.4.5.
//
// Design choice: the hold of Spec 6.7 and the refresh at dispatch and after
// each job end are milestone M2 (Spec 13.4.4). Version M1 refreshes each
// organization each staleAfter (rateLimits.github.staleAfter), so the gauges
// and the stored snapshot are never older than the stale-after setting.
// plumbline_rate_hold_active shows org.rate_hold_until.
type RateRefresh struct {
	DB      Querier
	Fencer  leader.Fencer
	Limiter platform.RateLimiter
	Gauges  *Controller
	Now     func() time.Time
}

// Run refreshes all organizations once. A failed GET /rate_limit keeps the
// last snapshot and its gauges (Spec 6.7: "the last snapshot stays"); the
// other organizations go on. It returns leader.ErrNotLeader when the fence
// fails, else the first error, after all organizations.
func (r RateRefresh) Run(ctx context.Context, f leader.Fence) error {
	var orgs []RateOrg
	if err := scan(ctx, r.DB, rateOrgsSQL, func(rows pgx.Rows) error {
		var o RateOrg
		if err := rows.Scan(&o.ID, &o.Name, &o.InstallationID, &o.HoldUntil); err != nil {
			return err
		}
		orgs = append(orgs, o)
		return nil
	}); err != nil {
		return err
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	g := r.Gauges
	values := [3]map[string]labeled{{}, {}, {}}
	hold := map[string]labeled{}
	var first error
	for _, o := range orgs {
		v := 0.0
		if o.HoldUntil != nil && o.HoldUntil.After(now()) {
			v = 1
		}
		hold[o.Name] = labeled{values: []string{o.Name}, v: v}
		s, err := r.Limiter.RateLimit(ctx, platform.InstallationRef{ID: o.InstallationID, Account: o.Name})
		if err == nil {
			err = r.store(ctx, f, o, s)
		}
		if err != nil {
			if first == nil {
				first = fmt.Errorf("rate limit of %s: %w", o.Name, err)
			}
			keepLast(g, values, o.Name)
			if ctx.Err() != nil || isNotLeader(err) {
				return err
			}
			continue
		}
		for _, res := range RateResources {
			rr, ok := s.Resources[res]
			if !ok {
				continue
			}
			k := o.Name + "\x00" + res
			lv := []string{o.Name, res}
			values[0][k] = labeled{values: lv, v: float64(rr.Remaining)}
			values[1][k] = labeled{values: lv, v: float64(rr.Limit)}
			values[2][k] = labeled{values: lv, v: float64(rr.Reset)}
		}
	}
	for i := range g.rate {
		g.rate[i].apply(values[i])
	}
	g.hold.apply(hold)
	return first
}

// keepLast copies the last values of the organization into values, so that
// the apply keeps them after a failed refresh.
func keepLast(g *Controller, values [3]map[string]labeled, org string) {
	for i := range g.rate {
		for k, l := range g.rate[i].prev {
			if l.values[0] == org {
				values[i][k] = l
			}
		}
	}
}

func isNotLeader(err error) bool { return errors.Is(err, leader.ErrNotLeader) }

func (r RateRefresh) store(ctx context.Context, f leader.Fence, o RateOrg, s platform.RateLimitSnapshot) error {
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return r.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, snapshotSQL, o.ID, o.InstallationID, body)
		return err
	})
}
