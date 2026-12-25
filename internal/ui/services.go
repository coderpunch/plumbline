package ui

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Services is the service layer of the REST API that the UI calls with the
// principal of the session (Spec 8.1, ADR-014): the method set of
// *restapi.Service (M4 plan Section 2.8). Tests use a fake.
type Services interface {
	Authorize(ctx context.Context, p *auth.Principal, req auth.Requirement) error
	OrgsForUI(ctx context.Context, p *auth.Principal, q restapi.OrgListQuery) (restapi.Page[restapi.UIOrg], error)
	OrgRepos(ctx context.Context, p *auth.Principal, org string, q restapi.RepoListQuery) (restapi.Page[restapi.UIRepo], error)
	OrgReport(ctx context.Context, p *auth.Principal, org string) (*restapi.OrgReport, error)
	RepoStats(ctx context.Context, p *auth.Principal, orgRepo string) (*restapi.RepositoryStats, error)
	RepoJobs(ctx context.Context, p *auth.Principal, orgRepo, cursor string, limit int) (restapi.Page[restapi.JobReport], error)
	JobDetailForRepo(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (*restapi.JobDetail, error)
	Dashboard(ctx context.Context, p *auth.Principal, orgRepo string) (*restapi.RenovateDashboard, error)
	PullRequests(ctx context.Context, p *auth.Principal, orgRepo string, q restapi.PullQuery) (restapi.Page[restapi.PullRequestStats], error)
	RepoLibYears(ctx context.Context, p *auth.Principal, orgRepo string) (*restapi.LibYearsWithStatus, error)
	OrgLibYears(ctx context.Context, p *auth.Principal, org string) (*restapi.LibYearsWithStatus, error)
	RateSnapshots(ctx context.Context, p *auth.Principal, cursor string, limit int) (restapi.Page[restapi.OrgRateLimitSnapshotItem], error)
	OrgHolds(ctx context.Context, p *auth.Principal) ([]restapi.OrgHold, error)
	PoolImages(ctx context.Context) ([]restapi.PoolImage, error)

	Enqueue(ctx context.Context, p *auth.Principal, orgRepo string, branches []string, reason model.Reason) (restapi.EnqueueResult, error)
	CancelJob(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (restapi.CancelResult, error)
	OpenJobLog(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (*logstore.JobLog, error)

	ListQueues(ctx context.Context, p *auth.Principal) ([]restapi.WorkerQueue, error)
	CreateQueue(ctx context.Context, p *auth.Principal, in restapi.QueueInput) (*restapi.WorkerQueue, error)
	UpdateQueue(ctx context.Context, p *auth.Principal, name string, in restapi.QueueUpdate) (*restapi.WorkerQueue, error)
	DeleteQueue(ctx context.Context, p *auth.Principal, name string) error
	AssignOrg(ctx context.Context, p *auth.Principal, org, queue string) error
	ClearOrg(ctx context.Context, p *auth.Principal, org string) error
	AssignRepo(ctx context.Context, p *auth.Principal, orgRepo, queue string) error
	ClearRepo(ctx context.Context, p *auth.Principal, orgRepo string) error
	ListAssignments(ctx context.Context, p *auth.Principal) ([]restapi.QueueAssignment, error)
	ListPools(ctx context.Context, p *auth.Principal) ([]restapi.Pool, error)
	ListAPIKeys(ctx context.Context, p *auth.Principal) ([]restapi.APIKey, error)
	CreateAPIKey(ctx context.Context, p *auth.Principal, in restapi.APIKeyInput) (*restapi.APIKeyCreated, error)
	RevokeAPIKey(ctx context.Context, p *auth.Principal, id string) (*restapi.APIKey, error)
	ListAudit(ctx context.Context, p *auth.Principal, q restapi.AuditQuery) (restapi.Page[restapi.AuditItem], error)
	DepotStats(ctx context.Context, p *auth.Principal) (*restapi.DepotStatsResponse, error)
	PurgeDepot(ctx context.Context, p *auth.Principal, in restapi.DepotPurgeInput) (depotwire.PurgeResponse, error)

	// The Packages screen (Spec 8.6; M5 Q-37): org "" is the System scope
	// of all organizations, else the organization (org:write).
	SearchPackages(ctx context.Context, p *auth.Principal, org string, f pkgindex.PackageFilter, cursor string, first int) (restapi.PackagePage, error)
	SearchUsages(ctx context.Context, p *auth.Principal, org string, f pkgindex.UsageFilter, cursor string, first int) (restapi.UsagePage, error)
	EnqueuePackageJobs(ctx context.Context, p *auth.Principal, org string, f pkgindex.TriggerFilter, requestID string) (int, error)
}

var _ Services = (*restapi.Service)(nil)

// SignInLink is one button of the sign-in page (Spec 8.5: one button for
// each mode).
type SignInLink struct {
	Mode  string // oidc | github
	Label string
	URL   string // GET /oauth/<mode>/start?return=<path>
}

// Auth is the UI authentication of the uiauth service (Spec 8.5, Spec
// 8.7; M4 plan Section 2.6): *uiauth.Service implements it.
type Auth interface {
	// Middleware authenticates the request (static files exempt, M4 Q-31)
	// and applies the guard of Spec 8.7 (origin and CSRF checks).
	Middleware(next http.Handler) http.Handler
	// OAuthHandler serves /oauth/ (the start, callback and link paths).
	OAuthHandler() http.Handler
	PrincipalFrom(ctx context.Context) *auth.Principal
	SessionFrom(ctx context.Context) *auth.Session
	CSRFTokenFrom(ctx context.Context) string
	// FormActionOrigins are the origins that the CSP form-action adds
	// after ui.csp.formAction (Spec 8.7).
	FormActionOrigins(ctx context.Context) []string
	SignOut(w http.ResponseWriter, r *http.Request) // POST /ui/sign-out
	Unlink(w http.ResponseWriter, r *http.Request)  // POST /ui/account/unlink
	SignInLinks(ret string) []SignInLink
	// LinkURL is the GET URL of the GitHub account link, "" when
	// ui.github.clientId is empty (Spec 8.5).
	LinkURL(ret string) string
	ListSessions(ctx context.Context, cursor string, limit int) ([]auth.Session, string, error)
	// DeleteSession deletes the session of the handle base64url(id_hash)
	// (Spec 8.6 Sessions screen).
	DeleteSession(ctx context.Context, p *auth.Principal, handle string) error
}

// NavItem is one entry of the navigation of the layout. ID is the stable
// hook of the browser tests (data-testid="nav-<ID>", KT-05).
type NavItem struct {
	ID, Label, Path string
	Active          bool
}

// Page is the data of every template (M4 plan Section 2.6): the layout of
// group G3 reads the common fields; the screens of group G6 fill Data.
type Page struct {
	Title, Version, CSRFToken string
	Session                   *auth.Session
	// UserAvatar is the avatar of the user of Session (Spec 8.6 rules,
	// EE-192); render fills it.
	UserAvatar *avatar
	Nav        []NavItem
	Flash      string // a result text from a fixed list (Post/Redirect/Get, Spec 8.6)
	Data       any
}
