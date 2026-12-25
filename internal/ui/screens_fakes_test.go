package ui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// screenServices is the service layer of the screen tests of group G6: the
// static authorizer of the grants (Authorize), the results in its fields
// and a record of the calls (method and arguments as text).
type screenServices struct {
	calls []string
	err   error // the error of every method but Authorize

	orgs      restapi.Page[restapi.UIOrg]
	repos     restapi.Page[restapi.UIRepo]
	report    *restapi.OrgReport
	jobs      restapi.Page[restapi.JobReport]
	detail    *restapi.JobDetail
	dash      *restapi.RenovateDashboard
	pulls     restapi.Page[restapi.PullRequestStats]
	libyears  *restapi.LibYearsWithStatus
	rates     []restapi.OrgRateLimitSnapshotItem
	ratesNext string // the cursor of the next page of RateSnapshots
	holds     []restapi.OrgHold
	enqueue   restapi.EnqueueResult
	cancel    restapi.CancelResult
	log       string // the body of OpenJobLog
	logErr    error
	// chunks are the stored chunks of the active job (ChunksAfter);
	// chunkErr is its error; chunkCalls records the afterSeq of each call.
	chunks     []logstore.StoredChunk
	chunkErr   error
	chunkCalls []int64
	queues     []restapi.WorkerQueue
	pools      []restapi.Pool
	assigns    []restapi.QueueAssignment
	assignErr  error // the error of ListAssignments when set
	keys       []restapi.APIKey
	created    *restapi.APIKeyCreated
	audit      restapi.Page[restapi.AuditItem]
	depot      *restapi.DepotStatsResponse
	depotErr   error // the error of DepotStats when set
	stats      *restapi.RepositoryStats
	statsErr   error // the error of RepoStats when set
	lastQuery  any
	lastNames  []string
	// The Packages screen (M5 Q-37): the pages of SearchPackages and
	// SearchUsages, the matched count of EnqueuePackageJobs and the
	// arguments of the last package call.
	pkgPage     restapi.PackagePage
	usagePage   restapi.UsagePage
	matched     int
	lastOrg     string
	lastCursor  string
	lastFirst   int
	lastTrigger pkgindex.TriggerFilter
	lastReqID   string
}

var _ Services = (*screenServices)(nil)

func (f *screenServices) call(s string) error {
	f.calls = append(f.calls, s)
	return f.err
}

func (f *screenServices) Authorize(ctx context.Context, p *auth.Principal, req auth.Requirement) error {
	return auth.StaticAuthorizer{}.Check(ctx, p, req)
}

func (f *screenServices) OrgsForUI(_ context.Context, _ *auth.Principal, q restapi.OrgListQuery) (restapi.Page[restapi.UIOrg], error) {
	f.lastQuery = q
	return f.orgs, f.call("OrgsForUI")
}

func (f *screenServices) OrgRepos(_ context.Context, _ *auth.Principal, org string, q restapi.RepoListQuery) (restapi.Page[restapi.UIRepo], error) {
	f.lastQuery = q
	return f.repos, f.call("OrgRepos " + org)
}

func (f *screenServices) OrgReport(_ context.Context, _ *auth.Principal, org string) (*restapi.OrgReport, error) {
	return f.report, f.call("OrgReport " + org)
}

func (f *screenServices) RepoStats(_ context.Context, _ *auth.Principal, orgRepo string) (*restapi.RepositoryStats, error) {
	if err := f.call("RepoStats " + orgRepo); err != nil {
		return nil, err
	}
	return f.stats, f.statsErr
}

func (f *screenServices) RepoJobs(_ context.Context, _ *auth.Principal, orgRepo, cursor string, limit int) (restapi.Page[restapi.JobReport], error) {
	f.lastQuery = []any{cursor, limit}
	return f.jobs, f.call("RepoJobs " + orgRepo)
}

func (f *screenServices) JobDetailForRepo(_ context.Context, _ *auth.Principal, orgRepo string, id uuid.UUID) (*restapi.JobDetail, error) {
	return f.detail, f.call("JobDetailForRepo " + orgRepo + " " + id.String())
}

func (f *screenServices) Dashboard(_ context.Context, _ *auth.Principal, orgRepo string) (*restapi.RenovateDashboard, error) {
	return f.dash, f.call("Dashboard " + orgRepo)
}

func (f *screenServices) PullRequests(_ context.Context, _ *auth.Principal, orgRepo string, q restapi.PullQuery) (restapi.Page[restapi.PullRequestStats], error) {
	f.lastQuery = q
	return f.pulls, f.call("PullRequests " + orgRepo)
}

func (f *screenServices) RepoLibYears(_ context.Context, _ *auth.Principal, orgRepo string) (*restapi.LibYearsWithStatus, error) {
	return f.libyears, f.call("RepoLibYears " + orgRepo)
}

func (f *screenServices) OrgLibYears(_ context.Context, _ *auth.Principal, org string) (*restapi.LibYearsWithStatus, error) {
	return f.libyears, f.call("OrgLibYears " + org)
}

func (f *screenServices) RateSnapshots(_ context.Context, _ *auth.Principal, cursor string, limit int) (restapi.Page[restapi.OrgRateLimitSnapshotItem], error) {
	f.lastQuery = []any{cursor, limit}
	return restapi.Page[restapi.OrgRateLimitSnapshotItem]{Items: f.rates, Next: f.ratesNext}, f.call("RateSnapshots")
}

func (f *screenServices) OrgHolds(context.Context, *auth.Principal) ([]restapi.OrgHold, error) {
	return f.holds, f.call("OrgHolds")
}

func (f *screenServices) PoolImages(context.Context) ([]restapi.PoolImage, error) {
	return nil, f.call("PoolImages")
}

func (f *screenServices) Enqueue(_ context.Context, _ *auth.Principal, orgRepo string, branches []string, reason model.Reason) (restapi.EnqueueResult, error) {
	f.lastNames = branches
	return f.enqueue, f.call("Enqueue " + orgRepo + " " + string(reason))
}

func (f *screenServices) CancelJob(_ context.Context, _ *auth.Principal, orgRepo string, id uuid.UUID) (restapi.CancelResult, error) {
	return f.cancel, f.call("CancelJob " + orgRepo + " " + id.String())
}

func (f *screenServices) OpenJobLog(_ context.Context, _ *auth.Principal, orgRepo string, id uuid.UUID) (*logstore.JobLog, error) {
	if err := f.call("OpenJobLog " + orgRepo + " " + id.String()); err != nil {
		return nil, err
	}
	if f.logErr != nil {
		return nil, f.logErr
	}
	return &logstore.JobLog{JobID: id, Body: io.NopCloser(strings.NewReader(f.log))}, nil
}

// ChunksAfter is the ChunkReader of the tests: the chunks after afterSeq
// in seq order, at most limit.
func (f *screenServices) ChunksAfter(_ context.Context, _ uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error) {
	f.chunkCalls = append(f.chunkCalls, afterSeq)
	if f.chunkErr != nil {
		return nil, f.chunkErr
	}
	var out []logstore.StoredChunk
	for _, c := range f.chunks {
		if c.Seq > afterSeq && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

var _ ChunkReader = (*screenServices)(nil)

func (f *screenServices) ListQueues(context.Context, *auth.Principal) ([]restapi.WorkerQueue, error) {
	return f.queues, f.call("ListQueues")
}

func (f *screenServices) CreateQueue(_ context.Context, _ *auth.Principal, in restapi.QueueInput) (*restapi.WorkerQueue, error) {
	f.lastQuery = in
	return &restapi.WorkerQueue{Name: in.Name}, f.call("CreateQueue " + in.Name)
}

func (f *screenServices) UpdateQueue(_ context.Context, _ *auth.Principal, name string, in restapi.QueueUpdate) (*restapi.WorkerQueue, error) {
	f.lastQuery = in
	return &restapi.WorkerQueue{Name: name}, f.call("UpdateQueue " + name)
}

func (f *screenServices) DeleteQueue(_ context.Context, _ *auth.Principal, name string) error {
	return f.call("DeleteQueue " + name)
}

func (f *screenServices) AssignOrg(_ context.Context, _ *auth.Principal, org, queue string) error {
	return f.call("AssignOrg " + org + " " + queue)
}

func (f *screenServices) ClearOrg(_ context.Context, _ *auth.Principal, org string) error {
	return f.call("ClearOrg " + org)
}

func (f *screenServices) AssignRepo(_ context.Context, _ *auth.Principal, orgRepo, queue string) error {
	return f.call("AssignRepo " + orgRepo + " " + queue)
}

func (f *screenServices) ClearRepo(_ context.Context, _ *auth.Principal, orgRepo string) error {
	return f.call("ClearRepo " + orgRepo)
}

func (f *screenServices) ListAssignments(context.Context, *auth.Principal) ([]restapi.QueueAssignment, error) {
	if err := f.call("ListAssignments"); err != nil {
		return nil, err
	}
	return f.assigns, f.assignErr
}

func (f *screenServices) ListPools(context.Context, *auth.Principal) ([]restapi.Pool, error) {
	return f.pools, f.call("ListPools")
}

func (f *screenServices) ListAPIKeys(context.Context, *auth.Principal) ([]restapi.APIKey, error) {
	return f.keys, f.call("ListAPIKeys")
}

func (f *screenServices) CreateAPIKey(_ context.Context, _ *auth.Principal, in restapi.APIKeyInput) (*restapi.APIKeyCreated, error) {
	f.lastQuery = in
	return f.created, f.call("CreateAPIKey " + in.Name)
}

func (f *screenServices) RevokeAPIKey(_ context.Context, _ *auth.Principal, id string) (*restapi.APIKey, error) {
	return &restapi.APIKey{ID: id}, f.call("RevokeAPIKey " + id)
}

func (f *screenServices) ListAudit(_ context.Context, _ *auth.Principal, q restapi.AuditQuery) (restapi.Page[restapi.AuditItem], error) {
	f.lastQuery = q
	return f.audit, f.call("ListAudit")
}

func (f *screenServices) DepotStats(context.Context, *auth.Principal) (*restapi.DepotStatsResponse, error) {
	if err := f.call("DepotStats"); err != nil {
		return nil, err
	}
	return f.depot, f.depotErr
}

func (f *screenServices) PurgeDepot(_ context.Context, _ *auth.Principal, in restapi.DepotPurgeInput) (depotwire.PurgeResponse, error) {
	f.lastQuery = in
	return depotwire.PurgeResponse{}, f.call("PurgeDepot")
}

func (f *screenServices) SearchPackages(_ context.Context, _ *auth.Principal, org string, q pkgindex.PackageFilter, cursor string, first int) (restapi.PackagePage, error) {
	f.lastQuery, f.lastOrg, f.lastCursor, f.lastFirst = q, org, cursor, first
	return f.pkgPage, f.call("SearchPackages " + org)
}

func (f *screenServices) SearchUsages(_ context.Context, _ *auth.Principal, org string, q pkgindex.UsageFilter, cursor string, first int) (restapi.UsagePage, error) {
	f.lastQuery, f.lastOrg, f.lastCursor, f.lastFirst = q, org, cursor, first
	return f.usagePage, f.call("SearchUsages " + org)
}

func (f *screenServices) EnqueuePackageJobs(_ context.Context, _ *auth.Principal, org string, t pkgindex.TriggerFilter, requestID string) (int, error) {
	f.lastOrg, f.lastTrigger, f.lastReqID = org, t, requestID
	return f.matched, f.call("EnqueuePackageJobs " + org)
}

// screenUI returns the handler of the screen tests: the Auth fake with the
// principal p (a session for every non-nil principal) and the CSRF token
// tok-1, and the services svc. mod changes the default configuration.
func screenUI(t *testing.T, p *auth.Principal, svc *screenServices, mod func(*config.Config), links bool) (http.Handler, *fakeAuth) {
	t.Helper()
	cfg := config.Defaults()
	cfg.UI.SignInModes = []string{"oidc"}
	if mod != nil {
		mod(cfg)
	}
	f := &fakeAuth{p: p, csrf: "tok-1"}
	if p != nil {
		f.s = &auth.Session{Mode: "oidc", Subject: p.Subject}
	}
	o := Options{Config: cfg, Auth: f, Services: svc, Chunks: svc}
	if links {
		o.Links = testLinks{}
	}
	h, _, _ := newUI(t, o)
	return h, f
}

// testLinks is a LinkBuilder of github.com. PullRequestLink uses its
// number so that a test can see which pull request a link opens.
type testLinks struct{}

func (testLinks) PullRequestLink(repo string, n int) string {
	return "https://github.com/" + repo + "/pull/" + strconv.Itoa(n)
}
func (testLinks) OrgLink(org string) string   { return "https://github.com/" + url.PathEscape(org) }
func (testLinks) RepoLink(repo string) string { return "https://github.com/" + repo }
func (testLinks) AvatarURL(login string) string {
	return "https://github.com/" + url.PathEscape(login) + ".png"
}

// post runs a form POST of the values on h.
func post(h http.Handler, path string, v url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// scoped returns a principal with the static grants (a UI session).
func scoped(system bool, grants ...auth.Grant) *auth.Principal {
	s := &auth.Session{Mode: "oidc", Subject: "oidc:https://idp.example.com#u9"}
	return auth.NewUIPrincipal(s, system, grants, nil, "")
}
