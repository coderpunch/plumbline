package jobconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Fixed paths and values of the job VM (Spec 5.2.4, Spec 5.4.1).
const (
	JobDir     = "/plumbline/job"             // the mount of the job Secret (Spec 5.2.2)
	ConfigFile = JobDir + "/config.json"      // RENOVATE_CONFIG_FILE
	BaseDir    = "/tmp/renovate"              // baseDir (Spec 5.4.1)
	CacheDir   = "/tmp/renovate/cache"        // cacheDir (Spec 5.4.1)
	ReportPath = "/tmp/plumbline/report.json" // reportPath and PLUMBLINE_REPORT_FILE
	LogFile    = "/tmp/plumbline/log.ndjson"  // LOG_FILE (Spec 5.2.4)
	// PRFooter is prFooter (Spec 5.4.1, ADR-019).
	PRFooter = "This pull request comes from Plumbline, an orchestrator for Renovate."
	// CheckRepository is the repository of the check configuration
	// (Spec 5.16.2).
	CheckRepository = "plumbline/config-check"
	// Redacted is the value of each secret in the Secret of a check Pod
	// (Spec 5.16.4).
	Redacted = "redacted"
	// cacheHardTTLMinutes is cacheHardTtlMinutes (Spec 5.4.1, r2 §8.8).
	cacheHardTTLMinutes = 10080
)

// Keys of the job Secret (I-01, Spec 5.2.5).
const (
	KeyConfig   = "config.json"
	KeyEnv      = "env"
	KeyJobToken = "job-token"
	KeyJobAPI   = "job-api"
	KeyCA       = "ca.crt"
	KeyRedact   = "redact"
	// KeyPresetToken holds the preset token of the job, only when the job
	// has one (Spec 5.5.8). Adoption reads it (Spec 5.10.6).
	KeyPresetToken = "preset-token"
)

// Builder builds the job configuration of Spec 5.4 and the check
// configuration of Spec 5.16.2 from one loaded configuration. It is safe
// for concurrent use: it never changes its state after New.
type Builder struct {
	cfg      *config.Config
	rules    *rules.Resolver
	readFile func(string) ([]byte, error)
}

// New compiles the repository rules and checks each layer again with the
// policy of Spec 9.5 (config.CheckLayerPolicy). The configuration load
// refuses such a file already (CHK-09); the second check keeps a fixed key
// of Spec 5.4.1 out of each configuration that a caller made in code.
// readFile reads the tenant files for the check configuration; nil is
// os.ReadFile.
func New(cfg *config.Config, readFile func(string) ([]byte, error)) (*Builder, error) {
	rs, err := rules.NewResolver(cfg.RepositoryRules)
	if err != nil {
		return nil, err
	}
	var problems []string
	check := func(layer config.Layer, path string, rc config.RenovateConfig) {
		for _, p := range config.CheckLayerPolicy(layer, path, rc) {
			problems = append(problems, p.String())
		}
	}
	for i, p := range cfg.Pools {
		check(config.LayerPool, fmt.Sprintf("pools[%d].renovateConfig", i), p.RenovateConfig)
	}
	for i, t := range cfg.Tenants {
		check(config.LayerTenant, fmt.Sprintf("tenants[%d].renovateConfig", i), t.RenovateConfig)
		if t.Remediate != nil {
			check(config.LayerRemediate, fmt.Sprintf("tenants[%d].remediate.preset", i), t.Remediate.Preset)
		}
	}
	for i, r := range cfg.RepositoryRules {
		check(config.LayerRule, fmt.Sprintf("repositoryRules[%d].renovateConfig", i), r.RenovateConfig)
	}
	check(config.LayerRemediate, "schedulers.remediate.preset", cfg.Schedulers.Remediate.Preset)
	for org, o := range cfg.Schedulers.Remediate.Orgs {
		check(config.LayerRemediate, "schedulers.remediate.orgs."+org+".preset", o.Preset)
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, fmt.Errorf("jobconfig: the layer policy of Spec 9.5 refuses: %s", strings.Join(problems, "; "))
	}
	if readFile == nil {
		readFile = os.ReadFile
	}
	return &Builder{cfg: cfg, rules: rs, readFile: readFile}, nil
}

// KVUser is the Valkey ACL user of a job (Spec 6.3). The controller makes
// it in step 4 of Spec 5.1.5.
type KVUser struct {
	Name     string // plb-job-<jobId>
	Password string // secret: only in RENOVATE_REDIS_URL of the env key
}

// Credentials are the tenant credentials of one job (Spec 5.5.1). The
// controller reads them at each dispatch.
type Credentials struct {
	// HostRules come from the credential providers (credprovider.Chain):
	// the tenant file, the files of the credential set of the repository
	// and the optional acr provider.
	HostRules []credprovider.HostRule
	// Secrets is the Renovate option secrets (tenants[].renovateSecretsFile).
	Secrets map[string]string
	// PrivateKey is privateKey (tenants[].privateKeyFile, EE-237).
	PrivateKey string
	// Npmrc is npmrc (tenants[].npmrcFile, EE-230).
	Npmrc string
	// JobEnv are the lines of tenants[].jobEnvFile (EE-231).
	JobEnv []config.EnvLine
}

// TenantCredentials makes the Credentials of a job from the tenant files
// that config.ReadTenantSecrets read and the rules of the credential
// providers. ts.HostRules is not read: credprovider.Static reads the same
// file, with the sources of the rules. ts can be nil.
func TenantCredentials(ts *config.TenantSecrets, hostRules []credprovider.HostRule) Credentials {
	c := Credentials{HostRules: hostRules}
	if ts != nil {
		c.Secrets = ts.Secrets
		c.PrivateKey = ts.PrivateKey.Value()
		c.Npmrc = ts.Npmrc.Value()
		c.JobEnv = ts.JobEnv
	}
	return c
}

// Job is the input of one job (Spec 5.1.5 steps 2 to 5).
type Job struct {
	ID              model.JobID
	Tenant          string          // tenants[].id
	Pool            string          // pools[].name
	SizeClass       model.SizeClass // s, m or l
	Repository      string          // "<org>/<repo>"
	Reason          model.Reason    // remediate adds layer 5
	CheckedBranches []string        // checkedBranches (EE-047)
	// RepositorySelection of the installation: "selected" or "all"
	// (sync.forkProcessing managed, Spec 4.3.3).
	RepositorySelection string
	// InstallationJobs is the number of active jobs of the installation,
	// with the new job: the divisor of the installation scope (Spec 6.7).
	InstallationJobs int
	// Platform holds the platform keys of the adapter (Spec 4.1.1).
	Platform platform.JobPlatformConfig
	// JobToken is the minted job token (Spec 5.5.2): config.json token.
	JobToken string
	// PresetToken and PresetRepositories: the preset token of Spec 5.5.8 and
	// the names it covers (PresetRepositories). Both empty without one.
	PresetToken        string
	PresetRepositories []string
	// JobAPIToken is the job API token (key job-token, Spec 5.2.5).
	JobAPIToken string
	// KV is the Valkey user of the job, or nil: then the env key has no
	// RENOVATE_REDIS_URL, and the CLI uses its file cache (Spec 6.8).
	KV *KVUser
	// CA is the PEM text of server.internalCaFile, read at each dispatch
	// (key ca.crt, ADR-027).
	CA []byte
	// Credentials are the tenant credentials (Spec 5.5.1).
	Credentials Credentials
}

// Files are the keys of the job Secret (I-01, Spec 5.2.5).
type Files struct {
	ConfigJSON []byte // config.json
	Env        []byte // env
	JobToken   []byte // job-token
	JobAPI     []byte // job-api
	CA         []byte // ca.crt
	Redact     []byte // redact
	// PresetToken is the key preset-token: empty when the job has no
	// preset token (Spec 5.5.8).
	PresetToken []byte
	// HostRuleValues are the computed host-rule values of config.json
	// (Spec 6.7) in the order of rateLimits.hostBudgets, for
	// plumbline_host_rule_value (Spec 10.4.5). Not a key of the Secret.
	HostRuleValues []HostRuleValue
}

// SecretData returns the keys of the job Secret: the six keys of each job,
// and the key preset-token when the job has a preset token (Spec 5.2.5).
func (f *Files) SecretData() map[string][]byte {
	out := map[string][]byte{
		KeyConfig: f.ConfigJSON, KeyEnv: f.Env, KeyJobToken: f.JobToken,
		KeyJobAPI: f.JobAPI, KeyCA: f.CA, KeyRedact: f.Redact,
	}
	if len(f.PresetToken) > 0 {
		out[KeyPresetToken] = f.PresetToken
	}
	return out
}

func (b *Builder) pool(name string) (*config.Pool, error) {
	for i := range b.cfg.Pools {
		if b.cfg.Pools[i].Name == name {
			return &b.cfg.Pools[i], nil
		}
	}
	return nil, fmt.Errorf("jobconfig: unknown pool %q", name)
}

func (b *Builder) tenant(id string) (*config.Tenant, error) {
	for i := range b.cfg.Tenants {
		if b.cfg.Tenants[i].ID == id {
			return &b.cfg.Tenants[i], nil
		}
	}
	return nil, fmt.Errorf("jobconfig: unknown tenant %q", id)
}

// CredentialSetFiles returns the hostRulesFiles of the strongest matching
// repository rule that has the key, or nil (Spec 6.3, Spec 9.2
// repositoryRules). The controller passes them to the credential providers
// (credprovider.Request.RuleFiles).
//
// Design choice: the files of that one rule add to the tenant file; they do
// not replace it (Spec 9.2: "More host-rule files with credentials").
func (b *Builder) CredentialSetFiles(repo string) []config.Path {
	return b.rules.Resolve(repo).HostRulesFiles
}

// KV access values of a job (Spec 6.3, "Read-only rules").
const (
	KVOff       = "off"
	KVReadOnly  = "ro"
	KVReadWrite = "rw"
)

// KVAccess returns the depot-kv access of a job of repo (Spec 6.3,
// "Read-only rules"; the first rule that matches wins): off if the pool
// has no depot-kv, read-only for an exec pool and for an untrusted tenant
// or repository, else the value of the pool. The controller makes no
// Valkey user for off.
func (b *Builder) KVAccess(poolName, tenantID, repo string) (string, error) {
	p, err := b.pool(poolName)
	if err != nil {
		return "", err
	}
	t, err := b.tenant(tenantID)
	if err != nil {
		return "", err
	}
	d := b.cfg.EffectiveDepot(*p)
	if d.KV == KVOff {
		return KVOff, nil
	}
	if p.IsExecPool() || t.TrustTier == "untrusted" {
		return KVReadOnly, nil
	}
	if b.rules.Resolve(repo).Untrusted {
		return KVReadOnly, nil
	}
	return d.KV, nil
}

// secretFunc gives the value that a secret value has in one form of the
// configuration: the value itself in a job, "redacted" in the Secret of a
// check Pod (Spec 5.16.4), and the source name for the pool checksum
// (Spec 5.16.2).
type secretFunc func(value, source string) any

func jobSecret(v, _ string) any { return v }

func redactedSecret(_, _ string) any { return Redacted }

func sourceSecret(_, source string) any { return source }

// hostRuleSecretKeys are the keys of a host rule that hold a credential:
// token and password (Spec 5.16.4), and the client TLS key httpsPrivateKey
// (Spec 11.4.2: the check Pod gets no host rule with a credential).
var hostRuleSecretKeys = []string{"token", "password", "httpsPrivateKey"}

// credentialRule renders one credential host rule with sec for its secret
// values (Spec 5.16.4: each token and password of a host rule; also
// httpsPrivateKey, see hostRuleSecretKeys).
func credentialRule(r credprovider.HostRule, sec secretFunc) map[string]any {
	m := r.Map()
	if r.Token != "" {
		m["token"] = sec(r.Token, r.Source+".token")
	}
	if r.Password != "" {
		m["password"] = sec(r.Password, r.Source+".password")
	}
	if v, ok := privateKeyText(m); ok {
		m["httpsPrivateKey"] = sec(v, r.Source+".httpsPrivateKey")
	}
	return m
}

// privateKeyText returns the httpsPrivateKey of a host rule as text.
//
// Design choice: config.ParseHostRules refuses a tenant httpsPrivateKey that
// is not a string (CHK-21), but the host rules of the platform adapter do
// not pass that check; such a value counts as its JSON text, so it never
// reaches a check Pod or the redact list unchanged.
func privateKeyText(m map[string]any) (string, bool) {
	v, ok := m["httpsPrivateKey"]
	if !ok || v == nil {
		return "", false
	}
	if s, isString := v.(string); isString {
		return s, s != ""
	}
	b, _ := json.Marshal(v) // a value decoded from JSON always encodes
	return string(b), true
}

// platformRules copies the host rules of the platform adapter (for example
// the github.com token on GHES, EE-007) with sec for each credential key.
func platformRules(rs []map[string]any, sec secretFunc) []map[string]any {
	out := make([]map[string]any, 0, len(rs))
	for i, r := range rs {
		m := deepCopy(r).(map[string]any)
		for _, k := range hostRuleSecretKeys {
			v, ok := m[k].(string)
			if k == "httpsPrivateKey" {
				v, ok = privateKeyText(m)
			}
			if ok && v != "" {
				m[k] = sec(v, fmt.Sprintf("platform.hostRules#%d.%s", i, k))
			}
		}
		out = append(out, m)
	}
	return out
}

// hostOf returns the host name of a URL setting.
func hostOf(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("jobconfig: %q has no host", raw)
	}
	return u.Hostname(), nil
}

// jobAPIBase is the value of the key job-api: server.jobApiUrl without a
// trailing slash (Spec 5.2.5). The wrapper appends the paths /job/v1/...
// to it (Spec 5.3.4), and the job API matches them exactly (Spec 7.5).
func jobAPIBase(u config.URL) string { return strings.TrimSuffix(string(u), "/") }

// mergeConfidenceEndpoint is the /mc/ path of depot-http (Spec 5.4.1,
// Spec 7.8): https://depot-http.plumbline.svc:8443/mc/ with the defaults.
func (b *Builder) mergeConfidenceEndpoint() string {
	return strings.TrimSuffix(string(b.cfg.Depot.HTTP.URL), "/") + "/mc/"
}

// assembly is the input of the merge of Spec 5.4.2 for one configuration.
type assembly struct {
	pool       *config.Pool
	userLayers []map[string]any // layers 3 to 5, in order
	// installationJobs is the divisor of the installation scope (Spec 6.7).
	installationJobs int
	mergeConfidence  bool
	sec              secretFunc
	fixed            map[string]any // layer 7 without hostRules
	// credentialRules are the fixed host rules before the internal hosts:
	// the tenant credentials, the preset rules and the platform rules.
	credentialRules []map[string]any
}

// assemble merges the layers 1 to 7 (Spec 5.4.2). The host rules of the
// layers 6 and 7 are the fixed host rules of Spec 5.4.4. They come last,
// in the order of the example of Spec 5.4.3 and of Spec 5.5.8: the tenant
// credentials, the preset rules, the platform rules, the two internal
// hosts, the governance rules and the Merge Confidence rule.
//
// Design choice: the rules of the platform adapter come after the preset
// rules; Spec 5.4.4 does not place them.
func (b *Builder) assemble(a assembly) (map[string]any, []HostRuleValue, error) {
	layers := []map[string]any{releaseDefaults(), a.pool.RenovateConfig}
	layers = append(layers, a.userLayers...)
	computed := map[string]any{}
	if a.mergeConfidence {
		computed["mergeConfidenceEndpoint"] = b.mergeConfidenceEndpoint()
		// Spec 5.4.1 (ADR-039, M5 Q-95): the list
		// depot.mergeConfidence.datasources, only with the endpoint
		// (FR-SUB-016, Spec 7.8 step 3).
		ds := make([]any, 0, len(b.cfg.Depot.MergeConfidence.Datasources))
		for _, d := range b.cfg.Depot.MergeConfidence.Datasources {
			ds = append(ds, d)
		}
		computed["mergeConfidenceDatasources"] = ds
	}
	layers = append(layers, computed, a.fixed)
	merged := Merge(layers...)

	depotHost, err := hostOf(string(b.cfg.Depot.HTTP.URL))
	if err != nil {
		return nil, nil, err
	}
	apiHost, err := hostOf(string(b.cfg.Server.JobAPIURL))
	if err != nil {
		return nil, nil, err
	}
	fixedRules := append([]map[string]any{}, a.credentialRules...)
	fixedRules = append(fixedRules,
		map[string]any{"matchHost": depotHost},
		map[string]any{"matchHost": apiHost},
	)
	govRules, values := governanceRules(b.cfg.RateLimits.HostBudgets, a.installationJobs, b.cfg.Limits.ClusterMaxJobs,
		config.FractionalRequestsPerSecond)
	fixedRules = append(fixedRules, govRules...)
	if a.mergeConfidence {
		fixedRules = append(fixedRules, map[string]any{
			"hostType":  "merge-confidence",
			"matchHost": b.mergeConfidenceEndpoint(),
			"token":     a.sec(b.cfg.Depot.MergeConfidence.PlaceholderToken, "depot.mergeConfidence.placeholderToken"),
		})
	}
	existing, _ := merged["hostRules"].([]any)
	merged["hostRules"] = MergeHostRules(existing, fixedRules)
	return merged, values, nil
}

// fixedInput is the job part of the fixed keys of Spec 5.4.1.
type fixedInput struct {
	pool            *config.Pool
	class           model.SizeClass
	platform        platform.JobPlatformConfig
	token           any
	repository      string
	forkProcessing  string
	checkedBranches []string
	domainID        string
	secrets         map[string]any // secrets, privateKey and npmrc of the tenant files
}

// fixedKeys returns layer 7 without the host rules (Spec 5.4.1).
func (b *Builder) fixedKeys(in fixedInput) (map[string]any, error) {
	if in.platform.Platform == "" || in.platform.Endpoint == "" {
		return nil, errors.New("jobconfig: the platform adapter gave no platform or endpoint")
	}
	class, ok := b.cfg.Limits.Classes[string(in.class)]
	if !ok {
		return nil, fmt.Errorf("jobconfig: unknown size class %q", in.class)
	}
	binarySource := "install"
	if in.pool.ImageVariant == "full" {
		binarySource = "global" // EE-071, ADR-007
	}
	// Spec 5.4.1: the controller does not trust job.checked_branches
	// (TM-22). It keeps the stored order, drops the items out of the bounds
	// of Spec 7.3.2 and keeps the first 100; an item out of bounds does not
	// fail the job, and an empty result is [].
	bounded := model.BoundCheckedBranches(in.checkedBranches)
	branches := make([]any, 0, len(bounded))
	for _, br := range bounded {
		branches = append(branches, br)
	}
	f := map[string]any{
		"platform":             in.platform.Platform,
		"endpoint":             in.platform.Endpoint,
		"token":                in.token,
		"repositories":         []any{in.repository},
		"autodiscover":         false,
		"forkProcessing":       in.forkProcessing,
		"checkedBranches":      branches,
		"baseDir":              BaseDir,
		"cacheDir":             CacheDir,
		"binarySource":         binarySource,
		"internalHostAccess":   "block",
		"exitCodeForErrors":    true,
		"reportType":           "file",
		"reportPath":           ReportPath,
		"repositoryCache":      "enabled",
		"repositoryCacheType":  "local",
		"redisPrefix":          "plb:" + in.domainID + ":",
		"cachePrivatePackages": true,
		"cacheHardTtlMinutes":  cacheHardTTLMinutes,
		"toolSettings":         map[string]any{"nodeMaxMemory": class.NodeMaxMemoryMiB},
		"prFooter":             PRFooter,
	}
	if in.platform.Username != "" {
		f["username"] = in.platform.Username
	}
	if in.platform.GitAuthor != "" {
		f["gitAuthor"] = in.platform.GitAuthor
	}
	if in.pool.DryRun == "full" {
		f["dryRun"] = "full"
	}
	for k, v := range in.secrets {
		f[k] = v
	}
	return f, nil
}

// tenantSecretKeys renders secrets, privateKey and npmrc (Spec 5.5.1) with
// sec. The sources are "<file path>#<key>" (Spec 5.16.2).
//
// Design choice: privateKey and npmrc are whole files; their source name has
// the config.json key after the #.
func tenantSecretKeys(t *config.Tenant, secrets map[string]string, privateKey, npmrc string, sec secretFunc, into map[string]any) {
	if len(secrets) > 0 {
		obj, _ := into["secrets"].(map[string]any)
		if obj == nil {
			obj = map[string]any{}
		}
		for k, v := range secrets {
			obj[k] = sec(v, string(t.RenovateSecretsFile)+"#"+k)
		}
		into["secrets"] = obj
	}
	if privateKey != "" {
		into["privateKey"] = sec(privateKey, string(t.PrivateKeyFile)+"#privateKey")
	}
	if npmrc != "" {
		into["npmrc"] = sec(npmrc, string(t.NpmrcFile)+"#npmrc")
	}
}

// presetRule is the host rule of one preset repository (Spec 5.5.8):
// matchHost is the endpoint of the job, then repos/<owner>/<repo>/.
func presetRule(endpoint, repo, token string) map[string]any {
	if !strings.HasSuffix(endpoint, "/") {
		endpoint += "/"
	}
	return map[string]any{
		"hostType":  "github",
		"matchHost": endpoint + "repos/" + repo + "/",
		"token":     token,
	}
}

// Build makes the job Secret keys of one job (Spec 5.2.4, Spec 5.2.5,
// Spec 5.4, Spec 5.5, Spec 6.8).
func (b *Builder) Build(j Job) (*Files, error) {
	if !j.ID.Valid() {
		return nil, fmt.Errorf("jobconfig: job ID %q is not valid", j.ID)
	}
	org, _, err := splitRepo(j.Repository)
	if err != nil {
		return nil, fmt.Errorf("jobconfig: %w", err)
	}
	if j.JobToken == "" || j.JobAPIToken == "" {
		return nil, errors.New("jobconfig: the job token and the job API token are required")
	}
	if len(j.CA) == 0 {
		return nil, errors.New("jobconfig: the internal CA (key ca.crt) is empty")
	}
	if (j.PresetToken == "") != (len(j.PresetRepositories) == 0) {
		return nil, errors.New("jobconfig: a preset token needs its repositories, and repositories need a token")
	}
	p, err := b.pool(j.Pool)
	if err != nil {
		return nil, err
	}
	t, err := b.tenant(j.Tenant)
	if err != nil {
		return nil, err
	}
	// Layer 4 (Spec 5.4.2): the matching rules, the weakest first, so the
	// strongest rule merges last and wins.
	user := []map[string]any{t.RenovateConfig}
	for _, r := range b.rules.Matching(j.Repository) {
		user = append(user, r.RenovateConfig)
	}
	if j.Reason == model.ReasonRemediate {
		user = append(user, remediateLayers(b.cfg, org)...)
	}

	cred := j.Credentials
	secretKeys := map[string]any{}
	tenantSecretKeys(t, cred.Secrets, cred.PrivateKey, cred.Npmrc, jobSecret, secretKeys)
	fixed, err := b.fixedKeys(fixedInput{
		pool:            p,
		class:           j.SizeClass,
		platform:        j.Platform,
		token:           j.JobToken,
		repository:      j.Repository,
		forkProcessing:  ForkProcessing(b.cfg.Sync.ForkProcessing, model.PlatformKind(b.cfg.Platform.Type), j.RepositorySelection),
		checkedBranches: j.CheckedBranches,
		domainID:        DomainID(t.ID, b.CredentialSetFiles(j.Repository)),
		secrets:         secretKeys,
	})
	if err != nil {
		return nil, err
	}
	var credRules []map[string]any
	for _, r := range staticHostRules(cred.HostRules) {
		credRules = append(credRules, credentialRule(r, jobSecret))
	}
	for _, repo := range j.PresetRepositories {
		credRules = append(credRules, presetRule(j.Platform.Endpoint, repo, j.PresetToken))
	}
	credRules = append(credRules, platformRules(j.Platform.HostRules, jobSecret)...)

	depot := b.cfg.EffectiveDepot(*p)
	merged, hostRuleValues, err := b.assemble(assembly{
		pool:             p,
		userLayers:       user,
		installationJobs: j.InstallationJobs,
		mergeConfidence:  depot.MergeConfidence && t.MergeConfidence,
		sec:              jobSecret,
		fixed:            fixed,
		credentialRules:  credRules,
	})
	if err != nil {
		return nil, err
	}
	configJSON, err := Canonical(merged)
	if err != nil {
		return nil, fmt.Errorf("jobconfig: config.json: %w", err)
	}
	env, err := b.envFile(j, p, depot, cred)
	if err != nil {
		return nil, fmt.Errorf("jobconfig: %w", err)
	}
	return &Files{
		ConfigJSON: configJSON,
		Env:        env,
		JobToken:   []byte(j.JobAPIToken),
		JobAPI:     []byte(jobAPIBase(b.cfg.Server.JobAPIURL)),
		CA:         append([]byte(nil), j.CA...),
		Redact:     redactList(j),
		// Spec 5.5.8: adoption finds the preset token in its own key, also
		// after a configuration change of presetRepositories.
		PresetToken: []byte(j.PresetToken),
		// Spec 6.7: the controller sets plumbline_host_rule_value from
		// these values after the build of each job.
		HostRuleValues: hostRuleValues,
	}, nil
}

// envFile makes the env key (I-01, Spec 5.2.4, Spec 5.2.5, Spec 6.8).
func (b *Builder) envFile(j Job, p *config.Pool, depot config.PoolDepot, cred Credentials) ([]byte, error) {
	var e envFile
	// Fixed lines (Spec 5.2.4). LOG_FILE_LEVEL=debug is fixed: the
	// statistics lines that the ingest reads are at debug (Spec 5.2.4).
	e.add("LOG_LEVEL", "info")
	e.add("LOG_FORMAT", "json")
	e.add("LOG_FILE", LogFile)
	e.add("LOG_FILE_LEVEL", "debug")
	e.add("LOG_CONTEXT", string(j.ID))
	e.add("RENOVATE_CONFIG_FILE", ConfigFile)

	// Depot lines behind the depot switches (Spec 6.8; M2).
	if j.KV != nil && depot.KV != KVOff {
		e.add("RENOVATE_REDIS_URL", (&url.URL{
			Scheme: "rediss",
			User:   url.UserPassword(j.KV.Name, j.KV.Password),
			Host:   b.cfg.Depot.KV.Address,
		}).String())
	}
	if depot.HTTP {
		base := strings.TrimSuffix(string(b.cfg.Depot.HTTP.URL), "/")
		n := 0
		for _, h := range b.cfg.Depot.HTTP.Hosts {
			if !h.Replace {
				continue
			}
			e.add(fmt.Sprintf("URL_REPLACE_%d_FROM", n), "https://"+h.Host+"/")
			e.add(fmt.Sprintf("URL_REPLACE_%d_TO", n), base+"/m/"+h.Host+"/")
			n++
		}
		e.add("OSV_OFFLINE_DATABASE_URL", base+"/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip")
	}
	// Outbound proxy of the pool (EE-012, Spec 6.8).
	if op := p.OutboundProxy; op != nil {
		if op.HTTPProxy != "" {
			e.add("HTTP_PROXY", op.HTTPProxy)
		}
		if op.HTTPSProxy != "" {
			e.add("HTTPS_PROXY", op.HTTPSProxy)
		}
		noProxy := []string{}
		if op.NoProxy != "" {
			noProxy = append(noProxy, op.NoProxy)
		}
		e.add("NO_PROXY", strings.Join(append(noProxy, ".svc", ".cluster.local"), ","))
		e.add("RENOVATE_X_YARN_PROXY", "1")
	}
	// Variable lines: the pool, the tenant file, the platform adapter.
	for _, k := range sortedNames(p.Env) {
		if err := checkVariableName("pools["+p.Name+"].env", k, true); err != nil {
			return nil, err
		}
		e.add(k, p.Env[k])
	}
	for _, l := range cred.JobEnv {
		if err := checkVariableName("tenants["+j.Tenant+"].jobEnvFile", l.Name, false); err != nil {
			return nil, err
		}
		e.add(l.Name, l.Value.Value())
	}
	for _, k := range sortedNames(j.Platform.Env) {
		if err := checkVariableName("platform adapter", k, false); err != nil {
			return nil, err
		}
		e.add(k, j.Platform.Env[k])
	}
	// Wrapper settings (Spec 5.2.5).
	e.add("PLUMBLINE_JOB_ID", string(j.ID))
	if depot.State {
		e.add("PLUMBLINE_REPO_CACHE_FILE", CacheDir+"/renovate/repository/"+j.Platform.Platform+"/"+j.Repository+".json")
		// Spec 6.2 steps 1 and 6: the restore timeout in seconds and the
		// number of tries of the upload (depot.state.restoreTimeout and
		// depot.state.uploadAttempts).
		e.add("PLUMBLINE_CACHE_RESTORE_TIMEOUT", strconv.FormatFloat(b.cfg.Depot.State.RestoreTimeout.Seconds(), 'f', -1, 64))
		e.add("PLUMBLINE_CACHE_UPLOAD_ATTEMPTS", strconv.Itoa(b.cfg.Depot.State.UploadAttempts))
	}
	e.add("PLUMBLINE_REPORT_FILE", ReportPath)
	e.add("PLUMBLINE_LOG_MAX_BYTES", strconv.FormatInt(b.cfg.Limits.Uploads.LogMaxBytes.Bytes(), 10))
	e.add("PLUMBLINE_REPORT_MAX_BYTES", strconv.FormatInt(b.cfg.Limits.Uploads.ReportMaxBytes.Bytes(), 10))
	e.add("PLUMBLINE_CACHE_MAX_BYTES", strconv.FormatInt(b.cfg.Depot.State.MaxBytes.Bytes(), 10))
	e.add("PLUMBLINE_DISK_WARN_THRESHOLD", strconv.Itoa(b.cfg.Limits.DiskUsage.WarnThresholdPercent))
	e.add("PLUMBLINE_DISK_FILTERS", strings.Join(b.cfg.Limits.DiskUsage.Filter, " "))
	return e.bytes()
}

func sortedNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// redactList is the key redact (Spec 5.2.4, Spec 5.2.5): the exact secret
// values of the job, one for each line, in this order: the job token, the
// preset token, the Valkey password, the job API token and each secret
// value of the tenant.
//
// Design choice: a value with line breaks (a PEM privateKey, an npmrc file)
// gives one line for each of its lines, because the wrapper reads one value
// for each line. Empty lines and repeated values are left out.
func redactList(j Job) []byte {
	var vals []string
	vals = append(vals, j.JobToken, j.PresetToken)
	if j.KV != nil {
		vals = append(vals, j.KV.Password)
	}
	vals = append(vals, j.JobAPIToken)
	c := j.Credentials
	for _, r := range c.HostRules {
		vals = append(vals, r.Token, r.Password)
		if v, ok := privateKeyText(r.Extra); ok {
			vals = append(vals, v)
		}
	}
	for _, r := range j.Platform.HostRules {
		for _, k := range []string{"token", "password"} {
			if v, ok := r[k].(string); ok {
				vals = append(vals, v)
			}
		}
		if v, ok := privateKeyText(r); ok {
			vals = append(vals, v)
		}
	}
	for _, k := range sortedNames(c.Secrets) {
		vals = append(vals, c.Secrets[k])
	}
	vals = append(vals, c.PrivateKey, c.Npmrc)
	for _, l := range c.JobEnv {
		vals = append(vals, l.Value.Value())
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, v := range vals {
		for _, line := range strings.Split(v, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line == "" || seen[line] {
				continue
			}
			seen[line] = true
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return []byte(b.String())
}
