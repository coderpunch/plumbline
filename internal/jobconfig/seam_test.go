package jobconfig

import (
	"bytes"
	"testing"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// TestSecretDataMakesTheJobSecret: the six keys of Files (I-01, Spec 5.2.5)
// pass the checks of the job Secret of jobpod (Spec 5.2.4): each env name is
// on the wrapper allowlist (Spec 5.3.3), and the keys reach the Secret
// unchanged.
func TestSecretDataMakesTheJobSecret(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML+"server:\n  jobApiUrl: https://plumbline-api.plumbline.svc:8444\n", files)
	f, _ := build(t, b, testJob(t, b, files))
	sec, err := jobpod.BuildJobSecretData(string(testJobID), "coderpunch", "default", f.SecretData())
	if err != nil {
		t.Fatalf("BuildJobSecretData: %v", err)
	}
	for k, v := range f.SecretData() {
		if !bytes.Equal(sec.Data[k], v) {
			t.Errorf("key %s changed: %q, want %q", k, sec.Data[k], v)
		}
	}
	if len(sec.Data) != 6 || sec.Name != jobpod.JobName(string(testJobID)) {
		t.Errorf("secret %s with %d keys", sec.Name, len(sec.Data))
	}
}
