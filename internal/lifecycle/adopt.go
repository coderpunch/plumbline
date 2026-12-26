package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// secretPage is the number of the job Secrets in one answer of the
// Kubernetes API (Spec 5.10.6). A Secret has at most 1 MiB, and the client
// holds the text of the answer and the decoded Secrets at the same time.
const secretPage = 5

// jobSecret is the part of a job Secret that the adoption needs.
type jobSecret struct {
	name     string
	owners   []metav1.OwnerReference
	tokens   []platform.JobToken // without the time of their end
	redact   [][]byte            // the redact lines
	apiToken []byte              // the job API token
	kvUser   bool                // the job has a Valkey user
}

// jobSecrets lists the job Secrets in pages. The key is the job ID. It leaves
// out the jobs that the adoption with the snapshot at seq0 skips.
func (c *Controller) jobSecrets(ctx context.Context, opts metav1.ListOptions, seq0 uint64) (map[string]*jobSecret, error) {
	out := map[string]*jobSecret{}
	for opts.Limit = secretPage; ; {
		list, err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).List(ctx, opts)
		c.observe(verbList, resSecrets, err, true)
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			s := &list.Items[i]
			key := s.Labels[jobpod.LabelJob]
			id, err := model.ParseJobID(key)
			if err != nil || s.Name != jobpod.JobName(key) || c.skip(id.UUID(), seq0) {
				continue
			}
			tokens, redact := secretTokens(s)
			out[key] = &jobSecret{
				name: s.Name, owners: s.OwnerReferences, tokens: tokens, redact: redact,
				apiToken: s.Data[jobconfig.KeyJobToken], kvUser: secretHasKVUser(s),
			}
		}
		if opts.Continue = list.Continue; opts.Continue == "" {
			return out, nil
		}
	}
}

// Adopt implements Launcher: the adoption of Spec 5.10.6 for the term of
// epoch. Run calls it itself after the watch has synced and at each resync;
// a second call is safe, because it leaves each tracked job alone.
func (c *Controller) Adopt(ctx context.Context, epoch int64) error {
	t := c.currentTerm()
	if t == nil || t.f.Epoch != epoch {
		return queue.ErrNotLeader
	}
	return c.adopt(ctx, t.f)
}

// adopt compares the job Pods and Secrets with the active rows (U-14). The
// first row of the table of Spec 5.10.6 that matches decides.
func (c *Controller) adopt(ctx context.Context, f queue.Fence) error {
	t := c.currentTerm()
	if t == nil {
		return queue.ErrNotLeader
	}
	seq0 := c.adoptSeq()
	defer c.adoptDone()
	rows, err := c.o.Queue.ListActive(ctx)
	if err != nil {
		return err
	}
	opts := metav1.ListOptions{LabelSelector: jobSelector.String()}
	podList, err := c.o.Kube.CoreV1().Pods(c.o.Namespace).List(ctx, opts)
	c.observe(verbList, resPods, err, true)
	if err != nil {
		return err
	}
	secrets, err := c.jobSecrets(ctx, opts, seq0)
	if err != nil {
		return err
	}
	pods := map[string]*corev1.Pod{}
	for i := range podList.Items {
		p := &podList.Items[i]
		if id := p.Labels[jobpod.LabelJob]; p.Name == jobpod.JobName(id) {
			pods[id] = p
		}
	}
	for _, a := range rows {
		key := a.JobID.String()
		pod, sec := pods[key], secrets[key]
		delete(pods, key)
		delete(secrets, key)
		if c.skip(a.JobID, seq0) {
			continue
		}
		if err := c.adoptRow(ctx, t, seq0, a, pod, sec); err != nil {
			if errors.Is(err, queue.ErrNotLeader) {
				return err
			}
			c.o.Log.Warn("lifecycle: adoption of a job failed", "job_id", key, "error", err.Error())
		}
	}
	for key, pod := range pods {
		id, err := model.ParseJobID(key)
		if err != nil || c.skip(id.UUID(), seq0) {
			continue
		}
		// Pod without an active row: revoke the tokens from the Secret and
		// delete the Pod and the Secret.
		c.o.Log.Warn("lifecycle: Pod without an active job row", "event", "orphan-pod", "job_id", key, "pod", pod.Name)
		js := newJobState(ClaimedJob{ID: key, Repository: pod.Annotations[jobpod.AnnotRepo]}, id.UUID())
		if sec := secrets[key]; sec != nil {
			js.tokens = sec.tokens
		}
		// Spec 5.10.6: "Delete the Valkey user, the Pod and the Secret", also
		// when the Secret is gone or has no RENOVATE_REDIS_URL (a missing
		// user is no error, Spec 6.3).
		js.kvUser = c.o.KV != nil
		delete(secrets, key)
		c.endCredentials(ctx, js)
		if err := c.deleteObjects(ctx, js, nil); err != nil {
			c.o.Log.Warn("lifecycle: delete of an orphan Pod failed", "job_id", key, "error", err.Error())
		}
	}
	for key, sec := range secrets {
		id, err := model.ParseJobID(key)
		if err != nil || c.skip(id.UUID(), seq0) || len(sec.owners) > 0 {
			continue // a Secret with an owner goes with its Pod (garbage collector)
		}
		// Secret without an owner and without a Pod: revoke, then delete.
		js := newJobState(ClaimedJob{ID: key}, id.UUID())
		js.tokens = sec.tokens
		// Design choice: the job of the Secret has no active row, so its
		// Valkey user goes before the Secret, as on each revoke path (Spec
		// 6.3).
		js.kvUser = c.o.KV != nil && sec.kvUser
		c.endCredentials(ctx, js)
		if err := c.deleteSecret(ctx, sec.name); err != nil {
			c.o.Log.Warn("lifecycle: delete of an orphan Secret failed", "job_id", key, "error", err.Error())
		}
	}
	return nil
}

// adoptRow handles one active row of the snapshot at seq0 with its Pod and
// Secret (each may be nil). It first reserves the job (reserve), so it acts
// only on a row that no Start or end changed after the snapshot, and a
// Start that comes later finds the job tracked.
func (c *Controller) adoptRow(ctx context.Context, t *term, seq0 uint64, a queue.ActiveJob, pod *corev1.Pod, sec *jobSecret) error {
	f := t.f
	job := c.rowJob(a, pod, f.Epoch)
	js := newJobState(job, a.JobID)
	// The fields come from the snapshot and are set before reserve: until
	// reserve, no other goroutine (onPod, Cancel) sees js. After reserve,
	// each write is under js.mu.
	js.state, js.cancelReq = a.State, a.Cancel
	if sec != nil {
		js.tokens, js.secrets = sec.tokens, sec.redact
		if a.TokenExpiresAt != nil {
			for i := range js.tokens {
				js.tokens[i].ExpiresAt = *a.TokenExpiresAt
			}
		}
	}
	c.adoptedKV(js, a.ValkeyUser, sec)
	if a.StartedAt != nil {
		js.startedAt = *a.StartedAt
	}
	js.running = a.State == model.JobRunning || (a.State == model.JobFinishing && a.StartedAt != nil)
	if a.Cancel != "" {
		js.stop = CancelByUser
		if a.Cancel.System() {
			js.stop = CancelSystem
		}
	}
	if pod != nil {
		js.pod = pod.DeepCopy()
		js.createdAt = pod.CreationTimestamp.Time
		js.podUID = pod.UID // the Pod of the row (Spec 5.10.6); onPod drops another (ofAttempt)
	} else {
		js.ending = true
	}
	if !c.reserve(t, js, seq0) {
		return nil
	}
	if sec != nil {
		// D-8: another replica minted the tokens of an adopted job.
		for _, tok := range js.tokens {
			c.o.Redact([]byte(tok.Value))
		}
		if len(sec.apiToken) > 0 {
			c.o.Redact(sec.apiToken)
		}
		// Spec 10.6 rule 5: the redact key of the adopted job (its tenant
		// secrets as another replica read them).
		for _, v := range js.secrets {
			c.o.Redact(v)
		}
	}
	log := c.o.Log.With("job_id", job.ID, "repo", job.Repository, "state", string(a.State))

	if pod == nil {
		// Row without a Pod: revoke the tokens if the Secret exists, delete
		// the Secret, map infra-failure (rule 5; rule 4 for a claimed row)
		// and run the retry of Spec 5.10.2.
		log.Warn("lifecycle: adoption found an active row without a Pod")
		c.runIn(t, js, func() {
			_, err := c.conclude(t.ctx, f, js, ending{
				pod: jobpod.PodFacts{ReachedRunning: a.State != model.JobClaimed, DeletedByOther: true},
			})
			t.fail(err)
		})
		return nil
	}
	// A Pod change between the Pod List above and reserve reached no
	// tracked job (onPod); take the newest Pod now (Spec 5.10.6 row 3).
	c.refreshPod(ctx, t, js, true)
	if sec != nil && !hasOwner(sec.owners, pod) {
		if err := c.patchOwner(ctx, pod); err != nil {
			log.Warn("lifecycle: owner patch at adoption failed", "error", err.Error())
		}
	}
	if a.State == model.JobClaimed {
		// The old leader stopped after the Pod create and before the write
		// starting (ADR-026). The values come from the objects.
		digest, version := imageParts(containerImage(pod))
		st := queue.Starting{
			JobID: a.JobID, Attempt: a.Attempt, PodName: pod.Name, ImageDigest: digest, RenovateVersion: version,
			// A token lives 3600 s from its mint, and the mint was before now.
			TokenExpiresAt: time.Now().Add(time.Hour), SizeClass: model.SizeClass(job.SizeClass),
		}
		if sec != nil && sec.kvUser {
			// Spec 5.10.6: the fixed name of step 4, for a job whose Secret
			// has RENOVATE_REDIS_URL (a job without a Valkey user has no
			// valkey_user, Spec 6.3).
			st.ValkeyUser = kvUserName(job.ID)
		}
		err := c.o.Queue.MarkStarting(ctx, f, st)
		if err != nil && !errors.Is(err, queue.ErrStateChanged) {
			c.untrack(js)
			return err
		}
		js.mu.Lock()
		js.state = model.JobStarting
		js.mu.Unlock()
	}
	log.Info("lifecycle: adopted a job Pod")
	c.runIn(t, js, func() { c.supervise(t, js) })
	return nil
}

// rowJob builds the ClaimedJob of an active row. The size class is the
// row's, else the Pod label, else the rules (a claimed row has none yet).
func (c *Controller) rowJob(a queue.ActiveJob, pod *corev1.Pod, epoch int64) ClaimedJob {
	job := ClaimedJob{
		ID: a.JobID.String(), Epoch: epoch, Tenant: a.TenantID, Pool: a.Pool, SizeClass: string(a.SizeClass),
		Repository: a.RepoFullName, InstallationID: a.InstallationID, Reason: a.Reason, Attempt: a.Attempt,
		CheckedBranches: a.CheckedBranches, RepoID: a.RepoID, OrgID: a.OrgID, Priority: a.Priority,
		Queue: a.Queue, LogKey: a.LogKey,
	}
	if p := c.poolOf(a.Pool); p != nil {
		class, timeout := c.runValues(*p, a.RepoFullName)
		job.TimeoutMinutes = timeout
		if job.SizeClass == "" {
			job.SizeClass = class
		}
	}
	if pod != nil && pod.Labels[jobpod.LabelClass] != "" && a.SizeClass == "" {
		job.SizeClass = pod.Labels[jobpod.LabelClass]
	}
	return job
}

func containerImage(pod *corev1.Pod) string {
	for _, ct := range pod.Spec.Containers {
		if ct.Name == jobpod.ContainerName {
			return ct.Image
		}
	}
	return ""
}

// secretTokens reads the tokens of a job Secret (Spec 5.5.8, Spec 5.10.6)
// and the redact lines. The job token is the key token of config.json. The
// preset token is the Secret key preset-token, which only a job with a
// preset token has. Adoption thus needs no configuration: a change of
// tenants[].presetRepositories after the start does not hide the preset
// token, and a tenant host rule is never taken for it.
func secretTokens(s *corev1.Secret) ([]platform.JobToken, [][]byte) {
	var cfg struct {
		Token string `json:"token"`
	}
	var out []platform.JobToken
	if err := json.Unmarshal(s.Data[jobconfig.KeyConfig], &cfg); err == nil && cfg.Token != "" {
		out = append(out, platform.JobToken{Value: cfg.Token})
	}
	if p := strings.TrimSpace(string(s.Data[jobconfig.KeyPresetToken])); p != "" && p != cfg.Token {
		out = append(out, platform.JobToken{Value: p})
	}
	return out, redactLines(s.Data[jobconfig.KeyRedact])
}
