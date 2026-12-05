package e2e

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

const (
	repoPresets   = "coderpunch/presets"
	repoPresetsID = 559
)

// leakFleet is a fleet whose tenant has every tenant file and a preset
// repository, so a job gets every kind of secret (Spec 5.5, Spec 5.5.8).
func leakFleet(t *testing.T, o fleetOptions) *fleet {
	in := defaultInstallations()
	in[0].Repos = append(in[0].Repos, ghfake.Repo{ID: repoPresetsID, FullName: repoPresets, DefaultBranch: "main", Private: true})
	o.Installations = in
	o.Tenant = "presetRepositories: [" + repoPresets + "]\n"
	return newFleet(t, o)
}

// printAll is the stdout of a job that prints each secret it holds
// (ST-16): the job token, the preset token, the job API token and the
// values of the tenant files.
var printAll = []string{
	`{"level":30,"msg":"token {jobToken}"}`,
	`{"level":30,"msg":"preset {presetToken}"}`,
	`{"level":30,"msg":"job api {jobApiToken}"}`,
	"//registry.npmjs.org/:_authToken=" + npmrcSecret,
	privateKeyLine,
	`{"level":30,"msg":"host rule ` + hostRuleToken + `"}`,
	`{"level":30,"msg":"secret ` + renovateSecret + `"}`,
}

// jobSecrets are the secret values of one job as the Secret holds them.
func jobSecrets(run *simRun) map[string]string {
	return map[string]string{
		"job token": run.Secret.GitHubToken, "preset token": run.Secret.PresetToken, "job API token": run.Secret.JobAPIToken,
	}
}

// fleetSecrets are the known fake secrets of the fleet (IT-10).
func (f *fleet) fleetSecrets() map[string]string {
	m := map[string]string{
		"webhook secret": webhookSecret, "server API secret": serverSecret, "Valkey admin password": valkeyPassword,
		"depot token": depotToken, "npmrc token": npmrcSecret, "private key": privateKeyLine,
		"host rule token": hostRuleToken, "Renovate secret": renovateSecret,
	}
	// A line of the App key PEM body.
	lines := strings.Split(string(f.gh.KeyPEM), "\n")
	m["App key"] = lines[len(lines)/2]
	return m
}

// readAll reads the stored stdout chunks, the debug log and the report of
// an attempt through the log store.
func (f *fleet) readStored(jobID string, attempt int) (chunks, debugLog, report string) {
	f.t.Helper()
	ctx := context.Background()
	id := uuid.MustParse(jobID)
	rc, err := logstore.OpenChunks(ctx, f.admin, id, attempt)
	if err != nil {
		f.t.Fatalf("chunks of %s: %v", jobID, err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	chunks = string(b)
	cfg := f.load(config.RoleAPI)
	stores, err := logstore.NewStores(cfg.LogStore, f.admin, logstore.StoresOptions{
		S3AccessKeyID: cfg.Secrets.S3AccessKeyID, S3SecretAccessKey: cfg.Secrets.S3SecretAccessKey, DevMode: cfg.Process.DevMode,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	r := logstore.NewReader(f.admin, stores, cfg.Retention.JobLogDays)
	for kind, out := range map[string]*string{logstore.KindDebugLog: &debugLog, logstore.KindReport: &report} {
		rc, err := r.OpenArtifact(ctx, id, attempt, kind)
		if err != nil {
			f.t.Fatalf("%s of %s: %v", kind, jobID, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		*out = string(b)
	}
	return chunks, debugLog, report
}

// TestLogRedaction is ST-16 at the level pg, with the simulated kubelet
// (Spec 5.11.1, Spec 5.3.3, NFR-SEC-007, FR-EXEC-025): a job prints its job
// token, its preset token, its job API token and the tenant secrets. The
// stored stdout chunks show **redacted** in place of each value. The key
// redact of the job Secret must hold each value.
//
// The debug log and report part checks only the key redact and the
// simulator: the simulator plays the wrapper and replaces the lines of the
// key itself (kubelet_test.go, jobSecret.redact), so it does not test the
// wrapper. The wrapper redaction of the debug log and the report is tested
// by images/job/test/wrapper_test.sh and on kind by TestKT03Wrapper; ST-16
// with the real kubelet log stream is test/kind TestST16LogRedaction.
//
// M1 has no Valkey user of a job (Spec 6.3 is M2): the job has no Valkey
// password to print.
func TestLogRedaction(t *testing.T) {
	t.Parallel()
	f := leakFleet(t, fleetOptions{})
	_, _, hook := f.startAll()
	f.waitPoolCheck()
	s := script{Stdout: printAll, DebugLog: append(append([]string{}, printAll...),
		`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":5}`)}
	id, run := f.pushJob(hook, repoAppID, repoApp, "st16", s)
	if h := f.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Errorf("outcome %s", h.Outcome)
	}
	values := jobSecrets(run)
	for k, v := range map[string]string{"npmrc line": "//registry.npmjs.org/:_authToken=" + npmrcSecret,
		"private key": privateKeyLine, "host rule token": hostRuleToken, "Renovate secret": renovateSecret} {
		values[k] = v
	}
	for k, v := range values {
		if v == "" {
			t.Fatalf("the job has no %s", k)
		}
		if !slices.Contains(run.Secret.Redact, v) {
			t.Errorf("the key redact has no line for the %s", k)
		}
	}
	chunks, debugLog, report := f.readStored(id, 1)
	for where, text := range map[string]string{"stdout chunks": chunks, "debug log": debugLog, "report": report} {
		for k, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("the %s show the %s", where, k)
			}
		}
	}
	if n := strings.Count(chunks, "**redacted**"); n < len(printAll) {
		t.Errorf("stdout chunks have %d **redacted**, want at least %d:\n%s", n, len(printAll), chunks)
	}
	if n := strings.Count(debugLog, "**redacted**"); n < len(printAll) {
		t.Errorf("debug log has %d **redacted**, want at least %d", n, len(printAll))
	}
	for _, want := range []string{"token **redacted**", "preset **redacted**", "job api **redacted**"} {
		if !strings.Contains(chunks, want) {
			t.Errorf("stdout chunks have no %q", want)
		}
	}
}

// TestCredentialLeakScan is IT-10 (FR-EXEC-009, FR-RPT-016, NFR-SEC-006,
// NFR-SEC-007): two jobs run with known fake secrets and print them. A scan
// of every table of the schema plumbline (as text and as hex for bytea), of
// the stored stdout chunks, the debug logs and the reports, and of the
// component logs of all roles finds none of the bytes.
func TestCredentialLeakScan(t *testing.T) {
	t.Parallel()
	f := leakFleet(t, fleetOptions{})
	_, _, hook := f.startAll()
	f.waitPoolCheck()
	s := script{Stdout: printAll, DebugLog: append(append([]string{}, printAll...),
		`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":5}`)}
	secrets := f.fleetSecrets()
	var jobs []string
	for i, r := range []struct {
		id   int64
		name string
	}{{repoAppID, repoApp}, {repoLibID, repoLib}} {
		id, run := f.pushJob(hook, r.id, r.name, "it10-"+r.name, s)
		f.historyOf(id, 90*time.Second)
		for k, v := range jobSecrets(run) {
			secrets[k+" "+string(rune('A'+i))] = v
		}
		jobs = append(jobs, id)
	}
	f.scanLeaks(secrets, jobs)
}

// scanLeaks is the scan of IT-10: every table of the schema plumbline (as
// text and as hex for bytea), the stored stdout chunks, the debug logs and
// the reports of the jobs (attempt 1), and the component logs of all roles
// hold none of the secret values.
func (f *fleet) scanLeaks(secrets map[string]string, jobs []string) {
	t := f.t
	t.Helper()
	for k, v := range secrets {
		if len(v) < 10 {
			t.Fatalf("secret %s %q is too short for the scan", k, v)
		}
	}
	ctx := context.Background()
	found := func(where, text string) {
		for k, v := range secrets {
			if strings.Contains(text, v) || strings.Contains(text, hex.EncodeToString([]byte(v))) {
				t.Errorf("IT-10: the %s holds the %s", where, k)
			}
		}
	}
	rows, err := f.admin.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'plumbline' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	if len(tables) < 30 {
		t.Fatalf("only %d tables", len(tables))
	}
	var all strings.Builder
	for _, tb := range tables {
		rs, err := f.admin.Query(ctx, `SELECT t::text FROM plumbline.`+tb+` t`)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for rs.Next() {
			var s string
			_ = rs.Scan(&s)
			b.WriteString(s + "\n")
		}
		rs.Close()
		found("table "+tb, b.String())
		all.WriteString(b.String())
	}
	// The controls: the scan sees the rows and the decoded logs.
	if !strings.Contains(all.String(), jobs[0]) || !strings.Contains(all.String(), hex.EncodeToString([]byte(`go.mod`))) {
		t.Errorf("the table scan does not see the rows of the jobs")
	}
	for _, id := range jobs {
		chunks, debugLog, report := f.readStored(id, 1)
		if !strings.Contains(chunks, "Repository started") || !strings.Contains(debugLog, "Repository finished") || !strings.Contains(report, "repositories") {
			t.Errorf("the log scan of %s does not see the decoded logs", id)
		}
		found("stdout chunks of "+id, chunks)
		found("debug log of "+id, debugLog)
		found("report of "+id, report)
	}
	for name, l := range f.componentLogs() {
		if l == "" {
			t.Errorf("the component log of %s is empty", name)
		}
		found("component log of "+name, l)
	}
}

// TestTenantFiles is IT-11 (Spec 5.4, FR-JOBCFG-005, FR-JOBCFG-006,
// FR-JOBCFG-009): the tenant files are mounted, and config.json of the job
// Secret has npmrc, privateKey, the host rule and the Renovate secrets.
func TestTenantFiles(t *testing.T) {
	t.Parallel()
	f := leakFleet(t, fleetOptions{})
	_, _, hook := f.startAll()
	f.waitPoolCheck()
	id, run := f.pushJob(hook, repoAppID, repoApp, "it11", script{})
	f.historyOf(id, 90*time.Second)
	var cfg struct {
		Npmrc      string            `json:"npmrc"`
		PrivateKey string            `json:"privateKey"`
		Secrets    map[string]string `json:"secrets"`
		HostRules  []map[string]any  `json:"hostRules"`
		Token      string            `json:"token"`
	}
	if err := json.Unmarshal(run.Secret.ConfigJSON, &cfg); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(cfg.Npmrc) != "//registry.npmjs.org/:_authToken="+npmrcSecret {
		t.Errorf("npmrc %q", cfg.Npmrc)
	}
	if strings.TrimSpace(cfg.PrivateKey) != privateKeyText {
		t.Errorf("privateKey %q", cfg.PrivateKey)
	}
	if cfg.Secrets["NPM_TOKEN"] != renovateSecret {
		t.Errorf("secrets %v", cfg.Secrets)
	}
	var tenantRule, presetRule bool
	for _, r := range cfg.HostRules {
		if r["matchHost"] == "npm.pkg.github.com" && r["hostType"] == "npm" && r["token"] == hostRuleToken {
			tenantRule = true
		}
		if tok, _ := r["token"].(string); tok == run.Secret.PresetToken && tok != "" {
			presetRule = true
		}
	}
	if !tenantRule || !presetRule {
		t.Errorf("hostRules %v: tenant rule %v, preset rule %v", cfg.HostRules, tenantRule, presetRule)
	}
	if cfg.Token == "" || cfg.Token != run.Secret.GitHubToken {
		t.Errorf("token %q", cfg.Token)
	}
	// The preset token is minted for the preset repository only, read only
	// (Spec 5.5.8).
	var preset *ghfake.MintRequest
	for _, m := range f.gh.Mints() {
		if m.Token == run.Secret.PresetToken {
			preset = &m
		}
	}
	if preset == nil || !slices.Equal(preset.Repositories, []string{"presets"}) {
		t.Errorf("preset mint %+v", preset)
	} else {
		for k, v := range preset.Permissions {
			if v != "read" {
				t.Errorf("preset permission %s=%s, want read", k, v)
			}
		}
	}
}
