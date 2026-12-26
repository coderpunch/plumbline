package config

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var digest = strings.Repeat("0123456789abcdef", 4)

func poolYAML(extra string) string {
	return "pools:\n  - name: p\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:" + digest + "\n" + extra
}

// chkCase is one CHK test: a passing fixture and a failing fixture.
type chkCase struct {
	name     string
	pass     *fixture
	fail     *fixture
	failPath string
	failText string
}

func runChk(t *testing.T, id string, cases []chkCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.pass != nil {
				c.pass.mustLoad(t)
			}
			c.fail.wantOneProblem(t, c.failPath, id+": ", c.failText)
		})
	}
}

func with(f *fixture, mod func(*fixture)) *fixture { mod(f); return f }

// TestCHK01: schemaVersion is 1.
func TestCHK01(t *testing.T) {
	runChk(t, "CHK-01", []chkCase{
		{"version 2", newFixture(RoleController, minimalYAML), newFixture(RoleController, "schemaVersion: 2\ngithub: {appId: 1}\n"), "schemaVersion", "must be 1"},
		{"missing", nil, newFixture(RoleController, "github: {appId: 1}\n"), "schemaVersion", "is required"},
	})
}

// TestCHK02: platform.type is github before M7; platform.endpoint ends with
// /. github.appId is required for github.
func TestCHK02(t *testing.T) {
	runChk(t, "CHK-02", []chkCase{
		// Spec 4.1.1: "platform not available before M7".
		{"gitlab", nil, newFixture(RoleController, minimalYAML+"platform: {type: gitlab}\n"), "platform.type", "platform not available before M7"},
		{"bitbucket-server", nil, newFixture(RoleController, minimalYAML+"platform: {type: bitbucket-server}\n"), "platform.type", "platform not available before M7"},
		{"bitbucket-server in env", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) {
			f.env["PLUMBLINE_PLATFORM"] = "bitbucket-server"
		}), "platform.type", "platform not available before M7"},
		{"endpoint", newFixture(RoleController, minimalYAML+"platform: {endpoint: \"https://api.github.com/\"}\n"),
			newFixture(RoleController, minimalYAML+"platform: {endpoint: \"https://api.github.com\"}\n"), "platform.endpoint", "must end with /"},
		{"appId", newFixture(RoleWebhook, "schemaVersion: 1\n"), newFixture(RoleController, "schemaVersion: 1\n"), "github.appId", "is required"},
	})
	// A value outside the enum is a problem, not a warning.
	foo := with(newFixture(RoleController, minimalYAML), func(f *fixture) { f.env["PLUMBLINE_PLATFORM"] = "foo" })
	cfg, problems := foo.load()
	found := false
	for _, p := range problems {
		found = found || (p.Path == "platform.type" && !p.Warning)
	}
	if cfg != nil || !found {
		t.Errorf("PLUMBLINE_PLATFORM=foo: config %v, problems %v", cfg != nil, problems)
	}
}

// TestCHK03: the role has each secret file that it needs, and the file is
// not empty (Spec 9.3). Port of TestWebhookSecretRequired.
func TestCHK03(t *testing.T) {
	missing := func(role Role, path string) *fixture {
		return with(newFixture(role, minimalYAML), func(f *fixture) { delete(f.files, path) })
	}
	empty := func(role Role, path string) *fixture {
		return with(newFixture(role, minimalYAML), func(f *fixture) { f.files[path] = "\n" })
	}
	runChk(t, "CHK-03", []chkCase{
		{"webhook secret required", newFixture(RoleWebhook, minimalYAML), missing(RoleWebhook, "/etc/plumbline/secrets/webhook/secret"), "webhook.secretFile", "needs this secret file"},
		{"webhook secret empty", nil, empty(RoleWebhook, "/etc/plumbline/secrets/webhook/secret"), "webhook.secretFile", "empty"},
		{"app key", newFixture(RoleController, minimalYAML), missing(RoleController, "/etc/plumbline/secrets/github-app/private-key.pem"), "github.appKeyFile", "needs this secret file"},
		{"app key not PEM", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) {
			f.files["/etc/plumbline/secrets/github-app/private-key.pem"] = "not a key"
		}), "github.appKeyFile", "no PEM block"},
		{"valkey password", newFixture(RoleController, minimalYAML+"depot: {kv: {enabled: false}}\n"),
			missing(RoleController, "/etc/plumbline/secrets/depot-kv/admin-password"), "depot.kv.adminPasswordFile", "needs this secret file"},
		{"depot-http token", newFixture(RoleDepotHTTP, minimalYAML), missing(RoleDepotHTTP, "/etc/plumbline/secrets/depot-http/admin-token"), "depot.http.adminTokenFile", "needs this secret file"},
		{"depot-http token short", nil, with(newFixture(RoleAPI, minimalYAML), func(f *fixture) {
			f.files["/etc/plumbline/secrets/depot-http/admin-token"] = secret40 + "\nshort"
		}), "depot.http.adminTokenFile", "line 2 has 5 bytes"},
		// One fault: the secret key file is there, the access key file is not.
		{"s3 keys", nil, with(newFixture(RoleAPI, minimalYAML+"logStore: {type: s3, s3: {url: \"s3://bucket/logs\", region: eu-central-1}}\n"), func(f *fixture) {
			f.files["/etc/plumbline/secrets/s3/secret-access-key"] = secret40 + "\n"
		}), "logStore.s3.accessKeyIdFile", "needs this secret file"},
		{"tenant host rules", newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o]}]\n"),
			newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], hostRulesFile: /run/t/host-rules.json}]\n"), "tenants[0].hostRulesFile", "cannot read"},
		{"tenant host rules not strict JSON", nil, with(newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], hostRulesFile: /run/t/h.json}]\n"), func(f *fixture) {
			f.files["/run/t/h.json"] = `[{matchHost:"x"}]`
		}), "tenants[0].hostRulesFile", "strict JSON required"},
		{"tenant host rules not an array", nil, with(newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], hostRulesFile: /run/t/h.json}]\n"), func(f *fixture) {
			f.files["/run/t/h.json"] = `{"an":"object"}`
		}), "tenants[0].hostRulesFile", "must be a JSON array"},
		{"job env name", nil, with(newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], jobEnvFile: /run/t/env}]\n"), func(f *fixture) {
			f.files["/run/t/env"] = "NODE_TLS_REJECT_UNAUTHORIZED=0123456789\n"
		}), "tenants[0].jobEnvFile", "not on the allowlist"},
	})
	// The api role without a server secret file: the scheme is off
	// (Spec 8.2), no problem.
	cfg := newFixture(RoleAPI, minimalYAML).mustLoad(t)
	if !cfg.Secrets.APIServerSecret.IsZero() {
		t.Error("server secret must be absent")
	}
	// Check mode reads no secret file.
	if p := CheckFile("/does/not/exist"); len(p) != 1 {
		t.Errorf("check mode problems = %v", p)
	}
}

// TestCHK04: api.serverSecretFile, if present: one or two lines; each line
// 32 bytes or more; not a known default.
func TestCHK04(t *testing.T) {
	file := func(content string) *fixture {
		return with(newFixture(RoleAPI, minimalYAML), func(f *fixture) {
			f.files["/etc/plumbline/secrets/api/server-secret"] = content
		})
	}
	runChk(t, "CHK-04", []chkCase{
		{"short", file(secret40 + "\n" + secret40 + "x\n"), file("too-short\n"), "api.serverSecretFile", "32 bytes or more"},
		{"renovate", nil, file("renovate"), "api.serverSecretFile", "known default"},
		{"abc123", nil, file(secret40 + "\nabc123"), "api.serverSecretFile", "line 2 is a known default"},
		{"three lines", nil, file(secret40 + "\n" + secret40 + "\n" + secret40), "api.serverSecretFile", "at most 2"},
	})
	cfg := file(secret40 + "\n" + secret40 + "x\n").mustLoad(t)
	if got := cfg.Secrets.APIServerSecret.Lines(); len(got) != 2 || got[1] != secret40+"x" {
		t.Errorf("lines = %d", len(got))
	}
}

// TestCHK05: webhook.secretFile: 32 bytes or more; not renovate (Spec 4.5.1
// settings table, ST-04). The boundary: 32 bytes load, 31 bytes do not, and
// the line break at the end of the file is not counted.
func TestCHK05(t *testing.T) {
	file := func(content string) *fixture {
		return with(newFixture(RoleWebhook, minimalYAML), func(f *fixture) {
			f.files["/etc/plumbline/secrets/webhook/secret"] = content
		})
	}
	s31, s32 := strings.Repeat("s", 31), strings.Repeat("s", 32)
	runChk(t, "CHK-05", []chkCase{
		{"short", file(secret40), file("shhh"), "webhook.secretFile", "32 bytes or more"},
		{"boundary 31 bytes", file(s32), file(s31), "webhook.secretFile", "has 31 bytes; the webhook secret needs 32 bytes or more"},
		{"boundary 31 bytes and a line break", file(s32 + "\n"), file(s31 + "\n"), "webhook.secretFile", "has 31 bytes"},
		{"renovate", nil, file("renovate\n"), "webhook.secretFile", "renovate"},
	})
	if got := file(secret40 + "\n").mustLoad(t).Secrets.WebhookSecret.Value(); got != secret40 {
		t.Error("webhook secret not loaded")
	}
	if got := file(s32 + "\n").mustLoad(t).Secrets.WebhookSecret.Value(); got != s32 {
		t.Errorf("32-byte webhook secret loaded as %d bytes, want 32 (the line break is not counted)", len(got))
	}
}

// TestCHK06: the job timeouts are from 1 to 50 minutes; the error names the
// token lifetime.
func TestCHK06(t *testing.T) {
	runChk(t, "CHK-06", []chkCase{
		{"limits", newFixture(RoleController, minimalYAML+"limits: {jobTimeoutMinutes: 50}\n"),
			newFixture(RoleController, minimalYAML+"limits: {jobTimeoutMinutes: 60}\n"), "limits.jobTimeoutMinutes", "token lives 1 hour"},
		{"limits zero", nil, newFixture(RoleController, minimalYAML+"limits: {jobTimeoutMinutes: 0}\n"), "limits.jobTimeoutMinutes", "from 1 to 50"},
		{"pool", newFixture(RoleController, minimalYAML+poolYAML("    jobTimeoutMinutes: 1\n")),
			newFixture(RoleController, minimalYAML+poolYAML("    jobTimeoutMinutes: 51\n")), "pools[0].jobTimeoutMinutes", "from 1 to 50"},
		{"rule", newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b], jobTimeoutMinutes: 50}]\n"),
			newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b], jobTimeoutMinutes: 0}]\n"), "repositoryRules[0].jobTimeoutMinutes", "from 1 to 50"},
		{"env", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) { f.env["PLUMBLINE_JOB_EXECUTION_TIMEOUT"] = "60" }),
			"limits.jobTimeoutMinutes", "token lives 1 hour"},
		// Spec 5.5.2 check 4, Spec 5.6.3: maxPending + the largest timeout +
		// the 300 s margin fit in the token life of 3600 s.
		{"maxPending with pool timeout", newFixture(RoleController, minimalYAML+"limits: {maxPending: 300s}\n"+poolYAML("    jobTimeoutMinutes: 50\n")),
			newFixture(RoleController, minimalYAML+"limits: {maxPending: 10m}\n"+poolYAML("    jobTimeoutMinutes: 50\n")), "limits.maxPending", "600 s maxPending + 3000 s job timeout (pools[0].jobTimeoutMinutes) + 300 s margin = 3900 s"},
		{"maxPending with default timeout", newFixture(RoleController, minimalYAML+"limits: {maxPending: 20m}\n"),
			newFixture(RoleController, minimalYAML+"limits: {maxPending: 30m}\n"), "limits.maxPending", "more than the token life of 3600 s"},
		{"maxPending with rule timeout", nil,
			newFixture(RoleController, minimalYAML+"limits: {maxPending: 6m}\nrepositoryRules: [{match: [a/b], jobTimeoutMinutes: 50}]\n"), "limits.maxPending", "360 s maxPending"},
	})
	// The range message names the configured maxPending (Spec 5.6.3).
	newFixture(RoleController, minimalYAML+"limits: {jobTimeoutMinutes: 60, maxPending: 120s}\n").wantOneProblem(t, "limits.jobTimeoutMinutes", "120 s maxPending")
}

// TestJobTimeoutSchemaBounds: Spec 9.2 gives the three jobTimeoutMinutes
// keys the type int (1 to 50), and Spec 9.8 Schema says that helm template
// in CI refuses a wrong value. The schema files come from the tags min and
// max, so the three fields carry them; CHK-06 owns the problem line
// (rangecheck), so a bad value gives one line (UT-01).
func TestJobTimeoutSchemaBounds(t *testing.T) {
	for _, f := range []struct {
		t     reflect.Type
		field string
	}{
		{reflect.TypeOf(Limits{}), "JobTimeoutMinutes"},
		{reflect.TypeOf(Pool{}), "JobTimeoutMinutes"},
		{reflect.TypeOf(RepositoryRule{}), "JobTimeoutMinutes"},
	} {
		sf, ok := f.t.FieldByName(f.field)
		if !ok {
			t.Fatalf("%s has no field %s", f.t, f.field)
		}
		if sf.Tag.Get("min") != "1" || sf.Tag.Get("max") != "50" || sf.Tag.Get("rangecheck") != "CHK-06" {
			t.Errorf("%s.%s tags = %q, want min 1, max 50 and rangecheck CHK-06", f.t, f.field, sf.Tag)
		}
	}
}

// TestCHK07: organizations in one tenant only; unique names; preset
// repositories.
func TestCHK07(t *testing.T) {
	runChk(t, "CHK-07", []chkCase{
		{"org in two tenants", newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [x]}, {id: b, orgs: [y]}]\n"),
			newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [x]}, {id: b, orgs: [X]}]\n"), "tenants[1].orgs[0]", "one tenant only"},
		{"tenant id", nil, newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [x]}, {id: a, orgs: [y]}]\n"), "tenants[1].id", "duplicate tenant id"},
		{"pool name", nil, newFixture(RoleController, minimalYAML+poolYAML("  - name: p\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:"+digest+"\n")), "pools[1].name", "duplicate pool name"},
		{"rule name", newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b]}, {match: [a/c]}]\n"),
			newFixture(RoleController, minimalYAML+"repositoryRules: [{name: r, match: [a/b]}, {name: r, match: [a/c]}]\n"), "repositoryRules[1].name", "duplicate rule name"},
		{"preset owner", newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [coderpunch], presetRepositories: [coderpunch/renovate-config]}]\n"),
			newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [coderpunch], presetRepositories: [other/renovate-config]}]\n"), "tenants[0].presetRepositories[0]", "not in orgs"},
		{"preset form", nil, newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [coderpunch], presetRepositories: [coderpunch]}]\n"), "tenants[0].presetRepositories[0]", "<owner>/<repo>"},
		{"preset count", nil, newFixture(RoleController, minimalYAML+"tenants: [{id: a, orgs: [o], presetRepositories: [o/a, o/b, o/c, o/d, o/e, o/f]}]\n"), "tenants[0].presetRepositories", "at most 5"},
	})
}

// TestCHK08: the image matches the digest pattern; the env names are on
// the allowlist and not refused.
func TestCHK08(t *testing.T) {
	runChk(t, "CHK-08", []chkCase{
		{"tag only", newFixture(RoleController, minimalYAML+poolYAML("")),
			newFixture(RoleController, minimalYAML+"pools: [{name: p, image: \"ghcr.io/coderpunch/plumbline-job:45.3.2\"}]\n"), "pools[0].image", "admission pattern"},
		{"full variant", newFixture(RoleController, minimalYAML+"pools: [{name: p, imageVariant: full, image: \"ghcr.io/coderpunch/plumbline-job:45.3.2-full@sha256:"+digest+"\"}]\n"),
			newFixture(RoleController, minimalYAML+poolYAML("    imageVariant: full\n")), "pools[0].image", "admission pattern"},
		{"env allowlist", newFixture(RoleController, minimalYAML+poolYAML("    env: {NODE_OPTIONS: \"--max-old-space-size=4096\", RENOVATE_X_FOO: \"1\", PIP_INDEX_URL: \"https://pypi.example.com/simple\", RENOVATE_NODE_ARGS: \"--x\"}\n")),
			newFixture(RoleController, minimalYAML+poolYAML("    env: {SSL_CERT_FILE: /x}\n")), "pools[0].env.SSL_CERT_FILE", "not on the allowlist"},
		{"refused name", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {RENOVATE_X_EXEC_GPID_HANDLE: \"true\"}\n")), "pools[0].env.RENOVATE_X_EXEC_GPID_HANDLE", "refused"},
		{"converted name", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {RENOVATE_X_DOCKER_MAX_PAGES: \"5\"}\n")), "pools[0].env.RENOVATE_X_DOCKER_MAX_PAGES", "refused"},
		// The name has the form of the wrapper allowlist RENOVATE_X_[A-Z0-9_]+
		// (Spec 5.3.3: any other name stops the job with exit code 80).
		{"lower-case suffix", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {RENOVATE_X_foo: \"1\"}\n")), "pools[0].env.RENOVATE_X_foo", "RENOVATE_X_[A-Z0-9_]+"},
		{"empty suffix", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {RENOVATE_X_: \"1\"}\n")), "pools[0].env.RENOVATE_X_", "RENOVATE_X_[A-Z0-9_]+"},
		{"dash in suffix", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {\"RENOVATE_X_A-B\": x}\n")), "pools[0].env.RENOVATE_X_A-B", "RENOVATE_X_[A-Z0-9_]+"},
		// Spec 5.2.5: a value of the env key has no line break.
		{"value line break", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {NODE_OPTIONS: \"a\\nb\"}\n")), "pools[0].env.NODE_OPTIONS", "line break"},
		{"value carriage return", nil, newFixture(RoleController, minimalYAML+poolYAML("    env: {RENOVATE_X_FOO: \"a\\rb\"}\n")), "pools[0].env.RENOVATE_X_FOO", "line break"},
		{"proxy line break", newFixture(RoleController, minimalYAML+poolYAML("    outboundProxy: {httpProxy: \"http://proxy:3128\", noProxy: \"a,b\"}\n")),
			newFixture(RoleController, minimalYAML+poolYAML("    outboundProxy: {httpProxy: \"http://proxy:3128\\nX=1\"}\n")), "pools[0].outboundProxy.httpProxy", "line break"},
		{"noProxy line break", nil, newFixture(RoleController, minimalYAML+poolYAML("    outboundProxy: {noProxy: \"a\\nb\"}\n")), "pools[0].outboundProxy.noProxy", "line break"},
		{"httpsProxy line break", nil, newFixture(RoleController, minimalYAML+poolYAML("    outboundProxy: {httpsProxy: \"http://p\\r\"}\n")), "pools[0].outboundProxy.httpsProxy", "line break"},
	})
	// The jobEnvFile rule refuses the empty suffix too (Spec 9.2).
	if err := CheckJobEnvName("RENOVATE_X_", false); err == nil {
		t.Error("RENOVATE_X_ accepted for tenants[].jobEnvFile")
	}
	if err := CheckJobEnvName("RENOVATE_X_FOO_1", false); err != nil {
		t.Errorf("RENOVATE_X_FOO_1: %v", err)
	}
	// The five CA names of Spec 5.3.3 step 1 come from the wrapper only; a pool env
	// never sets one (Spec 9.2 pools[].env, UT-06).
	for _, name := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS"} {
		t.Run("CA name "+name, func(t *testing.T) {
			newFixture(RoleController, minimalYAML+poolYAML("    env: {"+name+": /x}\n")).wantOneProblem(t, "pools[0].env."+name, "not on the allowlist")
		})
	}
}

// TestCHK09: each renovateConfig and preset passes the policy of Spec 9.5
// and the structure check hook.
func TestCHK09(t *testing.T) {
	tenant := func(rc string) *fixture {
		return newFixture(RoleController, minimalYAML+"tenants:\n  - id: t\n    orgs: [o]\n    renovateConfig:\n"+rc)
	}
	runChk(t, "CHK-09", []chkCase{
		{"fixed key", tenant("      packageRules: [{matchManagers: [npm]}]\n"), tenant("      prFooter: x\n"), "tenants[0].renovateConfig.prFooter", "fixed key"},
		{"nodeMaxMemory", tenant("      toolSettings: {jvmMaxMemory: 512}\n"), tenant("      toolSettings: {nodeMaxMemory: 512}\n"), "tenants[0].renovateConfig.toolSettings.nodeMaxMemory", "fixed key"},
		{"refused", nil, tenant("      redisUrl: redis://x\n"), "tenants[0].renovateConfig.redisUrl", "refused in every layer"},
		{"secrets", nil, tenant("      secrets: {A: b}\n"), "tenants[0].renovateConfig.secrets", "refused in every layer"},
		{"exec option in tenant", nil, tenant("      allowScripts: true\n"), "tenants[0].renovateConfig.allowScripts", "only the pool layer"},
		{"exec option in force", nil, tenant("      force: {allowedCommands: [\"^x$\"]}\n"), "tenants[0].renovateConfig.force.allowedCommands", "only the pool layer"},
		{"host rule token", tenant("      hostRules: [{matchHost: ghcr.io, enableHttp2: true}]\n"), tenant("      hostRules: [{matchHost: ghcr.io, token: x}]\n"), "tenants[0].renovateConfig.hostRules[0].token", "credentials come from the tenant files"},
		{"remediate preset", newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o]}]\nschedulers: {remediate: {orgs: {o: {preset: {vulnerabilityAlerts: {labels: [security]}}}}}}\n"),
			newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o]}]\nschedulers: {remediate: {orgs: {o: {preset: {exposeAllEnv: true}}}}}\n"), "schedulers.remediate.orgs.o.preset.exposeAllEnv", "only the pool layer"},
		{"rule layer", nil, newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b], renovateConfig: {customEnvVariables: {A: b}}}]\n"), "repositoryRules[0].renovateConfig.customEnvVariables", "only the pool layer"},
		// CT-07 review of the CLI 45.3.2: processEnv is an exec option and
		// inheritConfigTrusted is refused in every layer (Spec 5.4.5, Spec 9.5).
		{"processEnv in tenant", newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {processEnv: {A: b}}\n")), tenant("      processEnv: {A: b}\n"), "tenants[0].renovateConfig.processEnv", "only the pool layer"},
		{"inheritConfigTrusted", nil, newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {inheritConfigTrusted: true}\n")), "pools[0].renovateConfig.inheritConfigTrusted", "refused in every layer"},
		// globalExtends presets become global configuration in the CLI
		// (Spec 5.4.1, Spec 9.5, Spec 11.2.1, TM-23).
		{"globalExtends", nil, tenant("      globalExtends: [\"github>coderpunch/renovate-config\"]\n"), "tenants[0].renovateConfig.globalExtends", "refused in every layer"},
		{"shell needs commands", newFixture(RoleController, minimalYAML+poolYAML("    depot: {kv: ro}\n    queues: [q]\n    renovateConfig: {allowedCommands: [\"^x$\"], allowShellExecutorForPostUpgradeCommands: true}\nqueues: [{name: q}]\n")),
			newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {allowShellExecutorForPostUpgradeCommands: true}\n")), "pools[0].renovateConfig.allowShellExecutorForPostUpgradeCommands", "needs allowedCommands"},
	})
	// The structure check hook gets each layer (Spec 9.5 check 1).
	f := tenant("      onboarding: maybe\n")
	opts := f.options()
	var layers []string
	opts.RenovateSchema = func(layer Layer, path string, rc RenovateConfig) []string {
		layers = append(layers, string(layer)+":"+path)
		if _, ok := rc["onboarding"].(string); ok {
			return []string{"onboarding must be a boolean"}
		}
		return nil
	}
	_, problems := LoadWith(configPath, opts)
	if err := Err(problems); err == nil || !strings.Contains(err.Error(), "tenants[0].renovateConfig: CHK-09: onboarding must be a boolean") {
		t.Errorf("schema problem not reported: %v", err)
	}
	if strings.Join(layers, ",") != "tenant:tenants[0].renovateConfig,remediate:schedulers.remediate.preset" {
		t.Errorf("layers = %v", layers)
	}
}

// TestCHK10: an exec pool has no depot.kv: rw, and serves only declared
// queues (TM-23).
func TestCHK10(t *testing.T) {
	exec := "    renovateConfig: {allowScripts: true}\n"
	runChk(t, "CHK-10", []chkCase{
		{"kv rw", newFixture(RoleController, minimalYAML+poolYAML(exec+"    depot: {kv: ro}\n    queues: [trusted-exec]\nqueues: [{name: trusted-exec}]\n")),
			newFixture(RoleController, minimalYAML+poolYAML(exec+"    queues: [trusted-exec]\nqueues: [{name: trusted-exec}]\n")), "pools[0].depot.kv", "ro or off"},
		{"main", nil, newFixture(RoleController, minimalYAML+poolYAML(exec+"    depot: {kv: off}\n")), "pools[0].queues[0]", "not main and not all"},
		{"undeclared", nil, newFixture(RoleController, minimalYAML+poolYAML(exec+"    depot: {kv: off}\n    queues: [later]\n")), "pools[0].queues[0]", "only queues of the queues section"},
		// The CLI applies force over the global settings, so an exec option
		// in force also makes an exec pool (Spec 9.5, TM-23).
		{"force allowScripts", newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {force: {allowScripts: true}}\n    depot: {kv: ro}\n    queues: [x]\nqueues: [{name: x}]\n")),
			newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {force: {allowScripts: true}}\n    depot: {kv: off}\n")), "pools[0].queues[0]", "not main and not all"},
		{"force allowedCommands", nil,
			newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {force: {allowedCommands: [\"^x$\"]}}\n    queues: [x]\nqueues: [{name: x}]\n")), "pools[0].depot.kv", "ro or off"},
	})
	for _, rc := range []string{`{"force": {"allowPlugins": true}}`, `{"force": {"allowedUnsafeExecutions": ["goGenerate"]}}`} {
		if !IsExecConfig(mustRC(t, rc)) {
			t.Errorf("IsExecConfig(%s) = false", rc)
		}
	}
	for _, rc := range []string{`{"force": {"allowScripts": false}}`, `{"force": {"allowedCommands": []}}`, `{"force": true}`} {
		if IsExecConfig(mustRC(t, rc)) {
			t.Errorf("IsExecConfig(%s) = true", rc)
		}
	}
	cfg := newFixture(RoleController, minimalYAML+poolYAML(exec+"    depot: {kv: ro}\n    queues: [x]\nqueues: [{name: x}]\n")).mustLoad(t)
	if q := cfg.ExecPoolQueues(); len(q) != 1 || q[0] != "x" {
		t.Errorf("ExecPoolQueues = %v", q)
	}
}

func mustRC(t *testing.T, s string) RenovateConfig {
	t.Helper()
	var rc RenovateConfig
	if err := json.Unmarshal([]byte(s), &rc); err != nil {
		t.Fatal(err)
	}
	return rc
}

// TestCHK11: the UI sign-in modes and their keys.
func TestCHK11(t *testing.T) {
	gw := "ui:\n  signInModes: [gateway]\n  publicUrl: https://plumbline.example.com\n  gateway: {issuerUrl: \"https://auth.example.com/realms/x\", audience: plumbline}\n"
	api := func(yaml string) *fixture {
		return with(newFixture(RoleAPI, minimalYAML+yaml), func(f *fixture) {
			f.files["/etc/plumbline/secrets/ui/session-key"] = hexKey + "\n"
			f.files["/etc/plumbline/secrets/ui/encryption-key"] = hexKey + "\n" + strings.Repeat("cd", 32) + "\n"
		})
	}
	// UT-01: each bad case has one fault, so the oidc and github cases get
	// the client secret file and only one key is missing.
	clientSecrets := func(f *fixture) *fixture {
		f.files["/etc/plumbline/secrets/oidc/client-secret"] = secret40 + "\n"
		f.files["/etc/plumbline/secrets/github-oauth/client-secret"] = secret40 + "\n"
		return f
	}
	oidc := "  oidc: {issuerUrl: \"https://auth.example.com/realms/x\", clientId: plumbline}\n"
	runChk(t, "CHK-11", []chkCase{
		{"gateway alone", api(gw), clientSecrets(api(strings.Replace(gw, "[gateway]", "[gateway, oidc]", 1) + oidc)), "ui.signInModes", "only mode"},
		{"gateway keys", nil, api("ui: {signInModes: [gateway], publicUrl: \"https://x.example.com\", gateway: {audience: plumbline}}\n"), "ui.gateway.issuerUrl", "is required"},
		{"oidc keys", clientSecrets(api("ui: {signInModes: [oidc], publicUrl: \"https://x.example.com\", oidc: {issuerUrl: \"https://auth.example.com/realms/x\", clientId: p}}\n")),
			clientSecrets(api("ui: {signInModes: [oidc], publicUrl: \"https://x.example.com\", oidc: {issuerUrl: \"https://auth.example.com/realms/x\"}}\n")), "ui.oidc.clientId", "is required"},
		{"github keys", clientSecrets(api("ui: {signInModes: [github], publicUrl: \"https://x.example.com\", github: {clientId: p}}\n")),
			clientSecrets(api("ui: {signInModes: [github], publicUrl: \"https://x.example.com\"}\n")), "ui.github.clientId", "is required"},
		{"publicUrl", nil, api(strings.Replace(gw, "  publicUrl: https://plumbline.example.com\n", "", 1)), "ui.publicUrl", "is required"},
		{"session key", nil, with(api(gw), func(f *fixture) { f.files["/etc/plumbline/secrets/ui/session-key"] = "abc\n" }), "ui.sessionKeyFile", "64 hexadecimal"},
		{"session key two lines", nil, with(api(gw), func(f *fixture) { f.files["/etc/plumbline/secrets/ui/session-key"] = hexKey + "\n" + hexKey }), "ui.sessionKeyFile", "at most 1"},
		{"encryption key", nil, with(api(gw), func(f *fixture) { f.files["/etc/plumbline/secrets/ui/encryption-key"] = hexKey + "\nzz" }), "ui.encryptionKeyFile", "line 2 must be 64 hexadecimal"},
	})
	// http:// only in dev mode (Spec 8.7, Spec 9.3).
	f := api(strings.Replace(gw, "https://plumbline", "http://plumbline", 1))
	// UT-01: one line, from the url check of Spec 9.2 that CHK-11 relies on,
	// and none for the derived ui.github.redirectUri.
	f.wantOneProblem(t, "ui.publicUrl", "must use https://")
	f.env["PLUMBLINE_DEV_MODE"] = "true"
	cfg := f.mustLoad(t)
	if got := cfg.Secrets.EncryptionKey.Lines(); len(got) != 2 {
		t.Errorf("encryption key lines = %d", len(got))
	}
}

// TestCHK12: the CSP values have no *, 'unsafe-inline' or 'unsafe-eval'.
func TestCHK12(t *testing.T) {
	csp := func(v string) *fixture {
		return newFixture(RoleController, minimalYAML+"ui:\n  csp:\n    imgSrc: \""+v+"\"\n")
	}
	runChk(t, "CHK-12", []chkCase{
		{"star", csp("'self' https://avatars.githubusercontent.com"), csp("'self' https://*.example.com"), "ui.csp.imgSrc", "must not contain *"},
		{"unsafe-inline", nil, csp("'self' 'unsafe-inline'"), "ui.csp.imgSrc", "unsafe"},
		{"unsafe-eval", nil, csp("'unsafe-eval'"), "ui.csp.imgSrc", "unsafe"},
		// CSP keyword sources are ASCII case-insensitive (CSP3 2.3.1), so
		// another case is the same keyword and the start check refuses it
		// too (Spec 8.7).
		{"UNSAFE-INLINE", nil, csp("'self' 'UNSAFE-INLINE'"), "ui.csp.imgSrc", "unsafe"},
		{"Unsafe-Eval", nil, csp("'self' 'Unsafe-Eval'"), "ui.csp.imgSrc", "unsafe"},
		{"semicolon", nil, csp("'self'; script-src x"), "ui.csp.imgSrc", "not a CSP source list"},
		{"empty", nil, csp(""), "ui.csp.imgSrc", "not a CSP source list"},
	})
}

// TestCHK13: the oidcGroups values and the cache TTL maximums.
func TestCHK13(t *testing.T) {
	runChk(t, "CHK-13", []chkCase{
		{"group role", newFixture(RoleController, minimalYAML+"rbac: {oidcGroups: {k8s-admins: admin, k8s-viewers: viewer}}\n"),
			newFixture(RoleController, minimalYAML+"rbac: {oidcGroups: {k8s-admins: root}}\n"), "rbac.oidcGroups.k8s-admins", "admin, operator or viewer"},
		{"rbac ttl", newFixture(RoleController, minimalYAML+"rbac: {cacheTtl: {rbac: 1h, rbacIdentity: 8h}}\n"),
			newFixture(RoleController, minimalYAML+"rbac: {cacheTtl: {rbac: 61m}}\n"), "rbac.cacheTtl.rbac", "1h or less"},
		{"identity ttl", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) { f.env["PLUMBLINE_CACHE_TTL_OVERRIDES_MAP"] = "rbac-identity=9h" }), "rbac.cacheTtl.rbacIdentity", "8h or less"},
	})
}

// TestCHK14: server.httpDisabled: true needs an HTTPS configuration.
func TestCHK14(t *testing.T) {
	pass := with(newFixture(RoleAPI, minimalYAML+"server: {httpDisabled: true}\n"), func(f *fixture) {
		f.env["PLUMBLINE_SERVER_HTTPS_CONFIG"] = `{"baseConfig": {"cert": "file:///tls/tls.crt", "key": "file:///tls/tls.key"}}`
	})
	runChk(t, "CHK-14", []chkCase{
		{"no https", pass, newFixture(RoleAPI, minimalYAML+"server: {httpDisabled: true}\n"), "server.httpDisabled", "needs an HTTPS configuration"},
		{"no https webhook", nil, newFixture(RoleWebhook, minimalYAML+"server: {httpDisabled: true}\n"), "server.httpDisabled", "needs an HTTPS configuration"},
	})
	// Spec 10.1.4 (EE-207), Spec 11.8.2 (EE-206): with server.httpDisabled
	// the kubelet probes use the port https by the Pod IP, so without SNI
	// and without a client certificate. The HTTPS configuration then needs
	// a baseConfig that does not require a client certificate.
	https := func(role Role, httpDisabled bool, value string) *fixture {
		return with(newFixture(role, minimalYAML+fmt.Sprintf("server: {httpDisabled: %t}\n", httpDisabled)), func(f *fixture) {
			f.env["PLUMBLINE_SERVER_HTTPS_CONFIG"] = value
		})
	}
	const (
		mTLS    = `{"baseConfig": {"cert": "file:///t/c", "key": "file:///t/k", "ca": "file:///t/ca", "requestCert": true, "rejectUnauthorized": true}}`
		sniOnly = `{"SNIConfig": {"a.example": {"cert": "file:///t/c", "key": "file:///t/k"}}}`
	)
	runChk(t, "CHK-14", []chkCase{
		{"client certificate required", https(RoleAPI, true, `{"baseConfig": {"cert": "file:///t/c", "key": "file:///t/k", "ca": "file:///t/ca", "requestCert": true}}`),
			https(RoleAPI, true, mTLS), "server.httpDisabled", "the kubelet probes send no client certificate"},
		{"client certificate required webhook", nil, https(RoleWebhook, true, mTLS), "server.httpDisabled", "the kubelet probes send no client certificate"},
		{"no baseConfig", https(RoleAPI, true, `{"baseConfig": {"cert": "file:///t/c", "key": "file:///t/k"}, "SNIConfig": {"a.example": {"cert": "file:///t/c", "key": "file:///t/k", "ca": "file:///t/ca", "requestCert": true, "rejectUnauthorized": true}}}`),
			https(RoleAPI, true, sniOnly), "server.httpDisabled", "the kubelet probes send no SNI name: the HTTPS configuration needs baseConfig"},
	})
	// With port 8080 the probes use it, so both forms are allowed.
	https(RoleAPI, false, mTLS).mustLoad(t)
	https(RoleAPI, false, sniOnly).mustLoad(t)
	// Spec 9.3: PLUMBLINE_SERVER_HTTPS_CONFIG is a variable of the webhook
	// and api roles only, and only they have the public listener (Spec
	// 9.2 server.httpDisabled). The controller and depot-http do not get the
	// variable, so CHK-14 does not stop them.
	for _, role := range []Role{RoleController, RoleDepotHTTP} {
		t.Run("no check in "+string(role), func(t *testing.T) {
			newFixture(role, minimalYAML+"server: {httpDisabled: true}\n").mustLoad(t)
		})
	}
	// Spec 9.8: `plumbline config check` runs without the process
	// environment of the roles, so it cannot see the variable. It gives a
	// warning and does not fail a correct file.
	t.Run("check mode", func(t *testing.T) {
		cfg, problems := newFixture(RoleCheck, minimalYAML+"server: {httpDisabled: true}\n").load()
		if cfg == nil || Err(problems) != nil {
			t.Fatalf("check mode failed: %v", problems)
		}
		w := Warnings(problems)
		if len(w) != 1 || w[0].Path != "server.httpDisabled" || !strings.Contains(w[0].Message, "CHK-14: ") ||
			!strings.Contains(w[0].Message, "PLUMBLINE_SERVER_HTTPS_CONFIG") {
			t.Errorf("warnings = %v, want one CHK-14 warning at server.httpDisabled", w)
		}
		cfg, problems = newFixture(RoleCheck, minimalYAML+"server: {httpDisabled: true, httpsConfigFile: /tls/https.json}\n").load()
		if cfg == nil || len(problems) != 0 {
			t.Errorf("httpsConfigFile set: problems = %v", problems)
		}
	})
	if cfg := pass.mustLoad(t); cfg.Process.ServerHTTPS == nil || cfg.Process.ServerHTTPS.BaseConfig.Key != "file:///tls/tls.key" {
		t.Error("server HTTPS configuration not parsed")
	}
	// The environment form needs a file:// key and refuses other keys
	// (Spec 11.8.2).
	for value, text := range map[string]string{
		`{"baseConfig": {"cert": "file:///a", "key": "base64://AAAA"}}`:         "file:// value",
		`{"baseConfig": {"cert": "file:///a", "key": "file:///b", "pfx": "x"}}`: "unknown field",
		`{}`: "needs baseConfig or SNIConfig",
	} {
		f := newFixture(RoleAPI, minimalYAML)
		f.env["PLUMBLINE_SERVER_HTTPS_CONFIG"] = value
		f.wantOneProblem(t, "PLUMBLINE_SERVER_HTTPS_CONFIG", text)
	}
	f := newFixture(RoleAPI, minimalYAML)
	f.env["PLUMBLINE_CLIENT_HTTPS_CONFIG"] = `{"rejectUnauthorized": false}`
	f.wantOneProblem(t, "PLUMBLINE_CLIENT_HTTPS_CONFIG", "EE-235")
}

// TestCHK15: the event sinks.
func TestCHK15(t *testing.T) {
	kafka := "events:\n  sinks: [kafka]\n  kafka:\n    producerGlobalConfig:\n"
	saslKeys := "      security.protocol: sasl_ssl\n      sasl.mechanisms: SCRAM-SHA-512\n      sasl.username: plumbline\n"
	api := func(yaml string) *fixture {
		return with(newFixture(RoleAPI, minimalYAML+yaml), func(f *fixture) {
			f.files["/etc/plumbline/secrets/events/http-hmac"] = secret40
			f.files["/run/kafka/password"] = "pw"
		})
	}
	runChk(t, "CHK-15", []chkCase{
		{"broker list", api(kafka + "      bootstrap.servers: kafka:9092\n" + saslKeys + "      sasl.password: file:///run/kafka/password\n"), api(kafka + "      client.id: plumbline\n"), "events.kafka.producerGlobalConfig", "metadata.broker.list or bootstrap.servers"},
		{"unknown key", nil, api(kafka + "      metadata.broker.list: k:9092\n      socket.timeout.ms: \"10\"\n"), "events.kafka.producerGlobalConfig.socket.timeout.ms", "not a mapped librdkafka key"},
		{"password literal", nil, api(kafka + "      metadata.broker.list: k:9092\n" + saslKeys + "      sasl.password: secret\n"), "events.kafka.producerGlobalConfig.sasl.password", "file://"},
		{"topic key", nil, api("events:\n  kafka:\n    topicConfig: {retention.ms: \"1\"}\n"), "events.kafka.topicConfig.retention.ms", "not a mapped"},
		{"http url", api("events: {sinks: [http], http: {url: \"https://hooks.example.com/\"}}\n"), api("events: {sinks: [http]}\n"), "events.http.url", "needs a URL"},
		{"http key length", nil, with(api("events: {sinks: [http], http: {url: \"https://hooks.example.com/\"}}\n"), func(f *fixture) {
			f.files["/etc/plumbline/secrets/events/http-hmac"] = "short"
		}), "events.http.hmacSecretFile", "32 bytes or more"},
	})
}

// TestCHK16: Merge Confidence needs the key file in the depot-http role.
func TestCHK16(t *testing.T) {
	yaml := minimalYAML + "depot: {mergeConfidence: {enabled: true}}\n"
	runChk(t, "CHK-16", []chkCase{
		{"key file", with(newFixture(RoleDepotHTTP, yaml), func(f *fixture) { f.files["/etc/plumbline/mc/key"] = "mend-key" }),
			newFixture(RoleDepotHTTP, yaml), "depot.mergeConfidence.keyFile", "needs the key file"},
	})
	// Other roles do not read the key (OD-4: only depot-http mounts it).
	newFixture(RoleController, yaml).mustLoad(t)
}

// TestCHK17: PGSSLMODE verify-full or verify-ca; no PGPASSWORD.
func TestCHK17(t *testing.T) {
	runChk(t, "CHK-17", []chkCase{
		{"sslmode", with(newFixture(RoleAPI, minimalYAML), func(f *fixture) { f.env["PGSSLMODE"] = "verify-ca" }),
			with(newFixture(RoleAPI, minimalYAML), func(f *fixture) { f.env["PGSSLMODE"] = "require" }), "PGSSLMODE", "verify-full or verify-ca"},
		{"sslmode missing", nil, with(newFixture(RoleWebhook, minimalYAML), func(f *fixture) { delete(f.env, "PGSSLMODE") }), "PGSSLMODE", "verify-full or verify-ca"},
		{"pgpassword", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) { f.env["PGPASSWORD"] = "x" }), "PGPASSWORD", "PGPASSFILE"},
	})
	// Dev mode allows another PGSSLMODE; depot-http has no database.
	with(newFixture(RoleAPI, minimalYAML), func(f *fixture) {
		f.env["PGSSLMODE"] = "disable"
		f.env["PLUMBLINE_DEV_MODE"] = "true"
	}).mustLoad(t)
	newFixture(RoleDepotHTTP, minimalYAML).mustLoad(t)
}

// TestCHK18: limits.jobPriorities keys are job reasons of ADR-021.
func TestCHK18(t *testing.T) {
	runChk(t, "CHK-18", []chkCase{
		{"reason", newFixture(RoleController, minimalYAML+"limits: {jobPriorities: {remediate: 125, schedule-hot: 5}}\n"),
			newFixture(RoleController, minimalYAML+"limits: {jobPriorities: {nightly: 5}}\n"), "limits.jobPriorities.nightly", "unknown job reason"},
		{"env", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) { f.env["PLUMBLINE_JOB_PRIORITY_OVERRIDES"] = `{"push": 1}` }), "limits.jobPriorities.push", "unknown job reason"},
		// job.priority is a PostgreSQL integer (Spec 3.2, 0001_init.sql): a
		// value that the load accepts must fit after the offset and the
		// boost of Spec 4.6. Design choice: 0 to 1000000.
		{"value above the range", newFixture(RoleController, minimalYAML+"limits: {jobPriorities: {automerge: 1000000, hourly: 0}}\n"),
			newFixture(RoleController, minimalYAML+"limits: {jobPriorities: {automerge: 3000000000}}\n"), "limits.jobPriorities.automerge", "from 0 to 1000000"},
		{"negative value", nil, newFixture(RoleController, minimalYAML+"limits: {jobPriorities: {automerge: -5}}\n"), "limits.jobPriorities.automerge", "from 0 to 1000000"},
		{"env value above the range", nil, with(newFixture(RoleController, minimalYAML), func(f *fixture) {
			f.env["PLUMBLINE_JOB_PRIORITY_OVERRIDES"] = `{"automerge": 3000000000}`
		}), "limits.jobPriorities.automerge", "from 0 to 1000000"},
	})
	// The largest value keeps the effective priority of Spec 4.6 (base + 50
	// priorityOffset + 5 remediate boost) inside the PostgreSQL integer.
	if maxJobPriority+50+5 > math.MaxInt32 {
		t.Errorf("maxJobPriority %d does not fit job.priority", maxJobPriority)
	}
	// The schema files take the range from the tags of the field.
	sf, _ := reflect.TypeOf(Limits{}).FieldByName("JobPriorities")
	if sf.Tag.Get("min") != "0" || sf.Tag.Get("max") != fmt.Sprint(maxJobPriority) || sf.Tag.Get("rangecheck") != "CHK-18" {
		t.Errorf("Limits.JobPriorities tags = %q, want min 0, max %d and rangecheck CHK-18", sf.Tag, maxJobPriority)
	}
	if len(jobReasons) != 23 {
		t.Errorf("jobReasons has %d values, want 23 (EE-033)", len(jobReasons))
	}
}

// TestCHK19: assignments use declared queues, or main for a repository.
func TestCHK19(t *testing.T) {
	q := "queues: [{name: canary}]\n"
	runChk(t, "CHK-19", []chkCase{
		{"org main", newFixture(RoleController, minimalYAML+q+"assignments: {orgs: {coderpunch: canary}, repos: {coderpunch/warren: main}}\n"),
			newFixture(RoleController, minimalYAML+q+"assignments: {orgs: {coderpunch: main}}\n"), "assignments.orgs.coderpunch", "declared queue"},
		{"repo undeclared", nil, newFixture(RoleController, minimalYAML+q+"assignments: {repos: {coderpunch/warren: other}}\n"), "assignments.repos.coderpunch/warren", "declared queue or main"},
		{"repo form", nil, newFixture(RoleController, minimalYAML+q+"assignments: {repos: {warren: canary}}\n"), "assignments.repos.warren", "<org>/<repo>"},
		// Spec 3.2.5: queue_assignment.target is lower case and part of the primary key.
		{"case duplicate", nil, newFixture(RoleController, minimalYAML+q+"assignments: {repos: {CoderPunch/Warren: canary, coderpunch/warren: main}}\n"), "assignments.repos.coderpunch/warren", "differ only in case"},
	})
}

// TestDeclaredLowerCase: the declared assignments have lower-case targets,
// because queue_assignment.target has CHECK (target = lower(target)) (Spec 3.2.5, Spec 9.6).
func TestDeclaredLowerCase(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML+"queues: [{name: canary}]\nassignments: {orgs: {CoderPunch: canary}, repos: {CoderPunch/Warren: main, abc/def: canary}}\n").mustLoad(t)
	want := []DeclaredAssignment{
		{Kind: AssignmentOrg, Target: "coderpunch", Queue: "canary"},
		{Kind: AssignmentRepo, Target: "abc/def", Queue: "canary"},
		{Kind: AssignmentRepo, Target: "coderpunch/warren", Queue: "main"},
	}
	if got := cfg.Declared().Assignments; !slices.Equal(got, want) {
		t.Errorf("Declared().Assignments = %+v, want %+v", got, want)
	}
}

// TestCHK20: a repository rule with schedule has a valid name.
func TestCHK20(t *testing.T) {
	runChk(t, "CHK-20", []chkCase{
		{"name", newFixture(RoleController, minimalYAML+"repositoryRules: [{name: apps-hourly, match: [coderpunch/h3xinfra-apps], schedule: {cold: \"35 * * * *\", all: \"off\"}}]\n"),
			newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [coderpunch/h3xinfra-apps], schedule: {cold: \"35 * * * *\"}}]\n"), "repositoryRules[0].name", "needs a name"},
	})
	// UT-01: a set name that fails the key pattern of Spec 9.2 gives one
	// line, the pattern line, not a second CHK-20 line.
	newFixture(RoleController, minimalYAML+"repositoryRules: [{name: Hourly, match: [a/b], schedule: {hot: \"off\"}}]\n").
		wantOneProblem(t, "repositoryRules[0].name", `"Hourly" does not match`)
}

// TestOneLineForOneFault: UT-01 (Spec 13.2) wants one problem line for one
// bad value; a key rule and a CHK rule do not both report it.
func TestOneLineForOneFault(t *testing.T) {
	api := func(yaml string) *fixture {
		return with(newFixture(RoleAPI, minimalYAML+yaml), func(f *fixture) {
			f.files["/etc/plumbline/secrets/events/http-hmac"] = secret40
		})
	}
	api("events: {sinks: [http], http: {url: \"http://x/\"}}\n").wantOneProblem(t, "events.http.url", "must use https://")
	newFixture(RoleController, minimalYAML+poolYAML("    dryRun: full\n    renovateConfig: {dryRun: full}\n")).
		wantOneProblem(t, "pools[0].renovateConfig.dryRun", "CHK-09: ", "fixed key", "use pools[].dryRun")
	newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {dryRun: full}\n")).
		wantOneProblem(t, "pools[0].renovateConfig.dryRun", "CHK-09: ", "use pools[].dryRun")
}

// TestURLCredentialsNotShown: a `url` value with user information gives one
// problem line (UT-01) that never shows the password (Spec 9.3 "It never
// logs the content"; Spec 9.2 type url), also when the value fails another
// check of the type first (no https, no parse, no host).
func TestURLCredentialsNotShown(t *testing.T) {
	const password = "s3cr3t-pw"
	for _, c := range []struct{ name, url, text string }{
		{"https", "https://user:" + password + "@x.example.com/", "must not hold credentials"},
		{"http without dev mode", "http://user:" + password + "@x.example.com/", "must not hold credentials"},
		{"other scheme", "ftp://user:" + password + "@x.example.com/", "must not hold credentials"},
		{"bad port", "https://user:" + password + "@x.example.com:bad/", "is not an absolute URL"},
		{"bad escape in the user", "https://us%zzer:" + password + "@x.example.com/", "is not an absolute URL"},
		{"no scheme", "user:" + password + "@x.example.com", "is not an absolute URL"},
		{"no https, '@' in the path", "ftp://x.example.com/" + password + "@y", "must use https://"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := with(newFixture(RoleAPI, minimalYAML+"events: {sinks: [http], http: {url: \""+c.url+"\"}}\n"), func(f *fixture) {
				f.files["/etc/plumbline/secrets/events/http-hmac"] = secret40
			})
			f.wantOneProblem(t, "events.http.url", c.text)
			_, problems := f.load()
			for _, p := range problems {
				if strings.Contains(p.String(), password) {
					t.Errorf("the problem line shows the password: %s", p)
				}
			}
		})
	}
}

// TestCHK21: each tenant secret value for redact has 8 characters or more.
func TestCHK21(t *testing.T) {
	yaml := minimalYAML + `tenants:
  - id: t
    orgs: [o]
    hostRulesFile: /run/t/host-rules.json
    renovateSecretsFile: /run/t/secrets.json
    jobEnvFile: /run/t/env
repositoryRules:
  - match: [o/a]
    hostRulesFiles: [/run/r/host-rules.json]
`
	long := "12345678"
	files := func(hostToken, secret, envValue, ruleToken string, tlsKey ...string) *fixture {
		key := long
		if len(tlsKey) > 0 {
			key = tlsKey[0]
		}
		return with(newFixture(RoleController, yaml), func(f *fixture) {
			f.files["/run/t/host-rules.json"] = `[{"matchHost": "ghcr.io", "username": "u", "password": "` + hostToken + `"},` +
				`{"matchHost": "registry.example.com", "httpsCertificate": "c", "httpsPrivateKey": "` + key + `"}]`
			f.files["/run/t/secrets.json"] = `{"NPM_TOKEN": "` + secret + `"}`
			f.files["/run/t/env"] = "PIP_INDEX_URL=" + envValue + "\n"
			f.files["/run/r/host-rules.json"] = `[{"matchHost": "x.io", "token": "` + ruleToken + `"}]`
		})
	}
	runChk(t, "CHK-21", []chkCase{
		{"host rule", files(long, long, long, long), files("1234567", long, long, long), "tenants[0].hostRulesFile", "password has fewer than 8"},
		{"secrets", nil, files(long, "short", long, long), "tenants[0].renovateSecretsFile", "fewer than 8"},
		{"job env", nil, files(long, long, "x", long), "tenants[0].jobEnvFile", "PIP_INDEX_URL has fewer than 8"},
		{"rule host rules", nil, files(long, long, long, "tok"), "repositoryRules[0].hostRulesFiles", "token has fewer than 8"},
		// Spec 9.8 CHK-21: each token, password and httpsPrivateKey of a host rule.
		{"client TLS key", nil, files(long, long, long, long, "k-short"), "tenants[0].hostRulesFile", "host rule 1: httpsPrivateKey has fewer than 8"},
		// Spec 9.8 CHK-21: "The redact key has one line for each line of an
		// httpsPrivateKey, so CHK-21 checks each of these lines." The last
		// base64 line of a PEM key can be short (here line 3, "AbC=").
		{"client TLS key line", files(long, long, long, long, pemKey("AbCdEfGh")), files(long, long, long, long, pemKey("AbC=")),
			"tenants[0].hostRulesFile", "host rule 1: line 3 of httpsPrivateKey has fewer than 8"},
		{"client TLS key line, CRLF", files(long, long, long, long, crlf(pemKey("AbCdEfGh"))), files(long, long, long, long, crlf(pemKey("AbC="))),
			"tenants[0].hostRulesFile", "host rule 1: line 3 of httpsPrivateKey has fewer than 8"},
		{"rule client TLS key line", ruleKey(files(long, long, long, long), pemKey("AbCdEfGh")), ruleKey(files(long, long, long, long), pemKey("AbC=")),
			"repositoryRules[0].hostRulesFiles", "host rule 0: line 3 of httpsPrivateKey has fewer than 8"},
		// Spec 5.3.4: the redact key has one line for each line of every
		// value, and the wrapper skips a line shorter than 8, so CHK-21
		// checks each line of a token, password and renovateSecretsFile
		// value too (Spec 9.8 CHK-21).
		{"secrets line", files(long, `abcdefghij\nabcdefghijkl`, long, long), files(long, `short\nabcdefghijkl`, long, long),
			"tenants[0].renovateSecretsFile", `line 1 of the value of "NPM_TOKEN" has fewer than 8`},
		{"secrets line, CRLF", files(long, `abcdefghij\r\nabcdefghijkl\r\n`, long, long), files(long, `abcdefghij\r\nAw==\r\n`, long, long),
			"tenants[0].renovateSecretsFile", `line 2 of the value of "NPM_TOKEN" has fewer than 8`},
		{"password line", nil, files(`abcdefghij\nxyz`, long, long, long), "tenants[0].hostRulesFile", "host rule 0: line 2 of password has fewer than 8"},
		{"rule token line", nil, files(long, long, long, `tok\nabcdefghij`), "repositoryRules[0].hostRulesFiles", "host rule 0: line 1 of token has fewer than 8"},
	})
	if _, problems := files(long, `q1w2\nabcdefghijkl`, long, long).load(); slices.ContainsFunc(problems, func(p Problem) bool { return strings.Contains(p.Message, "q1w2") }) {
		t.Errorf("a problem holds a line of a secret: %v", problems)
	}
	if _, problems := files(long, long, long, long, pemKey("AbC=")).load(); slices.ContainsFunc(problems, func(p Problem) bool { return strings.Contains(p.Message, "AbC=") }) {
		t.Errorf("a problem holds a line of the key: %v", problems)
	}
	cfg := files(long, long, long, long).mustLoad(t)
	ts := cfg.Secrets.Tenants["t"]
	if ts == nil || len(ts.HostRules) != 2 || ts.HostRules[1].HTTPSPrivateKey != long || ts.Secrets["NPM_TOKEN"] != long || ts.JobEnv[0].Name != "PIP_INDEX_URL" || len(cfg.Secrets.RuleHostRules[0]) != 1 {
		t.Errorf("tenant secrets not loaded: %+v", ts)
	}
	// The messages never hold a value.
	_, problems := files("1234567", "short", "x", "tok", "k-short").load()
	for _, p := range problems {
		for _, v := range []string{"1234567", "short\"", "=x", "k-short"} {
			if strings.Contains(p.Message, v) {
				t.Errorf("problem holds a secret value: %v", p)
			}
		}
	}
}

// pemKey returns a PEM private key in the JSON string form (\n escapes)
// whose last base64 line is last; the other lines have 8 characters or more.
func pemKey(last string) string {
	return `-----BEGIN PRIVATE KEY-----\n` + strings.Repeat("MIIEvQIBADANBgkq", 4) + `\n` + last + `\n-----END PRIVATE KEY-----\n`
}

// crlf returns a pemKey text with CRLF line ends.
func crlf(key string) string { return strings.ReplaceAll(key, `\n`, `\r\n`) }

// ruleKey sets a repository-rule host-rule file that holds one host rule
// with the httpsPrivateKey key.
func ruleKey(f *fixture, key string) *fixture {
	f.files["/run/r/host-rules.json"] = `[{"matchHost": "x.io", "httpsCertificate": "c", "httpsPrivateKey": "` + key + `"}]`
	return f
}

// TestChecksTable: the list has CHK-01 to CHK-26 in order (Spec 9.8; CHK-22
// to CHK-25: M2 plan Section 2.4; CHK-26: M3 Q-76, Q-78).
func TestChecksTable(t *testing.T) {
	if len(Checks) != 26 {
		t.Fatalf("%d checks", len(Checks))
	}
	for i, c := range Checks {
		if want := "CHK-" + twoDigits(i+1); c.ID != want {
			t.Errorf("Checks[%d] = %s, want %s", i, c.ID, want)
		}
	}
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// TestExampleFiles: the full examples of Spec 9.7 and Spec 12.10 load
// without problems, in the check mode and in each role.
func TestExampleFiles(t *testing.T) {
	for _, name := range []string{"testdata/example-9.7.yaml", "testdata/coderpunch-12.10.yaml"} {
		t.Run(name, func(t *testing.T) {
			if problems := CheckFile(name); hasError(problems) {
				t.Fatalf("check mode: %v", Err(problems))
			}
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range Roles {
				f := newFixture(role, string(data))
				f.files["/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"] = `[{"matchHost": "ghcr.io", "username": "owner", "password": "ghp_readonly_token"}]`
				f.files["/etc/plumbline/secrets/ui/session-key"] = hexKey
				f.files["/etc/plumbline/secrets/ui/encryption-key"] = hexKey
				f.files["/etc/plumbline/secrets/api/server-secret"] = secret40
				cfg := f.mustLoad(t)
				if cfg.SchemaVersion != 1 || cfg.Tenants[0].ID != "coderpunch" {
					t.Errorf("%s: file not read", role)
				}
			}
		})
	}
}

// TestCoderpunchValues checks values of Spec 12.10 after the load, with the
// parsed declared objects of Spec 9.6.
func TestCoderpunchValues(t *testing.T) {
	data, err := os.ReadFile("testdata/coderpunch-12.10.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(RoleController, string(data))
	f.files["/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"] = `[{"matchHost": "ghcr.io", "username": "owner", "password": "ghp_readonly_token"}]`
	cfg := f.mustLoad(t)
	d := cfg.Declared()
	if len(d.Queues) != 3 || d.Queues[2].Name != "dryrun-nodepot" || !d.Queues[0].Locked || d.Queues[1].Description != "Dry runs before a cut-over" {
		t.Errorf("queues = %+v", d.Queues)
	}
	if len(d.Assignments) != 1 || d.Assignments[0] != (DeclaredAssignment{Kind: AssignmentRepo, Target: "coderpunch/warren", Queue: "canary"}) {
		t.Errorf("assignments = %+v", d.Assignments)
	}
	nodepot := cfg.Pools[3]
	if nodepot.Name != "measure-nodepot" || nodepot.Depot.KV != "off" || nodepot.Depot.HTTP || nodepot.DryRun != "full" {
		t.Errorf("measure-nodepot = %+v", nodepot)
	}
	if cfg.Pools[1].JobTimeoutMinutes != 50 || cfg.Pools[1].MaxConcurrentJobs != 1 || cfg.Pools[1].Class != "m" {
		t.Errorf("canary = %+v", cfg.Pools[1])
	}
	if !cfg.Pools[0].PoolServes("main") || cfg.Pools[0].PoolServes("canary") {
		t.Error("default pool must serve main only")
	}
	if cfg.Schedulers.Cold != "5 * * * *" || !cfg.Schedulers.Remediate.Enabled || cfg.RBAC.OIDCGroups["k8s-admins"] != "admin" {
		t.Error("values of Spec 12.10 not read")
	}
	if cfg.UI.Gateway.IssuerURL != "https://auth.app.h3x.cat/realms/h3xinfra" || cfg.Platform.WebURL != "https://github.com/" {
		t.Error("ui.gateway or platform.webUrl")
	}
	if got := cfg.Secrets.Tenants["coderpunch"]; got == nil {
		t.Error("tenant secrets missing")
	}
	if cfg.TenantForOrg("CoderPunch") == nil || cfg.TenantForOrg("other") != nil {
		t.Error("TenantForOrg")
	}
}

// TestEffectiveDepot: the global switches turn a depot part off for all
// pools (Spec 9.2; the M1 file of Spec 12.10).
func TestEffectiveDepot(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML+poolYAML("")+"depot: {kv: {enabled: false}, http: {enabled: false}, state: {enabled: false}}\n").mustLoad(t)
	d := cfg.EffectiveDepot(cfg.Pools[0])
	if d.KV != "off" || d.HTTP || d.State || d.MergeConfidence {
		t.Errorf("EffectiveDepot = %+v", d)
	}
}

// TestST17TLSOffInLayers is UT-01 and ST-17 (Spec 11.8.3, EE-235): when
// customEnvVariables or another configuration layer sets
// NODE_TLS_REJECT_UNAUTHORIZED or GIT_SSL_NO_VERIFY, the role does not
// start: the pool layer (where customEnvVariables and processEnv are
// allowed), a tenant layer (env), a rule layer and a force object.
func TestST17TLSOffInLayers(t *testing.T) {
	for _, name := range TLSOffEnvNames {
		t.Run(name, func(t *testing.T) {
			pool := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {customEnvVariables: {"+name+": \"0\"}}\n"))
			pool.wantOneProblem(t, "pools[0].renovateConfig.customEnvVariables."+name, "EE-235")
			poolEnv := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {env: {"+name+": \"0\"}}\n"))
			poolEnv.wantOneProblem(t, "pools[0].renovateConfig.env."+name, "EE-235")
			tenant := newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: {env: {"+name+": \"0\"}}}]\n")
			tenant.wantOneProblem(t, "tenants[0].renovateConfig.env."+name, "Spec 11.8.3")
			rule := newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [a/b], renovateConfig: {env: {"+name+": \"0\"}}}]\n")
			rule.wantOneProblem(t, "repositoryRules[0].renovateConfig.env."+name, "EE-235")
			force := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {force: {customEnvVariables: {"+name+": \"0\"}}}\n"))
			force.wantOneProblem(t, "pools[0].renovateConfig.force.customEnvVariables."+name, "EE-235")
			// processEnv sets the environment of the CLI process itself.
			procEnv := newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {processEnv: {"+name+": \"0\"}}\n"))
			procEnv.wantOneProblem(t, "pools[0].renovateConfig.processEnv."+name, "EE-235")
		})
	}
	// Other names in the pool layer still pass.
	newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: {customEnvVariables: {NODE_OPTIONS: \"--x\"}}\n")).mustLoad(t)
}

// TestClientHTTPSKeyFromEnv is UT-01 for Spec 11.3.2 rule 1 ("No Pod spec
// has a secret in env"): the key of PLUMBLINE_CLIENT_HTTPS_CONFIG must be a
// file:// value, as for the server form (Spec 11.8.2). The file form
// (server.clientHttpsConfigFile) may hold the key inline. The error never
// holds the value.
func TestClientHTTPSKeyFromEnv(t *testing.T) {
	const keyData = "c2VjcmV0LWtleS1ieXRlcw=="
	for name, value := range map[string]string{
		"inline PEM": `{"cert": "file:///tls/c.crt", "key": "-----BEGIN EC PRIVATE KEY-----\nAAAA\n-----END EC PRIVATE KEY-----"}`,
		"base64":     `{"cert": "file:///tls/c.crt", "key": "base64://` + keyData + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(RoleController, minimalYAML)
			f.env["PLUMBLINE_CLIENT_HTTPS_CONFIG"] = value
			f.wantOneProblem(t, "PLUMBLINE_CLIENT_HTTPS_CONFIG", "key must be a file:// value in PLUMBLINE_CLIENT_HTTPS_CONFIG")
			_, problems := f.load()
			for _, p := range problems {
				if strings.Contains(p.Message, keyData) || strings.Contains(p.Message, "AAAA") {
					t.Errorf("the problem holds the key value: %s", p.Message)
				}
			}
		})
	}
	f := newFixture(RoleController, minimalYAML)
	f.env["PLUMBLINE_CLIENT_HTTPS_CONFIG"] = `{"cert": "file:///tls/c.crt", "key": "file:///tls/c.key"}`
	if cfg := f.mustLoad(t); cfg.Process.ClientHTTPS == nil || cfg.Process.ClientHTTPS.Key != "file:///tls/c.key" {
		t.Error("the file:// key in env was not accepted")
	}
	file := with(newFixture(RoleController, minimalYAML+"server: {clientHttpsConfigFile: /run/c.json}\n"), func(f *fixture) {
		f.files["/run/c.json"] = `{"cert": "file:///tls/c.crt", "key": "base64://` + keyData + `"}`
	})
	if cfg := file.mustLoad(t); cfg.Process.ClientHTTPS == nil {
		t.Error("the file form with an inline key was refused")
	}
}

// TestChecksWarnings is UT-01 (Spec 13.2.5): each warning of Section 9.8
// gives a warning and no stop: rateLimits.github.holdEnabled: true with
// monitoringEnabled: false, and a pool queue that is not main, all or a
// declared queue. The five pre-M5 warnings are gone (TestNoPreM5Warnings). main, all and a declared queue give no warning.
func TestChecksWarnings(t *testing.T) {
	one := func(t *testing.T, f *fixture, path, text string) {
		t.Helper()
		cfg, problems := f.load()
		if cfg == nil || Err(problems) != nil {
			t.Fatalf("a warning stopped the load: %v", problems)
		}
		w := Warnings(problems)
		if len(w) != 1 || w[0].Path != path || !w[0].Warning || !strings.Contains(w[0].Message, text) {
			t.Errorf("warnings = %v, want one at %s with %q", w, path, text)
		}
	}
	// Spec 9.8 and Spec 6.7 "Switches": monitoringEnabled: false turns off
	// only the snapshots and the low hold; the secondary hold stays. The
	// warning must not say that the whole hold has no data, or an operator
	// turns off the secondary hold too (review finding m2r5-spec-M2R5-SPEC-05).
	t.Run("hold without monitoring", func(t *testing.T) {
		f := newFixture(RoleController, minimalYAML+"rateLimits: {github: {holdEnabled: true, monitoringEnabled: false}}\n")
		one(t, f, "rateLimits.github.holdEnabled", "monitoringEnabled: false")
		_, problems := f.load()
		msg := Warnings(problems)[0].Message
		for _, want := range []string{"the low hold has no data", "the secondary hold stays"} {
			if !strings.Contains(msg, want) {
				t.Errorf("warning %q does not contain %q (Spec 9.8, Spec 6.7)", msg, want)
			}
		}
		if strings.Contains(msg, "the hold has no data") {
			t.Errorf("warning %q says the whole hold has no data, but the secondary hold stays (Spec 6.7)", msg)
		}
	})
	t.Run("undeclared pool queue", func(t *testing.T) {
		one(t, newFixture(RoleController, minimalYAML+poolYAML("    queues: [later]\n")),
			"pools[0].queues[0]", "not main, all or a declared queue")
	})
	for name, yaml := range map[string]string{
		"main":     poolYAML("    queues: [main]\n"),
		"all":      poolYAML("    queues: [all]\n"),
		"declared": poolYAML("    queues: [canary]\n") + "queues: [{name: canary}]\n",
	} {
		t.Run("no warning "+name, func(t *testing.T) {
			cfg, problems := newFixture(RoleController, minimalYAML+yaml).load()
			if cfg == nil || len(problems) != 0 {
				t.Errorf("problems = %v", problems)
			}
		})
	}
}

// TestCHK09CredentialOptions: Spec 11.3.2 rule 3 ("No secret is in a
// ConfigMap, in the YAML configuration file or in Helm values"). The
// credential options gitPrivateKey and gitPrivateKeyPassphrase are refused in
// every layer, and httpsPrivateKey is refused in a host rule of a layer
// (Spec 5.11.1 and CHK-21 take it only from the tenant files), at the top
// level and in force.
func TestCHK09CredentialOptions(t *testing.T) {
	pool := func(rc string) *fixture {
		return newFixture(RoleController, minimalYAML+poolYAML("    renovateConfig: "+rc+"\n"))
	}
	tenant := func(rc string) *fixture {
		return newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], renovateConfig: "+rc+"}]\n")
	}
	rule := `[{matchHost: registry.example, httpsPrivateKey: "-----BEGIN PRIVATE KEY-----x"}]`
	var cases []chkCase
	for _, k := range []string{"gitPrivateKey", "gitPrivateKeyPassphrase"} {
		cases = append(cases,
			chkCase{k + " pool", nil, pool("{" + k + ": secret-value}"), "pools[0].renovateConfig." + k, "refused in every layer"},
			chkCase{k + " pool force", nil, pool("{force: {" + k + ": secret-value}}"), "pools[0].renovateConfig.force." + k, "refused in every layer"},
			chkCase{k + " tenant", nil, tenant("{" + k + ": secret-value}"), "tenants[0].renovateConfig." + k, "refused in every layer"},
		)
	}
	cases = append(cases,
		chkCase{"httpsPrivateKey pool", pool("{hostRules: [{matchHost: registry.example, enableHttp2: true}]}"), pool("{hostRules: " + rule + "}"),
			"pools[0].renovateConfig.hostRules[0].httpsPrivateKey", "credentials come from the tenant files"},
		chkCase{"httpsPrivateKey tenant force", nil, tenant("{force: {hostRules: " + rule + "}}"),
			"tenants[0].renovateConfig.force.hostRules[0].httpsPrivateKey", "credentials come from the tenant files"},
	)
	runChk(t, "CHK-09", cases)
}

// TestST17ConvertedNamesOfPinnedCLI is the CI check of Spec 9.2 ("The CI
// test of Section 9.5 checks the list at each CLI update"): the refused list
// is exactly the RENOVATE_X_* names that the env parser of the pinned CLI
// converts (cli-names-extract.json, which tools/renovate-schema reads from
// env.js of the pinned image and CI generates again) plus
// RENOVATE_X_EXEC_GPID_HANDLE of the job image. A converted name of a new
// pin that the list does not classify fails here.
func TestST17ConvertedNamesOfPinnedCLI(t *testing.T) {
	n, err := loadCLINames()
	if err != nil {
		t.Fatal(err)
	}
	if n.Version != RenovateSchemaVersion() {
		t.Errorf("cli-names-extract.json is of the CLI %q, the schema extract of %q: run go run ./tools/renovate-schema", n.Version, RenovateSchemaVersion())
	}
	got := slices.DeleteFunc(slices.Clone(refusedRenovateXNames), func(s string) bool { return s == "RENOVATE_X_EXEC_GPID_HANDLE" })
	slices.Sort(got)
	want := slices.Sorted(slices.Values(n.ConvertedEnvNames))
	for _, name := range want {
		if !slices.Contains(got, name) {
			t.Errorf("the pinned CLI %s converts %s to an option, but Plumbline does not refuse it (Spec 9.2)", n.Version, name)
		}
	}
	for _, name := range got {
		if !slices.Contains(want, name) {
			t.Errorf("%s is refused as a converted name, but the pinned CLI %s does not convert it (Spec 9.2)", name, n.Version)
		}
	}
}

// TestST17ConvertedNames is ST-17 (Spec 13.2.12, Spec 9.2): a pool env or a
// tenant jobEnvFile with each converted RENOVATE_X_* name of Section 9.2
// stops the start, and the refused list is exactly the 9 names of Section
// 9.2 plus RENOVATE_X_EXEC_GPID_HANDLE. A client setting with
// rejectUnauthorized: false in server.clientHttpsConfigFile stops the start
// too (EE-235).
func TestST17ConvertedNames(t *testing.T) {
	// Spec 9.2, the list of the names that the pinned CLI converts.
	converted := []string{
		"RENOVATE_X_AUTODISCOVER_REPO_SORT", "RENOVATE_X_AUTODISCOVER_REPO_ORDER", "RENOVATE_X_DOCKER_MAX_PAGES",
		"RENOVATE_X_DELETE_CONFIG_FILE", "RENOVATE_X_S3_ENDPOINT", "RENOVATE_X_S3_PATH_STYLE",
		"RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL", "RENOVATE_X_MERGE_CONFIDENCE_SUPPORTED_DATASOURCES",
		"RENOVATE_X_REPO_CACHE_FORCE_LOCAL",
	}
	want := append(slices.Clone(converted), "RENOVATE_X_EXEC_GPID_HANDLE")
	got := slices.Clone(refusedRenovateXNames)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("refusedRenovateXNames = %v, want %v (Spec 9.2)", got, want)
	}
	for _, name := range want {
		t.Run(name, func(t *testing.T) {
			newFixture(RoleController, minimalYAML+poolYAML("    env: {"+name+": \"1\"}\n")).
				wantOneProblem(t, "pools[0].env."+name, "refused")
			with(newFixture(RoleController, minimalYAML+"tenants: [{id: t, orgs: [o], jobEnvFile: /run/t/env}]\n"), func(f *fixture) {
				f.files["/run/t/env"] = name + "=12345678\n"
			}).wantOneProblem(t, "tenants[0].jobEnvFile", "refused")
		})
	}
	for _, role := range []Role{RoleAPI, RoleController} {
		with(newFixture(role, minimalYAML+"server: {clientHttpsConfigFile: /run/c.json}\n"), func(f *fixture) {
			f.files["/run/c.json"] = `{"rejectUnauthorized": false}`
		}).wantOneProblem(t, "server.clientHttpsConfigFile", "EE-235")
	}
}
