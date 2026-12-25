package github

import (
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// TestParseFields: Parse reads the fields of Spec 4.5.3 Event from GitHub
// payloads; Repo is nil for installation, installation_repositories, ping and
// security_advisory.
func TestParseFields(t *testing.T) {
	m := Mapper{}
	parse := func(event, body string) platform.Event {
		t.Helper()
		e, err := m.Parse(platform.Delivery{ID: "g-1", Event: event}, []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		if e.Name != event || e.DeliveryID != "g-1" {
			t.Fatalf("%s: name %q delivery %q", event, e.Name, e.DeliveryID)
		}
		return e
	}
	repoJSON := `"repository": {"id": 5001, "full_name": "acme/app", "default_branch": "main", "owner": {"login": "acme-owner"}}`

	t.Run("push", func(t *testing.T) {
		e := parse(EventPush, `{"ref": "refs/heads/main", "after": "deadbeef", "deleted": false,
			"commits": [{"added": ["a"], "modified": [], "removed": ["b"]}, {"id": "no-lists"}],
			"sender": {"login": "human", "id": 9}, "installation": {"id": 101}, `+repoJSON+`}`)
		if e.Push == nil || e.Push.Ref != "refs/heads/main" || e.Push.After != "deadbeef" || len(e.Push.Commits) != 2 {
			t.Fatalf("push %+v", e.Push)
		}
		c0, c1 := e.Push.Commits[0], e.Push.Commits[1]
		if !c0.HasFileLists || c0.Added[0] != "a" || c0.Removed[0] != "b" || c1.HasFileLists {
			t.Errorf("commits %+v", e.Push.Commits)
		}
		if e.Repo == nil || e.Repo.PlatformID != 5001 || e.InstallationID != 101 || e.Sender != (platform.Actor{Login: "human", ID: 9}) {
			t.Errorf("event %+v", e)
		}
		if e.Account != "acme-owner" {
			t.Errorf("account %q: repository.owner.login without installation.account", e.Account)
		}
	})
	t.Run("pull_request", func(t *testing.T) {
		e := parse(EventPullRequest, `{"action": "edited", "installation": {"id": 101, "account": {"login": "acme"}}, `+repoJSON+`,
			"pull_request": {"number": 7, "user": {"login": "bot[bot]", "id": 4242}, "head": {"ref": "renovate/x"},
				"state": "closed", "merged": true, "merge_commit_sha": "cafe", "body": "new"},
			"changes": {"body": {"from": "old"}, "title": {"from": "t"}}, "label": {"name": "rebase"}}`)
		p := e.PullRequest
		if p == nil || p.Number != 7 || p.Author.ID != 4242 || p.HeadRef != "renovate/x" || p.State != "closed" ||
			!p.Merged || p.MergeCommit != "cafe" || p.Body != "new" || p.BodyFrom == nil || *p.BodyFrom != "old" ||
			!p.TitleChanged || p.Label != "rebase" {
			t.Errorf("pull request %+v", p)
		}
		if e.Account != "acme" {
			t.Errorf("account %q: installation.account.login first", e.Account)
		}
	})
	// Spec 7.9 row layout (Design choice: M5 Q-44): MergedAt is merged_at of
	// the payload for a merged pull request, else nil.
	t.Run("pull_request merged_at", func(t *testing.T) {
		for _, c := range []struct {
			name, pr string
			want     string
		}{
			{"merged", `"merged": true, "merged_at": "2026-11-28T10:21:44Z"`, "2026-11-28T10:21:44Z"},
			{"not merged", `"merged": false, "merged_at": "2026-11-28T10:21:44Z"`, ""},
			{"null", `"merged": true, "merged_at": null`, ""},
			{"invalid", `"merged": true, "merged_at": "yesterday"`, ""},
		} {
			e := parse(EventPullRequest, `{"action": "closed", `+repoJSON+`,
				"pull_request": {"number": 2, "head": {"ref": "x"}, "state": "closed", `+c.pr+`}}`)
			got := ""
			if m := e.PullRequest.MergedAt; m != nil {
				got = m.Format(time.RFC3339)
			}
			if got != c.want {
				t.Errorf("%s: MergedAt %q, want %q", c.name, got, c.want)
			}
		}
	})
	t.Run("pull_request without changes and with a null body", func(t *testing.T) {
		e := parse(EventPullRequest, `{"action": "synchronize", `+repoJSON+`,
			"pull_request": {"number": 1, "head": {"ref": "x"}, "state": "open", "merged": false, "merge_commit_sha": "stale", "body": null}}`)
		p := e.PullRequest
		if p.BodyFrom != nil || p.TitleChanged || p.Body != "" || p.MergeCommit != "" {
			t.Errorf("pull request %+v", p)
		}
	})
	t.Run("issues", func(t *testing.T) {
		e := parse(EventIssues, `{"action": "edited", `+repoJSON+`,
			"issue": {"number": 3, "user": {"login": "bot[bot]", "id": 4242}, "body": "b"}, "changes": {"body": {"from": "a"}}}`)
		if e.Issue == nil || e.Issue.Number != 3 || e.Issue.Body != "b" || e.Issue.BodyFrom == nil || *e.Issue.BodyFrom != "a" {
			t.Errorf("issue %+v", e.Issue)
		}
	})
	t.Run("check_suite", func(t *testing.T) {
		e := parse(EventCheckSuite, `{"action": "completed", `+repoJSON+`, "check_suite": {"head_branch": "renovate/x", "conclusion": "success"}}`)
		if e.CheckSuite == nil || *e.CheckSuite != (platform.CheckSuiteEvent{HeadBranch: "renovate/x", Conclusion: "success"}) {
			t.Errorf("check suite %+v", e.CheckSuite)
		}
	})
	t.Run("status", func(t *testing.T) {
		e := parse(EventStatus, `{"state": "success", `+repoJSON+`, "branches": [{"name": "a"}, {"name": "b"}]}`)
		if e.Status == nil || e.Status.State != "success" || strings.Join(e.Status.Branches, ",") != "a,b" {
			t.Errorf("status %+v", e.Status)
		}
	})
	t.Run("repository", func(t *testing.T) {
		e := parse(EventRepository, `{"action": "edited", `+repoJSON+`, "changes": {"default_branch": {"from": "master"}}}`)
		if e.RepoChange == nil || !e.RepoChange.DefaultBranchChanged {
			t.Errorf("repository change %+v", e.RepoChange)
		}
	})
	for _, name := range []string{EventInstallation, EventInstallationRepositories, EventPing, EventSecurityAdvisory} {
		t.Run(name+" has no Repo", func(t *testing.T) {
			e := parse(name, `{"action": "created", "installation": {"id": 202, "account": {"login": "acme"}}, `+repoJSON+`}`)
			if e.Repo != nil || e.InstallationID != 202 || e.Account != "acme" || e.Action != "created" {
				t.Errorf("event %+v", e)
			}
		})
	}
}

// TestValidRepoName: Spec 4.5.2 step 2 (prototype:internal/hook/hook.go:L193-L218).
func TestValidRepoName(t *testing.T) {
	for name, ok := range map[string]bool{
		"acme/app": true, "owner.name/repo.js": true, "owner/my..lib": true, "a_b/c-d": true,
		"../x": false, "a/..": false, "..../x": false, "a/.": false, "a/b/c": false, "a": false, "a/b c": false, "": false,
	} {
		if ValidRepoName(name) != ok {
			t.Errorf("ValidRepoName(%q) = %v", name, !ok)
		}
	}
}
