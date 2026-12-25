package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// The third repository of IT-19: the package index needs two repositories
// that stay and one that App Sync removes.
const (
	repoTools   = org + "/tools"
	repoToolsID = int64(557)
)

// packagesYAML turns on the package operations (Spec 7.1: master, System,
// Reporting, Packages).
const packagesYAML = "api:\n  enabled: true\n  enableSystem: true\n  enableReporting: true\n  betaPackagesEnabled: true\n"

// lodashFiles is the packageFiles object of the report of each job of IT-19:
// one npm dependency lodash and one dependency without a datasource (the
// index skips it, Spec 7.7 "Index writes").
const lodashFiles = `{"npm":[{"packageFile":"package.json","deps":[` +
	`{"depName":"lodash","datasource":"npm","depType":"dependencies","currentValue":"4.17.20","updates":[]},` +
	`{"depName":"no-datasource","currentValue":"1.0.0"}]}]}`

// TestIT19PackageIndexAndJobs is IT-19 (Spec 3.6.2, Spec 7.7; FR-PKG-001,
// FR-PKG-002, FR-PKG-007): the jobs of three repositories store their
// package usages through the upload and the ingest; App Sync removes one
// repository and its usages; the package job triggers of the System API and
// of the organization answer 202 with the matched repositories; the task
// package-fanout of the api task runner then leaves exactly one pending job
// with the reason package-api-request at priority 25 for each remaining
// repository, and none for the removed repository.
func TestIT19PackageIndexAndJobs(t *testing.T) {
	t.Parallel()
	inst := ghfake.Installation{ID: instID, Account: org, Repos: []ghfake.Repo{
		{ID: repoAppID, FullName: repoApp, DefaultBranch: "main", Private: true},
		{ID: repoLibID, FullName: repoLib, DefaultBranch: "main", Private: true},
		{ID: repoToolsID, FullName: repoTools, DefaultBranch: "main", Private: true},
	}}
	f := newFleet(t, fleetOptions{YAML: packagesYAML, Installations: []ghfake.Installation{inst}})
	ctrl, api, hook := f.startAll()
	f.waitPoolCheck()

	s := script{PackageFiles: lodashFiles}
	for _, r := range []struct {
		id   int64
		name string
	}{{repoAppID, repoApp}, {repoLibID, repoLib}, {repoToolsID, repoTools}} {
		id, _ := f.pushJob(hook, r.id, r.name, "it19-"+r.name[len(org)+1:], s)
		if h := f.historyOf(id, 90*time.Second); h.Outcome != "success" {
			t.Fatalf("job of %s: outcome %s", r.name, h.Outcome)
		}
		f.waitIngested(id, 60*time.Second)
		// Spec 7.7 Usage table: one row for lodash; the dependency without a
		// datasource is skipped.
		if n := f.count(`SELECT count(*) FROM plumbline.package_usage u WHERE u.repo_id = $1 AND u.job_id = $2
   AND u.datasource = 'npm' AND u.package_name = 'lodash' AND u.dep_name = 'lodash' AND u.manager = 'npm'
   AND u.package_file = 'package.json' AND u.dep_type = 'dependencies' AND u.current_value = '4.17.20'
   AND u.registry_url = '__unknown__'`, f.repoID(r.name), id); n != 1 {
			t.Fatalf("%s: %d lodash rows of its job, want 1", r.name, n)
		}
		if n := f.count(`SELECT count(*) FROM plumbline.package_usage WHERE repo_id = $1`, f.repoID(r.name)); n != 1 {
			t.Fatalf("%s: %d usage rows, want 1", r.name, n)
		}
	}

	// App Sync removes coderpunch/lib (Spec 4.2, Spec 3.6.2: the usages of a
	// removed repository are deleted).
	libID := f.repoID(repoLib)
	f.gh.SetRepos(instID, []ghfake.Repo{inst.Repos[0], inst.Repos[2]})
	f.waitTaskDone(f.fireAppSync(), 60*time.Second)
	eventually(t, 30*time.Second, "lib removed", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND removed_at IS NOT NULL`, libID) == 1
	})
	if n := f.count(`SELECT count(*) FROM plumbline.package_usage WHERE repo_id = $1`, libID); n != 0 {
		t.Fatalf("the removed repository keeps %d usage rows", n)
	}

	// The controller stops, so that the dispatcher does not start the new
	// jobs: the test counts the pending rows.
	f.stopRole(ctrl)
	for _, c := range []struct{ name, path string }{
		{"enqueueSystemPackageJobs", "/system/v1beta1/packages/npm/lodash/jobs"},
		{"enqueueOrgPackageJobs", "/api/v1beta1/orgs/" + org + "/-/packages/npm/lodash/jobs"},
	} {
		code, body := apiCall(t, api, http.MethodPost, c.path, "", systemAuth)
		var got struct {
			MatchedRepositories int `json:"matchedRepositories"`
		}
		if code != http.StatusAccepted || json.Unmarshal(body, &got) != nil || got.MatchedRepositories != 2 {
			t.Fatalf("%s: %d %s, want 202 with matchedRepositories 2", c.name, code, body)
		}
	}
	// A trigger with a filter that matches nothing answers 202 with 0.
	code, body := apiCall(t, api, http.MethodPost, "/system/v1beta1/packages/npm/lodash/jobs?currentValue=9.9.9", "", systemAuth)
	if code != http.StatusAccepted || string(body) != `{"matchedRepositories":0}`+"\n" && string(body) != `{"matchedRepositories":0}` {
		t.Fatalf("trigger without a match: %d %s", code, body)
	}

	eventually(t, 60*time.Second, "package-fanout tasks done", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.task WHERE action = 'package-fanout'`) == 0 &&
			f.count(`SELECT count(*) FROM plumbline.task_history WHERE action = 'package-fanout' AND result = 'success'`) == 2
	})
	for _, name := range []string{repoApp, repoTools} {
		if n := f.count(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND reason = 'package-api-request'
   AND state = 'pending' AND priority = 25`, f.repoID(name)); n != 1 {
			t.Errorf("%s: %d pending package-api-request jobs at priority 25, want 1", name, n)
		}
		if n := f.count(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, f.repoID(name)); n != 1 {
			t.Errorf("%s: %d job rows, want 1", name, n)
		}
	}
	if n := f.count(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, libID); n != 0 {
		t.Errorf("the removed repository has %d jobs", n)
	}
}
