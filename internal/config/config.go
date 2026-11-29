// Package config loads and validates orchestrator configuration from the
// environment.
package config

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Azure struct {
	ClientID           string
	TenantID           string
	FederatedTokenFile string
	AuthorityHost      string
}

// RegistryCredential is one statically configured container registry
// (REGISTRY_<N>_HOST / _USERNAME / _PASSWORD / _HOST_TYPE, N in 1..99, gaps
// allowed), injected into renovate as a hostRule alongside the ACR
// workload-identity rules.
type RegistryCredential struct {
	Host     string
	Username string
	Password string
	HostType string
}

// registryIndexMax bounds the REGISTRY_<N>_* probe: Load only sees a
// getenv function, so groups are discovered by probing indices.
const registryIndexMax = 99

func loadRegistries(getenv func(string) string, acrRegistries []string, problems *[]string) []RegistryCredential {
	acrHosts := map[string]bool{}
	for _, h := range acrRegistries {
		acrHosts[strings.ToLower(h)] = true
	}
	seen := map[string]int{}
	var out []RegistryCredential
	for n := 1; n <= registryIndexMax; n++ {
		prefix := fmt.Sprintf("REGISTRY_%d_", n)
		cred := RegistryCredential{
			Host:     strings.TrimSpace(getenv(prefix + "HOST")),
			Username: getenv(prefix + "USERNAME"),
			Password: getenv(prefix + "PASSWORD"),
			HostType: strings.TrimSpace(getenv(prefix + "HOST_TYPE")),
		}
		if cred.Host == "" && cred.Username == "" && cred.Password == "" && cred.HostType == "" {
			continue
		}
		switch {
		case cred.Host == "":
			*problems = append(*problems, prefix+"HOST is required when other "+prefix+"* variables are set")
			continue
		case cred.Password == "":
			*problems = append(*problems, prefix+"PASSWORD is required")
			continue
		}
		host := strings.ToLower(cred.Host)
		if prev, dup := seen[host]; dup {
			*problems = append(*problems, fmt.Sprintf("%sHOST duplicates REGISTRY_%d_HOST (%s)", prefix, prev, cred.Host))
			continue
		}
		if acrHosts[host] {
			*problems = append(*problems, fmt.Sprintf(
				"%sHOST (%s) is also listed in ACR_REGISTRIES — configure each registry with exactly one credential source", prefix, cred.Host))
			continue
		}
		seen[host] = n
		out = append(out, cred)
	}
	// Out-of-range indices must fail fast, not silently resolve anonymously
	// (0 is the classic off-by-one; 100 is where a generated sequence
	// overflows the probe window).
	for _, n := range []int{0, registryIndexMax + 1} {
		prefix := fmt.Sprintf("REGISTRY_%d_", n)
		for _, suffix := range []string{"HOST", "USERNAME", "PASSWORD", "HOST_TYPE"} {
			if getenv(prefix+suffix) != "" {
				*problems = append(*problems, fmt.Sprintf(
					"%s%s is out of range — REGISTRY_<N>_* indices must be 1-%d", prefix, suffix, registryIndexMax))
				break
			}
		}
	}
	return out
}

// DB configures optional PostgreSQL job persistence. Enabled when either
// DATABASE_URL or PGHOST is set; with an empty URL the pgx driver reads the
// standard PG* environment variables (PGHOST, PGPORT, PGDATABASE, PGUSER,
// PGPASSWORD, PGSSLMODE, PGSSLROOTCERT, ...) directly.
type DB struct {
	Enabled       bool
	URL           string
	RetentionDays int // job history retention; 0 = keep forever
}

type Config struct {
	GithubAPIURL  string
	GitHost       string
	AppID         string
	PrivateKey    *rsa.PrivateKey
	WebhookSecret string

	ACRRegistries []string
	ACRAuthStrict bool
	ACRTokenScope string // AAD scope for the ACR token exchange (cloud-dependent)
	Azure         Azure
	Registries    []RegistryCredential
	DB            DB

	Port             int
	Concurrency      int
	ScheduleEvery    time.Duration // 0 = internal scheduler disabled
	RunFullOnStartup bool
	TriggerToken     string
	// PushTrigger: which default-branch pushes start a run — "config"
	// (Renovate config files only), "package-files" (config + known
	// package/lock/manifest files, the default), or "any".
	// PushTriggerPatterns are user additions (globs; see internal/hook).
	PushTrigger         string
	PushTriggerPatterns []string
	// WebhookBranchPrefixes: branch-name prefixes Renovate owns.
	// WEBHOOK_BRANCH_PREFIXES values extend the built-in "renovate/" default;
	// the sole literal "none" disables. Human pushes and — per CheckTrigger —
	// CI results on these branches start a run.
	WebhookBranchPrefixes []string
	// CheckTrigger: "renovate-branches" (default; successful check suites /
	// commit statuses on a Renovate branch start a run, for prompt automerge)
	// or "off".
	CheckTrigger  string
	JobTimeout    time.Duration // 0 = no per-run timeout
	ShutdownGrace time.Duration

	BaseDir        string
	RenovateBinary string
	LogLevel       string
	LogFormat      string
}

var gheCloudRe = regexp.MustCompile(`(?i)^api\.(.+\.ghe\.com)$`)

// DeriveGitHost maps a GitHub API URL to its git host:
//
//	https://api.github.com            -> github.com
//	https://api.acme.ghe.com          -> acme.ghe.com  (GHE Cloud, data residency)
//	https://github.example.com/api/v3 -> github.example.com  (GHES)
func DeriveGitHost(apiURL string) (string, error) {
	u, err := url.Parse(apiURL)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("not a valid URL: %s", apiURL)
	}
	host := u.Hostname()
	if host == "api.github.com" {
		return "github.com", nil
	}
	if m := gheCloudRe.FindStringSubmatch(host); m != nil {
		return m[1], nil
	}
	return host, nil
}

// ParsePrivateKey accepts PKCS#1 ("RSA PRIVATE KEY", what GitHub issues) and
// PKCS#8 ("PRIVATE KEY") PEM blocks.
func ParsePrivateKey(pemData []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemData)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("not a PKCS#1 or PKCS#8 private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an RSA key")
	}
	return key, nil
}

func parseList(v string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseCommaList splits on commas and newlines only (unlike parseList) so
// values that may legitimately contain spaces survive intact.
func parseCommaList(v string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == '\n'
	}) {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseBool(v string, fallback bool) bool {
	if v == "" {
		return fallback
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// Load reads configuration via getenv (use os.Getenv in production).
func Load(getenv func(string) string) (*Config, error) {
	var problems []string

	appID := strings.TrimSpace(getenv("GITHUB_APP_ID"))
	if appID == "" {
		problems = append(problems, "GITHUB_APP_ID is required")
	}

	keyPEM := getenv("GITHUB_APP_PRIVATE_KEY")
	if keyPEM == "" {
		if path := getenv("GITHUB_APP_PRIVATE_KEY_PATH"); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				problems = append(problems, fmt.Sprintf("cannot read GITHUB_APP_PRIVATE_KEY_PATH (%s): %v", path, err))
			} else {
				keyPEM = string(data)
			}
		}
	}
	var privateKey *rsa.PrivateKey
	if keyPEM == "" {
		problems = append(problems, "one of GITHUB_APP_PRIVATE_KEY or GITHUB_APP_PRIVATE_KEY_PATH is required")
	} else {
		key, err := ParsePrivateKey([]byte(keyPEM))
		if err != nil {
			problems = append(problems, fmt.Sprintf("GITHUB_APP_PRIVATE_KEY: %v", err))
		} else {
			privateKey = key
		}
	}

	apiURL := strings.TrimRight(strings.TrimSpace(getenv("GITHUB_API_URL")), "/")
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	gitHost, err := DeriveGitHost(apiURL)
	if err != nil {
		problems = append(problems, fmt.Sprintf("GITHUB_API_URL: %v", err))
	}

	webhookSecret := getenv("GITHUB_WEBHOOK_SECRET")
	if webhookSecret == "" {
		problems = append(problems, "GITHUB_WEBHOOK_SECRET is required")
	}

	registries := parseList(getenv("ACR_REGISTRIES"))
	staticRegistries := loadRegistries(getenv, registries, &problems)
	azure := Azure{
		ClientID:           getenv("AZURE_CLIENT_ID"),
		TenantID:           getenv("AZURE_TENANT_ID"),
		FederatedTokenFile: getenv("AZURE_FEDERATED_TOKEN_FILE"),
		AuthorityHost:      strings.TrimRight(getenv("AZURE_AUTHORITY_HOST"), "/"),
	}
	if azure.AuthorityHost == "" {
		azure.AuthorityHost = "https://login.microsoftonline.com"
	}
	// AAD scope for the ACR token exchange; empty falls back to the
	// public-cloud default in the acr package. Sovereign clouds need a
	// different value (see values.yaml / README). The v2 token endpoint wants
	// a scope, so a bare audience (as Azure SDK docs list them) gets
	// "/.default" appended.
	acrScope := strings.TrimRight(strings.TrimSpace(getenv("ACR_TOKEN_SCOPE")), "/")
	if acrScope != "" && !strings.HasSuffix(acrScope, "/.default") {
		acrScope += "/.default"
	}
	if len(registries) > 0 {
		for name, val := range map[string]string{
			"AZURE_CLIENT_ID":            azure.ClientID,
			"AZURE_TENANT_ID":            azure.TenantID,
			"AZURE_FEDERATED_TOKEN_FILE": azure.FederatedTokenFile,
		} {
			if val == "" {
				problems = append(problems, fmt.Sprintf(
					"ACR_REGISTRIES is set but %s is missing — is the pod running with the azure.workload.identity/use=true label and an annotated service account?", name))
			}
		}
	}

	// Push filtering: PUSH_TRIGGER wins; the legacy TRIGGER_ON_ANY_PUSH=true
	// maps to "any". Unset means "package-files" (Mend-CE-like reaction to
	// merged dependency changes).
	pushTrigger := strings.TrimSpace(getenv("PUSH_TRIGGER"))
	switch pushTrigger {
	case "":
		if parseBool(getenv("TRIGGER_ON_ANY_PUSH"), false) {
			pushTrigger = "any"
		} else {
			pushTrigger = "package-files"
		}
	case "config", "package-files", "any":
	default:
		problems = append(problems, fmt.Sprintf(
			"PUSH_TRIGGER must be one of config|package-files|any, got %q", pushTrigger))
	}
	// Comma/newline separators only — globs may legitimately contain spaces
	// ("My App/*.lock"), so the whitespace-splitting parseList would mangle
	// them silently.
	pushPatterns := parseCommaList(getenv("PUSH_TRIGGER_EXTRA_PATTERNS"))
	for _, p := range pushPatterns {
		if strings.Contains(p, "**") {
			problems = append(problems, fmt.Sprintf(
				"PUSH_TRIGGER_EXTRA_PATTERNS: %q — '**' is not supported; a pattern without '/' already matches at any depth", p))
		} else if _, err := path.Match(p, "probe"); err != nil {
			problems = append(problems, fmt.Sprintf("PUSH_TRIGGER_EXTRA_PATTERNS: %q is not a valid glob", p))
		}
	}

	// Branches Renovate owns, as plain name prefixes. User values EXTEND the
	// built-in "renovate/" default rather than replacing it (like Mend CE's
	// MEND_RNV_WEBHOOK_BRANCH_PREFIXES) — a replaced default would silently
	// drop coverage of standard renovate branches, and an unused extra prefix
	// is inert. The sole literal "none" disables branch-prefix triggers;
	// mixing it with real prefixes is ambiguous and fails fast.
	branchPrefixes := []string{"renovate/"}
	userPrefixes := parseCommaList(getenv("WEBHOOK_BRANCH_PREFIXES"))
	hasNone := false
	for _, p := range userPrefixes {
		if strings.EqualFold(p, "none") {
			hasNone = true
		}
	}
	switch {
	case hasNone && len(userPrefixes) > 1:
		problems = append(problems, `WEBHOOK_BRANCH_PREFIXES: "none" cannot be combined with other prefixes`)
	case hasNone:
		branchPrefixes = nil
	default:
		for _, p := range userPrefixes {
			if !slices.Contains(branchPrefixes, p) {
				branchPrefixes = append(branchPrefixes, p)
			}
		}
	}

	checkTrigger := strings.TrimSpace(getenv("CHECK_TRIGGER"))
	switch checkTrigger {
	case "":
		checkTrigger = "renovate-branches"
	case "renovate-branches", "off":
	default:
		problems = append(problems, fmt.Sprintf(
			"CHECK_TRIGGER must be one of renovate-branches|off, got %q", checkTrigger))
	}
	// Explicitly contradictory: check triggers match on branch prefixes, so
	// asking for them with prefixes disabled is dead configuration.
	if len(branchPrefixes) == 0 && strings.TrimSpace(getenv("CHECK_TRIGGER")) == "renovate-branches" {
		problems = append(problems,
			"CHECK_TRIGGER=renovate-branches cannot work with WEBHOOK_BRANCH_PREFIXES=none (check triggers match on branch prefixes)")
	}

	// Fail fast instead of Renovate (or our merge step) silently discarding it.
	if hr := getenv("RENOVATE_HOST_RULES"); hr != "" {
		var v any
		if err := json.Unmarshal([]byte(hr), &v); err != nil {
			problems = append(problems, "RENOVATE_HOST_RULES is not valid JSON (strict JSON required here, JSON5 is not supported)")
		} else if _, ok := v.([]any); !ok {
			problems = append(problems, "RENOVATE_HOST_RULES must be a JSON array")
		}
	}

	// Malformed numbers are configuration errors, not silent fallbacks
	// (SCHEDULE_EVERY_MINUTES="1h" silently becoming 0 would disable the
	// scheduler without a trace).
	parseIntStrict := func(name string, fallback int) int {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return fallback
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s must be an integer, got %q", name, v))
			return fallback
		}
		return n
	}
	port := parseIntStrict("PORT", 8080)
	concurrency := parseIntStrict("WORKER_CONCURRENCY", 2)
	scheduleEveryMinutes := parseIntStrict("SCHEDULE_EVERY_MINUTES", 0)
	jobTimeoutMinutes := parseIntStrict("JOB_TIMEOUT_MINUTES", 120)
	shutdownGraceSeconds := parseIntStrict("SHUTDOWN_GRACE_SECONDS", 570)
	retentionDays := parseIntStrict("JOB_HISTORY_RETENTION_DAYS", 30)

	db := DB{
		URL:           strings.TrimSpace(getenv("DATABASE_URL")),
		RetentionDays: max(0, retentionDays),
	}
	db.Enabled = db.URL != "" || strings.TrimSpace(getenv("PGHOST")) != ""

	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}

	baseDir := strings.TrimRight(getenv("RENOVATE_BASE_DIR"), "/")
	if baseDir == "" {
		baseDir = "/tmp/renovate"
	}
	renovateBinary := getenv("RENOVATE_BINARY")
	if renovateBinary == "" {
		renovateBinary = "renovate"
	}
	logLevel := getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}
	logFormat := "json"
	if getenv("LOG_FORMAT") == "pretty" {
		logFormat = "pretty"
	}

	return &Config{
		GithubAPIURL:          apiURL,
		GitHost:               gitHost,
		AppID:                 appID,
		PrivateKey:            privateKey,
		WebhookSecret:         webhookSecret,
		ACRRegistries:         registries,
		ACRAuthStrict:         parseBool(getenv("ACR_AUTH_STRICT"), false),
		ACRTokenScope:         acrScope,
		Azure:                 azure,
		Registries:            staticRegistries,
		DB:                    db,
		Port:                  port,
		Concurrency:           max(1, concurrency),
		ScheduleEvery:         time.Duration(max(0, scheduleEveryMinutes)) * time.Minute,
		RunFullOnStartup:      parseBool(getenv("RUN_FULL_ON_STARTUP"), false),
		TriggerToken:          getenv("TRIGGER_TOKEN"),
		PushTrigger:           pushTrigger,
		PushTriggerPatterns:   pushPatterns,
		WebhookBranchPrefixes: branchPrefixes,
		CheckTrigger:          checkTrigger,
		JobTimeout:            time.Duration(max(0, jobTimeoutMinutes)) * time.Minute,
		ShutdownGrace:         time.Duration(max(0, shutdownGraceSeconds)) * time.Second,
		BaseDir:               baseDir,
		RenovateBinary:        renovateBinary,
		LogLevel:              logLevel,
		LogFormat:             logFormat,
	}, nil
}
