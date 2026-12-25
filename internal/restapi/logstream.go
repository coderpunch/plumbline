package restapi

import (
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// errNoLiveLog is the answer of streamJobLog without Options.LiveLog: 500
// internal, a wiring error (M4 plan Section 2.9).
var errNoLiveLog = errors.New("restapi: the live log stream needs Options.LiveLog")

// jobRepoSQL reads the repository of an active or a finished job (Spec
// 7.4).
const jobRepoSQL = `SELECT r.full_name FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE j.id = $1
UNION ALL
SELECT r.full_name FROM plumbline.job_history h JOIN plumbline.repo r ON r.id = h.repo_id WHERE h.id = $1
LIMIT 1`

// streamJobLog is GET /plumbline/v1/jobs/{jobId}/log/stream (Spec 7.4
// "Live log stream"): the scoped stream of the stdout chunks of the job as
// server-sent events, with the authorization of getJobDetail (repo:read or
// org:write on the repository of the job, Spec 8.4). The checks before the
// stream: a bad jobId (400), a job that does not exist (404
// job-not-found), the authorization, a bad Last-Event-ID (400
// invalid-parameter) and the cap of the replica (503 too-many-streams with
// Retry-After).
func (h *Handler) streamJobLog(c *call) error {
	if h.liveLog == nil {
		return errNoLiveLog
	}
	id, err := parseJobID(c.params[0])
	if err != nil {
		return err
	}
	var fullName string
	err = h.pool.QueryRow(c.ctx(), jobRepoSQL, id).Scan(&fullName)
	if errors.Is(err, pgx.ErrNoRows) {
		return errJobNotFound()
	}
	if err != nil {
		return err
	}
	org, repo := splitOrgRepoName(fullName)
	if err := h.authorize(c, auth.Requirement{AnyOf: jobDetailScopes, Org: org, Repo: repo}); err != nil {
		return err
	}
	from, _, err := livelog.ParseLastEventID(c.r.Header.Get("Last-Event-ID"))
	if err != nil {
		return apierr.New(apierr.CodeInvalidParameter, "Last-Event-ID must have the form <digits>:<digits>")
	}
	if err := h.liveLog.Serve(c.w, c.r, id, from); err != nil {
		return streamErr(err)
	}
	return nil
}

// streamErr maps an error of livelog.Streamer.Serve, which comes before
// any header (Spec 7.4).
func streamErr(err error) error {
	if errors.Is(err, livelog.ErrTooManyStreams) {
		return &apierr.Error{Code: apierr.CodeTooManyStreams,
			Message:    "the replica serves the maximum number of live log streams",
			RetryAfter: int(livelog.RetryAfterTooMany / time.Second)}
	}
	return err
}
