package jobconfig

import (
	"fmt"
	"regexp"
	"strings"
)

// ExportPattern is the I-01 allowlist of the names that the wrapper exports
// (Spec 5.3.3). It equals EXPORT_RE of the wrapper script
// images/job/plumbline-job.sh; a test compares the two.
const ExportPattern = `^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$`

// SettingPattern is the list of the PLUMBLINE_* names that the wrapper keeps
// as its own settings (Spec 5.2.5, Spec 5.3.4). It equals SETTING_RE of the
// wrapper script; a test compares the two.
const SettingPattern = `^PLUMBLINE_(JOB_ID|REPO_CACHE_FILE|REPORT_FILE|LOG_MAX_BYTES|REPORT_MAX_BYTES|CACHE_MAX_BYTES|DISK_WARN_THRESHOLD|DISK_FILTERS)$`

var (
	exportRe  = regexp.MustCompile(ExportPattern)
	settingRe = regexp.MustCompile(SettingPattern)
	// variableRe are the names that a pool, a tenant file or the platform
	// adapter can add (Spec 9.2 pools[].env and tenants[].jobEnvFile,
	// EE-070, ADR-033). The other allowlisted names are lines of the
	// controller (Spec 5.2.4, Spec 6.8). The configuration load refuses the
	// RENOVATE_X_* names that the CLI converts to options (Spec 9.2).
	variableRe = regexp.MustCompile(`^(RENOVATE_X_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL)$`)
)

// envLine is one KEY=VALUE line of the env key of the job Secret.
type envLine struct {
	name, value string
}

// envFile collects the lines of the env key (I-01, Spec 5.2.5).
type envFile struct {
	lines []envLine
}

func (e *envFile) add(name, value string) { e.lines = append(e.lines, envLine{name, value}) }

// bytes checks each line and returns the file. Each name must be on the
// allowlist or be a wrapper setting (Spec 5.3.3: the wrapper stops a job
// with exit code 80 for any other name), and a value cannot contain a line
// break (Spec 5.2.5). A later line of the same name replaces the earlier
// one, as the wrapper exports the lines in order.
func (e *envFile) bytes() ([]byte, error) {
	var b strings.Builder
	seen := map[string]int{}
	var out []envLine
	for _, l := range e.lines {
		if !exportRe.MatchString(l.name) && !settingRe.MatchString(l.name) {
			return nil, fmt.Errorf("env name %s is not on the I-01 allowlist (Spec 5.3.3)", l.name)
		}
		if strings.ContainsAny(l.value, "\r\n") {
			return nil, fmt.Errorf("the value of env name %s contains a line break (Spec 5.2.5)", l.name)
		}
		if i, ok := seen[l.name]; ok {
			out[i] = l
			continue
		}
		seen[l.name] = len(out)
		out = append(out, l)
	}
	for _, l := range out {
		b.WriteString(l.name)
		b.WriteByte('=')
		b.WriteString(l.value)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

// checkVariableName checks a name of pools[].env, tenants[].jobEnvFile or
// the platform adapter: such a source must not set a line of the controller
// (Spec 5.2.4, Spec 9.2).
func checkVariableName(source, name string) error {
	if !variableRe.MatchString(name) {
		return fmt.Errorf("%s: env name %s is not allowed (Spec 9.2)", source, name)
	}
	return nil
}
