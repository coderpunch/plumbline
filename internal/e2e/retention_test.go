package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// fireTask inserts the task of a cron fire of a cleanup scheduler, as the
// scheduler of the leader does at the fire time (Spec 3.6.4), and wakes
// the runner of its executor.
func (f *fleet) fireTask(a model.TaskAction) string {
	f.t.Helper()
	n, ok := tasks.Fixed(a, model.TaskReasonCron)
	if !ok {
		f.t.Fatalf("no fixed task for %s", a)
	}
	id, _, err := queue.NewTasks(f.admin, nil).Add(context.Background(), nil, n)
	if err != nil || id == "" {
		f.t.Fatalf("task %s: %q %v", a, id, err)
	}
	f.exec(`SELECT pg_notify('plumbline_tasks', $1)`, string(a.Executor()))
	return id
}

// moveClock ages every row of a finished job as if the clock moved on by
// age: the history and attempt rows, the job result, the stdout chunks and
// the artifacts (their expiry is the upload time plus the log TTL).
func (f *fleet) moveClock(jobID string, age time.Duration) {
	f.t.Helper()
	secs := age.Seconds()
	for _, sql := range []string{
		`UPDATE plumbline.job_history SET completed_at = completed_at - make_interval(secs => $2), added_at = added_at - make_interval(secs => $2) WHERE id = $1`,
		`UPDATE plumbline.job_attempt SET ended_at = ended_at - make_interval(secs => $2), claimed_at = claimed_at - make_interval(secs => $2) WHERE job_id = $1`,
		`UPDATE plumbline.job_result SET received_at = received_at - make_interval(secs => $2) WHERE job_id = $1`,
		`UPDATE plumbline.job_log_chunk SET first_time = first_time - make_interval(secs => $2), last_time = last_time - make_interval(secs => $2) WHERE job_id = $1`,
		`UPDATE plumbline.job_artifact SET created_at = created_at - make_interval(secs => $2), stored_at = stored_at - make_interval(secs => $2),
		        expires_at = expires_at - make_interval(secs => $2) WHERE job_id = $1`,
		`UPDATE plumbline.job_token SET created_at = created_at - make_interval(secs => $2), expires_at = expires_at - make_interval(secs => $2) WHERE job_id = $1`,
	} {
		f.exec(sql, jobID, secs)
	}
}

type jobRows struct {
	history, attempts, results, chunks, stored, artifacts int
}

func (f *fleet) rowsOf(jobID string) jobRows {
	return jobRows{
		history:   f.count(`SELECT count(*) FROM plumbline.job_history WHERE id = $1`, jobID),
		attempts:  f.count(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1`, jobID),
		results:   f.count(`SELECT count(*) FROM plumbline.job_result WHERE job_id = $1`, jobID),
		chunks:    f.count(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, jobID),
		stored:    f.count(`SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND state = 'stored'`, jobID),
		artifacts: f.count(`SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1`, jobID),
	}
}

// filesOf lists the files of the filesystem log store that name the job.
func filesOf(t *testing.T, dir, jobID string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(p, jobID) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// TestRetention is IT-18 (Spec 3.6, FR-RPT-017, NFR-DATA-005): two jobs run;
// the clock moves 121 days for the first one. The fires of log-cleanup
// (log-expire, plumbline-api) and history-cleanup (retention, the
// controller) remove its logs (older than 30 days) and its history (older
// than 120 days) in each log store; the rows of the second job stay.
func TestRetention(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"postgres", "filesystem"} {
		t.Run(store, func(t *testing.T) {
			dir := t.TempDir()
			yaml := ""
			if store == "filesystem" {
				yaml = "logStore:\n  type: filesystem\n  filesystem:\n    dir: " + dir + "\n"
			}
			f := newFleet(t, fleetOptions{YAML: yaml})
			_, _, hook := f.startAll()
			f.waitPoolCheck()
			s := script{Stdout: []string{`{"level":30,"msg":"a line of the job"}`}}
			oldID, _ := f.pushJob(hook, repoAppID, repoApp, "it18-old", s)
			f.historyOf(oldID, 90*time.Second)
			newID, _ := f.pushJob(hook, repoLibID, repoLib, "it18-new", s)
			f.historyOf(newID, 90*time.Second)
			for _, id := range []string{oldID, newID} {
				r := f.rowsOf(id)
				if r.history != 1 || r.chunks == 0 || r.stored != 2 || r.results != 1 {
					t.Fatalf("rows of %s before the cleanup: %+v", id, r)
				}
				if store == "filesystem" && len(filesOf(t, dir, id)) == 0 {
					t.Fatalf("no debug log file of %s in the filesystem store", id)
				}
			}

			f.moveClock(oldID, 121*24*time.Hour)
			f.waitTaskDone(f.fireTask(model.TaskLogExpire), 60*time.Second)
			f.waitTaskDone(f.fireTask(model.TaskRetention), 60*time.Second)

			old, kept := f.rowsOf(oldID), f.rowsOf(newID)
			if old.history != 0 || old.attempts != 0 || old.results != 0 || old.chunks != 0 || old.stored != 0 {
				t.Errorf("rows of the old job after the cleanup: %+v, want none", old)
			}
			if kept.history != 1 || kept.attempts != 1 || kept.results != 1 || kept.chunks == 0 || kept.stored != 2 {
				t.Errorf("rows of the new job after the cleanup: %+v, want all", kept)
			}
			if store == "filesystem" {
				if files := filesOf(t, dir, oldID); len(files) != 0 {
					t.Errorf("files of the old job are still in the store: %v", files)
				}
				if len(filesOf(t, dir, newID)) == 0 {
					t.Errorf("the debug log file of the new job is gone")
				}
			}
			if n := f.count(`SELECT count(*) FROM plumbline.job_artifact_part p JOIN plumbline.job_artifact a ON a.id = p.artifact_id
WHERE a.job_id = $1`, oldID); n != 0 {
				t.Errorf("%d artifact parts of the old job are still there", n)
			}
		})
	}
}
