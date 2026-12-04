package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
)

// TestCancelRunningJob is the logic of ET-04 in process (Spec 5.10.1,
// Spec 7.5 "Cancel and the job API", FR-EXEC-008, FR-EXEC-026): a cancel of
// a running job through the extension API. The controller revokes the
// GitHub token before it deletes the Pod; the container gets SIGTERM; the
// wrapper can still send stats, log and report, the repository cache gets
// 409 job-cancelled; the outcome is cancelled and finalize removes the
// job_cancel row.
func TestCancelRunningJob(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{YAML: apiYAML})
	_, api, hook := f.startAll()
	f.waitPoolCheck()
	hold := make(chan struct{})
	defer close(hold)
	id, run := f.pushJob(hook, repoAppID, repoApp, "et04", script{Hold: hold})

	var mu sync.Mutex
	var deletes []bool // the job token was valid at each delete of the job Pod
	f.sim.setOnDelete(func(pod string, force bool) {
		if pod == jobpod.JobName(id) && !force {
			mu.Lock()
			deletes = append(deletes, f.gh.TokenValid(run.Secret.GitHubToken))
			mu.Unlock()
		}
	})

	req, _ := http.NewRequest(http.MethodPost, "http://"+api.addr("api")+"/plumbline/v1/jobs/"+id+"/cancel", nil)
	req.Header.Set("Authorization", "Bearer "+serverSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(string(body), `"cancel-requested"`) {
		t.Fatalf("POST cancel: %d %s, want 202 cancel-requested", resp.StatusCode, body)
	}

	h := f.historyOf(id, 90*time.Second)
	if h.Outcome != "cancelled" || h.Attempts != 1 {
		t.Errorf("history %+v, want outcome cancelled", h)
	}
	mu.Lock()
	if len(deletes) == 0 || deletes[0] {
		t.Errorf("deletes of the job Pod %v: the job token must be revoked before the first delete", deletes)
	}
	mu.Unlock()
	if f.gh.TokenValid(run.Secret.GitHubToken) {
		t.Errorf("the job token is still valid")
	}
	// The wrapper after SIGTERM (Spec 7.5 step 4): the uploads until
	// expires_at, the repository cache refused.
	want := map[string]int{"/job/v1/stats": 204, "/job/v1/log": 204, "/job/v1/report": 204}
	var cacheCode int
	var cacheBody string
	for _, u := range run.Uploads() {
		if u.Method == http.MethodPut && u.Path == "/job/v1/repo-cache" {
			cacheCode, cacheBody = u.Code, u.Body
			continue
		}
		if w, ok := want[u.Path]; ok && u.Code != w {
			t.Errorf("%s after SIGTERM: %d %s, want %d", u.Path, u.Code, u.Body, w)
		}
	}
	if cacheCode != http.StatusConflict || !strings.Contains(cacheBody, "job-cancelled") {
		t.Errorf("repo-cache after the cancel: %d %s, want 409 job-cancelled", cacheCode, cacheBody)
	}
	var sigterm bool
	if err := f.admin.QueryRow(context.Background(), `SELECT exit_code_reported = 143 FROM plumbline.job_result WHERE job_id = $1`, id).
		Scan(&sigterm); err != nil || !sigterm {
		t.Errorf("job_result of the stats after SIGTERM: %v %v", sigterm, err)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, id); n != 0 {
		t.Errorf("the job_cancel row is still there after finalize")
	}
	if n := f.count(`SELECT count(*) FROM plumbline.repo_cache c JOIN plumbline.repo r ON r.id = c.repo_id WHERE r.full_name = $1`, repoApp); n != 0 {
		t.Errorf("a cancelled run stored a repository cache")
	}
	name := jobpod.JobName(id)
	eventually(t, 30*time.Second, "the delete of the Pod and the Secret", func() bool {
		_, perr := f.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
		_, serr := f.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
		return perr != nil && serr != nil
	})
}

// leaderOf returns the holder and the epoch of the controller lease.
func (f *fleet) leaderOf() (string, int64) {
	var holder string
	var epoch int64
	err := f.admin.QueryRow(context.Background(), `SELECT holder, epoch FROM plumbline.leader_lease WHERE name = 'controller'
  AND expires_at > now()`).Scan(&holder, &epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return holder, epoch
}

// TestControllerFailover is the logic of IT-05 and KT-07 in process
// (Spec 3.4, Spec 5.10.6, NFR-HA-001 to NFR-HA-003): two controllers; the
// leader stops while a job runs; the standby takes the lease inside one TTL
// without the start-up tasks, adopts the running job (no second Pod, the
// same row), and a write with the old epoch fails. The job ends under the
// new leader. Then both controllers are down while a Pod is lost and a Pod
// without a row appears: the next controller sends the row without a Pod
// through the retry rule and deletes the Pod without a row.
func TestControllerFailover(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	c0 := f.start("controller-0", config.RoleController, nil)
	eventually(t, 20*time.Second, "controller-0 leads", func() bool {
		h, _ := f.leaderOf()
		return strings.HasPrefix(h, "controller-0/")
	})
	c1 := f.start("controller-1", config.RoleController, nil)
	api := f.start("api-0", config.RoleAPI, nil)
	f.sim.setJobAPI(api.addr("job-api"))
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	f.waitPoolCheck()

	hold1 := make(chan struct{})
	id1, run1 := f.pushJob(hook, repoAppID, repoApp, "kt07-1", script{Hold: hold1})
	_, epoch1 := f.leaderOf()

	// The leader stops (the delete of the leader Pod: SIGTERM, Spec 3.4.2).
	f.stopRole(c0)
	var holder string
	var epoch2 int64
	eventually(t, 30*time.Second, "controller-1 takes the lease", func() bool {
		holder, epoch2 = f.leaderOf()
		return strings.HasPrefix(holder, "controller-1/")
	})
	if epoch2 <= epoch1 {
		t.Errorf("epoch %d after %d", epoch2, epoch1)
	}
	// Spec 4.2.7: a take inside one TTL of the old lease runs no start-up tasks.
	if l := c1.log.String(); !strings.Contains(l, `"msg":"lease taken"`) || strings.Contains(l, `"startup":true`) {
		t.Errorf("the lease take of controller-1 ran the start-up tasks or was not logged")
	}
	if n := strings.Count(c0.log.String(), `"msg":"appsync: done"`); n != 1 {
		t.Errorf("start-up App Sync ran %d times on controller-0, want 1", n)
	}
	// Spec 3.4.3: a write with the old epoch fails.
	err := leader.PoolFencer{Pool: f.admin, LockTimeout: time.Second}.WithFence(context.Background(),
		leader.Fence{Lease: leader.LeaseController, Holder: "controller-0/x", Epoch: epoch1},
		func(pgx.Tx) error { return nil })
	if !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("a fenced write with the old epoch %d: %v, want ErrNotLeader", epoch1, err)
	}
	// The adoption keeps the row and the Pod.
	time.Sleep(2 * time.Second)
	if rs := f.sim.runsOf(id1); len(rs) != 1 || rs[0].UID != run1.UID {
		t.Errorf("job 1 has %d Pods after the leader change, want its one Pod", len(rs))
	}
	f.waitState(id1, "running", 10*time.Second)
	close(hold1)
	if h := f.historyOf(id1, 90*time.Second); h.Outcome != "success" || h.Attempts != 1 {
		t.Errorf("job 1 under the new leader: %+v", h)
	}

	// Both controllers are down. A Pod of a running job is lost, and a job
	// Pod without a row appears.
	hold2 := make(chan struct{})
	defer close(hold2)
	id2, _ := f.pushJob(hook, repoLibID, repoLib, "kt07-2", script{Hold: hold2})
	f.stopRole(c1)
	zero := int64(0)
	if err := f.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), jobpod.JobName(id2),
		metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}
	orphanID := uuid.NewString()
	orphan := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: jobpod.JobName(orphanID), Namespace: jobpod.Namespace,
		Labels: map[string]string{jobpod.LabelName: jobpod.NameValue, jobpod.LabelKind: jobpod.KindJob, jobpod.LabelJob: orphanID}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: jobpod.ContainerName, Image: testImage}}}}
	f.sim.setScript(orphanID, script{Hold: hold2, NoUploads: true})
	if _, err := f.kube.CoreV1().Pods(jobpod.Namespace).Create(context.Background(), orphan, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.sim.setScript(id2, script{}) // the next attempt runs to its end
	f.start("controller-2", config.RoleController, nil)
	eventually(t, 60*time.Second, "the delete of the Pod without a row", func() bool {
		_, err := f.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), orphan.Name, metav1.GetOptions{})
		return err != nil
	})
	// Spec 5.10.6: the running row without a Pod goes through the retry rule.
	eventually(t, 60*time.Second, "the end of attempt 1 of job 2", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1 AND outcome IS NOT NULL`, id2) == 1
	})
	var outcome string
	_ = f.admin.QueryRow(context.Background(), `SELECT outcome FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1`, id2).Scan(&outcome)
	if outcome != "infra-failure" {
		t.Errorf("attempt 1 of job 2: outcome %s, want infra-failure", outcome)
	}
	h := f.historyOf(id2, 120*time.Second)
	if h.Outcome != "success" || h.Attempts != 2 {
		t.Errorf("job 2 after the retry: %+v, want success with 2 attempts", h)
	}
}
