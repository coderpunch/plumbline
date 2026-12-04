package config

import (
	"fmt"
	"strings"
	"testing"
)

// TestFileFormat checks the file format rules of Spec 9.8: YAML 1.2
// booleans, no duplicate key, no anchor or alias, an unknown key at every
// level stops the start.
func TestFileFormat(t *testing.T) {
	cases := []struct {
		name, yaml, path, text string
	}{
		// "A unit test with enabled: yes checks the rule." (Spec 9.8)
		{"enabled: yes", "api:\n  enabled: yes\n", "api.enabled", "must be true or false"},
		{"on", "rbac:\n  enabled: on\n", "rbac.enabled", "must be true or false"},
		{"y", "rbac:\n  enabled: y\n", "rbac.enabled", "must be true or false"},
		{"True", "rbac:\n  enabled: True\n", "rbac.enabled", "must be true or false"},
		{"quoted bool", "rbac:\n  enabled: \"true\"\n", "rbac.enabled", "must be true or false"},
		{"duplicate key", "api:\n  enabled: true\n  enabled: false\n", "api.enabled", "duplicate key"},
		{"duplicate top key", "api: {}\napi: {}\n", "api", "duplicate key"},
		{"anchor", "api: &a\n  enabled: true\n", "api", "anchors are not allowed"},
		{"alias", "ui:\n  csp:\n    formAction: &x \"'self'\"\n    imgSrc: *x\n", "ui.csp.formAction", "anchors are not allowed"},
		{"merge key", "api:\n  <<: {enabled: true}\n", "api", "merge keys"},
		{"unknown top key", "apis: {}\n", "apis", "unknown key"},
		{"unknown nested key", "depot:\n  kv:\n    coldStart:\n      maxWaitTime: 1m\n", "depot.kv.coldStart.maxWaitTime", "unknown key"},
		{"unknown key in a list item", "pools:\n  - name: p\n    image: x\n    imageTag: y\n", "pools[0].imageTag", "unknown key"},
		{"null value", "timeZone:\n", "timeZone", "null"},
		{"int as string", "server:\n  httpPort: \"8080\"\n", "server.httpPort", "must be an integer"},
		{"hex int", "server:\n  httpPort: 0x1F90\n", "server.httpPort", "must be an integer"},
		{"float as int", "server:\n  httpPort: 80.5\n", "server.httpPort", "must be an integer"},
		{"list for scalar", "timeZone: [UTC]\n", "timeZone", "must be a string"},
		{"scalar for list", "webhook:\n  baseBranches: main\n", "webhook.baseBranches", "must be a list"},
		{"scalar for section", "server: 8080\n", "server", "must be a mapping"},
		{"custom tag", "timeZone: !zone UTC\n", "timeZone", "tag"},
		{"duration without unit", "webhook:\n  debounce: 10\n", "webhook.debounce", "duration"},
		{"negative duration", "webhook:\n  debounce: -1s\n", "webhook.debounce", "negative"},
		{"renovateConfig list", "pools:\n  - name: p\n    image: x\n    renovateConfig: [a]\n", "pools[0].renovateConfig", "must be a mapping"},
		{"anchor in renovateConfig", "tenants:\n  - id: t\n    orgs: [o]\n    renovateConfig:\n      a: &v 1\n      b: *v\n", "tenants[0].renovateConfig.a", "anchors are not allowed"},
		{"duplicate in renovateConfig", "tenants:\n  - id: t\n    orgs: [o]\n    renovateConfig:\n      a: 1\n      a: 2\n", "tenants[0].renovateConfig.a", "duplicate key"},
		{"missing required", "tenants:\n  - orgs: [o]\n", "tenants[0].id", "is required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newFixture(RoleController, minimalYAML+c.yaml).wantProblem(t, c.path, c.text)
		})
	}
}

// TestSchedulerOffIsString: the scheduler value off is a string, and a
// pool key kv: off is the enum value, not false (Spec 9.8).
func TestSchedulerOffIsString(t *testing.T) {
	yaml := minimalYAML + `schedulers:
  all: off
  libyearsRepair: "off"
pools:
  - name: p
    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:` + strings.Repeat("0", 64) + `
    depot: {kv: off, http: false, state: false}
`
	cfg := newFixture(RoleController, yaml).mustLoad(t)
	if !cfg.Schedulers.All.IsOff() || !cfg.Schedulers.LibyearsRepair.IsOff() {
		t.Errorf("off not read: %q %q", cfg.Schedulers.All, cfg.Schedulers.LibyearsRepair)
	}
	if cfg.Pools[0].Depot.KV != "off" {
		t.Errorf("depot.kv = %q, want off", cfg.Pools[0].Depot.KV)
	}
}

// TestEmptyAndMissingFile: the start fails without a readable file.
func TestEmptyAndMissingFile(t *testing.T) {
	f := newFixture(RoleController, "")
	f.wantProblem(t, "", "empty")
	delete(f.files, configPath)
	f.wantProblem(t, "", "cannot read the configuration file")
	f.files[configPath] = "a: [\n"
	f.wantProblem(t, "", "not valid YAML")
}

// TestOneDocument: Spec 9.8 File format, "An unknown key stops the start, at
// every level (ADR-016)" (FR-CFG-002). The file holds one YAML document: a
// second document is refused, not dropped without a check. Design choice:
// an empty second document (a trailing "---") is refused too.
func TestOneDocument(t *testing.T) {
	for name, yaml := range map[string]string{
		"second document":     minimalYAML + "---\nlimits: {jobTimeoutMinutes: 999}\nbogusKey: 1\n",
		"empty second":        minimalYAML + "---\n",
		"invalid second":      minimalYAML + "---\na: [\n",
		"comment after start": minimalYAML + "---\n# nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			newFixture(RoleController, yaml).wantOneProblem(t, "", "one YAML document")
		})
	}
	for name, yaml := range map[string]string{
		"leading marker": "---\n" + minimalYAML,
		"end marker":     minimalYAML + "...\n",
	} {
		t.Run(name, func(t *testing.T) { newFixture(RoleController, yaml).mustLoad(t) })
	}
}

// TestAllProblemsInOneList: the load collects all problems and reports them
// in one error (Spec 9.8 "Report"; prototype:internal/config/config.go:
// L422-L424).
func TestAllProblemsInOneList(t *testing.T) {
	f := newFixture(RoleController, "schemaVersion: 2\nserver:\n  httpPort: 0\napi:\n  enabled: yes\n")
	cfg, problems := f.load()
	if cfg != nil {
		t.Fatal("want nil config")
	}
	err := Err(problems)
	for _, want := range []string{"schemaVersion", "server.httpPort", "api.enabled", "github.appId"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %s: %v", want, err)
		}
	}
	if n := strings.Count(err.Error(), "\n  - "); n < 4 {
		t.Errorf("want one line for each problem, got %d lines", n)
	}
}

// TestCron checks the cron rules of Spec 4.4.3 with the cases of its M0
// conformance list that a syntax check decides.
func TestCron(t *testing.T) {
	ok := []string{
		"0 0,4,8,12,16,20 * * *", "0 * * * *", "10 0 * * *", "20 0 * * 0", "20 0 * * 7",
		"30 0 1 * *", "5 * * * *", "20 * * * *", "*/15 9-17 * * 1-5", "0 0 1 * 1", "0-30/5 * * * *",
	}
	bad := map[string]string{
		"0 0 * * * *":         "seconds field",
		"0 0 L * *":           "L is not allowed",
		"0 0 * * 1#2":         "# is not allowed",
		"0 0 15W * *":         "W is not allowed",
		"0 0 ? * *":           "? is not allowed",
		"CRON_TZ=UTC 0 * * *": "CRON_TZ=",
		"TZ=UTC 0 * * * *":    "TZ=",
		"@hourly":             "descriptors",
		"0 0 * JAN *":         "names are not allowed",
		"0 0 * * MON":         "names are not allowed",
		"60 * * * *":          "outside 0-59",
		"0 24 * * *":          "outside 0-23",
		"0 0 0 * *":           "outside 1-31",
		"0 0 * 13 *":          "outside 1-12",
		"0 0 * * 8":           "outside 0-7",
		"5-1 * * * *":         "reversed",
		"*/0 * * * *":         "positive",
		// go-cron, the parser of the schedulers, refuses a step that is not
		// less than the size of its range (Spec 4.4.3, Spec 9.8).
		"*/60 * * * *":   "minute field: step (60) must be less than range size (60)",
		"0 */24 * * *":   "hour field: step (24) must be less than range size (24)",
		"0 0 */31 * *":   "day of month field: step (31) must be less than range size (31)",
		"0 0 1 */12 *":   "month field: step (12) must be less than range size (12)",
		"0 0 * * */8":    "day of week field: step (8) must be less than range size (8)",
		"0 5-10/6 * * *": "hour field: step (6) must be less than range size (6)",
		"5/2 * * * *":    "needs * or a range",
		"* * * *":        "five fields",
		"":               "required",
	}
	for _, s := range ok {
		if err := Cron(s).check(); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for s, want := range bad {
		err := Cron(s).check()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", s, err, want)
		}
	}
	if Scheduler("always").check() != nil || Scheduler("off").check() != nil || OffOrCron("always").check() == nil {
		t.Error("scheduler values")
	}
}

// TestQuantity checks the quantity parse (Spec 9.2 type quantity).
func TestQuantity(t *testing.T) {
	for s, want := range map[string]int64{"32Mi": 33554432, "16Gi": 17179869184, "1": 1, "1k": 1000, "1.5Gi": 1610612736} {
		q, err := parseQuantity(s)
		if err != nil || q.Bytes() != want {
			t.Errorf("%s: %d, %v; want %d", s, q.Bytes(), err, want)
		}
	}
	if Quantity("500m").MilliValue() != 500 || Quantity("2").MilliValue() != 2000 {
		t.Error("MilliValue")
	}
	for _, s := range []string{"", "-1Gi", "1GB", "1e3", "Gi", "1.Gi"} {
		if _, err := parseQuantity(s); err == nil {
			t.Errorf("%q: want an error", s)
		}
	}
}

// TestSecretNeverPrints: a secret value never reaches a log line
// (Spec 9.3, Spec 11).
func TestSecretNeverPrints(t *testing.T) {
	s := NewSecret("hunter2-hunter2-hunter2")
	for _, out := range []string{fmt.Sprint(s), fmt.Sprintf("%v %s %+v %#v", s, s, s, s), fmt.Sprintf("%+v", Secrets{WebhookSecret: s})} {
		if strings.Contains(out, "hunter2") {
			t.Errorf("secret printed: %s", out)
		}
	}
	b, _ := s.MarshalJSON()
	if strings.Contains(string(b), "hunter2") {
		t.Error("secret in JSON")
	}
}

// TestSecretFileRules: one final line break is removed; an empty file is
// refused; two-line files (Spec 9.3).
func TestSecretFileRules(t *testing.T) {
	read := func(content string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(content), nil }
	}
	if s, err := readSecretFile(read("abc\n"), "/f"); err != nil || s != "abc" {
		t.Errorf("final line break: %q %v", s, err)
	}
	if s, err := readSecretFile(read("abc\n\n"), "/f"); err != nil || s != "abc\n" {
		t.Errorf("only one line break is removed: %q %v", s, err)
	}
	if _, err := readSecretFile(read("\n"), "/f"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty file: %v", err)
	}
	if _, err := splitSecretLines("a\nb\nc", 2); err == nil {
		t.Error("three lines must fail")
	}
	if l, err := splitSecretLines("a\nb", 2); err != nil || len(l) != 2 {
		t.Errorf("two lines: %v %v", l, err)
	}
}
