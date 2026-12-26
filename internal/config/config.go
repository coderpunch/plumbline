// Package config loads the Plumbline configuration: the environment, the
// YAML file and the secret files of one role (Spec 9). It applies the
// defaults of Spec 9.2 and runs the start checks of Spec 9.8. All problems
// are collected into one list; a list with an error means no start
// (prototype:internal/config/config.go:L233-L235, L422-L424; ADR-016).
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Role is the process role of PLUMBLINE_ROLE (Spec 9.3).
type Role string

// The roles of Spec 9.3. RoleCheck is the mode of `plumbline config check`:
// all checks of the file without the secret files and without the
// environment checks of a running role (Spec 9.8).
const (
	RoleWebhook    Role = "webhook"
	RoleAPI        Role = "api"
	RoleController Role = "controller"
	RoleDepotHTTP  Role = "depot-http"
	RoleCheck      Role = ""
)

// Roles lists the four process roles.
var Roles = []Role{RoleWebhook, RoleAPI, RoleController, RoleDepotHTTP}

// ParseRole returns the role of a PLUMBLINE_ROLE value. The value is
// required (Spec 9.3).
func ParseRole(s string) (Role, error) {
	for _, r := range Roles {
		if string(r) == s {
			return r, nil
		}
	}
	if s == "" {
		return "", errors.New("PLUMBLINE_ROLE is required: webhook, api, controller or depot-http")
	}
	return "", fmt.Errorf("PLUMBLINE_ROLE %q is not one of webhook, api, controller, depot-http", s)
}

// HasDatabase reports whether the role connects to PostgreSQL (Spec 9.1:
// the section database is for webhook, api and controller).
func (r Role) HasDatabase() bool {
	return r == RoleWebhook || r == RoleAPI || r == RoleController
}

// Problem is one configuration error or warning, with the key path
// (Spec 9.8).
type Problem struct {
	Path    string // for example "pools[0].image"
	Message string
	Warning bool
}

func (p Problem) String() string {
	kind := "error"
	if p.Warning {
		kind = "warning"
	}
	if p.Path == "" {
		return kind + ": " + p.Message
	}
	return kind + ": " + p.Path + ": " + p.Message
}

// Err returns one error with one line for each problem that is not a
// warning, or nil (Spec 9.8, "Report"). The caller prints it and exits with
// a status that is not 0.
func Err(problems []Problem) error {
	var lines []string
	for _, p := range problems {
		if !p.Warning {
			lines = append(lines, p.String())
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("invalid configuration:\n  - %s", strings.Join(lines, "\n  - "))
}

// Warnings returns the problems that do not stop the start (Spec 9.8).
func Warnings(problems []Problem) []Problem {
	var out []Problem
	for _, p := range problems {
		if p.Warning {
			out = append(out, p)
		}
	}
	return out
}

func hasError(problems []Problem) bool {
	for _, p := range problems {
		if !p.Warning {
			return true
		}
	}
	return false
}

// Options are the inputs of LoadWith. The zero value of a field takes the
// process value.
type Options struct {
	Role Role
	// Getenv returns the value of a variable; default os.Getenv.
	Getenv func(string) string
	// Environ lists the variables of the environment, as os.Environ gives
	// them ("NAME=value" or "NAME"). A name in the list is set, also with an
	// empty value (Spec 9.3 rule 5: an empty value is an empty list). The
	// unknown-name check of Spec 9.3 and the MEND_RNV_* warning of Spec 9.1
	// read the names from it.
	Environ []string
	// ReadFile reads a file; default os.ReadFile.
	ReadFile func(string) ([]byte, error)
	// SkipSecretFiles runs all checks without the secret files, as
	// `plumbline config check --file` (Spec 9.8). RoleCheck sets it.
	SkipSecretFiles bool
	// RenovateSchema is the structure check of Spec 9.5 (check 1) against
	// the JSON schema of the pinned CLI. Nil skips the check.
	RenovateSchema StructureChecker
}

// Load reads the YAML file and the environment, applies the defaults and runs
// all checks (Spec 9.8). A Problem with Warning == false makes the returned
// *Config nil.
//
// The environment names come from os.Environ, restricted to the names for
// which getenv gives a value. With getenv = os.Getenv this is the process
// environment. LoadWith takes an explicit name list.
func Load(path string, getenv func(string) string, role Role) (*Config, []Problem) {
	var environ []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if getenv(name) != "" {
			environ = append(environ, name)
		}
	}
	return LoadWith(path, Options{Role: role, Getenv: getenv, Environ: environ})
}

// CheckFile runs the checks of `plumbline config check --file <path>`: all
// checks without the secret files and the environment (Spec 9.8), with the
// structure check of Spec 9.5 against the embedded schema of the CLI
// (RenovateStructure).
func CheckFile(path string) []Problem {
	_, problems := LoadWith(path, Options{Role: RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{},
		RenovateSchema: RenovateStructure})
	return problems
}

// LoadWith is Load with explicit inputs.
func LoadWith(path string, opts Options) (*Config, []Problem) {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Environ == nil {
		opts.Environ = os.Environ()
	}
	if opts.ReadFile == nil {
		opts.ReadFile = os.ReadFile
	}
	if opts.Role == RoleCheck {
		opts.SkipSecretFiles = true
	}
	l := &loader{cfg: Defaults(), opts: opts, env: newEnv(opts.Getenv, opts.Environ), envSet: map[string]bool{}, unknown: map[string]bool{}, gaps: map[string]bool{}}
	l.cfg.Process.Role = opts.Role
	l.cfg.Process.ConfigFile = path
	l.run(path)
	if hasError(l.problems) {
		return nil, l.problems
	}
	return l.cfg, l.problems
}

type loader struct {
	cfg      *Config
	opts     Options
	env      env
	problems []Problem
	// envSet holds the key paths whose value the environment set: the
	// environment wins over the file (Spec 9.1).
	envSet map[string]bool
	// unknown holds the key paths whose value could not be decoded, from the
	// file or from the environment, and gaps the lists of the file with such
	// an entry (see undecided). refused holds the key paths whose value the
	// check of its type refused (validateTags).
	unknown, gaps, refused map[string]bool
}

func (l *loader) add(path, format string, args ...any) {
	l.report(Problem{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (l *loader) warn(path, format string, args ...any) {
	l.report(Problem{Path: path, Message: fmt.Sprintf(format, args...), Warning: true})
}

func (l *loader) addAll(ps []Problem) {
	for _, p := range ps {
		l.report(p)
	}
}

// report takes one problem into the list, but not a line for a value that no
// rule can judge: a value that could not be decoded, or that its type
// refused (a text that is no URL, a file path that is not absolute). The
// line that says so stands alone (Spec 9.8 "Report"; UT-01: one fault gives
// one problem line).
func (l *loader) report(p Problem) {
	if !l.refused[p.Path] && !l.undecided(p.Path) {
		l.problems = append(l.problems, p)
	}
}

// undecided reports whether the value of the key path p, of a parent of p or
// of an entry of the list p could not be decoded. Such a key keeps its
// default, and such an entry is empty, which says nothing about the value of
// the operator. A value that the environment set for p or for a parent does
// not come from the file (Spec 9.1), so it is known.
func (l *loader) undecided(p string) bool {
	hit := l.gaps[p]
	for ; p != ""; p = parentPath(p) {
		if l.envSet[p] {
			return false
		}
		hit = hit || l.unknown[p]
	}
	return hit
}

// unread reports whether the value of the key path p, or of a key or an
// entry below it, could not be decoded: a rule that looks for a name in the
// list p then cannot say that the name is absent.
func (l *loader) unread(p string) bool {
	for q := range l.unknown {
		if rest, ok := strings.CutPrefix(q, p); ok && (rest == "" || rest[0] == '.' || rest[0] == '[') && l.undecided(q) {
			return true
		}
	}
	return false
}

// parentPath returns the key path of the parent of p: "events.http" for
// "events.http.url", "events.sinks" for "events.sinks[0]", and "" for a key
// of the top level.
func parentPath(p string) string {
	if i := strings.LastIndexAny(p, ".["); i >= 0 {
		return p[:i]
	}
	return ""
}

// setByEnv records that the environment set the key path p (Spec 9.1).
func (l *loader) setByEnv(p string) {
	l.cfg.set[p] = true
	l.envSet[p] = true
}

func (l *loader) run(path string) {
	// Layer 2: the YAML file (Spec 9.1).
	data, err := l.opts.ReadFile(path)
	if err != nil {
		l.add("", "cannot read the configuration file %s: %s", path, fileError(err))
		return
	}
	d := &decoder{set: l.cfg.set}
	d.decodeFile(data, l.cfg)
	l.addAll(d.problems)
	// A file that holds no YAML mapping has no key: its line has no path.
	noKeys := len(d.problems) > 0 && d.problems[0].Path == "" && len(l.cfg.set) == 0
	for _, p := range d.problems {
		l.unknown[p.Path] = true
		if strings.HasSuffix(p.Path, "]") {
			l.gaps[parentPath(p.Path)] = true
		}
	}

	// Layer 1: the environment wins over the file for a scalar key (Spec 9.1).
	l.processEnv()
	l.applyEnv()
	l.scanEnvNames()
	if noKeys {
		return
	}

	// Defaults that depend on the role or on another key (Spec 9.2).
	l.applyDerived()

	// The rules of each key (Spec 9.2), then the rules across keys (Spec 9.8).
	problems, refused := validateTags(l.cfg, l.cfg.Process.DevMode)
	l.addAll(problems)
	l.refused = refused
	l.validateKeys()
	l.runChecks()
}

// ConfigPath returns the path of the YAML file: PLUMBLINE_CONFIG_FILE, or
// /etc/plumbline/config.yaml (Spec 9.3).
func ConfigPath(getenv func(string) string) string {
	if v := getenv(EnvConfigFile); v != "" {
		return v
	}
	return DefaultConfigFile
}
