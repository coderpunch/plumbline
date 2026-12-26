package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// env is the environment of one load: the values and the set of names.
type env struct {
	getenv  func(string) string
	present map[string]bool
	names   []string // sorted
}

func newEnv(getenv func(string) string, environ []string) env {
	e := env{getenv: getenv, present: map[string]bool{}}
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if name != "" && !e.present[name] {
			e.present[name] = true
			e.names = append(e.names, name)
		}
	}
	sort.Strings(e.names)
	return e
}

// lookup returns the value and whether the name is set.
func (e env) lookup(name string) (string, bool) {
	if !e.present[name] {
		return "", false
	}
	return e.getenv(name), true
}

// Variables without a YAML key (Spec 9.3).
const (
	EnvRole              = "PLUMBLINE_ROLE"
	EnvConfigFile        = "PLUMBLINE_CONFIG_FILE"
	EnvDispatchEnabled   = "PLUMBLINE_DISPATCH_ENABLED"
	EnvServerHTTPSConfig = "PLUMBLINE_SERVER_HTTPS_CONFIG"
	EnvClientHTTPSConfig = "PLUMBLINE_CLIENT_HTTPS_CONFIG"
	EnvDevMode           = "PLUMBLINE_DEV_MODE"
	EnvLogLevel          = "PLUMBLINE_LOG_LEVEL"
	EnvLogFormat         = "PLUMBLINE_LOG_FORMAT"
	envCacheTTLOverrides = "PLUMBLINE_CACHE_TTL_OVERRIDES_MAP"
	envTestPrefix        = "PLUMBLINE_TEST_"
	envPlumblinePrefix   = "PLUMBLINE_"
	envMendPrefix        = "MEND_RNV_"
	envPGPassword        = "PGPASSWORD"
	envPGSSLMode         = "PGSSLMODE"
)

// processNames are the PLUMBLINE_* names without a YAML key (Spec 9.3).
var processNames = []string{
	EnvRole, EnvConfigFile, EnvDispatchEnabled, EnvServerHTTPSConfig,
	EnvClientHTTPSConfig, EnvDevMode, EnvLogLevel, EnvLogFormat,
}

// jobNames exist only in the job VM; the roles never read them (Spec 9.3,
// Spec 5.2.5). They are names of the tables of Spec 9.3, so they do not stop
// the start.
var jobNames = []string{
	"PLUMBLINE_JOB_DIR", "PLUMBLINE_MODE", "PLUMBLINE_JOB_ID", "PLUMBLINE_RELEASE",
	"PLUMBLINE_REPORT_FILE", "PLUMBLINE_REPO_CACHE_FILE", "PLUMBLINE_LOG_MAX_BYTES",
	"PLUMBLINE_REPORT_MAX_BYTES", "PLUMBLINE_CACHE_MAX_BYTES", "PLUMBLINE_DISK_WARN_THRESHOLD",
	"PLUMBLINE_DISK_FILTERS", "PLUMBLINE_CACHE_RESTORE_TIMEOUT", "PLUMBLINE_CACHE_UPLOAD_ATTEMPTS",
}

// envField is one scalar key with an environment name.
type envField struct {
	name  string
	path  string
	field reflect.StructField
	value reflect.Value
}

// envFields walks the structs of the top level (not the lists and maps,
// which have no environment form, Spec 9.1) and returns each field with an
// env tag.
func envFields(cfg *Config) []envField {
	var out []envField
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			key := yamlKey(f)
			if !f.IsExported() || key == "" || key == "-" {
				continue
			}
			p := joinPath(path, key)
			if name := f.Tag.Get("env"); name != "" {
				out = append(out, envField{name: name, path: p, field: f, value: v.Field(i)})
				continue
			}
			if f.Type.Kind() == reflect.Struct && f.Type != durationType {
				walk(v.Field(i), p)
			}
		}
	}
	walk(reflect.ValueOf(cfg).Elem(), "")
	return out
}

// EnvNames returns each environment name that a role reads, with its key
// path, or "" for a variable without a YAML key (Spec 9.3).
func EnvNames() map[string]string {
	out := map[string]string{}
	for _, f := range envFields(Defaults()) {
		out[f.name] = f.path
	}
	out[envCacheTTLOverrides] = "rbac.cacheTtl"
	for _, n := range processNames {
		out[n] = ""
	}
	return out
}

// DeriveEnvName is rule 4 of Spec 9.3: PLUMBLINE_ plus the key path in upper
// case; a dot and a change from lower to upper case become _. For example
// limits.clusterMaxJobs gives PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS.
func DeriveEnvName(path string) string {
	var b strings.Builder
	b.WriteString(envPlumblinePrefix)
	var prev rune
	for _, r := range path {
		switch {
		case r == '.':
			b.WriteByte('_')
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			b.WriteByte('_')
			b.WriteRune(r)
		default:
			b.WriteRune(unicode.ToUpper(r))
		}
		prev = r
	}
	return b.String()
}

// noEnvKeys maps the rule-4 name of each scalar key without an environment
// form ("—" in Spec 9.2) to its key path, for a clear error message.
func noEnvKeys() map[string]string {
	out := map[string]string{}
	var walk func(t reflect.Type, path string)
	walk = func(t reflect.Type, path string) {
		for i := range t.NumField() {
			f := t.Field(i)
			key := yamlKey(f)
			if !f.IsExported() || key == "" || key == "-" {
				continue
			}
			p := joinPath(path, key)
			if f.Tag.Get("env") != "" {
				continue
			}
			if f.Type.Kind() == reflect.Struct && f.Type != durationType {
				walk(f.Type, p)
				continue
			}
			out[DeriveEnvName(p)] = p
		}
	}
	walk(reflect.TypeOf(Config{}), "")
	delete(out, DeriveEnvName("rbac.cacheTtl.rbac"))
	delete(out, DeriveEnvName("rbac.cacheTtl.rbacIdentity"))
	return out
}

// processEnv reads the variables without a YAML key (Spec 9.3).
func (l *loader) processEnv() {
	p := &l.cfg.Process
	if v, ok := l.env.lookup(EnvDispatchEnabled); ok {
		if b, err := parseStrictBool(v); err != nil {
			l.add(EnvDispatchEnabled, "%v", err)
		} else {
			p.DispatchEnabled = b
		}
	}
	if v, ok := l.env.lookup(EnvDevMode); ok {
		if b, err := parseStrictBool(v); err != nil {
			l.add(EnvDevMode, "%v", err)
		} else {
			p.DevMode = b
		}
	}
	if v, ok := l.env.lookup(EnvLogLevel); ok {
		switch v {
		case "debug", "info", "warn", "error":
			p.LogLevel = v
		default:
			l.add(EnvLogLevel, "must be debug, info, warn or error, got %q", v)
		}
	}
	if v, ok := l.env.lookup(EnvLogFormat); ok {
		switch v {
		case "json", "text":
			p.LogFormat = v
		default:
			l.add(EnvLogFormat, "must be json or text, got %q", v)
		}
	}
}

// applyEnv sets each scalar key whose environment name is set. The
// environment wins over the YAML file (Spec 9.1).
func (l *loader) applyEnv() {
	for _, f := range envFields(l.cfg) {
		raw, ok := l.env.lookup(f.name)
		if !ok {
			continue
		}
		if err := setFromEnv(f, raw); err != nil {
			l.add(f.name, "%s (%s): %v", f.name, f.path, err)
			l.unknown[f.path] = true
			continue
		}
		l.setByEnv(f.path)
	}
	if raw, ok := l.env.lookup(envCacheTTLOverrides); ok {
		l.applyCacheTTLOverrides(raw)
	}
}

func setFromEnv(f envField, raw string) error {
	v := f.value
	switch v.Type() {
	case durationType:
		d, err := parseDuration(strings.TrimSpace(raw))
		if err != nil {
			return err
		}
		v.SetInt(int64(d))
		return nil
	case quantityType:
		q, err := parseQuantity(strings.TrimSpace(raw))
		if err != nil {
			return err
		}
		v.SetString(string(q))
		return nil
	}
	switch v.Kind() {
	case reflect.Bool:
		b, err := parseStrictBool(raw)
		if err != nil {
			return err
		}
		v.SetBool(b)
	case reflect.Int:
		s := strings.TrimSpace(raw)
		if f.field.Tag.Get("envpercent") == "true" {
			s = strings.TrimSuffix(s, "%")
		}
		n, err := parseStrictInt(s)
		if err != nil {
			return err
		}
		v.SetInt(int64(n))
	case reflect.Float64:
		x, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		// Spec 9.1 strict numbers: NaN and the infinities are refused, as the
		// YAML decoder refuses them (decode.go).
		if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("must be a decimal number, got %q", raw)
		}
		v.SetFloat(x)
	case reflect.String:
		v.SetString(raw)
	case reflect.Slice:
		v.Set(reflect.ValueOf(parseList(raw)))
	case reflect.Map:
		if f.field.Tag.Get("envjson") != "true" {
			return fmt.Errorf("has no environment form")
		}
		m := reflect.New(v.Type())
		if err := strictJSON([]byte(raw), m.Interface()); err != nil {
			return fmt.Errorf("must be a JSON object: %v", err)
		}
		if m.Elem().IsNil() {
			return fmt.Errorf("must be a JSON object, not null")
		}
		v.Set(m.Elem())
	default:
		return fmt.Errorf("has no environment form")
	}
	return nil
}

// strictJSON decodes exactly one JSON value; unknown fields of a struct and
// trailing data are errors.
func strictJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data after the JSON value")
	}
	return nil
}

// applyCacheTTLOverrides reads PLUMBLINE_CACHE_TTL_OVERRIDES_MAP:
// rbac=<d>,rbac-identity=<d> (Spec 9.2, EE-175).
func (l *loader) applyCacheTTLOverrides(raw string) {
	for _, item := range parseList(raw) {
		k, val, ok := strings.Cut(item, "=")
		if !ok {
			l.add(envCacheTTLOverrides, "item %q must have the form <name>=<duration>", item)
			continue
		}
		d, err := parseDuration(strings.TrimSpace(val))
		if err != nil {
			l.add(envCacheTTLOverrides, "%s: %v", k, err)
			continue
		}
		switch strings.TrimSpace(k) {
		case "rbac":
			l.cfg.RBAC.CacheTTL.RBAC = d
			l.setByEnv("rbac.cacheTtl.rbac")
		case "rbac-identity":
			l.cfg.RBAC.CacheTTL.RBACIdentity = d
			l.setByEnv("rbac.cacheTtl.rbacIdentity")
		default:
			l.add(envCacheTTLOverrides, "unknown name %q; the names are rbac and rbac-identity", k)
		}
	}
}

// scanEnvNames applies the name rules of Spec 9.3 and Spec 9.1: an unknown
// PLUMBLINE_* name stops the start; PLUMBLINE_TEST_* names are ignored; each
// MEND_RNV_* name gives one warning with the Plumbline name; PGPASSWORD stops
// the start (CHK-17 checks PGSSLMODE).
func (l *loader) scanEnvNames() {
	known := EnvNames()
	for _, n := range jobNames {
		known[n] = ""
	}
	noEnv := noEnvKeys()
	for _, name := range l.env.names {
		switch {
		case strings.HasPrefix(name, envTestPrefix):
		case strings.HasPrefix(name, envPlumblinePrefix):
			if _, ok := known[name]; ok {
				continue
			}
			if key, ok := noEnv[name]; ok {
				l.add(name, "the key %s has no environment form; set it in the YAML file (Spec 9.3)", key)
				continue
			}
			l.add(name, "unknown variable; a PLUMBLINE_* name that is not in Spec 9.3 stops the start (check the name, and set enableServiceLinks: false)")
		case strings.HasPrefix(name, envMendPrefix):
			hint, ok := mendNames[name]
			if !ok {
				hint = "no Plumbline form"
			}
			l.warn(name, "Plumbline never reads MEND_RNV_* variables (ADR-011); Plumbline name: %s", hint)
		}
	}
}

// mendNames maps each MEND_RNV_* variable of Spec 9.4 to its Plumbline name.
var mendNames = map[string]string{
	"MEND_RNV_ACCEPT_TOS":                           "not applicable",
	"MEND_RNV_LICENSE_KEY":                          "not applicable",
	"MEND_RNV_MC_TOKEN":                             "PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED and PLUMBLINE_MC_KEY_FILE",
	"MEND_RNV_MERGE_CONFIDENCE_ENDPOINT":            "PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT",
	"MEND_RNV_ACTIVATION_KEY":                       "not applicable; schedulers.remediate.enabled turns on the OSV scheduler",
	"MEND_RNV_REMEDIATE_SERVER_SECRET":              "not applicable",
	"MEND_RNV_REMEDIATE_CONTROLLER_URL":             "not applicable; see schedulers.remediate",
	"MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT":   "not applicable",
	"MEND_RNV_PLATFORM":                             "PLUMBLINE_PLATFORM",
	"MEND_RNV_ENDPOINT":                             "PLUMBLINE_ENDPOINT",
	"MEND_RNV_GITHUB_APP_ID":                        "PLUMBLINE_GITHUB_APP_ID",
	"MEND_RNV_GITHUB_APP_KEY":                       "PLUMBLINE_GITHUB_APP_KEY_FILE",
	"MEND_RNV_GITHUB_PEM_FILE_PATH":                 "PLUMBLINE_GITHUB_APP_KEY_FILE",
	"MEND_RNV_GITHUB_BOT_USER_ID":                   "PLUMBLINE_GITHUB_BOT_USER_ID",
	"MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS":       "PLUMBLINE_GITHUB_REBASE_PAGINATION_LINKS",
	"MEND_RNV_GITLAB_PAT":                           "PLUMBLINE_GITLAB_PAT_FILE",
	"MEND_RNV_BITBUCKET_USER":                       "PLUMBLINE_BITBUCKET_USER",
	"MEND_RNV_BITBUCKET_PAT":                        "PLUMBLINE_BITBUCKET_PAT_FILE",
	"MEND_RNV_WEBHOOK_SECRET":                       "PLUMBLINE_WEBHOOK_SECRET_FILE",
	"MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION":  "PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION",
	"MEND_RNV_WEBHOOK_URL":                          "PLUMBLINE_WEBHOOK_URL",
	"MEND_RNV_ADMIN_TOKEN":                          "PLUMBLINE_ADMIN_TOKEN_FILE",
	"MEND_RNV_WEBHOOK_BASE_BRANCHES":                "PLUMBLINE_WEBHOOK_BASE_BRANCHES",
	"MEND_RNV_WEBHOOK_BRANCH_PREFIXES":              "PLUMBLINE_WEBHOOK_BRANCH_PREFIXES",
	"MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING":      "PLUMBLINE_WEBHOOK_DISABLED_REPOS_HANDLING",
	"MEND_RNV_API_ENABLED":                          "PLUMBLINE_API_ENABLED",
	"MEND_RNV_API_SERVER_SECRET":                    "PLUMBLINE_API_SERVER_SECRET_FILE",
	"MEND_RNV_SERVER_API_SECRET":                    "PLUMBLINE_API_SERVER_SECRET_FILE",
	"MEND_RNV_ADMIN_API_ENABLED":                    "not applicable; use the api.enable* group switches",
	"MEND_RNV_API_ENABLE_SYSTEM":                    "PLUMBLINE_API_ENABLE_SYSTEM",
	"MEND_RNV_API_ENABLE_JOBS":                      "PLUMBLINE_API_ENABLE_JOBS",
	"MEND_RNV_API_ENABLE_REPORTING":                 "PLUMBLINE_API_ENABLE_REPORTING",
	"MEND_RNV_REPORTING_ENABLED":                    "not applicable; use api.enableReporting",
	"MEND_RNV_API_BETA_PACKAGES_ENABLED":            "PLUMBLINE_API_BETA_PACKAGES_ENABLED",
	"MEND_RNV_API_SYSTEM_ALLOWED_USERS":             "PLUMBLINE_API_SYSTEM_ALLOWED_USERS",
	"MEND_RNV_API_RBAC_BYPASS_USERS":                "PLUMBLINE_API_RBAC_BYPASS_USERS",
	"MEND_RNV_SERVER_RBAC_ENABLED":                  "PLUMBLINE_SERVER_RBAC_ENABLED",
	"MEND_RNV_CACHE_TTL_OVERRIDES_MAP":              "PLUMBLINE_CACHE_TTL_OVERRIDES_MAP",
	"MEND_RNV_API_ENABLE_PROMETHEUS_METRICS":        "PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS",
	"MEND_RNV_PROMETHEUS_METRICS_ENABLED":           "not applicable",
	"MEND_RNV_REQUEST_LOGGER_ENABLED":               "PLUMBLINE_REQUEST_LOGGER_ENABLED",
	"MEND_RNV_SERVER_PORT":                          "PLUMBLINE_SERVER_PORT",
	"MEND_RNV_CRON_LIBYEARS_MV_REFRESH":             "PLUMBLINE_CRON_LIBYEARS_MV_REFRESH",
	"MEND_RNV_SERVER_HTTPS_PORT":                    "PLUMBLINE_SERVER_HTTPS_PORT",
	"MEND_RNV_HTTP_SERVER_DISABLED":                 "PLUMBLINE_HTTP_SERVER_DISABLED",
	"MEND_RNV_SERVER_HTTPS_CONFIG":                  "PLUMBLINE_SERVER_HTTPS_CONFIG",
	"MEND_RNV_SERVER_HTTPS_CONFIG_PATH":             "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH",
	"MEND_RNV_CLIENT_HTTPS_CONFIG":                  "PLUMBLINE_CLIENT_HTTPS_CONFIG",
	"MEND_RNV_CLIENT_HTTPS_CONFIG_PATH":             "PLUMBLINE_CLIENT_HTTPS_CONFIG_PATH",
	"MEND_RNV_SERVER_HOSTNAME":                      "not applicable; the jobs get server.jobApiUrl",
	"MEND_RNV_NODE_OPTIONS":                         "not applicable",
	"MEND_RNV_DISABLE_GLOBAL_AGENT":                 "not applicable; the roles use HTTP_PROXY, HTTPS_PROXY and NO_PROXY",
	"MEND_RNV_ENABLE_HTTP2":                         "hostRules[].enableHttp2 in a renovateConfig",
	"MEND_RNV_SQLITE_FILE_PATH":                     "not applicable; PostgreSQL only",
	"MEND_RNV_DATA_HANDLER_TYPE":                    "not applicable; PostgreSQL only",
	"MEND_RNV_POSTGRES_SSL_PEM_PATH":                "PGSSLROOTCERT",
	"MEND_RNV_POSTGRES_IAM_AUTH_ENABLED":            "PLUMBLINE_POSTGRES_IAM_AUTH_ENABLED",
	"MEND_RNV_DATABASE_HISTORY_TTL_DAYS":            "PLUMBLINE_DATABASE_HISTORY_TTL_DAYS",
	"MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON":        "PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON",
	"MEND_RNV_SYNC_ON_STARTUP":                      "PLUMBLINE_SYNC_ON_STARTUP",
	"MEND_RNV_SYNC_MODE":                            "PLUMBLINE_SYNC_MODE",
	"MEND_RNV_CRON_APP_SYNC":                        "PLUMBLINE_CRON_APP_SYNC",
	"MEND_RNV_ENQUEUE_JOBS_ON_STARTUP":              "PLUMBLINE_ENQUEUE_JOBS_ON_STARTUP",
	"MEND_RNV_AUTODISCOVER_FILTER":                  "PLUMBLINE_AUTODISCOVER_FILTER",
	"MEND_RNV_CRON_JOB_SCHEDULER_ALL":               "PLUMBLINE_CRON_JOB_SCHEDULER_ALL",
	"MEND_RNV_CRON_JOB_SCHEDULER_HOT":               "PLUMBLINE_CRON_JOB_SCHEDULER_HOT",
	"MEND_RNV_CRON_JOB_SCHEDULER_COLD":              "PLUMBLINE_CRON_JOB_SCHEDULER_COLD",
	"MEND_RNV_CRON_JOB_SCHEDULER_CAPPED":            "PLUMBLINE_CRON_JOB_SCHEDULER_CAPPED",
	"MEND_RNV_CRON_JOB_SCHEDULER":                   "not applicable; use PLUMBLINE_CRON_JOB_SCHEDULER_HOT",
	"MEND_RNV_FORK_PROCESSING":                      "PLUMBLINE_FORK_PROCESSING",
	"MEND_RNV_DEBUG_MODE":                           "not applicable; refused because it prints secrets",
	"MEND_RNV_LOG_HISTORY_DIR":                      "PLUMBLINE_LOG_HISTORY_DIR",
	"MEND_RNV_LOG_HISTORY_S3":                       "PLUMBLINE_LOG_HISTORY_S3",
	"MEND_RNV_S3_FORCE_PATH_STYLE":                  "PLUMBLINE_S3_FORCE_PATH_STYLE",
	"MEND_RNV_LOG_HISTORY_TTL_DAYS":                 "PLUMBLINE_LOG_HISTORY_TTL_DAYS",
	"MEND_RNV_LOG_HISTORY_CLEANUP_CRON":             "PLUMBLINE_LOG_HISTORY_CLEANUP_CRON",
	"MEND_RNV_WORKER_EXECUTION_TIMEOUT":             "PLUMBLINE_JOB_EXECUTION_TIMEOUT",
	"MEND_RNV_WORKER_CLEANUP":                       "not applicable",
	"MEND_RNV_WORKER_CLEANUP_DIRS":                  "not applicable",
	"MEND_RNV_DISK_USAGE_WARN_THRESHOLD":            "PLUMBLINE_DISK_USAGE_WARN_THRESHOLD",
	"MEND_RNV_DISK_USAGE_FILTER":                    "PLUMBLINE_DISK_USAGE_FILTER",
	"MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED":        "pools[].packageIndex (inverse value)",
	"MEND_RNV_SINGLE_JOB_WORKER":                    "fixed: each VM runs one job",
	"MEND_RNV_EXIT_INACTIVE_COUNT":                  "not applicable",
	"MEND_RNV_WORKER_QUEUES":                        "pools[].queues",
	"MEND_RNV_VERSION_CHECK_INTERVAL":               "not applicable",
	"MEND_RNV_USER_AGENT":                           "fixed: plumbline/<version>",
	"MEND_RNV_GITHUB_RATE_LIMIT_MONITORING_ENABLED": "PLUMBLINE_GITHUB_RATE_LIMIT_MONITORING_ENABLED",
	"MEND_RNV_GITHUB_RATE_LIMIT_LOW_PERCENT":        "PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT",
	"MEND_RNV_GITHUB_RATE_LIMIT_STALE_AFTER":        "PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER",
	"MEND_RNV_KAFKA_TOPIC_NAME":                     "PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME",
	"MEND_RNV_KAFKA_TOPIC_CONFIG":                   "events.kafka.topicConfig",
	"MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG":         "events.kafka.producerGlobalConfig",
	"MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH":    "not applicable; events.kafka.producerGlobalConfig with file:// values",
	"MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES":       "PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES",
	"MEND_RNV_BACKEND_ADDR":                         "not applicable",
	"MEND_RNV_BACKEND_SECRET":                       "not applicable",
	"MEND_RNV_GITHUB_CLIENT_ID":                     "PLUMBLINE_UI_GITHUB_CLIENT_ID",
	"MEND_RNV_GITHUB_CLIENT_SECRET":                 "PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE",
	"MEND_RNV_GITHUB_REDIRECT_URI":                  "PLUMBLINE_UI_GITHUB_REDIRECT_URI",
	"MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS":        "PLUMBLINE_UI_ENABLE_ALTERNATIVE_AVATARS",
	"MEND_RNV_HTTPS_ENABLED":                        "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH",
	"MEND_RNV_CERT_FILE":                            "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH",
	"MEND_RNV_KEY_FILE":                             "PLUMBLINE_SERVER_HTTPS_CONFIG_PATH",
	"MEND_RNV_LISTEN_ADDR":                          "PLUMBLINE_SERVER_PORT",
	"MEND_RNV_CLIENT_CA_CERT":                       "not applicable",
	"MEND_RNV_SESSION_AGE_OVERRIDE":                 "PLUMBLINE_UI_SESSION_AGE_OVERRIDE",
	"MEND_RNV_PAGE_SIZE":                            "PLUMBLINE_UI_PAGE_SIZE",
	"MEND_RNV_UI_ENABLE_RUN_JOB":                    "PLUMBLINE_UI_ENABLE_RUN_JOB",
	"MEND_RNV_CSP_FORM_ACTION":                      "PLUMBLINE_UI_CSP_FORM_ACTION",
	"MEND_RNV_CSP_CONNECT_SRC":                      "PLUMBLINE_UI_CSP_CONNECT_SRC",
	"MEND_RNV_CSP_IMG_SRC":                          "PLUMBLINE_UI_CSP_IMG_SRC",
	"MEND_RNV_RENOVATE_VERSION":                     "not applicable",
	"MEND_RNV_SQLITE_EXTENSIONS_PATHS":              "not applicable",
	"MEND_RNV_SQLITE_MIGRATIONS_DIR":                "not applicable",
	"MEND_RNV_POSTGRES_MIGRATIONS_DIR":              "not applicable; the binary embeds the migrations",
}
