package jobpod

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

// testSecretData returns the six keys of a valid job Secret, as the job
// configuration builder makes them (jobconfig.Files.SecretData, I-01).
func testSecretData() map[string][]byte {
	return map[string][]byte{
		KeyConfig: []byte(`{"platform":"github"}` + "\n"),
		KeyEnv: []byte("LOG_LEVEL=info\nLOG_FORMAT=json\nLOG_CONTEXT=" + testJobID + "\n" +
			"RENOVATE_CONFIG_FILE=/plumbline/job/config.json\nPLUMBLINE_JOB_ID=" + testJobID + "\n"),
		KeyJobToken: []byte("tok"),
		KeyJobAPI:   []byte("https://plumbline-api.plumbline.svc:8444"),
		KeyCA:       []byte("-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n"),
		KeyRedact:   []byte("ghs_a\ntok\n"),
	}
}

// TestJobSecretDataRefusesBadKeys: the six keys made by the job
// configuration builder (I-01) get the checks of Spec 5.2.4 and Spec 5.2.5:
// the env names of the wrapper allowlist (Spec 5.3.3: the wrapper stops
// with exit code 80 for any other name), no repeated name, the key ca.crt
// (ADR-027), one line for job-token and job-api, exactly the six keys, and
// a valid job ID and label values.
func TestJobSecretDataRefusesBadKeys(t *testing.T) {
	cases := []struct {
		name   string
		change func(map[string][]byte)
	}{
		{"name not on the allowlist", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "SSL_CERT_FILE=/x\n"...) }},
		{"PLUMBLINE_MODE is a Pod entry, not a line", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "PLUMBLINE_MODE=job\n"...) }},
		{"repeated name", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "LOG_LEVEL=debug\n"...) }},
		{"line without =", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "LOG_LEVEL\n"...) }},
		{"carriage return", func(d map[string][]byte) { d[KeyEnv] = append(d[KeyEnv], "NO_PROXY=a\r\n"...) }},
		{"no final line feed", func(d map[string][]byte) { d[KeyEnv] = []byte("LOG_LEVEL=info") }},
		{"no CA", func(d map[string][]byte) { d[KeyCA] = nil }},
		{"empty job API token", func(d map[string][]byte) { d[KeyJobToken] = nil }},
		{"two lines of job API token", func(d map[string][]byte) { d[KeyJobToken] = []byte("a\nb") }},
		{"two lines of job API URL", func(d map[string][]byte) { d[KeyJobAPI] = []byte("https://a\nhttps://b") }},
		{"config not JSON", func(d map[string][]byte) { d[KeyConfig] = []byte("{") }},
		{"missing key", func(d map[string][]byte) { delete(d, KeyRedact) }},
		{"extra key", func(d map[string][]byte) { d["other"] = nil }},
		// Spec 5.5.8: the key preset-token is one line of the key redact.
		{"empty preset token", func(d map[string][]byte) { d[KeyPresetToken] = nil }},
		{"two lines of preset token", func(d map[string][]byte) { d[KeyPresetToken] = []byte("ghs_a\nghs_b") }},
		{"preset token not in redact", func(d map[string][]byte) { d[KeyPresetToken] = []byte("ghs_other") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := testSecretData()
			tc.change(d)
			if _, err := BuildJobSecretData(testJobID, "coderpunch", "default", d); err == nil {
				t.Fatalf("BuildJobSecretData accepted the keys")
			}
		})
	}
	for _, bad := range [][3]string{{"Upper", "coderpunch", "default"}, {testJobID, "", "default"}, {testJobID, "coderpunch", "bad pool"}} {
		if _, err := BuildJobSecretData(bad[0], bad[1], bad[2], testSecretData()); err == nil {
			t.Errorf("BuildJobSecretData accepted job %q, tenant %q, pool %q", bad[0], bad[1], bad[2])
		}
	}
	got, err := BuildJobSecretData(testJobID, "coderpunch", "default", testSecretData())
	if err != nil {
		t.Fatalf("BuildJobSecretData: %v", err)
	}
	for k, v := range testSecretData() {
		if string(got.Data[k]) != string(v) {
			t.Errorf("key %s = %q, want the input %q unchanged", k, got.Data[k], v)
		}
	}
}

// TestJobSecretDataPresetToken: Spec 5.2.5 and Spec 5.5.8: a job with a
// preset token has the seventh key preset-token, which adoption reads.
func TestJobSecretDataPresetToken(t *testing.T) {
	d := testSecretData()
	d[KeyPresetToken] = []byte("ghs_a")
	got, err := BuildJobSecretData(testJobID, "coderpunch", "default", d)
	if err != nil {
		t.Fatalf("BuildJobSecretData with a preset token: %v", err)
	}
	if len(got.Data) != 7 || string(got.Data[KeyPresetToken]) != "ghs_a" {
		t.Errorf("Secret data %v, want the seven keys with preset-token ghs_a", got.Data)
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
