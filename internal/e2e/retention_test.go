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

// TestRetention is IT-18 (Spec 3.6, FR-RPT-017, NFR-DATA-005): four jobs
// run; the clock moves 121 days for the first one, 60 days for the second
// one and 29 days for the third one. The fires of log-cleanup (log-expire,
// plumbline-api) and history-cleanup (retention, the controller) remove the
// logs older than retention.jobLogDays (30) and the history older than
// retention.historyDays (120) in each log store; the other rows stay. The
// job of 60 days is between the two limits, so a rule that takes the wrong
// one of the two settings fails.
func TestRetention(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"postgres", "filesystem"} {
		t.Run(store, func(t *testing.T) {
			dir := t.TempDir()
			yaml := ""
			if store == "filesystem" {
				yaml = "logStore:\n  type: filesystem\n  filesystem:\n    dir: " + dir + "\n"
			}
			f := newFleet(t, fleetOptions{YAML: yaml, Installations: fourRepos()})
			_, _, hook := f.startAll()
			f.waitPoolCheck()
			s := script{Stdout: []string{`{"level":30,"msg":"a line of the job"}`}}
			oldID, _ := f.pushJob(hook, repoAppID, repoApp, "it18-old", s)
			f.historyOf(oldID, 90*time.Second)
			midID, _ := f.pushJob(hook, repoSvcID, repoSvc, "it18-mid", s)
			f.historyOf(midID, 90*time.Second)
			recentID, _ := f.pushJob(hook, repoWebID, repoWeb, "it18-recent", s)
			f.historyOf(recentID, 90*time.Second)
			newID, _ := f.pushJob(hook, repoLibID, repoLib, "it18-new", s)
			f.historyOf(newID, 90*time.Second)
			for _, id := range []string{oldID, midID, recentID, newID} {
				r := f.rowsOf(id)
				if r.history != 1 || r.chunks == 0 || r.stored != 2 || r.results != 1 {
					t.Fatalf("rows of %s before the cleanup: %+v", id, r)
				}
				if store == "filesystem" && len(filesOf(t, dir, id)) == 0 {
					t.Fatalf("no debug log file of %s in the filesystem store", id)
				}
			}

			f.moveClock(oldID, 121*24*time.Hour)
			f.moveClock(midID, 60*24*time.Hour)
			f.moveClock(recentID, 29*24*time.Hour)
			f.waitTaskDone(f.fireTask(model.TaskLogExpire), 60*time.Second)
			f.waitTaskDone(f.fireTask(model.TaskRetention), 60*time.Second)

			// Older than both limits: all rows go.
			if old := f.rowsOf(oldID); old.history != 0 || old.attempts != 0 || old.results != 0 || old.chunks != 0 || old.stored != 0 {
				t.Errorf("rows of the job of 121 days after the cleanup: %+v, want none", old)
			}
			// Older than the log TTL, younger than the history TTL: the
			// stored debug log and report go (their rows stay in state
			// deleted until the history TTL); the history, attempt and
			// result rows stay.
			if mid := f.rowsOf(midID); mid.history != 1 || mid.attempts != 1 || mid.results != 1 || mid.chunks != 0 ||
				mid.stored != 0 || mid.artifacts != 2 {
				t.Errorf("rows of the job of 60 days after the cleanup: %+v, want history, attempt, result and 2 deleted artifacts", mid)
			}
			// Younger than the log TTL: the stored artifacts stay. Its
			// stdout chunks go after retention.liveLogChunkDays (2 days),
			// because the job has a stored debug log (Spec 3.6.2), so the
			// chunks are not checked.
			if recent := f.rowsOf(recentID); recent.history != 1 || recent.attempts != 1 || recent.results != 1 || recent.stored != 2 {
				t.Errorf("rows of the job of 29 days after the cleanup: %+v, want history, attempt, result and 2 stored artifacts", recent)
			}
			if kept := f.rowsOf(newID); kept.history != 1 || kept.attempts != 1 || kept.results != 1 || kept.chunks == 0 || kept.stored != 2 {
				t.Errorf("rows of the new job after the cleanup: %+v, want all", kept)
			}
			if store == "filesystem" {
				for _, id := range []string{oldID, midID} {
					if files := filesOf(t, dir, id); len(files) != 0 {
						t.Errorf("files of the expired job %s are still in the store: %v", id, files)
					}
				}
				for _, id := range []string{recentID, newID} {
					if len(filesOf(t, dir, id)) == 0 {
						t.Errorf("the debug log file of the job %s is gone", id)
					}
				}
			}
			for _, id := range []string{oldID, midID} {
				if n := f.count(`SELECT count(*) FROM plumbline.job_artifact_part p JOIN plumbline.job_artifact a ON a.id = p.artifact_id
WHERE a.job_id = $1`, id); n != 0 {
					t.Errorf("%d artifact parts of the expired job %s are still there", n, id)
				}
			}
		})
	}
}

// TestRetentionSettings is the role wiring of IT-18 with values that are not
// the defaults (Spec 9.2 retention.jobLogDays, Spec 3.6.2): the api role
// stores the debug log and the report with expires_at = now() +
// retention.jobLogDays (7), and after 8 days log-expire removes them while
// the history of the job stays.
func TestRetentionSettings(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{YAML: "retention:\n  jobLogDays: 7\n"})
	_, _, hook := f.startAll()
	f.waitPoolCheck()
	id, _ := f.pushJob(hook, repoAppID, repoApp, "it18-settings", script{})
	f.historyOf(id, 90*time.Second)
	if n := f.count(`SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND state = 'stored'
  AND expires_at BETWEEN stored_at + interval '7 days' - interval '1 minute' AND stored_at + interval '7 days' + interval '1 minute'`, id); n != 2 {
		t.Fatalf("%d stored artifacts expire retention.jobLogDays (7 days) after the upload, want 2 (debug log and report)", n)
	}
	f.moveClock(id, 8*24*time.Hour)
	f.waitTaskDone(f.fireTask(model.TaskLogExpire), 60*time.Second)
	f.waitTaskDone(f.fireTask(model.TaskRetention), 60*time.Second)
	if r := f.rowsOf(id); r.stored != 0 || r.history != 1 || r.attempts != 1 || r.results != 1 {
		t.Errorf("rows after 8 days: %+v, want no stored artifact and the history, attempt and result rows", r)
	}
}
