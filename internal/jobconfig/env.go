package jobconfig

import (
	"fmt"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
)

// ExportPattern is the I-01 allowlist of the names that the wrapper exports
// (Spec 5.3.3): config.WrapperExportPattern, which equals EXPORT_RE of the
// wrapper script images/job/plumbline-job.sh; a test compares the two.
const ExportPattern = config.WrapperExportPattern

// SettingPattern is the list of the PLUMBLINE_* names that the wrapper keeps
// as its own settings (Spec 5.2.5, Spec 5.3.4): config.WrapperSettingPattern,
// which equals SETTING_RE of the wrapper script; a test compares the two.
const SettingPattern = config.WrapperSettingPattern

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
		if !config.IsWrapperEnvName(l.name) {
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
// the platform adapter with the allowlist of the configuration load
// (config.CheckJobEnvName, Spec 9.2): such a source must not set a line of
// the controller (Spec 5.2.4). pool is true for pools[].env.
//
// Design choice: the names of the platform adapter (for example
// RENOVATE_X_REBASE_PAGINATION_LINKS, EE-006) get the rule of
// tenants[].jobEnvFile.
func checkVariableName(source, name string, pool bool) error {
	if err := config.CheckJobEnvName(name, pool); err != nil {
		return fmt.Errorf("%s: env name %s is not allowed: %w", source, name, err)
	}
	return nil
}
