package queue_test

import (
	"slices"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// typedSinks is a configuration in which the sinks log and kafka take typed
// events.
var typedSinks = config.Events{Sinks: []string{"log", "kafka"}, Typed: true}

// setupEvents is setup with an outbox on both queues (Spec 7.9 "Writers of
// the outbox").
func setupEvents(t *testing.T) *tenv {
	t.Helper()
	s := setup(t)
	o := events.NewOutbox(typedSinks)
	s.q.WithOutbox(o)
	s.aq.WithOutbox(o)
	return s
}

func eventsOf(ev []queuetest.Event, typ string) []queuetest.Event {
	var out []queuetest.Event
	for _, e := range ev {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// TestJobQueuedEvent: Spec 7.9, job.queued: the enqueue writes one event in
// its transaction for the upsert results inserted and updated, none for
// unchanged (M5T-06 writer part; supports IT-20). The data has the merged
// values of the row (Spec 3.3.2: the higher priority and its reason win,
// the earlier not_before wins) and the effective queue; the event names the
// job, the organization and the repository, and pending_sinks are the typed
// sinks. notBefore is the merged not_before of the row, not added_at and
// not the not_before of the request.
func TestJobQueuedEvent(t *testing.T) {
	s := setupEvents(t)
	repo := s.repo("a")
	s.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('big')`)
	s.Exec(`INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('org', 'acme', 'big')`)

	enqueue := func(reason model.Reason, prio int, delay time.Duration, want string) queue.EnqueueResult {
		t.Helper()
		r, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(reason), Priority: prio, Delay: delay})
		if err != nil || r.Change != want {
			t.Fatalf("Enqueue(%s, %d, %s) = %+v, %v; want %s", reason, prio, delay, r, err, want)
		}
		return r
	}
	// stored returns the not_before and added_at of the pending row in the
	// time format of the data (RFC 3339 UTC with milliseconds and Z; Spec 7.9
	// field rules, Design choice: M5 Q-43).
	stored := func() (notBefore, added string) {
		t.Helper()
		const format = "2006-01-02T15:04:05.000Z"
		var nb, at time.Time
		s.Scan(`SELECT not_before, added_at FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, []any{repo}, &nb, &at)
		return nb.UTC().Format(format), at.UTC().Format(format)
	}

	// The insert with a delay: not_before is 10 minutes after added_at.
	first := enqueue(model.ReasonScheduleHot, 10, 10*time.Minute, queue.ChangeInserted)
	inserted, added := stored()
	enqueue(model.ReasonScheduleHot, 10, 10*time.Minute, queue.ChangeUnchanged)
	// A higher priority with a later not_before: the row keeps its
	// not_before (LEAST), which differs from the value of the request.
	enqueue(model.ReasonAPIRequest, 50, 20*time.Minute, queue.ChangeUpdated)
	kept, _ := stored()
	// An earlier not_before with a lower priority: the row takes the
	// not_before of the request and keeps its reason and priority.
	enqueue(model.ReasonMainCommit, 1, time.Minute, queue.ChangeUpdated)
	earlier, _ := stored()
	if inserted == added || kept != inserted || earlier >= kept {
		t.Fatalf("stored not_before %s (added_at %s), %s, %s: want a delayed insert, kept, then earlier",
			inserted, added, kept, earlier)
	}

	ev := s.Events()
	if got := queuetest.EventTypes(ev); !slices.Equal(got, []string{events.TypeJobQueued, events.TypeJobQueued, events.TypeJobQueued}) {
		t.Fatalf("events %v, want three job.queued (none for unchanged)", got)
	}
	for i, want := range []struct {
		change, reason, notBefore string
		priority                  float64
	}{
		{"inserted", "schedule-hot", inserted, 10},
		{"updated", "api-request", kept, 50},
		{"updated", "api-request", earlier, 50},
	} {
		e := ev[i]
		if e.Key != "acme/a" || e.Org != "acme" || e.Repository != "acme/a" || e.JobID != first.JobID.String() {
			t.Errorf("event %d: key %q org %q repository %q job %q", i, e.Key, e.Org, e.Repository, e.JobID)
		}
		if !slices.Equal(e.Sinks, []string{"log", "kafka"}) {
			t.Errorf("event %d: pending_sinks %v", i, e.Sinks)
		}
		d := e.Data
		if d["change"] != want.change || d["reason"] != want.reason || d["priority"] != want.priority || d["queueName"] != "big" {
			t.Errorf("event %d: data %v, want change %s reason %s priority %v queue big", i, d, want.change, want.reason, want.priority)
		}
		if d["notBefore"] != want.notBefore {
			t.Errorf("event %d: notBefore %v, want the merged not_before %s of the row", i, d["notBefore"], want.notBefore)
		}
	}

	// An enqueue that fails writes no event: the transaction rolls back.
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: "nope", Priority: 1}); err == nil {
		t.Fatal("enqueue with an invalid reason: no error")
	}
	if n := len(s.Events()); n != 3 {
		t.Errorf("%d events after a refused enqueue, want 3", n)
	}
}

// TestJobLifecycleEvents: Spec 7.9: job.started when the row changes to
// running, job.finished and repo.status_changed in the transaction of the
// finalize (Spec 3.3.7, last line); a retry (case A) and a release write no
// job.queued and no other event (Design choice: M5 Q-45).
func TestJobLifecycleEvents(t *testing.T) {
	s := setupEvents(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	// A release writes no event.
	if id, err := s.q.Release(ctx, s.f, c.JobID, false); err != nil || id != nil {
		t.Fatalf("Release = %v, %v", id, err)
	}
	c = s.mustClaim(t, repo)
	if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: c.JobID, Attempt: c.Attempt, PodName: "pod-a", SizeClass: model.SizeM}); err != nil {
		t.Fatal(err)
	}
	if err := s.q.MarkRunning(ctx, s.f, c.JobID, c.Attempt, time.Now(), "node-1"); err != nil {
		t.Fatal(err)
	}
	// A retry (case A) writes no event.
	o := model.OutcomeInfraFailure
	if err := s.q.MarkFinishing(ctx, s.f, c.JobID, nil, "", time.Minute); err != nil {
		t.Fatal(err)
	}
	if id, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: repo, Attempt: c.Attempt, Priority: c.Priority, Reason: c.Reason,
	}); err != nil || id != nil {
		t.Fatalf("Retry = %v, %v", id, err)
	}
	c = s.mustClaim(t, repo)
	if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: c.JobID, Attempt: c.Attempt, PodName: "pod-a", SizeClass: model.SizeL}); err != nil {
		t.Fatal(err)
	}
	if err := s.q.MarkRunning(ctx, s.f, c.JobID, c.Attempt, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	dur := int64(192034)
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: c.JobID, Outcome: model.OutcomeSuccess,
		Termination: model.TerminationSuccess, RepoStatus: model.RepoStatusActivated, DurationMS: &dur}); err != nil {
		t.Fatal(err)
	}

	ev := s.Events()
	want := []string{events.TypeJobQueued, events.TypeJobStarted, events.TypeJobStarted,
		events.TypeJobFinished, events.TypeRepoStatusChanged}
	if got := queuetest.EventTypes(ev); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	for _, e := range ev {
		if e.JobID != c.JobID.String() || e.Key != "acme/a" {
			t.Errorf("%s: job %q key %q", e.Type, e.JobID, e.Key)
		}
	}
	st := ev[1].Data
	if st["pool"] != "default" || st["class"] != "m" || st["node"] != "node-1" || st["attempt"] != float64(1) || st["queueName"] != "main" {
		t.Errorf("first job.started data %v", st)
	}
	st = ev[2].Data
	if st["class"] != "l" || st["node"] != nil || st["attempt"] != float64(2) {
		t.Errorf("second job.started data %v (node null, attempt 2)", st)
	}
	if _, ok := st["node"]; !ok {
		t.Error("job.started without the member node: want null (Spec 7.9 field rules)")
	}
	fin := ev[3].Data
	if fin["status"] != "success" || fin["plumblineOutcome"] != "success" || fin["reason"] != "main-commit" ||
		fin["durationMs"] != float64(192034) || fin["repositoryStatus"] != "activated" {
		t.Errorf("job.finished data %v", fin)
	}
	if sc := ev[4].Data; sc["from"] != "unknown" || sc["to"] != "activated" {
		t.Errorf("repo.status_changed data %v, want unknown -> activated (OA RepositoryStatus values)", sc)
	}

	// A second finalize with the same status writes no repo.status_changed.
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c = s.mustClaim(t, repo)
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: c.JobID, Outcome: model.OutcomeSuccess,
		Termination: model.TerminationSuccess, RepoStatus: model.RepoStatusActivated}); err != nil {
		t.Fatal(err)
	}
	ev = s.Events()
	if got := queuetest.EventTypes(ev[5:]); !slices.Equal(got, []string{events.TypeJobQueued, events.TypeJobFinished}) {
		t.Fatalf("events after the second finalize %v", got)
	}
	if fin := ev[6].Data; fin["durationMs"] != nil {
		t.Errorf("job.finished without a duration: durationMs %v, want null", fin["durationMs"])
	}
}

// TestFinalizeEEStatusMap: Spec 7.9, repo.status_changed: "data.from and
// data.to are EE values (new becomes unknown, kernel-out-of-memory becomes
// resource-limit). The event is written only when the two differ." The
// finalize stores the internal value in repo.status (Spec 3.2.4) and writes
// the EE value. A RepoStatus "" leaves repo.status unchanged (Spec 3.3.7 $6).
//
// The repositoryStatus of job.finished pins a design choice: it is the OA
// RepositoryStatus value of the status after the finalize, like
// repo.status_changed (Spec 7.9 "Typed event schema" names the field only).
func TestFinalizeEEStatusMap(t *testing.T) {
	for _, c := range []struct {
		name             string
		from, to         model.RepoStatus // from "" keeps the status new of a new row
		outcome          model.Outcome
		stored           model.RepoStatus
		finished         string
		changed          bool
		wantFrom, wantTo string
	}{
		{name: "new to unknown", to: model.RepoStatusUnknown, outcome: model.OutcomeUnknownError,
			stored: model.RepoStatusUnknown, finished: "unknown"},
		{name: "new unchanged", outcome: model.OutcomeInfraFailure, stored: model.RepoStatusNew, finished: "unknown"},
		{name: "resource-limit to kernel-out-of-memory", from: model.RepoStatusResourceLimit, to: model.RepoStatusKernelOutOfMemory,
			outcome: model.OutcomeKernelOutOfMemory, stored: model.RepoStatusKernelOutOfMemory, finished: "resource-limit"},
		{name: "kernel-out-of-memory to resource-limit", from: model.RepoStatusKernelOutOfMemory, to: model.RepoStatusResourceLimit,
			outcome: model.OutcomeResourceLimit, stored: model.RepoStatusResourceLimit, finished: "resource-limit"},
		{name: "onboarding to kernel-out-of-memory", from: model.RepoStatusOnboarding, to: model.RepoStatusKernelOutOfMemory,
			outcome: model.OutcomeKernelOutOfMemory, stored: model.RepoStatusKernelOutOfMemory, finished: "resource-limit",
			changed: true, wantFrom: "onboarding", wantTo: "resource-limit"},
		{name: "new to activated", to: model.RepoStatusActivated, outcome: model.OutcomeSuccess,
			stored: model.RepoStatusActivated, finished: "activated", changed: true, wantFrom: "unknown", wantTo: "activated"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := setupEvents(t)
			repo := s.repo("a")
			if c.from != "" {
				s.Exec(`UPDATE plumbline.repo SET status = $2 WHERE id = $1`, repo, string(c.from))
			}
			s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			j := s.mustClaim(t, repo)
			if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: j.JobID, Outcome: c.outcome, Termination: c.outcome.Termination(),
				ErrName: c.outcome.ErrName(), RepoStatus: c.to}); err != nil {
				t.Fatal(err)
			}
			var stored string
			s.Scan(`SELECT status FROM plumbline.repo WHERE id = $1`, []any{repo}, &stored)
			if stored != string(c.stored) {
				t.Errorf("repo.status %q, want the internal value %q", stored, c.stored)
			}
			ev := s.Events()
			want := []string{events.TypeJobQueued, events.TypeJobFinished}
			if c.changed {
				want = append(want, events.TypeRepoStatusChanged)
			}
			if got := queuetest.EventTypes(ev); !slices.Equal(got, want) {
				t.Fatalf("events %v, want %v (repo.status_changed only when the EE values differ)", got, want)
			}
			if rs := ev[1].Data["repositoryStatus"]; rs != c.finished {
				t.Errorf("job.finished repositoryStatus %v, want the OA RepositoryStatus value %q (design choice)", rs, c.finished)
			}
			if c.changed {
				if d := ev[2].Data; d["from"] != c.wantFrom || d["to"] != c.wantTo || ev[2].JobID != j.JobID.String() {
					t.Errorf("repo.status_changed data %v job %q, want %s -> %s of job %s", d, ev[2].JobID, c.wantFrom, c.wantTo, j.JobID)
				}
			}
		})
	}
}

// TestHistoryEventsOfJobsThatNeverRan: Spec 7.9, job.finished: the role that
// writes the job_history row writes the event, with durationMs null for a
// job that never ran (Design choice: M5 Q-41): the cancel of a pending job
// (plumbline-api), the purge, the purge of one organization (App Sync) and
// the resolution of pending cancels (controller). Case B of a retry writes
// job.finished through the finalize.
func TestHistoryEventsOfJobsThatNeverRan(t *testing.T) {
	s := setupEvents(t)
	cancelled, purged, orgPurged, resolved := s.repo("cancelled"), s.repo("purged"), s.repo("org-purged"), s.repo("resolved")
	other := s.Repo(s.Org("default", "other"), "other/x")

	jc := s.enqueue(t, cancelled, model.ReasonMainCommit, 1, queue.ChangeInserted)
	if ok, err := s.aq.CancelPending(ctx, jc.JobID, "user:bob"); err != nil || !ok {
		t.Fatalf("CancelPending = %v, %v", ok, err)
	}

	s.enqueue(t, purged, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.enqueue(t, other, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id IN ($1, $2)`, purged, other)
	if n, err := s.aq.PurgePending(ctx, "user:admin"); err != nil || n != 2 {
		t.Fatalf("PurgePending = %d, %v", n, err)
	}

	s.enqueue(t, orgPurged, model.ReasonScheduleCold, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, orgPurged)
	if n, err := s.q.PurgeOrg(ctx, s.f, nil, s.org, model.SystemAppSync); err != nil || n != 1 {
		t.Fatalf("PurgeOrg = %d, %v", n, err)
	}

	// A request on a row that a retry put back to pending.
	s.enqueue(t, resolved, model.ReasonMainCommit, 1, queue.ChangeInserted)
	jr := s.mustClaim(t, resolved)
	o := model.OutcomeInfraFailure
	if _, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: jr.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: resolved, Attempt: 1, Priority: jr.Priority, Reason: jr.Reason,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.aq.RequestCancel(ctx, jr.JobID, "user:carol"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.q.ResolvePendingCancels(ctx, s.f); err != nil || n != 1 {
		t.Fatalf("ResolvePendingCancels = %d, %v", n, err)
	}

	fin := eventsOf(s.Events(), events.TypeJobFinished)
	type row struct{ key, outcome, status, reason string }
	var got []row
	for _, e := range fin {
		if _, ok := e.Data["durationMs"]; !ok || e.Data["durationMs"] != nil {
			t.Errorf("%s: durationMs %v, want null", e.Key, e.Data["durationMs"])
		}
		if e.JobID == "" {
			t.Errorf("%s: job.finished without jobId", e.Key)
		}
		got = append(got, row{e.Key, e.Data["plumblineOutcome"].(string), e.Data["status"].(string), e.Data["reason"].(string)})
	}
	want := []row{
		{"acme/cancelled", "cancelled", "purged", "main-commit"},
		{"acme/purged", "purged", "purged", "main-commit"},
		{"other/x", "purged", "purged", "main-commit"},
		{"acme/org-purged", "purged", "purged", "schedule-cold"},
		{"acme/resolved", "cancelled", "purged", "main-commit"},
	}
	slices.SortFunc(got[1:3], func(a, b row) int { return compare(a.key, b.key) })
	if !slices.Equal(got, want) {
		t.Fatalf("job.finished events\n got %v\nwant %v", got, want)
	}
	// Design choice (see TestFinalizeEEStatusMap): repositoryStatus is the
	// OA RepositoryStatus value; the status new of a new repository is
	// unknown.
	if rs := fin[0].Data["repositoryStatus"]; rs != "unknown" {
		t.Errorf("repositoryStatus of a new repository = %v, want the OA RepositoryStatus value unknown (design choice)", rs)
	}
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// TestRetryCaseBEvent: case B of a retry finalizes the job into the
// follow-up entry; the finalize writes job.finished (Spec 7.9, Spec 3.3.8),
// and the merge into the pending follow-up writes no job.queued (Design
// choice: M5 Q-45).
func TestRetryCaseBEvent(t *testing.T) {
	s := setupEvents(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	s.enqueue(t, repo, model.ReasonScheduleHot, 5, queue.ChangeInserted) // the follow-up entry
	o := model.OutcomeInfraFailure
	follow, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: repo, Attempt: 1, Priority: 50, Reason: string(model.ReasonAPIRequest),
	})
	if err != nil || follow == nil {
		t.Fatalf("Retry = %v, %v; want case B", follow, err)
	}
	got := queuetest.EventTypes(s.Events())
	if want := []string{events.TypeJobQueued, events.TypeJobQueued, events.TypeJobFinished}; !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// TestQueueWritesNoEventWithoutTypedSink: Spec 7.9: "If no sink takes typed
// events, the writers insert no row" (sinks [] or typed false): the queue
// runs the statements of Spec 3.3 unchanged.
func TestQueueWritesNoEventWithoutTypedSink(t *testing.T) {
	for name, c := range map[string]config.Events{
		"no sinks":    {Typed: true},
		"typed false": {Sinks: []string{"log", "kafka"}, RawStream: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := setup(t)
			o := events.NewOutbox(c)
			s.q.WithOutbox(o)
			s.aq.WithOutbox(o)
			repo := s.repo("a")
			s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			cl := s.mustClaim(t, repo)
			if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: cl.JobID, Attempt: 1, PodName: "p", SizeClass: model.SizeS}); err != nil {
				t.Fatal(err)
			}
			if err := s.q.MarkRunning(ctx, s.f, cl.JobID, 1, time.Now(), "n"); err != nil {
				t.Fatal(err)
			}
			if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: cl.JobID, Outcome: model.OutcomeSuccess,
				Termination: model.TerminationSuccess, RepoStatus: model.RepoStatusActivated}); err != nil {
				t.Fatal(err)
			}
			jc := s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			if ok, err := s.aq.CancelPending(ctx, jc.JobID, "user:bob"); err != nil || !ok {
				t.Fatalf("CancelPending = %v, %v", ok, err)
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.event_outbox`); n != 0 {
				t.Errorf("%d event rows, want 0", n)
			}
		})
	}
}
