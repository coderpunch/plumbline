package ui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/ui/logview"
)

const testJobID = "0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b"

// Spec 8.6 "Dependency Dashboard action" (EE-186, EE-188; M4 Q-59, Q-60,
// Q-61): Run job and Create/Rebase share POST .../jobs/run; both enqueue
// with the reason web-ui; Run job needs ui.enableRunJob (else the 403 page
// "Run job is turned off"), Create/Rebase does not; Create/Rebase sends the
// selected branch names without repeats; an empty selection or more than
// 100 names gives the 400 page and no enqueue; the route needs repo:write
// or org:write; after the action 303 with the enqueue result.
func TestRunJobAction(t *testing.T) {
	many := make([]string, 101)
	for i := range many {
		many[i] = fmt.Sprintf("renovate/b%d", i)
	}
	writer := scoped(false, auth.Grant{Scope: auth.ScopeRepoWrite, Org: "acme", Repo: "web"})
	for _, tc := range []struct {
		name     string
		p        *auth.Principal
		runJob   bool
		form     url.Values
		svcErr   error
		code     int
		location string
		branches []string // nil: no enqueue
		text     string
	}{
		{"run job", writer, true, url.Values{"action": {"run"}}, nil, http.StatusSeeOther,
			"/ui/repos/acme/web/-/jobs?result=inserted", []string{}, ""},
		{"run job off", writer, false, url.Values{"action": {"run"}}, nil, http.StatusForbidden, "", nil, "Run job is turned off"},
		{"run job with a branch", writer, true, url.Values{"action": {"run"}, "branch": {"a"}}, nil, http.StatusBadRequest, "", nil, ""},
		{"rebase, setting off", uiPrincipal(auth.RoleOperator), false,
			url.Values{"action": {"rebase"}, "branch": {"renovate/a", "renovate/b", "renovate/a"}}, nil, http.StatusSeeOther,
			"/ui/repos/acme/web/-/dashboard?result=inserted", []string{"renovate/a", "renovate/b"}, ""},
		{"rebase, empty selection", writer, true, url.Values{"action": {"rebase"}}, nil, http.StatusBadRequest, "", nil, ""},
		{"rebase, 101 names", writer, true, url.Values{"action": {"rebase"}, "branch": many}, nil, http.StatusBadRequest, "", nil, ""},
		{"rebase, 100 names after the removal of repeats", writer, true,
			url.Values{"action": {"rebase"}, "branch": append(slices.Clone(many[:100]), many[0])}, nil, http.StatusSeeOther,
			"/ui/repos/acme/web/-/dashboard?result=inserted", many[:100], ""},
		{"no action", writer, true, url.Values{}, nil, http.StatusBadRequest, "", nil, ""},
		{"viewer", uiPrincipal(auth.RoleViewer), true, url.Values{"action": {"run"}}, nil, http.StatusForbidden, "", nil, ""},
		{"invalid branch name (Spec 7.3.2 bounds in the service layer)", writer, true,
			url.Values{"action": {"rebase"}, "branch": {"a\x01"}}, apierr.New(apierr.CodeInvalidBody, "bad"), http.StatusBadRequest, "", []string{"a\x01"}, "invalid-body"},
	} {
		svc := &screenServices{enqueue: restapi.EnqueueResult{Change: "inserted"}, err: tc.svcErr}
		h, _ := screenUI(t, tc.p, svc, func(c *config.Config) { c.UI.EnableRunJob = tc.runJob }, false)
		w := post(h, "/ui/repos/acme/web/-/jobs/run", tc.form)
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		if got := w.Header().Get("Location"); got != tc.location {
			t.Errorf("%s: Location %q, want %q", tc.name, got, tc.location)
		}
		enqueued := slices.Contains(svc.calls, "Enqueue acme/web web-ui")
		if enqueued != (tc.branches != nil) {
			t.Errorf("%s: calls %v", tc.name, svc.calls)
		}
		if tc.branches != nil && !slices.Equal(svc.lastNames, tc.branches) {
			t.Errorf("%s: branches %q, want %q", tc.name, svc.lastNames, tc.branches)
		}
		if tc.text != "" && !strings.Contains(w.Body.String(), tc.text) {
			t.Errorf("%s: the page has no %q", tc.name, tc.text)
		}
	}
}

// Spec 8.6 Job log row: Cancel needs repo:write or org:write; a job ID
// that is not a UUID gets the 404 page; after the cancel 303 to the job
// page with the cancel state.
func TestCancelAction(t *testing.T) {
	path := "/ui/repos/acme/web/-/jobs/" + testJobID + "/cancel"
	for _, tc := range []struct {
		name     string
		p        *auth.Principal
		path     string
		code     int
		location string
	}{
		{"operator", uiPrincipal(auth.RoleOperator), path, http.StatusSeeOther, "/ui/repos/acme/web/-/jobs/" + testJobID + "?result=cancel-requested"},
		{"viewer", uiPrincipal(auth.RoleViewer), path, http.StatusForbidden, ""},
		{"bad job id", uiPrincipal(auth.RoleOperator), "/ui/repos/acme/web/-/jobs/latest/cancel", http.StatusNotFound, ""},
	} {
		svc := &screenServices{cancel: restapi.CancelResult{State: restapi.CancelStateRequested}}
		h, _ := screenUI(t, tc.p, svc, nil, false)
		w := post(h, tc.path, url.Values{})
		if w.Code != tc.code || w.Header().Get("Location") != tc.location {
			t.Errorf("%s: %d %q, want %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.location)
		}
		if called := slices.Contains(svc.calls, "CancelJob acme/web "+testJobID); called != (tc.code == http.StatusSeeOther) {
			t.Errorf("%s: calls %v", tc.name, svc.calls)
		}
	}
}

func sp(s string) *string { return &s }

// Spec 8.6 Dependency Dashboard row and "Dependency Dashboard action"
// (EE-188), Spec 7.6 "Dashboard model": the notes and the 11 lists in the
// order of Spec 7.6 with a checkbox for each entry; an entry without a
// branch name has a disabled checkbox; the form and the checkboxes show
// only with repo:write or org:write; the form is a POST with the CSRF
// token, the action rebase and the module dashboard.js.
func TestDashboardScreen(t *testing.T) {
	no := int64(7)
	dash := &restapi.RenovateDashboard{
		Notes: &restapi.DashboardNotes{RepoProblems: []string{"⚠️ WARN: <x>"}, WarningMessages: []string{"w1"}, WarningAffectedFiles: []string{"package.json"}},
		Updates: &restapi.BranchUpdates{
			PendingApproval: []restapi.DashboardUpdate{{BranchName: sp("renovate/major-react"), PRTitle: sp("Update react"),
				Upgrades: []restapi.DashboardBranchUpgrade{{DepName: sp("react"), CurrentValue: restapi.NullableString{Set: true, V: "17.0.0"},
					Updates: []restapi.DashboardUpgradeUpdate{{NewVersion: sp("18.2.0"), UpdateType: sp("major")}}}}}},
			Open:    []restapi.DashboardUpdate{{BranchName: sp("renovate/lodash"), PRNo: &no, PRTitle: sp("Update lodash")}},
			Errored: []restapi.DashboardUpdate{{PRTitle: sp("no branch")}},
		},
	}
	order := []string{"pendingApproval", "awaitingSchedule", "rateLimited", "errored", "prCreationApprovalRequired", "editedOrBlocked",
		"pendingStatusChecks", "pendingBranchAutomerge", "otherBranches", "open", "ignoredOrBlocked"}
	for _, tc := range []struct {
		name string
		p    *auth.Principal
		form bool
	}{
		{"viewer", uiPrincipal(auth.RoleViewer), false},
		{"repo writer", scoped(false, auth.Grant{Scope: auth.ScopeRepoWrite, Org: "acme", Repo: "web"}), true},
	} {
		h, _ := screenUI(t, tc.p, &screenServices{dash: dash}, nil, false)
		w := get(h, "/ui/repos/acme/web/-/dashboard?result=updated")
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", tc.name, w.Code)
		}
		last := -1
		for _, id := range order {
			i := strings.Index(body, `data-testid="list-`+id+`"`)
			if i <= last {
				t.Errorf("%s: list %s missing or out of the order of Spec 7.6", tc.name, id)
			}
			last = i
		}
		checkBody(t, tc.name, body, []string{"⚠️ WARN: &lt;x&gt;", "w1", "package.json", "react 17.0.0 → 18.2.0 (major)", "#7 Update lodash",
			"no branch name", `data-testid="flash">The pending job is updated (updated).<`}, nil)
		want := []string{`action="/ui/repos/acme/web/-/jobs/run" id="dashboard-form"`,
			`<input type="hidden" name="action" value="rebase">`, `name="branch" value="renovate/major-react"`,
			`name="branch" value="" data-list="errored" aria-label="Select " data-testid="branch-checkbox" disabled>`,
			"/ui/static/dashboard.", `data-testid="rebase"`}
		for _, s := range want {
			if strings.Contains(body, s) != tc.form {
				t.Errorf("%s: %q present = %v, want %v", tc.name, s, !tc.form, tc.form)
			}
		}
	}
	// A repository without a report: {} (Spec 7.3.5).
	h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), &screenServices{dash: &restapi.RenovateDashboard{}}, nil, false)
	checkBody(t, "empty", get(h, "/ui/repos/acme/web/-/dashboard").Body.String(), []string{`data-testid="dashboard-empty"`}, nil)
}

// jobDetail is a job detail of the job log tests.
func jobDetail(state string) *restapi.JobDetail {
	exit := 0
	return &restapi.JobDetail{JobID: testJobID, State: state, Status: "success", Reason: "web-ui", AddedAt: restapi.Time(t0),
		ArtifactErrors: []byte(`{"renovate/lodash-4.x":[{"fileName":"package.json","stderr":"<err>"}]}`),
		AttemptList:    []restapi.JobAttempt{{Attempt: 1, Pool: "default", QueueName: "main", ExitCode: &exit}}}
}

// Spec 8.6 "Job log viewer and live log" (EE-187; M4 Q-46, Q-56, Q-58): the
// finished log in pages of 5000 shown lines after the level filter, with
// the links ?level=&cursor= (no JavaScript needed) and the context of a
// line in <details>; a line that is not JSON or has no level is always
// shown; an expired log shows "log expired"; an active job shows the
// stored lines and opens the live stream (data-stream, livelog.js) on the
// first page with the default level; Cancel shows for an active job with
// repo:write or org:write; a bad level or cursor gets the 400 page.
func TestJobLogPage(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"level":20,"msg":"debug line","time":"2026-12-01T09:30:00.000Z","repository":"acme/web"}` + "\n")
	b.WriteString("plain text <b>\n")
	b.WriteString(`{"level":40,"msg":"warn line"}` + "\n")
	for i := 0; i < 5000; i++ {
		b.WriteString(`{"level":30,"msg":"info ` + strconv.Itoa(i) + `"}` + "\n")
	}
	log := b.String()
	base := "/ui/repos/acme/web/-/jobs/" + testJobID
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		state  string
		query  string
		logErr error
		code   int
		want   []string
		absent []string
	}{
		{"finished, first page", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "", nil, http.StatusOK, []string{
			`<details><summary><time datetime="2026-12-01T09:30:00.000Z">`, "debug line", `<span class="tok-key">&#34;repository&#34;</span>`,
			`data-line="1">plain text &lt;b&gt;</div>`, `class="log-line lvl-warn"`, "info 4996",
			`href="` + base + `?cursor=5000" data-testid="page-next"`, `data-testid="level-trace" aria-current="true"`,
			`href="` + base + `?level=warn" data-testid="level-warn"`, `href="` + base + `/log" data-testid="log-download"`,
			"/ui/static/logview.", `<code>package.json</code>`, "&lt;err&gt;", `data-testid="attempts"`,
			// Spec 7.6 "Artifact errors (EE-079)": the map key is the branch.
			"<th>Branch</th>", "<td><code>renovate/lodash-4.x</code></td>",
		}, []string{"info 4997", "data-stream", "livelog.", "cancel-form", "page-first", "<th>Manager</th>"}},
		{"finished, level warn", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "?level=warn", nil, http.StatusOK,
			[]string{"warn line", "plain text", `data-testid="level-warn" aria-current="true"`}, []string{"debug line", "info 0", "page-next"}},
		{"finished, second page", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "?cursor=5000", nil, http.StatusOK,
			[]string{"info 4997<", "info 4999<", `href="` + base + `" data-testid="page-first"`}, []string{"info 4996<", "debug line", "page-next"}},
		{"expired", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "", apierr.New(apierr.CodeLogExpired, "log expired"), http.StatusOK,
			[]string{`data-testid="log-message">log expired<`}, nil},
		{"active, operator", uiPrincipal(auth.RoleOperator), "running", "", nil, http.StatusOK,
			[]string{`data-stream="` + base + `/log/stream"`, "/ui/static/livelog.", `action="` + base + `/cancel" data-testid="cancel-form"`, "debug line"}, nil},
		{"active, viewer, level filter", uiPrincipal(auth.RoleViewer), "running", "?level=info", nil, http.StatusOK,
			nil, []string{"data-stream", "cancel-form"}},
		{"bad level", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "?level=loud", nil, http.StatusBadRequest, nil, nil},
		{"bad cursor", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "?cursor=-1", nil, http.StatusBadRequest, nil, nil},
		{"other error", uiPrincipal(auth.RoleViewer), restapi.JobStateFinished, "", errors.New("store down"), http.StatusInternalServerError, nil, []string{"store down"}},
	} {
		svc := &screenServices{detail: jobDetail(tc.state), log: log, logErr: tc.logErr,
			chunks: []logstore.StoredChunk{{Seq: 0, Attempt: 1, Lines: []byte(log)}}}
		h, _ := screenUI(t, tc.p, svc, nil, false)
		w := get(h, base+tc.query)
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
			continue
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
	}
	// A job of another repository (EE-132): the service layer answers
	// job-not-found, the page 404.
	svc := &screenServices{err: apierr.New(apierr.CodeJobNotFound, "x")}
	h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
	if w := get(h, base); w.Code != http.StatusNotFound {
		t.Errorf("job of another repository: %d", w.Code)
	}
}

// Spec 8.6 "Job log viewer and live log", Active job: "The source is the
// job_log_chunk rows ... The job page shows the stored chunks at the time
// of the request, so it works without JavaScript"; Spec 7.4: "The chunk
// seq counts across the attempts of a job". The page of an active job
// reads the stored chunks of all attempts in seq order (in pages, not the
// log of record of the last attempt), so it shows the same lines as the
// stream from the start. A job without a chunk yet (pending, or before the
// first flush) has an empty log and no "log not found" message; the live
// stream then fills the log.
func TestActiveJobLog(t *testing.T) {
	base := "/ui/repos/acme/web/-/jobs/" + testJobID
	var many []logstore.StoredChunk
	for i := range 20 {
		attempt := 1
		if i >= 10 {
			attempt = 2
		}
		many = append(many, logstore.StoredChunk{Seq: int64(i), Attempt: attempt,
			Lines: []byte(`{"level":30,"msg":"attempt ` + strconv.Itoa(attempt) + ` chunk ` + strconv.Itoa(i) + `"}` + "\n")})
	}
	notFound := apierr.New(apierr.CodeLogNotFound, apierr.MessageLogNotFound)
	for _, tc := range []struct {
		name     string
		state    string
		query    string
		chunks   []logstore.StoredChunk
		chunkErr error
		code     int
		want     []string
		absent   []string
	}{
		{"pending, no chunk", "pending", "", nil, nil, http.StatusOK,
			[]string{`data-stream="` + base + `/log/stream"`, `data-testid="log"`}, []string{"log-message", "log not found"}},
		{"running, no chunk yet", "running", "", nil, nil, http.StatusOK,
			[]string{`data-stream="` + base + `/log/stream"`}, []string{"log-message", "log not found"}},
		{"running attempt 2, the lines of attempt 1 too", "running", "", many, nil, http.StatusOK,
			[]string{"attempt 1 chunk 0<", "attempt 1 chunk 9<", "attempt 2 chunk 10<", "attempt 2 chunk 19<", `data-line="19"`},
			[]string{"log-message"}},
		{"running, level filter: no stream, all attempts", "running", "?level=info", many, nil, http.StatusOK,
			[]string{"attempt 1 chunk 0<", "attempt 2 chunk 19<"}, []string{"data-stream", "log-message"}},
		{"chunk read fault", "running", "", nil, errors.New("db down"), http.StatusInternalServerError, nil, []string{"db down"}},
	} {
		// OpenJobLog (the log of record of the last attempt) answers
		// log-not-found: the page of an active job does not use it.
		svc := &screenServices{detail: jobDetail(tc.state), logErr: notFound, chunks: tc.chunks, chunkErr: tc.chunkErr}
		h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
		w := get(h, base+tc.query)
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
			continue
		}
		body := w.Body.String()
		checkBody(t, tc.name, body, tc.want, tc.absent)
		if slices.ContainsFunc(svc.calls, func(c string) bool { return strings.HasPrefix(c, "OpenJobLog") }) {
			t.Errorf("%s: the page of an active job opened the log of record", tc.name)
		}
		if tc.code == http.StatusOK && strings.Index(body, "chunk 0<") > strings.Index(body, "chunk 19<") {
			t.Errorf("%s: the lines are not in seq order", tc.name)
		}
		if len(tc.chunks) > 0 && len(svc.chunkCalls) < 2 {
			t.Errorf("%s: chunk reads %v, want pages", tc.name, svc.chunkCalls)
		}
	}
	// The wiring needs Options.Chunks for an active job: a 500 page.
	svc := &screenServices{detail: jobDetail("running")}
	cfg := config.Defaults()
	cfg.UI.SignInModes = []string{"oidc"}
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
	h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Services: svc})
	if w := get(h, base); w.Code != http.StatusInternalServerError {
		t.Errorf("no Options.Chunks: %d", w.Code)
	}
}

// Spec 8.6 "A page also ends when its shown lines hold 16 MiB" and the
// design choice of logview.PageBytes (a page fits the memory of a
// replica): logview.Line.Size counts a line as the job page renders it.
// The rendered log of a page of token-dense JSON lines is at most the sum
// of the sizes plus the fixed markup of each line (the line div, details,
// summary, time and level badge).
func TestJobLogRenderSize(t *testing.T) {
	var b strings.Builder
	for i := range 40 {
		b.WriteString(`{"level":20,"msg":"packageFiles with updates ` + strconv.Itoa(i) + `","time":"2026-12-01T09:30:00.000Z","config":{"a":[` +
			strings.TrimSuffix(strings.Repeat(`1,"x+y",true,`, 200), ",") + `]}}` + "\n")
	}
	log := b.String()
	page, err := logview.Read(strings.NewReader(log), 0, 10)
	if err != nil || len(page.Lines) != 40 {
		t.Fatalf("%d lines, %v", len(page.Lines), err)
	}
	size := 0
	for _, l := range page.Lines {
		size += l.Size()
	}
	svc := &screenServices{detail: jobDetail(restapi.JobStateFinished), log: log}
	h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
	body := get(h, "/ui/repos/acme/web/-/jobs/"+testJobID).Body.String()
	start, end := strings.Index(body, `<div class="log" id="log"`), strings.Index(body, `<p data-testid="live-status"`)
	if start < 0 || end < start {
		t.Fatal("no log container")
	}
	t.Logf("rendered log %d bytes, sizes %d", end-start, size)
	const lineMarkup = 256
	if got := end - start; got > size+len(page.Lines)*lineMarkup {
		t.Errorf("rendered log %d bytes, sizes %d plus %d for the markup of the lines", got, size, len(page.Lines)*lineMarkup)
	}
}

// Spec 8.6 Download (M4 Q-57) and Spec 7.1 (M4 C-14): the full file with
// Content-Type text/plain; charset=utf-8 and Content-Disposition
// attachment; filename="<jobId>.log", the 404 cases of
// downloadJobLogsPublic with the message, and the write deadline of 30 s
// moved before each write.
func TestJobLogDownload(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	body := strings.Repeat(`{"level":30,"msg":"x"}`+"\n", 3000)
	path := "/ui/repos/acme/web/-/jobs/" + testJobID + "/log"
	svc := &screenServices{log: body}
	cfg := config.Defaults()
	cfg.UI.SignInModes = []string{"oidc"}
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
	h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Services: svc, Now: func() time.Time { return now }})
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("download: %d, %d bytes", w.Code, w.Body.Len())
	}
	if ct, cd := w.Header().Get("Content-Type"), w.Header().Get("Content-Disposition"); ct != "text/plain; charset=utf-8" ||
		cd != `attachment; filename="`+testJobID+`.log"` {
		t.Errorf("headers %q %q", ct, cd)
	}
	if len(w.deadlines) < 2 || !w.deadlines[0].Equal(now.Add(restapi.LogWriteDeadline)) {
		t.Errorf("deadlines %v, want one before each write", w.deadlines)
	}
	for code, msg := range map[apierr.Code]string{apierr.CodeLogExpired: "log expired", apierr.CodeLogNotFound: "log not found"} {
		svc := &screenServices{logErr: apierr.New(code, msg)}
		h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
		w := get(h, path)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", code, w.Code)
		}
		checkBody(t, string(code), w.Body.String(), []string{msg, `data-testid="error-code">` + string(code) + "<"}, nil)
	}
	svc = &screenServices{err: apierr.New(apierr.CodeJobNotFound, "job not found")}
	h, _ = screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
	if w := get(h, path); w.Code != http.StatusNotFound {
		t.Errorf("job-not-found: %d", w.Code)
	}
}

// fakeLiveLog records the calls of the stream engine.
type fakeLiveLog struct {
	err   error
	calls []string
}

func (f *fakeLiveLog) Serve(w http.ResponseWriter, _ *http.Request, id uuid.UUID, from livelog.Position) error {
	f.calls = append(f.calls, id.String()+" "+from.ID())
	if f.err != nil {
		return f.err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	return nil
}

var _ LiveLog = (*fakeLiveLog)(nil)

// Spec 8.6 "Job log viewer and live log" and Spec 7.4 "Live log stream":
// the UI stream checks the job of the repository (404 page otherwise, and
// no stream), refuses a Last-Event-ID of another form with the 400 page,
// passes the position to the shared engine, and answers the stream cap
// with the 503 page, Retry-After and the code too-many-streams.
func TestJobLogStream(t *testing.T) {
	path := "/ui/repos/acme/web/-/jobs/" + testJobID + "/log/stream"
	for _, tc := range []struct {
		name, lastID string
		svcErr, err  error
		nilLive      bool
		code         int
		served       string
	}{
		{"start", "", nil, nil, false, http.StatusOK, testJobID + " 0:0"},
		{"resume", "12:3", nil, nil, false, http.StatusOK, testJobID + " 12:3"},
		{"bad Last-Event-ID", "12-3", nil, nil, false, http.StatusBadRequest, ""},
		{"job of another repository", "", apierr.New(apierr.CodeJobNotFound, "x"), nil, false, http.StatusNotFound, ""},
		{"cap", "", nil, livelog.ErrTooManyStreams, false, http.StatusServiceUnavailable, testJobID + " 0:0"},
		{"no engine", "", nil, nil, true, http.StatusInternalServerError, ""},
	} {
		live := &fakeLiveLog{err: tc.err}
		cfg := config.Defaults()
		cfg.UI.SignInModes = []string{"oidc"}
		f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
		o := Options{Config: cfg, Auth: f, Services: &screenServices{detail: jobDetail("running"), err: tc.svcErr}, LiveLog: live}
		if tc.nilLive {
			o.LiveLog = nil
		}
		h, _, _ := newUI(t, o)
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if tc.lastID != "" {
			r.Header.Set("Last-Event-ID", tc.lastID)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		if got := strings.Join(live.calls, ","); got != tc.served {
			t.Errorf("%s: served %q, want %q", tc.name, got, tc.served)
		}
		if tc.err != nil && (w.Header().Get("Retry-After") != "10" || !strings.Contains(w.Body.String(), "too-many-streams")) {
			t.Errorf("%s: Retry-After %q", tc.name, w.Header().Get("Retry-After"))
		}
	}
}
