package config

import "time"

// Defaults returns the built-in defaults of Spec 9.2. They are the EE
// defaults where EE has one; Spec 9.9 lists the known differences and the
// U-45 product defaults. The defaults that depend on the role or on another
// key (database.maxConnections, platform.webUrl, pools[].class,
// pools[].maxConcurrentJobs, pools[].jobTimeoutMinutes,
// ui.github.redirectUri) are applied by Load after the YAML file and the
// environment (Spec 9.2).
func Defaults() *Config {
	return &Config{
		Platform: Platform{
			Type:          "github",
			Endpoint:      "https://api.github.com/",
			JobCredential: "project-token",
		},
		GitHub: GitHub{
			AppKeyFile: "/etc/plumbline/secrets/github-app/private-key.pem",
		},
		TimeZone: "UTC",
		Server: Server{
			HTTPPort:       8080,
			HTTPSPort:      8443,
			InternalCAFile: "/etc/plumbline/ca/ca.crt",
			MetricsPort:    9090,
			JobAPIPort:     8444,
			JobAPICertFile: "/etc/plumbline/tls/job-api/tls.crt",
			JobAPIKeyFile:  "/etc/plumbline/tls/job-api/tls.key",
			JobAPIURL:      "https://plumbline-api.plumbline.svc:8444",
			LeaderLease:    LeaderLease{TTL: 15 * time.Second, RenewEvery: 5 * time.Second},
			ShutdownGrace:  20 * time.Second,
		},
		Sync: Sync{
			Cron:               "0 0,4,8,12,16,20 * * *",
			OnStartup:          true,
			EnqueueOnStartup:   "discovered",
			Mode:               "bulk",
			BatchSize:          1,
			AutodiscoverFilter: []string{},
			RedeliverFailed:    true,
		},
		Schedulers: Schedulers{
			Hot:               "0 * * * *",
			Cold:              "10 0 * * *",
			Capped:            "20 0 * * 0",
			All:               "30 0 1 * *",
			Spread:            10 * time.Minute,
			AlwaysMinInterval: 5 * time.Minute,
			LibyearsRepair:    "20 * * * *",
			Remediate: Remediate{
				MinSeverity: "HIGH",
				Cron:        "15 * * * *",
				Spread:      10 * time.Minute,
				Preset:      DefaultRemediatePreset(),
				Orgs:        map[string]RemediateOrg{},
			},
		},
		Webhook: Webhook{
			SecretFile:            "/etc/plumbline/secrets/webhook/secret",
			BaseBranches:          []string{},
			BranchPrefixes:        []string{},
			PushTrigger:           "package-files",
			PushExtraPatterns:     []string{},
			CheckTrigger:          "renovate-branches",
			DisabledReposHandling: "minimal",
			Debounce:              10 * time.Second,
		},
		Tenants:         []Tenant{},
		Pools:           []Pool{},
		Queues:          []Queue{},
		Assignments:     Assignments{Orgs: map[string]string{}, Repos: map[string]string{}},
		RepositoryRules: []RepositoryRule{},
		Depot: Depot{
			KV: DepotKV{
				Enabled:             true,
				Address:             "depot-kv.plumbline.svc:6379",
				AdminUser:           "plumbline-admin",
				AdminPasswordFile:   "/etc/plumbline/secrets/depot-kv/admin-password",
				JobCommands:         DefaultJobCommands(),
				InfoInterval:        30 * time.Second,
				DownTenantCapFactor: 0.5,
				ColdStart:           ColdStart{Enabled: true, MaxWait: 15 * time.Minute},
			},
			HTTP: DepotHTTP{
				Enabled:                true,
				URL:                    "https://depot-http.plumbline.svc:8443",
				AdminURL:               "https://depot-http.plumbline.svc:8445",
				ReplicaService:         "depot-http-headless",
				Replicas:               2,
				AdminTokenFile:         "/etc/plumbline/secrets/depot-http/admin-token",
				MirrorPort:             8443,
				AdminPort:              8445,
				TLSCertFile:            "/etc/plumbline/tls/depot-http/tls.crt",
				TLSKeyFile:             "/etc/plumbline/tls/depot-http/tls.key",
				CacheDir:               "/var/cache/depot-http",
				CacheMaxBytes:          "16Gi",
				MaxObjectBytes:         "1Gi",
				MaxQueueWait:           30 * time.Second,
				RedirectMaxHops:        5,
				UpstreamConnectTimeout: 10 * time.Second,
				UpstreamHeaderTimeout:  30 * time.Second,
				UpstreamIdleTimeout:    60 * time.Second,
				DefaultBudget:          Budget{Concurrency: 16},
				Hosts:                  DefaultDepotHosts(),
			},
			State: DepotState{
				Enabled:        true,
				MaxBytes:       "32Mi",
				RestoreTimeout: 30 * time.Second,
				UploadAttempts: 3,
			},
			MergeConfidence: DepotMergeConfidence{
				Upstream:         "https://developer.mend.io/",
				KeyFile:          "/etc/plumbline/mc/key",
				PlaceholderToken: "plumbline-mc-placeholder",
				Datasources:      []string{"go", "maven", "npm", "nuget", "packagist", "pypi", "rubygems"},
				UpstreamTimeout:  30 * time.Second,
				MaxQueueWait:     30 * time.Second,
				Budget:           Budget{Concurrency: 4},
			},
		},
		RateLimits: RateLimits{
			GitHub: GitHubRateLimits{
				MonitoringEnabled: true,
				HoldEnabled:       true,
				LowPercent:        10,
				StaleAfter:        10 * time.Minute,
				SecondaryHold:     5 * time.Minute,
				ContentCreation:   ContentCreation{PerMinute: 80, PerHour: 500, SlowDownAt: 0.8},
			},
			HostBudgets: DefaultHostBudgets(),
		},
		Limits: Limits{
			ClusterMaxJobs:        6,
			PerNodeMaxJobs:        2,
			TenantStartsPerMinute: 2,
			JobPriorities:         map[string]int{},
			MaxPending:            300 * time.Second,
			JobTimeoutMinutes:     30,
			JobTerminationGrace:   30 * time.Second,
			JobTokenGrace:         60 * time.Second,
			IngestTimeout:         60 * time.Second,
			DefaultClass:          "m",
			Classes:               DefaultClasses(),
			Uploads:               Uploads{LogMaxBytes: "128Mi", ReportMaxBytes: "16Mi"},
			DiskUsage:             DiskUsage{WarnThresholdPercent: 70, Filter: []string{"/dev/**"}},
		},
		API: API{
			CompatMode:       "strict",
			ServerSecretFile: "/etc/plumbline/secrets/api/server-secret",
			Keys:             APIKeys{DefaultLifetime: 2160 * time.Hour, MaxLifetime: 8760 * time.Hour},
			GraphQL:          APIGraphQL{MaxDepth: 10, MaxCost: 10000},
		},
		RBAC: RBAC{
			SystemAllowedUsers: []string{},
			BypassUsers:        []string{},
			GitHubTriageScope:  "repo:read",
			CacheTTL:           RBACCacheTTL{RBAC: 5 * time.Minute, RBACIdentity: time.Hour},
			CacheMaxEntries:    10000,
			OIDCGroups:         map[string]string{},
		},
		UI: UI{
			SignInModes:        []string{},
			SessionAge:         12 * time.Hour,
			SessionKeyFile:     "/etc/plumbline/secrets/ui/session-key",
			EncryptionKeyFile:  "/etc/plumbline/secrets/ui/encryption-key",
			PageSize:           20,
			EnableRunJob:       true,
			CSP:                UICSP{FormAction: "'self'", ConnectSrc: "'self'", ImgSrc: "'self' data: https:"},
			CLIDocsURLTemplate: "https://github.com/renovatebot/renovate/tree/{version}/docs/usage",
			OIDC: UIOIDC{
				ClientSecretFile: "/etc/plumbline/secrets/oidc/client-secret",
				Scopes:           []string{"openid", "email", "profile"},
				GroupsClaim:      "groups",
			},
			Gateway: UIGateway{
				IDTokenHeader:     "X-Oidc-Id-Token",
				GroupsClaim:       "groups",
				SigningAlgorithms: []string{"RS256"},
				ClockSkew:         60 * time.Second,
				SignOutPath:       "/oauth2/sign_out",
			},
			GitHub: UIGitHub{
				ClientSecretFile: "/etc/plumbline/secrets/github-oauth/client-secret",
			},
		},
		Events: Events{
			Sinks:     []string{},
			RawStream: true,
			Typed:     true,
			HTTP: EventsHTTP{
				HMACSecretFile: "/etc/plumbline/secrets/events/http-hmac",
				BatchMaxEvents: 100,
				Timeout:        10 * time.Second,
			},
			Kafka: EventsKafka{
				ProducerGlobalConfig:   map[string]string{},
				Topic:                  "plumbline-events",
				TopicConfig:            map[string]string{},
				PartitionKeyCandidates: []string{},
			},
		},
		LogStore: LogStore{
			Type: "postgres",
			S3: LogStoreS3{
				AccessKeyIDFile:     "/etc/plumbline/secrets/s3/access-key-id",
				SecretAccessKeyFile: "/etc/plumbline/secrets/s3/secret-access-key",
			},
			Filesystem: LogStoreFilesystem{Dir: "/var/lib/plumbline/logs"},
		},
		Retention: Retention{
			JobLogDays:           30,
			LogCleanupCron:       "0 0 * * *",
			HistoryDays:          120,
			HistoryCleanupCron:   "0 0 * * *",
			WebhookInboxDays:     7,
			EventOutboxDays:      7,
			AuditDays:            365,
			LiveLogChunkDays:     2,
			RemovedRepoCacheDays: 30,
		},
		Process: Process{
			ConfigFile:      DefaultConfigFile,
			DispatchEnabled: true,
			LogLevel:        "info",
			LogFormat:       "json",
		},
		set: map[string]bool{},
	}
}

// DefaultConfigFile is the default of PLUMBLINE_CONFIG_FILE (Spec 9.3).
const DefaultConfigFile = "/etc/plumbline/config.yaml"

// DefaultRemediatePreset is the default of schedulers.remediate.preset
// (Spec 4.11.4).
func DefaultRemediatePreset() RenovateConfig {
	return RenovateConfig{"force": map[string]any{"osvVulnerabilityAlerts": true}}
}

// DefaultJobCommands is the initial command list of the job ACL user of
// depot-kv (Spec 6.3). Test V1 gives the final list.
func DefaultJobCommands() []string {
	return []string{"get", "set", "del", "ping", "client|setinfo"}
}

// DefaultDepotHosts is the host list of the release (Spec 6.6).
func DefaultDepotHosts() []DepotHost {
	return []DepotHost{
		{
			Host:    "github.com",
			Replace: true,
			Rules: []DepotRule{
				{Path: "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip", Class: "osv"},
				{Path: "/*/*/releases/download/**", Class: "immutable"},
			},
			OtherPaths:      "pass",
			RedirectTargets: []string{"release-assets.githubusercontent.com", "objects.githubusercontent.com"},
			Budget:          &Budget{Concurrency: 8},
		},
		{
			Host:       "containerbase.github.io",
			Replace:    true,
			Rules:      []DepotRule{{Path: "/**", Class: "index"}},
			OtherPaths: "refuse",
		},
		{
			Host:    "nodejs.org",
			Replace: true,
			Rules: []DepotRule{
				{Path: "/dist/index.json", Class: "index"},
				{Path: "/dist/v*/**", Class: "immutable"},
			},
			OtherPaths: "pass",
		},
		{
			Host:       "osv-vulnerabilities.storage.googleapis.com",
			Replace:    false,
			Rules:      []DepotRule{{Path: "/*/all.zip", Class: "osv"}},
			OtherPaths: "refuse",
		},
	}
}

// DefaultHostBudgets is the initial budget list of Spec 6.7 and Spec 6.8.
func DefaultHostBudgets() []HostBudget {
	return []HostBudget{
		{MatchHost: "api.github.com", Option: "concurrentRequestLimit", Budget: 50, Scope: "installation"},
		{MatchHost: "rubygems.org", Option: "maxRequestsPerSecond", Budget: 8, Scope: "egress"},
		{MatchHost: "https://crates.io/api/", Option: "maxRequestsPerSecond", Budget: 1, Scope: "egress"},
	}
}

// DefaultClasses is the initial size class table of Spec 5.6.1. Spec 9.2
// does not copy the values, so Spec 5.6.1 is the source.
func DefaultClasses() map[string]SizeClass {
	return map[string]SizeClass{
		"s": {CPURequest: "500m", CPULimit: "1", Memory: "3Gi", Tmp: "5Gi", Containerbase: "2Gi",
			EphemeralRequest: "2Gi", EphemeralLimit: "8Gi", NodeMaxMemoryMiB: 1536},
		"m": {CPURequest: "500m", CPULimit: "2", Memory: "4Gi", Tmp: "8Gi", Containerbase: "3Gi",
			EphemeralRequest: "2Gi", EphemeralLimit: "12Gi", NodeMaxMemoryMiB: 2048},
		"l": {CPURequest: "500m", CPULimit: "2", Memory: "8Gi", Tmp: "18Gi", Containerbase: "4Gi",
			EphemeralRequest: "2Gi", EphemeralLimit: "24Gi", NodeMaxMemoryMiB: 4096},
	}
}

// roleMaxConnections is the initial default of database.maxConnections for
// each role (Spec 9.2, Spec 3.1). depot-http has no database.
var roleMaxConnections = map[Role]int{RoleController: 8, RoleAPI: 16, RoleWebhook: 4}
