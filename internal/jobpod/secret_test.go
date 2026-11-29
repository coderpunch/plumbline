package jobpod

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func testJobSecret() JobSecret {
	return JobSecret{
		JobID: testJobID, Tenant: "coderpunch", Pool: "default",
		Config:      []byte(`{"platform":"github"}`),
		Env:         JobEnv{JobID: testJobID, Repository: "coderpunch/a"}.Lines(),
		Credentials: Credentials{JobToken: "ghs_a", JobAPIToken: "tok"},
		JobAPIURL:   "https://plumbline-api.plumbline.svc:8444",
		CA:          []byte("-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n"),
	}
}

// TestJobSecretRefusesBadInput: the wrapper stops with exit code 80 for a
// name outside its allowlist or a line without a usable value (Spec 5.3.3);
// a value cannot contain a line break (Spec 5.2.5); the key ca.crt is
// required (ADR-027).
func TestJobSecretRefusesBadInput(t *testing.T) {
	cases := []struct {
		name   string
		change func(*JobSecret)
	}{
		{"name not on the allowlist", func(s *JobSecret) { s.Env = append(s.Env, EnvVar{"SSL_CERT_FILE", "/x"}) }},
		{"PLUMBLINE_MODE is a Pod entry, not a line", func(s *JobSecret) { s.Env = append(s.Env, EnvVar{"PLUMBLINE_MODE", "job"}) }},
		{"repeated name", func(s *JobSecret) { s.Env = append(s.Env, EnvVar{"LOG_LEVEL", "debug"}) }},
		{"line break in a value", func(s *JobSecret) { s.Env = append(s.Env, EnvVar{"NO_PROXY", "a\nLOG_LEVEL=trace"}) }},
		{"no CA", func(s *JobSecret) { s.CA = nil }},
		{"no job API token", func(s *JobSecret) { s.Credentials.JobAPIToken = "" }},
		{"config not JSON", func(s *JobSecret) { s.Config = []byte("{") }},
		{"bad job ID", func(s *JobSecret) { s.JobID = "Upper" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := testJobSecret()
			tc.change(&in)
			if _, err := BuildJobSecret(in); err == nil {
				t.Fatalf("BuildJobSecret accepted the input")
			}
		})
	}
	if _, err := BuildJobSecret(testJobSecret()); err != nil {
		t.Fatalf("BuildJobSecret: %v", err)
	}
}

// TestJobSecretDataRefusesBadKeys: the six keys made by the job
// configuration builder (I-01) get the checks of BuildJobSecret: the env
// names of the wrapper allowlist (Spec 5.3.3), no repeated name, the key
// ca.crt (ADR-027), one line for job-token and job-api, and exactly the six
// keys of Spec 5.2.5.
func TestJobSecretDataRefusesBadKeys(t *testing.T) {
	good, err := BuildJobSecret(testJobSecret())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(map[string][]byte)
	}{
		{"name not on the allowlist", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "SSL_CERT_FILE=/x\n"...) }},
		{"repeated name", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "LOG_LEVEL=debug\n"...) }},
		{"line without =", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "LOG_LEVEL\n"...) }},
		{"no final line feed", func(d map[string][]byte) { d[KeyEnv] = []byte("LOG_LEVEL=info") }},
		{"no CA", func(d map[string][]byte) { d[KeyCA] = nil }},
		{"empty job API token", func(d map[string][]byte) { d[KeyJobToken] = nil }},
		{"two lines of job API URL", func(d map[string][]byte) { d[KeyJobAPI] = []byte("https://a\nhttps://b") }},
		{"config not JSON", func(d map[string][]byte) { d[KeyConfig] = []byte("{") }},
		{"missing key", func(d map[string][]byte) { delete(d, KeyRedact) }},
		{"extra key", func(d map[string][]byte) { d["other"] = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := map[string][]byte{}
			for k, v := range good.Data {
				d[k] = append([]byte(nil), v...)
			}
			tc.change(d)
			if _, err := BuildJobSecretData(testJobID, "coderpunch", "default", d); err == nil {
				t.Fatalf("BuildJobSecretData accepted the keys")
			}
		})
	}
	got, err := BuildJobSecretData(testJobID, "coderpunch", "default", good.Data)
	if err != nil {
		t.Fatalf("BuildJobSecretData: %v", err)
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(good)
	if string(a) != string(b) {
		t.Errorf("BuildJobSecretData gave\n%s\nwant\n%s", a, b)
	}
}

// TestJobEnvOptionalLines: without depot.state the line
// PLUMBLINE_REPO_CACHE_FILE is absent (Spec 5.2.5); without a Valkey URL
// RENOVATE_REDIS_URL is absent; extra lines come before PLUMBLINE_JOB_ID.
func TestJobEnvOptionalLines(t *testing.T) {
	lines := JobEnv{JobID: testJobID, Repository: "o/r", Extra: []EnvVar{{"HTTPS_PROXY", "http://proxy:3128"}}}.Lines()
	text, err := envText(lines)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"PLUMBLINE_REPO_CACHE_FILE=", "RENOVATE_REDIS_URL="} {
		if strings.Contains(text, absent) {
			t.Errorf("env has %s:\n%s", absent, text)
		}
	}
	if strings.Index(text, "HTTPS_PROXY=") > strings.Index(text, "PLUMBLINE_JOB_ID=") {
		t.Errorf("extra lines come after PLUMBLINE_JOB_ID:\n%s", text)
	}
}

// TestRedactLines: the order of Spec 5.2.4, one line for each line of a
// multi-line value, no empty or repeated lines.
func TestRedactLines(t *testing.T) {
	c := Credentials{JobToken: "ghs_a", ValkeyPassword: "pw", JobAPIToken: "tok",
		TenantSecrets: []string{"-----BEGIN KEY-----\nabc\n-----END KEY-----\n", "pw", ""}}
	got := strings.Join(c.redactLines(), "|")
	want := "ghs_a|pw|tok|-----BEGIN KEY-----|abc|-----END KEY-----"
	if got != want {
		t.Errorf("redact = %q, want %q", got, want)
	}
}

// TestOwnerPatch: step 7 of Spec 5.1.5 needs the UID of the created Pod.
func TestOwnerPatch(t *testing.T) {
	pod := mustJobPod(t, testJobPod())
	if _, err := OwnerPatch(pod); err == nil {
		t.Errorf("OwnerPatch accepted a Pod without a UID")
	}
	pod.UID = types.UID(testPodUID)
	b, err := OwnerPatch(pod)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string][]map[string]string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	ref := got["metadata"]["ownerReferences"][0]
	if ref["apiVersion"] != "v1" || ref["kind"] != "Pod" || ref["name"] != JobName(testJobID) || ref["uid"] != testPodUID {
		t.Errorf("patch = %s", b)
	}
}

// TestNames: Spec 5.2.1 and Spec 5.16.4.
func TestNames(t *testing.T) {
	if got := JobName(testJobID); got != "plumbline-job-"+testJobID {
		t.Errorf("JobName = %q", got)
	}
	if got, err := CheckName(testSum); err != nil || got != "plumbline-validate-0123456789abcdef" {
		t.Errorf("CheckName = %q, %v", got, err)
	}
	if _, err := CheckName("ABC"); err == nil {
		t.Errorf("CheckName accepted a short checksum")
	}
	in := testJobPod()
	in.JobID = strings.Repeat("a", 49)
	if _, err := BuildJobPod(in); err == nil {
		t.Errorf("BuildJobPod accepted a job ID of 49 characters")
	}
}
