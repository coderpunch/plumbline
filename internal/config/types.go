package config

import (
	"time"
)

// The struct tree of this file is the YAML file schema of Spec 9.2. Each
// field carries its YAML key and, where Spec 9.2 gives one, its environment
// name. The tags are the single source of the key rules:
//
//	yaml:"key"         the YAML key (Spec 9.2)
//	env:"NAME"         the environment name (Spec 9.2, Spec 9.3); absent for "—"
//	enum:"a|b"         the allowed values; for a list, each item
//	pattern:"re"       a regular expression that the value must match
//	min:"v" max:"v"    a range for an int, a number or a duration; for a
//	                   quantity, a range of its Bytes value
//	rangecheck:"CHK-n" the schema files carry min and max, but the check
//	                   CHK-n reports a value out of range (one problem line)
//	enumcheck:"CHK-n"  the same for enum: CHK-n reports a value outside it
//	optional:"true"    the zero value means "not set" and skips the checks
//	required:"true"    the key must be in the YAML mapping (Spec 9.2 "required")
//
// Spec 9.2 types map to Go types: int to int, number to float64, bool to bool,
// duration to time.Duration, days to int, quantity to Quantity, cron to Cron,
// scheduler to Scheduler, path to Path, url to URL, list<T> to []T,
// map<K,V> to map[K]V and object to RenovateConfig.

// Config is the loaded configuration of one process (Spec 9.1, 9.2).
type Config struct {
	SchemaVersion   int              `yaml:"schemaVersion"`
	Platform        Platform         `yaml:"platform"`
	GitHub          GitHub           `yaml:"github"`
	GitLab          GitLab           `yaml:"gitlab"`
	Bitbucket       Bitbucket        `yaml:"bitbucket"`
	TimeZone        string           `yaml:"timeZone" env:"PLUMBLINE_TIME_ZONE"`
	Server          Server           `yaml:"server"`
	Database        Database         `yaml:"database"`
	Sync            Sync             `yaml:"sync"`
	Schedulers      Schedulers       `yaml:"schedulers"`
	Webhook         Webhook          `yaml:"webhook"`
	Tenants         []Tenant         `yaml:"tenants"`
	Pools           []Pool           `yaml:"pools"`
	Queues          []Queue          `yaml:"queues"`
	Assignments     Assignments      `yaml:"assignments"`
	RepositoryRules []RepositoryRule `yaml:"repositoryRules"`
	Depot           Depot            `yaml:"depot"`
	RateLimits      RateLimits       `yaml:"rateLimits"`
	Limits          Limits           `yaml:"limits"`
	API             API              `yaml:"api"`
	RBAC            RBAC             `yaml:"rbac"`
	UI              UI               `yaml:"ui"`
	Events          Events           `yaml:"events"`
	LogStore        LogStore         `yaml:"logStore"`
	Retention       Retention        `yaml:"retention"`

	// Process holds the variables without a YAML key (Spec 9.3).
	Process Process `yaml:"-"`
	// Secrets holds the content of the secret files of the role (Spec 9.3).
	Secrets Secrets `yaml:"-"`
	// Location is the time zone of timeZone (Spec 4.4.4).
	Location *time.Location `yaml:"-"`

	// set records each key path that the YAML file or the environment set.
	set map[string]bool
}

// IsSet reports whether the YAML file or the environment set the key path,
// for example "pools[0].class" or "database.maxConnections".
func (c *Config) IsSet(path string) bool { return c.set[path] }

// Platform is the section `platform` (Spec 9.2).
type Platform struct {
	Type          string `yaml:"type" env:"PLUMBLINE_PLATFORM" enum:"github|gitlab|bitbucket-server" enumcheck:"CHK-02"`
	Endpoint      URL    `yaml:"endpoint" env:"PLUMBLINE_ENDPOINT"`
	WebURL        URL    `yaml:"webUrl" optional:"true"`
	JobCredential string `yaml:"jobCredential" env:"PLUMBLINE_PLATFORM_JOB_CREDENTIAL" enum:"project-token|bot-token"`
}

// GitHub is the section `github` (Spec 9.2).
type GitHub struct {
	AppID                 int  `yaml:"appId" env:"PLUMBLINE_GITHUB_APP_ID" min:"0"`
	AppKeyFile            Path `yaml:"appKeyFile" env:"PLUMBLINE_GITHUB_APP_KEY_FILE"`
	BotUserID             int  `yaml:"botUserId" env:"PLUMBLINE_GITHUB_BOT_USER_ID" min:"0"`
	RebasePaginationLinks bool `yaml:"rebasePaginationLinks" env:"PLUMBLINE_GITHUB_REBASE_PAGINATION_LINKS"`
	GitHubComTokenFile    Path `yaml:"githubComTokenFile" env:"PLUMBLINE_GITHUB_COM_TOKEN_FILE"`
}

// GitLab is the section `gitlab` (Spec 9.2, M7).
type GitLab struct {
	PATFile Path `yaml:"patFile" env:"PLUMBLINE_GITLAB_PAT_FILE"`
}

// Bitbucket is the section `bitbucket` (Spec 9.2, M7).
type Bitbucket struct {
	User    string `yaml:"user" env:"PLUMBLINE_BITBUCKET_USER"`
	PATFile Path   `yaml:"patFile" env:"PLUMBLINE_BITBUCKET_PAT_FILE"`
}

// Server is the section `server` (Spec 9.2).
//
// Design choice: ports have the range 1 to 65535; Spec 9.2 gives no range.
type Server struct {
	HTTPPort              int           `yaml:"httpPort" env:"PLUMBLINE_SERVER_PORT" min:"1" max:"65535"`
	HTTPSPort             int           `yaml:"httpsPort" env:"PLUMBLINE_SERVER_HTTPS_PORT" min:"1" max:"65535"`
	HTTPDisabled          bool          `yaml:"httpDisabled" env:"PLUMBLINE_HTTP_SERVER_DISABLED"`
	HTTPSConfigFile       Path          `yaml:"httpsConfigFile" env:"PLUMBLINE_SERVER_HTTPS_CONFIG_PATH"`
	ClientHTTPSConfigFile Path          `yaml:"clientHttpsConfigFile" env:"PLUMBLINE_CLIENT_HTTPS_CONFIG_PATH"`
	InternalCAFile        Path          `yaml:"internalCaFile" env:"PLUMBLINE_SERVER_INTERNAL_CA_FILE"`
	MetricsPort           int           `yaml:"metricsPort" env:"PLUMBLINE_SERVER_METRICS_PORT" min:"1" max:"65535"`
	JobAPIPort            int           `yaml:"jobApiPort" env:"PLUMBLINE_SERVER_JOB_API_PORT" min:"1" max:"65535"`
	JobAPICertFile        Path          `yaml:"jobApiCertFile" env:"PLUMBLINE_SERVER_JOB_API_CERT_FILE"`
	JobAPIKeyFile         Path          `yaml:"jobApiKeyFile" env:"PLUMBLINE_SERVER_JOB_API_KEY_FILE"`
	JobAPIURL             URL           `yaml:"jobApiUrl" env:"PLUMBLINE_SERVER_JOB_API_URL"`
	RequestLogger         bool          `yaml:"requestLogger" env:"PLUMBLINE_REQUEST_LOGGER_ENABLED"`
	LeaderLease           LeaderLease   `yaml:"leaderLease"`
	ShutdownGrace         time.Duration `yaml:"shutdownGrace" env:"PLUMBLINE_SERVER_SHUTDOWN_GRACE" min:"0s"`
}

// LeaderLease is `server.leaderLease` (Spec 9.2, ADR-005).
type LeaderLease struct {
	TTL        time.Duration `yaml:"ttl" env:"PLUMBLINE_SERVER_LEADER_LEASE_TTL" min:"1s"`
	RenewEvery time.Duration `yaml:"renewEvery" env:"PLUMBLINE_SERVER_LEADER_LEASE_RENEW_EVERY" min:"1ms"`
}

// Database is the section `database` (Spec 9.2). The connection itself uses
// the libpq PG* names, which the driver reads.
type Database struct {
	// MaxConnections: 0 after the load only for a role without a database.
	MaxConnections int  `yaml:"maxConnections" env:"PLUMBLINE_DB_MAX_CONNS"`
	IAMAuth        bool `yaml:"iamAuth" env:"PLUMBLINE_POSTGRES_IAM_AUTH_ENABLED"`
}

// Sync is the section `sync` (Spec 9.2, Spec 4.2).
type Sync struct {
	Cron               Cron     `yaml:"cron" env:"PLUMBLINE_CRON_APP_SYNC"`
	OnStartup          bool     `yaml:"onStartup" env:"PLUMBLINE_SYNC_ON_STARTUP"`
	EnqueueOnStartup   string   `yaml:"enqueueOnStartup" env:"PLUMBLINE_ENQUEUE_JOBS_ON_STARTUP" enum:"enabled|discovered|disabled"`
	Mode               string   `yaml:"mode" env:"PLUMBLINE_SYNC_MODE" enum:"bulk|batch"`
	BatchSize          int      `yaml:"batchSize" env:"PLUMBLINE_SYNC_BATCH_SIZE" min:"1"`
	AutodiscoverFilter []string `yaml:"autodiscoverFilter" env:"PLUMBLINE_AUTODISCOVER_FILTER"`
	ForkProcessing     string   `yaml:"forkProcessing" env:"PLUMBLINE_FORK_PROCESSING" enum:"enabled|disabled|managed" optional:"true"`
	RedeliverFailed    bool     `yaml:"redeliverFailed" env:"PLUMBLINE_SYNC_REDELIVER_FAILED"`
}

// Schedulers is the section `schedulers` (Spec 9.2, Spec 4.4).
type Schedulers struct {
	Hot               Scheduler     `yaml:"hot" env:"PLUMBLINE_CRON_JOB_SCHEDULER_HOT"`
	Cold              Scheduler     `yaml:"cold" env:"PLUMBLINE_CRON_JOB_SCHEDULER_COLD"`
	Capped            Scheduler     `yaml:"capped" env:"PLUMBLINE_CRON_JOB_SCHEDULER_CAPPED"`
	All               Scheduler     `yaml:"all" env:"PLUMBLINE_CRON_JOB_SCHEDULER_ALL"`
	Spread            time.Duration `yaml:"spread" env:"PLUMBLINE_SCHEDULER_SPREAD" min:"0s"`
	AlwaysMinInterval time.Duration `yaml:"alwaysMinInterval" env:"PLUMBLINE_SCHEDULER_ALWAYS_MIN_INTERVAL" min:"0s"`
	LibyearsRepair    OffOrCron     `yaml:"libyearsRepair" env:"PLUMBLINE_CRON_LIBYEARS_MV_REFRESH"`
	Remediate         Remediate     `yaml:"remediate"`
}

// Remediate is `schedulers.remediate` (Spec 9.2, Spec 4.11.2).
type Remediate struct {
	Enabled     bool                    `yaml:"enabled" env:"PLUMBLINE_REMEDIATE_ENABLED"`
	MinSeverity string                  `yaml:"minSeverity" env:"PLUMBLINE_REMEDIATE_MIN_SEVERITY" enum:"LOW|MODERATE|HIGH|CRITICAL"`
	Cron        Cron                    `yaml:"cron" env:"PLUMBLINE_CRON_REMEDIATE_SCAN"`
	Spread      time.Duration           `yaml:"spread" env:"PLUMBLINE_REMEDIATE_SPREAD" min:"0s"`
	Preset      RenovateConfig          `yaml:"preset"`
	Orgs        map[string]RemediateOrg `yaml:"orgs"`
}

// RemediateOrg is one value of `schedulers.remediate.orgs` (Spec 4.11.2).
// An empty field is not set.
type RemediateOrg struct {
	MinSeverity string         `yaml:"minSeverity" enum:"LOW|MODERATE|HIGH|CRITICAL" optional:"true"`
	Preset      RenovateConfig `yaml:"preset"`
}

// TenantRemediate is `tenants[].remediate`: the keys of schedulers.remediate,
// which win for the tenant (Spec 9.2, Spec 4.11.2). A nil field is not set.
//
// Design choice: M5 Q-65. The tenant form has no `orgs` key, because the
// organization values already win over the tenant values, and no `cron`
// key, because one remediate-scan task serves all tenants (one scheduler
// row). Both are unknown keys, so the load refuses them. The tenant spread
// is the enqueue spread of the matches of the tenant.
type TenantRemediate struct {
	Enabled     *bool          `yaml:"enabled"`
	MinSeverity string         `yaml:"minSeverity" enum:"LOW|MODERATE|HIGH|CRITICAL" optional:"true"`
	Spread      *time.Duration `yaml:"spread" min:"0s"`
	Preset      RenovateConfig `yaml:"preset"`
}

// Webhook is the section `webhook` (Spec 9.2, Spec 4.5).
type Webhook struct {
	SecretFile                Path          `yaml:"secretFile" env:"PLUMBLINE_WEBHOOK_SECRET_FILE"`
	SkipSignatureVerification bool          `yaml:"skipSignatureVerification" env:"PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION"`
	BaseBranches              []string      `yaml:"baseBranches" env:"PLUMBLINE_WEBHOOK_BASE_BRANCHES"`
	BranchPrefixes            []string      `yaml:"branchPrefixes" env:"PLUMBLINE_WEBHOOK_BRANCH_PREFIXES"`
	PushTrigger               string        `yaml:"pushTrigger" env:"PLUMBLINE_WEBHOOK_PUSH_TRIGGER" enum:"config|package-files|any"`
	PushExtraPatterns         []string      `yaml:"pushExtraPatterns" env:"PLUMBLINE_WEBHOOK_PUSH_EXTRA_PATTERNS"`
	CheckTrigger              string        `yaml:"checkTrigger" env:"PLUMBLINE_WEBHOOK_CHECK_TRIGGER" enum:"renovate-branches|off"`
	DisabledReposHandling     string        `yaml:"disabledReposHandling" env:"PLUMBLINE_WEBHOOK_DISABLED_REPOS_HANDLING" enum:"minimal|full"`
	Debounce                  time.Duration `yaml:"debounce" env:"PLUMBLINE_WEBHOOK_DEBOUNCE" min:"0s"`
	URL                       URL           `yaml:"url" env:"PLUMBLINE_WEBHOOK_URL"`
	AdminTokenFile            Path          `yaml:"adminTokenFile" env:"PLUMBLINE_ADMIN_TOKEN_FILE"`
}

// DefaultBaseBranches are the base branches that webhook.baseBranches adds
// to (EE-039, Spec 9.2).
var DefaultBaseBranches = []string{"master", "main", "develop"}

// DefaultBranchPrefix is the branch prefix that webhook.branchPrefixes adds
// to (EE-040, Spec 9.2).
const DefaultBranchPrefix = "renovate/"

// EffectiveBaseBranches returns master, main, develop and the values of
// webhook.baseBranches, without duplicates (Spec 4.5.3).
func (w Webhook) EffectiveBaseBranches() []string {
	return appendUnique(append([]string(nil), DefaultBaseBranches...), w.BaseBranches...)
}

// EffectiveBranchPrefixes returns renovate/ and the values of
// webhook.branchPrefixes, without duplicates. User values extend the default
// (prototype:internal/config/config.go:L341-L366, Spec 4.5.3).
func (w Webhook) EffectiveBranchPrefixes() []string {
	return appendUnique([]string{DefaultBranchPrefix}, w.BranchPrefixes...)
}

func appendUnique(list []string, more ...string) []string {
	for _, v := range more {
		dup := false
		for _, have := range list {
			if have == v {
				dup = true
				break
			}
		}
		if !dup {
			list = append(list, v)
		}
	}
	return list
}

// Tenant is one entry of `tenants` (Spec 9.2, Spec 6.3).
//
// Design choice: maxConcurrentJobs is 1 or more; Spec 9.2 gives no range.
type Tenant struct {
	ID                  string           `yaml:"id" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Orgs                []string         `yaml:"orgs" required:"true"`
	TrustTier           string           `yaml:"trustTier" enum:"trusted|untrusted"`
	MaxConcurrentJobs   int              `yaml:"maxConcurrentJobs" min:"1"`
	HostRulesFile       Path             `yaml:"hostRulesFile"`
	RenovateSecretsFile Path             `yaml:"renovateSecretsFile"`
	PresetRepositories  []string         `yaml:"presetRepositories"`
	PrivateKeyFile      Path             `yaml:"privateKeyFile"`
	NpmrcFile           Path             `yaml:"npmrcFile"`
	JobEnvFile          Path             `yaml:"jobEnvFile"`
	RenovateConfig      RenovateConfig   `yaml:"renovateConfig"`
	Remediate           *TenantRemediate `yaml:"remediate"`
	MergeConfidence     bool             `yaml:"mergeConfidence"`
}

func (t *Tenant) setDefaults() {
	t.TrustTier = "trusted"
	t.MaxConcurrentJobs = 2
}

// Pool is one entry of `pools` (Spec 9.2, Spec 4.8.5). After the load, Class,
// MaxConcurrentJobs and JobTimeoutMinutes hold the limits.* value if the pool
// does not set them.
type Pool struct {
	Name              string            `yaml:"name" required:"true" pattern:"^[a-z0-9-]{1,32}$"`
	Queues            []string          `yaml:"queues"`
	Class             string            `yaml:"class" enum:"s|m|l"`
	Image             string            `yaml:"image" required:"true"`
	ImageVariant      string            `yaml:"imageVariant" enum:"slim|full"`
	MaxConcurrentJobs int               `yaml:"maxConcurrentJobs" min:"1"`
	PackageIndex      bool              `yaml:"packageIndex"`
	JobTimeoutMinutes int               `yaml:"jobTimeoutMinutes" min:"1" max:"50" rangecheck:"CHK-06"`
	RenovateConfig    RenovateConfig    `yaml:"renovateConfig"`
	Env               map[string]string `yaml:"env"`
	Depot             PoolDepot         `yaml:"depot"`
	OutboundProxy     *OutboundProxy    `yaml:"outboundProxy"`
	Egress            string            `yaml:"egress" enum:"public443|allowlist"`
	DryRun            string            `yaml:"dryRun" enum:"full" optional:"true"`
}

func (p *Pool) setDefaults() {
	p.Queues = []string{QueueMain}
	p.ImageVariant = "slim"
	p.PackageIndex = true
	p.Depot = PoolDepot{KV: "rw", HTTP: true, State: true}
	p.Egress = "public443"
}

// PoolDepot is `pools[].depot` (Spec 9.2, Spec 6.8).
type PoolDepot struct {
	KV              string `yaml:"kv" enum:"rw|ro|off"`
	HTTP            bool   `yaml:"http"`
	State           bool   `yaml:"state"`
	MergeConfidence bool   `yaml:"mergeConfidence"`
}

// OutboundProxy is `pools[].outboundProxy` (EE-012, Spec 6.8).
type OutboundProxy struct {
	HTTPProxy  string `yaml:"httpProxy"`
	HTTPSProxy string `yaml:"httpsProxy"`
	NoProxy    string `yaml:"noProxy"`
}

// Queue names with a fixed meaning (Spec 9.2, EE-050).
const (
	QueueMain = "main"
	QueueAll  = "all"
	QueueNull = "null"
)

// Queue is one entry of `queues` (Spec 9.2, Spec 9.6).
type Queue struct {
	Name        string `yaml:"name" required:"true" pattern:"^[a-z0-9_-]{1,64}$"`
	Description string `yaml:"description"`
	Locked      bool   `yaml:"locked"`
}

func (q *Queue) setDefaults() { q.Locked = true }

// Assignments is the section `assignments` (Spec 9.2, Spec 9.6).
type Assignments struct {
	Orgs  map[string]string `yaml:"orgs"`
	Repos map[string]string `yaml:"repos"`
}

// RepositoryRule is one entry of `repositoryRules` (Spec 9.2, ADR-016).
// A nil pointer or an empty string is "not set".
type RepositoryRule struct {
	Name              string         `yaml:"name" pattern:"^[a-z][a-z-]{0,30}$" optional:"true"`
	Match             []string       `yaml:"match" required:"true"`
	Precedence        int            `yaml:"precedence"`
	Enabled           *bool          `yaml:"enabled"`
	Class             string         `yaml:"class" enum:"s|m|l" optional:"true"`
	JobTimeoutMinutes *int           `yaml:"jobTimeoutMinutes" min:"1" max:"50" rangecheck:"CHK-06"`
	Trust             string         `yaml:"trust" enum:"untrusted" optional:"true"`
	Schedule          *RuleSchedule  `yaml:"schedule"`
	PriorityOffset    *int           `yaml:"priorityOffset" min:"-50" max:"50"`
	RenovateConfig    RenovateConfig `yaml:"renovateConfig"`
	HostRulesFiles    []Path         `yaml:"hostRulesFiles"`
}

// RuleSchedule is `repositoryRules[].schedule` (Spec 4.4.7). An empty value
// is not set.
type RuleSchedule struct {
	Hot    Scheduler `yaml:"hot" optional:"true"`
	Cold   Scheduler `yaml:"cold" optional:"true"`
	Capped Scheduler `yaml:"capped" optional:"true"`
	All    Scheduler `yaml:"all" optional:"true"`
}

// IsExact reports whether the rule has only exact <org>/<repo> names
// (Spec 9.2): no glob and no regular expression.
func (r RepositoryRule) IsExact() bool {
	for _, m := range r.Match {
		if isPatternEntry(m) {
			return false
		}
	}
	return len(r.Match) > 0
}

// Depot is the section `depot` (Spec 9.2, Spec 6.8).
type Depot struct {
	KV              DepotKV              `yaml:"kv"`
	HTTP            DepotHTTP            `yaml:"http"`
	State           DepotState           `yaml:"state"`
	MergeConfidence DepotMergeConfidence `yaml:"mergeConfidence"`
}

// DepotKV is `depot.kv` (Spec 9.2, Spec 6.2).
type DepotKV struct {
	Enabled             bool          `yaml:"enabled" env:"PLUMBLINE_DEPOT_KV_ENABLED"`
	Address             string        `yaml:"address" env:"PLUMBLINE_DEPOT_KV_ADDRESS"`
	AdminUser           string        `yaml:"adminUser" env:"PLUMBLINE_DEPOT_KV_ADMIN_USER"`
	AdminPasswordFile   Path          `yaml:"adminPasswordFile" env:"PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE"`
	JobCommands         []string      `yaml:"jobCommands"`
	InfoInterval        time.Duration `yaml:"infoInterval" env:"PLUMBLINE_DEPOT_KV_INFO_INTERVAL" min:"1s"`
	DownTenantCapFactor float64       `yaml:"downTenantCapFactor" env:"PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR" min:"0" max:"1"`
	ColdStart           ColdStart     `yaml:"coldStart"`
}

// ColdStart is `depot.kv.coldStart` (ADR-009, Spec 6.7).
type ColdStart struct {
	Enabled bool          `yaml:"enabled" env:"PLUMBLINE_DEPOT_KV_COLD_START_ENABLED"`
	MaxWait time.Duration `yaml:"maxWait" env:"PLUMBLINE_DEPOT_KV_COLD_START_MAX_WAIT" min:"0s"`
}

// DepotHTTP is `depot.http` (Spec 9.2, Spec 6.6).
type DepotHTTP struct {
	Enabled                bool          `yaml:"enabled" env:"PLUMBLINE_DEPOT_HTTP_ENABLED"`
	URL                    URL           `yaml:"url" env:"PLUMBLINE_DEPOT_HTTP_URL"`
	AdminURL               URL           `yaml:"adminUrl" env:"PLUMBLINE_DEPOT_HTTP_ADMIN_URL"`
	ReplicaService         string        `yaml:"replicaService" env:"PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE" pattern:"^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$"`
	Replicas               int           `yaml:"replicas" env:"PLUMBLINE_DEPOT_HTTP_REPLICAS" min:"1" max:"9"`
	AdminTokenFile         Path          `yaml:"adminTokenFile" env:"PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE"`
	MirrorPort             int           `yaml:"mirrorPort" env:"PLUMBLINE_DEPOT_HTTP_MIRROR_PORT" min:"1" max:"65535"`
	AdminPort              int           `yaml:"adminPort" env:"PLUMBLINE_DEPOT_HTTP_ADMIN_PORT" min:"1" max:"65535"`
	TLSCertFile            Path          `yaml:"tlsCertFile" env:"PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE"`
	TLSKeyFile             Path          `yaml:"tlsKeyFile" env:"PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE"`
	CacheDir               Path          `yaml:"cacheDir" env:"PLUMBLINE_DEPOT_HTTP_CACHE_DIR"`
	CacheMaxBytes          Quantity      `yaml:"cacheMaxBytes" env:"PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES"`
	MaxObjectBytes         Quantity      `yaml:"maxObjectBytes" env:"PLUMBLINE_DEPOT_HTTP_MAX_OBJECT_BYTES"`
	MaxQueueWait           time.Duration `yaml:"maxQueueWait" env:"PLUMBLINE_DEPOT_HTTP_MAX_QUEUE_WAIT" min:"0s"`
	RedirectMaxHops        int           `yaml:"redirectMaxHops" env:"PLUMBLINE_DEPOT_HTTP_REDIRECT_MAX_HOPS" min:"0"`
	UpstreamConnectTimeout time.Duration `yaml:"upstreamConnectTimeout" env:"PLUMBLINE_DEPOT_HTTP_UPSTREAM_CONNECT_TIMEOUT" min:"1ms"`
	UpstreamHeaderTimeout  time.Duration `yaml:"upstreamHeaderTimeout" env:"PLUMBLINE_DEPOT_HTTP_UPSTREAM_HEADER_TIMEOUT" min:"1ms"`
	UpstreamIdleTimeout    time.Duration `yaml:"upstreamIdleTimeout" env:"PLUMBLINE_DEPOT_HTTP_UPSTREAM_IDLE_TIMEOUT" min:"1ms"`
	DefaultBudget          Budget        `yaml:"defaultBudget"`
	Hosts                  []DepotHost   `yaml:"hosts"`
	ForwardProxy           ForwardProxy  `yaml:"forwardProxy"`
}

// Budget is a per-host budget of depot-http or of the Merge Confidence
// pass-through (Spec 6.6). A zero requestsPerSecond is no rate limit.
type Budget struct {
	Concurrency       int     `yaml:"concurrency" min:"1"`
	RequestsPerSecond float64 `yaml:"requestsPerSecond" min:"0"`
}

// DepotHost is one entry of `depot.http.hosts` (Spec 6.6).
type DepotHost struct {
	Host            string      `yaml:"host" required:"true" pattern:"^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"`
	Replace         bool        `yaml:"replace"`
	Rules           []DepotRule `yaml:"rules"`
	OtherPaths      string      `yaml:"otherPaths" enum:"pass|refuse"`
	RedirectTargets []string    `yaml:"redirectTargets"`
	Budget          *Budget     `yaml:"budget"`
}

func (h *DepotHost) setDefaults() { h.OtherPaths = "refuse" }

// DepotRule is one entry of `depot.http.hosts[].rules` (Spec 6.6, Spec 6.5).
type DepotRule struct {
	Path  string `yaml:"path" required:"true" pattern:"^/"`
	Class string `yaml:"class" required:"true" enum:"immutable|index|osv|pass|metadata"`
}

// ForwardProxy is `depot.http.forwardProxy` (Phase 2, Spec 6.11).
type ForwardProxy struct {
	Enabled bool `yaml:"enabled"`
}

// DepotState is `depot.state` (Spec 9.2, Spec 6.2). MaxBytes is the cap of
// PUT /job/v1/repo-cache that the API and the job both apply (Spec 7.5,
// Spec 5.3: PLUMBLINE_CACHE_MAX_BYTES).
//
// Design choice: M2 review round 5; a cap of 0 bytes stops the load (min
// 1), so neither side of the cap replaces the configured value.
type DepotState struct {
	Enabled        bool          `yaml:"enabled" env:"PLUMBLINE_DEPOT_STATE_ENABLED"`
	MaxBytes       Quantity      `yaml:"maxBytes" env:"PLUMBLINE_DEPOT_STATE_MAX_BYTES" min:"1"`
	RestoreTimeout time.Duration `yaml:"restoreTimeout" env:"PLUMBLINE_DEPOT_STATE_RESTORE_TIMEOUT" min:"1ms"`
	UploadAttempts int           `yaml:"uploadAttempts" env:"PLUMBLINE_DEPOT_STATE_UPLOAD_ATTEMPTS" min:"1"`
}

// DepotMergeConfidence is `depot.mergeConfidence` (Spec 9.2, Spec 6.12).
type DepotMergeConfidence struct {
	Enabled          bool          `yaml:"enabled" env:"PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED"`
	Upstream         URL           `yaml:"upstream" env:"PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT"`
	KeyFile          Path          `yaml:"keyFile" env:"PLUMBLINE_MC_KEY_FILE"`
	PlaceholderToken string        `yaml:"placeholderToken"`
	Datasources      []string      `yaml:"datasources"`
	UpstreamTimeout  time.Duration `yaml:"upstreamTimeout" min:"1ms"`
	MaxQueueWait     time.Duration `yaml:"maxQueueWait" min:"0s"`
	Budget           Budget        `yaml:"budget"`
	ResponseCacheTTL time.Duration `yaml:"responseCacheTTL" min:"0s"`
}

// RateLimits is the section `rateLimits` (Spec 9.2, Spec 6.7).
type RateLimits struct {
	GitHub      GitHubRateLimits `yaml:"github"`
	HostBudgets []HostBudget     `yaml:"hostBudgets"`
}

// GitHubRateLimits is `rateLimits.github` (Spec 9.2, EE-013).
type GitHubRateLimits struct {
	MonitoringEnabled bool            `yaml:"monitoringEnabled" env:"PLUMBLINE_GITHUB_RATE_LIMIT_MONITORING_ENABLED"`
	HoldEnabled       bool            `yaml:"holdEnabled" env:"PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED"`
	LowPercent        int             `yaml:"lowPercent" env:"PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT" min:"0" max:"100" envpercent:"true"`
	StaleAfter        time.Duration   `yaml:"staleAfter" env:"PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER" min:"1s"`
	SecondaryHold     time.Duration   `yaml:"secondaryHold" env:"PLUMBLINE_RATE_LIMITS_GITHUB_SECONDARY_HOLD" min:"0s"`
	MeasurePerJob     bool            `yaml:"measurePerJob" env:"PLUMBLINE_RATE_LIMITS_GITHUB_MEASURE_PER_JOB"`
	ContentCreation   ContentCreation `yaml:"contentCreation"`
}

// ContentCreation is `rateLimits.github.contentCreation` (Spec 6.7).
type ContentCreation struct {
	PerMinute  int     `yaml:"perMinute" min:"1"`
	PerHour    int     `yaml:"perHour" min:"1"`
	SlowDownAt float64 `yaml:"slowDownAt" min:"0" max:"1"`
}

// HostBudget is one entry of `rateLimits.hostBudgets` (Spec 6.7).
type HostBudget struct {
	MatchHost string  `yaml:"matchHost" required:"true"`
	Option    string  `yaml:"option" required:"true" enum:"concurrentRequestLimit|maxRequestsPerSecond"`
	Budget    float64 `yaml:"budget" required:"true" min:"0"`
	Scope     string  `yaml:"scope" required:"true" enum:"installation|egress"`
}

// Limits is the section `limits` (Spec 9.2, Spec 4.9, Spec 5.6).
type Limits struct {
	ClusterMaxJobs        int                  `yaml:"clusterMaxJobs" env:"PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS" min:"1"`
	PerNodeMaxJobs        int                  `yaml:"perNodeMaxJobs" env:"PLUMBLINE_LIMITS_PER_NODE_MAX_JOBS" min:"1"`
	TenantStartsPerMinute int                  `yaml:"tenantStartsPerMinute" env:"PLUMBLINE_LIMITS_TENANT_STARTS_PER_MINUTE" min:"1"`
	JobPriorities         map[string]int       `yaml:"jobPriorities" env:"PLUMBLINE_JOB_PRIORITY_OVERRIDES" envjson:"true" min:"0" max:"1000000" rangecheck:"CHK-18"`
	MaxPending            time.Duration        `yaml:"maxPending" env:"PLUMBLINE_LIMITS_MAX_PENDING" min:"1s"`
	JobTimeoutMinutes     int                  `yaml:"jobTimeoutMinutes" env:"PLUMBLINE_JOB_EXECUTION_TIMEOUT" min:"1" max:"50" rangecheck:"CHK-06"`
	JobTerminationGrace   time.Duration        `yaml:"jobTerminationGrace" env:"PLUMBLINE_LIMITS_JOB_TERMINATION_GRACE" min:"0s" max:"60s"`
	JobTokenGrace         time.Duration        `yaml:"jobTokenGrace" env:"PLUMBLINE_LIMITS_JOB_TOKEN_GRACE" min:"0s"`
	IngestTimeout         time.Duration        `yaml:"ingestTimeout" env:"PLUMBLINE_LIMITS_INGEST_TIMEOUT" min:"1s"`
	DefaultClass          string               `yaml:"defaultClass" env:"PLUMBLINE_LIMITS_DEFAULT_CLASS" enum:"s|m|l"`
	Classes               map[string]SizeClass `yaml:"classes"`
	Uploads               Uploads              `yaml:"uploads"`
	DiskUsage             DiskUsage            `yaml:"diskUsage"`
}

// SizeClass is one value of `limits.classes` (Spec 9.2, Spec 5.6.1).
type SizeClass struct {
	CPURequest       Quantity `yaml:"cpuRequest"`
	CPULimit         Quantity `yaml:"cpuLimit"`
	Memory           Quantity `yaml:"memory"`
	Tmp              Quantity `yaml:"tmp"`
	Containerbase    Quantity `yaml:"containerbase"`
	EphemeralRequest Quantity `yaml:"ephemeralRequest"`
	EphemeralLimit   Quantity `yaml:"ephemeralLimit"`
	NodeMaxMemoryMiB int      `yaml:"nodeMaxMemoryMiB" min:"1"`
}

// Uploads is `limits.uploads` (Spec 9.2, Spec 7.5): the caps that the API
// and the job both apply. As for depot.state.maxBytes, a cap of 0 bytes
// stops the load (Design choice: M2 review round 5).
type Uploads struct {
	LogMaxBytes    Quantity `yaml:"logMaxBytes" min:"1"`
	ReportMaxBytes Quantity `yaml:"reportMaxBytes" min:"1"`
}

// DiskUsage is `limits.diskUsage` (Spec 9.2, EE-068).
type DiskUsage struct {
	WarnThresholdPercent int      `yaml:"warnThresholdPercent" env:"PLUMBLINE_DISK_USAGE_WARN_THRESHOLD" min:"0" max:"100"`
	Filter               []string `yaml:"filter" env:"PLUMBLINE_DISK_USAGE_FILTER"`
}

// API is the section `api` (Spec 9.2, Spec 7.1).
type API struct {
	Enabled                 bool       `yaml:"enabled" env:"PLUMBLINE_API_ENABLED"`
	EnableSystem            bool       `yaml:"enableSystem" env:"PLUMBLINE_API_ENABLE_SYSTEM"`
	EnableJobs              bool       `yaml:"enableJobs" env:"PLUMBLINE_API_ENABLE_JOBS"`
	EnableReporting         bool       `yaml:"enableReporting" env:"PLUMBLINE_API_ENABLE_REPORTING"`
	BetaPackagesEnabled     bool       `yaml:"betaPackagesEnabled" env:"PLUMBLINE_API_BETA_PACKAGES_ENABLED"`
	EnablePrometheusMetrics bool       `yaml:"enablePrometheusMetrics" env:"PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS"`
	EnableExtension         bool       `yaml:"enableExtension" env:"PLUMBLINE_API_ENABLE_EXTENSION"`
	CompatMode              string     `yaml:"compatMode" env:"PLUMBLINE_API_COMPAT_MODE" enum:"strict|ee"`
	ServerSecretFile        Path       `yaml:"serverSecretFile" env:"PLUMBLINE_API_SERVER_SECRET_FILE"`
	Keys                    APIKeys    `yaml:"keys"`
	GraphQL                 APIGraphQL `yaml:"graphql"`
}

// APIKeys is `api.keys` (Spec 8.3).
type APIKeys struct {
	DefaultLifetime time.Duration `yaml:"defaultLifetime" min:"1m"`
	MaxLifetime     time.Duration `yaml:"maxLifetime" min:"1m"`
}

// APIGraphQL is `api.graphql` (Spec 7.7).
type APIGraphQL struct {
	MaxDepth int `yaml:"maxDepth" min:"1"`
	MaxCost  int `yaml:"maxCost" min:"1"`
}

// RBAC is the section `rbac` (Spec 9.2, Spec 8.4).
type RBAC struct {
	Enabled            bool              `yaml:"enabled" env:"PLUMBLINE_SERVER_RBAC_ENABLED"`
	SystemAllowedUsers []string          `yaml:"systemAllowedUsers" env:"PLUMBLINE_API_SYSTEM_ALLOWED_USERS"`
	BypassUsers        []string          `yaml:"bypassUsers" env:"PLUMBLINE_API_RBAC_BYPASS_USERS"`
	GitHubTriageScope  string            `yaml:"githubTriageScope" env:"PLUMBLINE_RBAC_GITHUB_TRIAGE_SCOPE" enum:"repo:read|repo:write"`
	CacheTTL           RBACCacheTTL      `yaml:"cacheTtl"`
	CacheMaxEntries    int               `yaml:"cacheMaxEntries" env:"PLUMBLINE_RBAC_CACHE_MAX_ENTRIES" min:"1"`
	OIDCGroups         map[string]string `yaml:"oidcGroups"`
}

// RBACCacheTTL is `rbac.cacheTtl` (EE-175, U-54). The environment form of
// both keys is PLUMBLINE_CACHE_TTL_OVERRIDES_MAP (Spec 9.2).
type RBACCacheTTL struct {
	RBAC         time.Duration `yaml:"rbac"`
	RBACIdentity time.Duration `yaml:"rbacIdentity"`
}

// UI is the section `ui` (Spec 9.2, Spec 8.5 to 8.7).
type UI struct {
	SignInModes              []string      `yaml:"signInModes" env:"PLUMBLINE_UI_SIGN_IN_MODES" enum:"oidc|github|gateway"`
	PublicURL                URL           `yaml:"publicUrl" env:"PLUMBLINE_UI_PUBLIC_URL"`
	SessionAge               time.Duration `yaml:"sessionAge" env:"PLUMBLINE_UI_SESSION_AGE_OVERRIDE" min:"15m" max:"24h"`
	SessionKeyFile           Path          `yaml:"sessionKeyFile" env:"PLUMBLINE_SESSION_KEY_FILE"`
	EncryptionKeyFile        Path          `yaml:"encryptionKeyFile" env:"PLUMBLINE_ENCRYPTION_KEY_FILE"`
	PageSize                 int           `yaml:"pageSize" env:"PLUMBLINE_UI_PAGE_SIZE" min:"1" max:"100"`
	EnableRunJob             bool          `yaml:"enableRunJob" env:"PLUMBLINE_UI_ENABLE_RUN_JOB"`
	EnableAlternativeAvatars bool          `yaml:"enableAlternativeAvatars" env:"PLUMBLINE_UI_ENABLE_ALTERNATIVE_AVATARS"`
	CSP                      UICSP         `yaml:"csp"`
	CLIDocsURLTemplate       string        `yaml:"cliDocsUrlTemplate"`
	OIDC                     UIOIDC        `yaml:"oidc"`
	Gateway                  UIGateway     `yaml:"gateway"`
	GitHub                   UIGitHub      `yaml:"github"`
}

// UICSP is `ui.csp` (Spec 8.7).
type UICSP struct {
	FormAction string `yaml:"formAction" env:"PLUMBLINE_UI_CSP_FORM_ACTION"`
	ConnectSrc string `yaml:"connectSrc" env:"PLUMBLINE_UI_CSP_CONNECT_SRC"`
	ImgSrc     string `yaml:"imgSrc" env:"PLUMBLINE_UI_CSP_IMG_SRC"`
}

// UIOIDC is `ui.oidc` (Spec 8.5, mode oidc).
type UIOIDC struct {
	IssuerURL        URL      `yaml:"issuerUrl" env:"PLUMBLINE_UI_OIDC_ISSUER_URL"`
	ClientID         string   `yaml:"clientId" env:"PLUMBLINE_UI_OIDC_CLIENT_ID"`
	ClientSecretFile Path     `yaml:"clientSecretFile" env:"PLUMBLINE_OIDC_CLIENT_SECRET_FILE"`
	Scopes           []string `yaml:"scopes"`
	GroupsClaim      string   `yaml:"groupsClaim"`
}

// UIGateway is `ui.gateway` (Spec 8.5, mode gateway).
type UIGateway struct {
	IDTokenHeader     string        `yaml:"idTokenHeader" env:"PLUMBLINE_UI_GATEWAY_ID_TOKEN_HEADER" pattern:"^[A-Za-z0-9-]+$"`
	IssuerURL         URL           `yaml:"issuerUrl" env:"PLUMBLINE_UI_GATEWAY_ISSUER_URL"`
	Audience          string        `yaml:"audience" env:"PLUMBLINE_UI_GATEWAY_AUDIENCE"`
	GroupsClaim       string        `yaml:"groupsClaim"`
	SigningAlgorithms []string      `yaml:"signingAlgorithms" enum:"RS256|RS384|RS512|PS256|PS384|PS512|ES256|ES384|ES512|EdDSA"`
	ClockSkew         time.Duration `yaml:"clockSkew" min:"0s"`
	SignOutPath       string        `yaml:"signOutPath"`
}

// UIGitHub is `ui.github` (Spec 8.5, EE-180). After the load, RedirectURI
// holds <ui.publicUrl>/oauth/github/callback if it is not set.
type UIGitHub struct {
	ClientID         string `yaml:"clientId" env:"PLUMBLINE_UI_GITHUB_CLIENT_ID"`
	ClientSecretFile Path   `yaml:"clientSecretFile" env:"PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE"`
	RedirectURI      URL    `yaml:"redirectUri" env:"PLUMBLINE_UI_GITHUB_REDIRECT_URI"`
}

// Events is the section `events` (Spec 9.2, Spec 7.9).
type Events struct {
	Sinks     []string    `yaml:"sinks" env:"PLUMBLINE_EVENTS_SINKS" enum:"log|http|kafka" enumcheck:"CHK-15"`
	RawStream bool        `yaml:"rawStream"`
	Typed     bool        `yaml:"typed"`
	HTTP      EventsHTTP  `yaml:"http"`
	Kafka     EventsKafka `yaml:"kafka"`
}

// EventsHTTP is `events.http` (Spec 7.9).
type EventsHTTP struct {
	URL            URL           `yaml:"url" env:"PLUMBLINE_EVENTS_HTTP_URL"`
	HMACSecretFile Path          `yaml:"hmacSecretFile" env:"PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE"`
	BatchMaxEvents int           `yaml:"batchMaxEvents" min:"1"`
	Timeout        time.Duration `yaml:"timeout" min:"1ms"`
}

// EventsKafka is `events.kafka` (Spec 7.9).
type EventsKafka struct {
	ProducerGlobalConfig   map[string]string `yaml:"producerGlobalConfig"`
	Topic                  string            `yaml:"topic" env:"PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME" pattern:"^[a-zA-Z0-9._-]{1,249}$"`
	TopicConfig            map[string]string `yaml:"topicConfig"`
	PartitionKeyCandidates []string          `yaml:"partitionKeyCandidates" env:"PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES"`
}

// LogStore is the section `logStore` (Spec 9.2, Spec 3.5).
type LogStore struct {
	Type         string             `yaml:"type" env:"PLUMBLINE_LOG_STORE" enum:"postgres|s3|filesystem"`
	S3           LogStoreS3         `yaml:"s3"`
	Filesystem   LogStoreFilesystem `yaml:"filesystem"`
	SharedVolume bool               `yaml:"sharedVolume" env:"PLUMBLINE_LOG_STORE_SHARED_VOLUME"`
}

// LogStoreS3 is `logStore.s3` (EE-099).
type LogStoreS3 struct {
	URL                 string `yaml:"url" env:"PLUMBLINE_LOG_HISTORY_S3" pattern:"^s3://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/.*)?$" optional:"true"`
	ForcePathStyle      bool   `yaml:"forcePathStyle" env:"PLUMBLINE_S3_FORCE_PATH_STYLE"`
	Region              string `yaml:"region" env:"AWS_REGION"`
	Endpoint            URL    `yaml:"endpoint" env:"AWS_ENDPOINT_URL_S3"`
	AccessKeyIDFile     Path   `yaml:"accessKeyIdFile" env:"PLUMBLINE_S3_ACCESS_KEY_ID_FILE"`
	SecretAccessKeyFile Path   `yaml:"secretAccessKeyFile" env:"PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE"`
}

// LogStoreFilesystem is `logStore.filesystem` (EE-098).
type LogStoreFilesystem struct {
	Dir Path `yaml:"dir" env:"PLUMBLINE_LOG_HISTORY_DIR"`
}

// Retention is the section `retention` (Spec 9.2, Spec 3.6).
//
// Design choice: each days value is 1 or more; Spec 9.2 gives no range.
type Retention struct {
	JobLogDays           int       `yaml:"jobLogDays" env:"PLUMBLINE_LOG_HISTORY_TTL_DAYS" min:"1"`
	LogCleanupCron       OffOrCron `yaml:"logCleanupCron" env:"PLUMBLINE_LOG_HISTORY_CLEANUP_CRON"`
	HistoryDays          int       `yaml:"historyDays" env:"PLUMBLINE_DATABASE_HISTORY_TTL_DAYS" min:"1"`
	HistoryCleanupCron   Cron      `yaml:"historyCleanupCron" env:"PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON"`
	WebhookInboxDays     int       `yaml:"webhookInboxDays" min:"1"`
	EventOutboxDays      int       `yaml:"eventOutboxDays" min:"1"`
	AuditDays            int       `yaml:"auditDays" min:"1"`
	LiveLogChunkDays     int       `yaml:"liveLogChunkDays" min:"1"`
	RemovedRepoCacheDays int       `yaml:"removedRepoCacheDays" min:"1"`
}

// Process holds the variables without a YAML key (Spec 9.3).
type Process struct {
	Role       Role
	ConfigFile string
	// DispatchEnabled: PLUMBLINE_DISPATCH_ENABLED, controller (Spec 10.8).
	DispatchEnabled bool
	// DevMode: PLUMBLINE_DEV_MODE. The caller logs one warning each minute.
	DevMode   bool
	LogLevel  string // debug, info, warn, error
	LogFormat string // json, text
	// ServerHTTPS is the HTTPS configuration of PLUMBLINE_SERVER_HTTPS_CONFIG
	// or server.httpsConfigFile (Spec 11.8.2); nil without one. Only the
	// roles webhook and api read it.
	ServerHTTPS *ServerHTTPSConfig
	// ClientHTTPS is the configuration of PLUMBLINE_CLIENT_HTTPS_CONFIG or
	// server.clientHttpsConfigFile (Spec 11.8.3); nil without one.
	ClientHTTPS *ClientHTTPSConfig
}
