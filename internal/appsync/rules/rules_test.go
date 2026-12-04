package rules

import (
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// TestMatchRegexOrGlobList: the vectors of renovate/lib/util/string-match.spec.ts
// (matchRegexOrGlobList, matchRegexOrGlob) for Spec 4.3.1 (EE-018).
func TestMatchRegexOrGlobList(t *testing.T) {
	cases := []struct {
		in       string
		patterns []string
		want     bool
	}{
		{"", nil, false},
		{"test", nil, false},
		{"test", []string{"/test2/"}, false},
		{"test", []string{"/test2/", "/test/"}, true},
		{"test", []string{"/TEST/i"}, true},
		{"test", []string{"/TEST/"}, false},
		{"test", []string{"!/test3/", "/test4/"}, false},
		{"test", []string{"!/test3/", "/te/"}, true},
		{"test", []string{"!/test3/", "!/test/"}, false},
		{"test", []string{"!/test3/"}, true},
		{"test", []string{"test"}, true},
		{"TEST", []string{"test"}, true}, // nocase
		{"test", []string{"!test"}, false},
		{"other", []string{"!test"}, true},
		{"test", []string{"*"}, true},
		{"test", []string{"tes*"}, true},
		{"test", []string{"t?st"}, true},
		{"test", []string{"t[ae]st"}, true},
		{"test", []string{"t[!e]st"}, false},
		{"test", []string{"{foo,test}"}, true},
		{"test", []string{"#test"}, false},
	}
	for _, c := range cases {
		l, err := Compile(c.patterns)
		if err != nil {
			t.Fatalf("%v: %v", c.patterns, err)
		}
		if got := l.Match(c.in); got != c.want {
			t.Errorf("match(%q, %q) = %v, want %v", c.in, c.patterns, got, c.want)
		}
	}
}

// TestAutodiscoverFilter: the filter cases of
// renovate/lib/workers/global/autodiscover.spec.ts and the example of Spec 4.3.1.
func TestAutodiscoverFilter(t *testing.T) {
	cases := []struct {
		name    string
		filter  []string
		repo    string
		selects bool
	}{
		{"empty filter selects all", nil, "coderpunch/anything", true},
		{"glob", []string{"project/re*"}, "project/repo", true},
		{"glob no match", []string{"project/re*"}, "project/another-repo", false},
		{"glob star does not cross a slash", []string{"project/*"}, "project/a/b", false},
		{"dot: true", []string{"project/*"}, "project/.github", true},
		{"nocase glob", []string{"PROJECT/repo"}, "project/REPO", true},
		{"regex i", []string{"/project/RE*./i"}, "project/repo", true},
		{"regex without i", []string{"/project/RE*./"}, "project/repo", false},
		{"negative glob only", []string{"!project/repo"}, "project/repo", false},
		{"negative glob only, other repo", []string{"!project/repo"}, "project/another-repo", true},
		{"regex alternatives", []string{"/project/(?:repo|another-repo)/"}, "project/another-repo", true},
		{"spec example: in", []string{"coderpunch/*", "!coderpunch/archive-*", "!/^coderpunch/tmp-.+$/i"}, "coderpunch/h3xinfra-apps", true},
		{"spec example: archive", []string{"coderpunch/*", "!coderpunch/archive-*", "!/^coderpunch/tmp-.+$/i"}, "coderpunch/archive-old", false},
		{"spec example: tmp", []string{"coderpunch/*", "!coderpunch/archive-*", "!/^coderpunch/tmp-.+$/i"}, "coderpunch/TMP-x", false},
		{"spec example: other org", []string{"coderpunch/*", "!coderpunch/archive-*", "!/^coderpunch/tmp-.+$/i"}, "other/repo", false},
		{"globstar", []string{"org/**"}, "org/a/b", true},
		{"globstar zero segments", []string{"**/repo"}, "repo", true},
		{"pattern with a comma (YAML form)", []string{"org/{a,b}"}, "org/b", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, err := NewFilter(c.filter)
			if err != nil {
				t.Fatal(err)
			}
			if got := f.Selects(c.repo); got != c.selects {
				t.Errorf("Selects(%q) with %q = %v, want %v", c.repo, c.filter, got, c.selects)
			}
		})
	}
	if _, err := NewFilter([]string{"/a(/"}); err == nil {
		t.Error("a regular expression that does not compile must fail")
	}
}

func boolp(b bool) *bool { return &b }

func intp(i int) *int { return &i }

// TestResolverPriorityOffsetZero: Spec 9.2 repositoryRules: "For each field,
// the rule that wins among the rules that match and set the field gives the
// value." An exact rule that sets priorityOffset: 0 wins over a glob rule
// with 20; an exact rule without the key keeps the 20 of the glob rule.
func TestResolverPriorityOffsetZero(t *testing.T) {
	r, err := NewResolver([]config.RepositoryRule{
		{Match: []string{"coderpunch/*"}, PriorityOffset: intp(20)},
		{Match: []string{"coderpunch/warren"}, PriorityOffset: intp(0)},
		{Match: []string{"coderpunch/burrow"}, Enabled: boolp(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]int{"coderpunch/warren": 0, "coderpunch/burrow": 20, "coderpunch/other": 20, "x/y": 0} {
		if got := r.Resolve(repo).PriorityOffset; got != want {
			t.Errorf("%s: priorityOffset %d, want %d", repo, got, want)
		}
	}
}

// TestResolverPrecedence: Spec 9.2 repositoryRules: exact rules win over
// glob rules; within the same kind, higher precedence wins, then the later
// rule in the file.
func TestResolverPrecedence(t *testing.T) {
	rs := []config.RepositoryRule{
		{Name: "glob-high", Match: []string{"org/*"}, Precedence: 100, Enabled: boolp(false), PriorityOffset: intp(10),
			Schedule: &config.RuleSchedule{Cold: "35 * * * *"}},
		{Name: "exact", Match: []string{"org/app"}, Enabled: boolp(true),
			Schedule: &config.RuleSchedule{All: "off"}},
		{Name: "glob-late", Match: []string{"org/a*"}, Precedence: 100, PriorityOffset: intp(-5),
			Schedule: &config.RuleSchedule{Cold: "always"}},
	}
	r, err := NewResolver(rs)
	if err != nil {
		t.Fatal(err)
	}
	app := r.Resolve("org/app")
	if app.Enabled == nil || !*app.Enabled || app.Disabled() {
		t.Errorf("enabled of org/app: the exact rule must win over a glob rule with higher precedence")
	}
	if app.PriorityOffset != -5 {
		t.Errorf("priorityOffset %d: the later glob rule with the same precedence wins", app.PriorityOffset)
	}
	if v := app.Schedule[model.JobSchedulerCold]; v.Rule != "glob-late" || v.Value != "always" {
		t.Errorf("cold value %+v", v)
	}
	if v := app.Schedule[model.JobSchedulerAll]; v.Rule != "exact" || v.Value != "off" {
		t.Errorf("all value %+v", v)
	}
	if _, ok := app.Schedule[model.JobSchedulerHot]; ok {
		t.Error("no rule sets hot")
	}
	other := r.Resolve("org/zzz")
	if !other.Disabled() || other.PriorityOffset != 10 {
		t.Errorf("org/zzz: %+v", other)
	}
	if none := r.Resolve("x/y"); none.Enabled != nil || none.Schedule != nil || none.PriorityOffset != 0 {
		t.Errorf("x/y: %+v", none)
	}
	got := RuleSchedulers(rs)
	want := []model.SchedulerName{"cold-glob-high", "all-exact", "cold-glob-late"}
	if len(got) != len(want) {
		t.Fatalf("RuleSchedulers = %+v", got)
	}
	for i := range want {
		if got[i].Name != want[i] {
			t.Errorf("RuleSchedulers[%d] = %s, want %s", i, got[i].Name, want[i])
		}
	}
}

// TestResolverRunAndJobValues: the fields that the start and the job
// configuration read follow the same order (Spec 9.2 repositoryRules,
// ADR-016): class and jobTimeoutMinutes give the run values with the pool
// values as the fallback (Spec 5.6.3); hostRulesFiles of the strongest rule
// with the key give the credential set (Spec 6.3); any matching rule with
// trust untrusted marks the repository (Spec 6.3 "Read-only rules");
// Matching and All give the weakest rule first (Spec 5.4.2 layer 4).
func TestResolverRunAndJobValues(t *testing.T) {
	ip := func(v int) *int { return &v }
	rs := []config.RepositoryRule{
		{Name: "glob-high", Match: []string{"org/*"}, Precedence: 9, Class: "l", JobTimeoutMinutes: ip(40),
			HostRulesFiles: []config.Path{"/a"}},
		{Name: "exact", Match: []string{"org/app"}, Class: "s", HostRulesFiles: []config.Path{"/b"}},
		{Name: "glob-low", Match: []string{"org/a*"}, Trust: "untrusted"},
		{Name: "other", Match: []string{"x/*"}},
	}
	r, err := NewResolver(rs)
	if err != nil {
		t.Fatal(err)
	}
	pool := config.Pool{Name: "default", JobTimeoutMinutes: 30}
	tests := []struct {
		repo      string
		class     string
		minutes   int
		files     []config.Path
		untrusted bool
		matching  []string
	}{
		{"org/app", "s", 40, []config.Path{"/b"}, true, []string{"glob-low", "glob-high", "exact"}},
		{"org/big", "l", 40, []config.Path{"/a"}, false, []string{"glob-high"}},
		{"org/abc", "l", 40, []config.Path{"/a"}, true, []string{"glob-low", "glob-high"}},
		{"y/none", "m", 30, nil, false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.repo, func(t *testing.T) {
			res := r.Resolve(tc.repo)
			class, minutes := res.RunValues(pool, "m")
			if class != tc.class || minutes != tc.minutes {
				t.Errorf("RunValues = %s %d, want %s %d", class, minutes, tc.class, tc.minutes)
			}
			if !slices.Equal(res.HostRulesFiles, tc.files) {
				t.Errorf("HostRulesFiles = %v, want %v", res.HostRulesFiles, tc.files)
			}
			if res.Untrusted != tc.untrusted {
				t.Errorf("Untrusted = %v", res.Untrusted)
			}
			var names []string
			for _, m := range r.Matching(tc.repo) {
				names = append(names, m.Name)
			}
			if !slices.Equal(names, tc.matching) {
				t.Errorf("Matching = %v, want %v", names, tc.matching)
			}
		})
	}
	if c, _ := (Resolved{}).RunValues(config.Pool{Class: "l"}, "m"); c != "l" {
		t.Errorf("the pool class must win over the default class, got %s", c)
	}
	var all []string
	for _, m := range r.All() {
		all = append(all, m.Name)
	}
	if want := []string{"glob-low", "other", "glob-high", "exact"}; !slices.Equal(all, want) {
		t.Errorf("All = %v, want %v", all, want)
	}
}

// TestPriority: Spec 4.6 effective priority with limits.jobPriorities, the
// rule offset and the remediate boost.
func TestPriority(t *testing.T) {
	cfg := config.Defaults()
	cfg.Limits.JobPriorities = map[string]int{"installed": 70}
	if p := Priority(cfg, model.ReasonInstalled, 0, false); p != 70 {
		t.Errorf("override: %d", p)
	}
	if p := Priority(cfg, model.ReasonScheduleCold, -3, true); p != 7 {
		t.Errorf("no boost while remediate is off: %d", p)
	}
	cfg.Schedulers.Remediate.Enabled = true
	if p := Priority(cfg, model.ReasonScheduleCold, 0, true); p != 15 {
		t.Errorf("boost: %d", p)
	}
	if p := Priority(cfg, model.ReasonScheduleAll, -50, false); p != 0 {
		t.Errorf("floor: %d", p)
	}
}
