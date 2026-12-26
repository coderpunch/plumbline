// Package platform holds the platform adapter of Plumbline (ADR-017).
//
// The trust split of ADR-013 also splits the adapter (Spec 2.2.8, Spec 4.1.1).
// Each role builds only the part that it needs, with only its own credentials:
//
//	Part              Role                  Credential of the part
//	WebhookVerifier   plumbline-webhook     webhook secret; reads headers and raw body, does not parse it
//	EventMapper       plumbline-api         none (task inbox-map)
//	RBACLookup        plumbline-api         the token of the caller
//	Discoverer        plumbline-controller  GitHub App key
//	CredentialIssuer  plumbline-controller  GitHub App key
//	RateLimiter       plumbline-controller  GitHub App key
//	HookReconciler    plumbline-controller  admin token of the platform (M7)
//
// The binary contains all packages. The protection is the mount: only the
// controller Pod mounts the App key file (ADR-013).
//
// The Go code of Spec 4.1.1 and Spec 4.5.3 is copied here verbatim. The
// additions are marked "Design choice".
package platform

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
)

// Kind is the value of PLUMBLINE_PLATFORM.
//
// Design choice: Kind is an alias of model.PlatformKind, so that the closed
// set has one definition (Spec 3.2.4 platform.type) and the constants of
// Spec 4.1.1 keep their names here.
type Kind = model.PlatformKind

const (
	KindGitHub          Kind = model.PlatformGitHub          // GitHub.com (M1); GHES and GHE.com (M7)
	KindGitLab          Kind = model.PlatformGitLab          // M7
	KindBitbucketServer Kind = model.PlatformBitbucketServer // Bitbucket Data Center, M7
)

// InstallationRef names one GitHub App installation. GitLab and Bitbucket DC
// have one installation with ID 0: the scope of the bot account. Its
// organizations are the groups or the projects of Section 4.1.7.
type InstallationRef struct {
	ID      int64
	Account string // organization, user or group
}

type Installation struct {
	Ref                 InstallationRef
	RepositorySelection string     // "all" or "selected" (EE-020)
	SuspendedAt         *time.Time // GitHub only; nil if not suspended
	// AccountID is the platform ID of the account (GitHub account.id): the
	// key org.platform_key (Spec 3.2.4). 0 if the platform gave none.
	AccountID int64
}

type Repository struct {
	PlatformID    int64  // stable across renames; the key of the repo row
	FullName      string // "<org>/<repo>"; GitLab: "<group>/<subgroup>/<project>"
	DefaultBranch string
	Fork          bool
	Archived      bool
	Disabled      bool // the platform disabled the repository
	Private       bool // platform field "private"; App Sync copies it to repo.private (ADR-034)
	// Organization is the account of the installation on GitHub, the full group
	// path on GitLab and the project key on Bitbucket DC (ADR-032).
	Organization string
}

type Bot struct {
	UserID    int64
	Login     string // GitHub: "<app slug>[bot]"
	GitAuthor string // "<name> <<id>+<login>@users.noreply.<host>>"
}

// Delivery is the result of a signature check. The verifier does not parse the body.
type Delivery struct {
	ID    string // GitHub: X-GitHub-Delivery
	Event string // GitHub: X-GitHub-Event
}

// WebhookVerifier runs in plumbline-webhook.
type WebhookVerifier interface {
	Verify(h http.Header, body []byte) (Delivery, error)
}

// Design choice: the platform-neutral errors of WebhookVerifier.Verify
// (Spec 4.5.1 steps 2 and 3). Each adapter wraps them, so the intake tests
// them with errors.Is: ErrBadSignature gets 401 and ErrMissingHeader gets
// 400 (Spec 4.5.1, Spec 4.5.10 "A header is absent"). The intake treats
// every other Verify error as a bad signature (fail closed).
var (
	ErrBadSignature  = errors.New("platform: bad or absent webhook signature")
	ErrMissingHeader = errors.New("platform: webhook event or delivery header is absent or empty")
)

// DeliveryPeeker is an optional part of a WebhookVerifier. Peek reads the
// event and the delivery ID from the headers without any check. The intake
// uses the values only for the metric label and the log of a delivery that
// it refuses before or at the check (Spec 10.4.3); they are not trusted.
//
// Design choice: the header names are platform data (Spec 4.5.10), so the
// intake gets them from the adapter.
type DeliveryPeeker interface {
	Peek(h http.Header) Delivery
}

// EventMapper runs in plumbline-api. Parse decodes only the fields that Map
// reads. Parse and Map are pure functions: no I/O, no clock (port of the
// prototype function MapToJobs). Thus, an error of Parse is final.
type EventMapper interface {
	Parse(d Delivery, body []byte) (Event, error)
	Map(e Event, view RepoView, bot Bot, cfg MapConfig) []Action
}

// Discoverer runs in plumbline-controller (App Sync).
type Discoverer interface {
	Bot(ctx context.Context) (Bot, error)
	ListInstallations(ctx context.Context) ([]Installation, error)
	// ListRepositories calls visit for each page. It returns an error if
	// one page fails. Then App Sync must not mark any repository removed.
	ListRepositories(ctx context.Context, inst InstallationRef, visit func([]Repository) error) error
}

// CredentialIssuer runs in plumbline-controller.
type CredentialIssuer interface {
	// jobID gives the token name plumbline-job-<jobId> on GitLab and Bitbucket DC.
	MintJobToken(ctx context.Context, inst InstallationRef, repo Repository, jobID string) (JobToken, error)
	// MintPresetToken mints the preset token of Section 5.5.8: contents read
	// and metadata read on the repositories repoNames ("<org>/<repo>", all of
	// the organization of inst, without the job repository). It checks the
	// response with the checks 1 to 4 of Section 5.5.2 and never returns a
	// cached token. The controller calls it only for a non-empty list.
	//
	// Design choice: Section 4.1.1 has no such method; Section 5.5.5 gives it
	// only on ghapp.Minter. The method is here so that the controller mints
	// both tokens through one part. GitLab and Bitbucket DC have no preset
	// token: their adapters return ErrNotSupported.
	MintPresetToken(ctx context.Context, inst InstallationRef, repoNames []string) (JobToken, error)
	// RevokeJobToken uses t.Value on GitHub. On GitLab and Bitbucket DC it finds
	// the token of repo by its name, so t.Value can be empty (Section 4.1.7).
	// On GitHub it also revokes a preset token (Section 5.5.3, Section 5.5.5).
	RevokeJobToken(ctx context.Context, repo Repository, jobID string, t JobToken) error
	JobPlatformConfig(repo Repository, bot Bot, t JobToken) JobPlatformConfig
}

type JobToken struct {
	Value     string // secret: only in the job Secret, never in PostgreSQL (ADR-008)
	ExpiresAt time.Time
}

// JobPlatformConfig holds the platform keys of config.json (Section 5.4).
type JobPlatformConfig struct {
	Platform  string            // "platform"
	Endpoint  string            // "endpoint"
	Username  string            // "username"
	GitAuthor string            // "gitAuthor"
	HostRules []map[string]any  // for example the github.com token on GHES (EE-007)
	Env       map[string]string // for example RENOVATE_X_REBASE_PAGINATION_LINKS (EE-006)
}

// RateLimiter runs in plumbline-controller (Section 6.7).
type RateLimiter interface {
	RateLimit(ctx context.Context, inst InstallationRef) (RateLimitSnapshot, error)
}

// HookReconciler runs in plumbline-controller. The GitHub adapter returns nil.
type HookReconciler interface {
	ReconcileHooks(ctx context.Context, repo Repository) error
	RemoveHooks(ctx context.Context, repo Repository) error
}

// RBACLookup runs in plumbline-api (Section 8.4). It reads the platform
// roles of a caller. auth.Authorizer (Section 8.1) uses it for the decision.
type RBACLookup interface {
	Identity(ctx context.Context, callerToken string) (Identity, error)
	RepoRole(ctx context.Context, callerToken, fullName string) (Role, error)
	OrgRole(ctx context.Context, callerToken, org string) (Role, error)
}

// Factory builds the parts of one platform. Each role calls only the
// constructors of its own parts.
type Factory interface {
	Kind() Kind
	NewWebhookVerifier(secret []byte) (WebhookVerifier, error)
	NewEventMapper() EventMapper
	NewDiscoverer(c ControllerCredentials) (Discoverer, error)
	NewCredentialIssuer(c ControllerCredentials) (CredentialIssuer, error)
	NewRateLimiter(c ControllerCredentials) (RateLimiter, error)
	NewHookReconciler(c ControllerCredentials) (HookReconciler, error)
	NewRBACLookup() (RBACLookup, error)
}

// ControllerCredentials holds the file paths of the controller secrets
// (Spec 4.1.1, Spec 9.2, Spec 9.3). The adapter reads each file itself, so a
// secret value never passes through the configuration.
//
// Design choice: Spec 4.1.1 names the type but gives no fields. The fields
// are the controller settings of Spec 9.2 that a platform part needs to call
// the platform. The App ID is not a secret, but it belongs to the App key.
type ControllerCredentials struct {
	GitHubAppID        int64  // github.appId (EE-003)
	GitHubAppKeyFile   string // github.appKeyFile: PKCS#1 or PKCS#8 PEM (EE-003)
	GitHubBotUserID    int64  // github.botUserId; 0 resolves it (EE-005)
	GitHubComTokenFile string // github.githubComTokenFile (M7, EE-007); "" if not set
	GitLabPATFile      string // gitlab.patFile (M7, EE-008)
	BitbucketUser      string // bitbucket.user (M7, EE-009)
	BitbucketPATFile   string // bitbucket.patFile (M7, EE-009)
	AdminTokenFile     string // PLUMBLINE_ADMIN_TOKEN_FILE for HookReconciler (M7, EE-010)
	// JobCredential is platform.jobCredential: "project-token" (default) or
	// "bot-token". GitHub ignores it (Section 4.1.7, ADR-032).
	JobCredential string
}

// Values of ControllerCredentials.JobCredential (Spec 4.1.7, Spec 9.2, ADR-032).
const (
	JobCredentialProjectToken = "project-token"
	JobCredentialBotToken     = "bot-token"
)

// Values of Installation.RepositorySelection (EE-020).
const (
	RepositorySelectionAll      = "all"
	RepositorySelectionSelected = "selected"
)
