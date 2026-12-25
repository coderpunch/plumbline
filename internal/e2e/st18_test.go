package e2e

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/roles"
)

// kubeRecorder records each object that a role creates through the fake
// clientset (job Secrets, check Secrets, Pods), as JSON. encoding/json writes
// the []byte values of Secret.Data as base64, so the recorder also keeps the
// decoded value of each Secret key (Data and StringData, also from a patch)
// as plain text: a search for the key bytes then sees the Secret values
// (ST-18: no job Secret contains the Mend key).
type kubeRecorder struct {
	mu      sync.Mutex
	objects []string
	// secrets maps a Secret name to the decoded text of each of its keys.
	secrets map[string][]string
}

func (r *kubeRecorder) install(c *k8sfake.Clientset) {
	c.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		var obj any
		var name string
		var values []string
		switch x := a.(type) {
		case k8stesting.CreateAction:
			obj = x.GetObject()
			name, values = secretValues(obj)
		case k8stesting.UpdateAction:
			obj = x.GetObject()
			name, values = secretValues(obj)
		case k8stesting.PatchAction:
			obj = string(x.GetPatch())
			if a.GetResource().Resource == "secrets" {
				name, values = x.GetName(), patchValues(x.GetPatch())
			}
		default:
			return false, nil, nil
		}
		b, _ := json.Marshal(obj)
		r.mu.Lock()
		r.objects = append(r.objects, a.GetResource().Resource+" "+string(b))
		for _, v := range values {
			r.objects = append(r.objects, "secret-value "+name+" "+v)
		}
		if values != nil {
			if r.secrets == nil {
				r.secrets = map[string][]string{}
			}
			r.secrets[name] = append(r.secrets[name], values...)
		}
		r.mu.Unlock()
		return false, nil, nil
	})
}

// secretValues returns the name and the plain text of each Data and
// StringData value of a Secret; nil for another object.
func secretValues(obj any) (string, []string) {
	s, ok := obj.(*corev1.Secret)
	if !ok {
		return "", nil
	}
	values := []string{}
	for k, v := range s.Data {
		values = append(values, k+"="+string(v))
	}
	for k, v := range s.StringData {
		values = append(values, k+"="+v)
	}
	return s.Name, values
}

// patchValues returns the plain text of each data (base64) and stringData
// value of a Secret patch; nil if the patch has neither.
func patchValues(patch []byte) []string {
	var p struct {
		Data       map[string]string `json:"data"`
		StringData map[string]string `json:"stringData"`
	}
	if json.Unmarshal(patch, &p) != nil || (p.Data == nil && p.StringData == nil) {
		return nil
	}
	values := []string{}
	for k, v := range p.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			b = []byte(v) // not base64: keep the text as it is
		}
		values = append(values, k+"="+string(b))
	}
	for k, v := range p.StringData {
		values = append(values, k+"="+v)
	}
	return values
}

func (r *kubeRecorder) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.objects, "\n")
}

// secret returns the decoded values of the Secret name, one per key.
func (r *kubeRecorder) secret(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.secrets[name], "\n")
}

// secretNames returns the names of the recorded Secrets with the prefix.
func (r *kubeRecorder) secretNames(prefix string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for n := range r.secrets {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

// mcRaw sends GET target to port 8443 of replica i through a raw TLS writer
// with the headers of a job and returns the status. The request line holds
// target byte for byte (no escape, no check of the Go client).
func (d *depotFleet) mcRaw(i int, target string) int {
	d.t.Helper()
	d.mu.Lock()
	addr := d.reps[i].addrs["mirror"]
	d.mu.Unlock()
	cfg := d.mirror.Transport.(*http.Transport).TLSClientConfig.Clone()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", addr, cfg)
	if err != nil {
		d.t.Fatalf("raw GET %q: %v", target, err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.Write([]byte("GET " + target + " HTTP/1.1\r\nHost: " + depotService + ":8443\r\n" +
		"Authorization: Bearer " + mcPlaceholder + "\r\nConnection: close\r\n\r\n")); err != nil {
		d.t.Fatalf("raw GET %q: %v", target, err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		d.t.Fatalf("raw GET %q: %v", target, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// fileRecorder wraps a ReadFile seam and records the paths it reads.
type fileRecorder struct {
	mu    sync.Mutex
	paths []string
	read  func(string) ([]byte, error)
}

func (r *fileRecorder) ReadFile(p string) ([]byte, error) {
	r.mu.Lock()
	r.paths = append(r.paths, p)
	r.mu.Unlock()
	return r.read(p)
}

func (r *fileRecorder) has(p string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.paths {
		if x == p {
			return true
		}
	}
	return false
}

// TestST18MergeConfidenceProxySecurity is ST-18 (Spec 6.12, Spec 7.8, Spec
// 11.12; FR-SUB-008, FR-SUB-009, NFR-SEC-006):
//   - the proxy answers 404 for each other path and 405 for each other
//     method on the two paths, without an upstream request;
//   - the Authorization and the Cookie of the client never reach Mend;
//   - the Mend key is in no object that the roles write to the cluster (job
//     Secrets with config.json and the env file, check Secrets, Pod specs),
//     in no table, in no component log and in no /metrics text;
//   - the controller and plumbline-api never read the key file: neither
//     the configuration load of their role nor the role at run time.
func TestST18MergeConfidenceProxySecurity(t *testing.T) {
	t.Parallel()
	kube := &kubeRecorder{}
	d, fake := mcFleet(t, kube.install)
	keyFile := d.env["PLUMBLINE_MC_KEY_FILE"]

	// The configuration load of the controller and of plumbline-api.
	for _, role := range []config.Role{config.RoleController, config.RoleAPI} {
		rec := &fileRecorder{read: osReadFile}
		cfg := d.loadWith(role, rec.ReadFile)
		if rec.has(keyFile) || cfg.Secrets.MergeConfidenceKey.Value() != "" {
			t.Errorf("the configuration load of %s read the Mend key file", role)
		}
	}
	ctrlFiles := &fileRecorder{read: osReadFile}
	apiFiles := &fileRecorder{read: osReadFile}
	ctrl := d.start("controller-0", config.RoleController, func(dp *roles.Deps) {
		dp.DepotDial, dp.ReadFile = d.dial, ctrlFiles.ReadFile
	})
	api := d.start("api-0", config.RoleAPI, func(dp *roles.Deps) { dp.DepotDial, dp.ReadFile = d.dial, apiFiles.ReadFile })
	hook := d.start("webhook-0", config.RoleWebhook, nil)
	d.sim.setJobAPI(api.addr("job-api"))
	d.waitPoolCheck()

	// Refused paths and methods: no upstream request. Each refused form of
	// Spec 6.12 "Paths" (M5 Q-92) goes through the listener of port 8443 of
	// a running replica, its server and its router, not only the handler
	// (UT-17).
	seg512, seg513 := strings.Repeat("a", 512), strings.Repeat("a", 513)
	for _, c := range []struct {
		method, path string
		code         int
	}{
		{http.MethodGet, "/mc/api/mc/json/npm/a/1", 404},
		{http.MethodGet, "/mc/api/other", 404},
		{http.MethodGet, "/mc/", 404},
		{http.MethodGet, "/mc", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/lodash/1/2/3", 404},
		// A query string, also an empty one.
		{http.MethodGet, "/mc/api/mc/availability?x=1", 404},
		{http.MethodGet, "/mc/api/mc/availability?", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/lodash/1/2?x=1", 404},
		// A final / and an empty segment.
		{http.MethodGet, "/mc/api/mc/availability/", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/lodash/1/2/", 404},
		{http.MethodGet, "/mc/api//mc/availability", 404},
		{http.MethodGet, "/mc/api/mc/json/npm//1/2", 404},
		// Dot segments, plain and escaped, with 4 segments after json/ (so
		// only the dot rule can refuse them).
		{http.MethodGet, "/mc/api/mc/json/npm/../1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/./1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/%2e%2e/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/%2E%2e/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/.%2e/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/%2e./1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/%2e/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/lodash/%2e%2e/%2e%2e", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/%2e%2e/%2e%2e/%2e%2e/x", 404},
		{http.MethodGet, "/mc/api/%2e%2e/mc/availability", 404},
		// The escape of a backslash.
		{http.MethodGet, "/mc/api/mc/json/npm/a%5cb/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/npm/a%5Cb/1/2", 404},
		// A segment above 512 escaped bytes.
		{http.MethodGet, "/mc/api/mc/json/npm/" + seg513 + "/1/2", 404},
		// A datasource that is not listed, and the compare is case-sensitive.
		{http.MethodGet, "/mc/api/mc/json/docker/lodash/1/2", 404},
		{http.MethodGet, "/mc/api/mc/json/NPM/lodash/1/2", 404},
		// Other methods on the two paths.
		{http.MethodPost, "/mc/api/mc/availability", 405},
		{http.MethodHead, "/mc/api/mc/json/npm/lodash/1/2", 405},
		{http.MethodDelete, "/mc/api/mc/json/npm/lodash/1/2", 405},
	} {
		if r, _ := d.mcGet(0, c.method, c.path, nil); r.StatusCode != c.code {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, r.StatusCode, c.code)
		}
	}
	// A raw backslash and raw control characters: the Go client escapes or
	// refuses them, so a raw writer sends the request line as it is. The
	// Go server refuses a control character in the request target with 400
	// before any handler; the proxy refuses a backslash with 404. Either
	// way no request reaches Mend.
	for _, c := range []struct {
		target string
		codes  []int
	}{
		{"/mc/api/mc/json/npm/a\\b/1/2", []int{404}},
		{"/mc/api/mc/json/npm/..\\../1/2", []int{404}},
		{"/mc/api/mc/json/npm/a\x01b/1/2", []int{400, 404}},
		{"/mc/api/mc/json/npm/a\x7fb/1/2", []int{400, 404}},
	} {
		if code := d.mcRaw(0, c.target); !slices.Contains(c.codes, code) {
			t.Errorf("GET %q (raw): %d, want one of %v", c.target, code, c.codes)
		}
	}
	if n := fake.Count(); n != 0 {
		t.Errorf("%d refused requests reached Mend: %v", n, fake.Requests())
	}
	// The controls: a 512-byte segment and the raw writer with a valid path
	// pass (so the refusals above are the path rules, not the transport).
	if r, _ := d.mcGet(0, http.MethodGet, "/mc/api/mc/json/npm/"+seg512+"/1/2", nil); r.StatusCode != 200 {
		t.Errorf("a 512-byte segment: %d, want 200", r.StatusCode)
	}
	if code := d.mcRaw(0, "/mc/api/mc/json/npm/rawctl/1/2"); code != 200 {
		t.Errorf("a valid path with the raw writer: %d, want 200", code)
	}
	if n := fake.Count(); n != 2 {
		t.Errorf("%d upstream requests for the 2 controls, want 2", n)
	}
	fake.Reset()

	// The client headers never reach Mend.
	if r, _ := d.mcGet(0, http.MethodGet, "/mc/api/mc/availability",
		map[string]string{"Cookie": "session=st18-cookie-value", "Proxy-Authorization": "Basic c3QxODpzdDE4"}); r.StatusCode != 200 {
		t.Fatalf("availability: %d", r.StatusCode)
	}
	if r, _ := d.mcGet(1, http.MethodGet, "/mc/api/mc/json/npm/lodash/4.17.20/4.17.21", map[string]string{"Cookie": "c=1"}); r.StatusCode != 200 {
		t.Fatalf("lookup: %d", r.StatusCode)
	}
	for _, rq := range fake.Requests() {
		if rq.Header.Get("Authorization") != "Bearer "+mcKeyE2E {
			t.Errorf("%s: the upstream Authorization is not the Mend key", rq.RequestURI)
		}
		if rq.Header.Get("Cookie") != "" || rq.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("%s: a client header reached Mend: %v", rq.RequestURI, rq.Header)
		}
	}

	// A job of the pool with the switch on: the placeholder, never the key.
	hold := make(chan struct{})
	id, run := d.pushJob(hook, repoAppID, repoApp, "st18-a", script{Hold: hold})
	if !strings.Contains(string(run.Secret.ConfigJSON), mcPlaceholder) {
		t.Error("the job Secret has no Merge Confidence placeholder (the test sees no Merge Confidence job)")
	}
	close(hold)
	if h := d.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job: outcome %s", h.Outcome)
	}

	// The scan for the key bytes.
	// The job Secret of the job, read back as the wrapper reads it.
	if strings.Contains(string(run.Secret.ConfigJSON), mcKeyE2E) || strings.Contains(run.Secret.Env, mcKeyE2E) {
		t.Error("ST-18: the Mend key is in config.json or the env file of the job Secret")
	}
	secrets := map[string]string{"Mend key": mcKeyE2E}
	objs := kube.all()
	if !strings.Contains(objs, "secrets ") || !strings.Contains(objs, "pods ") {
		t.Fatal("the recorder saw no Secret or Pod")
	}
	// The recorder holds the decoded values of the job Secret and of the
	// pool check Secret (Spec 5.16.4); the positive control shows that the
	// decode works: the job Secret holds the placeholder in plain text.
	if jobSec := kube.secret(jobpod.JobName(id)); !strings.Contains(jobSec, mcPlaceholder) {
		t.Errorf("the decoded job Secret %s has no Merge Confidence placeholder (the decode does not work)", jobpod.JobName(id))
	}
	if len(kube.secretNames("plumbline-validate-")) == 0 {
		t.Error("the recorder saw no check Secret")
	}
	if strings.Contains(objs, mcKeyE2E) {
		t.Error("ST-18: the Mend key is in an object written to the cluster (a Secret value or a Pod spec)")
	}
	for name, r := range map[string]*running{"controller-0": ctrl, "api-0": api, "webhook-0": hook,
		"depot-http-0": d.reps[0], "depot-http-1": d.reps[1]} {
		if strings.Contains(r.metrics(t), mcKeyE2E) {
			t.Errorf("ST-18: the Mend key is in /metrics of %s", name)
		}
	}
	d.scanLeaks(secrets, []string{id})
	for name, rec := range map[string]*fileRecorder{"controller": ctrlFiles, "plumbline-api": apiFiles} {
		if rec.has(keyFile) {
			t.Errorf("ST-18: %s read the Mend key file at run time", name)
		}
	}
}
