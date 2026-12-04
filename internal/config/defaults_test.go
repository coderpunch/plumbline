package config

import (
	"reflect"
	"strings"
	"testing"
)

// spec92Defaults is the default column of each table of Spec 9.2, in the
// fmt.Sprint form of the Go value. Spec 9.9: the defaults must equal 9.2.
var spec92Defaults = map[string]string{
	"timeZone":                                     "UTC",
	"platform.type":                                "github",
	"platform.endpoint":                            "https://api.github.com/",
	"platform.webUrl":                              "https://github.com/", // derived with DeriveGitHost
	"platform.jobCredential":                       "project-token",
	"github.appId":                                 "12345", // required (CHK-02); minimalYAML sets it
	"github.appKeyFile":                            "/etc/plumbline/secrets/github-app/private-key.pem",
	"github.botUserId":                             "0",
	"github.rebasePaginationLinks":                 "false",
	"github.githubComTokenFile":                    "",
	"gitlab.patFile":                               "",
	"bitbucket.user":                               "",
	"bitbucket.patFile":                            "",
	"server.httpPort":                              "8080",
	"server.httpsPort":                             "8443",
	"server.httpDisabled":                          "false",
	"server.httpsConfigFile":                       "",
	"server.clientHttpsConfigFile":                 "",
	"server.internalCaFile":                        "/etc/plumbline/ca/ca.crt",
	"server.metricsPort":                           "9090",
	"server.jobApiPort":                            "8444",
	"server.jobApiCertFile":                        "/etc/plumbline/tls/job-api/tls.crt",
	"server.jobApiKeyFile":                         "/etc/plumbline/tls/job-api/tls.key",
	"server.jobApiUrl":                             "https://plumbline-api.plumbline.svc:8444",
	"server.requestLogger":                         "false",
	"server.leaderLease.ttl":                       "15s",
	"server.leaderLease.renewEvery":                "5s",
	"server.shutdownGrace":                         "20s",
	"database.maxConnections":                      "8", // controller (the test loads as controller)
	"database.iamAuth":                             "false",
	"sync.cron":                                    "0 0,4,8,12,16,20 * * *",
	"sync.onStartup":                               "true",
	"sync.enqueueOnStartup":                        "discovered",
	"sync.mode":                                    "bulk",
	"sync.batchSize":                               "1",
	"sync.autodiscoverFilter":                      "[]",
	"sync.forkProcessing":                          "",
	"sync.redeliverFailed":                         "true",
	"schedulers.hot":                               "0 * * * *",
	"schedulers.cold":                              "10 0 * * *",
	"schedulers.capped":                            "20 0 * * 0",
	"schedulers.all":                               "30 0 1 * *",
	"schedulers.spread":                            "10m0s",
	"schedulers.alwaysMinInterval":                 "5m0s",
	"schedulers.libyearsRepair":                    "20 * * * *",
	"schedulers.remediate.enabled":                 "false",
	"schedulers.remediate.minSeverity":             "HIGH",
	"schedulers.remediate.cron":                    "15 * * * *",
	"schedulers.remediate.spread":                  "10m0s",
	"schedulers.remediate.preset":                  "map[force:map[osvVulnerabilityAlerts:true]]", // Spec 4.11.4
	"schedulers.remediate.orgs":                    "map[]",
	"webhook.secretFile":                           "/etc/plumbline/secrets/webhook/secret",
	"webhook.skipSignatureVerification":            "false",
	"webhook.baseBranches":                         "[]",
	"webhook.branchPrefixes":                       "[]",
	"webhook.pushTrigger":                          "package-files",
	"webhook.pushExtraPatterns":                    "[]",
	"webhook.checkTrigger":                         "renovate-branches",
	"webhook.disabledReposHandling":                "minimal",
	"webhook.debounce":                             "10s",
	"webhook.url":                                  "",
	"webhook.adminTokenFile":                       "",
	"tenants":                                      "[]",
	"pools":                                        "[]",
	"queues":                                       "[]",
	"assignments.orgs":                             "map[]",
	"assignments.repos":                            "map[]",
	"repositoryRules":                              "[]",
	"depot.kv.enabled":                             "true",
	"depot.kv.address":                             "depot-kv.plumbline.svc:6379",
	"depot.kv.adminUser":                           "plumbline-admin",
	"depot.kv.adminPasswordFile":                   "/etc/plumbline/secrets/depot-kv/admin-password",
	"depot.kv.jobCommands":                         "[get set del ping client|setinfo]", // Spec 6.3
	"depot.kv.infoInterval":                        "30s",
	"depot.kv.downTenantCapFactor":                 "0.5",
	"depot.kv.coldStart.enabled":                   "true",
	"depot.kv.coldStart.maxWait":                   "15m0s",
	"depot.http.enabled":                           "true",
	"depot.http.url":                               "https://depot-http.plumbline.svc:8443",
	"depot.http.adminUrl":                          "https://depot-http.plumbline.svc:8445",
	"depot.http.replicaService":                    "depot-http-headless",
	"depot.http.replicas":                          "2",
	"depot.http.adminTokenFile":                    "/etc/plumbline/secrets/depot-http/admin-token",
	"depot.http.mirrorPort":                        "8443",
	"depot.http.adminPort":                         "8445",
	"depot.http.tlsCertFile":                       "/etc/plumbline/tls/depot-http/tls.crt",
	"depot.http.tlsKeyFile":                        "/etc/plumbline/tls/depot-http/tls.key",
	"depot.http.cacheDir":                          "/var/cache/depot-http",
	"depot.http.cacheMaxBytes":                     "16Gi",
	"depot.http.maxObjectBytes":                    "1Gi",
	"depot.http.maxQueueWait":                      "30s",
	"depot.http.redirectMaxHops":                   "5",
	"depot.http.upstreamConnectTimeout":            "10s",
	"depot.http.upstreamHeaderTimeout":             "30s",
	"depot.http.upstreamIdleTimeout":               "1m0s",
	"depot.http.defaultBudget.concurrency":         "16",
	"depot.http.hosts[0].host":                     "github.com",
	"depot.http.hosts[1].host":                     "containerbase.github.io",
	"depot.http.hosts[2].host":                     "nodejs.org",
	"depot.http.hosts[3].host":                     "osv-vulnerabilities.storage.googleapis.com",
	"depot.http.forwardProxy.enabled":              "false",
	"depot.state.enabled":                          "true",
	"depot.state.maxBytes":                         "32Mi",
	"depot.state.restoreTimeout":                   "30s",
	"depot.state.uploadAttempts":                   "3",
	"depot.mergeConfidence.enabled":                "false",
	"depot.mergeConfidence.upstream":               "https://developer.mend.io/",
	"depot.mergeConfidence.keyFile":                "/etc/plumbline/mc/key",
	"depot.mergeConfidence.placeholderToken":       "plumbline-mc-placeholder",
	"depot.mergeConfidence.datasources":            "[go maven npm nuget packagist pypi rubygems]",
	"depot.mergeConfidence.upstreamTimeout":        "30s",
	"depot.mergeConfidence.maxQueueWait":           "30s",
	"depot.mergeConfidence.budget.concurrency":     "4",
	"depot.mergeConfidence.responseCacheTTL":       "0s",
	"rateLimits.github.monitoringEnabled":          "true",
	"rateLimits.github.holdEnabled":                "true",
	"rateLimits.github.lowPercent":                 "10",
	"rateLimits.github.staleAfter":                 "10m0s",
	"rateLimits.github.secondaryHold":              "5m0s",
	"rateLimits.github.measurePerJob":              "false",
	"rateLimits.github.contentCreation.perMinute":  "80",
	"rateLimits.github.contentCreation.perHour":    "500",
	"rateLimits.github.contentCreation.slowDownAt": "0.8",
	"rateLimits.hostBudgets":                       "[{api.github.com concurrentRequestLimit 50 installation} {rubygems.org maxRequestsPerSecond 8 egress} {https://crates.io/api/ maxRequestsPerSecond 1 egress}]",
	"limits.clusterMaxJobs":                        "6",
	"limits.perNodeMaxJobs":                        "2",
	"limits.tenantStartsPerMinute":                 "2",
	"limits.jobPriorities":                         "map[]",
	"limits.maxPending":                            "5m0s",
	"limits.jobTimeoutMinutes":                     "30",
	"limits.jobTerminationGrace":                   "30s",
	"limits.jobTokenGrace":                         "1m0s",
	"limits.ingestTimeout":                         "1m0s",
	"limits.defaultClass":                          "m",
	"limits.classes.m":                             "{500m 2 4Gi 8Gi 3Gi 2Gi 12Gi 2048}", // Spec 5.6.1
	"limits.classes.s":                             "{500m 1 3Gi 5Gi 2Gi 2Gi 8Gi 1536}",
	"limits.classes.l":                             "{500m 2 8Gi 18Gi 4Gi 2Gi 24Gi 4096}",
	"limits.uploads.logMaxBytes":                   "128Mi",
	"limits.uploads.reportMaxBytes":                "16Mi",
	"limits.diskUsage.warnThresholdPercent":        "70",
	"limits.diskUsage.filter":                      "[/dev/**]",
	"api.enabled":                                  "false",
	"api.enableSystem":                             "false",
	"api.enableJobs":                               "false",
	"api.enableReporting":                          "false",
	"api.betaPackagesEnabled":                      "false",
	"api.enablePrometheusMetrics":                  "false",
	"api.enableExtension":                          "false",
	"api.compatMode":                               "strict",
	"api.serverSecretFile":                         "/etc/plumbline/secrets/api/server-secret",
	"api.keys.defaultLifetime":                     "2160h0m0s",
	"api.keys.maxLifetime":                         "8760h0m0s",
	"api.graphql.maxDepth":                         "10",
	"api.graphql.maxCost":                          "10000",
	"rbac.enabled":                                 "false",
	"rbac.systemAllowedUsers":                      "[]",
	"rbac.bypassUsers":                             "[]",
	"rbac.githubTriageScope":                       "repo:read",
	"rbac.cacheTtl.rbac":                           "5m0s",
	"rbac.cacheTtl.rbacIdentity":                   "1h0m0s",
	"rbac.cacheMaxEntries":                         "10000",
	"rbac.oidcGroups":                              "map[]",
	"ui.signInModes":                               "[]",
	"ui.publicUrl":                                 "",
	"ui.sessionAge":                                "12h0m0s",
	"ui.sessionKeyFile":                            "/etc/plumbline/secrets/ui/session-key",
	"ui.encryptionKeyFile":                         "/etc/plumbline/secrets/ui/encryption-key",
	"ui.pageSize":                                  "20",
	"ui.enableRunJob":                              "true",
	"ui.enableAlternativeAvatars":                  "false",
	"ui.csp.formAction":                            "'self'",
	"ui.csp.connectSrc":                            "'self'",
	"ui.csp.imgSrc":                                "'self' data: https:",
	"ui.cliDocsUrlTemplate":                        "https://github.com/renovatebot/renovate/tree/{version}/docs/usage",
	"ui.oidc.issuerUrl":                            "",
	"ui.oidc.clientId":                             "",
	"ui.oidc.clientSecretFile":                     "/etc/plumbline/secrets/oidc/client-secret",
	"ui.oidc.scopes":                               "[openid email profile]",
	"ui.oidc.groupsClaim":                          "groups",
	"ui.gateway.idTokenHeader":                     "X-Oidc-Id-Token",
	"ui.gateway.issuerUrl":                         "",
	"ui.gateway.audience":                          "",
	"ui.gateway.groupsClaim":                       "groups",
	"ui.gateway.signingAlgorithms":                 "[RS256]",
	"ui.gateway.clockSkew":                         "1m0s",
	"ui.gateway.signOutPath":                       "/oauth2/sign_out",
	"ui.github.clientId":                           "",
	"ui.github.clientSecretFile":                   "/etc/plumbline/secrets/github-oauth/client-secret",
	"ui.github.redirectUri":                        "", // <ui.publicUrl>/oauth/github/callback; empty without publicUrl
	"events.sinks":                                 "[]",
	"events.rawStream":                             "true",
	"events.typed":                                 "true",
	"events.http.url":                              "",
	"events.http.hmacSecretFile":                   "/etc/plumbline/secrets/events/http-hmac",
	"events.http.batchMaxEvents":                   "100",
	"events.http.timeout":                          "10s",
	"events.kafka.producerGlobalConfig":            "map[]",
	"events.kafka.topic":                           "plumbline-events",
	"events.kafka.topicConfig":                     "map[]",
	"events.kafka.partitionKeyCandidates":          "[]",
	"logStore.type":                                "postgres",
	"logStore.s3.url":                              "",
	"logStore.s3.forcePathStyle":                   "false",
	"logStore.s3.region":                           "",
	"logStore.s3.endpoint":                         "",
	"logStore.s3.accessKeyIdFile":                  "/etc/plumbline/secrets/s3/access-key-id",
	"logStore.s3.secretAccessKeyFile":              "/etc/plumbline/secrets/s3/secret-access-key",
	"logStore.filesystem.dir":                      "/var/lib/plumbline/logs",
	"logStore.sharedVolume":                        "false",
	"retention.jobLogDays":                         "30",
	"retention.logCleanupCron":                     "0 0 * * *",
	"retention.historyDays":                        "120",
	"retention.historyCleanupCron":                 "0 0 * * *",
	"retention.webhookInboxDays":                   "7",
	"retention.eventOutboxDays":                    "7",
	"retention.auditDays":                          "365",
	"retention.liveLogChunkDays":                   "2",
	"retention.removedRepoCacheDays":               "30",
}

// TestDefaultsEqualSpec92 checks each default of Spec 9.2 (Spec 9.9: the
// defaults must equal 9.2).
func TestDefaultsEqualSpec92(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML).mustLoad(t)
	for path, want := range spec92Defaults {
		if got := valueAt(t, cfg, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

// TestDefaultsCoverEveryKey makes sure that spec92Defaults names each
// scalar key of the schema, so a new key needs a default row.
func TestDefaultsCoverEveryKey(t *testing.T) {
	var walk func(rt reflect.Type, path string)
	walk = func(rt reflect.Type, path string) {
		for i := range rt.NumField() {
			f := rt.Field(i)
			key := yamlKey(f)
			if !f.IsExported() || key == "" || key == "-" {
				continue
			}
			p := joinPath(path, key)
			if _, ok := spec92Defaults[p]; ok {
				continue
			}
			if f.Type.Kind() == reflect.Struct && f.Type != durationType {
				walk(f.Type, p)
				continue
			}
			if p == "schemaVersion" || p == "depot.http.hosts" || p == "limits.classes" || strings.HasPrefix(p, "depot.http.defaultBudget") || strings.HasPrefix(p, "depot.mergeConfidence.budget") {
				continue // required, or checked by element rows
			}
			t.Errorf("no default row for %s", p)
		}
	}
	walk(reflect.TypeOf(Config{}), "")
}

// TestProductDefaultsU45 checks the U-45 table and the difference table of
// Spec 9.9.
func TestProductDefaultsU45(t *testing.T) {
	d := Defaults()
	cases := []struct {
		name string
		got  any
		want any
	}{
		{"server.httpDisabled", d.Server.HTTPDisabled, false},
		{"rbac.enabled", d.RBAC.Enabled, false},
		{"ui.enableAlternativeAvatars", d.UI.EnableAlternativeAvatars, false},
		{"github.rebasePaginationLinks", d.GitHub.RebasePaginationLinks, false},
		{"rateLimits.github.monitoringEnabled", d.RateLimits.GitHub.MonitoringEnabled, true},
		{"limits.jobTimeoutMinutes", d.Limits.JobTimeoutMinutes, 30},
		{"ui.sessionAge", d.UI.SessionAge.String(), "12h0m0s"},
		{"rbac.cacheTtl.rbacIdentity", d.RBAC.CacheTTL.RBACIdentity.String(), "1h0m0s"},
		{"events.kafka.topic", d.Events.Kafka.Topic, "plumbline-events"},
		{"logStore.filesystem.dir", string(d.LogStore.Filesystem.Dir), "/var/lib/plumbline/logs"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// TestRoleMaxConnections checks the role defaults of database.maxConnections
// (Spec 9.2: controller 8, api 16, webhook 4).
func TestRoleMaxConnections(t *testing.T) {
	for role, want := range map[Role]int{RoleController: 8, RoleAPI: 16, RoleWebhook: 4} {
		cfg := newFixture(role, minimalYAML).mustLoad(t)
		if cfg.Database.MaxConnections != want {
			t.Errorf("%s: maxConnections = %d, want %d", role, cfg.Database.MaxConnections, want)
		}
	}
	f := newFixture(RoleAPI, minimalYAML+"database:\n  maxConnections: 3\n")
	if got := f.mustLoad(t).Database.MaxConnections; got != 3 {
		t.Errorf("explicit maxConnections = %d, want 3", got)
	}
}

// TestPoolDefaults checks the element defaults of pools (Spec 9.2), with
// the defaults that come from limits.
func TestPoolDefaults(t *testing.T) {
	yaml := minimalYAML + `limits:
  defaultClass: l
  clusterMaxJobs: 4
  jobTimeoutMinutes: 40
pools:
  - name: default
    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:` + strings.Repeat("a", 64) + `
`
	cfg := newFixture(RoleController, yaml).mustLoad(t)
	want := map[string]string{
		"pools[0].queues":                "[main]",
		"pools[0].class":                 "l",
		"pools[0].imageVariant":          "slim",
		"pools[0].maxConcurrentJobs":     "4",
		"pools[0].packageIndex":          "true",
		"pools[0].jobTimeoutMinutes":     "40",
		"pools[0].env":                   "map[]",
		"pools[0].depot.kv":              "rw",
		"pools[0].depot.http":            "true",
		"pools[0].depot.state":           "true",
		"pools[0].depot.mergeConfidence": "false",
		"pools[0].egress":                "public443",
		"pools[0].dryRun":                "",
	}
	for p, w := range want {
		if got := valueAt(t, cfg, p); got != w {
			t.Errorf("%s = %q, want %q", p, got, w)
		}
	}
	if cfg.Pools[0].OutboundProxy != nil {
		t.Errorf("outboundProxy must be not set")
	}
}

// TestElementDefaults checks the defaults of tenants, queues and
// repositoryRules (Spec 9.2).
func TestElementDefaults(t *testing.T) {
	yaml := minimalYAML + `tenants:
  - id: coderpunch
    orgs: [coderpunch]
queues:
  - name: canary
repositoryRules:
  - match: ["coderpunch/warren"]
  - match: ["coderpunch/burrow"]
    priorityOffset: 0
`
	cfg := newFixture(RoleController, yaml).mustLoad(t)
	want := map[string]string{
		"tenants[0].trustTier":              "trusted",
		"tenants[0].maxConcurrentJobs":      "2",
		"tenants[0].mergeConfidence":        "false",
		"tenants[0].presetRepositories":     "[]",
		"queues[0].description":             "",
		"queues[0].locked":                  "true",
		"repositoryRules[0].precedence":     "0",
		"repositoryRules[1].priorityOffset": "0",
	}
	for p, w := range want {
		if got := valueAt(t, cfg, p); got != w && !(w == "[]" && got == "[]") {
			t.Errorf("%s = %q, want %q", p, got, w)
		}
	}
	r := cfg.RepositoryRules[0]
	// Spec 9.2: priorityOffset keeps its presence, so that an explicit 0
	// wins over the value of a weaker rule; without a rule that sets it, the
	// effective value is the default 0 (rules.Resolver).
	if r.Enabled != nil || r.JobTimeoutMinutes != nil || r.Schedule != nil || r.Class != "" || r.Trust != "" || r.PriorityOffset != nil {
		t.Errorf("rule fields must be not set: %+v", r)
	}
	if p := cfg.RepositoryRules[1].PriorityOffset; p == nil || *p != 0 {
		t.Errorf("an explicit priorityOffset: 0 must be set")
	}
	if cfg.Tenants[0].Remediate != nil {
		t.Errorf("tenants[0].remediate must be not set")
	}
}

// TestUIGitHubRedirectURIDerived: the default of ui.github.redirectUri is
// <ui.publicUrl>/oauth/github/callback (Spec 9.2).
func TestUIGitHubRedirectURIDerived(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML+"ui:\n  publicUrl: https://ui.example.com/\n").mustLoad(t)
	if got := cfg.UI.GitHub.RedirectURI; got != "https://ui.example.com/oauth/github/callback" {
		t.Errorf("redirectUri = %q", got)
	}
}
