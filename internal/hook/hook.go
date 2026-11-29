// Package hook maps GitHub webhook events to orchestrator jobs.
package hook

import (
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/queue"
)

// Push trigger modes (PUSH_TRIGGER): which default-branch pushes start a run.
const (
	PushTriggerConfig       = "config"        // only Renovate config file changes
	PushTriggerPackageFiles = "package-files" // config OR known package/lock/manifest files (à la Mend CE)
	PushTriggerAny          = "any"           // every default-branch push
)

// PushTrigger configures push filtering. ExtraPatterns are user-supplied
// additions (PUSH_TRIGGER_EXTRA_PATTERNS), honored in the config and
// package-files modes; patterns follow the same matching rules as the
// built-in list below.
type PushTrigger struct {
	Mode          string
	ExtraPatterns []string
}

// Check trigger modes (CHECK_TRIGGER): whether CI completion starts a run.
const (
	// Successful check suites / commit statuses on a Renovate-owned branch
	// start a run, so automerge happens when CI goes green instead of on the
	// next sweep. Requires the App to subscribe to Check suite and/or Status
	// events (with checks:read / statuses:read).
	CheckTriggerRenovateBranches = "renovate-branches"
	CheckTriggerOff              = "off"
)

// Config bundles the webhook-mapping knobs.
type Config struct {
	Push PushTrigger
	// BranchPrefixes marks branches Renovate owns (WEBHOOK_BRANCH_PREFIXES,
	// default "renovate/" — renovate's branchPrefix default). Matched as plain
	// string prefixes against the branch name. Empty disables branch-prefix
	// triggers (human pushes to Renovate branches, check/status triggers).
	BranchPrefixes []string
	CheckTrigger   string
}

var prActions = map[string]bool{
	"closed": true, "edited": true, "reopened": true, "synchronize": true, "ready_for_review": true,
}

var installationActions = map[string]bool{
	"created": true, "unsuspend": true, "new_permissions_accepted": true,
}

// repository lifecycle changes that warrant a run: a rename or transfer
// invalidates renovate's cached branches/PR links (Mend CE's
// "closed-pr-rename" reason), "created" onboards new repos of an all-repos
// installation (those fire no installation_repositories event), and
// "unarchived" repos become manageable again. Archive/delete produce nothing:
// there is no per-repo state to clean, mirroring uninstall handling. The
// "edited" action is handled separately (only a default-branch change
// matters).
var repositoryActions = map[string]bool{
	"created": true, "renamed": true, "transferred": true, "unarchived": true,
}

// check_suite conclusions branch protection treats as passing — the set that
// can make a PR automerge-eligible.
var passingConclusions = map[string]bool{
	"success": true, "neutral": true, "skipped": true,
}

// Files whose change on the default branch warrants an immediate run in every
// push-trigger mode (self-hosted config change detection).
var renovateConfigFiles = map[string]bool{
	"renovate.json":          true,
	"renovate.json5":         true,
	".github/renovate.json":  true,
	".github/renovate.json5": true,
	".gitlab/renovate.json":  true,
	".gitlab/renovate.json5": true,
	".renovaterc":            true,
	".renovaterc.json":       true,
	".renovaterc.json5":      true,
}

// packageFilePatterns is the built-in "package-files" mode set: the manifest
// and lock files of the ecosystems renovate commonly manages, so a merged
// dependency change triggers an immediate follow-up run (mirroring Mend CE's
// "change to a package file" behaviour) instead of waiting for the next sweep.
//
// Matching rules (also applied to PUSH_TRIGGER_EXTRA_PATTERNS): a pattern
// containing "/" is matched with path.Match against the full path from the
// repo root ("*" does not cross "/"); a pattern without "/" is matched
// against the basename, so it applies at any directory depth (monorepos).
var packageFilePatterns = []string{
	// JavaScript / TypeScript
	"package.json", "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "pnpm-workspace.yaml",
	"bun.lock", "bun.lockb", "deno.json", "deno.jsonc", "deno.lock",
	// Go
	"go.mod", "go.sum",
	// Python
	"requirements*.txt", "pyproject.toml", "poetry.lock", "uv.lock",
	"Pipfile", "Pipfile.lock", "setup.py", "setup.cfg",
	// Ruby
	"Gemfile", "Gemfile.lock", "*.gemspec",
	// Rust
	"Cargo.toml", "Cargo.lock",
	// JVM ("*.versions.toml" covers gradle version catalogs at any depth,
	// mirroring renovate's own manager pattern)
	"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
	"gradle.properties", "*.versions.toml", "gradle-wrapper.properties",
	"build.sbt",
	// .NET
	"*.csproj", "*.fsproj", "*.vbproj", "packages.config",
	"Directory.Packages.props", "Directory.Build.props", "global.json", "*.nuspec",
	// PHP
	"composer.json", "composer.lock",
	// Containers (renovate's dockerfile manager accepts lowercase variants too)
	"Dockerfile", "Dockerfile.*", "dockerfile", "dockerfile.*", "*.dockerfile",
	"Containerfile", "Containerfile.*", "containerfile", "containerfile.*", "*.containerfile",
	"docker-compose*.yml", "docker-compose*.yaml", "compose*.yml", "compose*.yaml",
	// Helm / Kubernetes
	"Chart.yaml", "Chart.lock", "helmfile.yaml", "kustomization.yaml", "kustomization.yml",
	// Terraform
	"*.tf", ".terraform.lock.hcl",
	// CI
	".github/workflows/*.yml", ".github/workflows/*.yaml",
	".gitlab-ci.yml", "azure-pipelines.yml", ".pre-commit-config.yaml",
	// Elixir / Dart / Nix
	"mix.exs", "mix.lock", "pubspec.yaml", "pubspec.lock", "flake.nix", "flake.lock",
	// Version pin files
	".tool-versions", ".nvmrc", ".node-version", ".python-version", ".ruby-version", ".terraform-version",
}

// matchesPattern applies the matching rules documented on
// packageFilePatterns. Invalid patterns never match (config.Load validates
// user-supplied ones at startup).
func matchesPattern(pattern, file string) bool {
	target := file
	if !strings.Contains(pattern, "/") {
		target = path.Base(file)
	}
	ok, err := path.Match(pattern, target)
	return err == nil && ok
}

func matchesAny(patterns []string, file string) bool {
	for _, p := range patterns {
		if matchesPattern(p, file) {
			return true
		}
	}
	return false
}

func hasAnyPrefix(branch string, prefixes []string) bool {
	for _, p := range prefixes {
		if branch != "" && strings.HasPrefix(branch, p) {
			return true
		}
	}
	return false
}

// maxPushCommits is GitHub's cap on the commits array of a push payload. At
// the cap the payload may be truncated, so file filtering fails OPEN: an
// extra run coalesces harmlessly, a silently missed dependency change would
// not surface until the next sweep.
const maxPushCommits = 2048

// triggers reports whether a default-branch push with these commits should
// start a run under the configured mode.
func (t PushTrigger) triggers(commits []commit) bool {
	if t.Mode == PushTriggerAny {
		return true
	}
	if len(commits) >= maxPushCommits {
		return true
	}
	return touchesFile(commits, func(f string) bool {
		if renovateConfigFiles[f] || matchesAny(t.ExtraPatterns, f) {
			return true
		}
		return t.Mode == PushTriggerPackageFiles && matchesAny(packageFilePatterns, f)
	})
}

// "owner/name" — defense in depth: repo names land in GitHub API URL paths
// and in RENOVATE_REPOSITORIES. Dot-only segments are rejected so a crafted
// name can't traverse URL paths.
var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// RepoKey builds the queue key for a repository job. Lowercased: GitHub
// resolves owner/name case-insensitively, so "Acme/App" and "acme/app" are
// the same repository and must coalesce to one key — webhook payloads always
// carry the canonical casing, but /trigger/repo takes operator input.
func RepoKey(repo string) string {
	return "repo:" + strings.ToLower(repo)
}

// ValidRepoName reports whether name is a safe "owner/name" (also used by the
// /trigger/repo endpoint).
func ValidRepoName(name string) bool {
	if !repoNameRe.MatchString(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if strings.Trim(seg, ".") == "" {
			return false
		}
	}
	return true
}

type commit struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

// Bot identifies the App's own bot account for loop prevention. ID is the
// bot user's numeric id — immutable, so it survives App renames; 0 means
// unknown (e.g. it could not be resolved yet). Login is "slug[bot]", the
// fallback signal — it changes when the App is renamed.
type Bot struct {
	Login string
	ID    int64
}

func (b Bot) matches(login string, id int64) bool {
	if b.ID != 0 && id == b.ID {
		return true
	}
	return b.Login != "" && login != "" && strings.EqualFold(login, b.Login)
}

// Payload covers the fields we use across all handled event types.
type Payload struct {
	Action string `json:"action"`
	Sender struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"sender"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	PullRequest *struct {
		Merged bool `json:"merged"`
	} `json:"pull_request"`
	Ref               string   `json:"ref"`
	Deleted           bool     `json:"deleted"` // push: branch deletion
	Commits           []commit `json:"commits"`
	RepositoriesAdded []struct {
		FullName string `json:"full_name"`
	} `json:"repositories_added"`
	CheckSuite *struct {
		HeadBranch string `json:"head_branch"`
		Conclusion string `json:"conclusion"`
	} `json:"check_suite"`
	// status events: state plus up to 10 branches containing the commit
	// (not necessarily at their head — see the status case in MapToJobs).
	State    string `json:"state"`
	Branches []struct {
		Name string `json:"name"`
	} `json:"branches"`
	// repository edited: which fields changed.
	Changes *struct {
		DefaultBranch *struct {
			From string `json:"from"`
		} `json:"default_branch"`
	} `json:"changes"`
}

func Parse(body []byte) (*Payload, error) {
	var p Payload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func touchesFile(commits []commit, pred func(string) bool) bool {
	for _, c := range commits {
		for _, files := range [][]string{c.Added, c.Modified, c.Removed} {
			for _, f := range files {
				if pred(f) {
					return true
				}
			}
		}
	}
	return false
}

// MapToJobs converts a webhook event into orchestrator jobs. Pure function.
// All returned jobs carry PriorityInteractive: webhook-triggered work jumps
// ahead of scheduled sweeps in the queue ("webhooks first").
//
// Loop prevention: events *sent by the bot itself* (Renovate pushing to its
// own branches or editing its own PRs) are ignored, EXCEPT a merged PR close
// (a Renovate automerge should trigger a follow-up run to rebase remaining
// PRs). The bot is matched primarily by its immutable numeric user id, with
// the "slug[bot]" login as fallback. Default-branch pushes are filtered by
// the PushTrigger mode — merged-PR rebasing is already covered by
// `pull_request closed`.
//
// check_suite/status triggers deliberately skip the bot filter: CI completing
// on a branch the bot pushed is exactly the automerge signal. The loop is
// bounded — a run that changes nothing pushes nothing, so no new CI starts.
func MapToJobs(event string, p *Payload, bot Bot, cfg Config) []queue.Job {
	repo := p.Repository.FullName
	if !ValidRepoName(repo) {
		repo = ""
	}
	fromBot := bot.matches(p.Sender.Login, p.Sender.ID)

	repoJob := func(reason string) []queue.Job {
		if repo == "" {
			return nil
		}
		return []queue.Job{{
			Key:            RepoKey(repo),
			Kind:           "repo",
			Repo:           repo,
			InstallationID: p.Installation.ID,
			Reason:         reason,
			Priority:       queue.PriorityInteractive,
		}}
	}

	switch event {
	case "pull_request":
		if !prActions[p.Action] {
			return nil
		}
		merged := p.Action == "closed" && p.PullRequest != nil && p.PullRequest.Merged
		if fromBot && !merged {
			return nil
		}
		return repoJob("pull_request:" + p.Action)

	// Dependency Dashboard interactions (checkbox ticks) arrive as issue edits.
	case "issues":
		if p.Action != "edited" || fromBot {
			return nil
		}
		return repoJob("issues:edited")

	case "push":
		branch, isBranch := strings.CutPrefix(p.Ref, "refs/heads/")
		if !isBranch || p.Deleted {
			return nil
		}
		if p.Repository.DefaultBranch != "" && branch == p.Repository.DefaultBranch {
			if !cfg.Push.triggers(p.Commits) {
				return nil
			}
			return repoJob("push:default-branch")
		}
		// Renovate-owned branches (Mend CE: "any commits made to Renovate's
		// branches"): a human amending a Renovate branch warrants a run even
		// without an open PR (pull_request:synchronize covers the PR case and
		// coalesces with this by key). The bot's own pushes are filtered —
		// every run rewrites its branches and would trigger a follow-up run
		// per run otherwise — and an unresolved bot identity fails closed:
		// better to miss a human's amend (the sweep covers it) than to run
		// once per bot push while the identity lookup is degraded.
		if (bot == Bot{}) || fromBot || !hasAnyPrefix(branch, cfg.BranchPrefixes) {
			return nil
		}
		return repoJob("push:renovate-branch")

	// CI finished green on a Renovate branch: run now so automerge happens
	// immediately instead of on the next sweep. "Passing" follows branch
	// protection's reading — neutral and skipped suites count as green too;
	// on a red suite renovate has nothing new to do.
	case "check_suite":
		if cfg.CheckTrigger != CheckTriggerRenovateBranches {
			return nil
		}
		if p.Action != "completed" || p.CheckSuite == nil || !passingConclusions[p.CheckSuite.Conclusion] {
			return nil
		}
		if !hasAnyPrefix(p.CheckSuite.HeadBranch, cfg.BranchPrefixes) {
			return nil
		}
		return repoJob("check_suite:" + p.CheckSuite.Conclusion)

	// Commit statuses are the classic-CI equivalent of check suites. Statuses
	// attach to commits, not branches; the payload lists up to 10 branches
	// CONTAINING the commit (not necessarily at their head), so this can miss
	// a Renovate branch past that cap and can fire for an already-rebased
	// commit — both self-limiting (coalescing now, the sweep later).
	case "status":
		if cfg.CheckTrigger != CheckTriggerRenovateBranches || p.State != "success" {
			return nil
		}
		for _, b := range p.Branches {
			if hasAnyPrefix(b.Name, cfg.BranchPrefixes) {
				return repoJob("status:success")
			}
		}
		return nil

	case "repository":
		if p.Action == "edited" {
			if p.Changes == nil || p.Changes.DefaultBranch == nil {
				return nil
			}
			return repoJob("repository:default-branch-changed")
		}
		if !repositoryActions[p.Action] {
			return nil
		}
		return repoJob("repository:" + p.Action)

	case "installation":
		if !installationActions[p.Action] || p.Installation.ID == 0 {
			return nil
		}
		return []queue.Job{{
			Key:            "installation:" + strconv.FormatInt(p.Installation.ID, 10),
			Kind:           "installation",
			InstallationID: p.Installation.ID,
			Reason:         "installation:" + p.Action,
			Priority:       queue.PriorityInteractive,
		}}

	case "installation_repositories":
		if p.Action != "added" || p.Installation.ID == 0 {
			return nil
		}
		var jobs []queue.Job
		for _, r := range p.RepositoriesAdded {
			if !ValidRepoName(r.FullName) {
				continue
			}
			jobs = append(jobs, queue.Job{
				Key:            RepoKey(r.FullName),
				Kind:           "repo",
				Repo:           r.FullName,
				InstallationID: p.Installation.ID,
				Reason:         "installation_repositories:added",
				Priority:       queue.PriorityInteractive,
			})
		}
		return jobs

	default:
		return nil
	}
}
