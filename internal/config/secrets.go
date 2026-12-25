package config

import (
	"bufio"
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"strings"
)

// Secret is the content of one secret file. It never prints its value:
// String, GoString and MarshalJSON give "[redacted]" (Spec 9.3: "It never
// logs the content").
type Secret struct{ value string }

// NewSecret wraps a value, for tests and for callers that read a file again.
func NewSecret(v string) Secret { return Secret{value: v} }

// Value returns the secret value.
func (s Secret) Value() string { return s.value }

// IsZero reports an absent secret.
func (s Secret) IsZero() bool { return s.value == "" }

// Lines returns the lines of a file of one or two lines (Spec 9.3).
func (s Secret) Lines() []string {
	if s.value == "" {
		return nil
	}
	return strings.Split(s.value, "\n")
}

func (s Secret) String() string               { return "[redacted]" }
func (s Secret) GoString() string             { return "config.Secret([redacted])" }
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

// Secrets holds the secret files of the role (Spec 9.3). A field of another
// role is zero.
type Secrets struct {
	GitHubAppKey            *rsa.PrivateKey // controller
	WebhookSecret           Secret          // webhook
	APIServerSecret         Secret          // api; zero: the scheme is off (Spec 8.2)
	SessionKey              Secret          // api, with a UI mode
	EncryptionKey           Secret          // api, with a UI mode; one or two lines
	OIDCClientSecret        Secret          // api, mode oidc
	GitHubOAuthClientSecret Secret          // api, mode github or the account link
	ValkeyAdminPassword     Secret          // controller, depot.kv.enabled
	DepotHTTPAdminToken     Secret          // api and depot-http; one or two lines
	MergeConfidenceKey      Secret          // depot-http, depot.mergeConfidence.enabled
	S3AccessKeyID           Secret          // api, logStore.type s3
	S3SecretAccessKey       Secret          // api, logStore.type s3
	EventsHTTPHMACSecret    Secret          // api, events sink http
	Kafka                   KafkaSecrets    // api, events sink kafka (Spec 7.9; resolved in the api role)
	GitHubComToken          Secret          // controller, M7
	GitLabPAT               Secret          // controller, M7
	BitbucketPAT            Secret          // controller, M7
	WebhookAdminToken       Secret          // controller, M7
	// Tenants holds the tenant files, by tenant ID (controller). The
	// controller reads the files again at each dispatch (Spec 9.3).
	Tenants map[string]*TenantSecrets
	// RuleHostRules holds the host rules of repositoryRules[].hostRulesFiles,
	// by rule index (controller).
	RuleHostRules map[int][]HostRule
}

// fileError gives the reason of a failed read without the Go wrapper.
func fileError(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// readSecretFile reads one secret file: it removes one final line break and
// refuses an empty file (Spec 9.3). The error never holds the content.
func readSecretFile(readFile func(string) ([]byte, error), path string) (string, error) {
	if path == "" {
		return "", errors.New("no file is configured")
	}
	data, err := readFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %s", path, fileError(err))
	}
	s := string(data)
	if strings.HasSuffix(s, "\n") {
		s = strings.TrimSuffix(s, "\n")
		s = strings.TrimSuffix(s, "\r")
	}
	if s == "" {
		return "", fmt.Errorf("the file %s is empty", path)
	}
	return s, nil
}

// splitSecretLines checks a file of one or two lines (Spec 9.3) and returns
// the lines.
func splitSecretLines(s string, maxLines int) ([]string, error) {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) > maxLines {
		return nil, fmt.Errorf("has %d lines; at most %d", len(lines), maxLines)
	}
	for i, l := range lines {
		if l == "" {
			return nil, fmt.Errorf("line %d is empty", i+1)
		}
	}
	return lines, nil
}

var hex64Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// ParsePrivateKey accepts PKCS#1 ("RSA PRIVATE KEY", what GitHub issues) and
// PKCS#8 ("PRIVATE KEY") PEM blocks (prototype:internal/config/config.go:
// L174-L193; Spec 9.2 github.appKeyFile).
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

var gheCloudRe = regexp.MustCompile(`(?i)^api\.(.+\.ghe\.com)$`)

// DeriveGitHost maps a GitHub API URL to its git host
// (prototype:internal/config/config.go:L152-L172; Spec 9.2 platform.webUrl):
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

// HostRule is one Renovate host rule of a tenant file (Spec 9.2
// tenants[].hostRulesFile). Fields keeps all keys of the rule; the typed
// fields are the credentials that CHK-21 checks (Spec 9.8: each token,
// password and httpsPrivateKey of a host rule).
type HostRule struct {
	Fields          map[string]any
	Token           string
	Password        string
	HTTPSPrivateKey string
}

// ParseHostRules is the strict JSON check of host rules: strict JSON (no
// JSON5), an array, each item an object (prototype:internal/config/
// config.go:L384-L392; Spec 2.8.3). The credentials token, password and
// httpsPrivateKey and the keys username, matchHost and hostType must be
// strings (CHK-21 checks the length of each credential). The error never
// holds a value.
func ParseHostRules(data []byte) ([]HostRule, error) {
	var v any
	if err := strictJSON(data, &v); err != nil {
		return nil, errors.New("is not valid JSON (strict JSON required here, JSON5 is not supported)")
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, errors.New("must be a JSON array")
	}
	out := make([]HostRule, 0, len(arr))
	for i, item := range arr {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("item %d must be a JSON object", i)
		}
		r := HostRule{Fields: obj}
		for _, k := range []string{"token", "password", "httpsPrivateKey", "username", "matchHost", "hostType"} {
			if val, ok := obj[k]; ok {
				if _, isString := val.(string); !isString {
					return nil, fmt.Errorf("item %d: %s must be a string", i, k)
				}
			}
		}
		r.Token, _ = obj["token"].(string)
		r.Password, _ = obj["password"].(string)
		r.HTTPSPrivateKey, _ = obj["httpsPrivateKey"].(string)
		out = append(out, r)
	}
	return out, nil
}

// TenantSecrets holds the tenant files of one tenant (Spec 9.2 tenants[],
// Spec 9.3 "Tenant files"). A field of a file that the tenant does not set
// is zero.
type TenantSecrets struct {
	HostRules []HostRule
	// Secrets is the JSON object for the Renovate option secrets.
	Secrets    map[string]string
	PrivateKey Secret
	Npmrc      Secret
	// JobEnv holds the KEY=VALUE lines of jobEnvFile, in file order.
	JobEnv []EnvLine
}

// EnvLine is one KEY=VALUE line of a job env file.
type EnvLine struct {
	Name  string
	Value Secret
}

// ReadTenantSecrets reads and checks the files of one tenant. The
// controller calls it at start (CHK-03, CHK-21) and again at each dispatch
// (Spec 9.3, Spec 5.5.1). The problems name the key paths; base is the path
// of the tenant, for example "tenants[0]".
func ReadTenantSecrets(t Tenant, base string, readFile func(string) ([]byte, error)) (*TenantSecrets, []Problem) {
	var problems []Problem
	fail := func(key, format string, args ...any) {
		problems = append(problems, Problem{Path: joinPath(base, key), Message: fmt.Sprintf(format, args...)})
	}
	out := &TenantSecrets{}
	if t.HostRulesFile != "" {
		if s, err := readSecretFile(readFile, string(t.HostRulesFile)); err != nil {
			fail("hostRulesFile", "%v", err)
		} else if rules, err := ParseHostRules([]byte(s)); err != nil {
			fail("hostRulesFile", "%s %v", t.HostRulesFile, err)
		} else {
			out.HostRules = rules
		}
	}
	if t.RenovateSecretsFile != "" {
		if s, err := readSecretFile(readFile, string(t.RenovateSecretsFile)); err != nil {
			fail("renovateSecretsFile", "%v", err)
		} else {
			var m map[string]string
			if err := strictJSON([]byte(s), &m); err != nil || m == nil {
				fail("renovateSecretsFile", "%s must be a strict JSON object of string values", t.RenovateSecretsFile)
			} else {
				out.Secrets = m
			}
		}
	}
	if t.PrivateKeyFile != "" {
		if s, err := readSecretFile(readFile, string(t.PrivateKeyFile)); err != nil {
			fail("privateKeyFile", "%v", err)
		} else {
			out.PrivateKey = NewSecret(s)
		}
	}
	if t.NpmrcFile != "" {
		if s, err := readSecretFile(readFile, string(t.NpmrcFile)); err != nil {
			fail("npmrcFile", "%v", err)
		} else {
			out.Npmrc = NewSecret(s)
		}
	}
	if t.JobEnvFile != "" {
		if s, err := readSecretFile(readFile, string(t.JobEnvFile)); err != nil {
			fail("jobEnvFile", "%v", err)
		} else {
			lines, errs := parseJobEnv(s)
			for _, e := range errs {
				fail("jobEnvFile", "%s %s", t.JobEnvFile, e)
			}
			out.JobEnv = lines
		}
	}
	return out, problems
}

// readRuleHostRules reads repositoryRules[].hostRulesFiles (Spec 9.2).
func readRuleHostRules(path Path, readFile func(string) ([]byte, error)) ([]HostRule, error) {
	s, err := readSecretFile(readFile, string(path))
	if err != nil {
		return nil, err
	}
	rules, err := ParseHostRules([]byte(s))
	if err != nil {
		return nil, fmt.Errorf("%s %v", path, err)
	}
	return rules, nil
}

var envNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// parseJobEnv reads KEY=VALUE lines. Only the names PIP_INDEX_URL and
// RENOVATE_X_* are allowed, without the refused names (Spec 9.2
// tenants[].jobEnvFile, EE-231). Empty lines and # comments are skipped.
// (Design choice: the comment form; Spec 9.2 names only KEY=VALUE lines.)
func parseJobEnv(s string) ([]EnvLine, []string) {
	var out []EnvLine
	var errs []string
	sc := bufio.NewScanner(bytes.NewReader([]byte(s)))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSuffix(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || !envNameRe.MatchString(name) {
			errs = append(errs, fmt.Sprintf("line %d: must have the form NAME=VALUE", n))
			continue
		}
		if err := CheckJobEnvName(name, false); err != nil {
			errs = append(errs, fmt.Sprintf("line %d: %v", n, err))
			continue
		}
		out = append(out, EnvLine{Name: name, Value: NewSecret(value)})
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, err.Error())
	}
	return out, errs
}

// refusedRenovateXNames are the RENOVATE_X_* names that Plumbline refuses
// in pools[].env and tenants[].jobEnvFile (Spec 9.2): the two names that the
// image and the controller set, and the names that the pinned CLI converts
// to configuration options (renovate/lib/workers/global/config/parse/
// env.ts:L159-L189).
var refusedRenovateXNames = []string{
	"RENOVATE_X_EXEC_GPID_HANDLE",
	"RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL",
	"RENOVATE_X_AUTODISCOVER_REPO_SORT",
	"RENOVATE_X_AUTODISCOVER_REPO_ORDER",
	"RENOVATE_X_DOCKER_MAX_PAGES",
	"RENOVATE_X_DELETE_CONFIG_FILE",
	"RENOVATE_X_S3_ENDPOINT",
	"RENOVATE_X_S3_PATH_STYLE",
	"RENOVATE_X_MERGE_CONFIDENCE_SUPPORTED_DATASOURCES",
	"RENOVATE_X_REPO_CACHE_FORCE_LOCAL",
}

// CheckJobEnvName applies the name allowlist of Spec 9.2 to a variable line
// of the job: pool is true for pools[].env, which also allows the Node.js
// names (I-01, EE-070, ADR-033); false is the rule of
// tenants[].jobEnvFile. The load and the job configuration builder both
// use it.
func CheckJobEnvName(name string, pool bool) error {
	if contains(refusedRenovateXNames, name) {
		return fmt.Errorf("the name %s is refused (Spec 9.2)", name)
	}
	if strings.HasPrefix(name, "RENOVATE_X_") {
		// The wrapper exports only RENOVATE_X_[A-Z0-9_]+ and stops a job
		// with exit code 80 for any other name (Spec 5.3.3).
		if !IsWrapperEnvName(name) {
			return fmt.Errorf("the name %s does not have the form RENOVATE_X_[A-Z0-9_]+ of the wrapper allowlist (Spec 5.3.3)", name)
		}
		return nil
	}
	if name == "PIP_INDEX_URL" {
		return nil
	}
	if pool && (name == "NODE_OPTIONS" || name == "RENOVATE_NODE_OPTIONS" || name == "RENOVATE_NODE_ARGS") {
		return nil
	}
	if pool {
		return fmt.Errorf("the name %s is not on the allowlist: RENOVATE_X_*, NODE_OPTIONS, RENOVATE_NODE_OPTIONS, RENOVATE_NODE_ARGS, PIP_INDEX_URL", name)
	}
	return fmt.Errorf("the name %s is not on the allowlist: PIP_INDEX_URL, RENOVATE_X_*", name)
}

// Secret implements json.Marshaler, so a JSON form never holds a value.
var _ json.Marshaler = Secret{}
