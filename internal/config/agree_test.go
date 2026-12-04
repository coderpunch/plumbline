package config_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/scheduler"
)

// The loader and the later users of a key must agree (Spec 9.8: `plumbline
// config check` runs all checks; Spec 4.4.3: the process stops at start with
// an error that names the field). A value that the load accepts must not
// fail later in scheduler.New, appsync.New or inbox.PriorityFrom.

const agreeBase = "schemaVersion: 1\ngithub: {appId: 1}\n"

// loadCheck loads yaml in the check mode of `plumbline config check`.
func loadCheck(yaml string) []config.Problem {
	const path = "/etc/plumbline/config.yaml"
	_, problems := config.LoadWith(path, config.Options{
		Role:    config.RoleCheck,
		Getenv:  func(string) string { return "" },
		Environ: []string{},
		ReadFile: func(p string) ([]byte, error) {
			if p == path {
				return []byte(yaml), nil
			}
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		},
	})
	return problems
}

func errorsAt(problems []config.Problem, path string) []config.Problem {
	var out []config.Problem
	for _, p := range problems {
		if !p.Warning && p.Path == path {
			out = append(out, p)
		}
	}
	return out
}

// TestCronAgreesWithScheduler: each cron that the loader accepts also passes
// scheduler.ParseCron (Spec 4.4.3, Spec 9.8). go-cron refuses a step that is
// not less than the range size of the field, so the loader must refuse it
// too.
func TestCronAgreesWithScheduler(t *testing.T) {
	refused := []string{
		"*/60 * * * *", "0 */24 * * *", "0 0 */31 * *", "0 0 1 */12 *", "0 0 * * */8", "0 0-23/24 * * *",
	}
	accepted := []string{
		"*/5 * * * *", "*/59 * * * *", "0 */23 * * *", "0 0 */30 * *", "0 0 1 */11 *", "0 0 * * */7",
		"0 0,4,8,12,16,20 * * *", "20 0 * * 7", "*/15 9-17 * * 1-5", "0-30/5 * * * *",
	}
	keys := []struct{ path, yaml string }{
		{"sync.cron", "sync: {cron: %q}\n"},
		{"schedulers.hot", "schedulers: {hot: %q}\n"},
		{"retention.logCleanupCron", "retention: {logCleanupCron: %q}\n"},
		{"retention.historyCleanupCron", "retention: {historyCleanupCron: %q}\n"},
	}
	for _, expr := range append(append([]string{}, refused...), accepted...) {
		_, parseErr := scheduler.ParseCron(expr, time.UTC)
		wantRefused := false
		for _, r := range refused {
			wantRefused = wantRefused || r == expr
		}
		if wantRefused != (parseErr != nil) {
			t.Fatalf("test table: ParseCron(%q) = %v, want refused %v", expr, parseErr, wantRefused)
		}
		for _, k := range keys {
			got := errorsAt(loadCheck(agreeBase+fmt.Sprintf(k.yaml, expr)), k.path)
			switch {
			case wantRefused && len(got) != 1:
				t.Errorf("%s: %q: the loader gives %v, but scheduler.ParseCron refuses it: %v", k.path, expr, got, parseErr)
			case wantRefused && !strings.Contains(got[0].Message, "must be less than range size"):
				t.Errorf("%s: %q: message %q does not name the step rule", k.path, expr, got[0].Message)
			case !wantRefused && len(got) != 0:
				t.Errorf("%s: %q: the loader refuses %v, but scheduler.ParseCron accepts it", k.path, expr, got)
			}
		}
	}
}

// TestFilterPatternAgreesWithRules: each pattern of sync.autodiscoverFilter
// and repositoryRules[].match that the loader accepts also passes
// rules.Compile (Spec 4.3.1, Spec 9.8), so appsync.New, scheduler.New and
// inbox.PriorityFrom do not fail after the load.
func TestFilterPatternAgreesWithRules(t *testing.T) {
	refused := []string{
		"coderpunch/repo-{1..2000}", "coderpunch/{0..5000}-x", "!coderpunch/{1..1002}",
		"coderpunch/{a,{1..3000}}", "/(/", "/[/i",
	}
	accepted := []string{
		"coderpunch/repo-{1..1000}", "coderpunch/*", "!coderpunch/legacy-*", "coderpunch/{a,b}",
		"/^coderpunch\\/.*$/", "/^CODERPUNCH\\//i", "coderpunch/[a-c]*", "**",
	}
	for _, p := range append(append([]string{}, refused...), accepted...) {
		_, compileErr := rules.Compile([]string{p})
		wantRefused := false
		for _, r := range refused {
			wantRefused = wantRefused || r == p
		}
		if wantRefused != (compileErr != nil) {
			t.Fatalf("test table: rules.Compile(%q) = %v, want refused %v", p, compileErr, wantRefused)
		}
		for _, k := range []struct{ path, yaml string }{
			{"sync.autodiscoverFilter[0]", "sync: {autodiscoverFilter: [%q]}\n"},
			{"repositoryRules[0].match[0]", "repositoryRules: [{match: [%q]}]\n"},
		} {
			got := errorsAt(loadCheck(agreeBase+fmt.Sprintf(k.yaml, p)), k.path)
			switch {
			case wantRefused && len(got) != 1:
				t.Errorf("%s: %q: the loader gives %v, but rules.Compile refuses it: %v", k.path, p, got, compileErr)
			case !wantRefused && len(got) != 0:
				t.Errorf("%s: %q: the loader refuses %v, but rules.Compile accepts it", k.path, p, got)
			}
		}
	}
}
