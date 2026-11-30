//go:build kind

package kind

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// validateCapture records the first configuration check Pod and the Secret
// of the same name that the controller creates while it runs (KT-01: the
// Pod must have the name, the labels and the Secret of Spec 5.16.4, and no
// token). It reads two watches (kubectl get --watch), not a poll, so it also
// sees a check Pod that starts and ends between two reads, such as the check
// Pod of the pool errcheck, whose stub exits at once.
type validateCapture struct {
	mu      sync.Mutex
	pods    map[string]*corev1.Pod
	secrets map[string]*corev1.Secret
	skip    map[string]bool
	name    string // the first name with a Pod and a Secret
	cmds    []*exec.Cmd
	wg      sync.WaitGroup
	errs    []string
}

func startValidateCapture(t *testing.T, skip map[string]bool) *validateCapture {
	t.Helper()
	c := &validateCapture{pods: map[string]*corev1.Pod{}, secrets: map[string]*corev1.Secret{}, skip: skip}
	for _, kind := range []string{"pods", "secrets"} {
		cmd := exec.Command("kubectl", "--context", kt.context, "-n", jobNS, "get", kind,
			"-l", "plumbline.h3x.cat/kind=validate", "--watch", "--output-watch-events", "-o", "json")
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("watch of the check %s: %v", kind, err)
		}
		c.cmds = append(c.cmds, cmd)
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			dec := json.NewDecoder(out)
			for {
				var ev struct {
					Type   string          `json:"type"`
					Object json.RawMessage `json:"object"`
				}
				if err := dec.Decode(&ev); err != nil {
					return // the watch ended (finish kills it)
				}
				if ev.Type != "ADDED" && ev.Type != "MODIFIED" {
					continue
				}
				c.add(kind, ev.Object)
			}
		}()
	}
	return c
}

func (c *validateCapture) add(kind string, raw json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var name string
	switch kind {
	case "pods":
		var p corev1.Pod
		if err := json.Unmarshal(raw, &p); err != nil {
			c.errs = append(c.errs, err.Error())
			return
		}
		name = p.Name
		if _, seen := c.pods[name]; !seen && !c.skip[name] {
			c.pods[name] = &p
		}
	default:
		var s corev1.Secret
		if err := json.Unmarshal(raw, &s); err != nil {
			c.errs = append(c.errs, err.Error())
			return
		}
		name = s.Name
		if _, seen := c.secrets[name]; !seen && !c.skip[name] {
			c.secrets[name] = &s
		}
	}
	if c.name == "" && c.pods[name] != nil && c.secrets[name] != nil {
		c.name = name
	}
}

// finish stops the watches and returns the first check Pod and its Secret,
// or nil and nil.
func (c *validateCapture) finish() (*corev1.Pod, *corev1.Secret, []string) {
	for _, cmd := range c.cmds {
		_ = cmd.Process.Kill()
	}
	c.wg.Wait()
	for _, cmd := range c.cmds {
		_ = cmd.Wait()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.name == "" {
		return nil, nil, c.errs
	}
	return c.pods[c.name], c.secrets[c.name], c.errs
}

// TestKT07Failover deletes the leader Pod while stub jobs run, restarts both
// controllers and restarts the PostgreSQL container (KT-07, NFR-HA-001 to
// NFR-HA-003). Each job must keep its row, and its Pod must continue: the
// same Pod (UID) runs to its end, with one attempt and outcome success. The
// test also checks the adoption of a check Pod without a row (KT-01, Spec
// 5.16.6), that a restart with a passed row starts no new check (KT-01), and
// the shape of a check Pod that the controller creates after its restart.
func TestKT07Failover(t *testing.T) {
	repos := []string{"kt/sleep-2", "kt/sleep-3", "kt/sleep-4"}
	ids := map[string]string{}
	uids := map[string]types.UID{}
	for _, r := range repos {
		ids[r] = enqueue(t, r)
	}
	for _, r := range repos {
		uids[r] = waitRunning(t, ids[r], 3*time.Minute).UID
	}
	checkPods := func(stage string) {
		t.Helper()
		for _, r := range repos {
			name := "plumbline-job-" + ids[r]
			if p := getPod(t, name); p == nil || p.UID != uids[r] {
				t.Errorf("%s: the Pod of %s is gone or new", stage, r)
			}
		}
	}

	// A check Pod and Secret without a pool_check row (adoption, Spec 5.16.6).
	sum := sha256.Sum256(fmt.Appendf(nil, "kt07-orphan-%d", time.Now().UnixNano()))
	orphan := exactCheckPod(t, hex.EncodeToString(sum[:]))
	sec, err := jobpod.BuildCheckSecret(jobpod.CheckSecret{Pool: "default", Checksum: hex.EncodeToString(sum[:]), Config: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, obj := range []any{sec, orphan} {
		b, _ := json.Marshal(obj)
		if _, err := kubectl(t, b, "create", "-f", "-"); err != nil {
			t.Fatal(err)
		}
	}
	var checkAttempts int
	var checkStarted time.Time
	if err := kt.db.QueryRow(context.Background(), `SELECT attempts, started_at FROM plumbline.pool_check
 WHERE pool = 'default' AND state = 'passed' ORDER BY created_at DESC LIMIT 1`).Scan(&checkAttempts, &checkStarted); err != nil {
		t.Fatal(err)
	}

	// 1. Delete the leader Pod.
	holder, epoch := leader(t)
	t.Logf("leader %s epoch %d", holder, epoch)
	mustKubectl(t, "-n", controllerNS, "delete", "pod", holder, "--wait=false")
	if err := waitFor(2*time.Minute, func() (bool, error) {
		var h *string
		var e int64
		err := kt.db.QueryRow(context.Background(),
			`SELECT holder, epoch FROM plumbline.leader_lease WHERE name = 'controller' AND expires_at > now()`).Scan(&h, &e)
		return err == nil && h != nil && e > epoch && !strings.HasPrefix(*h, holder+"/"), nil
	}); err != nil {
		t.Fatalf("no new leader after the delete: %v", err)
	}
	_, epoch = leader(t)
	checkPods("after the leader delete")
	waitGone(t, orphan.Name, 90*time.Second)

	// 2. Restart both controllers. The first lease take of the new
	// processes resets the error row of the pool errcheck to pending and
	// starts its check (Spec 5.16.3, Spec 5.16.6); if that check runs at the
	// restart, the watch lists its Pod. The capture reads that check Pod.
	capture := startValidateCapture(t, map[string]bool{orphan.Name: true})
	mustKubectl(t, "-n", controllerNS, "rollout", "restart", "deployment/plumbline-controller")
	mustKubectl(t, "-n", controllerNS, "rollout", "status", "deployment/plumbline-controller", "--timeout=180s")
	if err := waitFor(2*time.Minute, func() (bool, error) {
		var e int64
		err := kt.db.QueryRow(context.Background(),
			`SELECT epoch FROM plumbline.leader_lease WHERE name = 'controller' AND expires_at > now()`).Scan(&e)
		return err == nil && e > epoch, nil
	}); err != nil {
		t.Fatalf("no lease take after the restart: %v", err)
	}
	checkPods("after the restart of both controllers")

	// 3. Restart the PostgreSQL container (a new Pod with the same volume).
	mustKubectl(t, "-n", controllerNS, "delete", "pod", "plumbline-pg-0")
	mustKubectl(t, "-n", controllerNS, "rollout", "status", "statefulset/plumbline-pg", "--timeout=180s")
	if err := waitFor(time.Minute, func() (bool, error) {
		return kt.db.Ping(context.Background()) == nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	checkPods("after the PostgreSQL restart")

	// Each job keeps its row and its Pod, and ends once.
	for _, r := range repos {
		h := waitHistory(t, ids[r], 6*time.Minute)
		at := attempts(t, ids[r])
		if h.Outcome != "success" || h.Attempts != 1 || len(at) != 1 || str(at[0].PodName) != "plumbline-job-"+ids[r] {
			t.Errorf("%s: outcome %s flags %v attempts %d rows %d", r, h.Outcome, h.Flags, h.Attempts, len(at))
		}
	}

	// KT-01 / Spec 5.16.6: a restart with the same checksum and a passed
	// row starts no new check.
	var n int
	var started time.Time
	if err := kt.db.QueryRow(context.Background(), `SELECT attempts, started_at FROM plumbline.pool_check
 WHERE pool = 'default' AND state = 'passed' ORDER BY created_at DESC LIMIT 1`).Scan(&n, &started); err != nil {
		t.Fatal(err)
	}
	if n != checkAttempts || !started.Equal(checkStarted) {
		t.Errorf("pool default: the passed check ran again after the restart (attempts %d -> %d)", checkAttempts, n)
	}

	// KT-01 / Spec 5.16.4: the check Pod and Secret that the controller made.
	pod, secret, errs := capture.finish()
	if pod == nil || secret == nil {
		t.Errorf("KT-01 check Pod shape: the watches saw no check Pod with its Secret after the restart (decode errors %v)", errs)
		return
	}
	checkValidateShape(t, pod, secret)
}

func checkValidateShape(t *testing.T, pod *corev1.Pod, secret *corev1.Secret) {
	t.Helper()
	if !strings.HasPrefix(pod.Name, "plumbline-validate-") || len(pod.Name) != len("plumbline-validate-")+16 || secret.Name != pod.Name {
		t.Errorf("check Pod %s and Secret %s: names of Spec 5.16.4", pod.Name, secret.Name)
	}
	if len(pod.Labels) != 4 || pod.Labels["plumbline.h3x.cat/kind"] != "validate" || pod.Labels["plumbline.h3x.cat/class"] != "s" {
		t.Errorf("check Pod labels %v", pod.Labels)
	}
	if len(pod.Annotations) != 1 || pod.Annotations["plumbline.h3x.cat/epoch"] == "" {
		t.Errorf("check Pod annotations %v, want only the epoch", pod.Annotations)
	}
	env := pod.Spec.Containers[0].Env
	if len(env) != 2 || env[1].Name != "PLUMBLINE_MODE" || env[1].Value != "validate" {
		t.Errorf("check Pod env %v", env)
	}
	if len(secret.Data) != 1 || secret.Data["config.json"] == nil {
		t.Errorf("check Secret keys: want only config.json, got %d keys", len(secret.Data))
	}
	var cfg map[string]any
	if err := json.Unmarshal(secret.Data["config.json"], &cfg); err != nil {
		t.Fatalf("check config.json: %v", err)
	}
	if tok, ok := cfg["token"]; ok && tok != "redacted" {
		t.Errorf("check config.json token %v, want redacted", tok)
	}
	// Each value of secrets is the text redacted. (The tenant secret text
	// itself is also in the repository rule of kt/live, a plain
	// configuration value that the check configuration holds.)
	secrets, _ := cfg["secrets"].(map[string]any)
	if len(secrets) == 0 {
		t.Errorf("check config.json has no secrets of the tenant kt")
	}
	for k, v := range secrets {
		if v != "redacted" {
			t.Errorf("check config.json secrets.%s is not redacted", k)
		}
	}
	t.Logf("KT-01 check Pod %s (pool %s) and its Secret have the shape of Spec 5.16.4", pod.Name, pod.Labels["plumbline.h3x.cat/pool"])
}
