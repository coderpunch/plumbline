package restapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/logstore"
)

// The messages of the log operations (Spec 7.3.2, OA:L388-L398).
const (
	MessageNoJobID = "No jobId specified in the path"
	// JobIDLatest is the jobId of the newest finished job (OA:L1795-L1800).
	JobIDLatest = "latest"
	// ContentTypeLogs is the media type of the JSON Lines (Spec 7.2).
	ContentTypeLogs = "text/plain; charset=utf-8"
)

// downloadJobLogs is GET /system/v1/jobs/logs/{jobId} (EE-122, U-43, Spec
// 7.3.2, Spec 7.3.4). jobId is a UUID or latest; latest needs the extension
// query parameter repository=<org>/<repo>.
//
// Design choice: with a UUID, a repository parameter that names another
// repository than the job gets 404 LogsNotFound, as the repository log
// operation does (EE-132).
func (h *Handler) downloadJobLogs(c *call) error {
	ctx := c.ctx()
	raw := c.params[0]
	if raw == "" {
		return apierr.New(apierr.CodeInvalidParameter, MessageNoJobID)
	}
	// Spec 7.3.4: the path is checked first, so that the 404 of an unknown
	// repository can carry the jobId of the only 404 schema of the
	// operation, LogsNotFound (Spec 7.3.1 row 10, OA:L2198-L2203).
	latest := raw == JobIDLatest
	var id uuid.UUID
	if !latest {
		parsed, err := uuid.Parse(raw)
		if err != nil || len(raw) != 36 {
			return apierr.New(apierr.CodeInvalidParameter, "jobId must be a UUID or latest")
		}
		id = parsed
	}
	repoName := c.r.URL.Query().Get("repository")
	var ref *repoRef
	if repoName != "" {
		// Spec 7.3.4: a name that no row can have (Spec 3.2.4) is an unknown
		// repository, so the lookup finds no row and the answer is the 404
		// below, not a 400 invalid-org-repo.
		var err error
		if err = h.readTx(ctx, func(tx pgx.Tx) error {
			ref, err = lookupRepo(ctx, tx, repoName)
			return err
		}); err != nil {
			return err
		}
		if ref == nil {
			// Design choice: with latest there is no job ID, so the body
			// has the nil UUID, as for latest without a finished job.
			apierr.WriteLogsNotFound(c.w, apierr.CodeRepoNotInstalled, id.String(), "")
			return nil
		}
	}

	if latest {
		if ref == nil {
			return apierr.New(apierr.CodeLatestNeedsRepository, "jobId latest needs the query parameter repository")
		}
		found, err := h.logs.LatestJob(ctx, ref.ID)
		if errors.Is(err, logstore.ErrJobNotFound) {
			// Spec 7.3.4, Spec 7.11: the body is LogsNotFound, whose jobId
			// has the schema JobId (format uuid, OA:L2846-L2856,
			// OA:L3612-L3614); no row of the 7.11 table allows another
			// value. Design choice: with no finished job there is no job ID,
			// so the body has the nil UUID (RFC 9562), never "latest".
			apierr.WriteLogsNotFound(c.w, apierr.CodeLogNotFound, uuid.Nil.String(), "")
			return nil
		}
		if err != nil {
			return err
		}
		id = found
	}

	jl, err := h.logs.Open(ctx, id)
	var nf *logstore.NotFoundError
	switch {
	case errors.Is(err, logstore.ErrJobNotFound):
		apierr.WriteLogsNotFound(c.w, apierr.CodeJobNotFound, id.String(), "")
		return nil
	case errors.As(err, &nf):
		if ref != nil && nf.RepoID != ref.ID {
			apierr.WriteLogsNotFound(c.w, apierr.CodeJobNotFound, id.String(), "")
			return nil
		}
		code := apierr.CodeLogNotFound
		if nf.Expired {
			code = apierr.CodeLogExpired
		}
		apierr.WriteLogsNotFound(c.w, code, id.String(), nf.Location)
		return nil
	case err != nil:
		return err
	}
	defer jl.Body.Close()
	if ref != nil && jl.RepoID != ref.ID {
		apierr.WriteLogsNotFound(c.w, apierr.CodeJobNotFound, id.String(), "")
		return nil
	}
	return h.streamLog(c, jl.Body)
}

// streamLog sends the stored lines without change (Spec 7.3.4) with the
// write deadline of Spec 7.1: 30 s for each write, moved forward before
// each write; none runs before the first. A read error before the first
// byte is an error of the operation (500); after it, it can only end the
// response, and it goes to the log.
func (h *Handler) streamLog(c *call, body io.Reader) error {
	rc := http.NewResponseController(c.w)
	buf := make([]byte, 32<<10)
	started := false
	for {
		n, rerr := body.Read(buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !started {
			return rerr
		}
		if !started && (n > 0 || rerr != nil) {
			c.w.Header().Set("Content-Type", ContentTypeLogs)
			c.w.WriteHeader(http.StatusOK)
			started = true
		}
		if n > 0 {
			_ = rc.SetWriteDeadline(h.now().Add(LogWriteDeadline))
			if _, werr := c.w.Write(buf[:n]); werr != nil {
				h.log.Warn("log download ended by the client", "error", werr.Error(), "requestId", apierr.RequestID(c.w))
				return nil
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			h.log.Error("log download failed after the first byte", "error", rerr.Error(),
				"requestId", apierr.RequestID(c.w))
			return nil
		}
	}
}
