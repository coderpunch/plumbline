package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/ui/logview"
)

// errNoLiveLog is a wiring error (500): the stream route without
// Options.LiveLog.
var errNoLiveLog = errors.New("ui: Options.LiveLog is required for the live log stream")

// errNoChunks is a wiring error (500): the page of an active job without
// Options.Chunks.
var errNoChunks = errors.New("ui: Options.Chunks is required for the page of an active job")

// chunkPage is the number of chunks of one read of the stored chunks of an
// active job: the page holds at most this many chunks besides its lines.
const chunkPage = 8

// chunkStream reads the stored chunks of a job in seq order across its
// attempts, chunkPage rows for each read (Spec 8.6 "Active job"; Spec 7.4:
// the seq counts across the attempts). It ends at the last stored chunk.
type chunkStream struct {
	ctx   context.Context
	src   ChunkReader
	job   uuid.UUID
	after int64
	queue []logstore.StoredChunk
	cur   []byte
	done  bool
}

func newChunkStream(ctx context.Context, src ChunkReader, job uuid.UUID) *chunkStream {
	return &chunkStream{ctx: ctx, src: src, job: job, after: -1}
}

func (c *chunkStream) Read(b []byte) (int, error) {
	for len(c.cur) == 0 {
		switch {
		case len(c.queue) > 0:
			c.cur, c.queue = c.queue[0].Lines, c.queue[1:]
		case c.done:
			return 0, io.EOF
		default:
			rows, err := c.src.ChunksAfter(c.ctx, c.job, c.after, chunkPage)
			if err != nil {
				return 0, err
			}
			if len(rows) < chunkPage {
				c.done = true
			}
			if len(rows) > 0 {
				c.after = rows[len(rows)-1].Seq
			}
			c.queue = rows
		}
	}
	n := copy(b, c.cur)
	c.cur = c.cur[n:]
	return n, nil
}

// attemptRow is one attempt of a job.
type attemptRow struct {
	Attempt              int
	Pool, Queue, Outcome string
	StartedAt, EndedAt   time.Time
	ExitCode             string
	Flags                []string
}

// artifactErrorRow is one artifact error of the job (Spec 8.6 Job log row):
// Branch is the map key, the branch field of the CLI record (Spec 7.6
// "Artifact errors (EE-079)").
type artifactErrorRow struct {
	Branch, File, LockFile, Stderr string
}

// jobLogData is the data of the job log page.
type jobLogData struct {
	Repo                            *repoHead
	JobID, State, Status, Outcome   string
	Reason                          string
	ErrorName, ErrorMessage         string
	AddedAt, StartedAt, CompletedAt time.Time
	Attempts                        []attemptRow
	ArtifactErrors                  []artifactErrorRow
	Active, CancelRequested         bool
	// Cancel: the job is active and the principal has repo:write or
	// org:write (Spec 8.6 Job log row; the server checks it again).
	Cancel                                     bool
	Path, CancelPath, DownloadPath, StreamPath string
	// Live: the page opens the live log (an active job, the first page
	// with the default level): livelog.ts reads StreamPath from the log
	// container.
	Live bool
	// Lines are the log lines of the page; LogMessage is the text that
	// stands for a log that is not there ("log expired", Spec 8.6).
	Lines      []logview.Line
	LogMessage string
	Levels     []filterLink
	Pager      Pager
}

// jobLogPath is the path of the job page of the job id of orgRepo.
func jobLogPath(orgRepo, id string) string { return repoScreen(orgRepo, "jobs/"+id) }

// artifactErrorsOf reads the artifactErrors of the job detail: an object of
// the branch to its list (the shape of JobReport.artifactErrors; Spec 7.6
// "Artifact errors (EE-079)": the map key is the branch field of the
// record). A value of another shape gives no row.
func artifactErrorsOf(raw json.RawMessage) []artifactErrorRow {
	var m map[string][]restapi.ArtifactError
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	branches := make([]string, 0, len(m))
	for k := range m {
		branches = append(branches, k)
	}
	slices.Sort(branches)
	var out []artifactErrorRow
	for _, k := range branches {
		for _, e := range m[k] {
			out = append(out, artifactErrorRow{Branch: k, File: str(e.FileName), LockFile: str(e.LockFile), Stderr: str(e.Stderr)})
		}
	}
	return out
}

// jobPageLinks are the level links and the page links of the log viewer:
// the query ?level=<name>&cursor=<line> (Spec 8.6), so the pages work
// without JavaScript.
func jobPageLinks(path, level string, cursor int64, page *logview.Page) ([]filterLink, Pager) {
	link := func(lvl string, cur int64) string {
		v := url.Values{}
		if lvl != logview.DefaultLevel {
			v.Set("level", lvl)
		}
		if cur > 0 {
			v.Set("cursor", strconv.FormatInt(cur, 10))
		}
		if len(v) == 0 {
			return path
		}
		return path + "?" + v.Encode()
	}
	var levels []filterLink
	for _, name := range logview.LevelNames() {
		levels = append(levels, filterLink{Label: name, Href: link(name, 0), Active: name == level})
	}
	var p Pager
	if cursor > 0 {
		p.First = link(level, 0)
	}
	if page != nil && page.More {
		p.Next = link(level, page.Next)
	}
	return levels, p
}

// logMessage returns the text of a log miss of the service layer (Spec
// 7.3.4: log-not-found, log-expired; Spec 8.6: "An expired log shows the
// message log expired"), ok false for another error.
func logMessage(err error) (string, bool) {
	ae, ok := errors.AsType[*apierr.Error](err)
	if !ok || (ae.Code != apierr.CodeLogExpired && ae.Code != apierr.CodeLogNotFound) {
		return "", false
	}
	if ae.Code == apierr.CodeLogExpired {
		return apierr.MessageLogExpired, true
	}
	return apierr.MessageLogNotFound, true
}

// jobLog is GET /ui/repos/{orgRepo}/-/jobs/{jobId}: the job log page (Spec
// 8.6 Job log row and "Job log viewer and live log", EE-187): the state,
// the status, the outcome, the artifact errors and the attempts of the
// job; the log viewer with pages of 5000 shown lines after the level filter
// (query level and cursor), the extended JSON context of each line in a
// <details> element, and the message of an expired log; for an active job
// the stored chunks of all its attempts so far (Options.Chunks; no chunk
// yet is an empty log), which livelog.ts then replaces with the live
// stream from the start; the Download link and the Cancel form.
//
// Design choice: the live view starts only on the first page with the
// default level, because the stream has every line; a page with a level
// filter or a cursor stays the stored view.
func (u *UI) jobLog(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, org, repo, ok := orgRepoParam(ps)
	id, idOK := jobIDParam(ps)
	if !ok || !idOK {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	qv := r.URL.Query()
	level := qv.Get("level")
	if level == "" {
		level = logview.DefaultLevel
	}
	minLevel, lok := logview.ParseLevel(level)
	cursor, cok := logview.ParseCursor(qv.Get("cursor"))
	if !lok || !cok {
		u.errorPage(w, r, http.StatusBadRequest)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	ctx, p := r.Context(), u.principal(r)
	det, err := svc.JobDetailForRepo(ctx, p, orgRepo, id)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	path := jobLogPath(orgRepo, id.String())
	d := jobLogData{
		Repo: u.repoHead(orgRepo, "jobs"), JobID: det.JobID, State: det.State, Status: det.Status, Reason: det.Reason,
		Outcome: str(det.PlumblineOutcome), AddedAt: time.Time(det.AddedAt), StartedAt: tm(det.StartedAt), CompletedAt: tm(det.CompletedAt),
		ArtifactErrors: artifactErrorsOf(det.ArtifactErrors), Active: det.State != restapi.JobStateFinished,
		CancelRequested: det.CancelRequested, Path: path, CancelPath: path + "/cancel", DownloadPath: path + "/log", StreamPath: path + "/log/stream",
	}
	if det.Error != nil {
		d.ErrorName, d.ErrorMessage = det.Error.Name, det.Error.Message
	}
	for _, a := range det.AttemptList {
		row := attemptRow{Attempt: a.Attempt, Pool: a.Pool, Queue: a.QueueName, Outcome: str(a.Outcome), StartedAt: tm(a.StartedAt), EndedAt: tm(a.EndedAt), Flags: a.Flags}
		if a.ExitCode != nil {
			row.ExitCode = strconv.Itoa(*a.ExitCode)
		}
		d.Attempts = append(d.Attempts, row)
	}
	d.Cancel = d.Active && !d.CancelRequested && u.canRepoWrite(r, org, repo)
	d.Live = d.Active && cursor == 0 && level == logview.DefaultLevel

	var (
		page *logview.Page
		body io.Reader
	)
	if d.Active {
		// Spec 8.6 "Active job": the stored chunks of all attempts at the
		// time of the request, the lines of the stream from the start. The
		// job detail above checked repo:read and that the job is a job of
		// the repository (EE-132), as for the stream. A job without a chunk
		// yet has an empty log, not a log miss.
		if u.o.Chunks == nil {
			u.fail(w, r, errNoChunks)
			return
		}
		body = newChunkStream(ctx, u.o.Chunks, id)
	} else {
		jl, err := svc.OpenJobLog(ctx, p, orgRepo, id)
		switch msg, miss := logMessage(err); {
		case miss:
			d.LogMessage = msg
		case err != nil:
			u.fail(w, r, err)
			return
		default:
			body = jl.Body
		}
	}
	if body != nil {
		page, err = logview.Read(body, cursor, minLevel)
		if c, ok := body.(io.Closer); ok {
			_ = c.Close()
		}
		if err != nil {
			u.fail(w, r, err)
			return
		}
		d.Lines = page.Lines
	}
	d.Levels, d.Pager = jobPageLinks(path, level, cursor, page)
	u.render(w, r, http.StatusOK, "job_log", Page{Title: "Job " + det.JobID, Flash: resultText(r, enqueueResults), Data: d})
}

// jobLogDownload is GET /ui/repos/{orgRepo}/-/jobs/{jobId}/log: the
// download of the full log (Spec 8.6 "Job log viewer and live log"; M4
// Q-57): the same content and 404 cases as downloadJobLogsPublic (EE-132),
// with Content-Type: text/plain; charset=utf-8 and Content-Disposition:
// attachment; filename="<jobId>.log". The 404 page names the code and the
// message log expired or log not found. The write deadline of 30 s moves
// before each write; none runs before the first (Spec 7.1, M4 C-14).
func (u *UI) jobLogDownload(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	id, idOK := jobIDParam(ps)
	if !ok || !idOK {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	jl, err := svc.OpenJobLog(r.Context(), u.principal(r), orgRepo, id)
	if msg, miss := logMessage(err); miss {
		ae, _ := errors.AsType[*apierr.Error](err)
		u.errorPageWith(w, r, http.StatusNotFound, msg, string(ae.Code))
		return
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	defer jl.Body.Close()
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	started := false
	for {
		n, rerr := jl.Body.Read(buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !started {
			u.fail(w, r, rerr)
			return
		}
		if !started && (n > 0 || rerr != nil) {
			w.Header().Set("Content-Type", restapi.ContentTypeLogs)
			w.Header().Set("Content-Disposition", `attachment; filename="`+id.String()+`.log"`)
			w.WriteHeader(http.StatusOK)
			started = true
		}
		if n > 0 {
			_ = rc.SetWriteDeadline(u.o.Now().Add(restapi.LogWriteDeadline))
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				u.o.Log.Error("ui log download failed after the first byte", logAttrs(w, r, "error", rerr.Error())...)
			}
			return
		}
	}
}

// jobLogStream is GET /ui/repos/{orgRepo}/-/jobs/{jobId}/log/stream: the
// live log stream of the job page (Spec 8.6 "Job log viewer and live log",
// Spec 7.4 "Live log stream"): the session principal, the check that the
// job is a job of the repository (job-not-found otherwise, EE-132),
// Last-Event-ID (another form than <seq>:<line> gets the 400 page), then
// the shared engine. Above the stream cap of the replica the answer is the
// 503 page with Retry-After and the code too-many-streams (Spec 7.4).
func (u *UI) jobLogStream(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	id, idOK := jobIDParam(ps)
	if !ok || !idOK {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	from, _, err := livelog.ParseLastEventID(r.Header.Get("Last-Event-ID"))
	if err != nil {
		u.errorPageWith(w, r, http.StatusBadRequest, "", string(apierr.CodeInvalidParameter))
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	if _, err := svc.JobDetailForRepo(r.Context(), u.principal(r), orgRepo, id); err != nil {
		u.fail(w, r, err)
		return
	}
	if u.o.LiveLog == nil {
		u.fail(w, r, errNoLiveLog)
		return
	}
	err = u.o.LiveLog.Serve(w, r, id, from)
	switch {
	case errors.Is(err, livelog.ErrTooManyStreams):
		w.Header().Set("Retry-After", strconv.Itoa(int(livelog.RetryAfterTooMany/time.Second)))
		u.errorPageWith(w, r, http.StatusServiceUnavailable, "", string(apierr.CodeTooManyStreams))
	case err != nil:
		u.fail(w, r, err)
	}
}
