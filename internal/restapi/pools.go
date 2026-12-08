package restapi

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// The pools operation of M3 (Spec 7.4 "Pools").

// Pool is one pool object of Spec 7.4.
type Pool struct {
	Name            string            `json:"name"`
	Queues          []string          `json:"queues"`
	Class           string            `json:"class"`
	Image           string            `json:"image"`
	RenovateVersion *string           `json:"renovateVersion"`
	Exec            bool              `json:"exec"`
	Caps            PoolCaps          `json:"caps"`
	Depot           PoolDepotSwitches `json:"depot"`
	ActiveJobs      []PoolActiveJob   `json:"activeJobs"`
	ConfigCheck     ConfigCheck       `json:"configCheck"`
}

// PoolCaps are the caps of a pool (Spec 7.4).
type PoolCaps struct {
	MaxConcurrentJobs int `json:"maxConcurrentJobs"`
	JobTimeoutMinutes int `json:"jobTimeoutMinutes"`
}

// PoolDepotSwitches are the effective depot switches of a pool (Spec 7.4,
// Spec 6.8).
type PoolDepotSwitches struct {
	KV              string `json:"kv"`
	HTTP            bool   `json:"http"`
	State           bool   `json:"state"`
	MergeConfidence bool   `json:"mergeConfidence"`
}

// PoolActiveJob is one active job of a pool (Spec 7.4). sizeClass is null
// before the state starting, as in the job detail (the change to starting
// writes it, Spec 7.4 "Job detail"); startedAt is null before the start.
type PoolActiveJob struct {
	JobID      string  `json:"jobId"`
	Repository string  `json:"repository"`
	State      string  `json:"state"`
	SizeClass  *string `json:"sizeClass"`
	StartedAt  *Time   `json:"startedAt"`
}

// ConfigCheck is the configuration check of a pool (Spec 7.4, Spec 5.16).
type ConfigCheck struct {
	State          string  `json:"state"`
	ConfigChecksum string  `json:"configChecksum"`
	Message        *string `json:"message"`
	FinishedAt     *Time   `json:"finishedAt"`
}

// The reads of the pools operation (Spec 7.4). The table pool_state comes
// with migration 0002; the API of schema 1 has no such table (Spec 3.2.14),
// so the read checks the table first.
const (
	poolStateExistsSQL = `SELECT to_regclass('plumbline.pool_state') IS NOT NULL`
	poolStateSQL       = `SELECT pool, config_checksum, renovate_version FROM plumbline.pool_state WHERE pool = ANY ($1::text[])`
	poolChecksSQL      = `SELECT pool, config_checksum, state, message, finished_at
  FROM plumbline.pool_check
 WHERE pool = ANY ($1::text[])
 ORDER BY created_at DESC, config_checksum DESC`
	poolActiveJobsSQL = `SELECT j.pool, j.id::text, r.full_name, j.state, j.size_class, j.started_at
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
 WHERE j.state <> 'pending' AND j.pool = ANY ($1::text[])
 ORDER BY j.claimed_at, j.id`
)

// poolStateRow is one pool_state row.
type poolStateRow struct {
	checksum string
	version  *string
}

// poolCheckRow is one pool_check row.
type poolCheckRow struct {
	sum, state string
	message    *string
	finishedAt *time.Time
}

// poolReads are the database rows of the answer, read in one snapshot.
type poolReads struct {
	hasState bool
	state    map[string]poolStateRow
	checks   map[string][]poolCheckRow // by pool, the newest row first
	active   map[string][]PoolActiveJob
}

func readPools(ctx context.Context, tx pgx.Tx, names []string) (*poolReads, error) {
	r := &poolReads{state: map[string]poolStateRow{}, checks: map[string][]poolCheckRow{},
		active: map[string][]PoolActiveJob{}}
	if err := tx.QueryRow(ctx, poolStateExistsSQL).Scan(&r.hasState); err != nil {
		return nil, err
	}
	if r.hasState {
		rows, err := tx.Query(ctx, poolStateSQL, names)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var pool string
			var s poolStateRow
			if err := rows.Scan(&pool, &s.checksum, &s.version); err != nil {
				rows.Close()
				return nil, err
			}
			r.state[pool] = s
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, poolChecksSQL, names)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var pool string
		var c poolCheckRow
		if err := rows.Scan(&pool, &c.sum, &c.state, &c.message, &c.finishedAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.checks[pool] = append(r.checks[pool], c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, poolActiveJobsSQL, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pool string
		var j PoolActiveJob
		var started *time.Time
		if err := rows.Scan(&pool, &j.JobID, &j.Repository, &j.State, &j.SizeClass, &started); err != nil {
			return nil, err
		}
		j.StartedAt = timePtr(started)
		r.active[pool] = append(r.active[pool], j)
	}
	return r, rows.Err()
}

// configCheck is the field configCheck of Spec 7.4 for one pool. With a
// pool_state row, the checksum is pool_state.config_checksum and the state
// comes from the pool_check row of that checksum, else pending. Without a
// pool_state row (also on a database of schema 1), the newest pool_check
// row of the pool decides, and without one the checksum is "" and the
// state pending (M3 critic addition C-13: configChecksum is never null).
//
// Design choice: a pool_state row that the image check wrote before the
// first checksum has the checksum "" (the column is NOT NULL); it answers
// "" and pending, as a pool whose checksum the controller cannot compute.
func (r *poolReads) configCheck(pool string) ConfigCheck {
	checks := r.checks[pool]
	if s, ok := r.state[pool]; ok {
		for _, c := range checks {
			if c.sum == s.checksum {
				return ConfigCheck{State: c.state, ConfigChecksum: c.sum, Message: c.message, FinishedAt: timePtr(c.finishedAt)}
			}
		}
		return ConfigCheck{State: string(model.PoolCheckPending), ConfigChecksum: s.checksum}
	}
	if len(checks) > 0 {
		c := checks[0]
		return ConfigCheck{State: c.state, ConfigChecksum: c.sum, Message: c.message, FinishedAt: timePtr(c.finishedAt)}
	}
	return ConfigCheck{State: string(model.PoolCheckPending), ConfigChecksum: ""}
}

// poolOf is the pool object of Spec 7.4 for one pool of the configuration.
//
// Design choice: a configuration that the loader did not fill (the tests
// build one by hand) gets the defaults of Spec 9.2 here: class
// limits.defaultClass, maxConcurrentJobs limits.clusterMaxJobs and
// jobTimeoutMinutes limits.jobTimeoutMinutes.
func poolOf(cfg *config.Config, p config.Pool, r *poolReads) Pool {
	out := Pool{
		Name: p.Name, Queues: p.Queues, Class: p.Class, Image: p.Image, Exec: p.IsExecPool(),
		Caps:        PoolCaps{MaxConcurrentJobs: p.MaxConcurrentJobs, JobTimeoutMinutes: p.JobTimeoutMinutes},
		ActiveJobs:  r.active[p.Name],
		ConfigCheck: r.configCheck(p.Name),
	}
	if out.Queues == nil {
		out.Queues = []string{}
	}
	if out.Class == "" {
		out.Class = cfg.Limits.DefaultClass
	}
	if out.Caps.MaxConcurrentJobs == 0 {
		out.Caps.MaxConcurrentJobs = cfg.Limits.ClusterMaxJobs
	}
	if out.Caps.JobTimeoutMinutes == 0 {
		out.Caps.JobTimeoutMinutes = cfg.Limits.JobTimeoutMinutes
	}
	if out.ActiveJobs == nil {
		out.ActiveJobs = []PoolActiveJob{}
	}
	d := cfg.EffectiveDepot(p)
	out.Depot = PoolDepotSwitches{KV: d.KV, HTTP: d.HTTP, State: d.State, MergeConfidence: d.MergeConfidence}
	if s, ok := r.state[p.Name]; ok {
		out.RenovateVersion = s.version
	}
	return out
}

// listPools is GET /plumbline/v1/pools (Spec 7.4): 200 with one object for
// each pool of the configuration, in the order of the YAML file; no
// parameters and no cursor. activeJobs are the jobs that the pool claimed
// (states claimed to finishing), by claimedAt, then by jobId.
// renovateVersion comes from the pool_state row of the pool, else null.
func (h *Handler) listPools(c *call) error {
	out, err := h.pools(c)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// pools reads the pools of listPools: the core of the REST operation and
// of the Queues and pools screen of the UI (M4 Q-1).
func (h *Handler) pools(c *call) ([]Pool, error) {
	names := make([]string, 0, len(h.cfg.Pools))
	for _, p := range h.cfg.Pools {
		names = append(names, p.Name)
	}
	ctx := c.ctx()
	var r *poolReads
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		r, err = readPools(ctx, tx, names)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]Pool, 0, len(h.cfg.Pools))
	for _, p := range h.cfg.Pools {
		out = append(out, poolOf(h.cfg, p, r))
	}
	return out, nil
}
