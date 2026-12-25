package config

import (
	"strings"
	"testing"
)

const (
	s3KeyID     = "/etc/plumbline/secrets/s3/access-key-id"
	s3SecretKey = "/etc/plumbline/secrets/s3/secret-access-key"
)

// s3API is an api fixture with logStore.s3 keys and both S3 key files.
func s3API(logStore string) *fixture {
	f := newFixture(RoleAPI, minimalYAML+"logStore:\n"+logStore)
	f.files[s3KeyID] = "AKIAEXAMPLEKEYID0001\n"
	f.files[s3SecretKey] = secret40 + "\n"
	return f
}

// TestCHK26 is UT-01 for CHK-26 (Design choice: M3 Q-76, Q-78; Spec 11.3.2
// "example minioadmin"; Spec 9.8).
func TestCHK26(t *testing.T) {
	const s3 = "  type: s3\n  s3:\n"
	ok := s3API(s3 + "    url: s3://bucket/logs/plumbline/\n    region: eu-central-1\n")
	runChk(t, "CHK-26", []chkCase{
		{"minioadmin access key", ok, with(s3API(s3+"    url: s3://bucket/logs\n    region: eu-central-1\n"), func(f *fixture) {
			f.files[s3KeyID] = "minioadmin\n"
		}), "logStore.s3.accessKeyIdFile", "public example value"},
		{"minioadmin secret key", nil, with(s3API(s3+"    url: s3://bucket/logs\n    region: eu-central-1\n"), func(f *fixture) {
			f.files[s3SecretKey] = "minioadmin"
		}), "logStore.s3.secretAccessKeyFile", "public example value"},
		{"region without endpoint", s3API(s3 + "    url: s3://bucket\n    endpoint: https://s3.example.org\n"),
			s3API(s3 + "    url: s3://bucket\n"), "logStore.s3.region", "required when logStore.s3.endpoint is empty"},
		{"empty prefix segment", s3API(s3 + "    url: s3://bucket/\n    region: r\n"),
			s3API(s3 + "    url: s3://bucket/a//b\n    region: r\n"), "logStore.s3.url", "empty segment"},
		{"dot segment", s3API(s3 + "    url: s3://bucket/a.b/c_d-e\n    region: r\n"),
			s3API(s3 + "    url: s3://bucket/a/../b\n    region: r\n"), "logStore.s3.url", "segment .. is not allowed"},
		{"single dot", nil, s3API(s3 + "    url: s3://bucket/./b\n    region: r\n"), "logStore.s3.url", "segment . is not allowed"},
		{"bad character", nil, s3API(s3 + "    url: s3://bucket/a b\n    region: r\n"), "logStore.s3.url", "^[A-Za-z0-9._-]+$"},
	})
	// The message never holds a key value (Spec 11.3.2).
	_, problems := with(s3API(s3+"    url: s3://bucket\n    region: r\n"), func(f *fixture) { f.files[s3KeyID] = "minioadmin" }).load()
	for _, p := range problems {
		if strings.Contains(p.Message, "minioadmin") {
			t.Errorf("problem echoes the value: %v", p)
		}
	}
	// CHK-26 applies to type s3 only: an old bucket with type postgres has no
	// region rule (Q-75 reads it with the same keys).
	s3API("  type: postgres\n  s3:\n    url: s3://bucket/a\n").mustLoad(t)
	// The check mode runs the parts without secret files (as CHK-21).
	newFixture(RoleCheck, minimalYAML+"logStore: {type: s3, s3: {url: \"s3://bucket/x\", region: r}}\n").mustLoad(t)
	newFixture(RoleCheck, minimalYAML+"logStore: {type: s3, s3: {url: \"s3://bucket/x\"}}\n").wantOneProblem(t, "logStore.s3.region", "CHK-26: ")
	// The url type already refuses an http:// endpoint without dev mode
	// (Spec 9.3); CHK-26 adds no second line.
	s3API(s3+"    url: s3://bucket\n    endpoint: http://s3.example.org\n").wantOneProblem(t, "logStore.s3.endpoint", "https://")
}

// TestCHK03S3KeyFiles is UT-01 for the CHK-03 change of M3 Q-75: the api
// role reads the S3 key files whenever logStore.s3.url is set; they are
// required for type s3 and optional for another type.
func TestCHK03S3KeyFiles(t *testing.T) {
	// Optional: type postgres with an old bucket and no key files loads.
	cfg := newFixture(RoleAPI, minimalYAML+"logStore: {type: postgres, s3: {url: \"s3://old/logs\"}}\n").mustLoad(t)
	if cfg.Secrets.S3AccessKeyID.Value() != "" {
		t.Error("access key set without a file")
	}
	// Read when present, also for type postgres.
	cfg = s3API("  type: postgres\n  s3:\n    url: s3://old/logs\n").mustLoad(t)
	if cfg.Secrets.S3AccessKeyID.Value() != "AKIAEXAMPLEKEYID0001" || cfg.Secrets.S3SecretAccessKey.Value() != secret40 {
		t.Error("the S3 key files of an s3 url are not read")
	}
	// An empty optional file is still a problem (CHK-03: not empty).
	with(newFixture(RoleAPI, minimalYAML+"logStore: {type: filesystem, s3: {url: \"s3://old\"}}\n"), func(f *fixture) {
		f.files[s3KeyID] = ""
	}).wantOneProblem(t, "logStore.s3.accessKeyIdFile", "CHK-03: ", "empty")
	// Without an s3 url, no key file is read.
	cfg = s3API("  type: postgres\n").mustLoad(t)
	if cfg.Secrets.S3AccessKeyID.Value() != "" {
		t.Error("S3 key read without logStore.s3.url")
	}
}

// TestNoPreM5Warnings is UT-01 (Spec 9.8, M5 Q-104, M5T-16): the five
// warnings of the releases before M5 are gone. schedulers.remediate.enabled,
// tenants[].remediate.enabled, depot.mergeConfidence.enabled, events.sinks
// and api.betaPackagesEnabled give no warning at their path and no warning
// names milestone M5. The checks of their values (CHK-15, CHK-16, CHK-23,
// Spec 9.8) are separate cases.
func TestNoPreM5Warnings(t *testing.T) {
	for _, tc := range []struct{ yaml, path string }{
		{"schedulers: {remediate: {enabled: true}}\n", "schedulers.remediate.enabled"},
		{"tenants:\n  - id: t1\n    orgs: [o1]\n    remediate: {enabled: true}\n", "tenants[0].remediate.enabled"},
		// The M5 warning of Spec 9.8 for a global switch without a tenant
		// and pool pair is a separate case (TestMergeConfidenceWarnings).
		{"depot: {mergeConfidence: {enabled: true}}\ntenants: [{id: t, orgs: [o], mergeConfidence: true}]\n" + poolYAML("    depot: {mergeConfidence: true}\n"), "depot.mergeConfidence.enabled"},
		{"events: {sinks: [log]}\n", "events.sinks"},
		{"api: {betaPackagesEnabled: true}\n", "api.betaPackagesEnabled"},
	} {
		_, problems := newFixture(RoleCheck, minimalYAML+tc.yaml).load()
		for _, w := range Warnings(problems) {
			if w.Path == tc.path || strings.Contains(w.Message, "milestone M5") {
				t.Errorf("%s: pre-M5 warning %v", tc.path, w)
			}
		}
	}
	if _, problems := newFixture(RoleCheck, minimalYAML).load(); len(Warnings(problems)) != 0 {
		t.Errorf("defaults warn: %v", problems)
	}
}
