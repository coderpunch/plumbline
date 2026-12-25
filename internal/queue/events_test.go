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
// values of the row and the effective queue; the event names the job, the
// organization and the repository, and pending_sinks are the typed sinks.
func TestJobQueuedEvent(t *testing.T) {
	s := setupEvents(t)
	repo := s.repo("a")
	s.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('big')`)
	s.Exec(`INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('org', 'acme', 'big')`)

	first := s.enqueue(t, repo, model.ReasonScheduleHot, 10, queue.ChangeInserted)
	s.enqueue(t, repo, model.ReasonScheduleHot, 10, queue.ChangeUnchanged)
	s.enqueue(t, repo, model.ReasonAPIRequest, 50, queue.ChangeUpdated)

	ev := s.Events()
	if got := queuetest.EventTypes(ev); !slices.Equal(got, []string{events.TypeJobQueued, events.TypeJobQueued}) {
		t.Fatalf("events %v, want two job.queued (none for unchanged)", got)
	}
	for i, want := range []struct {
		change, reason string
		priority       float64
	}{{"inserted", "schedule-hot", 10}, {"updated", "api-request", 50}} {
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
		if nb, ok := d["notBefore"].(string); !ok || len(nb) != len("2026-11-28T10:21:44.310Z") || nb[len(nb)-1] != 'Z' {
			t.Errorf("event %d: notBefore %v, want RFC 3339 UTC with milliseconds", i, d["notBefore"])
		}
	}

	// An enqueue that fails writes no event: the transaction rolls back.
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: "nope", Priority: 1}); err == nil {
		t.Fatal("enqueue with an invalid reason: no error")
	}
	if n := len(s.Events()); n != 2 {
		t.Errorf("%d events after a refused enqueue, want 2", n)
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
	if rs := fin[0].Data["repositoryStatus"]; rs != "unknown" {
		t.Errorf("repositoryStatus of a new repository = %v, want unknown", rs)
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
