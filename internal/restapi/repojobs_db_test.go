package restapi

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// R-05, EE-133, Spec 7.2 and Spec 7.3.4 getRepoJobs: the active and the
// finished jobs of the repository, newest addedAt first; status pending or
// running for an active job, the TerminationSummary for a finished one;
// queueName is the effective queue of a pending job and the queue at
// dequeue time of the others (U-24); error, artifactErrors and
// plumblineOutcome (null for an active job); logLocation only with a
// log_key, not expired and a stored debug log or a stdout chunk, as the
// full address (M3 critic addition C-12: job_artifact.location, else the
// address of the key; for postgres the key); the default limit 20 and the
// keyset pages (added_at, id); an unknown repository gets 404 for the
// secret and 403 for a caller with one name.
func TestGetRepoJobs(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/h3xinfra")
	now := time.Now().UTC().Truncate(time.Millisecond)
	at := func(m int) time.Time { return now.Add(time.Duration(m-100) * time.Minute) }
	key := func(n string) *string { return ptr("coderpunch/h3xinfra/20261128_103000_" + n + ".log") }

	// h1: chunks, completed now: logLocation is the key (store postgres).
	h1 := e.history(t, histJob{RepoID: repo, Added: at(30), Completed: now.Add(-time.Minute), Termination: "success",
		LogKey: key("h1")})
	e.storeLines(t, h1, `{"msg":"Repository finished"}`)
	// h2: chunks, but older than retention.jobLogDays (30): no logLocation.
	h2 := e.history(t, histJob{RepoID: repo, Added: at(31), Completed: now.Add(-31 * 24 * time.Hour),
		Termination: "success", LogKey: key("h2")})
	e.storeLines(t, h2, `{"msg":"x"}`)
	// h3: a log_key without chunks and without an artifact: no logLocation.
	h3 := e.history(t, histJob{RepoID: repo, Added: at(32), Completed: now, Termination: "timeout", LogKey: key("h3")})
	// h4: a stored debug-log artifact: its location; the job error and the
	// artifact errors of job_result.
	h4 := e.history(t, histJob{RepoID: repo, Added: at(33), Completed: now, Termination: "cli-error",
		LogKey: key("h4"), ErrName: ptr("Error"), ErrMsg: ptr("config-validation")})
	e.Exec(t, `INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, state,
       stored_at, sha256, expires_at)
VALUES ($1, 1, $2, 'debug-log', 's3', 's3://logs/plumbline/' || $3, 'zstd', 'stored', now(), '\x00', now() + interval '30 days')`,
		h4, repo, *key("h4"))
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, artifact_errors)
VALUES ($1, 1, $2, '{"package.json":[{"fileName":"package-lock.json","stderr":"npm ERR! x"}]}')`, h4, repo)
	// h5: no log_key at all (a job that never started).
	h5 := e.history(t, histJob{RepoID: repo, Added: at(34), Completed: now, Termination: "worker-failure"})
	// The running job (queue at dequeue main) and the pending job (the
	// repository is now assigned to canary).
	run := e.ActiveJob(t, "coderpunch/carrier")
	e.Exec(t, `UPDATE plumbline.job SET repo_id = $1, added_at = $2 WHERE id = $3`, repo, at(40), run.ID)
	e.storeLines(t, run.ID, `{"msg":"Repository started"}`)
	pend := e.pendingJob(t, repo, 10, at(41))
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name) VALUES ('canary')`)
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('repo', 'coderpunch/h3xinfra', 'canary')`)
	// Older rows for the default limit.
	var filler []uuid.UUID
	for i := range 16 {
		filler = append(filler, e.history(t, histJob{RepoID: repo, Added: at(i), Completed: now, Termination: "success"}))
	}
	want := []uuid.UUID{pend, run.ID, h5, h4, h3, h2, h1}
	for i := len(filler) - 1; i >= 0; i-- {
		want = append(want, filler[i])
	}

	base := "/api/v1/repos/coderpunch/h3xinfra/-/jobs"
	ids := func(items []jobReportT) []uuid.UUID {
		out := []uuid.UUID{}
		for _, j := range items {
			out = append(out, uuid.MustParse(j.JobID))
		}
		return out
	}
	for mode, h := range e.handlers() {
		// Default limit 20 (Spec 7.2), then the next page.
		w := get(h, base)
		first := want200[[]jobReportT](t, w)
		if !slices.Equal(ids(first), want[:20]) || w.Header().Get(HeaderNextCursor) == "" {
			t.Fatalf("%s first page %v", mode, ids(first))
		}
		var paged []uuid.UUID
		for _, p := range pages[jobReportT](t, h, base+"?limit=3") {
			paged = append(paged, ids(p)...)
		}
		if !slices.Equal(paged, want) {
			t.Fatalf("%s pages %v, want %v", mode, paged, want)
		}
		got := map[uuid.UUID]jobReportT{}
		for _, j := range want200[[]jobReportT](t, get(h, base+"?limit=100")) {
			got[uuid.MustParse(j.JobID)] = j
		}
		p := got[pend]
		if p.Status != "pending" || p.QueueName == nil || *p.QueueName != "canary" || p.StartedAt != nil ||
			p.CompletedAt != nil || p.LogLocation != nil || p.PlumblineOutcome != nil || p.Reason != "schedule-hot" {
			t.Fatalf("%s pending %+v", mode, p)
		}
		r := got[run.ID]
		if r.Status != "running" || *r.QueueName != "main" || r.StartedAt == nil || r.CompletedAt != nil ||
			r.LogLocation == nil || *r.LogLocation != run.LogKey || r.PlumblineOutcome != nil {
			t.Fatalf("%s running %+v", mode, r)
		}
		if j := got[h1]; j.Status != "success" || j.LogLocation == nil || *j.LogLocation != *key("h1") ||
			j.CompletedAt == nil || *j.PlumblineOutcome != "success" || j.Error != nil || j.ArtifactErrors != nil {
			t.Fatalf("%s h1 %+v", mode, j)
		}
		if j := got[h2]; j.LogLocation != nil {
			t.Fatalf("%s h2 (expired) logLocation %q", mode, *j.LogLocation)
		}
		if j := got[h3]; j.LogLocation != nil || j.Status != "timeout" {
			t.Fatalf("%s h3 %+v", mode, j)
		}
		j4 := got[h4]
		if j4.Status != "cli-error" || j4.LogLocation == nil || *j4.LogLocation != "s3://logs/plumbline/"+*key("h4") ||
			j4.Error == nil || *j4.Error != (ErrorObject{Name: "Error", Message: "config-validation"}) {
			t.Fatalf("%s h4 %+v", mode, j4)
		}
		ae := j4.ArtifactErrors["package.json"]
		if len(ae) != 1 || *ae[0].FileName != "package-lock.json" || *ae[0].Stderr != "npm ERR! x" || ae[0].LockFile != nil {
			t.Fatalf("%s h4 artifactErrors %+v", mode, j4.ArtifactErrors)
		}
		if j := got[h5]; j.Status != "worker-failure" || *j.PlumblineOutcome != "infra-failure" || j.LogLocation != nil {
			t.Fatalf("%s h5 %+v", mode, j)
		}
		// plumblineOutcome is null, not absent, for an active job.
		raw := want200[[]map[string]any](t, get(h, base+"?limit=1"))
		if v, ok := raw[0]["plumblineOutcome"]; !ok || v != nil {
			t.Fatalf("%s plumblineOutcome of the pending job: %v %v", mode, v, ok)
		}
		if _, ok := raw[0]["logLocation"]; ok {
			t.Fatalf("%s logLocation of the pending job is present", mode)
		}
		wantError(t, get(h, base+"?limit=0"), 400, "invalid-limit")
		wantError(t, get(h, base+"?cursor=e30"), 400, "invalid-cursor")
		wantError(t, get(h, "/api/v1/repos/coderpunch/none/-/jobs"), 404, "repo-not-installed")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, "/api/v1/repos/coderpunch/none/-/jobs"), 403, "")
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "h3xinfra"}), nil)
		want200[[]jobReportT](t, get(reader, base))
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), base), status, "rbac-unavailable")
	}
}

// R-05, EE-132, Spec 7.3.4 downloadJobLogsPublic: the JSON Lines of a job
// of the repository; latest is the job with the newest completedAt; a job
// of another repository gets 404 LogsNotFound (job-not-found); latest
// without a finished job gets the nil UUID; an unknown repository gets
// LogsNotFound with repo-not-installed for the secret and 403 for a
// caller with one name; a bad jobId gets 400.
func TestDownloadJobLogsPublic(t *testing.T) {
	e := newEnv(t)
	lines := []string{`{"level":30,"msg":"Repository started"}`, `{"level":30,"msg":"Repository finished"}`}
	live := e.ActiveJob(t, "coderpunch/live")
	e.storeLines(t, live.ID, lines[0])
	done := e.ActiveJob(t, "coderpunch/done")
	e.storeLines(t, done.ID, lines...)
	e.Finish(t, done, time.Minute)
	older := e.history(t, histJob{RepoID: done.RepoID, Added: time.Now().Add(-time.Hour),
		Completed: time.Now().Add(-30 * time.Minute), Termination: "success", LogKey: ptr("coderpunch/done/old.log")})
	e.storeLines(t, older, `{"msg":"old"}`)
	e.Repo(t, "coderpunch/never")

	for mode, h := range e.handlers() {
		w := get(h, "/api/v1/repos/coderpunch/live/-/jobs/"+live.ID.String())
		if w.Code != 200 || w.Header().Get("Content-Type") != ContentTypeLogs || w.Body.String() != lines[0]+"\n" {
			t.Fatalf("%s live: %d %q %q", mode, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		w = get(h, "/api/v1/repos/coderpunch/done/-/jobs/latest")
		if w.Code != 200 || w.Body.String() != strings.Join(lines, "\n")+"\n" {
			t.Fatalf("%s latest: %d %q", mode, w.Code, w.Body.String())
		}
		if w := get(h, "/api/v1/repos/coderpunch/done/-/jobs/"+older.String()); w.Code != 200 ||
			w.Body.String() != `{"msg":"old"}`+"\n" {
			t.Fatalf("%s older: %d %q", mode, w.Code, w.Body.String())
		}
		// A job of another repository.
		w = get(h, "/api/v1/repos/coderpunch/live/-/jobs/"+done.ID.String())
		if b := decode[logsNotFound](t, w); w.Code != 404 || b.PlumblineCode != "job-not-found" || b.JobID != done.ID.String() {
			t.Fatalf("%s other repository: %d %+v", mode, w.Code, b)
		}
		w = get(h, "/api/v1/repos/coderpunch/never/-/jobs/latest")
		if b := decode[logsNotFound](t, w); w.Code != 404 || b.PlumblineCode != "log-not-found" || b.JobID != uuid.Nil.String() {
			t.Fatalf("%s latest without a finished job: %d %+v", mode, w.Code, b)
		}
		for _, id := range []string{"latest", live.ID.String()} {
			w = get(h, "/api/v1/repos/coderpunch/none/-/jobs/"+id)
			wantID := id
			if id == "latest" {
				wantID = uuid.Nil.String()
			}
			if b := decode[logsNotFound](t, w); w.Code != 404 || b.PlumblineCode != "repo-not-installed" || b.JobID != wantID ||
				b.Message != "log not found" {
				t.Fatalf("%s unknown repository %s: %d %+v", mode, id, w.Code, b)
			}
		}
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, "/api/v1/repos/coderpunch/none/-/jobs/latest"), 403, "")
		wantError(t, get(one, "/api/v1/repos/coderpunch/live/-/jobs/latest"), 403, "")
		wantError(t, get(h, "/api/v1/repos/coderpunch/live/-/jobs/nope"), 400, "invalid-parameter")
		// Spec 8.1: the order is route, API switch, authentication,
		// authorization, handler; the jobId check is handler work, so a
		// caller without a scope on the repository gets 403 (M3 review
		// finding G3-R1-04).
		wantError(t, get(one, "/api/v1/repos/coderpunch/live/-/jobs/not-a-uuid"), 403, "")
		wantError(t, get(one, "/api/v1/repos/coderpunch/live/-/jobs/"), 403, "")
		// Spec 7.3.4: an absent path parameter gets 400 with the message
		// "Missing jobId or orgRepo path params" (OA:L843-L854); an absent
		// orgRepo has no organization to authorize (M3 review finding
		// G3-R1-01).
		for _, tc := range []struct {
			h    http.Handler
			path string
		}{
			{h, "/api/v1/repos/coderpunch/live/-/jobs/"},
			{h, "/api/v1/repos/coderpunch/none/-/jobs/"},
			{h, "/api/v1/repos//-/jobs/latest"},
			{h, "/api/v1/repos//-/jobs/"},
			{one, "/api/v1/repos//-/jobs/" + live.ID.String()},
		} {
			if b := wantError(t, get(tc.h, tc.path), 400, "invalid-parameter"); b.Message != MessageMissingJobLogParams {
				t.Fatalf("%s %s: message %q", mode, tc.path, b.Message)
			}
		}
	}
}
