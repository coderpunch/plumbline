package restapi

// The post-run operation of M3 (Spec 7.4, owner G3).

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/scheduler"
)

// PostRunPullRequestSummary is the schema PostRunPullRequestSummary of the
// contract file (a copy of OA:L3097-L3112).
type PostRunPullRequestSummary struct {
	Merged int64 `json:"merged"`
	Open   int64 `json:"open"`
	Closed int64 `json:"closed"`
	Total  int64 `json:"total"`
}

// PostRunRepositoryInfo is the schema PostRunRepositoryInfo of the
// contract file (a copy of OA:L3113-L3127). The response always has
// prStats (Spec 7.4).
type PostRunRepositoryInfo struct {
	Status  string                    `json:"status"`
	Result  string                    `json:"result"`
	IsStale bool                      `json:"isStale"`
	PRStats PostRunPullRequestSummary `json:"prStats"`
}

// MessageNoFinishedJob is the message of job-not-found on the post-run
// read (Spec 7.4).
const MessageNoFinishedJob = "the repository has no finished job"

// postRunLastSQL is completedAt of the last finished job of a repository
// and the CLI result of its report (Spec 7.4: repo_report.result).
const postRunLastSQL = `SELECT h.completed_at, rr.result
  FROM plumbline.job_history h
  LEFT JOIN plumbline.repo_report rr ON rr.repo_id = h.repo_id
 WHERE h.repo_id = $1
 ORDER BY h.completed_at DESC, h.id DESC
 LIMIT 1`

// getPostRunRepositoryInfo is GET /plumbline/v1/repos/{orgRepo}/-/post-run
// (EE-083, Spec 7.4): status, result, prStats and isStale of the
// repository. It needs repo:read or org:write (Spec 8.4). A repository
// without a finished job gets 404 job-not-found; an unknown repository
// gets 404 repo-not-installed for a caller with a scope on every name,
// else 403. A removed repository is served (Spec 7.2).
func (h *Handler) getPostRunRepositoryInfo(c *call) error {
	orgRepo, err := h.authorizeRepo(c, extRepoPrefix)
	if err != nil {
		return err
	}
	ctx := c.ctx()
	var (
		r         *repoRow
		completed *time.Time
		result    *string
		n         prCounts
	)
	err = h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if r, err = lookupRepoRow(ctx, tx, orgRepo); err != nil || r == nil {
			return err
		}
		var at time.Time
		err = tx.QueryRow(ctx, postRunLastSQL, r.ID).Scan(&at, &result)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		completed = &at
		n, err = readPRCounts(ctx, tx, r.ID)
		return err
	})
	if err != nil {
		return err
	}
	if r == nil {
		return notFoundOr(c, errRepoNotFound())
	}
	if completed == nil {
		return apierr.New(apierr.CodeJobNotFound, MessageNoFinishedJob)
	}
	out := PostRunRepositoryInfo{
		Status: string(r.Status.EEStatus()),
		// Spec 7.4: "" if the value is null.
		IsStale: scheduler.IsStale(h.cfg, h.repoRules(r.FullName), scheduler.StaleRepo{
			Status: r.Status, Enabled: r.Enabled, Installed: r.RemovedAt == nil,
			OrgSuspended: r.OrgSuspended, OrgRemoved: r.OrgRemoved,
		}, completed, h.now()),
		PRStats: PostRunPullRequestSummary{Merged: n.Merged, Open: n.Open, Closed: n.Closed, Total: n.Total},
	}
	if result != nil {
		out.Result = *result
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// repoRules is the repository rule of Spec 4.4.7 for the full name.
//
// Design choice: the handler compiles repositoryRules at each post-run
// read (the Handler has no resolver field, and the start checks refuse
// rules that do not compile); a compile error gives no rule values and an
// error in the log.
func (h *Handler) repoRules(fullName string) rules.Resolved {
	res, err := rules.NewResolver(h.cfg.RepositoryRules)
	if err != nil {
		h.log.Error("the repository rules do not compile; isStale uses the global scheduler values",
			"error", err.Error())
		return rules.Resolved{}
	}
	return res.Resolve(fullName)
}
