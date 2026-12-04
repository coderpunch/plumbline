//go:build kind

package kind

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// dryRunOf returns the key dryRun of a config.json.
func dryRunOf(t *testing.T, what string, configJSON []byte) any {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal(configJSON, &c); err != nil {
		t.Fatalf("config.json of the %s: %v", what, err)
	}
	return c["dryRun"]
}

// TestSP17DryRunPool is the in-repo part of SP-17 (Spec 13.2, Spec 5.4.1
// table of the fixed keys, Spec 12.9.3; FR-QUEUE-014): the job of the pool
// dryrun (pools[].dryRun: full) has dryRun "full" in the config.json of its
// Secret, and so has the Secret of the configuration check of that pool
// (Spec 5.16.2: the check configuration has the fixed keys). The check of
// the cluster start ended before the test; the test deletes the rows of the
// pool and restarts both controllers, so the start actions of Spec 5.16.3
// run the check again (as TestKT01ConfigCheckHoldGateAdopt). The part of
// SP-17 on a real repository (no branch, pull request, issue or status) is
// an h3x test.
func TestSP17DryRunPool(t *testing.T) {
	const pool = "dryrun"
	id := enqueue(t, "kt/dryrun")
	waitRunning(t, id, 3*time.Minute)
	sec := getSecret(t, "plumbline-job-"+id)
	if sec == nil {
		t.Fatalf("no job Secret while the Pod of job %s runs", id)
	}
	if v := dryRunOf(t, "job Secret", sec.Data["config.json"]); v != "full" {
		t.Errorf("dryRun of the job config.json: %v, want full (Spec 5.4.1)", v)
	}
	if h := waitHistory(t, id, 3*time.Minute); h.Outcome != "success" {
		t.Errorf("the dry-run job: outcome %s, want success", h.Outcome)
	}

	waitCheckState(t, pool, "passed", 4*time.Minute)
	capture := startValidateCapture(t, nil)
	if _, err := kt.db.Exec(context.Background(), `DELETE FROM plumbline.pool_check WHERE pool = $1`, pool); err != nil {
		t.Fatal(err)
	}
	_, epoch := leader(t)
	mustKubectl(t, "-n", controllerNS, "rollout", "restart", "deployment/plumbline-controller")
	mustKubectl(t, "-n", controllerNS, "rollout", "status", "deployment/plumbline-controller", "--timeout=180s")
	waitNewLeader(t, epoch, 2*time.Minute)
	r := waitCheckState(t, pool, "passed", 4*time.Minute)
	_, _, errs := capture.finish()
	if len(errs) > 0 {
		t.Fatalf("watch of the check objects: %v", errs)
	}
	name, err := jobpod.CheckName(r.Sum)
	if err != nil {
		t.Fatal(err)
	}
	secret := capture.secrets[name]
	if secret == nil {
		var seen []string
		for n := range capture.secrets {
			seen = append(seen, n)
		}
		t.Fatalf("the watch did not see the check Secret %s of the pool %s (seen: %v)", name, pool, seen)
	}
	if v := dryRunOf(t, "check Secret", secret.Data["config.json"]); v != "full" {
		t.Errorf("dryRun of the check config.json: %v, want full (Spec 5.16.2)", v)
	}
}
