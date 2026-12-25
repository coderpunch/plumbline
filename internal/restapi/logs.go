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
	id, latest, err := parseLogJobID(raw)
	if err != nil {
		return err
	}
	repoName := c.r.URL.Query().Get("repository")
	var ref *repoRef
	if repoName != "" {
		// Spec 7.3.4: a name that no row can have (Spec 3.2.4) is an unknown
		// repository, so the lookup finds no row and the answer is the 404
		// below, not a 400 invalid-org-repo.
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

	if latest && ref == nil {
		return apierr.New(apierr.CodeLatestNeedsRepository, "jobId latest needs the query parameter repository")
	}
	var repoID int64
	if ref != nil {
		repoID = ref.ID
	}
	return h.sendJobLog(c, id, latest, repoID)
}

// sendJobLog sends the log of the job id, or with latest the log of the
// finished job of the repository repoID with the newest completedAt
// (OA:L1795-L1800, U-43), in the source order of Spec 7.3.4 (openJobLog).
// A logMiss gives the 404 LogsNotFound of Spec 7.3.4.
func (h *Handler) sendJobLog(c *call, id uuid.UUID, latest bool, repoID int64) error {
	jl, err := h.openJobLog(c, id, latest, repoID)
	if miss, ok := errors.AsType[*logMiss](err); ok {
		apierr.WriteLogsNotFound(c.w, miss.code, miss.jobID, miss.location)
		return nil
	}
	if err != nil {
		return err
	}
	defer jl.Body.Close()
	return h.streamLog(c, jl.Body)
}

// logMiss is a 404 LogsNotFound answer of the log operations (Spec 7.3.4):
// the plumblineCode, the jobId of the body and the full address of the log
// (Spec 3.5.3), "" when unknown.
type logMiss struct {
	code            apierr.Code
	jobID, location string
}

func (m *logMiss) Error() string { return "restapi: " + string(m.code) + " for the job " + m.jobID }

// apiError is the miss as an *apierr.Error with the message of the
// LogsNotFound body: the form of the service layer (M4 Q-1, Q-57).
func (m *logMiss) apiError() *apierr.Error {
	msg := apierr.MessageLogNotFound
	if m.code == apierr.CodeLogExpired {
		msg = apierr.MessageLogExpired
	}
	return apierr.New(m.code, msg)
}

// openJobLog opens the log of the job id, or with latest of the finished
// job of the repository repoID with the newest completedAt: the core of
// the log downloads and of the UI log reads (M4 Q-1). repoID 0 means no
// repository. With a repository, a job of another repository is a miss
// job-not-found (EE-132). The other misses are those of Spec 7.3.4:
// log-not-found, log-expired (U-27) with the full address of the log
// (Spec 3.5.3). The caller closes the body.
func (h *Handler) openJobLog(c *call, id uuid.UUID, latest bool, repoID int64) (*logstore.JobLog, error) {
	ctx := c.ctx()
	if latest {
		found, err := h.logs.LatestJob(ctx, repoID)
		if errors.Is(err, logstore.ErrJobNotFound) {
			// Spec 7.3.4, Spec 7.11: the body is LogsNotFound, whose jobId
			// has the schema JobId (format uuid, OA:L2846-L2856,
			// OA:L3612-L3614); no row of the 7.11 table allows another
			// value. Design choice: with no finished job there is no job ID,
			// so the body has the nil UUID (RFC 9562), never "latest".
			return nil, &logMiss{code: apierr.CodeLogNotFound, jobID: uuid.Nil.String()}
		}
		if err != nil {
			return nil, err
		}
		id = found
	}

	jl, err := h.logs.Open(ctx, id)
	var nf *logstore.NotFoundError
	switch {
	case errors.Is(err, logstore.ErrJobNotFound):
		return nil, &logMiss{code: apierr.CodeJobNotFound, jobID: id.String()}
	case errors.As(err, &nf):
		if repoID != 0 && nf.RepoID != repoID {
			return nil, &logMiss{code: apierr.CodeJobNotFound, jobID: id.String()}
		}
		code := apierr.CodeLogNotFound
		if nf.Expired {
			code = apierr.CodeLogExpired
		}
		return nil, &logMiss{code: code, jobID: id.String(), location: nf.Location}
	case err != nil:
		return nil, err
	}
	if repoID != 0 && jl.RepoID != repoID {
		_ = jl.Body.Close()
		return nil, &logMiss{code: apierr.CodeJobNotFound, jobID: id.String()}
	}
	return jl, nil
}

// parseLogJobID parses the path parameter jobId of the log operations: a
// UUID or latest (OA:L1795-L1800). Any other value gets 400
// invalid-parameter.
func parseLogJobID(raw string) (id uuid.UUID, latest bool, err error) {
	if raw == JobIDLatest {
		return uuid.Nil, true, nil
	}
	id, err = uuid.Parse(raw)
	if err != nil || len(raw) != 36 {
		return uuid.Nil, false, apierr.New(apierr.CodeInvalidParameter, "jobId must be a UUID or latest")
	}
	return id, false, nil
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
				h.log.Warn("log download ended by the client", "error", werr.Error(), "requestId", c.requestID())
				return nil
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			h.log.Error("log download failed after the first byte", "error", rerr.Error(),
				"requestId", c.requestID())
			return nil
		}
	}
}
