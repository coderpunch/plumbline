//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// jobToken reads the job token from the key config.json of the job Secret
// (Spec 5.2.5). The value never leaves the test: it is not logged and not
// part of a message.
func jobToken(t *testing.T, k kube, secretName string) string {
	t.Helper()
	var s corev1.Secret
	k.getJSON(t, &s, "-n", jobNS, "get", "secret", secretName)
	var cfg struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(s.Data["config.json"], &cfg); err != nil || cfg.Token == "" {
		t.Fatalf("the key config.json of Secret %s has no token", secretName)
	}
	return cfg.Token
}

// tokenStatus is the status of GET /installation/repositories with the
// token: 200 while the token is valid, 401 after the revoke (Spec 5.5.3).
func tokenStatus(t *testing.T, token string) int {
	t.Helper()
	status, _ := githubAPI(t, token, http.MethodGet, "/installation/repositories?per_page=1", nil)
	return status
}

// TestET04CancelLiveKataJob cancels a running job on a Kata node through the
// extension API (ET-04, Spec 7.4 "Cancel", Spec 5.10.1). The answer must be
// 202 cancel-requested. The controller must revoke the token (Spec 5.5.3),
// the Pod (the VM) and the Secret must go away, and the outcome must be
// cancelled (Spec 5.9.2).
func TestET04CancelLiveKataJob(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repo := sandboxRepos(t, 1)[0]

	id := a.enqueue(t, repo)
	a.cancelAtEnd(t, id)
	d := a.waitRunning(t, id, 10*time.Minute)
	pod := k.pod(t, jobNS, *d.PodName)
	if pod == nil {
		t.Fatalf("job %s: Pod %s does not exist in state running", id, *d.PodName)
	}
	k.checkKataPod(t, pod)

	token := jobToken(t, k, *d.PodName) // the Secret has the name of the Pod (Spec 5.2.1)
	if s := tokenStatus(t, token); s != http.StatusOK {
		t.Fatalf("the job token gives %d before the cancel, want 200", s)
	}

	status, body := a.call(t, http.MethodPost, "/plumbline/v1/jobs/"+id+"/cancel", nil)
	if status != http.StatusAccepted {
		t.Fatalf("cancel of the running job: %d %s, want 202", status, body)
	}
	var res struct {
		JobID string `json:"jobId"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.JobID != id || res.State != "cancel-requested" {
		t.Errorf("cancel answer %s, want jobId %s and state cancel-requested", body, id)
	}

	// The Pod has terminationGracePeriodSeconds of at most 60 (Spec 5.8.1).
	end := a.waitFinished(t, id, 5*time.Minute)
	if end.outcome() != "cancelled" {
		t.Errorf("outcome %q, want cancelled", end.outcome())
	}
	if end.Status != "purged" {
		t.Errorf("EE status %q, want purged (Spec 5.9.2)", end.Status)
	}
	if err := waitFor(3*time.Minute, 2*time.Second, func() (bool, error) {
		return k.pod(t, jobNS, *d.PodName) == nil && !k.exists(t, jobNS, "secret", *d.PodName), nil
	}); err != nil {
		t.Errorf("the Pod or the Secret %s still exists after the cancel: %v", *d.PodName, err)
	}
	if s := tokenStatus(t, token); s != http.StatusUnauthorized {
		t.Errorf("the job token gives %d after the cancel, want 401 (revoked)", s)
	}
}
