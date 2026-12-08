package restapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Test helpers of the G3 tests (reporting reads; M3 critic addition C-11:
// each group has its own helpers file).

// keyOf is an API key principal with grants.
func keyOf(grants ...auth.Grant) *auth.Principal {
	return &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key",
		Grants: grants}
}

// ghUser is a platform token principal without static grants.
func ghUser() *auth.Principal {
	return auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 42, Login: "octo"}, "ghp_test", false, nil)
}

// rbacFake is a platform RBAC Authorizer: allow decides each Check; the
// filters are those of StaticAuthorizer.
func rbacFake(allow func(req auth.Requirement) bool) auth.Authorizer {
	return checkAuthz{check: func(_ *auth.Principal, req auth.Requirement) error {
		if allow(req) {
			return nil
		}
		return auth.ErrForbidden
	}}
}

// rbacDown is an Authorizer whose platform does not answer (Spec 8.4).
var rbacDown = checkAuthz{check: func(*auth.Principal, auth.Requirement) error {
	return &auth.UnavailableError{RetryAfter: 30 * time.Second}
}}

// as is a handler in mode for the principal p (nil: the server API secret)
// and the Authorizer az (nil: StaticAuthorizer), with rbac.enabled set for
// a platform principal and the changes of mod.
func (e *env) as(mode string, p *auth.Principal, az auth.Authorizer, mod ...func(*config.Config)) http.Handler {
	cfg := testConfig(mode)
	cfg.RBAC.Enabled = p != nil && p.Kind == auth.KindPlatformToken
	for _, m := range mod {
		m(cfg)
	}
	o := testOptions(e.API, cfg)
	if p != nil {
		o.Authenticator = seamAuth{p: p}
	}
	o.Authorizer = az
	return New(o)
}

// get sends GET target with a credential (any value passes seamAuth).
func get(h http.Handler, target string) *httptest.ResponseRecorder {
	return do(h, "GET", target, "", authBearer)
}

// want200 checks the status 200 and decodes the body.
func want200[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body %s", w.Code, w.Body.String())
	}
	return decode[T](t, w)
}

// pages follows x-next-cursor from target and returns each page, and
// checks that the Link header names the same cursor (Spec 7.2).
func pages[T any](t *testing.T, h http.Handler, target string) [][]T {
	t.Helper()
	var out [][]T
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	next := target
	for range 100 {
		w := get(h, next)
		out = append(out, want200[[]T](t, w))
		cur := w.Header().Get(HeaderNextCursor)
		if cur == "" {
			if w.Header().Get("Link") != "" {
				t.Fatalf("Link without x-next-cursor: %s", w.Header().Get("Link"))
			}
			return out
		}
		if l := w.Header().Get("Link"); !strings.Contains(l, "cursor="+cur) {
			t.Fatalf("Link %q does not name the cursor %q", l, cur)
		}
		next = target + sep + "cursor=" + cur
	}
	t.Fatal("more than 100 pages")
	return nil
}

// org inserts an organization row without repositories and returns its id.
func (e *env) org(t *testing.T, name string) int64 {
	t.Helper()
	return e.Int(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name, installation_id, installed_at)
VALUES ('default', $1, $1, (SELECT coalesce(max(installation_id), 0) + 1 FROM plumbline.org), now()) RETURNING id`, name)
}

// aggregate writes the org_aggregate row of an organization.
func (e *env) aggregate(t *testing.T, orgID int64, repoCounts, statusCounts, prCounts, libyears string, at time.Time) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.org_aggregate (org_id, repo_counts, status_counts, pr_counts, libyears, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)`, orgID, repoCounts, statusCounts, prCounts, libyears, at)
}

// report writes the repo_report row of a repository.
func (e *env) report(t *testing.T, repoID int64, result, dashboard, libyears *string, at time.Time) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, result, dashboard, libyears, updated_at)
VALUES ($1, gen_random_uuid(), $2, $3::jsonb, $4::jsonb, $5)`, repoID, result, dashboard, libyears, at)
}

// ptr is a pointer to v.
func ptr[T any](v T) *T { return &v }

// pull writes a pull_request row.
func (e *env) pull(t *testing.T, repoID int64, number int, state string, ignored bool) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, ignored, link)
VALUES ($1, $2::int, 'Update dependency x', 'renovate/x-' || $2::int, $3, $4, 'https://github.com/pr/' || $2::int)`,
		repoID, number, state, ignored)
}

// The response types of the tests: the schemas of the reads with each
// timestamp as its JSON text (restapi.Time only encodes).
type (
	orgMetaT struct {
		ID             string  `json:"id"`
		Name           string  `json:"name"`
		Enabled        bool    `json:"enabled"`
		Suspended      bool    `json:"suspended"`
		QueueName      string  `json:"queueName"`
		InstalledAt    *string `json:"installedAt"`
		InstallationID *int64  `json:"installationId"`
		RemovedAt      *string `json:"removedAt"`
	}
	orgReportT struct {
		orgMetaT
		Repositories     OrgInstallationStatusCounts `json:"repositories"`
		RenovateStatuses RenovateRepositoryStatuses  `json:"renovateStatuses"`
		PullRequests     PullRequestSummary          `json:"pullRequests"`
	}
	repoInfoT struct {
		Name        string  `json:"name"`
		Enabled     bool    `json:"enabled"`
		FullName    string  `json:"fullName"`
		QueueName   string  `json:"queueName"`
		InstalledAt *string `json:"installedAt"`
		RemovedAt   *string `json:"removedAt"`
		Status      string  `json:"status"`
	}
	repoStatsT struct {
		ID               string             `json:"id"`
		Name             string             `json:"name"`
		FullName         string             `json:"fullName"`
		QueueName        string             `json:"queueName"`
		InstalledAt      *string            `json:"installedAt"`
		RemovedAt        *string            `json:"removedAt"`
		State            string             `json:"state"`
		Status           string             `json:"status"`
		PullRequestStats PullRequestSummary `json:"pullRequestStats"`
	}
	pullT struct {
		RepoID      string  `json:"repoId"`
		PRNumber    int64   `json:"prNumber"`
		PRTitle     string  `json:"prTitle"`
		BranchName  string  `json:"branchName"`
		PRCreatedAt *string `json:"prCreatedAt"`
		State       string  `json:"state"`
		Link        string  `json:"link"`
	}
	jobReportT struct {
		JobID            string                     `json:"jobId"`
		Reason           string                     `json:"reason"`
		AddedAt          string                     `json:"addedAt"`
		StartedAt        *string                    `json:"startedAt"`
		CompletedAt      *string                    `json:"completedAt"`
		LogLocation      *string                    `json:"logLocation"`
		QueueName        *string                    `json:"queueName"`
		Status           string                     `json:"status"`
		ArtifactErrors   map[string][]ArtifactError `json:"artifactErrors"`
		Error            *ErrorObject               `json:"error"`
		PlumblineOutcome *string                    `json:"plumblineOutcome"`
	}
	libYearsT struct {
		LibYearsWithStatus
		ID        string       `json:"id"`
		Type      string       `json:"type"`
		Suspended bool         `json:"suspended"`
		Installed bool         `json:"installed"`
		Name      string       `json:"name"`
		UpdatedAt string       `json:"updatedAt"`
		Details   *[]libYearsT `json:"details"`
	}
	rateT struct {
		Snapshot  GitHubRateLimitSnapshot `json:"snapshot"`
		UpdatedAt string                  `json:"updatedAt"`
		IsStale   bool                    `json:"isStale"`
		Org       string                  `json:"org"`
	}
)

// histJob is a job_history row of the tests.
type histJob struct {
	ID          uuid.UUID
	RepoID      int64
	Added       time.Time
	Completed   time.Time
	Termination string // also the outcome, except worker-failure (infra-failure)
	LogKey      *string
	ErrName     *string
	ErrMsg      *string
}

// history inserts a finished job with attempt 1 and its job_attempt row.
func (e *env) history(t *testing.T, j histJob) uuid.UUID {
	t.Helper()
	if j.ID == uuid.Nil {
		j.ID = uuid.New()
	}
	outcome := j.Termination
	if outcome == "worker-failure" {
		outcome = "infra-failure"
	}
	e.Exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, started_at, completed_at,
       attempts, queue_at_dequeue, log_key, outcome, termination, error_name, error_message)
VALUES ($1, $2, 'schedule-hot', 10, $3, $3, $4, 1, 'main', $5, $6, $7, $8, $9)`,
		j.ID, j.RepoID, j.Added, j.Completed, j.LogKey, outcome, j.Termination, j.ErrName, j.ErrMsg)
	if j.LogKey != nil {
		e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 1, 'default', 'main', $4)`, j.ID, j.RepoID, j.Added, *j.LogKey)
	}
	return j.ID
}
