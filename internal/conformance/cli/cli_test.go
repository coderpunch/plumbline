// Package cli is test CT-07 (Spec 13.2): the CLI contract at each CLI
// update (Spec 5.4.6 "The checks for each CLI update", Spec 13.1.5). It has
// one contract for each pin: the directory testdata/<version> holds the
// option list of the pinned CLI and two dry runs of the sample repository,
// recorded with testdata/record.sh from the image of images/job/Dockerfile
// (Spec 13.1.3 "Recorded reports and repository caches"). The tests check:
//
//   - the pin: the job image, the stub image and the fixture name one CLI
//     version and one image digest;
//   - the fixed keys (FR-JOBCFG-001, Spec 5.4.1): each key of a config.json
//     of internal/jobconfig is an option of the pinned CLI with its type and
//     its allowed values;
//   - the global options that let code run (FR-EXEC-011, FR-JOBCFG-003,
//     Spec 5.4.5): the reviewed list of the pin covers each global-only
//     option, and the policy of internal/config applies each class;
//   - the report shape and the line "Repository finished" (FR-RPT-001,
//     Spec 7.6, Spec 5.3): the recorded files have the fields that the
//     ingest reads, and the ingest of internal/ingest reads them.
package cli

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/ingest"
)

// repoRoot is the root of the repository.
var repoRoot = filepath.Join("..", "..", "..")

// fixtureRepo is the repository name of the recorded dry runs (record.sh).
const fixtureRepo = "coderpunch/plumbline-sandbox-ct07"

// pin is the pinned CLI of the release.
type pin struct {
	Version string // for example 45.3.2
	Digest  string // sha256:... of ghcr.io/renovatebot/renovate:<Version>
}

var (
	fromRe  = regexp.MustCompile(`(?m)^FROM ghcr\.io/renovatebot/renovate:([0-9]+\.[0-9]+\.[0-9]+)@(sha256:[0-9a-f]{64})\s*$`)
	labelRe = regexp.MustCompile(`plumbline\.h3x\.cat/renovate-version="([^"]+)"`)
)

// readPin reads the base image and the version label of a Dockerfile.
func readPin(t *testing.T, dockerfile string) pin {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, dockerfile))
	if err != nil {
		t.Fatal(err)
	}
	m := fromRe.FindSubmatch(b)
	l := labelRe.FindSubmatch(b)
	if m == nil || l == nil {
		t.Fatalf("%s: no pinned FROM ghcr.io/renovatebot/renovate:<version>@sha256 or no renovate-version label", dockerfile)
	}
	if string(l[1]) != string(m[1]) {
		t.Fatalf("%s: label renovate-version %s, base image %s (Spec 5.3.2 check 3)", dockerfile, l[1], m[1])
	}
	return pin{Version: string(m[1]), Digest: string(m[2])}
}

// currentPin returns the pin of the job image and its fixture directory.
// A pin without a fixture fails: each CLI update records its contract
// (Spec 13.1.5, Spec 5.4.6).
func currentPin(t *testing.T) (pin, string) {
	t.Helper()
	p := readPin(t, "images/job/Dockerfile")
	dir := filepath.Join("testdata", p.Version)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("CT-07: no CLI contract for the pin %s: run testdata/record.sh %s and review testdata/%s/global-options.txt",
			p.Version, p.Version, p.Version)
	}
	return p, dir
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// CT-07: the job image and the stub image (Spec 13.1.2, D-1) pin one CLI;
// the fixture was recorded from that image, and each recorded file has the
// checksum of its SOURCE file.
func TestCT07Pin(t *testing.T) {
	p, dir := currentPin(t)
	if stub := readPin(t, "images/job-stub/Dockerfile"); stub != p {
		t.Errorf("the stub image pins %+v, the job image %+v (Spec 13.1.2)", stub, p)
	}
	src := string(readFile(t, filepath.Join(dir, "SOURCE")))
	if !strings.Contains(src, "CLI image: ghcr.io/renovatebot/renovate@"+p.Digest+"\n") {
		t.Fatalf("SOURCE does not name the image %s of the pin; record the fixture again", p.Digest)
	}
	sumRe := regexp.MustCompile(`(?m)^([0-9a-f]{64})  (\S+)$`)
	files := map[string]bool{}
	for _, m := range sumRe.FindAllStringSubmatch(src, -1) {
		sum := sha256.Sum256(readFile(t, filepath.Join(dir, m[2])))
		if hex.EncodeToString(sum[:]) != m[1] {
			t.Errorf("%s: the SHA-256 differs from SOURCE", m[2])
		}
		files[m[2]] = true
	}
	for _, f := range []string{"options.json", "dry-run-full/report.json", "dry-run-full/log.ndjson",
		"host-error/report.json", "host-error/log.ndjson"} {
		if !files[f] {
			t.Errorf("SOURCE has no checksum of %s", f)
		}
	}
}

// option is one entry of options.json: the option definition of the CLI
// (renovate/lib/config/options/index.ts, dumped by testdata/dump-options.mjs).
type option struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	SubType       string   `json:"subType"`
	GlobalOnly    bool     `json:"globalOnly"`
	AllowedValues []any    `json:"allowedValues"`
	Parents       []string `json:"parents"`
	Experimental  bool     `json:"experimental"`
}

// options reads options.json of the pin by name. Some names have more than
// one definition with other parents (for example a host rule key).
func options(t *testing.T, dir string) map[string][]option {
	t.Helper()
	var list []option
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "options.json")), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) < 100 {
		t.Fatalf("options.json has %d options; the dump failed", len(list))
	}
	out := map[string][]option{}
	for _, o := range list {
		out[o.Name] = append(out[o.Name], o)
	}
	return out
}

// lookup returns the definition of name under parent ("" for the top level).
func lookup(opts map[string][]option, name, parent string) (option, bool) {
	for _, o := range opts[name] {
		if parent == "" && len(o.Parents) == 0 {
			return o, true
		}
		if parent != "" && (len(o.Parents) == 0 || slices.Contains(o.Parents, parent)) {
			return o, true
		}
	}
	return option{}, false
}

// typeOK checks a JSON value against the option type of the CLI.
func typeOK(o option, v any) bool {
	switch o.Type {
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return false
}

// checkKey checks one key of config.json against the CLI options: it is an
// option, its value has the option type and is one of allowedValues, and
// the members of an object or of the objects of a list are options with
// the key as parent.
func checkKey(t *testing.T, opts map[string][]option, path, key, parent string, v any) {
	t.Helper()
	o, ok := lookup(opts, key, parent)
	if !ok {
		t.Errorf("%s: the CLI has no option %q (parent %q)", path, key, parent)
		return
	}
	if !typeOK(o, v) {
		t.Errorf("%s: value %v does not have the option type %s", path, v, o.Type)
		return
	}
	if len(o.AllowedValues) > 0 {
		vals := []any{v}
		if l, isList := v.([]any); isList {
			vals = l
		}
		for _, x := range vals {
			if !slices.ContainsFunc(o.AllowedValues, func(a any) bool { return fmt.Sprint(a) == fmt.Sprint(x) }) {
				t.Errorf("%s: value %v is not in allowedValues %v", path, x, o.AllowedValues)
			}
		}
	}
	switch vv := v.(type) {
	case map[string]any:
		if key == "force" && parent == "" {
			// force holds top-level options that win over all layers
			// (renovate/lib/config/options/index.ts force).
			for _, k := range sortedKeys(vv) {
				checkKey(t, opts, path+"."+k, k, "", vv[k])
			}
			return
		}
		if !hasChildren(opts, key) {
			return // a free object, for example secrets or customEnvVariables
		}
		for _, k := range sortedKeys(vv) {
			checkKey(t, opts, path+"."+k, k, key, vv[k])
		}
	case []any:
		if o.SubType != "object" || !hasChildren(opts, key) {
			return
		}
		for i, x := range vv {
			if m, isObj := x.(map[string]any); isObj {
				for _, k := range sortedKeys(m) {
					checkKey(t, opts, fmt.Sprintf("%s[%d].%s", path, i, k), k, key, m[k])
				}
			}
		}
	}
}

// hasChildren reports whether an option is the parent of other options.
func hasChildren(opts map[string][]option, parent string) bool {
	for _, list := range opts {
		for _, o := range list {
			if slices.Contains(o.Parents, parent) {
				return true
			}
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// decodeJSON decodes data with json.Number.
func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// CT-07, FR-JOBCFG-001, Spec 5.4.1: each fixed key of config.FixedKeys is
// an option of the pinned CLI; toolSettings.nodeMaxMemory is its one nested
// fixed key.
func TestCT07FixedKeysAreOptions(t *testing.T) {
	_, dir := currentPin(t)
	opts := options(t, dir)
	for _, k := range config.FixedKeys {
		if _, ok := lookup(opts, k, ""); !ok {
			t.Errorf("the fixed key %q is not an option of the pinned CLI", k)
		}
	}
	if _, ok := lookup(opts, "nodeMaxMemory", "toolSettings"); !ok {
		t.Error("toolSettings.nodeMaxMemory is not an option of the pinned CLI")
	}
}

// CT-07, FR-JOBCFG-001, Spec 5.4.1 to 5.4.4: each key of the config.json of
// internal/jobconfig, for the pools of the coderpunch configuration of
// Spec 12.10 (with the dry-run pool) and a remediate job, has the type and
// the allowed values of the pinned CLI.
func TestCT07ConfigJSONKeys(t *testing.T) {
	_, dir := currentPin(t)
	opts := options(t, dir)
	for _, tc := range buildCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			v, ok := decodeJSON(t, tc.configJSON).(map[string]any)
			if !ok {
				t.Fatal("config.json is not an object")
			}
			for _, k := range config.FixedKeys {
				if _, set := v[k]; !set && !slices.Contains(tc.optionalFixed, k) {
					t.Errorf("config.json has no fixed key %q (Spec 5.4.1)", k)
				}
			}
			for _, k := range sortedKeys(v) {
				checkKey(t, opts, k, k, "", v[k])
			}
		})
	}
}

// reviewedClass is a class of global-options.txt.
type reviewedClass string

const (
	classExec    reviewedClass = "exec"
	classFixed   reviewedClass = "fixed"
	classRefused reviewedClass = "refused"
	classOther   reviewedClass = "other"
)

// reviewed reads global-options.txt of the pin.
func reviewed(t *testing.T, dir string) map[string]reviewedClass {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "global-options.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]reviewedClass{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			t.Fatalf("global-options.txt: line %q is not <option> <class>", sc.Text())
		}
		c := reviewedClass(fields[1])
		if !slices.Contains([]reviewedClass{classExec, classFixed, classRefused, classOther}, c) {
			t.Fatalf("global-options.txt: unknown class %q", c)
		}
		if _, dup := out[fields[0]]; dup {
			t.Fatalf("global-options.txt: %s twice", fields[0])
		}
		out[fields[0]] = c
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// sample returns a value of the option type that turns the option on.
func sample(o option) any {
	switch o.Type {
	case "boolean":
		return true
	case "integer":
		return int64(1)
	case "array":
		if len(o.AllowedValues) > 0 {
			return []any{o.AllowedValues[0]}
		}
		return []any{"x"}
	case "object":
		return map[string]any{"x": "y"}
	}
	if len(o.AllowedValues) > 0 {
		return o.AllowedValues[0]
	}
	return "x"
}

// CT-07, FR-EXEC-011, FR-JOBCFG-003, Spec 5.4.5 and Spec 9.5: the list of
// the global options that let code run. Each global-only option of the
// pinned CLI has a reviewed class, and each class has its policy in
// config.CheckLayerPolicy: an exec option only in the pool layer, a fixed
// or refused option in no layer. The exec options and the fixed keys of
// internal/config are global-only in the pin, so a repository cannot set
// them. allowedUnsafeExecutions has the values of the table of Spec 5.4.5.
func TestCT07ExecOptions(t *testing.T) {
	_, dir := currentPin(t)
	opts := options(t, dir)
	rev := reviewed(t, dir)

	global := map[string]option{}
	for name, list := range opts {
		for _, o := range list {
			if o.GlobalOnly {
				global[name] = o
			}
		}
	}
	for _, name := range sortedKeys(global) {
		if _, ok := rev[name]; !ok {
			t.Errorf("the global-only option %q of the pin has no reviewed class: add it to global-options.txt "+
				"and to config.ExecOptions if it lets job code run (Spec 5.4.6 check 1)", name)
		}
	}
	for _, name := range sortedKeys(rev) {
		if _, ok := global[name]; !ok {
			t.Errorf("global-options.txt names %q, which is not a global-only option of the pin", name)
		}
	}

	var execs []string
	for _, name := range sortedKeys(rev) {
		c := rev[name]
		o, ok := global[name]
		if !ok {
			continue
		}
		rc := config.RenovateConfig{name: sample(o)}
		pool := config.CheckLayerPolicy(config.LayerPool, "pools[0].renovateConfig", rc)
		tenant := config.CheckLayerPolicy(config.LayerTenant, "tenants[0].renovateConfig", rc)
		switch c {
		case classExec:
			execs = append(execs, name)
			if len(tenant) == 0 {
				t.Errorf("exec option %s: the tenant layer accepts it (Spec 9.5, ADR-016)", name)
			}
			if name == "allowShellExecutorForPostUpgradeCommands" {
				rc["allowedCommands"] = []any{"^npm ci$"}
				pool = config.CheckLayerPolicy(config.LayerPool, "pools[0].renovateConfig", rc)
			}
			if len(pool) != 0 {
				t.Errorf("exec option %s: the pool layer refuses it: %v", name, pool)
			}
		case classFixed:
			if !slices.Contains(config.FixedKeys, name) {
				t.Errorf("%s has the class fixed, but config.FixedKeys does not have it", name)
			}
			fallthrough
		case classRefused:
			if len(pool) == 0 || len(tenant) == 0 {
				t.Errorf("%s option %s: a layer accepts it (pool %v, tenant %v)", c, name, pool, tenant)
			}
		case classOther:
			if slices.Contains(config.ExecOptions, name) || slices.Contains(config.FixedKeys, name) {
				t.Errorf("%s has the class other, but internal/config lists it", name)
			}
		}
	}
	want := slices.Clone(config.ExecOptions)
	slices.Sort(want)
	if !slices.Equal(execs, want) {
		t.Errorf("exec options of the review %v, config.ExecOptions %v", execs, want)
	}
	for _, name := range config.ExecOptions {
		if !global[name].GlobalOnly {
			t.Errorf("exec option %s is not global-only in the pin: a repository could set it", name)
		}
	}
	unsafe := global["allowedUnsafeExecutions"]
	var vals []string
	for _, v := range unsafe.AllowedValues {
		vals = append(vals, fmt.Sprint(v))
	}
	if want := []string{"bazelModDeps", "goGenerate", "gradleWrapper", "mise", "pixi"}; !slices.Equal(vals, want) {
		t.Errorf("allowedUnsafeExecutions has the values %v; the table of Spec 5.4.5 lists %v", vals, want)
	}
	if b := global["binarySource"]; !slices.ContainsFunc(b.AllowedValues, func(v any) bool { return v == "install" }) ||
		!slices.ContainsFunc(b.AllowedValues, func(v any) bool { return v == "global" }) {
		t.Errorf("binarySource allows %v; the job config uses install and global (Spec 5.4.1)", b.AllowedValues)
	}
}

// recording is one recorded dry run.
type recording struct {
	name   string
	report []byte
	log    []byte
}

func recordings(t *testing.T, dir string) []recording {
	t.Helper()
	var out []recording
	for _, n := range []string{"dry-run-full", "host-error"} {
		out = append(out, recording{name: n,
			report: readFile(t, filepath.Join(dir, n, "report.json")),
			log:    readFile(t, filepath.Join(dir, n, "log.ndjson"))})
	}
	return out
}

// logLines returns the JSON lines of a debug log with the message msg.
func logLines(t *testing.T, log []byte, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range bytes.Split(log, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		v, ok := decodeJSON(t, line).(map[string]any)
		if !ok {
			t.Fatalf("a debug log line is not a JSON object: %.80s", line)
		}
		if v["msg"] == msg {
			out = append(out, v)
		}
	}
	return out
}

// reportKeys are the members of a report entry (Spec 7.6 "Inputs";
// renovate/lib/instrumentation/types.ts:L49-L84).
var reportKeys = []string{"problems", "branches", "packageFiles", "libYearsWithStatus", "platform", "defaultBranch",
	"dependencyDashboardIssue", "configFileName", "status", "onboardingPrNumber"}

// cliStatuses are the values of cli_status (Spec 7.6,
// renovate/lib/workers/repository/result.ts:L20-L43).
var cliStatuses = []string{"disabled", "onboarded", "activated", "onboarding", "unknown"}

var cliResultRe = regexp.MustCompile(`^[a-z][a-z-]{0,39}$`)

// CT-07, FR-RPT-001, Spec 7.6 "Inputs": the recorded reports decode with
// the decoder of the ingest; the entry of the repository has only the
// members of Spec 7.6, each with its JSON type; a package file has
// packageFile and deps; libYearsWithStatus has the totals of Spec 7.6.
func TestCT07ReportShape(t *testing.T) {
	_, dir := currentPin(t)
	for _, rec := range recordings(t, dir) {
		t.Run(rec.name, func(t *testing.T) {
			v, err := ingest.Decode(rec.report)
			if err != nil {
				t.Fatalf("the report does not decode with the ingest decoder: %v", err)
			}
			root, ok := v.(ingest.Object)
			if !ok {
				t.Fatal("the report is not an object")
			}
			repos, ok := root.Object("repositories")
			if !ok || len(repos) != 1 || repos[0].Key != fixtureRepo {
				t.Fatalf("repositories %v, want the one entry %s", repos, fixtureRepo)
			}
			entry, ok := repos[0].Value.(ingest.Object)
			if !ok {
				t.Fatal("the entry is not an object")
			}
			for _, m := range entry {
				if !slices.Contains(reportKeys, m.Key) {
					t.Errorf("the entry has the member %q, which Spec 7.6 does not list: review the ingest", m.Key)
				}
			}
			for _, k := range []string{"problems", "branches"} {
				if x, _ := entry.Get(k); !isList(x) {
					t.Errorf("%s is not a list", k)
				}
			}
			pf, ok := entry.Object("packageFiles")
			if !ok {
				t.Fatal("packageFiles is not an object")
			}
			for _, mgr := range pf {
				files, _ := mgr.Value.([]any)
				for _, f := range files {
					fo, _ := f.(ingest.Object)
					if name, ok := fo.String("packageFile"); !ok || name == "" {
						t.Errorf("manager %s: a package file without packageFile", mgr.Key)
					}
					if deps, _ := fo.Get("deps"); !isList(deps) {
						t.Errorf("manager %s: deps is not a list", mgr.Key)
					}
				}
			}
			if s, ok := entry.Get("status"); ok {
				if str, isStr := s.(string); !isStr || !slices.Contains(cliStatuses, str) {
					t.Errorf("status %v is not a cli_status value", s)
				}
			}
			if ly, ok := entry.Object("libYearsWithStatus"); ok {
				lib, _ := ly.Object("libYears")
				ds, _ := ly.Object("dependencyStatus")
				if _, ok := lib.Get("total"); !ok {
					t.Error("libYearsWithStatus.libYears has no total")
				}
				for _, k := range []string{"outdated", "total"} {
					if _, ok := ds.Get(k); !ok {
						t.Errorf("libYearsWithStatus.dependencyStatus has no %s", k)
					}
				}
			}
		})
	}
	// The run with lookups has package files and LibYears (Spec 7.6).
	full := recordings(t, dir)[0]
	if !bytes.Contains(full.report, []byte(`"packageFile":"package.json"`)) || !bytes.Contains(full.report, []byte(`"libYearsWithStatus"`)) {
		t.Error("dry-run-full: the report has no package file or no libYearsWithStatus")
	}
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

// CT-07, Spec 5.3 wrapper notes and Spec 7.6 "Job result (I-08)": the line
// "Repository finished" of the pinned CLI, the line that the wrapper greps
// ("msg":"Repository finished", images/job/plumbline-job.sh) and the
// ingest reads: one line, with result, status, exitCode and durationMs in
// the ranges of Spec 7.6 when the run ends with a result. The statistics
// lines of the ingest (HTTP statistics, HTTP cache statistics, Datasource
// cache statistics; Spec 6.10) have their fields.
func TestCT07RepositoryFinishedLine(t *testing.T) {
	_, dir := currentPin(t)
	wrapper := readFile(t, filepath.Join(repoRoot, "images", "job", "plumbline-job.sh"))
	if !bytes.Contains(wrapper, []byte(`'"msg":"Repository finished"'`)) {
		t.Fatal("the wrapper no longer greps the line Repository finished")
	}
	for _, rec := range recordings(t, dir) {
		t.Run(rec.name, func(t *testing.T) {
			if !bytes.Contains(rec.log, []byte(`"msg":"Repository finished"`)) {
				t.Fatal("the log has no text \"msg\":\"Repository finished\", which the wrapper greps")
			}
			lines := logLines(t, rec.log, "Repository finished")
			if len(lines) != 1 {
				t.Fatalf("%d lines Repository finished, want 1", len(lines))
			}
			f := lines[0]
			if f["repository"] != fixtureRepo {
				t.Errorf("repository %v", f["repository"])
			}
			d, ok := f["durationMs"].(json.Number)
			if n, err := d.Int64(); !ok || err != nil || n < 0 || n > ingest.MaxDurationMS {
				t.Errorf("durationMs %v is not an integer from 0 to %d", f["durationMs"], ingest.MaxDurationMS)
			}
			if rec.name != "host-error" {
				return
			}
			// The platform local of the dry run stops after the lookup, so
			// only the run that ends with a host error has a result.
			if r, _ := f["result"].(string); !cliResultRe.MatchString(r) || r != "external-host-error" {
				t.Errorf("result %v", f["result"])
			}
			if s, _ := f["status"].(string); !slices.Contains(cliStatuses, s) {
				t.Errorf("status %v is not a cli_status value", f["status"])
			}
			if e, ok := f["exitCode"].(json.Number); !ok || e.String() != "7" {
				t.Errorf("exitCode %v, want 7 (external-host-error, Spec 5.9)", f["exitCode"])
			}
		})
	}
	full := recordings(t, dir)[0]
	stats := logLines(t, full.log, "HTTP statistics")
	if len(stats) != 1 {
		t.Fatalf("%d lines HTTP statistics", len(stats))
	}
	hosts, _ := stats[0]["hosts"].(map[string]any)
	h, _ := hosts["registry.npmjs.org"].(map[string]any)
	if _, ok := h["count"].(json.Number); !ok {
		t.Errorf("HTTP statistics: hosts.registry.npmjs.org.count is absent: %v", stats[0])
	}
	for _, msg := range []string{"HTTP cache statistics", "Datasource cache statistics", "Repository config"} {
		if len(logLines(t, full.log, msg)) == 0 {
			t.Errorf("the log has no line %q (Spec 7.6, Spec 6.10)", msg)
		}
	}
}
