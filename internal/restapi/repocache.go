package restapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// extRepoPrefix is the prefix of the repository paths of the extension API
// (Spec 7.4).
const extRepoPrefix = "/plumbline/v1/repos/"

// matchExtRepoRoute matches /plumbline/v1/repos/{orgRepo}/-/<tail>. As
// matchRepoRoute, the parameter is the escaped path; the handler splits it
// with SplitOrgRepo after the switch and the authentication steps.
func matchExtRepoRoute(tail string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, extRepoPrefix)
		if !ok {
			return nil, false
		}
		_, after, found := strings.Cut(rest, "/-/")
		if !found || after != tail {
			return nil, false
		}
		return []string{p}, true
	}
}

// RollbackResponse is the 200 answer of the roll back (Spec 7.4).
// CurrentGeneration is null when no copy is left.
type RollbackResponse struct {
	DeletedGeneration int64  `json:"deletedGeneration"`
	CurrentGeneration *int64 `json:"currentGeneration"`
}

// DeletedResponse is the 200 answer of the repository cache delete
// (Spec 7.4): {"deleted": <count>}, also for 0.
type DeletedResponse struct {
	Deleted int64 `json:"deleted"`
}

// The SQL of the two repository cache operations (Spec 7.4, Spec 3.8.4
// data-safety rule 1).
const (
	// repoLockSQL locks the repo row first, so that a roll back or a delete
	// and an upload of the same repository run one after the other: the
	// insert of an upload takes FOR KEY SHARE on the row through the
	// foreign key (Spec 3.8.4, ADR-036).
	repoLockSQL = `SELECT id FROM plumbline.repo WHERE id = $1 FOR UPDATE`
	// rollbackSQL deletes the newest generation.
	rollbackSQL = `DELETE FROM plumbline.repo_cache
 WHERE repo_id = $1
   AND generation = (SELECT max(generation) FROM plumbline.repo_cache WHERE repo_id = $1)
RETURNING generation`
	currentGenerationSQL = `SELECT max(generation) FROM plumbline.repo_cache WHERE repo_id = $1`
	deleteCacheSQL       = `DELETE FROM plumbline.repo_cache WHERE repo_id = $1`
)

// MessageRepoNotInDatabase is the 404 of the repository cache operations
// for a repository that the database does not have (Spec 7.4).
const MessageRepoNotInDatabase = "the database has no repository with this name"

// repoCacheTx runs fn for the repository of the path in one transaction,
// after the lock of its repo row (Spec 7.4). A repository that the database
// does not have gets 404 repo-not-installed with the audit target in the
// spelling of the request, or NULL for a name that no repo row can have
// (Spec 8.3); a removed repository and a repository of a
// suspended installation are accepted (Spec 7.4, design decision ADR-036).
// The audit target is repo:<stored full_name> for every answer of a
// repository that the database has, a 404 repo-cache-not-found included
// (Spec 8.3, ADR-036).
func (h *Handler) repoCacheTx(c *call, fn func(ctx context.Context, tx pgx.Tx, repoID int64) error) error {
	orgRepo, _, err := SplitOrgRepo(c.params[0], extRepoPrefix)
	if err != nil {
		return err
	}
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		ref, err := lookupRepo(ctx, tx, orgRepo)
		if err != nil {
			return err
		}
		if ref == nil {
			if storableRepoName(orgRepo) {
				c.target = "repo:" + orgRepo
			}
			return apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInDatabase)
		}
		c.target = "repo:" + ref.FullName
		var id int64
		if err := tx.QueryRow(ctx, repoLockSQL, ref.ID).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInDatabase)
			}
			return err
		}
		return fn(ctx, tx, ref.ID)
	})
}

// rollbackRepoCache is POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback
// (Spec 7.4, Spec 6.2): it deletes the newest repo_cache generation in one
// transaction; the previous copy is then the current copy. No stored copy
// gets 404 repo-cache-not-found. The audit row repo-cache.rollback with
// the detail deletedGeneration commits with the delete (Spec 8.3).
func (h *Handler) rollbackRepoCache(c *call) error {
	var res RollbackResponse
	err := h.repoCacheTx(c, func(ctx context.Context, tx pgx.Tx, repoID int64) error {
		if err := tx.QueryRow(ctx, rollbackSQL, repoID).Scan(&res.DeletedGeneration); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apierr.New(apierr.CodeRepoCacheNotFound, "the repository has no stored repository cache")
			}
			return err
		}
		if err := tx.QueryRow(ctx, currentGenerationSQL, repoID).Scan(&res.CurrentGeneration); err != nil {
			return err
		}
		return h.audit(ctx, tx, c, auditOK, map[string]any{"deletedGeneration": res.DeletedGeneration})
	})
	if err != nil {
		return err
	}
	apierr.WriteJSON(c.w, http.StatusOK, res)
	return nil
}

// deleteRepoCache is DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache
// (Spec 7.4): it deletes all repo_cache rows of the repository; 200 with
// the count, also for 0. The audit row repo-cache.delete with the detail
// deleted commits with the delete (Spec 8.3).
func (h *Handler) deleteRepoCache(c *call) error {
	var res DeletedResponse
	err := h.repoCacheTx(c, func(ctx context.Context, tx pgx.Tx, repoID int64) error {
		tag, err := tx.Exec(ctx, deleteCacheSQL, repoID)
		if err != nil {
			return err
		}
		res.Deleted = tag.RowsAffected()
		return h.audit(ctx, tx, c, auditOK, map[string]any{"deleted": res.Deleted})
	})
	if err != nil {
		return err
	}
	apierr.WriteJSON(c.w, http.StatusOK, res)
	return nil
}
