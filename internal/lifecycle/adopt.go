package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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
	secList, err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).List(ctx, opts)
	c.observe(verbList, resSecrets, err, true)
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
	secrets := map[string]*corev1.Secret{}
	for i := range secList.Items {
		s := &secList.Items[i]
		if id := s.Labels[jobpod.LabelJob]; s.Name == jobpod.JobName(id) {
			secrets[id] = s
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
			js.tokens, _ = c.jobSecretTokens(sec, nil, "", pod.Annotations[jobpod.AnnotRepo])
		}
		delete(secrets, key)
		c.revokeTokens(ctx, js)
		if err := c.deleteObjects(ctx, js, nil); err != nil {
			c.o.Log.Warn("lifecycle: delete of an orphan Pod failed", "job_id", key, "error", err.Error())
		}
	}
	for key, sec := range secrets {
		id, err := model.ParseJobID(key)
		if err != nil || c.skip(id.UUID(), seq0) || len(sec.OwnerReferences) > 0 {
			continue // a Secret with an owner goes with its Pod (garbage collector)
		}
		// Secret without an owner and without a Pod: revoke, then delete.
		js := newJobState(ClaimedJob{ID: key}, id.UUID())
		js.tokens, _ = c.jobSecretTokens(sec, nil, "", "")
		c.revokeTokens(ctx, js)
		if err := c.deleteSecret(ctx, sec.Name); err != nil {
			c.o.Log.Warn("lifecycle: delete of an orphan Secret failed", "job_id", key, "error", err.Error())
		}
	}
	return nil
}

// adoptRow handles one active row of the snapshot at seq0 with its Pod and
// Secret (each may be nil). It first reserves the job (reserve), so it acts
// only on a row that no Start or end changed after the snapshot, and a
// Start that comes later finds the job tracked.
func (c *Controller) adoptRow(ctx context.Context, t *term, seq0 uint64, a queue.ActiveJob, pod *corev1.Pod, sec *corev1.Secret) error {
	f := t.f
	job := c.rowJob(a, pod, f.Epoch)
	js := newJobState(job, a.JobID)
	// The fields come from the snapshot and are set before reserve: until
	// reserve, no other goroutine (onPod, Cancel) sees js. After reserve,
	// each write is under js.mu.
	js.state, js.cancelReq = a.State, a.Cancel
	if sec != nil {
		js.tokens, js.secrets = c.jobSecretTokens(sec, a.TokenExpiresAt, a.TenantID, a.RepoFullName)
	}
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
		if v := sec.Data[jobconfig.KeyJobToken]; len(v) > 0 {
			c.o.Redact(v)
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
	if sec != nil && !hasOwner(sec, pod) {
		if err := c.patchOwner(ctx, pod); err != nil {
			log.Warn("lifecycle: owner patch at adoption failed", "error", err.Error())
		}
	}
	if a.State == model.JobClaimed {
		// The old leader stopped after the Pod create and before the write
		// starting (ADR-026). The values come from the objects.
		digest, version := imageParts(containerImage(pod))
		err := c.o.Queue.MarkStarting(ctx, f, queue.Starting{
			JobID: a.JobID, Attempt: a.Attempt, PodName: pod.Name, ImageDigest: digest, RenovateVersion: version,
			// A token lives 3600 s from its mint, and the mint was before now.
			TokenExpiresAt: time.Now().Add(time.Hour), SizeClass: model.SizeClass(job.SizeClass),
		})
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

// jobSecretTokens reads the tokens of a job Secret (secretTokens) for the
// tenant and the repository of the job. An orphan Pod or Secret has no row:
// tenant and repo are then empty, and the Secret gives them (the tenant
// label, Spec 5.2.1, and the key repositories of config.json, Spec 5.4).
func (c *Controller) jobSecretTokens(s *corev1.Secret, expires *time.Time, tenant, repo string) ([]platform.JobToken, [][]byte) {
	var cfg struct {
		Endpoint     string   `json:"endpoint"`
		Repositories []string `json:"repositories"`
	}
	_ = json.Unmarshal(s.Data[jobconfig.KeyConfig], &cfg) // secretTokens reports nothing for a bad key either
	if tenant == "" {
		tenant = s.Labels[jobpod.LabelTenant]
	}
	if repo == "" && len(cfg.Repositories) == 1 {
		repo = cfg.Repositories[0]
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = string(c.o.Config.Platform.Endpoint)
	}
	var presets []string
	if tn, _ := c.tenantOf(tenant); tn != nil && repo != "" {
		presets = jobconfig.PresetRepositories(*tn, repo)
	}
	return secretTokens(s, expires, endpoint, presets)
}

// secretTokens reads the job token and the preset token from the key
// config.json of a job Secret (Spec 5.5.8, Spec 5.10.6), and the redact
// lines. The job token is the key token. The preset token is the token of a
// github host rule whose matchHost is the endpoint of the job, then
// repos/<owner>/<repo>/ for one of presets, the preset repositories of the
// tenant for the job repository (Spec 5.5.8). The match ignores the case, as
// the names of GitHub do.
//
// Design choice: a tenant host rule can have the same form (Spec 9.2 puts no
// limit on matchHost), so only the names of presets count, and without
// presets no rule is taken: a tenant credential never goes to the revoke of
// the job endpoint (Spec 5.5.3 revokes the job token and the preset token
// only). One preset token covers all names of the job, so one name that is
// still configured finds it after a configuration change. If the change
// removed all names of the job, the preset token is not found; it expires
// within 1 hour (Spec 5.5.8), the accepted risk of a lost revoke (Spec
// 5.5.2).
func secretTokens(s *corev1.Secret, expires *time.Time, endpoint string, presets []string) ([]platform.JobToken, [][]byte) {
	var cfg struct {
		Token     string `json:"token"`
		HostRules []struct {
			HostType  string `json:"hostType"`
			MatchHost string `json:"matchHost"`
			Token     string `json:"token"`
		} `json:"hostRules"`
	}
	var exp time.Time
	if expires != nil {
		exp = *expires
	}
	if endpoint != "" && !strings.HasSuffix(endpoint, "/") {
		endpoint += "/" // as jobconfig presetRule
	}
	hosts := make([]string, 0, len(presets))
	for _, p := range presets {
		hosts = append(hosts, endpoint+"repos/"+p+"/")
	}
	var out []platform.JobToken
	if err := json.Unmarshal(s.Data[jobconfig.KeyConfig], &cfg); err == nil {
		if cfg.Token != "" {
			out = append(out, platform.JobToken{Value: cfg.Token, ExpiresAt: exp})
		}
		var preset []string
		for _, r := range cfg.HostRules {
			if r.HostType != "github" || r.Token == "" || r.Token == cfg.Token || endpoint == "" {
				continue
			}
			if slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, r.MatchHost) }) {
				preset = appendNew(preset, r.Token)
			}
		}
		for _, v := range preset {
			out = append(out, platform.JobToken{Value: v, ExpiresAt: exp})
		}
	}
	return out, redactLines(s.Data[jobconfig.KeyRedact])
}

func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}
