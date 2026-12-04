package queue_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestIngestPending (Spec 5.1.5 step 13, Spec 7.6): a pending or running
// task with the dedup key ingest:<jobId> means that the ingest has not
// finished; the read runs as plumbline_controller.
func TestIngestPending(t *testing.T) {
	s := setup(t)
	job := uuid.New()
	if p, err := s.q.IngestPending(ctx, job); err != nil || p {
		t.Fatalf("no task: %v, %v", p, err)
	}
	s.Exec(`INSERT INTO plumbline.task (executor, type, action, reason, dedup_key)
VALUES ('api', 'internal', 'ingest', 'parent-task', 'ingest:' || $1::text)`, job.String())
	if p, err := s.q.IngestPending(ctx, job); err != nil || !p {
		t.Fatalf("pending task: %v, %v", p, err)
	}
	if p, _ := s.q.IngestPending(ctx, uuid.New()); p {
		t.Fatal("the task of another job counts")
	}
	s.Exec(`UPDATE plumbline.task SET state = 'running', claimed_by = 'w', lease_until = now() + interval '1 minute'`)
	if p, _ := s.q.IngestPending(ctx, job); !p {
		t.Fatal("a running ingest task does not count")
	}
	s.Exec(`DELETE FROM plumbline.task`)
	if p, _ := s.q.IngestPending(ctx, job); p {
		t.Fatal("a done task counts")
	}
}

// TestInfraInARow (Spec 5.9.3, Spec 5.9.6 InfraInARow): the infra-failure
// outcomes of the newest ended attempts of the repository, up to the first
// other outcome; open attempts do not count.
func TestInfraInARow(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	other := s.repo("b")
	add := func(repo int64, ago time.Duration, outcome string) {
		s.Exec(`INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key, ended_at, outcome)
VALUES ($1, 1, $2, now(), 1, 'default', 'main', 'k', now() - $3::interval, $4)`, uuid.New(), repo, ago.String(), outcome)
	}
	if n, err := s.q.InfraInARow(ctx, repo); err != nil || n != 0 {
		t.Fatalf("no attempts: %d, %v", n, err)
	}
	add(repo, 5*time.Hour, "infra-failure")
	add(repo, 4*time.Hour, "success")
	add(repo, 3*time.Hour, "infra-failure")
	add(repo, 2*time.Hour, "infra-failure")
	add(other, time.Hour, "success")
	s.Exec(`INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, now(), 1, 'default', 'main', 'k')`, uuid.New(), repo)
	if n, err := s.q.InfraInARow(ctx, repo); err != nil || n != 2 {
		t.Fatalf("InfraInARow = %d, %v; want 2", n, err)
	}
	add(repo, time.Hour, "cli-error")
	if n, _ := s.q.InfraInARow(ctx, repo); n != 0 {
		t.Fatalf("after another outcome: %d", n)
	}
}

// TestRepositorySelection (Spec 4.3.3): org.repository_selection for the
// fixed key forkProcessing of the job configuration.
func TestRepositorySelection(t *testing.T) {
	s := setup(t)
	if sel, err := s.q.RepositorySelection(ctx, s.org); err != nil || sel != "" {
		t.Fatalf("NULL: %q, %v", sel, err)
	}
	s.Exec(`UPDATE plumbline.org SET repository_selection = 'selected' WHERE id = $1`, s.org)
	if sel, err := s.q.RepositorySelection(ctx, s.org); err != nil || sel != "selected" {
		t.Fatalf("selected: %q, %v", sel, err)
	}
	if sel, err := s.q.RepositorySelection(ctx, 999999); err != nil || sel != "" {
		t.Fatalf("unknown org: %q, %v", sel, err)
	}
}
