package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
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
			js.tokens, _ = secretTokens(sec, nil, nil)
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
		js.tokens, _ = secretTokens(sec, nil, nil)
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
	js.state, js.cancelReq = a.State, a.Cancel
	if !c.reserve(t, js, seq0) {
		return nil
	}
	if sec != nil {
		var presets []string
		if tn, _ := c.tenantOf(a.TenantID); tn != nil {
			presets = jobconfig.PresetRepositories(*tn, a.RepoFullName)
		}
		js.tokens, js.secrets = secretTokens(sec, a.TokenExpiresAt, presets)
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
	log := c.o.Log.With("job_id", job.ID, "repo", job.Repository, "state", string(a.State))

	if pod == nil {
		// Row without a Pod: revoke the tokens if the Secret exists, delete
		// the Secret, map infra-failure (rule 5; rule 4 for a claimed row)
		// and run the retry of Spec 5.10.2.
		log.Warn("lifecycle: adoption found an active row without a Pod")
		js.ending = true
		c.runIn(t, js, func() {
			_, err := c.conclude(t.ctx, f, js, ending{
				pod: jobpod.PodFacts{ReachedRunning: a.State != model.JobClaimed, DeletedByOther: true},
			})
			t.fail(err)
		})
		return nil
	}
	js.pod = pod.DeepCopy()
	js.createdAt = pod.CreationTimestamp.Time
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
		js.state = model.JobStarting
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

// presetHost is the matchHost form of a preset host rule (Spec 5.5.8):
// the endpoint, then repos/<owner>/<repo>/.
var presetHost = regexp.MustCompile(`^https?://.+/repos/[^/]+/[^/]+/$`)

// secretTokens reads the job token and the preset token from the key
// config.json of a job Secret (Spec 5.5.8, Spec 5.10.6: the key token and
// each host rule whose matchHost has the preset form), and the redact
// lines. presets are the preset repositories of the tenant, when known: a
// rule for one of them is the preset rule, so a tenant host rule of the same
// form is not taken for the preset token. Without presets, or when no rule
// names one of them (the configuration changed), each distinct token of a
// rule of the preset form is returned: a token that is no installation token
// gets a harmless 401 or 403 from the revoke.
func secretTokens(s *corev1.Secret, expires *time.Time, presets []string) ([]platform.JobToken, [][]byte) {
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
	var out []platform.JobToken
	if err := json.Unmarshal(s.Data[jobconfig.KeyConfig], &cfg); err == nil {
		if cfg.Token != "" {
			out = append(out, platform.JobToken{Value: cfg.Token, ExpiresAt: exp})
		}
		var form, exact []string
		for _, r := range cfg.HostRules {
			if r.HostType != "github" || r.Token == "" || !presetHost.MatchString(r.MatchHost) {
				continue
			}
			form = appendNew(form, r.Token)
			for _, p := range presets {
				if strings.HasSuffix(r.MatchHost, "/repos/"+p+"/") {
					exact = appendNew(exact, r.Token)
				}
			}
		}
		if len(exact) == 0 {
			exact = form
		}
		for _, v := range exact {
			if v != cfg.Token {
				out = append(out, platform.JobToken{Value: v, ExpiresAt: exp})
			}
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
