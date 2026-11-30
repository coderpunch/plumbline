package jobpod

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/config"
)

const (
	specFile   = "../../docs/specification/05-execution.md"
	testJobID  = "0b6f3c2e-8d1a-4e5f-9a7b-1c2d3e4f5a6b"
	testDigest = "4f9a0d3c2b1e8f7a6d5c4b3a29180f7e6d5c4b3a29180f7e6d5c4b3a29180f7e"
	testPodUID = "6a1d0c9e-2b3f-4e5d-8c7b-0a1b2c3d4e5f"
	testSum    = "0123456789abcdef89abcdef0123456789abcdef0123456789abcdef01234567"
	testEpoch  = 7
)

var testImage = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:" + testDigest

func testJobPod() JobPod {
	d := config.Defaults()
	return JobPod{
		JobID: testJobID, Tenant: "coderpunch", Pool: "default", Repository: "coderpunch/h3xinfra-apps",
		Attempt: 1, Epoch: testEpoch, Egress: "public443",
		Class: "m", Size: config.DefaultClasses()["m"],
		Image: testImage, TimeoutMinutes: d.Limits.JobTimeoutMinutes, TerminationGrace: d.Limits.JobTerminationGrace,
	}
}

func testCheckPod() CheckPod {
	return CheckPod{Pool: "default", Checksum: testSum, Epoch: testEpoch, Image: testImage,
		SizeS: config.DefaultClasses()["s"], TerminationGrace: config.Defaults().Limits.JobTerminationGrace}
}

func mustJobPod(t *testing.T, in JobPod) *corev1.Pod {
	t.Helper()
	p, err := BuildJobPod(in)
	if err != nil {
		t.Fatalf("BuildJobPod: %v", err)
	}
	return p
}

func mustCheckPod(t *testing.T, in CheckPod) *corev1.Pod {
	t.Helper()
	p, err := BuildCheckPod(in)
	if err != nil {
		t.Fatalf("BuildCheckPod: %v", err)
	}
	return p
}

// specYAML returns the n-th (from 0) yaml code block after the heading of
// the spec file, with the placeholders replaced.
func specYAML(t *testing.T, heading string, n int, r *strings.Replacer) []byte {
	t.Helper()
	f, err := os.Open(specFile)
	if err != nil {
		t.Fatalf("open spec: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var seen bool
	var in bool
	var block []string
	count := 0
	for sc.Scan() {
		line := sc.Text()
		switch {
		case !seen:
			seen = line == heading
		case !in && (strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ")):
			t.Fatalf("no yaml block %d under %q", n, heading)
		case !in && line == "```yaml":
			in = true
		case in && line == "```":
			if count == n {
				return []byte(r.Replace(strings.Join(block, "\n") + "\n"))
			}
			in, block = false, nil
			count++
		case in:
			block = append(block, line)
		}
	}
	t.Fatalf("no yaml block %d under %q", n, heading)
	return nil
}

func specPod(t *testing.T) *corev1.Pod {
	t.Helper()
	r := strings.NewReplacer("<jobId>", testJobID, "<epoch>", "7",
		"<renovate-version>", "45.3.2", "<index digest>", testDigest)
	var p corev1.Pod
	if err := yaml.UnmarshalStrict(specYAML(t, "### 5.2.2 Pod template", 0, r), &p); err != nil {
		t.Fatalf("parse the Pod of Spec 5.2.2: %v", err)
	}
	return &p
}

// toData moves stringData into data, as the API server does.
func toData(s *corev1.Secret) {
	if s.Data == nil {
		s.Data = map[string][]byte{}
	}
	for k, v := range s.StringData {
		s.Data[k] = []byte(v)
	}
	s.StringData = nil
}

func assertSameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	g, _ := json.MarshalIndent(got, "", "  ")
	w, _ := json.MarshalIndent(want, "", "  ")
	var gv, wv any
	_ = json.Unmarshal(g, &gv)
	_ = json.Unmarshal(w, &wv)
	if !reflect.DeepEqual(gv, wv) {
		t.Errorf("%s differs from the spec.\n--- built:\n%s\n--- spec:\n%s", what, g, w)
	}
}

// TestGoldenJobPod compares the built Pod with the YAML of Spec 5.2.2
// (class m, profile public443).
func TestGoldenJobPod(t *testing.T) {
	assertSameJSON(t, "job Pod", mustJobPod(t, testJobPod()), specPod(t))
}

// TestGoldenJobSecret compares the Secret of BuildJobSecretData, with the ownerReference of
// step 7, with the YAML of Spec 5.2.4.
func TestGoldenJobSecret(t *testing.T) {
	const (
		ghToken  = "ghs_jobtoken0123456789"
		preset   = "ghs_presettoken0123456789"
		valkey   = "valkeypassword0123456789"
		apiToken = "q5Xb8w1k3G0mD8VvQe2rT7yU9iO4pA6sZ1xC3vB5nM0"
		caBody   = "MIIBszCCAVmgAwIBAgIUplumblinetestca"
		tenantSV = "tenant-secret-value"
	)
	r := strings.NewReplacer(
		"<jobId>", testJobID,
		"<uid of the Pod>", testPodUID,
		"<password>", valkey,
		"<256 random bits, base64url>", apiToken,
		"<PEM text of the internal CA file of the controller; one or more certificates>", caBody,
		"<job token>", ghToken,
		"<preset token, if the tenant has presetRepositories (Section 5.5.8)>", preset,
		"<Valkey password>", valkey,
		"<job API token>", apiToken,
		"<each secret value of the tenant, one for each line>", tenantSV,
		"<preset token; only if the tenant has presetRepositories (Section 5.5.8)>", preset,
	)
	var want corev1.Secret
	if err := yaml.UnmarshalStrict(specYAML(t, "### 5.2.4 Secret template", 0, r), &want); err != nil {
		t.Fatalf("parse the Secret of Spec 5.2.4: %v", err)
	}
	toData(&want)

	// The keys as the job configuration builder makes them (I-01); the env
	// lines are the example lines of Spec 5.2.4 with the default caps.
	d := config.Defaults()
	env := strings.Join([]string{
		"LOG_LEVEL=info",
		"LOG_FORMAT=json",
		"LOG_FILE=/tmp/plumbline/log.ndjson",
		"LOG_FILE_LEVEL=debug",
		"LOG_CONTEXT=" + testJobID,
		"RENOVATE_CONFIG_FILE=" + JobDir + "/" + KeyConfig,
		"RENOVATE_REDIS_URL=rediss://plb-job-" + testJobID + ":" + valkey + "@depot-kv.plumbline.svc:6379",
		"URL_REPLACE_0_FROM=https://github.com/",
		"URL_REPLACE_0_TO=https://depot-http.plumbline.svc:8443/m/github.com/",
		"OSV_OFFLINE_DATABASE_URL=https://depot-http.plumbline.svc:8443/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip",
		"PLUMBLINE_JOB_ID=" + testJobID,
		"PLUMBLINE_REPO_CACHE_FILE=/tmp/renovate/cache/renovate/repository/github/coderpunch/h3xinfra-apps.json",
		"PLUMBLINE_CACHE_RESTORE_TIMEOUT=" + strconv.FormatFloat(d.Depot.State.RestoreTimeout.Seconds(), 'f', -1, 64),
		"PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=" + strconv.Itoa(d.Depot.State.UploadAttempts),
		"PLUMBLINE_REPORT_FILE=/tmp/plumbline/report.json",
		"PLUMBLINE_LOG_MAX_BYTES=" + strconv.FormatInt(d.Limits.Uploads.LogMaxBytes.Bytes(), 10),
		"PLUMBLINE_REPORT_MAX_BYTES=" + strconv.FormatInt(d.Limits.Uploads.ReportMaxBytes.Bytes(), 10),
		"PLUMBLINE_CACHE_MAX_BYTES=" + strconv.FormatInt(d.Depot.State.MaxBytes.Bytes(), 10),
		"PLUMBLINE_DISK_WARN_THRESHOLD=" + strconv.Itoa(d.Limits.DiskUsage.WarnThresholdPercent),
		"PLUMBLINE_DISK_FILTERS=" + strings.Join(d.Limits.DiskUsage.Filter, " "),
	}, "\n") + "\n"
	got, err := BuildJobSecretData(testJobID, "coderpunch", "default", map[string][]byte{
		KeyConfig:   []byte(`{"platform": "github", "...": "Section 5.4"}` + "\n"),
		KeyEnv:      []byte(env),
		KeyJobToken: []byte(apiToken),
		KeyJobAPI:   []byte(d.Server.JobAPIURL),
		KeyCA:       []byte("-----BEGIN CERTIFICATE-----\n" + caBody + "\n-----END CERTIFICATE-----\n"),
		KeyRedact:   []byte(strings.Join([]string{ghToken, preset, valkey, apiToken, tenantSV}, "\n") + "\n"),
		// Spec 5.2.5: the example tenant has presetRepositories.
		KeyPresetToken: []byte(preset),
	})
	if err != nil {
		t.Fatalf("BuildJobSecretData: %v", err)
	}
	if len(got.OwnerReferences) != 0 {
		t.Fatalf("the built Secret has an ownerReference before the Pod create (Spec 5.2.6)")
	}
	pod := mustJobPod(t, testJobPod())
	pod.UID = types.UID(testPodUID)
	got.OwnerReferences = append(got.OwnerReferences, OwnerReference(pod))
	assertSameJSON(t, "job Secret", got, &want)
}

// TestGoldenCheckPod compares the check Pod with the Pod of Spec 5.2.2 and
// the differences of the table of Spec 5.16.4, with the class s values of
// the table of Spec 5.6.1.
func TestGoldenCheckPod(t *testing.T) {
	want := specPod(t)
	name := "plumbline-validate-" + testSum[:16]
	want.Name = name
	want.Labels = map[string]string{LabelName: NameValue, LabelKind: KindValidate, LabelPool: "default", LabelClass: "s"}
	want.Annotations = map[string]string{AnnotEpoch: "7"}
	want.Spec.ActiveDeadlineSeconds = new(int64(300))
	c := &want.Spec.Containers[0]
	c.Env = append(c.Env, corev1.EnvVar{Name: "PLUMBLINE_MODE", Value: "validate"})
	row := specClasses(t)["s"]
	c.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{"cpu": q(row.cpuReq), "memory": q(row.memory), "ephemeral-storage": q(row.ephReq)},
		Limits:   corev1.ResourceList{"cpu": q(row.cpuLim), "memory": q(row.memory), "ephemeral-storage": q(row.ephLim)},
	}
	ic := &want.Spec.InitContainers[0]
	ic.Resources.Requests["memory"] = q(row.memory)
	ic.Resources.Limits["memory"] = q(row.memory)
	want.Spec.Volumes[0].EmptyDir.SizeLimit = new(q(row.tmp))
	want.Spec.Volumes[1].EmptyDir.SizeLimit = new(q(row.containerbase))
	want.Spec.Volumes[2].Secret.SecretName = name
	assertSameJSON(t, "check Pod", mustCheckPod(t, testCheckPod()), want)
}

// TestGoldenCheckSecret compares the check Secret with the YAML of Spec 5.16.4.
func TestGoldenCheckSecret(t *testing.T) {
	r := strings.NewReplacer("<16 hex>", testSum[:16], "<uid of the Pod>", testPodUID)
	var want corev1.Secret
	if err := yaml.UnmarshalStrict(specYAML(t, "### 5.16.4 Pod and Secret", 0, r), &want); err != nil {
		t.Fatalf("parse the Secret of Spec 5.16.4: %v", err)
	}
	toData(&want)
	got, err := BuildCheckSecret(CheckSecret{Pool: "default", Checksum: testSum,
		Config: []byte(`{"platform": "github", "token": "redacted", "...": "the check configuration"}`)})
	if err != nil {
		t.Fatalf("BuildCheckSecret: %v", err)
	}
	if _, ok := got.Data[KeyCA]; ok {
		t.Errorf("the check Secret has the key ca.crt (ADR-027)")
	}
	pod := mustCheckPod(t, testCheckPod())
	pod.UID = types.UID(testPodUID)
	got.OwnerReferences = []metav1.OwnerReference{OwnerReference(pod)}
	assertSameJSON(t, "check Secret", got, &want)
}

func q(s string) resource.Quantity { return resource.MustParse(s) }
