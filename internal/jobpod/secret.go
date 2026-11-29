package jobpod

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Keys of the job Secret (Spec 5.2.5, contract I-01).
const (
	KeyConfig   = "config.json"
	KeyEnv      = "env"
	KeyJobToken = "job-token"
	KeyJobAPI   = "job-api"
	KeyCA       = "ca.crt"
	KeyRedact   = "redact"
)

// The name patterns of the wrapper (Spec 5.3.4, EXPORT_RE and SETTING_RE). A
// line with any other name stops the job with exit code 80 (Spec 5.3.3), so
// the builder refuses it first.
var (
	wrapperExportRe  = regexp.MustCompile(`^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$`)
	wrapperSettingRe = regexp.MustCompile(`^PLUMBLINE_(JOB_ID|REPO_CACHE_FILE|REPORT_FILE|LOG_MAX_BYTES|REPORT_MAX_BYTES|CACHE_MAX_BYTES|DISK_WARN_THRESHOLD|DISK_FILTERS)$`)
)

// EnvVar is one KEY=VALUE line of the Secret key env (Spec 5.2.5).
type EnvVar struct {
	Name  string
	Value string
}

// JobEnv is the input of the lines of the Secret key env (Spec 5.2.4, Spec 5.2.5).
type JobEnv struct {
	JobID      string
	Repository string // <org>/<repo>
	// RedisURL is RENOVATE_REDIS_URL with the Valkey user of the job
	// (Spec 6.3). Design choice: an empty value leaves out the line, for a
	// pool with depot.kv off (Spec 6.8).
	RedisURL string
	// Depot holds the URL_REPLACE_* and OSV_OFFLINE_* lines of Spec 6.8, in
	// their order.
	Depot []EnvVar
	// Extra holds the lines of pools[].env and of pools[].outboundProxy
	// (Spec 9.2, EE-012). Design choice: they follow the depot lines and
	// come before the PLUMBLINE_* lines.
	Extra []EnvVar
	// RepoCache is pools[].depot.state: without it the line
	// PLUMBLINE_REPO_CACHE_FILE is left out (Spec 5.2.5).
	RepoCache bool

	LogMaxBytes       int64    // limits.uploads.logMaxBytes
	ReportMaxBytes    int64    // limits.uploads.reportMaxBytes
	CacheMaxBytes     int64    // depot.state.maxBytes
	DiskWarnThreshold int      // limits.diskUsage.warnThresholdPercent
	DiskFilters       []string // limits.diskUsage.filter
}

// Lines returns the lines of the env key in the order of Spec 5.2.4.
func (e JobEnv) Lines() []EnvVar {
	out := []EnvVar{
		{"LOG_LEVEL", "info"},
		{"LOG_FORMAT", "json"},
		{"LOG_FILE", "/tmp/plumbline/log.ndjson"},
		{"LOG_FILE_LEVEL", "debug"}, // a fixed line (Spec 5.2.4)
		{"LOG_CONTEXT", e.JobID},
		{"RENOVATE_CONFIG_FILE", JobDir + "/" + KeyConfig},
	}
	if e.RedisURL != "" {
		out = append(out, EnvVar{"RENOVATE_REDIS_URL", e.RedisURL})
	}
	out = append(out, e.Depot...)
	out = append(out, e.Extra...)
	out = append(out, EnvVar{"PLUMBLINE_JOB_ID", e.JobID})
	if e.RepoCache {
		// The local file of the CLI under cacheDir /tmp/renovate/cache (Spec 5.2.5, Spec 5.4.1).
		out = append(out, EnvVar{"PLUMBLINE_REPO_CACHE_FILE",
			"/tmp/renovate/cache/renovate/repository/github/" + e.Repository + ".json"})
	}
	return append(out,
		EnvVar{"PLUMBLINE_REPORT_FILE", "/tmp/plumbline/report.json"},
		EnvVar{"PLUMBLINE_LOG_MAX_BYTES", itoa(e.LogMaxBytes)},
		EnvVar{"PLUMBLINE_REPORT_MAX_BYTES", itoa(e.ReportMaxBytes)},
		EnvVar{"PLUMBLINE_CACHE_MAX_BYTES", itoa(e.CacheMaxBytes)},
		EnvVar{"PLUMBLINE_DISK_WARN_THRESHOLD", strconv.Itoa(e.DiskWarnThreshold)},
		EnvVar{"PLUMBLINE_DISK_FILTERS", strings.Join(e.DiskFilters, " ")},
	)
}

// Credentials are the secret values of one job attempt (Spec 5.5.1).
type Credentials struct {
	JobToken       string   // the GitHub installation token of the one repository
	PresetToken    string   // the preset token, or "" without presetRepositories (Spec 5.5.8)
	ValkeyPassword string   // the password of the Valkey user plb-job-<jobId>
	JobAPIToken    string   // the job API token: the key job-token
	TenantSecrets  []string // each secret value of the tenant
}

// redactLines returns the key redact (Spec 5.2.4): the job token, the preset
// token, the Valkey password, the job API token, then each tenant secret.
// Design choice: the wrapper replaces whole lines, so a value with line
// breaks (a private key) gives one line for each of its non-empty lines;
// empty and repeated lines are left out.
func (c Credentials) redactLines() []string {
	vals := append([]string{c.JobToken, c.PresetToken, c.ValkeyPassword, c.JobAPIToken}, c.TenantSecrets...)
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if line != "" && !seen[line] {
				seen[line] = true
				out = append(out, line)
			}
		}
	}
	return out
}

// JobSecret is the input of the Secret of one job attempt (Spec 5.2.4).
type JobSecret struct {
	JobID  string
	Tenant string
	Pool   string
	// Config is config.json: the merged global configuration of the run (Spec 5.4).
	Config []byte
	// Env holds the lines of the key env, normally JobEnv.Lines().
	Env         []EnvVar
	Credentials Credentials
	// JobAPIURL is server.jobApiUrl (Spec 9.2): the key job-api.
	JobAPIURL string
	// CA is the PEM text of server.internalCaFile, copied as it is (ADR-027).
	CA []byte
}

// BuildJobSecret returns the Secret of Spec 5.2.4 without the
// ownerReference: OwnerPatch adds it after the Pod create (Spec 5.2.6).
// Design choice: the values go into data, not stringData, so that the object
// equals what the API server stores and returns.
func BuildJobSecret(in JobSecret) (*corev1.Secret, error) {
	env, err := envText(in.Env)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.ContainsAny(in.Credentials.JobAPIToken, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API token contains a line break")
	case strings.ContainsAny(in.JobAPIURL, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API URL contains a line break")
	}
	return BuildJobSecretData(in.JobID, in.Tenant, in.Pool, map[string][]byte{
		KeyConfig:   withNewline(in.Config),
		KeyEnv:      []byte(env),
		KeyJobToken: []byte(in.Credentials.JobAPIToken),
		KeyJobAPI:   []byte(in.JobAPIURL),
		KeyCA:       append([]byte(nil), in.CA...),
		KeyRedact:   []byte(joinLines(in.Credentials.redactLines())),
	})
}

// BuildJobSecretData returns the Secret of Spec 5.2.4 for the six keys that
// the job configuration builder made (jobconfig.Files.SecretData, I-01),
// without the ownerReference (Spec 5.2.6). It checks each key as
// BuildJobSecret does: config.json is JSON, each env line has a name on the
// wrapper allowlist and no name repeats (Spec 5.3.3), job-token and job-api
// are one line each, and ca.crt is not empty (ADR-027).
//
// Design choice: jobconfig is the one source of the env and redact keys,
// because it knows every secret value of the job (Spec 5.2.4); this
// function only checks them and adds the metadata.
func BuildJobSecretData(jobID, tenant, pool string, data map[string][]byte) (*corev1.Secret, error) {
	if err := validJobID(jobID); err != nil {
		return nil, err
	}
	for k, v := range map[string]string{LabelTenant: tenant, LabelPool: pool} {
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 || v == "" {
			return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", k, v, errs)
		}
	}
	keys := []string{KeyConfig, KeyEnv, KeyJobToken, KeyJobAPI, KeyCA, KeyRedact}
	if len(data) != len(keys) {
		return nil, fmt.Errorf("jobpod: the job Secret needs exactly the keys %v", keys)
	}
	out := make(map[string][]byte, len(keys))
	for _, k := range keys {
		v, ok := data[k]
		if !ok {
			return nil, fmt.Errorf("jobpod: the job Secret has no key %s", k)
		}
		out[k] = append([]byte(nil), v...)
	}
	if !json.Valid(out[KeyConfig]) {
		return nil, fmt.Errorf("jobpod: config.json is not valid JSON")
	}
	if err := checkEnv(out[KeyEnv]); err != nil {
		return nil, err
	}
	switch tok, api := strings.TrimSuffix(string(out[KeyJobToken]), "\n"), strings.TrimSuffix(string(out[KeyJobAPI]), "\n"); {
	case tok == "":
		return nil, fmt.Errorf("jobpod: the job API token is empty")
	case strings.ContainsAny(tok, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API token contains a line break")
	case api == "" || strings.ContainsAny(api, "\r\n"):
		return nil, fmt.Errorf("jobpod: the job API URL is empty or contains a line break")
	case len(out[KeyCA]) == 0:
		// The wrapper exits with 80 without the key ca.crt (Spec 5.3.4).
		return nil, fmt.Errorf("jobpod: the internal CA (server.internalCaFile) is empty (ADR-027)")
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      JobName(jobID),
			Namespace: Namespace,
			Labels: map[string]string{
				LabelName:   NameValue,
				LabelKind:   KindJob,
				LabelJob:    jobID,
				LabelTenant: tenant,
				LabelPool:   pool,
			},
		},
		Type:      corev1.SecretTypeOpaque,
		Immutable: new(true),
		Data:      out,
	}, nil
}

// CheckSecret is the input of the Secret of a check Pod (Spec 5.16.4).
type CheckSecret struct {
	Pool     string
	Checksum string
	// Config is the check configuration of Spec 5.16.2, with each secret
	// value already replaced by the text "redacted".
	Config []byte
}

// BuildCheckSecret returns the check Secret of Spec 5.16.4: the one key
// config.json, no ca.crt (the check Pod has no network, ADR-027).
func BuildCheckSecret(in CheckSecret) (*corev1.Secret, error) {
	name, err := CheckName(in.Checksum)
	if err != nil {
		return nil, err
	}
	if errs := validation.IsValidLabelValue(in.Pool); len(errs) > 0 || in.Pool == "" {
		return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", LabelPool, in.Pool, errs)
	}
	if !json.Valid(in.Config) {
		return nil, fmt.Errorf("jobpod: config.json is not valid JSON")
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: Namespace,
			Labels: map[string]string{
				LabelName: NameValue,
				LabelKind: KindValidate,
				LabelPool: in.Pool,
			},
		},
		Type:      corev1.SecretTypeOpaque,
		Immutable: new(true),
		Data:      map[string][]byte{KeyConfig: withNewline(in.Config)},
	}, nil
}

// OwnerReference is the ownerReference from a Secret to its Pod (Spec
// 5.2.4): Kubernetes then deletes the Secret with the Pod.
func OwnerReference(pod *corev1.Pod) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}
}

// OwnerPatch is the JSON merge patch of step 7 of Spec 5.1.5: it sets the
// ownerReference of the Secret to the created Pod. pod must carry the UID
// of the create answer.
func OwnerPatch(pod *corev1.Pod) ([]byte, error) {
	if pod.UID == "" {
		return nil, fmt.Errorf("jobpod: the Pod %s has no UID; the patch needs the create answer (Spec 5.2.6)", pod.Name)
	}
	patch := map[string]any{"metadata": map[string]any{
		"ownerReferences": []metav1.OwnerReference{OwnerReference(pod)},
	}}
	return json.Marshal(patch)
}

// envText renders the env lines. It refuses a name that the wrapper does
// not accept, a repeated name and a value with a line break (Spec 5.2.5).
func envText(lines []EnvVar) (string, error) {
	seen := map[string]bool{}
	var b strings.Builder
	for _, l := range lines {
		if !wrapperExportRe.MatchString(l.Name) && !wrapperSettingRe.MatchString(l.Name) {
			return "", fmt.Errorf("jobpod: env name %q is not on the wrapper allowlist (Spec 5.3.3)", l.Name)
		}
		if seen[l.Name] {
			return "", fmt.Errorf("jobpod: env name %q is repeated", l.Name)
		}
		seen[l.Name] = true
		if strings.ContainsAny(l.Value, "\r\n") {
			return "", fmt.Errorf("jobpod: the value of env name %q contains a line break (Spec 5.2.5)", l.Name)
		}
		b.WriteString(l.Name + "=" + l.Value + "\n")
	}
	return b.String(), nil
}

// checkEnv checks the text of the env key: each line is NAME=VALUE with a
// name that the wrapper accepts, and no name repeats (Spec 5.3.3).
func checkEnv(env []byte) error {
	text := string(env)
	if text == "" {
		return fmt.Errorf("jobpod: the env key is empty")
	}
	if !strings.HasSuffix(text, "\n") || strings.Contains(text, "\r") {
		return fmt.Errorf("jobpod: the env key must be lines that end with a line feed (Spec 5.2.5)")
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		name, _, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("jobpod: an env line has no '='")
		}
		if !wrapperExportRe.MatchString(name) && !wrapperSettingRe.MatchString(name) {
			return fmt.Errorf("jobpod: env name %q is not on the wrapper allowlist (Spec 5.3.3)", name)
		}
		if seen[name] {
			return fmt.Errorf("jobpod: env name %q is repeated", name)
		}
		seen[name] = true
	}
	return nil
}

func joinLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func withNewline(b []byte) []byte {
	out := append([]byte(nil), b...)
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}
