package pkgindex

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
)

// Options are the dependencies of the Indexer.
type Options struct {
	// Config gives the switches api.enableReporting and
	// api.betaPackagesEnabled and pools[].packageIndex (Spec 7.7 "Index
	// writes"). Without a configuration the Indexer writes nothing.
	Config *config.Config
	Log    *slog.Logger
}

// Indexer is the index writer of step 8 of Spec 7.6 (Spec 7.7 "Index
// writes", EE-156, U-30). It implements ingest.PackageIndexer.
type Indexer struct {
	o Options
}

// NewIndexer returns the index writer.
func NewIndexer(o Options) *Indexer {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Indexer{o: o}
}

// warnings has one entry for each rule that a value of the write fails: the
// number of these values and the place of the first one.
//
// Spec 7.7 "Index writes". Design decision, ADR-040: a hostile report can
// fail a check for each of 100000 dependencies, so the log has one line for
// each rule and none for each value.
type warnings struct {
	byRule map[string]*warning
	list   []*warning
}

type warning struct {
	rule, first string
	count       int
}

func (ws *warnings) add(where, rule string) {
	w := ws.byRule[rule]
	if w == nil {
		if ws.byRule == nil {
			ws.byRule = map[string]*warning{}
		}
		w = &warning{rule: rule, first: where}
		ws.byRule[rule] = w
		ws.list = append(ws.list, w)
	}
	w.count++
}

func (ws *warnings) write(log *slog.Logger) {
	for _, w := range ws.list {
		log.Warn("package index: "+w.rule, "count", w.count, "first", w.first)
	}
}

// Batch sizes of the INSERTs (Spec 7.7: batched INSERT ... RETURNING id).
// A batch of usages ends at usageBatch usages, at targetBatch update
// targets or at batchBytes bytes of values, whichever comes first; a batch
// of update targets ends at targetBatch targets or batchBytes bytes.
//
// Spec 7.6 step 2 and Spec 10.2.5 (ADR-037): the bytes bound the statement that
// pgx encodes for one batch. The values are the strings of the report
// entry, but the package file and the manager of each usage repeat for
// each dependency of a file, so 1000 usages could reach about 40 MiB of
// statement text without it.
//
// Design decision, ADR-040: pgx holds a statement two times when it sends
// it, and up to 4 times while its buffers grow. Batches of 4 MiB of values
// took 21 MiB, those of 1.5 MiB stay below the 8 MiB of step 8.
const (
	usageBatch  = 1000
	targetBatch = 5000
	batchBytes  = 3 << 19 // 1.5 MiB
)

// lockSQL locks the repo row (the ingest repository lock, FOR NO KEY
// UPDATE) and reads its state. The lock serializes the write with the
// removal of App Sync (Spec 7.7 "Index writes").
const lockSQL = `SELECT state FROM plumbline.repo WHERE id = $1 FOR NO KEY UPDATE`

// replaceSQL deletes all usages of the repository; the foreign key deletes
// their update targets (Spec 3.2.11). The write replaces all rows of the
// repository in its transaction (U-30).
const replaceSQL = `DELETE FROM plumbline.package_usage WHERE repo_id = $1`

// insertUsagesSQL inserts one batch of usages and returns their identity
// IDs.
//
// Design choice: the rows come from unnest WITH ORDINALITY ordered by the
// ordinal, and RETURNING gives the IDs. PostgreSQL assigns the identity of
// each row when the row is inserted, in the order of the ORDER BY, and the
// session draws the values of the sequence in increasing order. Thus the
// i-th smallest returned ID is the ID of the i-th row of the batch (the
// "sorted sentinel" form of an identity column that SQLAlchemy also uses
// for its batched INSERT ... RETURNING on PostgreSQL). COPY cannot return
// the IDs that package_update_target needs (Spec 7.7).
const insertUsagesSQL = `
INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type,
       dep_name, package_name, datasource, registry_url, current_value, current_digest, locked_version,
       source_url, abandoned, deprecated, deprecation_message, skip_reason, replacement_name, indexed_at)
SELECT $1, $2, $3, t.package_file, t.manager, t.dep_type, t.dep_name, t.package_name, t.datasource,
       t.registry_url, t.current_value, t.current_digest, t.locked_version, t.source_url, t.abandoned,
       t.deprecated, t.deprecation_message, t.skip_reason, t.replacement_name, $4
  FROM unnest($5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[],
              $12::text[], $13::text[], $14::text[], $15::text[], $16::bool[], $17::bool[], $18::text[],
              $19::text[], $20::text[])
       WITH ORDINALITY AS t (package_file, manager, dep_type, dep_name, package_name, datasource,
                             registry_url, current_value, current_digest, locked_version, source_url,
                             abandoned, deprecated, deprecation_message, skip_reason, replacement_name, ord)
 ORDER BY t.ord
RETURNING id`

// insertTargetsSQL inserts one batch of update targets.
const insertTargetsSQL = `
INSERT INTO plumbline.package_update_target (usage_id, ordinal, update_type, to_version, to_digest,
       to_value, branch_name, pr_number, branch_state, indexed_at)
SELECT t.usage_id, t.ordinal, t.update_type, t.to_version, t.to_digest, t.to_value, t.branch_name,
       t.pr_number, t.branch_state, $1
  FROM unnest($2::bigint[], $3::smallint[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[],
              $9::integer[], $10::text[])
       AS t (usage_id, ordinal, update_type, to_version, to_digest, to_value, branch_name, pr_number,
             branch_state)`

// Index implements ingest.PackageIndexer: it replaces the package index rows
// of the repository in the transaction tx of the ingest if the conditions
// of Spec 7.7 "Index writes" are true. A false condition writes nothing,
// and the rows of the last indexed scan stay. A value of the report that
// fails its check never stops the transaction; only a database error is an
// error.
func (x *Indexer) Index(ctx context.Context, tx pgx.Tx, in IndexInput) error {
	log := x.o.Log.With("job_id", in.JobID.String(), "attempt", in.Attempt, "repo_id", in.RepoID)
	if !x.conditions(in, log) {
		return nil
	}
	if in.BaseBranch == "" || !pullreq.ValidBranch(in.BaseBranch) {
		log.Warn("package index: the report has no base branch; the index is not written")
		return nil
	}
	if in.PackageFiles == nil {
		// Design choice: no packageFiles (absent, null, or not a JSON
		// object, for which the ingest wrote a warning) keeps the rows of
		// the last indexed scan; an empty object deletes them.
		log.Info("package index: the report has no packageFiles; the index is not written")
		return nil
	}
	var state string
	if err := tx.QueryRow(ctx, lockSQL, in.RepoID).Scan(&state); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("package index: locking the repository: %w", err)
	}
	if state != "installed" {
		log.Info("package index: the repository is not installed; the index is not written")
		return nil
	}
	if _, err := tx.Exec(ctx, replaceSQL, in.RepoID); err != nil {
		return fmt.Errorf("package index: deleting the rows: %w", err)
	}
	b := &batch{ctx: ctx, q: tx, repoID: in.RepoID, jobID: in.JobID, base: in.BaseBranch, now: in.Now.UTC()}
	var ws warnings
	err := mapPackageFiles(in.PackageFiles, in.Branches, ws.add, b.add)
	if err == nil {
		err = b.flush()
	}
	ws.write(log)
	if err != nil {
		return fmt.Errorf("package index: %w", err)
	}
	return nil
}

// conditions are the conditions of Spec 7.7 "Index writes": the Reporting
// and the Packages switch (api.enabled is not a condition), exit 0 with a
// cli_result of a run without an error, and pools[].packageIndex of the
// pool of the job. A dry-run attempt writes the index (Spec 7.7). A pool
// that is not in the configuration writes nothing, with a warning.
func (x *Indexer) conditions(in IndexInput, log *slog.Logger) bool {
	cfg := x.o.Config
	if cfg == nil || !cfg.API.EnableReporting || !cfg.API.BetaPackagesEnabled {
		return false
	}
	if in.ExitCode == nil || *in.ExitCode != 0 || in.CLIResult == nil || !cliResults[*in.CLIResult] {
		return false
	}
	i := slices.IndexFunc(cfg.Pools, func(p config.Pool) bool { return p.Name == in.Pool })
	if i < 0 {
		log.Warn("package index: the pool of the job is not in the configuration; the index is not written",
			"pool", in.Pool)
		return false
	}
	return cfg.Pools[i].PackageIndex
}

// batch collects the usages of the write and inserts them in batches
// (usageBatch, targetBatch, batchBytes) after the DELETE of the rows of the
// repository (U-30).
type batch struct {
	ctx           context.Context
	q             Querier
	repoID        int64
	jobID         uuid.UUID
	base          string
	now           time.Time
	rows          []usageRow
	targets, size int
}

// add takes one usage and inserts the batch when it is full.
func (b *batch) add(r usageRow) error {
	b.rows = append(b.rows, r)
	b.targets += len(r.targets)
	b.size += r.bytes()
	if len(b.rows) == usageBatch || b.targets >= targetBatch || b.size >= batchBytes {
		return b.flush()
	}
	return nil
}

// flush inserts the usages of the batch and then their update targets.
func (b *batch) flush() error {
	if len(b.rows) == 0 {
		return nil
	}
	ids, err := insertUsages(b.ctx, b.q, b.repoID, b.jobID, b.base, b.now, b.rows)
	if err != nil {
		return err
	}
	var tb targets
	for i, id := range ids {
		for ord, t := range b.rows[i].targets {
			tb.add(id, int16(ord), t)
			if tb.len() == targetBatch || tb.size >= batchBytes {
				if err := tb.insert(b.ctx, b.q, b.now); err != nil {
					return err
				}
				tb = targets{}
			}
		}
	}
	if err := tb.insert(b.ctx, b.q, b.now); err != nil {
		return err
	}
	clear(b.rows) // the rows hold strings of the report entry
	b.rows, b.targets, b.size = b.rows[:0], 0, 0
	return nil
}

// insertUsages inserts one batch and returns the ID of each row, in the
// order of the batch (see insertUsagesSQL).
func insertUsages(ctx context.Context, tx Querier, repoID int64, jobID uuid.UUID, base string, now time.Time,
	batch []usageRow) ([]int64, error) {
	n := len(batch)
	var (
		file, manager, depType, name, ds, reg                    = make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
		depName, curVal, curDigest, locked, source, msg, skip, r = make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n)
		abandoned, deprecated                                    = make([]*bool, n), make([]*bool, n)
	)
	for i, u := range batch {
		file[i], manager[i], depType[i], name[i], ds[i], reg[i] = u.packageFile, u.manager, u.depType, u.packageName, u.datasource, u.registryURL
		depName[i], curVal[i], curDigest[i], locked[i] = u.depName, u.currentValue, u.currentDigest, u.lockedVersion
		source[i], msg[i], skip[i], r[i] = u.sourceURL, u.deprecationMessage, u.skipReason, u.replacement
		abandoned[i], deprecated[i] = u.abandoned, u.deprecated
	}
	res, err := tx.Query(ctx, insertUsagesSQL, repoID, jobID, base, now, file, manager, depType, depName, name,
		ds, reg, curVal, curDigest, locked, source, abandoned, deprecated, msg, skip, r)
	if err != nil {
		return nil, fmt.Errorf("inserting the usages: %w", err)
	}
	ids, err := pgx.CollectRows(res, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("inserting the usages: %w", err)
	}
	if len(ids) != n {
		return nil, fmt.Errorf("inserting the usages: %d IDs for %d rows", len(ids), n)
	}
	slices.Sort(ids)
	return ids, nil
}

// targets is one batch of update targets in column form; size is the
// number of bytes of its values.
type targets struct {
	usage                             []int64
	ordinal                           []int16
	updateType, toVersion, toDig, val []*string
	branch, state                     []string
	pr                                []*int32
	size                              int
}

func (b *targets) len() int { return len(b.usage) }

func (b *targets) add(usage int64, ord int16, t targetRow) {
	b.usage = append(b.usage, usage)
	b.ordinal = append(b.ordinal, ord)
	b.updateType = append(b.updateType, t.updateType)
	b.toVersion = append(b.toVersion, t.toVersion)
	b.toDig = append(b.toDig, t.toDigest)
	b.val = append(b.val, t.toValue)
	b.branch = append(b.branch, t.branchName)
	b.pr = append(b.pr, t.prNumber)
	b.state = append(b.state, t.state)
	b.size += t.bytes()
}

func (b *targets) insert(ctx context.Context, tx Querier, now time.Time) error {
	if b.len() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, insertTargetsSQL, now, b.usage, b.ordinal, b.updateType, b.toVersion, b.toDig,
		b.val, b.branch, b.pr, b.state); err != nil {
		return fmt.Errorf("inserting the update targets: %w", err)
	}
	return nil
}
