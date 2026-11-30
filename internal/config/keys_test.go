package config

import (
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

// keyGroupCases has, for each key group of Spec 9.2, one bad value of the
// file (with the path and the text of the problem) and one environment
// override (Spec 9.1: the environment wins over the file). The defaults of
// each group are in TestDefaultsEqualSpec92. A group without an
// environment form (Spec 9.1: lists of objects and maps) has envName "".
var keyGroupCases = []struct {
	group    string
	badYAML  string
	badPath  string
	badText  string
	envName  string
	envValue string
	envPath  string
	envWant  string
}{
	{"top", "timeZone: Mars/Olympus\n", "timeZone", "IANA", "PLUMBLINE_TIME_ZONE", "Europe/Berlin", "timeZone", "Europe/Berlin"},
	{"platform", "platform:\n  jobCredential: pat\n", "platform.jobCredential", "must be one of", "PLUMBLINE_PLATFORM_JOB_CREDENTIAL", "bot-token", "platform.jobCredential", "bot-token"},
	{"github", "github:\n  botUserId: -1\n", "github.botUserId", "0 or more", "PLUMBLINE_GITHUB_BOT_USER_ID", "42", "github.botUserId", "42"},
	{"gitlab", "gitlab:\n  patFile: relative/path\n", "gitlab.patFile", "absolute", "PLUMBLINE_GITLAB_PAT_FILE", "/run/pat", "gitlab.patFile", "/run/pat"},
	{"bitbucket", "bitbucket:\n  user: 7\n", "bitbucket.user", "must be a string", "PLUMBLINE_BITBUCKET_USER", "bot", "bitbucket.user", "bot"},
	{"server", "server:\n  httpPort: 70000\n", "server.httpPort", "65535 or less", "PLUMBLINE_SERVER_PORT", "9000", "server.httpPort", "9000"},
	{"server.leaderLease", "server:\n  leaderLease:\n    ttl: 10s\n    renewEvery: 5s\n", "server.leaderLease.renewEvery", "less than half", "PLUMBLINE_SERVER_LEADER_LEASE_TTL", "30s", "server.leaderLease.ttl", "30s"},
	{"database", "database:\n  maxConnections: 0\n", "database.maxConnections", "1 or more", "PLUMBLINE_DB_MAX_CONNS", "12", "database.maxConnections", "12"},
	{"sync", "sync:\n  forkProcessing: auto\n", "sync.forkProcessing", "must be one of", "PLUMBLINE_FORK_PROCESSING", "managed", "sync.forkProcessing", "managed"},
	{"sync.cron", "sync:\n  cron: \"0 0 L * *\"\n", "sync.cron", "L is not allowed", "PLUMBLINE_CRON_APP_SYNC", "5 * * * *", "sync.cron", "5 * * * *"},
	{"schedulers", "schedulers:\n  hot: sometimes\n", "schedulers.hot", "off, always or a cron", "PLUMBLINE_CRON_JOB_SCHEDULER_COLD", "always", "schedulers.cold", "always"},
	{"schedulers.remediate", "schedulers:\n  remediate:\n    minSeverity: MEDIUM\n", "schedulers.remediate.minSeverity", "must be one of", "PLUMBLINE_REMEDIATE_MIN_SEVERITY", "CRITICAL", "schedulers.remediate.minSeverity", "CRITICAL"},
	{"webhook", "webhook:\n  pushTrigger: all\n", "webhook.pushTrigger", "must be one of", "PLUMBLINE_WEBHOOK_BASE_BRANCHES", "release, next ", "webhook.baseBranches", "[release next]"},
	{"tenants", "tenants:\n  - id: Coderpunch\n    orgs: [coderpunch]\n", "tenants[0].id", "does not match", "", "", "", ""},
	{"pools", "pools:\n  - name: p\n    image: x\n    imageVariant: fat\n", "pools[0].imageVariant", "must be one of", "", "", "", ""},
	{"queues", "queues:\n  - name: main\n", "queues[0].name", "reserved", "", "", "", ""},
	{"assignments", "assignments:\n  orgs:\n    coderpunch: 5\n", "assignments.orgs.coderpunch", "must be a string", "", "", "", ""},
	{"repositoryRules", "repositoryRules:\n  - match: [\"coderpunch/a\"]\n    priorityOffset: 51\n", "repositoryRules[0].priorityOffset", "50 or less", "", "", "", ""},
	{"depot.kv", "depot:\n  kv:\n    downTenantCapFactor: 1.5\n", "depot.kv.downTenantCapFactor", "1 or less", "PLUMBLINE_DEPOT_KV_ENABLED", "false", "depot.kv.enabled", "false"},
	{"depot.http", "depot:\n  http:\n    replicas: 10\n", "depot.http.replicas", "9 or less", "PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES", "8Gi", "depot.http.cacheMaxBytes", "8Gi"},
	{"depot.state", "depot:\n  state:\n    maxBytes: lots\n", "depot.state.maxBytes", "Kubernetes quantity", "PLUMBLINE_DEPOT_STATE_UPLOAD_ATTEMPTS", "5", "depot.state.uploadAttempts", "5"},
	{"depot.mergeConfidence", "depot:\n  mergeConfidence:\n    upstream: ftp://mend.io/\n", "depot.mergeConfidence.upstream", "https", "PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT", "https://mc.example.com/", "depot.mergeConfidence.upstream", "https://mc.example.com/"},
	{"rateLimits", "rateLimits:\n  github:\n    lowPercent: 101\n", "rateLimits.github.lowPercent", "100 or less", "PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT", "15%", "rateLimits.github.lowPercent", "15"},
	{"rateLimits.hostBudgets", "rateLimits:\n  hostBudgets:\n    - {matchHost: x.io, option: speed, budget: 1, scope: egress}\n", "rateLimits.hostBudgets[0].option", "must be one of", "", "", "", ""},
	{"limits", "limits:\n  defaultClass: xl\n", "limits.defaultClass", "must be one of", "PLUMBLINE_JOB_EXECUTION_TIMEOUT", "45", "limits.jobTimeoutMinutes", "45"},
	{"limits.jobPriorities", "limits:\n  jobPriorities:\n    api-request: high\n", "limits.jobPriorities.api-request", "integer", "PLUMBLINE_JOB_PRIORITY_OVERRIDES", `{"remediate": 125}`, "limits.jobPriorities", "map[remediate:125]"},
	{"limits.classes", "limits:\n  classes:\n    m:\n      nodeMaxMemoryMiB: 8192\n", "limits.classes.m.nodeMaxMemoryMiB", "less than memory", "PLUMBLINE_DISK_USAGE_FILTER", "/dev/**, ^/proc", "limits.diskUsage.filter", "[/dev/** ^/proc]"},
	{"api", "api:\n  compatMode: loose\n", "api.compatMode", "must be one of", "PLUMBLINE_API_ENABLED", "true", "api.enabled", "true"},
	{"rbac", "rbac:\n  githubTriageScope: repo:admin\n", "rbac.githubTriageScope", "must be one of", "PLUMBLINE_CACHE_TTL_OVERRIDES_MAP", "rbac=2m,rbac-identity=30m", "rbac.cacheTtl.rbacIdentity", "30m0s"},
	{"ui", "ui:\n  sessionAge: 10m\n", "ui.sessionAge", "15m or more", "PLUMBLINE_UI_PAGE_SIZE", "50", "ui.pageSize", "50"},
	{"ui.signInModes", "ui:\n  signInModes: [saml]\n", "ui.signInModes[0]", "must be one of", "PLUMBLINE_UI_GATEWAY_AUDIENCE", "plumbline", "ui.gateway.audience", "plumbline"},
	{"events", "events:\n  sinks: [syslog]\n", "events.sinks[0]", "must be one of", "PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME", "audit", "events.kafka.topic", "audit"},
	{"logStore", "logStore:\n  type: sqlite\n", "logStore.type", "must be one of", "AWS_REGION", "eu-central-1", "logStore.s3.region", "eu-central-1"},
	{"retention", "retention:\n  logCleanupCron: always\n", "retention.logCleanupCron", "not always", "PLUMBLINE_LOG_HISTORY_TTL_DAYS", "14", "retention.jobLogDays", "14"},
}

// TestKeyGroupBadValues: a wrong value of each group stops the start
// (FR-CFG-002, Spec 9.2, Spec 9.8).
func TestKeyGroupBadValues(t *testing.T) {
	for _, c := range keyGroupCases {
		t.Run(c.group, func(t *testing.T) {
			base := minimalYAML
			if strings.HasPrefix(c.badYAML, "github:") {
				base = "schemaVersion: 1\n"
				c.badYAML += "  appId: 12345\n"
			}
			newFixture(RoleController, base+c.badYAML).wantProblem(t, c.badPath, c.badText)
		})
	}
}

// TestKeyGroupEnvOverrides: the environment wins over the file for a scalar
// key (Spec 9.1, Spec 9.3).
func TestKeyGroupEnvOverrides(t *testing.T) {
	for _, c := range keyGroupCases {
		if c.envName == "" {
			continue
		}
		t.Run(c.group, func(t *testing.T) {
			// The check mode reads no secret file, so a path value needs no file.
			f := newFixture(RoleCheck, minimalYAML)
			f.env[c.envName] = c.envValue
			cfg := f.mustLoad(t)
			if got := valueAt(t, cfg, c.envPath); got != c.envWant {
				t.Errorf("%s=%q: %s = %q, want %q", c.envName, c.envValue, c.envPath, got, c.envWant)
			}
			if !cfg.IsSet(c.envPath) {
				t.Errorf("%s not recorded as set", c.envPath)
			}
		})
	}
}

// TestEnvWinsOverFile: Spec 9.1 rule 1.
func TestEnvWinsOverFile(t *testing.T) {
	f := newFixture(RoleController, minimalYAML+"limits:\n  clusterMaxJobs: 3\n")
	f.env["PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS"] = "5"
	if got := f.mustLoad(t).Limits.ClusterMaxJobs; got != 5 {
		t.Errorf("clusterMaxJobs = %d, want 5 (environment wins)", got)
	}
}

// TestEnvBadValues: a malformed value of a variable stops the start; the
// problem names the variable (the strict parse of the prototype,
// TestMalformedIntegersFailFast; Spec 9.8 booleans). Spec 9.1 strict
// numbers: NaN and the infinities are not decimal numbers on the environment
// path either (the YAML decoder refuses them too).
func TestEnvBadValues(t *testing.T) {
	cases := []struct{ name, value, text string }{
		{"PLUMBLINE_SERVER_PORT", "eighty", "integer"},
		{"PLUMBLINE_JOB_EXECUTION_TIMEOUT", "30 min", "integer"},
		{"PLUMBLINE_SYNC_BATCH_SIZE", "1h", "integer"},
		{"PLUMBLINE_API_ENABLED", "yes", "true or false"},
		{"PLUMBLINE_API_ENABLED", "1", "true or false"},
		{"PLUMBLINE_SCHEDULER_SPREAD", "ten minutes", "duration"},
		{"PLUMBLINE_DEPOT_STATE_MAX_BYTES", "32 MB", "quantity"},
		{"PLUMBLINE_JOB_PRIORITY_OVERRIDES", `{remediate: 1}`, "JSON object"},
		{"PLUMBLINE_JOB_PRIORITY_OVERRIDES", `{"remediate": 1} {}`, "trailing"},
		{"PLUMBLINE_CACHE_TTL_OVERRIDES_MAP", "rbac=5m,other=1m", "unknown name"},
		{"PLUMBLINE_DEV_MODE", "on", "true or false"},
		{"PLUMBLINE_LOG_LEVEL", "trace", "debug, info, warn or error"},
		{"PLUMBLINE_LOG_FORMAT", "pretty", "json or text"},
		{"PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR", "NaN", "decimal number"},
		{"PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR", "Inf", "decimal number"},
		{"PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR", "-Inf", "decimal number"},
		{"PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR", "nan", "decimal number"},
	}
	for _, c := range cases {
		t.Run(c.name+"="+c.value, func(t *testing.T) {
			f := newFixture(RoleController, minimalYAML)
			f.env[c.name] = c.value
			f.wantProblem(t, c.name, c.text)
		})
	}
}

// TestEnvListForms: rule 5 of Spec 9.3: comma-separated, spaces removed, an
// empty value is an empty list.
func TestEnvListForms(t *testing.T) {
	f := newFixture(RoleController, minimalYAML+"webhook:\n  branchPrefixes: [deps/]\n")
	f.env["PLUMBLINE_WEBHOOK_BRANCH_PREFIXES"] = ""
	f.env["PLUMBLINE_AUTODISCOVER_FILTER"] = " coderpunch/* , !coderpunch/archive-* "
	cfg := f.mustLoad(t)
	if len(cfg.Webhook.BranchPrefixes) != 0 {
		t.Errorf("empty value: branchPrefixes = %v, want []", cfg.Webhook.BranchPrefixes)
	}
	if got := strings.Join(cfg.Sync.AutodiscoverFilter, "|"); got != "coderpunch/*|!coderpunch/archive-*" {
		t.Errorf("autodiscoverFilter = %q", got)
	}
}

// TestUnknownPlumblineNames: an unknown PLUMBLINE_* name stops the start;
// the rule-4 name of a key with "—" also stops it; PLUMBLINE_TEST_* and the
// job names are ignored (Spec 9.3).
func TestUnknownPlumblineNames(t *testing.T) {
	stop := []struct{ name, text string }{
		{"PLUMBLINE_SERVER_PROT", "unknown variable"},
		{"PLUMBLINE_API_SERVICE_HOST", "enableServiceLinks"},
		{"PLUMBLINE_EVENTS_RAW_STREAM", "events.rawStream has no environment form"},
		{"PLUMBLINE_API_KEYS_MAX_LIFETIME", "api.keys.maxLifetime has no environment form"},
	}
	for _, c := range stop {
		f := newFixture(RoleController, minimalYAML)
		f.env[c.name] = "x"
		f.wantProblem(t, c.name, c.text)
	}
	f := newFixture(RoleController, minimalYAML)
	f.env["PLUMBLINE_TEST_DATABASE_URL"] = "postgres://x"
	f.env["PLUMBLINE_JOB_ID"] = "1"
	f.env["PLUMBLINE_ROLE"] = "controller"
	f.env["PLUMBLINE_CONFIG_FILE"] = configPath
	f.mustLoad(t)
}

// TestMendNamesWarn: Plumbline never reads MEND_RNV_*; one warning for each
// such variable, with the Plumbline name (Spec 9.1, ADR-011).
func TestMendNamesWarn(t *testing.T) {
	f := newFixture(RoleController, minimalYAML)
	f.env["MEND_RNV_CRON_APP_SYNC"] = "1 * * * *"
	f.env["MEND_RNV_SOMETHING_NEW"] = "x"
	cfg, problems := f.load()
	if cfg == nil {
		t.Fatalf("a MEND_RNV_* name must not stop the start: %v", problems)
	}
	if cfg.Sync.Cron != "0 0,4,8,12,16,20 * * *" {
		t.Errorf("MEND_RNV_CRON_APP_SYNC was read")
	}
	var warns []string
	for _, p := range Warnings(problems) {
		warns = append(warns, p.Path+": "+p.Message)
	}
	joined := strings.Join(warns, "\n")
	if !strings.Contains(joined, "MEND_RNV_CRON_APP_SYNC: Plumbline never reads MEND_RNV_* variables (ADR-011); Plumbline name: PLUMBLINE_CRON_APP_SYNC") ||
		!strings.Contains(joined, "MEND_RNV_SOMETHING_NEW") || len(warns) != 2 {
		t.Errorf("warnings = %v", warns)
	}
}

// TestMendNamesMapToKnownNames: each PLUMBLINE_* name in the Spec 9.4 map is
// a name of Spec 9.3.
func TestMendNamesMapToKnownNames(t *testing.T) {
	known := EnvNames()
	for mend, hint := range mendNames {
		for _, word := range strings.Fields(hint) {
			word = strings.Trim(word, ",;()")
			if strings.HasPrefix(word, "PLUMBLINE_") {
				if _, ok := known[word]; !ok {
					t.Errorf("%s maps to %s, which is not a Spec 9.3 name", mend, word)
				}
			}
		}
	}
}

// TestDeriveEnvName checks rule 4 of Spec 9.3 against rows of Spec 9.2 that
// use it.
func TestDeriveEnvName(t *testing.T) {
	for path, want := range map[string]string{
		"limits.clusterMaxJobs":             "PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS",
		"server.leaderLease.renewEvery":     "PLUMBLINE_SERVER_LEADER_LEASE_RENEW_EVERY",
		"depot.http.upstreamConnectTimeout": "PLUMBLINE_DEPOT_HTTP_UPSTREAM_CONNECT_TIMEOUT",
		"rateLimits.github.secondaryHold":   "PLUMBLINE_RATE_LIMITS_GITHUB_SECONDARY_HOLD",
		"depot.kv.coldStart.maxWait":        "PLUMBLINE_DEPOT_KV_COLD_START_MAX_WAIT",
		"platform.jobCredential":            "PLUMBLINE_PLATFORM_JOB_CREDENTIAL",
		"limits.jobTerminationGrace":        "PLUMBLINE_LIMITS_JOB_TERMINATION_GRACE",
		"rateLimits.github.measurePerJob":   "PLUMBLINE_RATE_LIMITS_GITHUB_MEASURE_PER_JOB",
		"depot.http.replicaService":         "PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE",
		"server.internalCaFile":             "PLUMBLINE_SERVER_INTERNAL_CA_FILE",
	} {
		if got := DeriveEnvName(path); got != want {
			t.Errorf("DeriveEnvName(%s) = %s, want %s", path, got, want)
		}
		if got := EnvNames()[want]; got != path {
			t.Errorf("EnvNames()[%s] = %q, want %q", want, got, path)
		}
	}
}

// TestEnvNamesUnique: each scalar key has at most one environment name, and
// each name one key (Spec 9.3).
func TestEnvNamesUnique(t *testing.T) {
	seen := map[string]string{}
	for _, f := range envFields(Defaults()) {
		if prev, dup := seen[f.name]; dup {
			t.Errorf("%s is the name of %s and %s", f.name, prev, f.path)
		}
		seen[f.name] = f.path
	}
}

// TestLoadReadsProcessEnvironment: Load takes the names from os.Environ and
// the values from getenv (Spec 9.3).
func TestLoadReadsProcessEnvironment(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte(minimalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUMBLINE_SERVER_PORT", "9001")
	cfg, problems := Load(path, os.Getenv, RoleCheck)
	if err := Err(problems); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.HTTPPort != 9001 {
		t.Errorf("httpPort = %d, want 9001", cfg.Server.HTTPPort)
	}
	t.Setenv("PLUMBLINE_NO_SUCH_NAME", "x")
	if _, problems := Load(path, os.Getenv, RoleCheck); Err(problems) == nil {
		t.Error("an unknown PLUMBLINE_* name must stop the start")
	}
}

// TestRangeRefusesNaN: Spec 9.1 strict numbers. A NaN that reaches the range
// check (min/max tags) is refused; x < min and x > max are both false for NaN.
func TestRangeRefusesNaN(t *testing.T) {
	cases := []struct {
		name string
		tag  reflect.StructTag
		x    float64
		want bool
	}{
		{"NaN with min and max", `min:"0" max:"1"`, math.NaN(), true},
		{"NaN with max only", `max:"1"`, math.NaN(), true},
		{"in range", `min:"0" max:"1"`, 0.5, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := &tagWalker{}
			w.checkRange("depot.kv.downTenantCapFactor", c.tag, c.x, false)
			if got := len(w.problems) > 0; got != c.want {
				t.Fatalf("problems = %v, want a problem: %v", w.problems, c.want)
			}
			if c.want && !strings.Contains(w.problems[0].Message, "decimal number") {
				t.Errorf("message = %q, want 'decimal number'", w.problems[0].Message)
			}
		})
	}
}
