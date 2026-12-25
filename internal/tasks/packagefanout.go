package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// PackageFanoutBatch is the number of repositories that one transaction of
// the package-fanout handler enqueues (Spec 7.7 "Package job trigger":
// batches of 500, well inside the task lease of 60 s).
const PackageFanoutBatch = 500

// ErrFanoutLeaseLost is the error of a batch whose checkpoint update found
// no running task of this worker: another worker claimed the task after an
// expired lease (Spec 4.10.3), so the batch rolls back.
var ErrFanoutLeaseLost = errors.New("package-fanout: the task is no longer claimed by this worker")

// fanoutEligibleSQL is the run-time check of the enqueue rule of Spec 4.7.2
// for one batch (Spec 7.7: a repository that is removed, disabled, not
// installed or in a suspended or removed organization is skipped without an
// error). removed_at IS NULL is the state installed (Spec 7.7 "Filter
// semantics").
const fanoutEligibleSQL = `SELECT r.id, r.full_name, o.name
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.id = ANY($1)
   AND r.removed_at IS NULL AND r.enabled
   AND o.removed_at IS NULL AND NOT o.suspended`

// fanoutCheckpointSQL is the checkpoint of Spec 7.7 (Design choice: M5
// Q-36): payload.done = the number of repository IDs of the committed
// batches; it changes exactly one row only while this worker holds the
// task.
const fanoutCheckpointSQL = `UPDATE plumbline.task SET payload = jsonb_set(payload, '{done}', to_jsonb($3::integer))
 WHERE id = $1 AND claimed_by = $2 AND state = 'running'`

// PackageFanoutHandler runs the task package-fanout in plumbline-api (Spec
// 7.7 "Package job trigger", Spec 4.10.2): it enqueues each repository of
// the payload with the reason package-api-request, in batches of
// PackageFanoutBatch repositories, one transaction for each batch with its
// checkpoint. A retry, or a worker that claims the task after an expired
// lease, starts at payload.done, so a repository of a committed batch never
// gets a second job (IT-19).
type PackageFanoutHandler struct {
	// DB opens the batch transactions (*pgxpool.Pool as plumbline_api).
	DB TxBeginner
	// Queue is the enqueue upsert of Spec 3.3.2; the queue layer writes the
	// event job.queued (Spec 7.9).
	Queue queue.Queue
	// Config gives the priorities of Spec 4.6: limits.jobPriorities, the
	// repository rules and the remediate boost settings.
	Config *config.Config
	// JobsEnqueued is plumbline_jobs_enqueued_total with the labels reason
	// and result (the role curried, Spec 10.4); nil counts nothing.
	JobsEnqueued *prometheus.CounterVec
	// Log receives the counts of the run; nil is slog.Default().
	Log *slog.Logger
}

// Handle implements Handler.
func (h PackageFanoutHandler) Handle(ctx context.Context, r Run) error {
	var p PackageFanoutPayload
	if err := Decode(r.Task.Payload, &p); err != nil {
		return Permanent(err)
	}
	if h.DB == nil || h.Queue == nil || h.Config == nil {
		return Permanent(errors.New("package-fanout: the handler is not wired"))
	}
	res, err := rules.NewResolver(h.Config.RepositoryRules)
	if err != nil {
		return fmt.Errorf("package-fanout: repository rules: %w", err)
	}
	log := h.Log
	if log == nil {
		log = slog.Default()
	}
	done := min(max(p.Done, 0), len(p.RepoIDs))
	var total fanoutCounts
	for done < len(p.RepoIDs) {
		end := min(done+PackageFanoutBatch, len(p.RepoIDs))
		c, err := h.batch(ctx, r.Task, p, res, p.RepoIDs[done:end], end)
		if err != nil {
			return err
		}
		h.count(c)
		total.add(c)
		done = end
	}
	log.Info("package-fanout: done", "task_id", r.Task.ID, "repositories", len(p.RepoIDs),
		"inserted", total.inserted, "updated", total.updated, "unchanged", total.unchanged, "skipped", total.skipped)
	return nil
}

// fanoutCounts are the enqueue results of a batch.
type fanoutCounts struct{ inserted, updated, unchanged, skipped int }

func (c *fanoutCounts) add(o fanoutCounts) {
	c.inserted += o.inserted
	c.updated += o.updated
	c.unchanged += o.unchanged
	c.skipped += o.skipped
}

// count writes the results of a committed batch to JobsEnqueued (Spec 7.7:
// each upsert counts with its result).
func (h PackageFanoutHandler) count(c fanoutCounts) {
	if h.JobsEnqueued == nil {
		return
	}
	reason := string(model.ReasonPackageAPIRequest)
	h.JobsEnqueued.WithLabelValues(reason, queue.ChangeInserted).Add(float64(c.inserted))
	h.JobsEnqueued.WithLabelValues(reason, queue.ChangeUpdated).Add(float64(c.updated))
	h.JobsEnqueued.WithLabelValues(reason, queue.ChangeUnchanged).Add(float64(c.unchanged))
}

// batch enqueues the eligible repositories of ids in one transaction and
// sets the checkpoint to doneAfter; it rolls back unless the checkpoint
// changed exactly one row.
func (h PackageFanoutHandler) batch(ctx context.Context, t *queue.Task, p PackageFanoutPayload, res *rules.Resolver, ids []int64, doneAfter int) (fanoutCounts, error) {
	var c fanoutCounts
	tctx, cancel := context.WithTimeout(ctx, queue.WriteTimeout)
	defer cancel()
	err := pgx.BeginFunc(tctx, h.DB, func(tx pgx.Tx) error {
		c = fanoutCounts{}
		type repo struct{ fullName, org string }
		rows, err := tx.Query(tctx, fanoutEligibleSQL, ids)
		if err != nil {
			return err
		}
		eligible := map[int64]repo{}
		for rows.Next() {
			var id int64
			var rp repo
			if err := rows.Scan(&id, &rp.fullName, &rp.org); err != nil {
				rows.Close()
				return err
			}
			eligible[id] = rp
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		reason := model.ReasonPackageAPIRequest
		for _, id := range ids {
			rp, ok := eligible[id]
			if !ok {
				c.skipped++
				continue
			}
			out, err := h.Queue.Enqueue(tctx, tx, queue.EnqueueRequest{
				RepoID:      id,
				Reason:      string(reason),
				Priority:    rules.Priority(h.Config, reason, rp.org, res.Resolve(rp.fullName).PriorityOffset, false),
				RequestedBy: p.RequestedBy,
			})
			if err != nil {
				return err
			}
			switch out.Change {
			case queue.ChangeInserted:
				c.inserted++
			case queue.ChangeUpdated:
				c.updated++
			default:
				c.unchanged++
			}
		}
		tag, err := tx.Exec(tctx, fanoutCheckpointSQL, t.ID, t.ClaimedBy, doneAfter)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFanoutLeaseLost
		}
		return nil
	})
	return c, err
}
