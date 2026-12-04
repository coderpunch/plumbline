//go:build kind

package kind

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestSP16DeclaredAssignment checks a declared assignment before App Sync
// (SP-16, FR-QUEUE-010, Spec 4.8.2, Spec 4.8.4, Spec 3.2.5): the YAML file
// assigns kt/late-sp16 to the queue kt-late, which only the pool late
// serves, while the installation does not have the repository. The test
// adds the repository to the installation and requests an App Sync. App
// Sync enqueues the new repository (Spec 4.2.2 step 7), and its first job
// must run from the declared queue in the pool late.
func TestSP16DeclaredAssignment(t *testing.T) {
	const repo = "kt/late-sp16"
	// Before: the declared assignment exists, the repository does not.
	var queue string
	var declared bool
	if err := kt.db.QueryRow(context.Background(), `
SELECT queue_name, declared FROM plumbline.queue_assignment WHERE scope = 'repo' AND target = $1`, repo).Scan(&queue, &declared); err != nil {
		t.Fatalf("the declared assignment of %s: %v", repo, err)
	}
	if queue != "kt-late" || !declared {
		t.Fatalf("assignment of %s: queue %s declared %v, want kt-late true", repo, queue, declared)
	}
	var id int64
	err := kt.db.QueryRow(context.Background(), `SELECT id FROM plumbline.repo WHERE full_name = $1`, repo).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the repository %s is already in the database (%v): SP-16 needs the first App Sync that finds it; "+
			"run test/kind/teardown.sh and test/kind/setup.sh", repo, err)
	}

	// Add the repository to the installation, then request an App Sync.
	resp, err := kt.https.Post(fakesURL+"/_fake/reveal?repo="+repo, "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reveal %s at the fake: %d", repo, resp.StatusCode)
	}
	if status, body, err := apiCall(http.MethodPost, "/system/v1/sync", nil); err != nil || status != http.StatusOK {
		t.Fatalf("POST /system/v1/sync: %d %s %v", status, body, err)
	}

	// App Sync adds the repository and enqueues its first job.
	var jobID, reason string
	if err := waitFor(3*time.Minute, func() (bool, error) {
		err := kt.db.QueryRow(context.Background(), `
SELECT j.id::text, j.reason FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE r.full_name = $1
UNION ALL
SELECT h.id::text, h.reason FROM plumbline.job_history h JOIN plumbline.repo r ON r.id = h.repo_id WHERE r.full_name = $1
 LIMIT 1`, repo).Scan(&jobID, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}); err != nil {
		t.Fatalf("App Sync enqueued no job for %s: %v", repo, err)
	}
	t.Logf("first job %s of %s, reason %s", jobID, repo, reason)
	if reason != "repositories-added-sync" {
		t.Errorf("reason %s, want repositories-added-sync (Spec 4.2.4)", reason)
	}

	h := waitHistory(t, jobID, 4*time.Minute)
	var pool, atDequeue *string
	if err := kt.db.QueryRow(context.Background(),
		`SELECT pool, queue_at_dequeue FROM plumbline.job_history WHERE id = $1`, jobID).Scan(&pool, &atDequeue); err != nil {
		t.Fatal(err)
	}
	if str(atDequeue) != "kt-late" || str(pool) != "late" {
		t.Errorf("first job of %s: queue at dequeue %s, pool %s; want kt-late and late", repo, str(atDequeue), str(pool))
	}
	at := attempts(t, jobID)
	var attemptQueue string
	if err := kt.db.QueryRow(context.Background(),
		`SELECT queue_name FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1`, jobID).Scan(&attemptQueue); err != nil {
		t.Fatal(err)
	}
	if h.Outcome != "success" || len(at) != 1 || attemptQueue != "kt-late" {
		t.Errorf("first job: outcome %s attempts %d queue %s, want success 1 kt-late", h.Outcome, len(at), attemptQueue)
	}
	// The effective queue of the repository, the view that the API reads
	// (Spec 3.2.5, Spec 4.8.2).
	var effective string
	if err := kt.db.QueryRow(context.Background(), `
SELECT q.queue_name FROM plumbline.repo_effective_queue q JOIN plumbline.repo r ON r.id = q.repo_id WHERE r.full_name = $1`,
		repo).Scan(&effective); err != nil || effective != "kt-late" {
		t.Errorf("effective queue of %s: %s %v, want kt-late", repo, effective, err)
	}
}
