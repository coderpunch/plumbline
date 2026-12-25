//go:build kind

package kind

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// kt05Steps are the steps of browser/kt05.mjs, in order.
var kt05Steps = []string{
	"sign-in-page", "admin-sign-in-oidc", "screens-admin", "dashboard-create-rebase", "run-job", "live-log",
	"jobs-and-log-without-js", "dark-mode", "dark-mode-blocked-storage", "docs-link", "rbac-operator",
	"rbac-viewer", "packages", "rbac-linked", "github-sign-in-admin", "github-sign-in-member", "sign-out-oidc",
	"gateway-sign-in", "gateway-sign-out", "csp-clean",
}

// selftestSteps are the steps of browser/selftest.mjs, in order.
var selftestSteps = []string{
	"sign-in-oidc-waits-for-layout", "sign-in-github-waits-for-layout", "nav-without-checks-a-navigation",
	"link-github-waits-for-the-result", "link-github-refuses-another-return",
}

// TestBrowserHelpers is the self test of the helpers of browser/lib.mjs
// that KT-05 and ST-06 use (Spec 13.2 KT-05; Spec 8.5 "Account link";
// Spec 8.6 rules): browser/selftest.mjs runs them against a local server
// whose final pages commit at once and send their body 1.5 s later. The
// sign-in helpers must return only on the signed-in layout, the negative
// navigation check must fail on a page without a navigation, and the
// account link must wait for /ui/account?result=linked. It needs no
// release of the cluster, only the pinned Playwright of the suites.
func TestBrowserHelpers(t *testing.T) {
	runBrowser(t, "selftest", map[string]any{"hosts": []any{}, "shots": filepath.Join(kt.work, "browser", "selftest")}, selftestSteps)
}

// TestKT05 is KT-05 "Browser tests of the Web UI" (Spec 13.2; FR-UI-007,
// FR-UI-008, FR-UI-009, FR-UI-010, FR-UI-011, FR-UI-012, FR-UI-015; M4 Q-12,
// Q-93, C-18): it drives Playwright 1.63.0 with Chromium through
// browser/kt05.mjs against the release plumbline (modes oidc and github)
// and the release plumbline-gw (mode gateway behind the fake gateway), and
// checks in the database what the browser cannot see: the Run job and
// Create/Rebase jobs have the reason web-ui, the subject of the session in
// requested_by (Spec 8.3, Spec 3) and, for Create/Rebase, the chosen
// branches in checked_branches (Spec 8.6 "Dependency Dashboard action").
func TestKT05(t *testing.T) {
	r := startRelay(t)
	seedDashboard(t)
	cfg := browserConfig(t, r, "kt05")
	start := time.Now().Add(-time.Minute)
	steps := runBrowser(t, "kt05", cfg, kt05Steps)
	adminSubject := "oidc:" + issuerURL + "#kt-admin"

	var run struct {
		JobID string `json:"jobId"`
	}
	if stepData(steps, "run-job", &run) {
		j := findJob(t, run.JobID)
		if j.reason != "web-ui" || j.requestedBy != adminSubject || len(j.branches) != 0 {
			t.Errorf("Run job %s: reason %q, requested_by %q, branches %v; want web-ui, %s, none",
				run.JobID, j.reason, j.requestedBy, j.branches, adminSubject)
		}
	}
	var rebase struct {
		Branches []string `json:"branches"`
	}
	if stepData(steps, "dashboard-create-rebase", &rebase) {
		id, j := latestJobWithBranches(t, repoDash, start)
		got := slices.Sorted(slices.Values(j.branches))
		if j.reason != "web-ui" || j.requestedBy != adminSubject || !slices.Equal(got, rebase.Branches) {
			t.Errorf("Create/Rebase job %s: reason %q, requested_by %q, branches %v; want web-ui, %s, %v",
				id, j.reason, j.requestedBy, got, adminSubject, rebase.Branches)
		}
	}
	var live struct {
		Streams int `json:"streams"`
		Resumed int `json:"resumed"`
	}
	if stepData(steps, "live-log", &live) && (live.Streams < 2 || live.Resumed < 1 || r.cutCount() < 1) {
		t.Errorf("live log: %d stream requests, %d with Last-Event-ID, %d cuts; want at least 2, 1, 1",
			live.Streams, live.Resumed, r.cutCount())
	}
}
