package pkgindex

import (
	"context"
)

// DeleteBatch is the largest number of package_usage rows of one
// DeleteRepos call. App Sync deletes the rows of removed repositories in
// batches of 1000 usages, each in its own short fenced transaction (Spec
// 7.7 "Index writes", ADR-039, Spec 3.4.3; Design choice: M5 Q-20).
const DeleteBatch = 1000

// deleteReposSQL deletes at most $2 usages of the repositories $1; the
// foreign key ON DELETE CASCADE deletes their update targets (Spec 3.2), so
// one statement deletes at most $2 usages and their at most 1000 targets
// each (Spec 7.7 caps). The roles plumbline-controller (App Sync) and
// plumbline-api have SELECT (id, repo_id) and DELETE on package_usage (Spec
// 3.5).
//
// Design choice: the subquery has no ORDER BY. The index package_usage_repo
// then gives the first $2 rows and the scan stops; an ORDER BY id would
// sort all rows of the repositories at each batch. The order of the rows
// does not matter, because the caller repeats the call until it deletes no
// row.
const deleteReposSQL = `DELETE FROM plumbline.package_usage
 WHERE id IN (SELECT id FROM plumbline.package_usage WHERE repo_id = ANY($1::bigint[]) LIMIT $2)`

// DeleteRepos deletes one batch of at most DeleteBatch package_usage rows,
// and with them their package_update_target rows, of the repositories
// repoIDs, and returns the number of deleted usages. App Sync calls it
// after it removes repositories, once per fenced transaction, until it
// returns 0 (Spec 7.7 "Index writes", Spec 3.6.2, ADR-039; Design choice:
// M5 Q-20). No ID is a no-op. The number of IDs is not capped: the batch
// counts usages, so one statement never holds the locks of a whole
// installation.
func DeleteRepos(ctx context.Context, q Querier, repoIDs []int64) (int64, error) {
	if len(repoIDs) == 0 {
		return 0, nil
	}
	tag, err := q.Exec(ctx, deleteReposSQL, repoIDs, DeleteBatch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
