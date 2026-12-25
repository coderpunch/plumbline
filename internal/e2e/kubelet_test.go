package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	fakerest "k8s.io/client-go/rest/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
)

// script is what the simulated job VM of one job Pod does. The zero value
// is a good run: Pending, Running, the stdout lines, the uploads of the
// wrapper in the order of Spec 7.5, exit code 0.
type script struct {
	// Stdout are the lines of the container renovate. The placeholders
	// {jobToken}, {presetToken} and {jobApiToken} take the values of the
	// job Secret.
	Stdout []string
	// DebugLog are the lines of the debug log upload; nil gives a log with
	// a line "Repository finished" of Result and Status.
	DebugLog []string
	Result   string // default "done"
	Status   string // default "activated"
	ExitCode int32
	// Hold keeps the container running until it is closed or the Pod is
	// deleted; a delete is the SIGTERM of a cancel (Spec 5.10.1).
	Hold chan struct{}
	// NoUploads skips the wrapper calls.
	NoUploads bool
	// PackageFiles is the packageFiles object of the report (JSON); ""
	// gives {} (the package index of Spec 7.7 then has no rows).
	PackageFiles string
	// Branches is the branches array of the report (JSON); "" leaves it
	// out. A branch with prNo, prTitle and branchName makes the ingest
	// write the pull request row and its event pr.created (Spec 7.6 step
	// 5, Spec 7.9).
	Branches string
}

// upload is the answer of one job API call of the wrapper.
type upload struct {
	Method, Path string
	Code         int
	Body         string
}

// jobSecret is the content of the job Secret as the wrapper reads it
// (Spec 5.2.5).
type jobSecret struct {
	Name        string
	ConfigJSON  []byte
	Env         string
	JobAPIToken string
	JobAPIURL   string
	CA          []byte
	Redact      []string
	GitHubToken string // the token of config.json
	PresetToken string // the preset token in config.json, if any
}

// simRun is the record of one simulated job Pod.
type simRun struct {
	Pod    string
	UID    string
	JobID  string
	Secret *jobSecret

	mu       sync.Mutex
	uploads  []upload
	phases   []string
	finished chan struct{}
}

func (r *simRun) addUpload(u upload) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uploads = append(r.uploads, u)
}

// Uploads returns the job API answers in order.
func (r *simRun) Uploads() []upload {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]upload(nil), r.uploads...)
}

func (r *simRun) phase(p string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phases = append(r.phases, p)
}

// Phases returns the phases that the simulator wrote.
func (r *simRun) Phases() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.phases...)
}

// kubelet is the simulator of the kubelet and the job VM: it moves each job
// Pod of plumbline-jobs through Pending, Running and Succeeded or Failed with
// an exit code, serves the log of the container renovate (GET pods/log
// with timestamps), and plays the job API calls of the wrapper. A check
// Pod of Spec 5.16 passes with exit code 0.
type kubelet struct {
	t *testing.T
	f *fleet

	mu       sync.Mutex
	jobAPI   string
	scripts  map[string]*script // by job ID
	def      script
	runs     map[string]*simRun // by Pod UID
	byJob    map[string][]*simRun
	logs     map[string][]logLine // by Pod name: the current container log
	lastTS   time.Time
	onDelete func(pod string, force bool)
}

type logLine struct {
	ts   time.Time
	text string
}

func newKubelet(t *testing.T, f *fleet) *kubelet {
	k := &kubelet{t: t, f: f, scripts: map[string]*script{}, runs: map[string]*simRun{},
		byJob: map[string][]*simRun{}, logs: map[string][]logLine{}}
	f.kube.PrependReactor("delete", "pods", k.gracefulDelete)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); k.loop(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return k
}

func (k *kubelet) setJobAPI(addr string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.jobAPI = addr
}

// setScript sets the script of a job; setDefault the script of all others.
func (k *kubelet) setScript(jobID string, s script) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.scripts[jobID] = &s
}

func (k *kubelet) setDefault(s script) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.def = s
}

// runsOf returns the simulated Pods of a job in the order of their create.
func (k *kubelet) runsOf(jobID string) []*simRun {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]*simRun(nil), k.byJob[jobID]...)
}

// waitRun waits for the first Pod of the job.
func (k *kubelet) waitRun(jobID string, limit time.Duration) *simRun {
	k.t.Helper()
	var r *simRun
	eventually(k.t, limit, "a Pod of job "+jobID, func() bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		if rs := k.byJob[jobID]; len(rs) > 0 && rs[0].Secret != nil {
			r = rs[0]
			return true
		}
		return false
	})
	return r
}

// logsFor returns the container log of the Pod: the lines with RFC3339Nano
// time stamps after sinceTime (GET pods/log with timestamps=true).
func (k *kubelet) logsFor(pod string, opts *corev1.PodLogOptions) []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	var b bytes.Buffer
	for _, l := range k.logs[pod] {
		if opts != nil && opts.SinceTime != nil && !l.ts.After(opts.SinceTime.Time) {
			continue
		}
		b.WriteString(l.ts.Format(time.RFC3339Nano) + " " + l.text + "\n")
	}
	return b.Bytes()
}

// kubeClient is the clientset of the controllers: the fake clientset with
// a pods/log stream of the simulated container log. The GetLogs of the fake
// clientset does not carry the Pod name to a reactor.
type kubeClient struct {
	*fake.Clientset
	k *kubelet
}

func (c kubeClient) CoreV1() corev1client.CoreV1Interface {
	return coreClient{CoreV1Interface: c.Clientset.CoreV1(), k: c.k}
}

type coreClient struct {
	corev1client.CoreV1Interface
	k *kubelet
}

func (c coreClient) Pods(ns string) corev1client.PodInterface {
	return podClient{PodInterface: c.CoreV1Interface.Pods(ns), k: c.k, ns: ns}
}

type podClient struct {
	corev1client.PodInterface
	k  *kubelet
	ns string
}

func (p podClient) GetLogs(name string, opts *corev1.PodLogOptions) *rest.Request {
	logs := p.k.logsFor(name, opts)
	c := &fakerest.RESTClient{
		Client: fakerest.CreateHTTPClient(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(logs))}, nil
		}),
		NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		GroupVersion:         corev1.SchemeGroupVersion,
		VersionedAPIPath:     fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/log", p.ns, name),
	}
	return c.Request()
}

// print appends a line to the container log of the Pod.
func (k *kubelet) print(pod, text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	ts := time.Now().UTC()
	if !ts.After(k.lastTS) {
		ts = k.lastTS.Add(time.Microsecond)
	}
	k.lastTS = ts
	k.logs[pod] = append(k.logs[pod], logLine{ts: ts, text: text})
}

// loop finds the new Pods of plumbline-jobs and starts their simulation.
func (k *kubelet) loop(ctx context.Context) {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		pods, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			continue
		}
		for i := range pods.Items {
			p := pods.Items[i]
			uid := string(p.UID)
			if uid == "" {
				uid = p.Name + "/" + p.ResourceVersion + "/" + p.CreationTimestamp.String()
			}
			k.mu.Lock()
			old, seen := k.runs[uid]
			if seen && p.DeletionTimestamp != nil {
				select {
				case <-old.finished:
					k.mu.Unlock()
					k.finishDelete(ctx, old)
					continue
				default:
				}
			}
			if !seen {
				r := &simRun{Pod: p.Name, UID: uid, JobID: p.Labels[jobpod.LabelJob],
					finished: make(chan struct{})}
				k.runs[uid] = r
				if r.JobID != "" {
					k.byJob[r.JobID] = append(k.byJob[r.JobID], r)
				}
				delete(k.logs, p.Name) // a new attempt has a new container log
				k.mu.Unlock()
				wg.Go(func() {
					defer close(r.finished)
					if p.Labels[jobpod.LabelKind] == jobpod.KindJob {
						k.runJob(ctx, &p, r)
					} else {
						k.runCheck(ctx, &p, r)
					}
				})
				continue
			}
			k.mu.Unlock()
		}
	}
}

// gracefulDelete is the API server side of a Pod delete with a grace
// period: the Pod gets its deletionTimestamp and stays until the kubelet
// confirms the stop (a delete with gracePeriodSeconds 0). The container
// gets SIGTERM (Spec 5.10.1). The fake clientset alone deletes at once.
func (k *kubelet) gracefulDelete(a k8stesting.Action) (bool, runtime.Object, error) {
	da, ok := a.(k8stesting.DeleteAction)
	if !ok || a.GetNamespace() != jobpod.Namespace {
		return false, nil, nil
	}
	if g := da.GetDeleteOptions().GracePeriodSeconds; g != nil && *g == 0 {
		k.noteDelete(da.GetName(), true)
		return false, nil, nil
	}
	gvr := corev1.SchemeGroupVersion.WithResource("pods")
	obj, err := k.f.kube.Tracker().Get(gvr, jobpod.Namespace, da.GetName())
	if err != nil {
		return false, nil, nil // the default reaction answers 404
	}
	p := obj.(*corev1.Pod).DeepCopy()
	k.noteDelete(p.Name, false)
	if p.DeletionTimestamp == nil {
		now := metav1.Now()
		p.DeletionTimestamp = &now
		grace := int64(30)
		if p.Spec.TerminationGracePeriodSeconds != nil {
			grace = *p.Spec.TerminationGracePeriodSeconds
		}
		p.DeletionGracePeriodSeconds = &grace
		if err := k.f.kube.Tracker().Update(gvr, p, jobpod.Namespace); err != nil {
			return true, nil, err
		}
	}
	return true, nil, nil
}

// noteDelete records a delete call and calls the hook of the test.
func (k *kubelet) noteDelete(pod string, force bool) {
	k.mu.Lock()
	h := k.onDelete
	k.mu.Unlock()
	if h != nil {
		h(pod, force)
	}
}

// setOnDelete sets a hook that runs at each delete call of a job or check
// Pod, inside the fake clientset (it must not call the clientset).
func (k *kubelet) setOnDelete(h func(pod string, force bool)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.onDelete = h
}

// terminating reports whether the Pod has a deletionTimestamp.
func (k *kubelet) terminating(ctx context.Context, r *simRun) bool {
	p, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).Get(ctx, r.Pod, metav1.GetOptions{})
	return err == nil && string(p.UID) == r.UID && p.DeletionTimestamp != nil
}

// finishDelete confirms the stop of a terminating Pod: the delete with
// gracePeriodSeconds 0.
func (k *kubelet) finishDelete(ctx context.Context, r *simRun) {
	zero := int64(0)
	_ = k.f.kube.CoreV1().Pods(jobpod.Namespace).Delete(ctx, r.Pod, metav1.DeleteOptions{GracePeriodSeconds: &zero,
		Preconditions: &metav1.Preconditions{UID: (*types.UID)(&r.UID)}})
}

// setStatus changes the status of the Pod; it reports false if the Pod is
// gone or another Pod has the name now.
func (k *kubelet) setStatus(ctx context.Context, r *simRun, mod func(*corev1.PodStatus)) bool {
	for range 20 {
		p, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).Get(ctx, r.Pod, metav1.GetOptions{})
		if err != nil || (p.UID != "" && string(p.UID) != r.UID) {
			return false
		}
		mod(&p.Status)
		_, err = k.f.kube.CoreV1().Pods(jobpod.Namespace).UpdateStatus(ctx, p, metav1.UpdateOptions{})
		if err == nil {
			return true
		}
		if apierrors.IsNotFound(err) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func (k *kubelet) gone(ctx context.Context, r *simRun) bool {
	p, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).Get(ctx, r.Pod, metav1.GetOptions{})
	return apierrors.IsNotFound(err) || (err == nil && p.UID != "" && string(p.UID) != r.UID)
}

func pending(s *corev1.PodStatus) {
	s.Phase = corev1.PodPending
	s.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}}
	s.ContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.ContainerName,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}
}

func runningAt(at time.Time) func(*corev1.PodStatus) {
	return func(s *corev1.PodStatus) {
		s.Phase = corev1.PodRunning
		s.InitContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.InitContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}}}
		s.ContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.ContainerName, Ready: true,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(at)}}}}
	}
}

func terminated(started time.Time, code int32, msg string) func(*corev1.PodStatus) {
	return func(s *corev1.PodStatus) {
		s.Phase = corev1.PodSucceeded
		reason := "Completed"
		if code != 0 {
			s.Phase, reason = corev1.PodFailed, "Error"
		}
		s.ContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.ContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: code, Reason: reason, Message: msg, StartedAt: metav1.NewTime(started), FinishedAt: metav1.Now(),
			}}}}
	}
}

// runCheck passes a configuration check Pod (Spec 5.16.5: exit code 0).
func (k *kubelet) runCheck(ctx context.Context, p *corev1.Pod, r *simRun) {
	if !k.setStatus(ctx, r, pending) {
		return
	}
	started := time.Now()
	if !k.setStatus(ctx, r, runningAt(started)) {
		return
	}
	k.setStatus(ctx, r, terminated(started, 0, "the configuration is valid"))
}

func (k *kubelet) scriptOf(jobID string) script {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s, ok := k.scripts[jobID]; ok {
		return *s
	}
	return k.def
}

// runJob is the life of one job Pod.
func (k *kubelet) runJob(ctx context.Context, p *corev1.Pod, r *simRun) {
	s := k.scriptOf(r.JobID)
	sec, err := k.readSecret(ctx, p.Name)
	if err != nil {
		// The kubelet cannot mount the Secret volume: the Pod stays
		// Pending until it is deleted.
		r.phase("NoSecret")
		return
	}
	k.mu.Lock()
	r.Secret = sec
	k.mu.Unlock()
	if !k.setStatus(ctx, r, func(st *corev1.PodStatus) { pending(st) }) {
		return
	}
	r.phase("Pending")
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	if !k.setStatus(ctx, r, runningAt(started)) {
		return
	}
	r.phase("Running")
	if pod, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).Get(ctx, p.Name, metav1.GetOptions{}); err == nil && pod.Spec.NodeName == "" {
		pod.Spec.NodeName = "kata-1"
		_, _ = k.f.kube.CoreV1().Pods(jobpod.Namespace).Update(ctx, pod, metav1.UpdateOptions{})
	}
	repl := strings.NewReplacer("{jobToken}", sec.GitHubToken, "{presetToken}", sec.PresetToken,
		"{jobApiToken}", sec.JobAPIToken)
	k.print(p.Name, `{"level":30,"msg":"Repository started","repository":"`+p.Annotations[jobpod.AnnotRepo]+`"}`)
	for _, l := range s.Stdout {
		k.print(p.Name, repl.Replace(l))
	}
	sigterm := false
	if s.Hold != nil {
		tick := time.NewTicker(50 * time.Millisecond)
	wait:
		for {
			select {
			case <-ctx.Done():
				tick.Stop()
				return
			case <-s.Hold:
				break wait
			case <-tick.C:
				if k.gone(ctx, r) || k.terminating(ctx, r) {
					sigterm = true
					break wait
				}
			}
		}
		tick.Stop()
	}
	result, status := s.Result, s.Status
	if result == "" {
		result = "done"
	}
	if status == "" {
		status = "activated"
	}
	code := s.ExitCode
	if sigterm {
		code = 143
	}
	if !sigterm {
		k.print(p.Name, fmt.Sprintf(`{"level":30,"msg":"Repository finished","result":%q,"status":%q,"durationMs":4321}`, result, status))
	}
	if !s.NoUploads {
		k.wrapperUploads(ctx, r, sec, s, code, sigterm, repl, result, status)
	}
	if k.gone(ctx, r) {
		return
	}
	if k.setStatus(ctx, r, terminated(started, code, "")) {
		r.phase(fmt.Sprintf("Terminated:%d", code))
	}
}

// readSecret reads the job Secret as the wrapper reads its mount.
func (k *kubelet) readSecret(ctx context.Context, name string) (*jobSecret, error) {
	var sec *corev1.Secret
	var err error
	for range 100 {
		sec, err = k.f.kube.CoreV1().Secrets(jobpod.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	js := &jobSecret{
		Name: name, ConfigJSON: sec.Data[jobconfig.KeyConfig], Env: string(sec.Data[jobconfig.KeyEnv]),
		JobAPIToken: strings.TrimSpace(string(sec.Data[jobconfig.KeyJobToken])),
		JobAPIURL:   strings.TrimSpace(string(sec.Data[jobconfig.KeyJobAPI])), CA: sec.Data[jobconfig.KeyCA],
	}
	for _, l := range strings.Split(string(sec.Data[jobconfig.KeyRedact]), "\n") {
		if l != "" {
			js.Redact = append(js.Redact, l)
		}
	}
	var cfg map[string]any
	if err := json.Unmarshal(js.ConfigJSON, &cfg); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	js.GitHubToken, _ = cfg["token"].(string)
	if hr, ok := cfg["hostRules"].([]any); ok {
		for _, h := range hr {
			m, _ := h.(map[string]any)
			if tok, _ := m["token"].(string); tok != "" && tok != js.GitHubToken && strings.HasPrefix(tok, "ghs_") {
				js.PresetToken = tok
			}
		}
	}
	return js, nil
}

// redact replaces each line of the key redact with **redacted**, as the
// wrapper does for the debug log and the report (Spec 5.3.3).
func (js *jobSecret) redact(s string) string {
	for _, v := range js.Redact {
		s = strings.ReplaceAll(s, v, "**redacted**")
	}
	return s
}

// wrapperUploads plays the job API calls of the wrapper (Spec 5.3, Spec 7.5):
// GET repo-cache, then PUT stats, log and report, then PUT repo-cache after
// exit code 0 without SIGTERM.
func (k *kubelet) wrapperUploads(ctx context.Context, r *simRun, sec *jobSecret, s script, code int32, sigterm bool,
	repl *strings.Replacer, result, status string) {
	k.mu.Lock()
	addr := k.jobAPI
	k.mu.Unlock()
	w, err := newWrapper(sec, addr)
	if err != nil {
		k.t.Errorf("wrapper: %v", err)
		return
	}
	c, _ := w.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, true, true)
	r.addUpload(c)
	stats := fmt.Sprintf(`{"exitCode":%d,"sigterm":%v,"disks":[{"source":"/dev/vda","target":"/tmp","sizeBytes":1000,"usedBytes":400,"usedPercent":40}]}`,
		code, sigterm)
	c, _ = w.call(ctx, http.MethodPut, "/job/v1/stats", []byte(stats), true, true)
	r.addUpload(c)
	lines := s.DebugLog
	if lines == nil {
		lines = []string{
			`{"level":20,"msg":"Repository config","fileName":"renovate.json","config":{"branchPrefix":"deps/"}}`,
			`{"level":20,"msg":"HTTP statistics","hosts":{"api.github.com":{"count":12}}}`,
		}
		if !sigterm {
			lines = append(lines, fmt.Sprintf(`{"level":30,"msg":"Repository finished","result":%q,"status":%q,"durationMs":4321}`, result, status))
		}
	}
	var log bytes.Buffer
	for _, l := range lines {
		log.WriteString(sec.redact(repl.Replace(l)) + "\n")
	}
	c, _ = w.call(ctx, http.MethodPut, "/job/v1/log", log.Bytes(), true, true)
	r.addUpload(c)
	repo := r.repo(k)
	pkgs := s.PackageFiles
	if pkgs == "" {
		pkgs = "{}"
	}
	branches := ""
	if s.Branches != "" {
		branches = `,"branches":` + s.Branches
	}
	report := fmt.Sprintf(`{"repositories":{%q:{"status":%q,"defaultBranch":"main","problems":[],"packageFiles":%s%s}}}`, repo, status, pkgs, branches)
	c, _ = w.call(ctx, http.MethodPut, "/job/v1/report", []byte(sec.redact(report)), true, true)
	r.addUpload(c)
	if code == 0 || sigterm {
		// The real wrapper skips the upload after SIGTERM (ADR-006); the
		// simulator sends it to check the refusal of a cancelled job.
		c, _ = w.call(ctx, http.MethodPut, "/job/v1/repo-cache", cacheFile(repo, "cGF5bG9hZA=="), true, true)
		r.addUpload(c)
	}
}

func (r *simRun) repo(k *kubelet) string {
	p, err := k.f.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), r.Pod, metav1.GetOptions{})
	if err == nil {
		return p.Annotations[jobpod.AnnotRepo]
	}
	return repoApp
}

// wrapper is the job API client of the wrapper.
type wrapper struct {
	sec    *jobSecret
	client *http.Client
	base   string
	token  string
}

func newWrapper(sec *jobSecret, addr string) (*wrapper, error) {
	c, err := jobAPIClient(sec.CA, addr)
	if err != nil {
		return nil, err
	}
	return &wrapper{sec: sec, client: c, base: strings.TrimSuffix(sec.JobAPIURL, "/"), token: sec.JobAPIToken}, nil
}

// call sends one job API request: gzip and the content hash of the decoded
// body when gz and hash are set (Spec 5.3.4, Spec 7.5).
func (w *wrapper) call(ctx context.Context, method, path string, body []byte, gz, hash bool) (upload, error) {
	return w.callWith(ctx, method, path, body, gz, hash, nil)
}

func (w *wrapper) callWith(ctx context.Context, method, path string, body []byte, gz, hash bool, hdr map[string]string) (upload, error) {
	var rd io.Reader
	if body != nil {
		if gz {
			var b bytes.Buffer
			zw := gzip.NewWriter(&b)
			_, _ = zw.Write(body)
			_ = zw.Close()
			rd = &b
		} else {
			rd = bytes.NewReader(body)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base+path, rd)
	if err != nil {
		return upload{}, err
	}
	if w.token != "" {
		req.Header.Set("Authorization", "Bearer "+w.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
		if gz {
			req.Header.Set("Content-Encoding", "gzip")
		}
		if hash {
			sum := sha256.Sum256(body)
			req.Header.Set("Plumbline-Content-SHA256", hex.EncodeToString(sum[:]))
		}
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return upload{Method: method, Path: path, Code: 0, Body: err.Error()}, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return upload{Method: method, Path: path, Code: resp.StatusCode, Body: string(b)}, nil
}
