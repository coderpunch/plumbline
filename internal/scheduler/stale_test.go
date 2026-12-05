package scheduler

import (
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// installed is a repository that the schedulers can select (Spec 4.4.1).
func installed(st model.RepoStatus) StaleRepo {
	return StaleRepo{Status: st, Enabled: true, Installed: true}
}

// UT-13 (isStale part), Spec 7.4 "Post-run repository information" rules 1
// to 5 and U-10: the candidates HOT, COLD, CAPPED and ALL with the rule
// values of Spec 4.4.7, the interval Next(Last(now)) - Last(now) in
// the top-level timeZone (Spec 9.2), always = schedulers.alwaysMinInterval,
// the smallest interval, two times it; off, no candidate and a repository that no
// scheduler selects (M3 critic addition C-9: disabled, removed, suspended
// or removed organization) give no limit.
func TestStaleAfter(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 10, 15, 0, 0, time.UTC)
	ruleCold := []config.RepositoryRule{{Name: "apps-hourly", Match: []string{"coderpunch/apps"},
		Schedule: &config.RuleSchedule{Cold: "35 * * * *", All: "off"}}}
	ruleOff := []config.RepositoryRule{{Name: "quiet", Match: []string{"coderpunch/apps"},
		Schedule: &config.RuleSchedule{Hot: "off", All: "off"}}}
	ruleAlways := []config.RepositoryRule{{Name: "busy", Match: []string{"coderpunch/apps"},
		Schedule: &config.RuleSchedule{Capped: "always"}}}

	cases := []struct {
		name  string
		mod   func(c *config.Config)
		rules []config.RepositoryRule
		repo  StaleRepo
		now   time.Time
		want  time.Duration
		ok    bool
	}{
		// EE defaults: HOT 0 * * * *, COLD 10 0 * * *, CAPPED 20 0 * * 0,
		// ALL 30 0 1 * * (Spec 4.4.1).
		{name: "HOT hourly; ALL is larger", repo: installed(model.RepoStatusActivated), want: 2 * time.Hour, ok: true},
		{name: "new is a HOT status", repo: installed(model.RepoStatusNew), want: 2 * time.Hour, ok: true},
		{name: "COLD daily", repo: installed(model.RepoStatusOnboarded), want: 48 * time.Hour, ok: true},
		{name: "COLD selects unknown", repo: installed(model.RepoStatusUnknown), want: 48 * time.Hour, ok: true},
		{name: "CAPPED weekly", repo: installed(model.RepoStatusTimeout), want: 14 * 24 * time.Hour, ok: true},
		{name: "CAPPED selects kernel-out-of-memory", repo: installed(model.RepoStatusKernelOutOfMemory),
			want: 14 * 24 * time.Hour, ok: true},
		// ALL fallback: only ALL selects disabled (U-06); the interval of
		// 30 0 1 * * from 2026-11-01 00:30 is the 30 days of November.
		{name: "ALL fallback for disabled", repo: installed(model.RepoStatusDisabled), want: 2 * 30 * 24 * time.Hour, ok: true},
		{name: "COLD hourly for coderpunch", mod: func(c *config.Config) { c.Schedulers.Cold = "5 * * * *" },
			repo: installed(model.RepoStatusOnboarded), want: 2 * time.Hour, ok: true},
		{name: "rule value replaces the global value", rules: ruleCold,
			repo: installed(model.RepoStatusOnboarded), want: 2 * time.Hour, ok: true},
		{name: "rule off and ALL off: no candidate", rules: ruleOff,
			repo: installed(model.RepoStatusActivated)},
		{name: "global off: next candidate", mod: func(c *config.Config) { c.Schedulers.Hot = "off" },
			repo: installed(model.RepoStatusActivated), want: 2 * 30 * 24 * time.Hour, ok: true},
		{name: "every scheduler off", mod: func(c *config.Config) {
			c.Schedulers.Hot, c.Schedulers.Cold, c.Schedulers.Capped, c.Schedulers.All = "off", "off", "off", "off"
		}, repo: installed(model.RepoStatusActivated)},
		{name: "always is alwaysMinInterval", mod: func(c *config.Config) { c.Schedulers.Hot = "always" },
			repo: installed(model.RepoStatusActivated), want: 10 * time.Minute, ok: true},
		{name: "always of a rule", rules: ruleAlways, mod: func(c *config.Config) { c.Schedulers.AlwaysMinInterval = time.Hour },
			repo: installed(model.RepoStatusResourceLimit), want: 2 * time.Hour, ok: true},
		// Europe/Berlin: the summer time starts on 2026-03-29 and ends on
		// 2026-10-25. The daily COLD fire at 04:00 local time comes 25 h
		// (2026-10-25) or 23 h (2026-03-29) after the fire before it.
		{name: "zone: day with 25 hours", mod: func(c *config.Config) {
			c.Location, c.Schedulers.Cold = berlin, "0 4 * * *"
		}, repo: installed(model.RepoStatusOnboarded), now: time.Date(2026, 10, 24, 23, 0, 0, 0, time.UTC),
			want: 2 * 25 * time.Hour, ok: true},
		{name: "zone: day with 23 hours", mod: func(c *config.Config) {
			c.Location, c.Schedulers.Cold = berlin, "0 4 * * *"
		}, repo: installed(model.RepoStatusOnboarded), now: time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC),
			want: 2 * 23 * time.Hour, ok: true},
		// Rule 1 (Spec 4.4.1, C-9).
		{name: "disabled repository", repo: StaleRepo{Status: model.RepoStatusActivated, Installed: true}},
		{name: "removed repository", repo: StaleRepo{Status: model.RepoStatusActivated, Enabled: true}},
		{name: "suspended organization", repo: StaleRepo{Status: model.RepoStatusActivated, Enabled: true,
			Installed: true, OrgSuspended: true}},
		{name: "removed organization", repo: StaleRepo{Status: model.RepoStatusActivated, Enabled: true,
			Installed: true, OrgRemoved: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.RepositoryRules = tc.rules
			if tc.mod != nil {
				tc.mod(cfg)
			}
			res, err := rules.NewResolver(cfg.RepositoryRules)
			if err != nil {
				t.Fatal(err)
			}
			at := now
			if !tc.now.IsZero() {
				at = tc.now
			}
			got, ok := StaleAfter(cfg, res.Resolve("coderpunch/apps"), tc.repo, at)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("StaleAfter = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// UT-13, Spec 7.4 rule 4 and rule 5: isStale is true only above two
// intervals; without a finished job it is false.
func TestIsStale(t *testing.T) {
	cfg := config.Defaults()
	now := time.Date(2026, 11, 28, 10, 15, 0, 0, time.UTC)
	res := rules.Resolved{}
	repo := installed(model.RepoStatusActivated) // HOT hourly: limit 2 h
	at := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	cases := []struct {
		name      string
		completed *time.Time
		repo      StaleRepo
		want      bool
	}{
		{"no finished job", nil, repo, false},
		{"younger than two intervals", at(time.Hour), repo, false},
		{"exactly two intervals", at(2 * time.Hour), repo, false},
		{"older than two intervals", at(2*time.Hour + time.Second), repo, true},
		{"old, but no scheduler selects it", at(48 * time.Hour), StaleRepo{Status: model.RepoStatusActivated}, false},
	}
	for _, tc := range cases {
		if got := IsStale(cfg, res, tc.repo, tc.completed, now); got != tc.want {
			t.Errorf("%s: IsStale = %v, want %v", tc.name, got, tc.want)
		}
	}
}
