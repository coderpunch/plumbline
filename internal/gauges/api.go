// Package gauges computes the gauges of Spec 10.4 that come from the
// database or from GitHub, not from an event in the code (D-7):
//
//   - plumbline-api: the queue gauges plumbline_queue_size,
//     plumbline_queue_max_wait, plumbline_worker_queue_size,
//     plumbline_worker_queue_max_wait, plumbline_worker_queue_pools,
//     plumbline_repositories, plumbline_task_queue_size and
//     plumbline_ui_sessions (Spec 10.4.4);
//   - the plumbline-controller leader: plumbline_db_table_bytes (Spec
//     10.4.5, Spec 3.9.2) and the GitHub rate-limit snapshots
//     plumbline_github_rate_remaining, plumbline_github_rate_limit,
//     plumbline_github_rate_reset_timestamp_seconds and
//     plumbline_rate_hold_active (Spec 10.4.5, Spec 6.7).
//
// Each Read function only reads; the Apply methods set the gauges and
// delete the series of label sets that are gone, so a scrape never sees an
// empty vector between two refreshes.
package gauges

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
)

// Querier is the read side of a database pool (*pgxpool.Pool, pgx.Tx).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// QueueTypes are the values of the labels queue_type and schedule (Spec
// 10.4.7, EE-035). Each gauge with one of these labels has a series for
// each value, also with the value 0.
var QueueTypes = []string{"schedule-all", "schedule-hot", "schedule-cold", "schedule-capped", "requested"}

// The values of the label status of plumbline_worker_queue_size (Spec 10.4.4).
const (
	StatusPending = "pending"
	StatusRunning = "running"
)

// API is one read of the queue gauges of plumbline-api (Spec 10.4.4).
type API struct {
	QueueSize     map[string]float64    // queue_type
	QueueMaxWait  map[string]float64    // queue_type
	WorkerSize    map[[3]string]float64 // queue, schedule, status
	WorkerMaxWait map[[2]string]float64 // queue, schedule
	WorkerPools   map[string]float64    // queue
	Repositories  map[string]float64    // status
	TaskQueue     map[[2]string]float64 // type, executor
	UISessions    float64               // plumbline_ui_sessions
}

// jobsSQL groups the active queue entries by queue, reason and status. The
// queue of a pending entry is its effective queue now; the queue of an
// active entry is the queue at the claim (Spec 4.8.1, U-24, as in the queue
// list of Spec 7.3).
const jobsSQL = `SELECT CASE WHEN j.state = 'pending' THEN coalesce(eq.queue_name, 'main') ELSE j.queue_at_dequeue END,
       j.reason, j.state = 'pending',
       count(*)::float8,
       coalesce(extract(epoch FROM now() - min(j.added_at)), 0)::float8
  FROM plumbline.job j
  LEFT JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id
 GROUP BY 1, 2, 3`

// queuesSQL gives the worker queues (Spec 3.2.5); main is a row.
const queuesSQL = `SELECT name FROM plumbline.worker_queue`

// reposSQL counts the installed repositories by status, with the internal
// status new (Spec 10.4.4, EE-080).
//
// Design choice: a removed repository is not a repository of the
// installation any more, so it does not count.
const reposSQL = `SELECT status, count(*)::float8 FROM plumbline.repo WHERE state = 'installed' GROUP BY status`

// tasksSQL counts the tasks that wait (Spec 10.4.4: state pending, also
// with a not_before in the future).
const tasksSQL = `SELECT type, executor, count(*)::float8 FROM plumbline.task WHERE state = 'pending' GROUP BY type, executor`

// uiSessionsSQL counts the sessions that did not expire
// (plumbline_ui_sessions, Spec 10.4.4; M4 critic C-3). The task
// session-expire deletes expired rows only each day (Spec 8.5).
const uiSessionsSQL = `SELECT count(*)::float8 FROM plumbline.ui_session WHERE expires_at > now()`

// ReadAPI reads the queue gauges. poolQueues are the queues of each pool of
// the YAML file (pools[].queues), for plumbline_worker_queue_pools.
//
// Design choice: plumbline_queue_size and plumbline_queue_max_wait count
// the pending entries, as the EE queue (EE-201, EE-202): an active job has
// left the queue. plumbline_worker_queue_size has both statuses; an active
// entry in any state after the claim has the status running.
func ReadAPI(ctx context.Context, q Querier, poolQueues [][]string) (API, error) {
	a := API{
		QueueSize: map[string]float64{}, QueueMaxWait: map[string]float64{},
		WorkerSize: map[[3]string]float64{}, WorkerMaxWait: map[[2]string]float64{},
		WorkerPools: map[string]float64{}, Repositories: map[string]float64{}, TaskQueue: map[[2]string]float64{},
	}
	for _, t := range QueueTypes {
		a.QueueSize[t], a.QueueMaxWait[t] = 0, 0
	}
	var queues []string
	if err := scan(ctx, q, queuesSQL, func(r pgx.Rows) error {
		var name string
		if err := r.Scan(&name); err != nil {
			return err
		}
		queues = append(queues, name)
		return nil
	}); err != nil {
		return API{}, err
	}
	for _, pq := range poolQueues {
		for _, name := range pq {
			if name != config.QueueAll && !slices.Contains(queues, name) {
				queues = append(queues, name)
			}
		}
	}
	for _, name := range queues {
		a.WorkerPools[name] = 0
		for _, t := range QueueTypes {
			a.WorkerSize[[3]string{name, t, StatusPending}] = 0
			a.WorkerSize[[3]string{name, t, StatusRunning}] = 0
			a.WorkerMaxWait[[2]string{name, t}] = 0
		}
	}
	// A pool counts at most once for each queue; a pool with all serves
	// every queue (Spec 9.2 pools[].queues, Spec 9.6, ADR-004).
	for _, pq := range poolQueues {
		if slices.Contains(pq, config.QueueAll) {
			for _, name := range queues {
				a.WorkerPools[name]++
			}
			continue
		}
		for _, name := range uniq(pq) {
			a.WorkerPools[name]++
		}
	}
	if err := scan(ctx, q, jobsSQL, func(r pgx.Rows) error {
		var queue, reason string
		var pending bool
		var n, wait float64
		if err := r.Scan(&queue, &reason, &pending, &n, &wait); err != nil {
			return err
		}
		qt := model.Reason(reason).MetricQueueType()
		if !pending {
			a.WorkerSize[[3]string{queue, qt, StatusRunning}] += n
			return nil
		}
		a.QueueSize[qt] += n
		a.QueueMaxWait[qt] = max(a.QueueMaxWait[qt], wait)
		a.WorkerSize[[3]string{queue, qt, StatusPending}] += n
		k := [2]string{queue, qt}
		a.WorkerMaxWait[k] = max(a.WorkerMaxWait[k], wait)
		return nil
	}); err != nil {
		return API{}, err
	}
	for _, s := range model.RepoStatuses {
		a.Repositories[string(s)] = 0
	}
	if err := scan(ctx, q, reposSQL, func(r pgx.Rows) error {
		var status string
		var n float64
		if err := r.Scan(&status, &n); err != nil {
			return err
		}
		a.Repositories[status] = n
		return nil
	}); err != nil {
		return API{}, err
	}
	for _, t := range model.TaskTypes {
		for _, e := range model.TaskExecutors {
			a.TaskQueue[[2]string{string(t), string(e)}] = 0
		}
	}
	if err := scan(ctx, q, tasksSQL, func(r pgx.Rows) error {
		var typ, executor string
		var n float64
		if err := r.Scan(&typ, &executor, &n); err != nil {
			return err
		}
		a.TaskQueue[[2]string{typ, executor}] = n
		return nil
	}); err != nil {
		return API{}, err
	}
	if err := scan(ctx, q, uiSessionsSQL, func(r pgx.Rows) error { return r.Scan(&a.UISessions) }); err != nil {
		return API{}, err
	}
	return a, nil
}

// APIGauges sets the queue gauges of plumbline-api from each read.
type APIGauges struct {
	m    *metrics.API
	sets map[*prometheus.GaugeVec]*series
}

// NewAPIGauges returns the setter of the queue gauges of m.
func NewAPIGauges(m *metrics.API) *APIGauges {
	return &APIGauges{m: m, sets: map[*prometheus.GaugeVec]*series{}}
}

// Apply sets the gauges to the values of a and deletes the series that a
// no longer has (for example a deleted worker queue).
func (g *APIGauges) Apply(a API) {
	g.set(g.m.QueueSize, labels1(a.QueueSize))
	g.set(g.m.QueueMaxWait, labels1(a.QueueMaxWait))
	g.set(g.m.WorkerQueuePools, labels1(a.WorkerPools))
	g.set(g.m.Repositories, labels1(a.Repositories))
	g.set(g.m.WorkerQueueSize, labelsN(a.WorkerSize))
	g.set(g.m.WorkerQueueMaxWait, labelsN(a.WorkerMaxWait))
	g.set(g.m.TaskQueueSize, labelsN(a.TaskQueue))
	if g.m.UISessions != nil {
		g.m.UISessions.Set(a.UISessions)
	}
}

func (g *APIGauges) set(vec *prometheus.GaugeVec, values map[string]labeled) {
	s := g.sets[vec]
	if s == nil {
		s = &series{vec: vec}
		g.sets[vec] = s
	}
	s.apply(values)
}

// RunEvery calls fn at once and then each interval until ctx ends.
func RunEvery(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func uniq(vs []string) []string {
	out := slices.Clone(vs)
	slices.Sort(out)
	return slices.Compact(out)
}

func scan(ctx context.Context, q Querier, sql string, row func(pgx.Rows) error, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
