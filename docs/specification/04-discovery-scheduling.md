# 4. Platforms, discovery, scheduling and queues

This section specifies how Plumbline connects to the code platform and finds the repositories. It also specifies when each repository gets a job, and the order in which the controller starts the jobs.

The section starts at the platform and ends at the claim of a job. [Section 5](05-execution.md) specifies the run after the claim. [Section 3](03-data-model.md) gives the tables and the full SQL statements.

| Part | Component that does the work | First milestone |
| --- | --- | --- |
| Platform adapter, GitHub.com | all roles, each with its own part | M1 |
| GHES, GHE.com, GitLab, Bitbucket Data Center | all roles | M7 (OD-2) |
| App Sync, start-up tasks, schedulers, dispatcher | `plumbline-controller` (leader only) | M1 |
| Webhook intake | `plumbline-webhook` | M1 |
| Webhook map, enqueue from the API | `plumbline-api` | M1 |
| Worker queue API | `plumbline-api` | M3 |
| OSV `remediate` scheduler | `plumbline-api` (scan), `plumbline-controller` (job configuration) | M5 |

`I-nn` are the internal interfaces of [Section 2.5](02-architecture.md). Marks in this section: "Initial" marks a start value to tune. "Design decision" marks a choice of the Plumbline design. "(Inference.)" marks a conclusion that no source states. "Not measured" marks a number that no source gives.

## 4.1 Platform adapter interface and platform connections

### 4.1.1 Adapter interface

Plumbline must have a platform adapter interface from M1 (ADR-017, OD-2). The adapter covers discovery, webhook checks, the event map, job credentials, RBAC data, rate-limit data and the webhook reconcile.

The trust split of ADR-013 also splits the adapter. Each role builds only the part that it needs, with only its own credentials:

| Part | Role | Credentials of the part | GitHub (M1) | GitLab, Bitbucket DC (M7) |
| --- | --- | --- | --- | --- |
| `WebhookVerifier` | `plumbline-webhook` | Webhook secret | HMAC `X-Hub-Signature-256` | Token or HMAC header (Section 4.1.4, 4.1.5) |
| `EventMapper` | `plumbline-api` | None | Map of Section 4.5.4 | Maps of Section 4.5.10 (U-03) |
| `Discoverer` | `plumbline-controller` | GitHub App key | App installations | Bot account (Section 4.2.9) |
| `CredentialIssuer` | `plumbline-controller` | GitHub App key | Token for one repository (ADR-008) | A token for the one project of the job; the bot user token only with `platform.jobCredential: bot-token` (ADR-032, Section 4.1.7) |
| `RateLimiter` | `plumbline-controller` | GitHub App key | `GET /rate_limit` | None (empty snapshot) |
| `HookReconciler` | `plumbline-controller` | Admin token (M7) | No operation | List, compare, repair (EE-010) |
| `RBACLookup` | `plumbline-api` | The token of the caller | GitHub RBAC (M3) | Bitbucket DC RBAC (M7) |

The interface is this Go code. Names are design decisions. [Section 5.5](05-execution.md) specifies the token rules. [Section 8.4](08-auth-rbac-ui.md) specifies the RBAC rules.

```go
// Package platform holds the platform adapter of Plumbline (ADR-017).
package platform

import (
	"context"
	"net/http"
	"time"
)

// Kind is the value of PLUMBLINE_PLATFORM.
type Kind string

const (
	KindGitHub          Kind = "github"           // GitHub.com (M1); GHES and GHE.com (M7)
	KindGitLab          Kind = "gitlab"           // M7
	KindBitbucketServer Kind = "bitbucket-server" // Bitbucket Data Center, M7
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
	// RevokeJobToken uses t.Value on GitHub. On GitLab and Bitbucket DC it finds
	// the token of repo by its name, so t.Value can be empty (Section 4.1.7).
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
```

Section 4.5.3 defines `Event`, `RepoView`, `MapConfig` and `Action`. [Section 6.7](06-depot.md) defines `RateLimitSnapshot`. Section 8.4 defines `Identity` and `Role`. `ControllerCredentials` holds the file paths of the controller secrets ([Section 9.3](09-configuration.md)).

These rules apply to every adapter:

- The process must stop at start if `PLUMBLINE_PLATFORM` has a value other than `github`, `gitlab` or `bitbucket-server` (EE-002).
- In M1 to M6, Plumbline must refuse `gitlab` and `bitbucket-server` at start with the error "platform not available before M7". (Design decision.)
- The adapter returns typed errors: `ErrNotFound`, `ErrUnauthorized`, and `ErrRateLimited` with the reset time. Callers decide on retries. (Design decision.)
- One adapter conformance suite runs the same cases against each adapter with a fake platform server. The suite reuses the test fakes of the prototype (OD-1; prototype:internal/app/e2e_test.go). [Section 13.1](13-testing-milestones.md) gives the test levels.

### 4.1.2 GitHub.com (M1)

The GitHub adapter is a port of the prototype packages `ghapp`, `hook` and the endpoint part of `config` (OD-1). This table gives the reuse for the scope of this section:

| Prototype code | What it does | Plumbline |
| --- | --- | --- |
| prototype:internal/ghapp/ghapp.go:L78-L99 | App JWT (RS256 with `crypto/rsa`) | Reuse |
| prototype:internal/ghapp/ghapp.go:L145-L196 | Bot login `<slug>[bot]`; bot user ID through `GET /users/{login}` with an installation token | Reuse; store the result in the `platform` row |
| prototype:internal/ghapp/ghapp.go:L198-L212 | `GET /app/installations`, 100 for each page | Reuse |
| prototype:internal/ghapp/ghapp.go:L214-L230 | `GET /repos/{owner}/{repo}/installation`, with a check of dot-only segments | Reuse for the API enqueue of a repository that App Sync did not find yet |
| prototype:internal/ghapp/ghapp.go:L233-L254 | Installation token without a request body; cache | Change: the App Sync token asks only `metadata: read`; job tokens follow ADR-008 |
| prototype:internal/config/config.go:L152-L172 | API URL to git host: github.com, GHE.com, GHES | Reuse; tests in M7 (OD-2) |
| prototype:internal/config/config.go:L174-L193 | Private key in PKCS#1 or PKCS#8 PEM | Reuse |
| prototype:internal/httpserver/httpserver.go:L34-L47 | `X-Hub-Signature-256` check with `hmac.Equal` | Reuse in `WebhookVerifier` |
| prototype:internal/hook/hook.go | Event map | Port with changes (Section 4.5.9) |

Settings of the GitHub connection ([Section 9.2](09-configuration.md) gives the full schema):

| YAML key | Environment variable | Default | Rule |
| --- | --- | --- | --- |
| `platform` | `PLUMBLINE_PLATFORM` | `github` | EE-002 |
| `endpoint` | `PLUMBLINE_ENDPOINT` | `https://api.github.com/` | Must end with `/`. Else the process stops with a clear error (EE-002). |
| `github.appId` | `PLUMBLINE_GITHUB_APP_ID` | none | Necessary in `plumbline-controller` |
| `github.appKeyFile` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | none | Only the controller mounts the file (EE-003, ADR-013). No inline key, no `base64://` form. |
| `github.botUserId` | `PLUMBLINE_GITHUB_BOT_USER_ID` | `0` (resolve) | EE-005 |
| `webhook.secretFile` | `PLUMBLINE_WEBHOOK_SECRET_FILE` | none | Only the webhook role mounts the file (Section 4.5.1) |

At start, the controller leader must do these checks. If a check fails with a configuration error, the process stops with a clear error. A configuration error is an App key that the process cannot read or parse, or the answer 401 or 404 to `GET /app`. For another error (a network error, the answer 429 or 5xx, an error of the bot lookup or a database error), the leader keeps its term. The job lifecycle (adoption, finalize, cancel and node loss) runs, and the leader does the checks again after 5 s, then after a doubled wait, at most 60 s. The start-up tasks, the schedulers, the dispatcher and the configuration checks start only after the checks pass. A failed fence ends the term ([Section 3.4](03-data-model.md)). (Design decision.)

1. Read and parse the App key (PKCS#1 or PKCS#8).
2. Call `GET /app` with the App JWT. The prototype does the same check at start (prototype:internal/app/app.go:L208-L211).
3. Get the bot identity (EE-005). Use `github.botUserId` if it is not `0`. Else call `GET /users/<slug>[bot]` with an installation token of any installation (prototype:internal/ghapp/ghapp.go:L154-L196). Write the result into the `platform` row ([Section 3.2](03-data-model.md)).

If the App has no installation yet, step 3 cannot get a token. Then the controller starts, and App Sync repeats step 3 after it finds the first installation. EE calls the user API without authentication one time at start (Renovate spec Section 6.5). Plumbline does not do this unauthenticated call (r1 §4).

The bot identity has three values:

| Value | Rule | Source |
| --- | --- | --- |
| Login | `<App slug>[bot]` | prototype:internal/ghapp/ghapp.go:L145-L152; renovate/lib/modules/platform/github/readme.md:L126-L128 |
| User ID | Numeric ID of the bot user. The loop guard matches it first, because it does not change when the App changes its name. | prototype:internal/hook/hook.go:L226-L240 |
| `gitAuthor` | `<login> <<user ID>+<login>@users.noreply.github.com>`. The name part is the bot login, as in [Section 5.4.1](05-execution.md), not the display name of the App. | renovate/lib/modules/platform/github/readme.md:L130-L134 |

The GitHub calls of the server roles:

| Call | Authentication | Role | Use |
| --- | --- | --- | --- |
| `GET /app` | App JWT | controller | Start check, App slug |
| `GET /app/installations` | App JWT | controller | App Sync; `suspended_at` gives the suspend state (prototype:internal/ghapp/ghapp.go:L43-L46) |
| `POST /app/installations/{id}/access_tokens` | App JWT | controller | App Sync token (`permissions: {"metadata": "read"}`); job tokens (Section 5.5) |
| `GET /installation/repositories` | Installation token | controller | App Sync, 100 for each page |
| `GET /users/{login}` | Installation token | controller | Bot user ID |
| `GET /repos/{owner}/{repo}/installation` | App JWT | controller | Installation of one repository |
| `GET /app/hook/deliveries`, `POST /app/hook/deliveries/{id}/attempts` | App JWT | controller | Redelivery of failed deliveries (Section 4.2.6; P1 §4.1) |
| `GET /rate_limit` | Installation token | controller | Rate-limit snapshot ([Section 6.7](06-depot.md)) |
| `DELETE /installation/token` | Job token | controller | Revoke (Section 5.5) |
| User and permission calls | The token of the caller | api | RBAC (Section 8.4) |

The adapter also builds the link of a pull request from the endpoint (`platform.LinkBuilder`). `https://api.github.com/` gives `https://github.com/<org>/<repo>/pull/<number>`. A GitHub Enterprise Server endpoint `https://<host>/api/v3/` gives `https://<host>/<org>/<repo>/pull/<number>`. The ingest and the inbox map write this link into `pull_request.link` ([Section 7.6](07-api-reporting-events.md)). (Design decision, ADR-037.)

From M4, `platform.LinkBuilder` also gives the links of the Web UI ([Section 8.6](08-auth-rbac-ui.md)) from `platform.webUrl`: `<web URL>/<org>` for an organization, `<web URL>/<org>/<repo>` for a repository and `<web URL>/<login>.png` for the avatar of a user or an organization. (Design decision, ADR-038.)

The server roles send the user agent `plumbline/<version>` on each platform call (EE-011, ADR-019). They never send `mend-renovate`. Jobs keep the default user agent of the CLI. A pool can set the CLI option `userAgent` in its Renovate admin configuration. This is the Plumbline form of the EE variable `RENOVATE_USER_AGENT` (EE-011).

All GitHub calls of the server roles go through one HTTP client. It retries `429` and `5xx` answers and obeys `Retry-After`. It is a port of the prototype package `httpx` (r4 §6.1).

### 4.1.3 GitHub Enterprise Server and GHE.com (M7)

The GitHub adapter also serves GitHub Enterprise Server (GHES) and GHE.com with data residency. The prototype already maps both API URL forms to the git host (prototype:internal/config/config.go:L152-L172). Acceptance tests for both are in M7 (OD-2).

| Item | GHE.com | GHES | Source |
| --- | --- | --- | --- |
| `endpoint` | `https://api.<subdomain>.ghe.com/` | `https://<host>/api/v3/` | Renovate spec Section 6.5; prototype:internal/config/config.go:L154-L158 |
| Git host | `<subdomain>.ghe.com` | `<host>` | prototype:internal/config/config.go:L159-L172 |
| `gitAuthor` domain | `users.noreply.<git host>` | `users.noreply.<host>` | renovate/lib/modules/platform/github/readme.md:L130-L134 |
| Pagination link rewrite (EE-006) | Not necessary | `github.rebasePaginationLinks` (`PLUMBLINE_GITHUB_REBASE_PAGINATION_LINKS`), default `false` (U-45) | Renovate spec Section 6.5 |
| github.com token for changelogs (EE-007) | `github.githubComTokenFile` | `github.githubComTokenFile` | Renovate spec Section 6.5; renovate/docs/usage/getting-started/running.md:L249-L254 |

Rules for GHES:

- If `github.rebasePaginationLinks` is `true`, the server roles change the host of each `rel="next"` link to the host of `endpoint`. The controller also writes `RENOVATE_X_REBASE_PAGINATION_LINKS=true` into the job `env` file (EE-006, I-01). If the value is `false`, the server roles ignore a `rel="next"` link to another origin (Renovate spec Section 6.5).
- If `github.githubComTokenFile` has a value, the controller adds a host rule `{"matchHost": "github.com", "token": "<value>"}` to `config.json` of each job (EE-007). The Renovate documentation allows a host rule in place of `RENOVATE_GITHUB_COM_TOKEN` (renovate/docs/usage/getting-started/running.md:L249-L254). The token must be read-only.

### 4.1.4 GitLab (M7)

| Item | Rule | Source |
| --- | --- | --- |
| Bot account | A dedicated user with a personal access token. Scopes: `api`, `read_user`, `write_repository`. File `PLUMBLINE_GITLAB_PAT_FILE`. | EE-008; Renovate spec Section 6.5 |
| `endpoint` | For example `https://gitlab.com/api/v4/`. It must end with `/`. | Renovate spec Section 6.5 |
| Discovery | Projects where the bot has Developer access or more | EE-014; Renovate spec Section 6.6 |
| Webhook triggers | Push events (all branches), Issues events, Merge request events. A group or project webhook, not a server hook. | Renovate spec Section 6.5 |
| Webhook check | The `X-Gitlab-Token` header must equal the webhook secret (constant-time comparison) | Renovate spec Section 6.5; mog:src/webhook/resolver.go:L170-L177 |
| Automatic webhooks | `PLUMBLINE_WEBHOOK_URL` and `PLUMBLINE_ADMIN_TOKEN_FILE` (default: the bot token, which needs Maintainer). GitLab 17.1 or later. | EE-010; Renovate spec Section 6.5 |
| `suspended` | Always `false` | OA:L2586-L2593 |
| Organization | The full group path of the project, for example `infrastructure/renovate` | ADR-032; Renovate spec Section 7.9; Section 4.1.7 |
| Job credential | By default, a project access token for the one project of the job, with an expiry of one day. The controller makes it for each job and revokes it at the job end. The bot then needs the role Maintainer in the project. The bot user token only with `platform.jobCredential: bot-token` (Section 4.1.7). | ADR-032 |

### 4.1.5 Bitbucket Data Center (M7)

| Item | Rule | Source |
| --- | --- | --- |
| Bot account | A user with only the global "Bitbucket User" access, plus an HTTP access token with `Project read` and `Repository write`. Variables `PLUMBLINE_BITBUCKET_USER` and `PLUMBLINE_BITBUCKET_PAT_FILE`. | EE-009; Renovate spec Section 6.5 |
| Admin access | The bot must not have Admin or System admin. With these permissions, it gets all repositories, and the owner cannot control the scope. | Renovate spec Section 6.5 |
| Discovery | Repositories where the bot has write access | EE-014; Renovate spec Section 6.6 |
| Webhook events | `repo:refs_changed`, `repo:modified`, `pr:modified`; project level `project:modified` | Renovate spec Section 6.5 |
| Webhook check | HMAC-SHA256 of the body with the webhook secret in the `X-Hub-Signature` header (`sha256=<hex>`); event name in `X-Event-Key` | Atlassian "Event payload" and "Manage webhooks" pages (URLs in the Sources line). The mogenius code has the same check, but for Bitbucket Cloud (mog:src/webhook/bitbucket.go:L13-L25). |
| Changed files | The payload has no list of changed files. Thus, every base-branch push gives `main-commit`. | Renovate spec Section 6.5, Renovate spec Section 6.8 |
| Automatic webhooks | `PLUMBLINE_WEBHOOK_URL` and `PLUMBLINE_ADMIN_TOKEN_FILE` (necessary) | EE-010; Renovate spec Section 6.5 |
| RBAC | Bitbucket DC permission map | EE-173; Section 8.4 |
| Organization | The project key, for example `INFRA` | ADR-032; Section 4.1.7 |
| Job credential | By default, an HTTP access token of the one repository of the job, with an expiry of one day. The bot then needs repository admin on that repository, not a global admin permission. The bot user token only with `platform.jobCredential: bot-token` (Section 4.1.7). | ADR-032 |

### 4.1.6 Platforms out of scope

Plumbline supports only the five platforms of EE (EE-001; Renovate spec Section 6.5). Gitea, Forgejo, Bitbucket Cloud and Azure DevOps are out of scope (ADR-017). The mogenius code has handlers for Gitea and Forgejo (mog:src/webhook/gitea.go, mog:src/webhook/forgejo.go). Plumbline does not port them.

### 4.1.7 GitLab and Bitbucket Data Center: organizations and job credential (M7)

GitLab and Bitbucket Data Center have no App installation. ADR-032 gives these rules for both platforms. (Design decision.)

| Item | GitLab | Bitbucket Data Center |
| --- | --- | --- |
| Installation | One, with ID 0: the scope of the bot account | The same |
| Organization (`org` row) | The full group path of the project (`namespace.full_path`) | The project key (`project.key`) |
| `org.platform_key` | The namespace ID as text | The project ID as text |
| `org.installation_id` | `NULL` | `NULL` |
| `repo.full_name` | `path_with_namespace`, for example `infrastructure/renovate/api` | `<project key>/<repository slug>` |
| `repo.platform_key` | The project ID | The repository ID |
| Bot identity | `GET /user` with the bot token: `id` and `username` | The user `PLUMBLINE_BITBUCKET_USER`; `GET /rest/api/1.0/users/<name>` gives the `id` |
| `suspended` | Always `false` | Always `false` |

Rules for the organizations:

- An entry of `tenants[].orgs` names a full group path or a project key. The rule of Section 4.2.2 for an organization without a tenant applies.
- The EE API paths get the organization in the `{org}` value. [Section 7.2](07-api-reporting-events.md) gives the path rule for a value with `/`.
- A personal project of Bitbucket Data Center has a key that starts with `~`. App Sync skips its repositories and logs their count. (Design decision.)
- No suspend state exists. The suspend steps of Section 4.3.4 never run on these platforms.

The key `platform.jobCredential` selects the job credential on these two platforms ([Section 9.2](09-configuration.md), ADR-032). It has the values `project-token` (default) and `bot-token`. It does not apply to GitHub.

With `project-token`, the controller makes one token for the one project of each job and revokes it at the job end:

| Item | GitLab | Bitbucket Data Center |
| --- | --- | --- |
| Kind of token | A project access token | An HTTP access token of the repository |
| Role that the bot needs | Maintainer in the project | Repository admin |
| Make (`MintJobToken`), with the bot token | `POST /projects/<id>/access_tokens` with `name`, `scopes: ["api", "write_repository"]`, `access_level: 30` and `expires_at` | `PUT /rest/access-tokens/latest/projects/<key>/repos/<slug>` with `name`, `permissions: ["REPO_WRITE"]` and `expiryDays: 1` |
| Name of the token | `plumbline-job-<jobId>` | `plumbline-job-<jobId>` |
| Expiry | The shortest that GitLab allows: the next day | One day |
| Revoke (`RevokeJobToken`), with the bot token | List the access tokens of the project. Delete each token with the name of the job: `DELETE /projects/<id>/access_tokens/<token id>`. | List the access tokens of the repository. Delete each token with the name of the job: `DELETE /rest/access-tokens/latest/projects/<key>/repos/<slug>/<token id>`. |
| `JobPlatformConfig` | `platform: gitlab` and the key `token` | `platform: bitbucket-server` and the key `token` |

(Inference from the public platform documentation. IT-26 and ET-17 confirm them in M7.)

Rules for `project-token`:

- `JobToken.ExpiresAt` is the expiry of the platform. The controller revokes the token at each point where it revokes a GitHub job token ([Section 5.5](05-execution.md)).
- The revoke finds the token by its name. Thus, adoption needs no token value and no token ID from the job Secret.
- The token is in `config.json` of the job Secret and in the `redact` list (Section 5.2).
- If the instance or the role of the bot cannot make such a token, the job fails with `access-token-error` (Section 5.9). Plumbline does not fall back to `bot-token` by itself.
- The platform acts for such a token as a token user, not as the bot user. On GitLab, the username of this user starts with `project_<project ID>_bot`. On Bitbucket Data Center, the actor has the name of the token. The event maps of Section 4.5.10 treat such a sender as the bot. (Inference from the public platform documentation. IT-26 and ET-17 confirm it in M7.)
- The deadline rules of Section 5.6 stay the same on all platforms.

With `bot-token`, the job gets the token of the bot user, as in EE. It is an explicit setting:

- `MintJobToken` returns the bot token with an `ExpiresAt` of zero. `RevokeJobToken` does nothing.
- On GitLab, `JobPlatformConfig` gives the key `token`. On Bitbucket Data Center, it gives `username` and the key `password` with the token.
- The token is long-lived, and it covers each project of the bot account. Thus, a job VM holds a token for each repository of the bot. Only this setting has this residual risk ([Section 11.7](11-security.md)).

(Inference: the API paths and the field names of this subsection come from the public REST documentation of the two platforms. No file of this repository gives them. The adapter suite of M7 checks each call against a real test instance, [Section 13.2](13-testing-milestones.md).)

Sources: ADR-002, ADR-008, ADR-011, ADR-013, ADR-017, ADR-019, ADR-032, ADR-034, ADR-037, ADR-038; OD-1, OD-2; r1 EE-001 to EE-011, EE-014, U-45, §4; r4 §6.1; Renovate spec Section 6.5, Renovate spec Section 6.6, Renovate spec Section 7.9; renovate/lib/modules/platform/github/readme.md:L118-L134; renovate/docs/usage/getting-started/running.md:L249-L254; prototype:internal/ghapp/ghapp.go, prototype:internal/config/config.go:L152-L193, prototype:internal/app/app.go:L208-L219, prototype:internal/httpserver/httpserver.go:L34-L47; mog:src/webhook/resolver.go:L170-L177, mog:src/webhook/bitbucket.go:L13-L25; OA:L2579-L2595; https://confluence.atlassian.com/bitbucketserver/event-payload-938025882.html and https://confluence.atlassian.com/bitbucketserver/managing-webhooks-in-bitbucket-server-938025878.html (accessed 2026-11-28); https://docs.github.com/en/rest/apps/apps, https://docs.github.com/en/rest/apps/installations, https://docs.github.com/en/rest/apps/webhooks (accessed 2026-11-28).

## 4.2 App Sync and start-up tasks

### 4.2.1 Triggers

App Sync gets the list of installations and repositories from the platform and writes it into the `org` and `repo` tables (EE-014). Only the controller leader runs App Sync (EE-016, U-19).

| Trigger | Task | Scope | Source |
| --- | --- | --- | --- |
| Cron `sync.cron` (`PLUMBLINE_CRON_APP_SYNC`), default `0 0,4,8,12,16,20 * * *` | `app-sync` | All installations | EE-015; Renovate spec Section 6.6 |
| First lease take after a process start, if `sync.onStartup` is `true` | `app-sync` | All installations | EE-016; ADR-005 |
| `POST /system/v1/sync` | `app-sync` | All installations | EE-114; [Section 7.3](07-api-reporting-events.md) |
| A lifecycle webhook (Section 4.5.4, rows 2 to 15) | `app-sync` with `fromWebhook: true` | One installation | Design decision |
| A webhook for a repository that is not in the database, in a known installation | `app-sync` with `fromWebhook: true` | One installation | Design decision |

GitHub sends `installation` events, so a slow periodic sync is enough on GitHub (EE-015 note, inference of r1). The webhook trigger makes lifecycle changes fast. App Sync reads the real state from the platform API. Thus, the order of lifecycle deliveries does not matter. (Design decision.)

### 4.2.2 Algorithm for GitHub

One `app-sync` task does these steps. Steps 1 to 3 cover all installations. Steps 4 to 8 apply to each installation of the list, one after the other.

1. Call `GET /app/installations` with the App JWT. Read all pages.
2. For each installation that the database does not have, insert an `org` row with the tenant whose `tenants[].orgs` list names the account. Mark the installation as new for step 7. If no tenant names the account, insert no row and skip steps 4 to 8 for this installation (rule below).
3. Find each `org` row whose installation is not in the list. Set its `removed_at`. Then do the removal steps of Section 4.3.5 for its repositories.
4. If the installation has a `suspended_at` value, do the suspend steps of Section 4.3.4. Do not mint a token for it. Go to the next installation.
5. If the installation has no `suspended_at` value and its `org` row is suspended, do the unsuspend steps of Section 4.3.4.
6. Mint an installation token with `permissions: {"metadata": "read"}`. Read all pages of `GET /installation/repositories`.
7. Upsert each repository by its platform ID (`repo.platform_key`). Copy the GitHub field `private` into `repo.private` (ADR-034). Apply the repository filter and the repository rules (Section 4.3). A repository that the database does not have is new. Enqueue each new, enabled repository with the reason of Section 4.2.4.
8. Mark each `repo` row of the installation that is not in the list as removed (Section 4.3.5).
9. Write `scheduler_state.last_scheduling` of `sync` (EE-031).

Data-safety rule: a page of step 1 or step 6 can fail. Then the task must not do step 3 or step 8 for the installations of that page. The task fails and retries (Section 4.10.3). A failed list must never remove repositories. (Design decision.)

Installation without a tenant (ADR-026): the account of an installation can be in no `tenants[].orgs` list. Then these rules apply. (Design decision.)

- App Sync inserts no `org` row and no `repo` row for the installation. It continues with the other installations.
- App Sync logs one warning for each sync. The warning names each such account.
- App Sync sets the gauge `plumbline_appsync_unassigned_installations` to the number of these installations ([Section 10.4](10-operations.md)).
- The inbox map ignores each webhook of such an installation (Section 4.5.7).
- When a later configuration names the account in a tenant, the next App Sync treats the installation as new (`installed`).
- An account can leave all tenant lists while its `org` row exists. Then App Sync does the removal steps of Section 4.3.5 for this organization, as for an installation that is not in the list.

A scoped task (`app-sync:<installation ID>`) also does steps 1 to 3. Then it does steps 4 to 8 only for its installation. Thus, it finds a removed installation. (Design decision.)

The upsert key is the platform repository ID (`repo.platform_key`), not the name. Thus, a rename or a transfer changes `full_name` and keeps the history, the queue assignment and the repository cache of the repository. (Design decision.)

The tenant of a repository can change: a transfer to an organization of another tenant, or a configuration that moves its organization to another tenant. Then App Sync deletes the `repo_cache` rows of the repository in the transaction of that change. The trust domain changes with the tenant ([Section 6.3](06-depot.md), rule I9; design decision, ADR-036).

### 4.2.3 Organization and repository records

App Sync writes these fields. The EE field is the name in the API ([Section 7.3](07-api-reporting-events.md)). [Section 3.2](03-data-model.md) gives the columns.

| EE field (`OrgMeta`, `Organization`) | Rule | Source |
| --- | --- | --- |
| `id` | Plumbline organization ID (string) | OA:L2976-L2989 |
| `name`, `organizationName` | Account login of the installation | EE-020 |
| `enabled` | `false` if every repository of the organization is not enabled; else `true` | Design decision |
| `suspended` | `true` while `suspended_at` has a value (GitHub); always `false` on GitLab and Bitbucket DC | EE-020; OA:L2586-L2593 |
| `installationId` | GitHub installation ID | EE-020 |
| `repositorySelection` | `all` or `selected`, from the installation | EE-020; OA:L2574-L2578 |
| `installedAt` | Time of the first App Sync that found the installation | EE-020 |
| `removedAt` | Time of the App Sync that did not find it | EE-020 |
| `queueName` | Organization assignment, else `main` (Section 4.8.2) | EE-054 |

| EE field (`RepositoryInfo`, `RepositoryStats`) | Rule | Source |
| --- | --- | --- |
| `id` | Plumbline repository ID (string) | EE-021 |
| `name`, `fullName` | From the platform; updated at each App Sync | EE-021 |
| `enabled` | `false` if the filter excludes the repository, a repository rule sets `enabled: false`, or the platform archived or disabled it; else `true` | EE-018; ADR-016 |
| `state` | `installed` or `removed` in the table. The API shows `org-suspended` for an installed repository of a suspended organization ([Section 3.2](03-data-model.md)). | EE-021; OA:L3152-L3157 |
| `status` | Status of the last finished job ([Section 5.9](05-execution.md)). No finished job gives the internal status `new`; the EE API shows `unknown` (U-07). | EE-021; U-07 |
| `installedAt`, `removedAt` | As for the organization | EE-021 |
| `queueName` | Repository assignment, then organization assignment, then `main` | EE-054 |

App Sync also writes `repo.private` from the platform field `private` at each run (ADR-034). No EE field shows it. The RBAC rules of [Section 8.4](08-auth-rbac-ui.md) read the column.

### 4.2.4 Discovery reasons (U-12)

| Case | Reason | Priority |
| --- | --- | --- |
| The repository belongs to an installation that is new to Plumbline | `installed` | 50 |
| A webhook triggered the App Sync, and the repository is new or is new under its current name (rename, transfer, unarchive) | `repositories-added` | 60 |
| A periodic, start-up or API App Sync found a new repository in a known installation | `repositories-added-sync` | 60 |
| The installation changed from suspended to not suspended | `unsuspend` (each enabled repository) | 50 |

An installation is new to Plumbline while no complete repository list of the installation ended at or after `org.installed_at`. After a complete list in steps 6 and 7, step 8 of Section 4.2.2 sets `org.repos_listed_at`, also for a list without repositories. Thus, the first repository of a known installation without repositories gets `repositories-added` or `repositories-added-sync`. (Design decision.)

A rename, a transfer or an unarchive is "new under its current name". Renovate links branches and pull requests to the repository name. Thus, a prompt run after a rename is useful. The prototype also starts a run for these actions (prototype:internal/hook/hook.go:L59-L69). (Design decision.)

New repositories get `not_before = now + random(0, schedulers.spread)` (Section 4.4.5). This spreads the first runs of a large installation.

### 4.2.5 Modes `bulk` and `batch` (EE-017, U-41)

| `sync.mode` (`PLUMBLINE_SYNC_MODE`) | Effect |
| --- | --- |
| `bulk` (default) | One `app-sync` task does all installations, one after the other. |
| `batch` | The periodic task lists the installations. Then it inserts one child `app-sync` task for each group of `sync.batchSize` installations. |

`sync.batchSize` (`PLUMBLINE_SYNC_BATCH_SIZE`) has the default 1 (U-41). The EE example also syncs one organization at a time in `batch` mode (EE-017). The child tasks run in any order and can retry one by one.

### 4.2.6 Failed deliveries

A webhook outage loses events. Each periodic App Sync on GitHub does these steps after step 9 (P1 §4.1):

1. Call `GET /app/hook/deliveries` with `per_page=100`. Follow the `cursor` of the `Link` header to the next page. Stop at the first delivery whose `delivered_at` is not later than `platform.redelivery_after` ([Section 3.2](03-data-model.md)). If the column is empty, stop at the first delivery that is older than 3 days. (Inference: the list is newest first. No GitHub page states the order. M0 checks it.)
2. Group the listed deliveries by their field `guid`. The `guid` is the `X-GitHub-Delivery` value, and `webhook_inbox.delivery_id` holds the same value. The field `id` is a different, numeric value. The task asks PostgreSQL for the GUIDs of each page, and it keeps in memory only the GUIDs that are not in `webhook_inbox`. It keeps at most 100,000 of them (initial). With more, it removes the newest ones, writes a warning to the log and leaves them for the next App Sync. It does not stop the list at a number, because the list ends with the oldest deliveries, and GitHub deletes those first. (Design decision, ADR-040.)
3. A GUID is complete if one of its deliveries has the `status` `OK`, or if the GUID is in `webhook_inbox`. The GitHub example script uses the same `status` rule. The filter `status=failure` is not enough, because it matches only the HTTP codes 400 to 599, and a timeout has no such code. (Inference.)
4. Sort the GUIDs by the `delivered_at` of their oldest delivery, the oldest first. For each GUID that is not complete, call `POST /app/hook/deliveries/{id}/attempts` one time, with the numeric `id` of its newest delivery.
5. Stop after 100 redeliveries (initial), but first examine each GUID with the same time as the last one. Write the `delivered_at` of the last GUID of step 4 that the task examined into `platform.redelivery_after`. Thus, the next App Sync continues after it. If step 2 left GUIDs for the next App Sync, or a redelivery call failed, write a time just before the oldest delivery of these GUIDs, when it is earlier. A GUID whose newest delivery is older than 3 days does not hold the time back.

A redelivery that fails again is a new delivery with the same `guid` and a later `delivered_at`. Thus, the next App Sync lists it again and redelivers the GUID one more time. The rule gives at most one redelivery of a GUID for each sync (ADR-026).

GitHub gives a redelivery the same `X-GitHub-Delivery` value (P1 §4.3; GitHub webhook best practices page). Thus, the inbox removes duplicates (Section 4.5.1). GitHub does not redeliver a failed delivery itself, and it can redeliver only deliveries of the past 3 days. The default App Sync cron runs each 4 hours, so a short outage stays inside that window. An outage of more than 3 days loses events, and the schedulers cover them. `sync.redeliverFailed` (default `true`) turns this off. The controller reads only the delivery IDs of `webhook_inbox`. It never reads a payload (ADR-013).

### 4.2.7 Start-up tasks (EE-016, EE-019)

The start-up tasks run when both of these conditions are true (ADR-005, ADR-026):

- The lease take is the first lease take of the process after its process start. The flag is in process memory.
- No other process held the lease in the last TTL before the take. This means: the lease of another holder did not end less than one TTL (15 s, [Section 3.4](03-data-model.md)) before the take.

Thus, a start of the fleet after a stop runs the start-up tasks one time. A leader change to a standby replica in a fleet that runs takes the lease inside one TTL, so it does not run them. This applies also to the first lease take of that standby replica. Both switches are thus safe with more than one controller replica. EE tells you to turn them off with more than one Server (Renovate spec Section 7.4).

| YAML key | Environment variable | Values | Default |
| --- | --- | --- | --- |
| `sync.onStartup` | `PLUMBLINE_SYNC_ON_STARTUP` | `true`, `false` | `true` |
| `sync.enqueueOnStartup` | `PLUMBLINE_ENQUEUE_JOBS_ON_STARTUP` | `enabled`, `discovered`, `disabled` | `discovered` |

| `enqueueOnStartup` | Effect |
| --- | --- |
| `enabled` | The start-up App Sync enqueues new repositories as usual. Then the leader enqueues each enabled repository with reason `schedule-all` and the spread of Section 4.4.5. |
| `discovered` | The start-up App Sync enqueues only new repositories (Section 4.2.4). |
| `disabled` | The start-up App Sync enqueues no job. The HOT scheduler selects the new repositories later, because their status is `new`. If HOT has the value `always`, the start rule of Section 4.4.2 enqueues them. |

The leader does the start-up steps in this order. The order follows the inference of Renovate spec Section 6.6.

```mermaid
flowchart LR
  A["Migrations"] --> B["Take the leader lease"]
  B --> C["Declared queues and assignments"]
  C --> D["App Sync if onStartup"]
  D --> E["Start-up enqueue"]
  E --> F["Start schedulers and dispatcher"]
```

Step C writes the declared objects of Section 4.8.4. If the start-up App Sync fails, the leader logs the error and continues with step E. The task retries later (Section 4.10.3).

The lifecycle controller (adoption, Pod watch, cancel scan, node watch) starts before step D and runs during the start-up tasks. The dispatcher waits for the first adoption. (Design decision.)

A start-up App Sync without errors writes an `app-sync` row with result `success` into `task_history` ([Section 3.2](03-data-model.md)). At each lease take, the new leader sets `plumbline_app_sync_last_success_timestamp_seconds` from the newest such row ([Section 10.4](10-operations.md)). (Design decision.)

### 4.2.8 Webhook reconcile (M7, EE-010)

On GitLab and Bitbucket DC with `PLUMBLINE_WEBHOOK_URL`, each App Sync inserts one `webhook-reconcile` task for each enabled repository. The task lists the hooks of the repository and compares the URL and the events with the Plumbline hook. Then it adds or repairs the hook. A removed repository gets a remove call. EE adds hooks only to repositories that are not in its database (issue #762). Plumbline also covers repositories that are already in the database (EE-010).

### 4.2.9 Discovery on GitLab and Bitbucket Data Center (M7)

On these platforms, one `app-sync` task covers the full scope of the bot account (installation ID 0, Section 4.1.7). The task does these steps (ADR-032):

1. Get the bot identity (Section 4.1.7). Write it into the `platform` row.
2. List the repositories of the bot account. Read all pages.
3. Group the repositories by their organization (Section 4.1.7). For each organization that the database does not have, insert an `org` row. The tenant rule of Section 4.2.2 applies.
4. Upsert each repository by its platform ID. Apply the repository filter and the repository rules (Section 4.3).
5. Enqueue each new, enabled repository with the reason of Section 4.2.4.
6. Mark each `repo` row that is not in the list as removed (Section 4.3.5).
7. Set `removed_at` of each `org` row that has no repository in the list.
8. Insert the `webhook-reconcile` tasks, if `PLUMBLINE_WEBHOOK_URL` has a value (Section 4.2.8).
9. Write `scheduler_state.last_scheduling` of `sync`.

The data-safety rule of Section 4.2.2 applies: if one page of step 2 fails, the task must not do steps 6 and 7.

| Item | GitLab | Bitbucket Data Center |
| --- | --- | --- |
| List call | `GET /projects?min_access_level=30&order_by=id&sort=asc&pagination=keyset&per_page=100`; follow the `Link` header | `GET /rest/api/1.0/repos?permission=REPO_WRITE&limit=100&start=<n>`; follow `nextPageStart` until `isLastPage` |
| Scope | Projects where the bot has Developer access (level 30) or more (EE-014) | Repositories where the bot has write access (EE-014) |
| Organization | `namespace.full_path` | `project.key` |
| Full name | `path_with_namespace` | `<project.key>/<slug>` |
| Default branch | `default_branch` | `GET /rest/api/1.0/projects/<key>/repos/<slug>/default-branch`, field `displayId` |
| Fork | `forked_from_project` is present | `origin` is present |
| Archived | `archived` | `archived` |
| Private | `visibility` is not `public` | `public` is `false` |
| `repositorySelection` of the organization | `selected` (design decision) | `selected` (design decision) |

Rules:

- The discovery reasons are those of Section 4.2.4. The first sync of a deployment gives `installed`. A later periodic, start-up or API sync gives `repositories-added-sync`. A sync from a webhook gives `repositories-added`.
- No lifecycle webhook exists on these platforms, except `repo:modified` and `project:modified` of Bitbucket Data Center (Section 4.5.10). Thus, the periodic sync finds new and removed repositories.
- The mode `batch` of Section 4.2.5 makes one child task for each group of `sync.batchSize` organizations.
- `sync.forkProcessing: managed` gives `disabled` on these platforms (Section 4.3.3).
- The redelivery of Section 4.2.6 does not apply. These platforms have no delivery list for the bot account.

Sources: ADR-003, ADR-005, ADR-013, ADR-017, ADR-026, ADR-032, ADR-034, ADR-036; r1 EE-014 to EE-021, EE-054, U-07, U-12, U-19, U-41; P2 §4.1, §4.2; P1 §4.1; P3 §4.1; https://docs.github.com/en/rest/apps/webhooks, https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries, https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks, https://docs.github.com/en/webhooks/using-webhooks/best-practices-for-using-webhooks (accessed 2026-11-28); Renovate spec Section 6.6, Renovate spec Section 7.4; OA:L2574-L2606, OA:L2976-L3012, OA:L3152-L3157; prototype:internal/hook/hook.go:L59-L69, prototype:internal/ghapp/ghapp.go:L43-L46.

## 4.3 Repository filter, forks, suspend and unsuspend

### 4.3.1 Repository filter (EE-018)

The filter selects the repositories that Plumbline serves. The CLI option `autodiscover` stays off in every job ([Section 5.4](05-execution.md)). Excluded repositories get no jobs (EE-018, since EE 14.7.0).

| Form | Value |
| --- | --- |
| Environment | `PLUMBLINE_AUTODISCOVER_FILTER`: a comma list, the EE format. A pattern cannot contain a comma. |
| YAML | `sync.autodiscoverFilter`: a list of strings. A pattern can contain a comma. |
| Not set or empty | All repositories of all installations. |

The match rules are those of the CLI function `matchRegexOrGlobList` (renovate/lib/util/string-match.ts:L11-L106):

| Pattern | Rule |
| --- | --- |
| `*` | Matches each repository. |
| `/<regex>/` or `/<regex>/i` | A regular expression. `i` ignores the case. Plumbline uses the Go package `regexp`, which is RE2. EE also documents RE2 (EE-018). |
| `!/<regex>/` | A negative regular expression. |
| Other text | A minimatch glob with `dot: true` and `nocase: true`. A `!` at the start makes it negative. |
| A list | At least one positive pattern must match, if the list has positive patterns. Each negative pattern must hold. |

Example:

```yaml
sync:
  autodiscoverFilter:
    - "coderpunch/*"
    - "!coderpunch/archive-*"
    - "!/^coderpunch/tmp-.+$/i"
```

The Go glob matcher must give the same results as the CLI. The M1 test vectors come from renovate/lib/util/string-match.spec.ts and renovate/lib/workers/global/autodiscover.spec.ts. App Sync applies a changed filter at the next run. A repository that the filter excludes keeps its row with `enabled = false`. App Sync moves its `pending` job to the history with outcome `purged` ([Section 5.9](05-execution.md)).

### 4.3.2 Repository rules

`repositoryRules` set values for each repository ([Section 9.2](09-configuration.md) gives the schema and the precedence). These rule keys apply in this section:

| Key | Effect | Section |
| --- | --- | --- |
| `enabled` | `false` excludes the repository, as the filter does | 4.3.1 |
| `schedule` | Changes the value of one scheduler for the repository | 4.4.7 |
| `priorityOffset` | An integer that the controller adds to the priority of each job of the repository | 4.6 |

### 4.3.3 Fork processing (EE-022, U-37)

Plumbline has one name for the setting: `sync.forkProcessing` (`PLUMBLINE_FORK_PROCESSING`) (U-37). EE has two names for it (Renovate spec Section 9.3 item 15). An unknown value stops the start. The controller writes the effective value into the fixed key `forkProcessing` of `config.json` (Section 5.4).

| Setting | Effective `forkProcessing` in `config.json` | Source |
| --- | --- | --- |
| Not set | `enabled` | The CLI changes `auto` to `enabled` when `autodiscover` is off (renovate/lib/workers/global/config/parse/index.ts:L242-L246). |
| `enabled` | `enabled` | EE-022 |
| `disabled` | `disabled` | EE-022 |
| `managed` | `enabled` for an installation with `repositorySelection: selected`; `disabled` for `all`; `disabled` on GitLab and Bitbucket DC | EE-022; CO:L432-L441 |

Plumbline enqueues forks like other repositories. With `disabled`, the CLI still reads the default configuration file of a fork. A fork that sets `forkProcessing: enabled` there gets its run (renovate/lib/workers/repository/init/apis.ts:L61-L88). Thus, App Sync must not filter forks out. It never sets `disabled_reason = 'fork'` and never sets `enabled = false` for a fork ([Section 3.2](03-data-model.md)). In each job, the CLI decides if it processes the fork. A fork that the CLI skips gets the status `disabled` (Section 5.9). Then only the ALL scheduler selects it (Section 4.4.1). (Inference.)

### 4.3.4 Suspend and unsuspend (EE-023, U-11)

GitHub shows a suspended installation with `suspended_at` (prototype:internal/ghapp/ghapp.go:L43-L46). App Sync finds the change from the webhook trigger or from the periodic run.

| Event | Effect |
| --- | --- |
| Suspend | Set `org.suspended = true`. The API then shows the state `org-suspended` for its repositories. Move each `pending` job to the history with outcome `purged`. Insert a `job_cancel` row with the reason `suspend` for each active job (system stop, below). The schedulers skip the organization. The inbox map ignores its webhooks. |
| Unsuspend | Set `org.suspended = false`. Enqueue one job with reason `unsuspend` for each enabled repository. |

A suspended installation blocks the API access of the App. Thus, an active job can fail and retry with `access-token-error` (Section 5.9). The stop prevents that retry. (Inference.)

System stop (ADR-026): App Sync stops an active job with a row in `job_cancel` (`RequestSystemCancel`, [Section 3.3](03-data-model.md)). The reason is `suspend` for a suspended organization. It is `removed` for a removed repository or organization (Section 4.3.5). `requested_by` is `system:app-sync`. The cancel steps of [Section 5.10](05-execution.md) then stop the job. The outcome is `cancelled`, and the job gets no retry. (Design decision.)

### 4.3.5 Archive, removal and platform-disabled repositories

| Case | Effect |
| --- | --- |
| Archived or platform-disabled repository | `enabled = false`. Move the `pending` job to the history with outcome `purged`. No scheduled job. An unarchive gives `repositories-added`. |
| Repository not in the list of its installation (removed from the installation, deleted, or transferred out) | `state = removed`, `removed_at = now`, `enabled = false`. Move the `pending` job to the history with outcome `purged`. Insert a `job_cancel` row with the reason `removed` for the active job (system stop, Section 4.3.4). |
| Installation not in the list | `org.removed_at = now`. Each repository of the organization gets the removal effect. |

The history rows, the logs and the reports of a removed repository stay until their retention ends ([Section 3.6](03-data-model.md)).

Sources: ADR-016, ADR-026; r1 EE-018, EE-022, EE-023, U-11, U-37; P2 §4.1; P3 §4.1; Renovate spec Section 6.6, Renovate spec Section 9.3; CO:L305-L311, CO:L432-L441; renovate/lib/util/string-match.ts:L11-L106; renovate/lib/workers/global/autodiscover.ts:L66-L114; renovate/lib/workers/global/config/parse/index.ts:L242-L246; renovate/lib/workers/repository/init/apis.ts:L61-L88; prototype:internal/ghapp/ghapp.go:L43-L46.

## 4.4 Schedulers HOT, COLD, CAPPED and ALL

### 4.4.1 The four schedulers (EE-024 to EE-027)

| Scheduler | YAML key | Environment variable | EE default | Statuses that it selects | Reason |
| --- | --- | --- | --- | --- | --- |
| HOT | `schedulers.hot` | `PLUMBLINE_CRON_JOB_SCHEDULER_HOT` | `0 * * * *` | `new`, `activated` | `schedule-hot` |
| COLD | `schedulers.cold` | `PLUMBLINE_CRON_JOB_SCHEDULER_COLD` | `10 0 * * *` | `onboarded`, `onboarding`, `failed`, `unknown` | `schedule-cold` |
| CAPPED | `schedulers.capped` | `PLUMBLINE_CRON_JOB_SCHEDULER_CAPPED` | `20 0 * * 0` | `resource-limit`, `timeout`, `kernel-out-of-memory` | `schedule-capped` |
| ALL | `schedulers.all` | `PLUMBLINE_CRON_JOB_SCHEDULER_ALL` | `30 0 1 * *` | All statuses, `disabled` also (U-06) | `schedule-all` |

Notes on the status sets:

- `new` is the internal status of a repository without a finished job (U-07).
- COLD also selects `unknown`. The EE sources assign `unknown` to no scheduler except ALL. A repository with an unknown error then waits up to one month. (Design decision.)
- CAPPED also selects the internal status `kernel-out-of-memory`. The EE API shows it as `resource-limit` (ADR-022).
- ALL selects `disabled` repositories. This is the only scheduled way back for a repository without webhooks (U-06). The EE sources disagree on this point (Renovate spec Section 7.4).

Each scheduler selects only repositories with these properties: `enabled = true`, `state = installed`, organization not suspended and not removed (Section 4.3).

Plumbline does not read the retired EE variable `MEND_RNV_CRON_JOB_SCHEDULER` and has no Plumbline form of it. Thus, no Plumbline part produces the reason `hourly`. The value stays in the reason table for wire compatibility (Section 4.6). (Design decision.)

### 4.4.2 Values `off`, `always` and a cron expression (EE-028, U-05)

| Value | Effect |
| --- | --- |
| `off` | The scheduler does not fire. `Status.scheduler.<name>.cron` shows `off`. |
| A cron expression | The scheduler fires at each match of the expression in the zone of Section 4.4.4. |
| `always` | No cron fire. When a job ends, the controller looks at the new status of the repository. If this scheduler selects that status, the controller enqueues the repository again (U-05). |

Rules for `always`:

- The next entry gets `not_before = max(now, started_at + schedulers.alwaysMinInterval)`. `schedulers.alwaysMinInterval` (`PLUMBLINE_SCHEDULER_ALWAYS_MIN_INTERVAL`) has the default 5 min (U-05).
- The controller checks HOT, COLD, CAPPED and then ALL. The first scheduler with `always` whose status set contains the new status gives the reason.
- A repository rule can set `always` for one repository (Section 4.4.7).
- The enqueue is the normal upsert (Section 4.7.2). Thus, `always` adds at most one entry.
- Start rule (ADR-026): a repository without a job end gets no entry from the rule above. Thus, the leader enqueues each repository that the scheduler selects one time in two cases. Case 1 is a change of the value to `always` (`scheduler_state.configured_at` changes). Case 2 is the start of the schedulers after a lease take (Section 4.2.7). These entries get the reason of the scheduler and `not_before = now + random(0, schedulers.spread)`. (Design decision.)

### 4.4.3 Cron syntax (EE-029)

EE uses the library `croner` since EE 12.0.0. Months are `1-12`, days of the week are `0-7` (0 and 7 are Sunday), and the extended `croner` syntax is valid (Renovate spec Section 6.7). EE-029 is partial in Plumbline, because no known Go parser has all `croner` extensions (ADR-002).

Plumbline rules (design decisions):

- An expression has five fields: minute, hour, day of month, month, day of week. EE also uses five fields (EE-015).
- M0 chooses the parser with a conformance list. The candidate is `netresearch/go-cron` v0.19.0 with the option `DowOrDom` (P3 §4.2).
- With `DowOrDom`, a day-of-month field and a day-of-week field match with OR. (Inference: standard cron uses OR; P3 §4.2 did not verify the `croner` behavior.)
- Plumbline refuses `L`, `#`, `W` and `?`, a seconds field, and the prefixes `CRON_TZ=` and `TZ=`. The process stops at start with an error that names the field. The EE defaults do not use these forms (P3 §4.2).
- The M0 list decides on the names of months and days (`JAN`, `MON`) and on descriptors such as `@hourly`. If the parser does not give the same result as `croner`, Plumbline refuses the form.

The M0 conformance list must contain at least these cases. [Section 13.2](13-testing-milestones.md) holds the test.

| Expression | Expected result | Why |
| --- | --- | --- |
| `0 0,4,8,12,16,20 * * *` | Fires each day at 00:00, 04:00, 08:00, 12:00, 16:00 and 20:00 | App Sync default (EE-015) |
| `0 * * * *` | Each hour at minute 0 | HOT default |
| `10 0 * * *` | Each day at 00:10 | COLD default |
| `20 0 * * 0` and `20 0 * * 7` | Each Sunday at 00:20 | CAPPED default; 0 and 7 are Sunday (Renovate spec Section 6.7) |
| `30 0 1 * *` | Day 1 of each month at 00:30 | ALL default |
| `5 * * * *` | Each hour at minute 5 | COLD for coderpunch |
| `20 * * * *` | Each hour at minute 20 | Rollup repair (U-49) |
| `*/15 9-17 * * 1-5` | Each 15 min from 09:00 to 17:45, Monday to Friday | Steps, ranges, lists |
| `0 0 1 * 1` | Day 1 of the month or each Monday | OR rule of `DowOrDom` |
| `0 0 * * * *`, `0 0 L * *`, `0 0 * * 1#2` | Refused | Seconds field, `L`, `#` |
| Cases at a summer time change in `Europe/Berlin` | Recorded, then accepted or refused | Section 4.4.4 |

### 4.4.4 Time zone (U-04)

| YAML key | Environment variable | Default | Rule |
| --- | --- | --- | --- |
| `timeZone` | `PLUMBLINE_TIME_ZONE` | `UTC` | An IANA zone name. An unknown name stops the start. |

The zone applies to each cron expression of Plumbline: App Sync, the four schedulers, the `remediate` scan and the cleanups. EE does not document its zone, and its image sets no `TZ` (Renovate spec Section 7.4). The binary embeds the zone database (Go package `time/tzdata`). Thus, the result does not depend on the image. (Design decision.)

Plumbline stores each fire time in UTC. A fire record is unique for each scheduler and UTC instant (Section 4.4.6). Some zones have summer time. There, a local time can occur two times or not at all. The M0 list records the parser result for these cases. UTC has no such change. Thus, UTC is the default.

### 4.4.5 Fire, selection, order and spread (EE-030, EE-032)

Each fire is one transaction on the leader, with the epoch check of ADR-005. It inserts the fire record and a `schedule-fire` task (EE-032). The `schedule-fire` task then does these steps:

1. Select the repositories of the scheduler (Section 4.4.1). Skip each repository whose rule gives this scheduler another value (Section 4.4.7).
2. Shuffle the list (EE-030).
3. Enqueue each repository with the reason of the scheduler and `not_before = fire_at + random(0, spread)`. Use one transaction for each group of 500 repositories (initial).
4. Write `scheduler_state.last_scheduling = fire_at` (EE-031).

| YAML key | Environment variable | Default | Rule |
| --- | --- | --- | --- |
| `schedulers.spread` | `PLUMBLINE_SCHEDULER_SPREAD` | `10m` (initial) | Uniform random delay for each repository. `0` turns it off. |

The spread lowers the burst of job starts on the registries and on `depot-kv` at the full hour (r2 §7.3). No source gives the correct value (not measured). Tune it from the metric `plumbline_queue_max_wait` ([Section 10.4](10-operations.md)). A spread that is longer than the interval of the scheduler gives overlap. The enqueue upsert merges such entries, so the overlap does no damage.

A retry of a `schedule-fire` task repeats steps 1 to 4. The enqueue upsert makes the repeat safe.

The random order spreads the load on the registries. A group of repositories with the same packages can give more cache hits (r1 EE-030 note). No source gives the effect of the order on the hit ratio (not measured). Measure it with the method of [Section 6.10](06-depot.md).

### 4.4.6 Missed fires and leader change

The leader computes the next fire of each scheduler from the fire records. The rules are those of ADR-005:

- Each fire inserts `scheduler_fire(name, fire_at)` with `ON CONFLICT DO NOTHING`. Only the insert that succeeds enqueues. Thus, a fire runs at most one time, also during a leader change. [Section 3.4](03-data-model.md) gives the SQL and the full rules.
- After a leader change or a downtime, the new leader looks at the newest fire time that it did not record. It fires it one time if it is younger than one interval of that cron. One interval is the time from that fire to the next fire.
- If the cron value or the zone changed after the newest fire time, the leader skips that fire (`scheduler_state.configured_at`). Thus, a changed value gives no immediate run.
- The leader logs older missed fires and skips them. The counter `plumbline_scheduler_fires_total{result}` counts the results `fired`, `replayed` and `skipped` ([Section 10.4](10-operations.md)).

Example: the HOT cron is `0 * * * *`. The controller is down from 10:58 to 12:20. The new leader fires 12:00 one time at 12:20, because 12:00 is younger than one hour. It skips 11:00.

### 4.4.7 Values for one repository

A repository rule can give one scheduler another value for the repositories that it matches. EE has no such value (EE-025 note). (Design decision.)

```yaml
repositoryRules:
  - name: apps-hourly
    match: ["coderpunch/h3xinfra-apps"]
    schedule:
      cold: "35 * * * *"
      all: "off"
```

Rules:

- Each scheduler value of a rule is a scheduler of its own with the name `<scheduler>-<rule name>`, for example `cold-apps-hourly`. It has its own `scheduler_state` row and fire records.
- A rule with a `schedule` key must have a name that matches `^[a-z][a-z-]{0,30}$`. Then the scheduler name matches the pattern of `scheduler_state.name` (Section 3.2).
- A fire of the global value selects only the repositories whose rule does not change that scheduler. A fire of a rule value selects only the repositories of that rule.
- The status set and the reason stay those of the scheduler.
- `Status.scheduler` shows only the global values (EE-031). No API operation lists the rule values in v1 ([Section 7.4](07-api-reporting-events.md) has none). Their `scheduler_state` rows and the log lines of the leader show them.

### 4.4.8 Scheduler state (EE-031)

`GET /system/v1/status` returns `scheduler` with the fields `allJobs`, `hotJobs`, `coldJobs`, `cappedJobs` and `sync`. Each field is `CronMeta` with `cron` and `lastScheduling` (OA:L2503-L2527). The schema makes `allJobs` and `sync` mandatory.

| `CronMeta` field | Value |
| --- | --- |
| `cron` | The configured global value: a cron expression, `off` or `always` |
| `lastScheduling` | The `fire_at` of the last fire that completed, in UTC; `null` before the first fire |

Any API replica returns the full status from the database (U-20).

### 4.4.9 Values for coderpunch

Requirement R7 of Renovate spec Section 10.4 asks for one run each hour or more often. Mend Renovate Cloud ran `onboarded` repositories only one time each day, and automerge windows got no run (Renovate spec Section 10.3 rows 1 to 3). The coderpunch values are these (ADR-021):

| Scheduler | Value | Reason for the value |
| --- | --- | --- |
| HOT | `0 * * * *` | EE default |
| COLD | `5 * * * *` | Renovate spec Section 10.4 R7 |
| CAPPED | `20 0 * * 0` | EE default |
| ALL | `30 0 1 * *` | EE default |
| `spread` | `10m` | Initial |

The `automerge` event of Section 4.5.4 also starts a run after a `ci-ok` check passes. [Section 12.10](12-h3xinfra-deployment.md) holds the full coderpunch values.

Sources: ADR-002, ADR-005, ADR-021, ADR-022, ADR-026; r1 EE-024 to EE-032, EE-035, U-04 to U-07, U-20; P2 §4.3; P1 §4.2; P3 §4.2; r2 §7.3; Renovate spec Section 6.7, Renovate spec Section 7.4, Renovate spec Section 10.3, Renovate spec Section 10.4; OA:L2503-L2527; https://github.com/netresearch/go-cron (README, accessed 2026-11-28, as read by P3 §4.2).

## 4.5 Webhook intake and the event map

### 4.5.1 Intake in `plumbline-webhook` (EE-036, EE-038)

`plumbline-webhook` is the only role on the internet route. It listens on port 8080 at `POST /webhook` (EE-036). Both replicas accept deliveries. The role holds only the webhook secret. Its database role can only insert into `webhook_inbox` and read the `delivery_id` column for the conflict check (ADR-013; [Section 3.2](03-data-model.md)).

```mermaid
flowchart LR
  GH["GitHub"] -->|"POST /webhook"| WH["plumbline-webhook"]
  WH -->|"INSERT"| IN["webhook_inbox"]
  IN -->|"NOTIFY plumbline_inbox"| API["plumbline-api inbox map"]
  API -->|"enqueue"| JOB["job"]
  API -->|"insert"| TASK["task app-sync"]
  TASK --> CTL["plumbline-controller"]
  API -->|"insert"| SCAN["task remediate-scan"]
  SCAN --> APIW["plumbline-api task worker"]
```

For each request, the role does these steps:

1. Read the body up to 25 MiB. A larger body gets `413`. A request whose `Content-Length` is above 25 MiB gets `413` before the read. GitHub caps payloads at 25 MB (P2 §4.4; prototype:internal/httpserver/httpserver.go:L32). A body of more than 64 KiB takes its bytes from the body budget (below). The read has a deadline of 10 s after the header ([Section 7.1](07-api-reporting-events.md)).
2. Check `X-Hub-Signature-256`: the prefix `sha256=` and the hex HMAC-SHA256 of the raw body, with a constant-time comparison. A bad or absent signature gets `401` (prototype:internal/httpserver/httpserver.go:L34-L47).
3. Read the headers `X-GitHub-Event` and `X-GitHub-Delivery`. If a header is absent or empty, answer `400`. Do not parse the body (ADR-029).
4. Insert one row: delivery ID, platform, event and the raw body as bytes (`webhook_inbox.body`), with `ON CONFLICT (delivery_id) DO NOTHING`. The column `action` stays `NULL`. Send `NOTIFY plumbline_inbox` in the same transaction (I-06). [Section 3.3](03-data-model.md) gives the statement.
5. Answer `202` with an empty JSON object. A duplicate delivery ID also gets `202`.
6. If the insert fails, answer `503`. GitHub then shows the delivery as failed, and App Sync can ask for a redelivery (Section 4.2.6).

The role reads no field of the body. It refuses a request only for its size (`413`), its signature (`401`), a header or a body that does not arrive (`400`), or a full body budget (`503`). A body that is not JSON still gets `202` and an inbox row. The inbox worker handles it (Section 4.5.2). GitHub wants a `2XX` answer within 10 seconds (P1 §4.3). The insert is the only work of the request, so the answer is fast. (Inference.)

The body budget is the number of bytes that the bodies of more than 64 KiB have in the memory of one process at the same time. The read of a body comes before the signature check, so a client without the secret can make the role hold bodies. These rules bound the memory (design decision, ADR-040; all values are initial):

- A request first reads at most 64 KiB of its body, without the budget. Most deliveries end there. The listeners of the role have at most 144 connections together ([Section 7.1](07-api-reporting-events.md)). Thus, all first parts need at most 9 MiB.
- A longer body then takes its `Content-Length` from the budget before the read goes on. It takes 25 MiB if the length is not known. It gives the bytes back after its answer.
- The budget has two parts: 7 MiB for the bodies of up to 1 MiB, and 50 MiB for all other bodies and for those without a known length. Thus, a few slow requests with large bodies do not stop the smaller ones.
- If the bytes are not free, the request waits at most 2 s. A request that gets no bytes gets `503` with `Retry-After: 5` and no row.
- At most 16 requests wait for the part for large bodies at the same time. The next one gets its `503` at once. Only the number of connections limits the requests that wait for the part for small bodies: GitHub can send many deliveries at the same moment, for example after a change of many repositories. A request that waits holds only its first 64 KiB.
- The read of a body ends at most 10 s after the header, because GitHub gives up after 10 s. A slower request gets `400`, and the server closes its connection.
- The buffer of a body has its full size from the start, and the insert makes one more copy of the body ([Section 3.3.11](03-data-model.md)). The pool of the role has 4 connections. Thus, all bodies with their copies need about 118 MiB at most.

A client without the secret can send its body slowly. A client that declares 1 MiB and sends one byte holds a connection, but no bytes of the budget. Thus, 16 or 100 such clients do not stop a delivery. These clients can still stop deliveries (TM-03, [Section 11.5](11-security.md)):

- 7 clients that each send 64 KiB of a body of 1 MiB stop the deliveries between 64 KiB and 1 MiB, for 10 s each time.
- 2 clients that each send 64 KiB of a body of 25 MiB stop the deliveries above 1 MiB, for 10 s each time.
- 128 clients take all connections of the replica (Section 7.1). A slow client holds its connection for at most 20 s: 10 s for the header and 10 s for the body. After an answer, a client can keep its connection for 90 s without a request.

Genuine deliveries can also use up the budget, for example with more than 16 bodies above 1 MiB that wait at the same moment, or with a slow database. GitHub does not send a refused delivery again by itself. The next App Sync asks for it again (Section 4.2.6).

| Setting | Default | Rule | Source |
| --- | --- | --- | --- |
| `webhook.secretFile` | none | Necessary. At least 32 bytes. The value `renovate` stops the start. | EE-038; ADR-012 length rule |
| `PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | `false` | Works only with `PLUMBLINE_DEV_MODE=true`. Else the process stops at start. | EE-038 |

EE has the public default secret `renovate` (EE-038). Plumbline has no default secret (r1 §4). The counter `plumbline_webhook_deliveries_total{result}` counts each request of this role ([Section 10.4](10-operations.md)). A test in M1 makes sure that the database role `plumbline_webhook` can run the insert of step 4 and nothing else.

### 4.5.2 Inbox map in `plumbline-api`

The `inbox-map` workers of `plumbline-api` claim inbox rows with an advisory lock, the oldest first ([Section 3.3.11](03-data-model.md)). `LISTEN plumbline_inbox` wakes them. A poll each 5 s is the fallback (I-06). For each row, a worker does these steps:

1. Parse the body with `EventMapper.Parse`. Write the top-level field `action` into the column `action`. If the body is not JSON, or its top level is not an object, write `result = ignored` with the error `invalid-json` and stop (ADR-029).
2. Check each repository name with the prototype rule `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`, with no dot-only segment (prototype:internal/hook/hook.go:L193-L218). On GitLab, a name can have more than two segments: the rule is `^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$` (Section 4.1.7, ADR-032). A bad name gives an `ActionIgnore`.
3. Find the repository by its platform ID. Then build the `RepoView` (Section 4.5.3). Read `repo.package_files` only for a `push`: no other event needs this list, and it can be long.
4. Call `EventMapper.Map`. Run each action that it returns, in one transaction with the update of the row.
5. Write `processed_at` and `result`: `mapped` if an enqueue or a task insert ran, else `ignored`. Set `platform.last_valid_webhook_at` to the `received_at` of the row if that is newer.

A worker that stops in the middle leaves the row claimable. The next worker repeats it. The enqueue upsert and the task dedup key make a repeat safe (Section 4.7.2, 4.10.1). A map error or a database error rolls back. The row then waits for the next wake or poll. After 3 attempts (initial), it gets `result = failed` (Section 3.3). Another parse error is final, because the same body always gives the same error: the row gets `result = failed` at once, and the worker goes on with the next row. The users of GitHub choose the texts of a body, so the deliveries of all organizations must not wait for such a row (design decision, ADR-040). A normal stop of the worker is no attempt. A row that ends the process without a normal stop uses an attempt each time, because the worker counts it before it reads the body (design decision, ADR-040). The map of a row has a time limit of 30 s (initial), and each statement after it has 10 s, so a database that gives no answer does not stop the worker. The gauge `plumbline_webhook_inbox_backlog` counts the open rows (Section 10.4).

Memory (design decision, ADR-040): a body has up to 25 MiB. Each worker has only one such body in memory at a time: the map of a row and the repeat of the checks at the start (below) wait for each other. The worker parses the body in the read buffer of the database connection, without a copy. It keeps only the fields of the event, with the limits of Section 4.5.3. It stores at most 256 bytes of the field `action`, and a log line has at most 256 bytes of a text that a payload chooses.

Suspect push (ADR-034, TM-28 of [Section 11.5](11-security.md)): a suspect push is a `push` event on the default branch with the Plumbline bot as the sender. Its `after` commit is not the merge commit of a merged pull request of the bot. The worker counts it in the counter `plumbline_suspect_push_total` and logs the repository, the commit and the delivery ID ([Section 10.4](10-operations.md)). The count does not change the map result of the event. The worker decides in this way (design decision):

- The push is not suspect if `webhook_inbox` has a `pull_request` `closed` delivery of the same repository with `merged: true`, a bot pull request, and a `pull_request.merge_commit_sha` equal to `after` of the push.
- The inbox has no SQL access to body fields (ADR-029). Thus, the worker selects the rows with `event = 'pull_request'`, `action = 'closed'` and a `received_at` at most 10 minutes (initial) before or after the push. It parses the body of each row in memory and compares the fields. It reads no body above 1 MiB (initial). GitHub allows 65,536 characters in the text of a pull request, so a normal body is smaller. A larger row explains no push: the push then counts as suspect, and a warning gives the number of these rows. (Design decision, ADR-040.)
- The two deliveries can arrive in each order. Thus, the worker does the check when it maps the push. If it finds no such delivery, it does the check one more time after 60 s (initial). Only a miss of the second check counts.
- The second check is a timer in the memory of the worker. At its start, a worker repeats the check for each such push that a worker mapped in the last 5 minutes (initial). It repeats this step one time, 4 minutes and 30 seconds after its start. In a rolling update, an old replica maps pushes after the start of the new one, and its end then drops their checks. The second read finds these pushes. The two reads overlap by the longest time of a map (30 s). A start can thus count one push more than one time. The alert needs only the first count. (Design decision, ADR-040.)
- A replica that stops while no other one starts loses the checks of the pushes of its last 60 s. An example is a smaller number of replicas. (Remaining risk.)
- One read of the `pull_request` rows runs at a time, and it reads and parses the rows one at a time. The other checks wait. The checks that wait share the next read if their pushes are in the same 10 minutes. A check does not join a read that already started, because this read can miss a new row. Thus, a burst of automerges does not read the same rows again for each push. A read that gets no row for 30 s (initial) ends with an error. Thus, a connection that gives no answer does not stop all checks. (Design decision, ADR-040.)
- A worker that runs does not drop a check. At most 1000 checks (initial) are open at the same time. At this limit the map waits for the end of a check, and the log has a warning. An open check keeps only short values: it reads the automerge branches of the repository from the database when it needs them. An error of the database is no miss: the worker does the check again after 60 s. If the commit of the map gives an error, the worker starts the check too, because the commit can be done although its answer is lost. If the row then maps again, one push can count two times. (Design decision, ADR-040.)
- The worker reads the pushes of the last 5 minutes in the background, one at a time. It repeats this step after an error. It starts each repeated check after a random delay of less than 60 s (initial). Thus, the checks of a burst do not all occur at the same time (design decision).
- A repository with branch automerge gives such pushes in normal work (Section 4.5.6). The runbook of the alert covers this case ([Section 10.5](10-operations.md)).

The map runs in `plumbline-api`, not in the controller. Thus, the holder of the App key never parses a webhook payload (ADR-013). The API role reads the bot identity from the `platform` row that the controller writes.

### 4.5.3 Terms and data of the map

These terms have one meaning in this section:

| Term | Meaning |
| --- | --- |
| Bot | The bot user of the App. A sender is the bot if its user ID equals the bot user ID. Without a bot user ID, the login decides (case-insensitive). (prototype:internal/hook/hook.go:L226-L240) |
| Base branch | A branch in the base-branch set (list A below) |
| Bot branch | A branch name that starts with a branch prefix, or that is in `repo_report.automerge_branches` |
| Branch prefix | `renovate/`, the values of `webhook.branchPrefixes`, and `repo.effective_branch_prefix` of the last report (EE-040). User values add to the default; they do not replace it (prototype:internal/config/config.go:L341-L364). |
| Bot pull request | A pull request whose author is the bot, or whose head branch is a bot branch |
| Onboarding branch | The value of `onboardingBranch` in the Renovate admin configuration of the pool, else `renovate/configure` (renovate/lib/config/options/index.ts:L346-L353) |
| Configuration file | A path in the configuration-file set (list B below) |
| Package file | A path in the package-file set (list C below) |
| Checkbox change | The new body has more checked boxes (`- [x]` or `- [X]`) than `changes.body.from`, and it has a Renovate marker (mog:src/webhook/renovateCheckbox.go:L9-L59) |
| Renovate marker | A string of the marker list below (list D). The match is an exact substring match with the case as written. |
| Check suite that passes | Conclusion `success`, `neutral` or `skipped` (prototype:internal/hook/hook.go:L71-L75) |

List A, the base-branch set (EE-039):

- The default branch of the payload.
- `repo.effective_base_branches` of the last report.
- `master`, `main` and `develop`.
- The names in `webhook.baseBranches`.

List B, the configuration-file set:

- The CLI list: `renovate.json`, `renovate.jsonc`, `renovate.json5`, the same three names in `.github/` and in `.gitlab/`, `.renovaterc`, `.renovaterc.json`, `.renovaterc.jsonc`, `.renovaterc.json5` and `package.json` (renovate/lib/config/app-strings.ts:L6-L15).
- `repo.config_file_name` of the last report.
- The values of `configFileNames` in the Renovate admin configuration.

List C, the package-file set:

- `repo.package_files` of the last report. The entry `*` in this list stands for each path. The ingest stores it for a report with more package files than its limits ([Section 7.6](07-api-reporting-events.md)). (Design decision, ADR-040.)
- The paths that match the built-in patterns of the table below.
- The paths that match `webhook.pushExtraPatterns`.

The pattern rules for package files are those of the prototype (prototype:internal/hook/hook.go:L140-L150). A pattern with `/` matches the full path with Go `path.Match`, and `*` does not cross `/`. A pattern without `/` matches the base name at any depth. The loader refuses the pattern `**` at start (prototype:internal/config/config.go:L331-L339).

The built-in patterns are these (initial, ADR-028). They come from the default `managerFilePatterns` of the CLI managers (Renovate spec Section B.3), changed to the glob form of the rule above.

| Ecosystem | Built-in patterns |
| --- | --- |
| npm, Bun, Deno | `package.json`, `package-lock.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `yarn.lock`, `.yarnrc.yml`, `bun.lock`, `bun.lockb`, `deno.json`, `deno.jsonc`, `deno.lock`, `.nvmrc` |
| Go | `go.mod`, `go.sum` |
| Python | `requirements*.txt`, `*requirements.txt`, `requirements*.pip`, `pyproject.toml`, `poetry.lock`, `uv.lock`, `Pipfile`, `Pipfile.lock`, `setup.py`, `setup.cfg` |
| Rust | `Cargo.toml`, `Cargo.lock` |
| Ruby | `Gemfile`, `Gemfile.lock`, `*.gemspec` |
| PHP | `composer.json`, `composer.lock` |
| Java, Kotlin | `pom.xml`, `*.gradle`, `*.gradle.kts`, `gradle.properties`, `*.versions.toml`, `gradle-wrapper.properties`, `maven-wrapper.properties` |
| .NET | `*.csproj`, `*.fsproj`, `*.vbproj`, `*.props`, `*.targets`, `global.json`, `dotnet-tools.json` |
| Containers | `Dockerfile`, `Dockerfile.*`, `*.Dockerfile`, `Containerfile`, `docker-compose*.yml`, `docker-compose*.yaml`, `compose*.yml`, `compose*.yaml` |
| Kubernetes and Helm | `Chart.yaml`, `Chart.lock`, `values.yaml`, `requirements.yaml`, `helmfile.yaml`, `kustomization.yaml`, `kustomization.yml` |
| Terraform | `*.tf`, `*.tofu`, `.terraform-version`, `.terraform.lock.hcl`, `terragrunt.hcl` |
| CI | `.github/workflows/*.yml`, `.github/workflows/*.yaml`, `action.yml`, `action.yaml`, `.gitlab-ci.yml`, `.gitlab-ci.yaml`, `.circleci/config.yml` |
| Tool versions | `.tool-versions`, `mise.toml`, `.mise.toml`, `.pre-commit-config.yaml`, `galaxy.yml`, `.devcontainer.json`, `.devcontainer/devcontainer.json` |

Rules for the table:

- The table is a start value, not the full manager list of the CLI. The paths of the last report (first item of list C) cover each other manager that a repository uses.
- The lock file names come from the lock file column of the same reference table, and from the usual names of each tool.
- The port of `hook.go` in M0 compares the table with `packageFilePatterns` of the prototype (prototype:internal/hook/hook.go:L100-L138). An ADR records each difference and the pattern that Plumbline keeps (ADR-028).
- A miss costs one delay until the next schedule. The mode `any` of `webhook.pushTrigger` removes the list from the decision.

List D, the Renovate markers (Renovate spec Section 2.23, Renovate spec Section 3.17):

- In a pull request body: `<!-- rebase-check -->`, or `<!--renovate-debug:`.
- In an issue body: `<!-- approve-all-pending-prs -->`, `<!-- create-all-awaiting-schedule-prs -->`, `<!-- create-all-rate-limited-prs -->`, `<!-- rebase-all-open-prs -->` or `<!-- create-config-migration-pr -->`.
- In an issue body: `<!-- <name>-branch=`, where `<name>` is `approve`, `approveGroup`, `unschedule`, `unlimit`, `retry`, `approvePr`, `rebase`, `unpend`, `other` or `recreate`.

The CLI writes each marker as an HTML comment, for example ` - [ ] <!-- approve-branch=renovate/lodash-4.x -->` (Renovate spec Section 2.23). The port in M0 compares list D with the strings of the mogenius code and of the prototype tests. An ADR records each difference (ADR-028).

The ingest of [Section 7.6](07-api-reporting-events.md) writes the report columns from the last CLI report of the repository ([Section 3.2](03-data-model.md)). The CLI report holds `branches`, `packageFiles`, `defaultBranch`, `dependencyDashboardIssue`, `configFileName` and `status` (renovate/lib/instrumentation/types.ts:L53-L84). A branch entry holds `branchName`, `baseBranch`, `prNo` and `automerge` (renovate/lib/util/cache/repository/types.ts:L68-L134). The paths of `repo.package_files` come from `packageFiles[*][].packageFile` and `lockFiles` (renovate/lib/modules/manager/types.ts:L138, L170-L171).

The Go types of the map:

```go
// RepoView is the read-only data of one repository for the map.
// The report columns are those of the last report (Section 3.2).
type RepoView struct {
	Known             bool
	Enabled           bool     // repo.enabled
	OrgSuspended      bool     // org.suspended
	Status            string   // repo.status; "new" if no job finished (U-07)
	BaseBranches      []string // repo.effective_base_branches
	BranchPrefix      string   // repo.effective_branch_prefix; "" if not known
	AutomergeBranches []string // repo_report.automerge_branches
	PackageFiles      []string // repo.package_files
	ConfigFileName    string   // repo.config_file_name
	DashboardIssue    int      // repo.dashboard_issue; 0 if not known
	OnboardingBranch  string   // admin onboardingBranch; default "renovate/configure"
	RebaseLabel       string   // admin rebaseLabel; default "rebase"
}

type MapConfig struct {
	BaseBranches          []string // "master", "main", "develop" + webhook.baseBranches
	BranchPrefixes        []string // "renovate/" + webhook.branchPrefixes
	ConfigFileNames       []string
	PushTrigger           string   // "config", "package-files" (default), "any"
	PushExtraPatterns     []string
	CheckTrigger          string   // "renovate-branches" (default), "off"
	DisabledReposHandling string   // "minimal" (default), "full"
	RemediateEnabled      bool
	TenantOrgs            []string // all tenants[].orgs values (Section 4.5.7, rule no-tenant)
}

type ActionKind int

const (
	ActionEnqueue       ActionKind = iota + 1 // enqueue RepoID with Reason
	ActionSync                                // app-sync task for Installation
	ActionRemediateScan                       // remediate-scan task (Section 4.11)
	ActionIgnore                              // no work; Rule names the reason
)

type Action struct {
	Kind         ActionKind
	RepoID       int64  // platform repository ID
	Reason       string // EE JobReason
	Installation int64
	Rule         string // row of the event map, for example "push-config"
}
```

`Event` holds the fields of one delivery that `Map` reads. The prototype type `Payload` is the start (prototype:internal/hook/hook.go:L242-L289). Plumbline adds the repository ID, the pull request and issue fields, `changes.title`, `changes.body` and `label.name`. The pull request fields include the title, the link (`html_url`) and the two times that the inbox writes into `pull_request` ([Section 7.6](07-api-reporting-events.md)). A time that is absent is the zero time. `UpdatedAt` orders two deliveries of one pull request (design decision, ADR-037).

```go
// Event holds the fields of one delivery that Map reads.
type Event struct {
	Name           string // X-GitHub-Event
	Action         string
	DeliveryID     string
	InstallationID int64
	Account        string // installation.account.login, else repository.owner.login; "" if absent
	Sender         Actor
	Repo           *RepoRef         // nil for installation, installation_repositories, ping, security_advisory
	Push           *PushEvent       // push
	PullRequest    *PullRequestEvent // pull_request
	Issue          *IssueEvent      // issues
	CheckSuite     *CheckSuiteEvent // check_suite
	Status         *StatusEvent     // status
	RepoChange     *RepoChangeEvent // repository
}

type Actor struct {
	Login string
	ID    int64 // 0 if the payload has no ID
}

type RepoRef struct {
	PlatformID    int64 // repository.id
	FullName      string
	DefaultBranch string
}

type PushEvent struct {
	Ref     string // "refs/heads/<branch>" or a tag ref
	After   string // SHA of the head commit after the push (suspect push rule, Section 4.5.2)
	Deleted bool
	Commits []Commit // at most 2048 in one payload
	// FilesDropped is true if the file lists are above a limit. Commits is
	// then one commit without file lists.
	FilesDropped bool
}

type Commit struct {
	Added, Modified, Removed []string
	HasFileLists             bool // the payload has added, modified or removed
}

type PullRequestEvent struct {
	Number       int
	Author       Actor  // pull_request.user
	HeadRef      string // pull_request.head.ref
	State        string // "open" or "closed"
	Merged       bool
	MergeCommit  string // pull_request.merge_commit_sha; "" if not merged
	Body         string
	BodyFrom     *string   // changes.body.from; nil if the body did not change
	TitleChanged bool      // changes.title is present
	Label        string    // label.name of a labeled action
	Title        string    // pull_request.title
	URL          string    // pull_request.html_url
	CreatedAt    time.Time // pull_request.created_at; zero if absent
	UpdatedAt    time.Time // pull_request.updated_at; zero if absent; orders two deliveries
}

type IssueEvent struct {
	Number   int
	Author   Actor
	Body     string
	BodyFrom *string // changes.body.from
}

type CheckSuiteEvent struct{ HeadBranch, Conclusion string }

type StatusEvent struct {
	State    string
	Branches []string // branches[].name, at most 10
}

type RepoChangeEvent struct{ DefaultBranchChanged bool }
```

Limits of a payload (initial; design decision, ADR-040): a payload has up to 25 MiB (Section 4.5.1), and the users of GitHub choose its texts and the number of its files. `Parse` reads only the members that `Event` needs, also inside an object, and it looks at the size of a value before it copies the value. Another member has no limit and gives no error, for example the message of the commit of a `check_suite`. If an object has the same member more than one time, the last one counts:

| Values | Limit | Above the limit |
| --- | --- | --- |
| The file names of a push, all commits together | 100,000 names and 4 MiB of JSON text | The push counts as a push without file lists, so it starts a run (row 19 of Section 4.5.4). A warning names the delivery. |
| The commits of a push | 2048, the limit of GitHub | The same |
| The branches of a `status` | 100 names, and 2 MiB of JSON text for these names. GitHub sends at most 10 names. | A parse error (Section 4.5.2) |
| All other values that `Event` needs, together | 2 MiB of JSON text. The largest genuine ones are the two bodies of an edited pull request: 65,536 characters each, with at most 12 bytes of JSON for one character. | A parse error |

A file list with a wrong type also counts as absent. An error of `Parse` names the member, never its value. `Map` compares the names of a push with the exact names of list C through a set. Thus, its time does not grow with the number of the package files of a repository.

### 4.5.4 GitHub event map (U-03)

No EE source documents the map from event to reason (U-03). This table is the Plumbline map. It ports the prototype map (prototype:internal/hook/hook.go:L304-L461) with the refinements of ADR-021. The "Prototype" column gives the prototype result. The last column says if Plumbline keeps or changes it.

The rules of Section 4.5.7 apply before this table. They cover unknown, not enabled and suspended repositories, and repositories with the status `disabled`. For one event, the map checks the rows in their order. The first row that matches decides.

| # | Event and action | Condition | Prototype | Plumbline result | Keep or change |
| --- | --- | --- | --- | --- | --- |
| 1 | `ping` | None | No job | No job. The delivery counts for webhook health (Section 4.5.8). | Keep |
| 2 | `installation` `created` | None | One run over the installation | `app-sync` for the installation. Each enabled repository gets `installed` (50). | Change: one job for each repository |
| 3 | `installation` `deleted` | None | No job | `app-sync`: removal of Section 4.3.5 | Change: new |
| 4 | `installation` `suspend` | None | No job | `app-sync`: suspend of Section 4.3.4 | Change: new |
| 5 | `installation` `unsuspend` | None | One run over the installation | `app-sync`: each enabled repository gets `unsuspend` (50) | Change: one job for each repository |
| 6 | `installation` `new_permissions_accepted` | None | One run over the installation | `app-sync` only. No job. | Change: the schedulers do the next run |
| 7 | `installation_repositories` `added` | None | One job for each added repository | `app-sync`: each new enabled repository gets `repositories-added` (60) | Same result, new path |
| 8 | `installation_repositories` `removed` | None | No job | `app-sync`: removal of Section 4.3.5 | Change: new |
| 9 | `repository` `created` | None | One job | `app-sync`: `repositories-added` (60) | Keep the result |
| 10 | `repository` `renamed`, `transferred` | None | One job | `app-sync`: record update and `repositories-added` (60) | Keep the result |
| 11 | `repository` `unarchived` | None | One job | `app-sync`: `enabled = true` and `repositories-added` (60) | Keep the result |
| 12 | `repository` `archived` | None | No job | `app-sync`: archive effect of Section 4.3.5 | Change: new |
| 13 | `repository` `deleted` | None | No job | `app-sync`: removal of Section 4.3.5 | Change: new |
| 14 | `repository` `edited` | `changes.default_branch` is present | One job | `app-sync` and `main-commit` (40) | Keep; reason assigned |
| 15 | `repository` other actions | None | No job | No job | Keep |
| 16 | `push` | Tag ref, or `deleted: true` | No job | No job | Keep |
| 17 | `push` | Base branch; a changed path is a configuration file | One job | `renovate-config-commit` (40) | Keep; reason assigned |
| 18 | `push` | Base branch; a changed path is a package file; `pushTrigger` is not `config` | One job | `main-commit` (40) | Keep, with the report files |
| 19 | `push` | Base branch; 2048 commits or more, a commit without file lists, or file lists above a limit of Section 4.5.3 | One job (fail open) | `main-commit` (40) | Keep |
| 20 | `push` | Base branch; other paths | No job; one job in mode `any` | No job; `main-commit` (40) in mode `any` | Keep |
| 21 | `push` | Onboarding branch; sender is not the bot; bot identity known | One job | `onboarding-update` (100) | Change: reason |
| 22 | `push` | Bot branch; sender is not the bot; bot identity known | One job | `pr-update` (90) | Keep |
| 23 | `push` | Other branches; or a bot push to a branch that is not a base branch; or bot identity not known | No job | No job | Keep |
| 24 | `pull_request` `closed` | Bot pull request; merged; sender is not the bot | One job | `manual-pr-merge` (70) | Keep; bot pull request check added |
| 25 | `pull_request` `closed` | Merged; sender is the bot | One job | `automerge` (30) | Keep |
| 26 | `pull_request` `closed` | Bot pull request; not merged; sender is not the bot | One job | `manual-pr-close` (20) | Keep |
| 27 | `pull_request` `closed` | Not merged; sender is the bot | No job | No job | Keep |
| 28 | `pull_request` `edited` | Onboarding pull request (the head is the onboarding branch); sender is not the bot | One job | `onboarding-update` (100) | Change: reason |
| 29 | `pull_request` `edited` | Open bot pull request; checkbox change; sender is not the bot | One job | `rebase-request` (120) | Change: reason |
| 30 | `pull_request` `edited` | Closed bot pull request; `changes.title` is present; sender is not the bot | One job | `closed-pr-rename` (80) | Change: reason |
| 31 | `pull_request` `edited` | Open bot pull request; other change; sender is not the bot | One job | `pr-update` (90) | Keep |
| 32 | `pull_request` `synchronize`, `reopened`, `ready_for_review` | Bot pull request; sender is not the bot | One job | `pr-update` (90) | Keep; P3 §4.3 refinement |
| 33 | `pull_request` `labeled` | Bot pull request; label equals the rebase label; sender is not the bot | No job | `rebase-request` (120) | Change: new (P1 §4.3) |
| 34 | `pull_request` any action | Not a bot pull request | One job for the actions of rows 24 to 32 | No job | Change: only bot pull requests |
| 35 | `pull_request` other actions | None | No job | No job | Keep |
| 36 | `issues` `edited` | Issue number is `dependencyDashboardIssue`, or the bot is the author and the body has a Renovate marker; checkbox change; sender is not the bot | One job for each edit of any issue | `dependency-dashboard` (110) | Change: only the dashboard and a checkbox change |
| 37 | `issues` other | Other issues, other actions, or sender is the bot | One job for an `edited` action on any other issue; else no job | No job | Change |
| 38 | `check_suite` `completed` | The suite passes; the head branch is in `repo_report.automerge_branches`; `checkTrigger` is `renovate-branches` | One job for each suite that passes on a prefix branch | `automerge` (30) | Change: report filter (ADR-021) |
| 39 | `check_suite` other | Other actions or conclusions | No job | No job | Keep |
| 40 | `check_run` | Any | No job | No job | Keep |
| 41 | `status` | State `success`; one of `branches[].name` is in `repo_report.automerge_branches`; `checkTrigger` is `renovate-branches` | One job for a prefix branch | `automerge` (30) | Change: report filter (ADR-021) |
| 42 | `status` | Other states | No job | No job | Keep |
| 43 | `security_advisory` | The `remediate` scheduler is on | No job | `remediate-scan` task (Section 4.11) | Change: new |
| 44 | `issue_comment` and all other events | None | No job | No job | Keep |

Notes on the table:

- `repo_report.automerge_branches` holds the branches of the last report with `automerge: true` (ADR-021). Thus, rows 38 and 41 need a report.

- The App needs the events Security Advisory, Check run, Check suite, Issues, Pull request, Push, Repository and Status (EE-004; [Section 12.8](12-h3xinfra-deployment.md)). The `installation` and `installation_repositories` events reach each GitHub App without a subscription. GitHub documents for both: "All GitHub Apps receive this event by default. You cannot manually subscribe to this event." (GitHub webhook events page, accessed 2026-11-28.)
- Rows 2 to 15 use App Sync, not the payload, for the state (Section 4.2.1).
- Row 9: the prototype states that an installation with "All repositories" sends no `installation_repositories` event for a new repository (prototype:internal/hook/hook.go:L59-L66). Verify this in M0.
- Row 19: the push payload holds at most 2048 commits (P2 §4.4; prototype:internal/hook/hook.go:L170-L191). A payload without a complete file list gives `main-commit`, a safe over-trigger, with no compare call (ADR-021). File lists above a limit of Section 4.5.3 do the same (ADR-040). M0 checks if each commit lists its files ([Section 13.2](13-testing-milestones.md)).
- Row 25 follows the prototype. After a merge by the bot, a run rebases the other bot pull requests (prototype:internal/hook/hook.go:L308-L314).
- Rows 38 and 41 serve the owner's configurations. They use `platformAutomerge: false`, and four repositories require the `ci-ok` check (Renovate spec Section 10.2). A run after a suite that passes can merge inside the window. The CLI checks `automergeSchedule` itself (P1 §4.3, inference).
- Row 41: a `status` payload lists up to 10 branches that contain the commit (prototype:internal/hook/hook.go:L398-L402). The rule can miss a branch after the tenth. The scheduler covers it.
- Rows 29 and 33: the CLI option `rebaseLabel` has the default `rebase` (renovate/lib/config/options/index.ts:L2471-L2476). A repository value of `rebaseLabel` is not in the report. Then row 33 does not match, and the scheduler covers the request.

| Setting | Environment variable | Default | Source |
| --- | --- | --- | --- |
| `webhook.baseBranches` | `PLUMBLINE_WEBHOOK_BASE_BRANCHES` | empty (adds to `master`, `main`, `develop`) | EE-039 |
| `webhook.branchPrefixes` | `PLUMBLINE_WEBHOOK_BRANCH_PREFIXES` | empty (adds to `renovate/`) | EE-040 |
| `webhook.pushTrigger` | `PLUMBLINE_WEBHOOK_PUSH_TRIGGER` | `package-files` | prototype:internal/config/config.go:L312-L327 |
| `webhook.pushExtraPatterns` | `PLUMBLINE_WEBHOOK_PUSH_EXTRA_PATTERNS` | empty | prototype:internal/config/config.go:L331-L339 |
| `webhook.checkTrigger` | `PLUMBLINE_WEBHOOK_CHECK_TRIGGER` | `renovate-branches` | prototype:internal/config/config.go:L368-L382 |
| `webhook.disabledReposHandling` | `PLUMBLINE_WEBHOOK_DISABLED_REPOS_HANDLING` | `minimal` | EE-041 |
| `webhook.debounce` | `PLUMBLINE_WEBHOOK_DEBOUNCE` | `10s` (initial) | ADR-004 |

Section 4.5.10 gives the GitLab and Bitbucket DC maps (M7, U-03, ADR-032). They use the same reasons and the same rules of Sections 4.5.5 to 4.5.7.

### 4.5.5 Debounce

Each job from the webhook map gets `not_before = now + webhook.debounce`. The default is 10 s (initial, ADR-004). During that time, other events of the same repository merge into the same entry. The higher priority wins, and the earlier `not_before` wins (Section 4.7.2). Thus, a burst gives one run. A burst during a run gives one run and one follow-up (J §3.3).

A webhook job that merges with a scheduled entry moves `not_before` earlier and raises the priority. Thus, a webhook never waits for the spread of a scheduler.

### 4.5.6 Bot loop guard

A run of the bot makes pushes, pull request edits and issue edits. These events must not start new runs without end. The guard keeps the prototype rules (prototype:internal/hook/hook.go:L304-L318, L369-L380):

| Event from the bot | Rule | Why |
| --- | --- | --- |
| `pull_request` other than a merged `closed` | Ignore | The bot edits its own pull requests in each run. |
| `pull_request` `closed` and merged | Map (row 25) | The merge changes the base branch. The other bot pull requests need a rebase. |
| `issues` | Ignore | The bot updates the Dependency Dashboard in each run. |
| `push` to a branch that is not a base branch | Ignore | The bot pushes its own branches in each run. |
| `push` to a bot branch, without a known bot identity | Ignore (fail closed) | A miss costs one delay until the next schedule. A loop costs one run for each push. |
| `push` to a base branch | Map (rows 17 to 20) | Branch automerge pushes to the base branch. The next run must see it. |
| `check_suite`, `status` | Map (rows 38, 41) | A check that passes on a bot branch is the automerge signal. |

The loop has a bound. A run that changes nothing pushes nothing, so no new check starts (prototype:internal/hook/hook.go:L316-L318). The report filter of rows 38 and 41 makes the bound smaller.

### 4.5.7 Disabled, unknown and suspended repositories (EE-041, EE-042, U-42)

The map applies these rules before the table of Section 4.5.4. The first rule that matches decides.

| Case | Rule | Source |
| --- | --- | --- |
| The event names an account (`Event.Account`), and no `tenants[].orgs` list has it | Ignore. The row gets the result `ignored` and the rule `no-tenant`. | ADR-026; Section 4.2.2 |
| Event without a repository (`installation`, `installation_repositories`, `security_advisory`, `ping`) | Go to the table | — |
| Repository not in the database; installation known | `app-sync` for the installation. No job. | Design decision |
| Repository and installation not in the database | Ignore | U-42 |
| Organization suspended or removed | Ignore, except rows 2 to 15 | U-11 |
| Repository not enabled (filter, rule, archived) | Ignore, except rows 2 to 15 | U-42 |
| Status `disabled` and `disabledReposHandling: minimal` | Only rows 2 to 15 and row 17 map. A base-branch push without a complete file list also maps (fail open). | EE-041 |
| Status `disabled` and `disabledReposHandling: full` | Go to the table | EE-041 |

A repository "has Renovate" when it is in the database and enabled (U-42). Scheduled and API jobs still run for a `disabled` repository (EE-041). Bitbucket DC payloads have no file list. Thus, with `minimal`, a Bitbucket push to a `disabled` repository maps through the fail-open rule (Renovate spec Section 6.8).

### 4.5.8 Webhook health (EE-043)

`GET /system/v1/status` returns `webhooks.lastValidWebhookReceived` (OA:L2744-L2748). Its value is `platform.last_valid_webhook_at` in UTC, or `null`. The inbox worker sets it (Section 4.5.2). An inbox row exists only for a delivery with a correct signature. Thus, the value is the time of a valid delivery.

The API role also exports `plumbline_webhook_last_valid_timestamp_seconds`. The alert `PlumblineNoValidWebhook` fires when no valid delivery arrived for 24 h (initial). The owner sets the final time ([Section 10.5](10-operations.md)).

### 4.5.9 Port of `prototype:internal/hook`

OD-1 tells Plumbline to port the webhook map of the prototype. This table gives each part of the package and the result:

| Prototype part | Lines | Plumbline |
| --- | --- | --- |
| Push modes `config`, `package-files`, `any` | L14-L28 | Keep as `webhook.pushTrigger`; default `package-files` |
| Check modes `renovate-branches`, `off` | L30-L38 | Keep as `webhook.checkTrigger` |
| `Config` with `BranchPrefixes` | L40-L49 | Keep in `MapConfig`, with the base branches and the rule for `disabled` repositories |
| Value `none` for the branch prefixes | config.go:L341-L364 | Remove. EE has only an additive list (EE-040). `checkTrigger: off` turns off the check rows. |
| `prActions`, `installationActions`, `repositoryActions` | L51-L69 | Keep as rows of Section 4.5.4, with the changes that the table gives |
| `passingConclusions` | L71-L75 | Keep |
| `renovateConfigFiles` | L77-L89 | Change: use the CLI list, which also has `.jsonc` and `package.json` |
| `packageFilePatterns` and the match rules | L91-L159 | Keep, with the paths of the last report |
| `maxPushCommits` and the fail-open rule | L170-L191 | Keep |
| `repoNameRe`, `ValidRepoName` | L193-L218 | Keep |
| `RepoKey` (lowercase name as queue key) | L198-L204 | Change: the queue key is the platform repository ID |
| `Bot` match by ID, then login | L226-L240 | Keep |
| `Payload`, `Parse` | L242-L289 | Keep as `Event` and `Parse`, with more fields (Section 4.5.3) |
| `MapToJobs` as a pure function | L304-L461 | Keep as `EventMapper.Map`; results are EE reasons |
| Reason strings such as `pull_request:closed` | L349 and others | Change: EE `JobReason` values (Section 4.6) |
| One priority `PriorityInteractive` for all webhook jobs | L305-L306 | Change: the priority of the reason (Section 4.6) |
| Installation jobs (one run over all repositories) | L426-L436 | Change: `app-sync` and one job for each repository |
| Tests | hook_test.go | Port all cases. Change the expected reasons. Add cases for the new rows. |

The prototype answers `500` when an enqueue fails (prototype:internal/httpserver/httpserver.go:L180-L189). Plumbline answers `503` only when the inbox insert fails or the request gets no part of the body budget (Section 4.5.1). The map runs later (Section 4.5.1).

### 4.5.10 GitLab and Bitbucket Data Center event maps (M7, U-03)

No EE source documents these maps (U-03). The EE sources give only the events that add a job (Renovate spec Section 6.8). The maps below are design decisions (ADR-032). They have the form of the GitHub map: the rules of Section 4.5.7 apply first, then the first row that matches decides. The terms are those of Section 4.5.3. The debounce and the bot loop guard are those of Sections 4.5.5 and 4.5.6.

Intake on these platforms (`WebhookVerifier`, Section 4.5.1):

| Item | GitLab | Bitbucket Data Center |
| --- | --- | --- |
| Signature check | `X-Gitlab-Token` equals the webhook secret | HMAC-SHA256 in `X-Hub-Signature` |
| `Delivery.Event` | `X-Gitlab-Event`, for example `Push Hook` | `X-Event-Key`, for example `repo:refs_changed` |
| `Delivery.ID` | `X-Gitlab-Event-UUID` | `X-Request-Id` |
| A header is absent | `400` | `400` |

Fields that the GitLab map reads:

| Term | GitLab field |
| --- | --- |
| Repository ID, full name, default branch | `project.id`, `project.path_with_namespace`, `project.default_branch` |
| Sender | Push: `user_id`, `user_username`. Other hooks: `user.id`, `user.username`. |
| Push | `ref`, `after` (40 zeros for a deleted branch), `commits[].added`, `commits[].modified`, `commits[].removed`, `total_commits_count` |
| Merge request | `object_attributes.iid`, `action`, `state`, `source_branch`, `author_id`, `description`; `changes.title`, `changes.description.previous`, `changes.labels.current` |
| Issue | `object_attributes.iid`, `action`, `author_id`, `description`; `changes.description.previous` |

GitLab map:

| # | Hook and action | Condition | Plumbline result |
| --- | --- | --- | --- |
| G1 | `Push Hook` | `after` is 40 zeros (branch deleted) | No job |
| G2 | `Push Hook` | Base branch; a changed path is a configuration file | `renovate-config-commit` (40) |
| G3 | `Push Hook` | Base branch; a changed path is a package file; `pushTrigger` is not `config` | `main-commit` (40) |
| G4 | `Push Hook` | Base branch; `total_commits_count` is larger than the number of `commits` entries, or a commit has no file lists | `main-commit` (40), fail open |
| G5 | `Push Hook` | Base branch; other paths | No job; `main-commit` (40) in mode `any` |
| G6 | `Push Hook` | Onboarding branch; sender is not the bot | `onboarding-update` (100) |
| G7 | `Push Hook` | Bot branch; sender is not the bot | `pr-update` (90) |
| G8 | `Push Hook` | Other branches; or a bot push to a branch that is not a base branch | No job |
| G9 | `Merge Request Hook` `merge` | Bot merge request; sender is not the bot | `manual-pr-merge` (70) |
| G10 | `Merge Request Hook` `merge` | Sender is the bot | `automerge` (30) |
| G11 | `Merge Request Hook` `close` | Bot merge request; sender is not the bot | `manual-pr-close` (20) |
| G12 | `Merge Request Hook` `update` | Onboarding merge request; sender is not the bot | `onboarding-update` (100) |
| G13 | `Merge Request Hook` `update` | Open bot merge request; checkbox change in `description`; sender is not the bot | `rebase-request` (120) |
| G14 | `Merge Request Hook` `update` | Open bot merge request; `changes.labels.current` has the rebase label and the previous list does not; sender is not the bot | `rebase-request` (120) |
| G15 | `Merge Request Hook` `update` | Closed bot merge request (`state` is `closed`); `changes.title` is present; sender is not the bot | `closed-pr-rename` (80) |
| G16 | `Merge Request Hook` `update`, `reopen` | Open bot merge request; other change; sender is not the bot | `pr-update` (90) |
| G17 | `Merge Request Hook` any action | Not a bot merge request, or sender is the bot (except G10) | No job |
| G18 | `Issue Hook` `update` | The issue is the Dependency Dashboard issue, or the bot is the author and the body has a Renovate marker; checkbox change; sender is not the bot | `dependency-dashboard` (110) |
| G19 | `Issue Hook` other | Other issues, other actions, or sender is the bot | No job |
| G20 | All other hooks | None | No job |

Notes on the GitLab map:

- A GitLab push payload holds at most 20 commits. `total_commits_count` gives the real number. Thus, row G4 is the fail-open rule of row 19 of the GitHub map.
- The EE trigger list has no pipeline hook (Section 4.1.4). Thus, no GitLab event gives `automerge` after a pipeline that passes. The schedulers cover this case.
- A project or group webhook sends no event for a new or a removed project. App Sync finds these changes (Section 4.2.9).
- With `platform.jobCredential: project-token`, a job acts as the user of its project access token. "Sender is the bot" is then also true for a sender whose username starts with `project_<project ID>_bot` (Section 4.1.7). Without this rule, the pushes of a job start new jobs without end.
- The EE trigger list has no tag push hook. A `Tag Push Hook` matches row G20.

Fields that the Bitbucket Data Center map reads:

| Term | Bitbucket Data Center field |
| --- | --- |
| Repository ID, full name | `repository.id`; `repository.project.key` and `repository.slug`. For `pr:modified`: `pullRequest.toRef.repository`. |
| Sender | `actor.id`, `actor.name` |
| Push | `changes[]`, each with `ref.displayId`, `ref.type` (`BRANCH` or `TAG`) and `type` (`ADD`, `UPDATE` or `DELETE`) |
| Pull request | `pullRequest.id`, `state` (`OPEN`, `MERGED` or `DECLINED`), `fromRef.displayId`, `author.user`, `title`, `description`; `previousTitle`, `previousDescription` |

Bitbucket Data Center map:

| # | Event key | Condition | Plumbline result |
| --- | --- | --- | --- |
| B1 | `repo:refs_changed` | A change with `ref.type` `TAG`, or with `type` `DELETE` | No job for this change |
| B2 | `repo:refs_changed` | A change of a base branch | `main-commit` (40). The payload has no file list (Section 4.1.5). |
| B3 | `repo:refs_changed` | A change of the onboarding branch; sender is not the bot | `onboarding-update` (100) |
| B4 | `repo:refs_changed` | A change of a bot branch; sender is not the bot | `pr-update` (90) |
| B5 | `repo:refs_changed` | Other branches; or a bot push to a branch that is not a base branch | No job |
| B6 | `pr:modified` | Onboarding pull request; sender is not the bot | `onboarding-update` (100) |
| B7 | `pr:modified` | Open bot pull request; checkbox change between `previousDescription` and `description`; sender is not the bot | `rebase-request` (120) |
| B8 | `pr:modified` | Bot pull request with the state `MERGED` or `DECLINED`; `title` is not equal to `previousTitle`; sender is not the bot | `closed-pr-rename` (80) |
| B9 | `pr:modified` | Open bot pull request; other change; sender is not the bot | `pr-update` (90) |
| B10 | `pr:modified` | Not a bot pull request, or sender is the bot | No job |
| B11 | `repo:modified` | None | `app-sync`: record update. A new name gives `repositories-added` (60), as row 10 of the GitHub map. |
| B12 | `project:modified` | None | `app-sync` only. No job. |
| B13 | All other keys, for example `diagnostics:ping` | None | No job. The delivery counts for webhook health (Section 4.5.8). |

Notes on the Bitbucket Data Center map:

- One `repo:refs_changed` payload can hold more than one change. The map applies rows B1 to B5 to each change. The result with the highest priority wins.
- Row B2 applies in each mode of `webhook.pushTrigger`, because the payload has no file list. With `disabledReposHandling: minimal`, it is the fail-open case of Section 4.5.7.
- The EE event list has no key for a merge or a decline of a pull request (Section 4.1.5). A merge shows as a push to the base branch (row B2). Thus, no Bitbucket event gives `manual-pr-merge`, `manual-pr-close` or `automerge`. The schedulers cover a decline.
- Bitbucket Data Center has no issues and no pull request labels. Thus, no event gives `dependency-dashboard`, and the rebase label rule does not apply.
- `app-sync` on these platforms is the full sync with the dedup key `app-sync:0` (Section 4.2.9).
- With `platform.jobCredential: project-token`, a job acts with its repository access token. "Sender is the bot" is then also true for an actor whose name starts with `plumbline-job-` (Section 4.1.7).

(Inference: the header names and the payload fields of both maps come from the public webhook documentation of the two platforms. No file of this repository gives them. The adapter suite of M7 checks them against real payloads, [Section 13.2](13-testing-milestones.md).)

Sources: ADR-004, ADR-012, ADR-013, ADR-021, ADR-026, ADR-028, ADR-029, ADR-032, ADR-034, ADR-037, ADR-040; OD-1; r1 EE-004, EE-036 to EE-043, U-03, U-42, §4; P2 §4.4; P1 §4.3; P3 §4.3; J §3.3; Renovate spec Section 2.23, Renovate spec Section 3.17, Renovate spec Section 6.5, Renovate spec Section 6.8, Renovate spec Section B.3; OA:L2744-L2748; prototype:internal/hook/hook.go, prototype:internal/hook/hook_test.go, prototype:internal/httpserver/httpserver.go:L32-L47, L155-L190, prototype:internal/config/config.go:L312-L382; mog:src/webhook/renovateCheckbox.go:L9-L59; renovate/lib/config/app-strings.ts:L6-L15; renovate/lib/config/options/index.ts:L346-L353, L2471-L2476; renovate/lib/instrumentation/types.ts:L53-L84; renovate/lib/util/cache/repository/types.ts:L68-L134; renovate/lib/modules/manager/types.ts:L138, L170-L171; https://docs.github.com/en/webhooks/webhook-events-and-payloads (25 MB cap, default `installation` events, 2048 commits for `push`, 10 branches for `status`) and https://docs.github.com/en/webhooks/using-webhooks/best-practices-for-using-webhooks (2XX within 10 seconds), accessed 2026-11-28.

## 4.6 Job reasons and priorities

Each job has one reason of the EE `JobReason` enum with 23 values (EE-033; OA:L2528-L2553). A higher number runs first (EE-034). The numbers of the EE excerpt win where the EE text and the excerpt disagree (U-01). The other numbers fill U-02 (ADR-021).

| Priority | Reason | Source of the number | Producers in Plumbline | Metric queue type (EE-035) |
| --- | --- | --- | --- | --- |
| 130 | `api-request` | EE excerpt | `POST /system/v1/jobs/add`, `POST /api/v1/repos/{orgRepo}/-/jobs/run` ([Section 7.3](07-api-reporting-events.md)) | `requested` |
| 130 | `web-ui` | U-02, as `api-request` | UI action "Run job" ([Section 8.6](08-auth-rbac-ui.md)) | `requested` |
| 120 | `rebase-request` | EE excerpt | Rows 29 and 33 | `requested` |
| 110 | `dependency-dashboard` | EE excerpt | Row 36 | `requested` |
| 100 | `onboarding-update` | EE excerpt | Rows 21 and 28 | `requested` |
| 90 | `pr-update` | EE excerpt | Rows 22, 31 and 32 | `requested` |
| 85 | `remediate` | U-02: above every reason that no user starts, below user actions (EE-219) | Section 4.11 | `requested` |
| 80 | `closed-pr-rename` | EE excerpt | Row 30 | `requested` |
| 70 | `manual-pr-merge` | EE excerpt | Row 24 | `requested` |
| 60 | `repositories-added` | EE excerpt | Rows 7, 9, 10, 11 through App Sync | `requested` |
| 60 | `repositories-added-sync` | U-02, as `repositories-added` | App Sync (Section 4.2.4) | `requested` |
| 50 | `installed` | EE excerpt | Row 2 and App Sync | `requested` |
| 50 | `unsuspend` | U-02, as `installed` | Row 5 and App Sync | `requested` |
| 40 | `main-commit` | EE excerpt | Rows 14, 18, 19, 20 | `requested` |
| 40 | `renovate-config-commit` | EE excerpt | Row 17 | `requested` |
| 30 | `automerge` | EE excerpt | Rows 25, 38 and 41 | `requested` |
| 25 | `package-api-request` | U-02: one trigger can enqueue many repositories, so it must stay below webhook jobs | Package job trigger ([Section 7.7](07-api-reporting-events.md)) | `requested` |
| 20 | `manual-pr-close` | EE excerpt | Row 26 | `requested` |
| 10 | `hourly` | EE excerpt | None (Section 4.4.1) | `schedule-hot` |
| 10 | `schedule-hot` | U-02, as `hourly` | HOT | `schedule-hot` |
| 10 | `schedule-cold` | U-02, as `hourly` | COLD | `schedule-cold` |
| 10 | `schedule-capped` | U-02, as `hourly` | CAPPED | `schedule-capped` |
| 10 | `schedule-all` | U-02, as `hourly` | ALL; `enqueueOnStartup: enabled` | `schedule-all` |

The EE text says that `onboarding-update` is the highest. The excerpt gives three higher numbers (Renovate spec Section 6.7). Plumbline uses the excerpt (U-01). The metric queue type `requested` holds the jobs from webhooks and API calls (EE-035, inference of r1). Plumbline also puts the other jobs that no scheduler makes into `requested`. (Design decision.)

The effective priority of an entry has three parts:

```text
effective = base(reason)                       -- table above, or limits.jobPriorities
          + priorityOffset of the repository rule (Section 4.3.2)
          + 5 if the reason is schedule-* and repo.vulnerable_at has a
              value and the remediate scheduler is on for the tenant of
              the organization of the repository (Section 4.11.2)
effective = max(effective, 0)
```

Each enqueue path computes the boost with the value of `repo.vulnerable_at`, also the start-up run of the scheduler ALL after App Sync. (Design decision, ADR-039.)

| Setting | Environment variable | Form | Rule |
| --- | --- | --- | --- |
| `limits.jobPriorities` | `PLUMBLINE_JOB_PRIORITY_OVERRIDES` | Map from reason to integer, for example `{"automerge": 95}` | An unknown reason stops the start. |

Sources: ADR-021; ADR-039; r1 EE-033 to EE-035, EE-219, U-01, U-02; P2 §4.5; P1 §4.4; P3 §4.5; Renovate spec Section 6.7, Renovate spec Section 7.4; OA:L2528-L2553.

## 4.7 Job queue semantics

### 4.7.1 Entries and states

The `job` table holds the active entries. The `job_history` table holds the finished entries (ADR-004). Two partial unique indexes allow one `pending` entry and one active entry for each repository. [Section 3.3](03-data-model.md) gives the indexes and the statements.

```mermaid
flowchart LR
  N["enqueue"] --> P["pending"]
  P -->|"claim"| C["claimed"]
  C -->|"Pod created"| S["starting"]
  S -->|"container runs"| R["running"]
  R -->|"container ends"| F["finishing"]
  F -->|"finalize"| H["job_history"]
  P -->|"cancel, purge, suspend, remove"| H
  S -->|"Pod ended"| F
  C -->|"retry after a mint or create failure"| P
  C -->|"release: quota or API server"| P
  C -->|"cancel, or no retry left"| H
  F -->|"retry"| P
```

| State | Meaning | Writer |
| --- | --- | --- |
| `pending` | The entry waits for a claim. | api, controller (enqueue) |
| `claimed` | The dispatcher took the entry. The controller mints the token and writes the Secret. | controller |
| `starting` | The Pod exists. The container did not start yet. | controller |
| `running` | The container runs. | controller |
| `finishing` | The container ended. The controller collects the result. | controller |

EE shows `pending` as `pending`, and the four active states as `running` (`ActiveJobStatus`, OA:L2464-L2468). [Section 5.1](05-execution.md) specifies the transitions after the claim. A release puts a `claimed` entry back to `pending` and takes one from its `attempts` (Section 5.1.5, ADR-026). A retry puts the same entry, with the same job ID, back to `pending`, and the next claim adds a new attempt row. This is possible only if no other `pending` entry of the repository exists. Else the controller finalizes the entry with `retried_into` and merges it into the follow-up entry with the enqueue rules. [Section 3.3](03-data-model.md) (Section 3.3.8) gives the SQL. (Design decision.)

### 4.7.2 Enqueue (EE-044, EE-045, EE-047)

Enqueue is one upsert on the `pending` entry of the repository (EE-044; ADR-004). These rules apply when a `pending` entry exists:

| Field | Rule |
| --- | --- |
| `priority` | The higher effective priority wins. |
| `reason` | The reason of the higher priority wins. At the same priority, the current reason stays. |
| `not_before` | The earlier value wins. |
| `checked_branches` | Union of both lists, without duplicates (EE-047). |
| `added_at` | The current value stays. The age for fairness is that of the oldest request. |
| `id` | The current value stays. The answer gives this ID. |

| Producer | `not_before` |
| --- | --- |
| Webhook map | `now + webhook.debounce` (Section 4.5.5) |
| API and UI (`api-request`, `web-ui`) | `now` |
| Scheduler fire | `fire_at + random(0, schedulers.spread)` (Section 4.4.5) |
| App Sync (`installed`, `repositories-added`, `repositories-added-sync`, `unsuspend`) | `now + random(0, schedulers.spread)` |
| `always` | `max(now, started_at + schedulers.alwaysMinInterval)` (Section 4.4.2) |
| `remediate` | `now + random(0, spread)`, with the `spread` of the tenant of the repository, else `schedulers.remediate.spread` (Section 4.11.2) |
| `package-api-request` | `now` |

The result follows EE (EE-045; OA:L165-L197):

| Case | `change` | HTTP | `status` | `message` |
| --- | --- | --- | --- | --- |
| New `pending` entry | `inserted` | `201` | `pending` | `Job added to queue and is pending.` |
| A field of the `pending` entry changed | `updated` | `200` | `pending` | `Existing job updated and is pending.` |
| No field changed | `unchanged` | `200` | `pending` | `Job already pending.` |

An enqueue needs a repository with `state = installed` and `enabled = true` in an organization that is not suspended. Else the API answers `404` with the EE message `installation does not include the given repository` (OA:L216-L224; [Section 7.3](07-api-reporting-events.md)). Each enqueue sends `NOTIFY plumbline_jobs` in its transaction (I-06).

The controller passes `checked_branches` to the fixed key `checkedBranches` of `config.json` (Section 5.4). The CLI handles these branches "as if it was selected in the Dependency Dashboard issue" (renovate/lib/config/options/index.ts:L3901-L3910).

### 4.7.3 Follow-up entry

If the repository has an active entry and no `pending` entry, the enqueue inserts a new `pending` entry. It is the follow-up. It stays unclaimable until the active entry ends, because the claim needs "no active entry of the repository" (Section 4.9.2). Thus, Plumbline never loses a trigger that arrives during a run. The mogenius operator loses such a trigger (r4 §2.5). EE does not document its behavior. This is a deliberate difference from EE (ADR-004). The prototype keeps one rerun in the same way (prototype:internal/store/store.go:L8-L17, L147-L188).

The answer for a follow-up is `inserted`, `201`, `status: pending`, with the ID of the new entry.

### 4.7.4 Job record (EE-046)

The EE `Job` and `JobInfo` objects come from the `job` row and its joins (OA:L2554-L2626):

| EE field | Source in Plumbline |
| --- | --- |
| `jobId` | `job.id` (UUID) |
| `repository` | `repo.full_name` |
| `priority`, `reason` | `job.priority`, `job.reason` |
| `queueName` | `pending`: the effective queue now. Active: the queue at the claim (EE-054). |
| `organizationName`, `installationId`, `suspended`, `repositorySelection` | The `org` row |
| `addedAt`, `startedAt` | `job.added_at`; `job.started_at` ([Section 5.1](05-execution.md)) |
| `lastAlive`, `attempts` | U-14 rule of Section 5.10 |

### 4.7.5 Cancel

`POST /plumbline/v1/jobs/{jobId}/cancel` (Section 7.4) cancels one entry. A `pending` entry goes to `job_history` with outcome `cancelled` and EE termination `purged` (ADR-022). For an active entry, `plumbline-api` inserts a cancel request into `job_cancel` with the reason `user`. Then the controller stops the Pod (Section 5.10). A cancel of the active entry does not touch the follow-up entry of the same repository. App Sync uses the same table for a system stop (Section 4.3.4).

### 4.7.6 Purge (EE-049, U-17)

`POST /system/v1/jobs/purge` inserts one `purge` task (EE-115). The task runs in `plumbline-api` (I-07). In the transaction of the purge, it writes the one audit row `jobs.purge` with `deleted` ([Section 8.3](08-auth-rbac-ui.md), ADR-037). It does these steps (U-17):

1. Find each `pending` entry whose repository has `state = removed`, `enabled = false`, or an organization that is suspended or not enabled. Move the entry to `job_history` with outcome `purged`.
2. Keep all `job_history` rows. Their retention is that of [Section 3.6](03-data-model.md).

The purge touches only `pending` entries. It never stops an active job and never writes a history row for one (ADR-026). An active entry whose Pod does not exist belongs to the adoption step of the controller. Adoption maps it to `infra-failure` with the retry rule, at each lease take and at each resync of the Pod watch ([Section 5.10](05-execution.md)). An active job of a suspended or removed repository gets a system stop from App Sync (Section 4.3.4). [Section 3.3](03-data-model.md) gives the SQL.

Sources: ADR-004, ADR-008, ADR-022, ADR-026, ADR-037; r1 EE-044 to EE-049, U-14, U-17; P2 §3.3, §4.6, §4.9; P1 §4.5; P3 §4.4, §4.8; r4 §2.5; OA:L165-L224, OA:L2296-L2336, OA:L2464-L2488, OA:L2554-L2626; renovate/lib/config/options/index.ts:L3901-L3910; prototype:internal/store/store.go:L8-L17, L147-L226.

## 4.8 Worker queues, assignments, declared objects and pools

### 4.8.1 Worker queues (EE-050, U-22)

A worker queue is a database object. The EE System API manages it (EE-123 to EE-130; [Section 7.3](07-api-reporting-events.md)). The rules are those of EE (Renovate spec Section 7.5):

| Rule | Value |
| --- | --- |
| Name pattern | `^[a-z0-9_-]{1,64}$` |
| Reserved names | `main`, `all`, `null`. Create, update and delete refuse them with `400`. |
| Fields | `name`, `description`, `locked`, `jobs` (`pending` and `running` counts) |
| New queue | `locked: true` |
| `PATCH` with an empty `description` | Clears the description |
| Effect of `locked` | Delete protection only (U-22). A locked queue still gets jobs. |
| `GET /system/v1/queues` | Lists `main` also, with `locked: true`, an empty description and its counts (U-22) |

`jobs.running` counts the active entries whose queue at the claim is this queue. `jobs.pending` counts the `pending` entries whose effective queue is this queue now.

### 4.8.2 Assignments and routing (EE-051 to EE-054, U-24)

| Assignment | Accepted values | Refused values | Clear |
| --- | --- | --- | --- |
| Organization (`PATCH /system/v1/orgs/{org}/queue`) | A named queue | `main`, `all`, `null` (`400`) | `DELETE`; `204` also without an assignment |
| Repository (`PATCH /system/v1/repos/{orgRepo}/queue`) | A named queue or `main` | `all`, `null` (`400`) | `DELETE`; `204` also without an assignment |

`main` on a repository is an explicit assignment, not a clear (EE-053).

An API assignment (`PATCH`) to a queue that an exec pool serves gets `409` with the error code `exec-pool-queue` ([Section 7.2](07-api-reporting-events.md); TM-23 of [Section 11.5](11-security.md)). In `strict` mode, `reason` and `plumblineCode` carry the code. In `ee` mode, `reason` is `Conflict` and only `plumblineCode` carries it. Section 4.8.5 defines an exec pool. Only the YAML file can assign an organization or a repository to such a queue (Section 4.8.4). Thus, no API client can move a repository into a pool that runs commands. (Design decision of Section 11.5.)

The effective queue of a repository is the first value of this list (EE-051):

1. The repository assignment.
2. The organization assignment.
3. `main`.

The dispatcher resolves the effective queue at the claim, not at the enqueue (U-24). Thus, a new assignment also moves the `pending` entries. The API objects show the effective queue as EE does (EE-054):

| Object | `queueName` |
| --- | --- |
| `OrgMeta` | Organization assignment, else `main` |
| `RepositoryInfo`, `RepositoryStats` | Repository, then organization, then `main` |
| `JobReport`, `JobInfo` | `pending`: the effective queue now. Active or finished: the queue at the claim. |

### 4.8.3 Delete rules (U-21)

`DELETE /system/v1/queues/{queueName}` answers `409` in each of these cases (U-21). [Section 7.2](07-api-reporting-events.md) gives the field of the error body that carries the code, in `strict` and in `ee` mode:

| Case | Error code |
| --- | --- |
| The queue is locked (EE-126) | `queue-locked` |
| An organization or repository assignment names the queue | `queue-assigned` |
| A `pending` entry has the queue as its effective queue | `queue-in-use` |
| The YAML file declares the queue (Section 4.8.4) | `declared-in-config` |

Else the API deletes the queue and answers `204`. The API checks the cases in the order of the table, in one transaction. The case `queue-in-use` normally does not occur after the check `queue-assigned`, because the effective queue of a `pending` entry comes from an assignment or is `main`. It stays as a guard ([Section 7.3.3](07-api-reporting-events.md); design decision, ADR-037).

### 4.8.4 Declared objects

The YAML file can declare queues and assignments (ADR-016). At start, the leader writes them into the database and marks them `declared` (Section 4.2.7, step C). [Section 9.6](09-configuration.md) gives the full rules.

| Change | Rule |
| --- | --- |
| API `PATCH` or `DELETE` of a declared queue or assignment | `409` with the error code `declared-in-config` (Section 7.2) |
| API create of a queue whose name the YAML file declares | `409` with the error code `declared-in-config` |
| What "declared" means for these API checks | The row has `declared = true`, or the loaded YAML file declares the queue name or the assignment. Thus the API refuses the change also before the reconcile of a new YAML file (ADR-037). |
| A declared queue leaves the YAML file | At the next start, the leader deletes it if no assignment and no `pending` entry uses it. Else it keeps it as an API-managed queue and logs a warning. |
| A declared assignment leaves the YAML file | At the next start, the leader deletes it. |

```yaml
queues:
  - name: large
    description: "Repositories with large lock files"
    locked: true
assignments:
  orgs: {}
  repos:
    coderpunch/h3xinfra-apps: large
```

### 4.8.5 Pools (EE-055, EE-056)

A pool replaces the EE Worker subscription `MEND_RNV_WORKER_QUEUES` (EE-055). It is an entry of `pools` in the YAML file. [Section 5.6](05-execution.md) and Section 9.2 specify the fields for the run: size class, image digest, Renovate admin configuration, depot access and `packageIndex`. These fields apply in this section:

| Field | Rule |
| --- | --- |
| `name` | Pattern `^[a-z0-9-]{1,32}$` (design decision); unique |
| `queues` | A list of queue names, or `[all]`. A pool must name `main` or list `all` to get the jobs of `main`. |
| `maxConcurrentJobs` | Cap of active entries of the pool (Section 4.9.3) |

An exec pool is a pool whose Renovate admin configuration has `allowedCommands` or `allowedUnsafeExecutions` that is not empty, or `allowScripts: true` or `allowPlugins: true` ([Section 9.5](09-configuration.md)). These rules apply to an exec pool (TM-23, Section 11.5):

- Its `queues` list contains only queues of the `queues` section of the YAML file. It must not list `main` or `all`. Else the start stops (CHK-10 of [Section 9.8](09-configuration.md)).
- The API refuses an assignment to one of its queues with `409` (Section 4.8.2). The API also refuses the change or the delete of a declared queue (Section 4.8.4).

A pool claims the jobs of each queue that it lists. `all` lists every queue (EE-055). Two pools can list the same queue. Then the dispatcher offers each job to the pools in their YAML order (Section 4.9.1). This is the EE rule: a Worker with `all` also takes the jobs of a named queue (Renovate spec Section 7.5).

For a strict queue isolation, the pools must not overlap. Thus, at start, the loader logs a warning if a pool with `all` and a pool with a named queue both exist. (Design decision.)

The dispatcher claims for a pool only entries whose effective queue the pool lists. This is the substitute for the EE dequeue filter `DequeueQueues` (EE-056).

Kata is only on the three amd64 MS-01 nodes (r3 §5.9). Thus, every pool on this cluster runs on those nodes. An arm64 pool cannot have Kata isolation today (r3 §5.9).

### 4.8.6 Queue without a pool (EE-057)

The jobs of a queue that no pool lists stay in the queue, as in EE (Renovate spec Section 7.5). Plumbline makes this visible:

- At start, the leader logs a warning for each declared queue and each assignment that names a queue that no pool lists.
- The alert `PlumblineQueueWithoutPool` fires when a queue has `pending` entries and no pool lists it ([Section 10.5](10-operations.md) gives the time; P1 §4.6).

### 4.8.7 Example for coderpunch

The coderpunch pool `default` has `queues: [main]`, not `[all]` ([Section 9.7](09-configuration.md)). The pools `canary`, `measure` and `measure-nodepot` serve the queues `canary`, `dryrun` and `dryrun-nodepot` ([Section 12.10](12-h3xinfra-deployment.md)). Thus, each declared queue has a pool, and the default pool never claims a dry-run job.

```yaml
pools:
  - name: default
    queues: [main]
    class: m
    maxConcurrentJobs: 6
```

Sources: ADR-004, ADR-016, ADR-037; r1 EE-050 to EE-057, U-21, U-22, U-24; P2 §4.7; P1 §4.6; P3 §4.6; r3 §5.9; Renovate spec Section 7.5; OA:L407-L721, OA:L2344-L2463, OA:L1902-L1918.

## 4.9 Dispatcher: claim order, caps, gates and fairness

### 4.9.1 Loop and wake-up

Only the controller leader dispatches (ADR-004). These events wake the dispatcher:

- `NOTIFY plumbline_jobs` after an enqueue (I-06).
- A Pod event that ends an active entry. This frees a slot.
- The end of a hold, for example a rate-limit reset.
- A poll each 5 s (ADR-004).

A pass does these steps:

1. Read the active entries, grouped by pool and tenant ([Section 3.3](03-data-model.md)).
2. Compute the free slots: cluster, pool and tenant (Section 4.9.3).
3. Compute the set of tenants that pass the tenant cap, the start rate and the cold-L1 rule (Section 4.9.2). Refresh the stale `GET /rate_limit` snapshots of the organizations with a due entry ([Section 6.7](06-depot.md)). A failed refresh does not stop the pass.
4. For each pool in YAML order with a free slot, claim one entry with the statement of Section 4.9.5.
5. Repeat step 4 until no pool has a free slot or no entry is claimable.

Each claim is its own transaction. After each claim, the dispatcher updates its counts in memory. A new pass reads them again from the database. The dispatcher hands each claimed entry to the run steps of [Section 5.1](05-execution.md).

### 4.9.2 Gates

A gate holds an entry. A held entry stays `pending` with its priority and its `added_at`. Holds never change the order.

| Gate | `gate` value | Rule | Scope | Section |
| --- | --- | --- | --- | --- |
| Time | — | `not_before <= now()` | Entry | Section 4.7.2 |
| Repository | — | No active entry of the repository | Repository | ADR-004 |
| Repository state | — | `repo.enabled`, `state = installed`; organization enabled and not suspended | Repository | Section 4.3 |
| Pool | `pool-cap` | The pool lists the effective queue and has a free slot | Pool | Section 4.8.5 |
| Cluster cap | `cluster-cap` | Active entries below the cluster cap | All | Section 4.9.3 |
| Tenant cap | `tenant-cap` | Active entries of the tenant below `tenants[].maxConcurrentJobs` | Tenant | Section 4.9.3 |
| Start rate | `start-rate` | Starts of the tenant in the last minute below `limits.tenantStartsPerMinute` | Tenant | Section 4.9.3 |
| GitHub budget | `rate-hold` | `org.rate_hold_until` is empty or past; the controller sets it from the `GET /rate_limit` snapshot | Organization | [Section 6.7](06-depot.md) |
| Content creation | `content-limit` | No hold from the content-creation counter. The dispatcher gives the claim the list of the held organizations (Section 4.9.5). | Organization | Section 6.7 |
| Cold `depot-kv` | `depot-kv-cold` | After a new Valkey `run_id`, one job for each trust domain first. A tenant is cold while one or more of its domains are cold. The gate applies only in the passes of pools whose effective `depot.kv` is not `off` (ADR-036). | Tenant | Section 6.7 |
| `depot-http` health | `depot-http` | No new claim while `depot-http` is down (fail closed). The gate is closed from the start of a leader term until the first probe round ends. It holds all pools (ADR-036). | All | [Section 6.9](06-depot.md) |
| Job image | `job-image` | The pool image has a supported CLI version label (U-38) | Pool | Section 5.3 |
| Configuration check | `config-check` | The configuration check of the pool has the state `passed` for the current pool checksum (table `pool_check`). The states `failed` and `error`, and a check that did not end yet, hold the pool. | Pool | [Section 5.16](05-execution.md); [Section 9.5](09-configuration.md) |
| Kubernetes API | `kube-api` | The gate is open. It closes after 3 failed calls in a row to the Kubernetes API server. Rules below. | All | [Section 10.1.2](10-operations.md) |
| Pause | `paused` | `PLUMBLINE_DISPATCH_ENABLED` is `true`. The value `false` stops all new claims. Active jobs continue. | All | [Section 9.3](09-configuration.md) |
| Kubernetes quota | `quota` | The gate is open, or the size class of the entry fits the free part of the ResourceQuota. Rules below. | Size class | Section 5.12 |

The column `gate` value gives the label value of the metric `plumbline_dispatch_held` ([Section 10.4.5](10-operations.md)). A gate with "—" holds only one entry or one repository. It does not set the metric.

Rules for the gate `kube-api` (ADR-026; values initial):

- A failed call is a timeout, a connection error, or an answer `429` or `5xx` of the Kubernetes API server.
- The gate closes after 3 failed calls in a row. A create that fails in this way also releases its claim ([Section 5.1](05-execution.md), Section 5.1.5).
- While the gate is closed, the controller sends one probe each 10 s: a `GET` of the namespace `plumbline-jobs`.
- The gate opens after one good probe.

Rules for the gate `quota` (ADR-026; values initial):

- The gate closes when the ResourceQuota refuses a Secret or a Pod create. The create releases its claim (Section 5.1.5).
- While the gate is closed, the dispatcher reads `status.hard` and `status.used` of the ResourceQuota `plumbline-jobs` from its watch. It computes the requests and the limits of one Pod of each size class, with the Pod overhead (Section 5.6).
- A pool can claim an entry only if a Pod of its size class fits `hard - used`. This applies to each resource of the quota, also to `pods`. An entry with a larger class from a repository rule can still get a refusal. That refusal releases the claim again. Each release for the quota moves `not_before` of the entry 30 s ahead (initial), so the same entry does not come back at once ([Section 3.3](03-data-model.md)).
- The gate opens when the status shows room for a Pod of each size class in use. At least 30 s must also pass after the last refusal.
- A release takes one from `attempts`. Thus, a quota refusal or an API server failure never uses up the retry of Section 5.10. The statement is `Queue.Release` ([Section 3.3](03-data-model.md)). The counter `plumbline_dispatch_total` counts it with the result `released` ([Section 10.4](10-operations.md)).

### 4.9.3 Caps

The caps are the Q16 defaults ([Section B.3](appendix-b-decisions.md)). They apply because the owner did not change them on 2026-11-28 (owner decisions). Tune them after the tests T8 and T9.

| Cap | Setting | Initial value | Enforced by | Source |
| --- | --- | --- | --- | --- |
| Active entries for each repository | none | 1 | Unique index `job_one_active` | ADR-004 |
| Cluster | `limits.clusterMaxJobs` | 6 | Dispatcher: `min(clusterMaxJobs, ready Kata nodes x perNodeMaxJobs)` | ADR-006; r3 §5.10 |
| Node | `limits.perNodeMaxJobs` | 2 | Topology spread `maxSkew: 1`, `DoNotSchedule`, and the cluster formula | ADR-006; Section 5.12 |
| Pool | `pools[].maxConcurrentJobs` | 6 for `default` | Dispatcher | ADR-004 |
| Tenant | `tenants[].maxConcurrentJobs` | 2 | Dispatcher | r3 §5.10 |
| Start rate for each tenant | `limits.tenantStartsPerMinute` | 2 | Dispatcher (sliding window of one minute in memory) | ADR-009; Q16 |
| Kubernetes quota | ResourceQuota of `plumbline-jobs` | r3 §5.14 values | Kubernetes | ADR-020 |

The start-rate window lives in the memory of the leader. It keeps the start times of each tenant for one minute. A release of the claim removes the start time of that claim, because the release starts no job (Section 5.1.5). A new leader starts with empty windows. (Design decision.)

r2 §8.5 also proposes a cap K for each GitHub installation. A tenant with one installation, as coderpunch has, gets this cap from the tenant cap. Thus, v1 has no separate installation cap. No source gives the safe value of K (not measured). r2 §9 gives the measurement ("safe K"). (Design decision.)

### 4.9.4 Claim order and fairness (U-23)

One claim order applies to all queues of a pool (U-23):

1. Effective priority, the highest first.
2. Tenant round robin: the tenant with the oldest `last_dispatch_at` first.
3. Organization round robin: the organization with the oldest `last_dispatch_at` first.
4. Age: the oldest `order_at` first. `order_at` starts equal to `added_at`. After a run ends, the follow-up entry of the repository gets a new `order_at` (Section 3.3).

Each claim sets `last_dispatch_at` of the tenant and of the organization. Thus, inside one priority level, the tenants and then the organizations take turns (r3 §5.14). The mogenius rule "oldest waiting scope first" becomes the organization step (P3 §4.7).

Plumbline v1 does not raise the priority of old entries. A long stream of high-priority jobs can delay scheduled jobs. The metric `plumbline_queue_max_wait` and an alert show such a delay ([Section 10.5](10-operations.md)). (Design decision.)

### 4.9.5 Claim statement

[Section 3.3](03-data-model.md) holds the full claim statement. This part of it gives the claim order:

```sql
 ORDER BY j.priority DESC,
          t.last_dispatch_at ASC NULLS FIRST,
          o.last_dispatch_at ASC NULLS FIRST,
          j.order_at ASC, j.id ASC
 LIMIT 1
   FOR UPDATE OF j SKIP LOCKED
```

The gates of Section 4.9.2 go into the statement in this way:

| Gate | In the statement |
| --- | --- |
| Time, repository, repository state, GitHub budget | `WHERE` conditions on `job`, `repo` and `org` |
| Pool | A queue list parameter, or the `all` flag of the pool |
| Tenant cap, start rate, cold `depot-kv` | A parameter with the tenants that pass |
| Content creation | A parameter with the organizations that the gate `content-limit` holds (`ClaimFilter.HeldOrgs`); the statement leaves out the entries of these organizations |
| Cluster cap, pool cap, `depot-http` health, job image, configuration check, Kubernetes API, pause | The dispatcher does not run the claim |
| Kubernetes quota | While the gate is closed, the dispatcher does not run the claim for a pool whose size class does not fit (Section 4.9.2). Else the quota acts after the claim, at the create (Section 5.1.5). |

The claim sets `state = 'claimed'`, `claimed_at`, `claimed_epoch`, `pool`, `queue_at_dequeue` and `attempts + 1`. It also sets `last_dispatch_at` of the tenant and of the organization. Each claim runs inside the fence of the leader epoch (ADR-005).

If the fence fails, the process lost the lease. It must roll back and stop the dispatch. `SKIP LOCKED` protects only against a short overlap at a leader change (P3 §4.7). The prototype uses the same claim pattern (prototype:internal/store/store.go:L201-L226).

### 4.9.6 Failure behavior

| Failure | Behavior |
| --- | --- |
| PostgreSQL down | No enqueue, no claim. Active jobs continue (ADR-003). |
| Leader lost | The dispatch stops at the next epoch check. The new leader starts a pass after its lease take. |
| Kubernetes API down | The gate `kube-api` holds new claims. A Secret or Pod create that fails for this reason releases the claim: the entry goes back to `pending`, and the release does not count as an attempt (Section 5.1.5). The dispatch result is `released`. |
| The ResourceQuota refuses a create | The same release, with the dispatch result `released`. The gate `quota` closes (Section 4.9.2). No history row and no alert. |
| A release when the repository has a follow-up entry | The release uses case B of the retry with the outcome `infra-failure` ([Section 3.3](03-data-model.md)). This is the only release that writes a history row. |
| The admission policy refuses a create, or the object is not valid | `infra-failure`, the alert `PlumblineJobPodCreateDenied` ([Section 10.5](10-operations.md)) and the retry rule of Section 5.10. This case is a Plumbline bug. |
| A gate holds all tenants | No claim. The metric `plumbline_dispatch_held{gate}` shows the gate (Section 10.4). |

Sources: ADR-003 to ADR-006, ADR-009, ADR-020, ADR-025, ADR-026, ADR-036; Q16 (owner decisions); r1 EE-056, U-23, U-38; P2 §3.3, §4.8; P1 §4.6; P3 §4.7; r2 §7.3, §7.6, §8.5, §9; r3 §5.10, §5.14; J §3.4; prototype:internal/store/store.go:L201-L226.

## 4.10 Task queue, task actions and task types

### 4.10.1 Task model (EE-048)

Tasks carry the internal work that is not a Renovate run (EE-048). Each task row names its executor role, `api` or `controller` (ADR-004). [Section 3.2](03-data-model.md) gives the `task` table.

The EE `Task` schema has two fields with similar names (OA:L2770-L2831). `Task.action` is a string that names the work, for example `app-sync`. `Task.type` is the task type: the constant `external` or `internal`. Plumbline uses the same two meanings in its columns and in this section.

| Field | Rule |
| --- | --- |
| `id` | Text on every back end (EE-096) |
| `action` | The task action of Section 4.10.2, for example `app-sync` (EE `Task.action`) |
| `type` | The task type: `external` if the task names one organization; else `internal` (EE `Task.type`). Section 4.10.2 gives the type of each action. |
| `executor` | `api` or `controller` |
| `priority` | An integer; higher first |
| `reason` | The trigger: `cron`, `startup`, `api-request`, `webhook` or `parent-task`. A `schedule-fire` task has the scheduler name (Section 3.4). |
| `dedup_key` | Unique among the `pending` tasks (index `task_dedup`, [Section 3.3.10](03-data-model.md)). The insert uses `ON CONFLICT ... DO NOTHING`. Thus, a second insert with the same key adds no task, and the `pending` task keeps its payload, priority and reason. A new task with the same key can wait while an earlier task runs. |
| `payload` | JSON with the scope, for example the installation ID |
| `state` | `pending` or `running` |
| `not_before`, `attempts`, `claimed_by`, `lease_until`, `last_error` | Section 4.10.3 |

Each task insert sends `NOTIFY plumbline_tasks` in its transaction (I-06).

### 4.10.2 Task actions

| `action` | `type` | Executor | Trigger | `dedup_key` | Priority (initial) | Section |
| --- | --- | --- | --- | --- | --- | --- |
| `app-sync` | `internal` for all installations; `external` for one installation | controller | Cron, start-up, `POST /system/v1/sync`, webhook | `app-sync:all` or `app-sync:<installation ID>`; a batch child of Section 4.2.5 uses `app-sync:batch:<installation IDs>`, with the IDs separated by commas (design decision) | 80 | Section 4.2 |
| `schedule-fire` | `internal` | controller | Scheduler fire | `<scheduler>@<fire_at>` | 0 (Section 3.4) | Section 4.4.5 |
| `purge` | `internal` | api | `POST /system/v1/jobs/purge` | `purge` | 60 | Section 4.7.6 |
| `webhook-reconcile` | `external` | controller | App Sync (M7) | `webhook-reconcile:<repository ID>` | 30 | Section 4.2.8 |
| `rollup-repair` | `internal` | controller | Cron `20 * * * *` (U-49) | `rollup-repair` | 20 | [Section 7.6](07-api-reporting-events.md) |
| `retention` | `internal` | controller | Cron `history-cleanup` | `retention` | 10 | Section 3.6 |
| `log-expire` | `internal` | api | Cron `log-cleanup`; the controller records the fire | `log-expire` | 10 | Section 3.6 |
| `session-expire` | `internal` | api | The `retention` task inserts it (reason `parent-task`), because the controller role cannot read `ui_session` or `api_key`. It deletes old sessions and old API key rows (Section 3.6). | `session-expire` | 10 | Section 3.6 |
| `ingest` | `external` | api | Job upload | `ingest:<job ID>` | 90 | Section 7.6 |
| `remediate-scan` | `internal` | api | Cron, `security_advisory` | `remediate-scan` | 50 | Section 4.11 |
| `package-fanout` | `internal` for the system path; `external` for one organization | api | Package job trigger; `payload` is `{"repoIds": [...], "requestedBy": "<actor>"}`, and a finished batch adds `done` (design decision, ADR-039) | `package-fanout:<request ID>` | 40 | Section 7.7 |
| `depot-kv-purge` | `internal` | controller | `POST /plumbline/v1/depot/kv/purge`; `payload` is `{"domain": "<domainId>"}` | `depot-kv-purge:<domainId>` | 70 | [Section 7.4](07-api-reporting-events.md), [Section 6.5](06-depot.md) |

The `type` values and the priorities of `log-expire`, `session-expire` and `depot-kv-purge` are design decisions of this section. [Section 3.6](03-data-model.md) gives the work of `retention`, `log-expire` and `session-expire`. `depot-kv-purge` runs in the controller, because only the controller holds the Valkey admin password ([Section 2.3.3](02-architecture.md)).

The `inbox-map` work of I-07 has no `task` row. The `webhook_inbox` rows are its work items, because the webhook role can only insert into the inbox (Section 4.5.2). `GET /system/v1/tasks/queue` does not list them. The gauge `plumbline_webhook_inbox_backlog` counts them. The same inbox worker of `plumbline-api` also deletes the inbox rows older than 7 days, each hour (initial), without a `task` row. The controller cannot do this delete, because it can read only `webhook_inbox.delivery_id` ([Section 3.6.2](03-data-model.md), [Section 3.6.3](03-data-model.md)).

An insert does nothing if an open task with the same `dedup_key` waits (Section 3.3). A webhook sync uses the key of its installation. The periodic sync uses `app-sync:all`. Thus, a periodic sync never absorbs a webhook sync, and the webhook sync keeps `fromWebhook: true` (Section 4.2.4).

### 4.10.3 Claim, lease and retry

| Rule | Value |
| --- | --- |
| Claim | `FOR UPDATE SKIP LOCKED`; order: `priority DESC`, then `added_at ASC`; only `not_before <= now()` |
| Controller tasks | Only the leader claims them. The claim and the result write check the leader epoch (ADR-005, U-19). |
| API tasks | Any API replica claims them. They need no leader (ADR-005). |
| Ingests at the same time | At most 2 of the 4 workers of an API replica run an `ingest` task at the same time (initial). An ingest is the task that holds the most memory ([Section 7.6](07-api-reporting-events.md), step 2). While 2 run, the replica claims no `ingest` task. The task stays `pending`, so another replica can take it, and the other workers run the other tasks. (Design decision, ADR-040.) |
| Lease | `lease_until = now + 60 s` (initial). The worker renews it each 20 s. An expired lease makes the task claimable again (Section 3.3). |
| Attempts | Each claim adds 1. |
| Retry | After a failure, the worker sets `state = pending`, `last_error`, and `not_before = now + 30 s x 2^(attempts - 1)`, at most 15 min (initial). |
| Final failure | After 3 failed attempts (initial), the task moves to `task_history` with result `failed` (Section 3.3). The counter `plumbline_tasks_total{result="failed"}` counts it ([Section 10.4](10-operations.md)). |
| Success | The task moves to `task_history` with result `success`. |
| Claim above the maximum | A claim that gives `attempts` above the maximum completes the task with `failed` without a run. The earlier attempts ended without a result. (Design decision.) |

### 4.10.4 EE view (EE-048, EE-120)

`GET /system/v1/tasks/queue` returns at most 100 open tasks in claim order (EE-120; OA:L315-L344). Each task maps to the EE `Task` schema (OA:L2770-L2831):

| EE field | Value |
| --- | --- |
| `id` | `task.id`, always a string (EE-096) |
| `action` | `task.action` |
| `priority`, `reason`, `addedAt`, `attempts` | The task fields |
| `type` | `task.type`; see the rule below the table |
| `organizationName`, `installationId`, `suspended`, `repositorySelection` | The `org` row, for `external` |
| `repositories` | The repositories of the scope; empty for a whole installation. Empty for a `package-fanout` task: its repository IDs are in the payload, because a fan-out can name 10000 repositories (design decision, ADR-039). |

An `external` task whose `org` row does not exist yet (the `app-sync` task of a new installation, Section 4.2.2) shows `type` `internal` and no organization fields. The reason: OA `TaskExternal` requires `organizationName` (OA:L2596-L2604, OA:L2795-L2808). (Design decision.)

Sources: ADR-004, ADR-005, ADR-013; ADR-039; ADR-040; r1 EE-032, EE-048, EE-096, EE-120, U-19, U-49; P2 §4.9; P3 §4.8; [Section 2.5](02-architecture.md) (I-06, I-07); OA:L315-L344, OA:L2596-L2604, OA:L2770-L2831, OA:L2795-L2808.

## 4.11 OSV remediate scheduler (class B substitute)

### 4.11.1 Purpose and scope (EE-214, U-40)

Mend Remediate opens pull requests for vulnerable components. It uses the Mend vulnerability service and the Mend App-controller (EE-214; Renovate spec Section 7.14). These are Mend services, so the feature is class B. Plumbline replaces them with the `remediate` scheduler (U-40):

- A scan finds the repositories that use a package with a new OSV advisory.
- The scheduler enqueues them with reason `remediate`.
- The job runs the CLI with OSV alerts forced on. The CLI picks the fix version.

The CLI features are `osvVulnerabilityAlerts` (default `false`) and `vulnerabilityFixStrategy` (default `lowest`) (renovate/lib/config/options/index.ts:L2769-L2808). Plumbline never reads `.whitesource` files (EE-217).

### 4.11.2 Settings (EE-218)

| YAML key | Environment variable | Product default | coderpunch value | Rule |
| --- | --- | --- | --- | --- |
| `schedulers.remediate.enabled` | `PLUMBLINE_REMEDIATE_ENABLED` | `false` | `true` | Q5 |
| `schedulers.remediate.minSeverity` | `PLUMBLINE_REMEDIATE_MIN_SEVERITY` | `HIGH` | `HIGH` | `LOW`, `MODERATE`, `HIGH` or `CRITICAL` (Q5). These are the values of Renovate and of the GitHub advisories (Section 4.11.5). Another value stops the start. |
| `schedulers.remediate.cron` | `PLUMBLINE_CRON_REMEDIATE_SCAN` | `15 * * * *` (initial) | default | Cron of Section 4.4.3 |
| `schedulers.remediate.spread` | `PLUMBLINE_REMEDIATE_SPREAD` | `10m` (initial) | default | As `schedulers.spread` |
| `schedulers.remediate.preset` | none | Section 4.11.4 | default | JSON object |
| `tenants[].remediate` | none | not set | not set | The keys `enabled`, `minSeverity`, `spread` and `preset` of `schedulers.remediate`; they override for the tenant (EE-217). `cron` and `orgs` are refused there, because one scan task and one scheduler row serve all tenants. (Design decision, ADR-039.) |
| `schedulers.remediate.orgs.<organization>` | none | not set | not set | `minSeverity` and `preset` for one organization; they override the tenant and global values (EE-216, EE-217). The key must be an organization of some `tenants[].orgs`, compared without case. Two keys that are equal without case are refused. Each refusal is a start problem, because a typo would turn a security setting off without a sign. (Design decision, ADR-039.) |

Effective settings of one organization (design decision, ADR-039):

- The order is `schedulers.remediate.orgs.<organization>`, then `tenants[].remediate` of the tenant of the organization, then `schedulers.remediate`. The first value that is set applies, key by key. The organization name is compared without case.
- `enabled` of a tenant overrides the global switch for that tenant: with the global switch on, each tenant is on unless it sets `enabled: false`; with the global switch off, a tenant with `enabled: true` is on alone. An organization that is in no tenant is off.
- "The remediate scheduler is on" means: on for at least one tenant. Then the scheduler entry `remediate-scan` runs, row 43 of the event map inserts the scan task (Section 4.5.4), and the check configuration of [Section 5.16](05-execution.md) includes the presets. The match, the enqueue and the boost of Section 4.11.7 follow the effective switch of the tenant of each repository.
- The `spread` of a tenant replaces the global `spread` as the enqueue delay of the repositories of that tenant.
- The presets merge key by key with the rules of Section 5.4.2, in this order: the release default of Section 4.11.4, `schedulers.remediate.preset`, `tenants[].remediate.preset` of the tenant, `schedulers.remediate.orgs.<organization>.preset`; a later preset wins. Thus a preset never loses `force.osvVulnerabilityAlerts: true` of the release default unless it sets that key (Section 4.11.4). (Design decision, ADR-039.)

Q5 is a default ([Section B.3](appendix-b-decisions.md)). It applies because the owner did not change it on 2026-11-28 (owner decisions). The owner can change it. The EE settings `MEND_RNV_REMEDIATE_CONTROLLER_URL`, `MEND_RNV_REMEDIATE_SERVER_SECRET`, `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT` and the activation key have no Plumbline form, because no controller exists (EE-218, EE-251).

### 4.11.3 Scan (EE-214, EE-217)

The `remediate-scan` task runs in `plumbline-api`, because OSV data is untrusted input (ADR-013). The cron and a `security_advisory` webhook (row 43) insert it. The task does these steps:

1. Check the schema version. Below schema 3 (migration 0003, [Section 3.2.15](03-data-model.md)), end the task with a warning and the result `failed`: no enqueue and no watermark write. The task ends as a permanent task failure (no retry). Then take a session advisory lock of PostgreSQL and wait for it. A second scan, for example the task of a webhook during a cron scan, waits and then runs on the new state. A run that finds the scheduler off for all tenants ends without a count. (Design decision, ADR-039.)
2. For each OSV ecosystem that the package index uses ([Section 7.7](07-api-reporting-events.md)), get `GET /m/osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip` from port 8443 of `depot-http` ([Section 6.6](06-depot.md)). The URL is a candidate; SP-05 confirms it in M0. The paragraph "Data source" below gives the record layout.
3. Read each advisory whose `modified` time is after the watermark of its ecosystem (`remediate_ecosystem.last_modified_seen`) minus the lookback of 24 h (a release constant). Skip an advisory whose ID and `modified` time are in `remediate_advisory_seen`. Skip `withdrawn` advisories.
4. Compute the severity of the advisory with the CLI rule (Section 4.11.5). Skip an advisory below the minimum severity of the organization of each match.
5. Match `affected[].package.ecosystem` and `affected[].package.name` against the package index of the enabled repositories (Section 4.11.6). Skip a repository whose organization is in no tenant, or whose tenant has the scheduler off: it gets no job and no `vulnerable_at`. Skip a repository of a suspended or removed organization (Section 7.7).
6. Enqueue each matched repository with reason `remediate` (85). Set its `repo.vulnerable_at` (Section 4.11.7). Each repository is marked and enqueued in its own short transaction with `lock_timeout` 2 s; a lock timeout is retried with backoff, then the ecosystem fails (design decision).
7. Write the advisories of the step into `remediate_advisory_seen`, and the newest `modified` time that the task read into the watermark of the ecosystem, with `GREATEST` of the stored and the new value, in the transaction of the last enqueue. Delete the rows of `remediate_advisory_seen` that are older than the lookback plus 1 day. The watermark is at most the current time. Each advisory of the window gets a new seen time, so the delete never removes a row that a later run reads.
8. Enqueue again with reason `remediate` each repository whose `repo.vulnerable_at` has a value and whose mark no `remediate` job covers. A `remediate` job covers the mark if it is pending, if it was claimed at or after `vulnerable_at` (whatever its result, also a dry run), or if it was a pending entry that was cancelled at or after `vulnerable_at` ([Section 3.3.9](03-data-model.md)); a purge does not cover the mark. The repository must still pass the filters of step 5. Each repository is enqueued in its own short transaction, as in step 6, which checks these conditions again. The step keeps `vulnerable_at`, and it skips a repository that step 6 of the same run enqueued. It also runs after a failed ecosystem; its failure fails the run. Reason: the upsert of [Section 3.3.2](03-data-model.md) keeps the reason of a pending entry with a higher priority (for example `pr-update`, Section 4.6), whether that entry came before or after the enqueue of step 6. That job runs without the preset of Section 4.11.4, its ingest keeps `vulnerable_at` (Section 4.11.7), and the seen set keeps the advisory from a second match. Once a `remediate` job is claimed after the mark, the step adds no entry for that mark, also when the job fails. (Design decision, ADR-039.)

A run with no ecosystem in use counts as `success`. A first scan does not fetch the export. A failed ecosystem does not stop the others; the run counts `failed`. (Design decision, ADR-039.)

Each ecosystem has its own watermark, because the export is made again for each ecosystem with its own delay, and an import can carry an older `modified` time. With one watermark, an advisory could appear after the watermark passed it, which is an under-trigger. The lookback catches such an advisory, and the seen set keeps the overlap from a second enqueue. (Design decision, ADR-039.)

Fields of the enqueue (design decision, ADR-039): `requested_by` is `system:remediate-scan`, `trigger_ref` is the ID of the first matching advisory (cut to the limit of the column; an entry of step 8 has none), and the match sets `vulnerable_at = now()` at each match. The newest match wins. A race with the clear of Section 4.11.7 still leaves the follow-up `remediate` entry. The jobs count in `plumbline_jobs_enqueued_total{reason="remediate"}`, and each run counts in `plumbline_remediate_scans_total{result}` ([Section 10.4](10-operations.md)). The task log gets the counts of the read, skipped and matched advisories, and the candidates, the skips for a tenant with the scheduler off and the enqueues of step 8.

Prerequisites: the scheduler needs `depot.http.enabled: true` with an allowlist rule for the OSV export host, and the index writes of Section 7.7 (`api.enableReporting`, `api.betaPackagesEnabled` and a pool with `packageIndex: true`). Without them, the scan cannot read the export or matches nothing, so the configuration check refuses them ([Section 9.8](09-configuration.md)). (Design decision, ADR-039.)

Data source (ADR-021):

- The source is the OSV export `https://osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip`. `<ECOSYSTEM>` is a name of the right column of Section 4.11.6, for example `npm` or `PyPI`. This URL is the candidate. The spike SP-05 confirms it in M0 ([Section 13.2](13-testing-milestones.md)).
- `plumbline-api` gets the file only through the mirror path `/m/` of `depot-http`. It never calls the OSV host direct. The host is in the host list of the release (Section 6.6).
- The file is a zip archive with one JSON file for each advisory. Each file is one record in the OSV schema.
- The scan reads only these fields of a record: `id`, `modified`, `withdrawn`, `affected[].package.ecosystem`, `affected[].package.name`, `affected[].ranges`, `affected[].database_specific`, `severity` and `database_specific.severity`.
- The scan does not use `affected[].ranges` for the match. It stores no range. The CLI compares the versions in the job.
- The scan copies the archive to a size-capped file in the emptyDir `remediate-spool`, mounted at `/var/lib/plumbline/remediate-spool`, and reads it with the zip reader of the Go standard library, one record at a time. It skips a record that it cannot parse and counts it in the task log. A file that is not a zip archive fails the task (Section 4.10.3).
- The caps of the untrusted archive are release constants (design decision, ADR-039): the archive has at most `remediateArchiveMaxBytes` (512 MiB), checked on `Content-Length` before the copy and again during the copy ([Section 10.2.3](10-operations.md)); an entry has at most 4 MiB decompressed (a larger entry is skipped and counted in the task log); all entries together have at most min(4 × archive size, 4 GiB) decompressed (beyond, the task fails); the central directory has at most `remediateArchiveMaxEntries` (2,000,000) records (beyond, the task fails; npm had 234,863 on 2026-12-25). The scan counts the records of the directory before it opens an entry, because the end record has only the low 16 bits of the count. It gives the directory to the zip reader of the Go standard library in parts of at most 8192 records or 1 MiB, because that reader keeps one entry of about 180 bytes and its name in memory for each record. The task removes the file on each path. On 2026-12-25, the largest npm entry had 1,148,610 bytes, and the decompressed size was 2.0 to 2.8 times the archive for npm, PyPI, Go and Maven.
- The match queries the index in batches (for example 1000 names for each query), so a large window never drops a name.
- This export is not the file `osv-offline.zip` that the CLI downloads in a job ([Section 6.8](06-depot.md)). The two files have different layouts.

The first scan of an ecosystem (no `remediate_ecosystem` row) sets its watermark to the current time and enqueues nothing. Old advisories are the work of the normal runs of the CLI. A first scan against all old advisories can enqueue most repositories, because the scan does not compare versions. (Design decision.)

An ecosystem with a row always resumes from its stored watermark minus the lookback, also after a long time with the scheduler off. A resume after more than 7 days writes one warning that names the ecosystem and the length of the window. The queue keeps at most one pending entry for each repository (Section 4.7), and the spread spreads the entries. Thus the worst case is one `remediate` job for each repository, as one run of the scheduler ALL. (Design decision, ADR-039.)

The CLI compares the versions in the job (P2 §7.7.4). An over-trigger costs one job. A name match cannot give an under-trigger. (Design decision.)

### 4.11.4 Configuration of `remediate` jobs (EE-216)

For a job with reason `remediate`, the controller merges the preset as the top layer of the Renovate admin configuration ([Section 5.4](05-execution.md)). The default preset is this:

```json
{
  "force": {
    "osvVulnerabilityAlerts": true
  }
}
```

The CLI option `force` is global-only. "Any configuration set in this object will force override existing settings" (renovate/lib/config/options/index.ts:L671-L679). Thus, a repository with `osvVulnerabilityAlerts: false` also gets OSV alerts in a `remediate` job. (Inference; test SP-11 of [Section 13.2](13-testing-milestones.md) must verify it.) EE sends its Remediate layer in `RENOVATE_CONFIG`, and that layer overrides the user value (Renovate spec Section 7.14).

A tenant can add keys to the preset, for example `vulnerabilityAlerts` options. The preset must not contain an option of the ADR-016 list that allows commands or scripts. The loader refuses such a key.

The controller always merges this default under each configured preset (global, tenant or organization), so a preset that names other keys keeps `force.osvVulnerabilityAlerts: true`. The loader refuses `force.osvVulnerabilityAlerts: false` in each remediate preset. (Design decision, ADR-039.)

A `remediate` enqueue that merges into a pending entry with a higher priority keeps the reason of that entry ([Section 3.3.2](03-data-model.md)), so that job runs without the preset. Step 8 of Section 4.11.3 enqueues the repository again with reason `remediate`. (Design decision, ADR-039.)

### 4.11.5 Severity

The scan uses the rule of the CLI (renovate/lib/workers/repository/process/vulnerabilities.ts:L764-L796):

1. If the advisory has a `CVSS_V4` vector, use the severity of its score with all metrics of the vector (base, threat and environmental), as the CLI does: a vector with `E:U` gets a lower score.
2. Else, if it has a `CVSS_V3` vector, use its base severity.
3. Else, if the affected entry has `database_specific.cvss` (RUSTSEC), use that vector.
4. Else, if the ID starts with `GHSA-` and `database_specific.severity` has a value, use that value.
5. Else the severity is `UNKNOWN`.

The first vector that is present decides, as in the CLI (`cvssVector = V4 ?? V3 ?? database_specific.cvss`). If its parse fails, or it gives no severity, the severity is `UNKNOWN`. A present vector never falls through to the next vector or to rule 4. Thus an unparsable `CVSS_V4` vector with a valid `CVSS_V3` vector gives `UNKNOWN`, and an unparsable vector on a `GHSA-` advisory with `database_specific.severity` `LOW` also gives `UNKNOWN`. The score of a CVSS 3.0, 3.1 or 4.0 vector comes from the module `github.com/pandatix/go-cvss` ([Section 2.7](02-architecture.md)); golden vectors check it against the pinned CLI. (Design decision, ADR-039.)

The CLI changes the result to upper case. A CVSS vector gives `NONE`, `LOW`, `MEDIUM`, `HIGH` or `CRITICAL`. A GitHub advisory gives `LOW`, `MODERATE`, `HIGH` or `CRITICAL`. The CLI gives `MEDIUM` and `MODERATE` the same rank, and `UNKNOWN` the highest rank (renovate/lib/util/vulnerability/utils.ts:L51-L58). Plumbline uses the same ranks. Thus the setting uses the GitHub names, and `MEDIUM` counts as `MODERATE`:

| Advisory severity | Meets `CRITICAL` | Meets `HIGH` | Meets `MODERATE` | Meets `LOW` |
| --- | --- | --- | --- | --- |
| `CRITICAL` | yes | yes | yes | yes |
| `HIGH` | no | yes | yes | yes |
| `MEDIUM`, `MODERATE` | no | no | yes | yes |
| `LOW` | no | no | no | yes |
| `NONE` | no | no | no | no |
| `UNKNOWN` | yes | yes | yes | yes |

`UNKNOWN` meets each minimum, as in the CLI rank. An over-trigger is safe, and a miss is not. `NONE` has no rank in the CLI. Plumbline treats it as below `LOW`. (Design decision.)

### 4.11.6 Datasource to ecosystem map (EE-215)

The scan uses the map of the CLI from datasource to OSV ecosystem (renovate/lib/util/vulnerability/ecosystem.ts:L22-L40):

| Datasource | OSV ecosystem |
| --- | --- |
| `clojure`, `maven` | `Maven` |
| `crate` | `crates.io` |
| `go`, `golang-version` | `Go` |
| `hackage` | `Hackage` |
| `hex` | `Hex` |
| `npm` | `npm` |
| `nuget` | `NuGet` |
| `packagist` | `Packagist` |
| `pypi` | `PyPI` |
| `rubygems` | `RubyGems` |

The name match ignores the case for each ecosystem. For `PyPI`, it also treats `-`, `_` and `.` as the same character: both the index name and the OSV name collapse each run of these characters to one `-` (PEP 503; `regexp_replace(lower(name), '[-_.]+', '-', 'g')`). This can over-trigger, which is safe. EE 15.12.0 fixed a case problem for NuGet and Packagist (Renovate spec Section 7.14). (Design decision; PEP 503 form: ADR-039.)

Name rules of the CLI (renovate/lib/workers/repository/process/vulnerabilities.ts:L207-L213, L438-L449; design decision, ADR-039):

- For the ecosystem `Go`, an index row with the package name `go` (datasource `go` or `golang-version`) matches the OSV name `stdlib` only if its `dep_type` is `toolchain`. A row of the `go` directive (another `dep_type`) never matches. The OSV name `toolchain` has no map.
- The match accepts the OSV sub-ecosystems: `affected[].package.ecosystem` is `<ECOSYSTEM>` or starts with `<ECOSYSTEM>:`.
- The match takes pairs of datasource and name, not each datasource with each name.

The supported managers are those of the CLI. EE lists Maven, Gradle, Go Modules, npm, Yarn, NuGet, pip, pipenv, poetry, setuptools and Composer, with transitive fixes for some (EE-215). No source gives the transitive coverage of the CLI (not measured). Measure it with one test repository for each manager (Section 13.2).

### 4.11.7 Priority (EE-219, EE-220)

| Rule | Value | Source |
| --- | --- | --- |
| Priority of `remediate` | 85: above every reason that no user starts, below user actions | ADR-021; EE-220 |
| Boost for scheduled jobs | +5 while `repo.vulnerable_at` has a value | ADR-021; EE-219 |
| `vulnerable_at` set | At a scan match (step 5) | [Section 3.2](03-data-model.md) |
| `vulnerable_at` clear | The ingest rule of [Section 7.6](07-api-reporting-events.md): after the next job of the repository with reason `remediate`, exit code 0 and `cli_result` `done` or `automerged`, not in a dry run, whose attempt was claimed at or after `vulnerable_at`. A match during the run keeps the value. `plumbline-api` writes the column (Section 3.2). | Design decision; rule text: ADR-039 |
| `vulnerable_at` follow-up | A mark that no `remediate` job covers gets a new `remediate` entry at the next scan run (step 8 of Section 4.11.3) | ADR-039 |
| Tenant of the boost | The boost applies only if the scheduler is on for the tenant of the repository (Section 4.11.2) | ADR-039 |

EE states that "vulnerability-driven updates are prioritized over routine ones" with Mend SCA (EE-219). The EE sources do not document the data flow (Renovate spec Section 7.14). The priority and the boost are the Plumbline substitute.

### 4.11.8 EE rows

| EE row | Plumbline |
| --- | --- |
| EE-214 Vulnerability fix pull requests | Scan and `remediate` jobs; the CLI makes the pull requests with `vulnerabilityFixStrategy: lowest` |
| EE-215 Managers and transitive fixes | CLI coverage; not measured |
| EE-216 Configuration levels | Preset as the top layer, through `force` |
| EE-217 Workflow rules | `minSeverity` for each tenant; `packageRules` in the repository configuration; no `.whitesource` |
| EE-218 Remediate settings | Section 4.11.2; no controller |
| EE-219 Mend SCA priority | Priority 85 and the boost |
| EE-220 `remediate` reason | Priority 85 (ADR-021) |

### 4.11.9 Limits against Mend Remediate

The substitute does not do these items of Mend Remediate (ADR-021):

- It has no rule on a CVSS score. The only threshold is `minSeverity` with the four severity names of Section 4.11.5.
- It does not close and replace an open pull request. It does only what the CLI does with `vulnerabilityFixStrategy: lowest` and its normal update rules.
- It has no fix on demand for one advisory. The nearest operation is the EE job enqueue for the repository: `POST /api/v1/repos/{orgRepo}/-/jobs/run`, or `POST /system/v1/jobs/add` ([Section 7.3](07-api-reporting-events.md)). That job has the reason `api-request`, so it has no `remediate` overlay.
- It finds no advisory that the OSV export does not hold.
- A `security_advisory` webhook starts the scan at once (FR-SUB-007), but the export goes through `depot-http` with the class `osv` (fresh for 1 h, [Section 6.5](06-depot.md)). Thus the data can be up to 1 h old. (Design decision, ADR-039.)
- The boost of Section 4.11.7 has no time bound: it stays until a `remediate` job clears `vulnerable_at`. A failed `remediate` job that was claimed after the mark gets no new entry (step 8 of Section 4.11.3), so the boost then stays until a later match.
- The transitive coverage is that of the CLI (Section 4.11.6, not measured).

Sources: ADR-013, ADR-016, ADR-021, ADR-039; Q5 (owner decisions); r1 EE-214 to EE-220, EE-251, U-40; https://peps.python.org/pep-0503/ (accessed 2026-12-25); P2 §7.7.4; P1 §4.4; Renovate spec Section 7.14; r2 §10 Q4; renovate/lib/config/options/index.ts:L671-L679, L2769-L2808; renovate/lib/workers/repository/process/vulnerabilities.ts:L674-L690, L764-L796; renovate/lib/util/vulnerability/utils.ts:L51-L58; renovate/lib/util/vulnerability/ecosystem.ts:L22-L40; https://api.osv.dev/v1/query (GHSA records with `database_specific.severity` `MODERATE`, `HIGH` and `CRITICAL`, accessed 2026-11-28).

## 4.12 Traceability of the EE rows and U-items

This section owns 60 EE rows and 18 U-items. [Appendix A](appendix-a-ee-parity.md) holds the full parity map and the owner file of each row.

| EE row | Status | Subsection |
| --- | --- | --- |
| EE-001 Supported platforms | covered (GitHub.com M1; others M7) | 4.1 |
| EE-002 Platform and endpoint | covered | 4.1.1, 4.1.2 |
| EE-005 Bot user ID | covered | 4.1.2 |
| EE-006 GHES pagination links | covered (M7) | 4.1.3 |
| EE-007 github.com token | covered (M7) | 4.1.3 |
| EE-008 GitLab bot | covered (M7) | 4.1.4 |
| EE-009 Bitbucket DC bot | covered (M7) | 4.1.5 |
| EE-010 Automatic webhooks | covered (M7) | 4.2.8 |
| EE-011 User agents | covered | 4.1.2 |
| EE-014 to EE-017 App Sync, schedule, start-up sync, mode | covered | 4.2 |
| EE-018 Repository filter | covered | 4.3.1 |
| EE-019 Start-up enqueue | covered | 4.2.7 |
| EE-020, EE-021 Organization and repository records | covered | 4.2.3 |
| EE-022 Fork setting | covered | 4.3.3 |
| EE-023 Suspend and unsuspend | covered | 4.3.4 |
| EE-024 to EE-028 Schedulers and values | covered | 4.4.1, 4.4.2 |
| EE-029 Cron syntax and time zone | partial | 4.4.3, 4.4.4 |
| EE-030 to EE-032 Order, state, task-based fires | covered | 4.4.5, 4.4.8 |
| EE-033, EE-034 Reasons and priorities | covered | 4.6 |
| EE-035 Metric queue types | covered | 4.6 |
| EE-036 to EE-043 Webhooks | covered | 4.5 |
| EE-044 to EE-047 Queue entry, result, record, `checkedBranches` | covered | 4.7 |
| EE-048 Task queue | covered | 4.10 |
| EE-049 Purge | covered | 4.7.6 |
| EE-050 to EE-054 Queues, routing, assignments | covered | 4.8 |
| EE-055, EE-056 Worker subscription, dequeue filter | substitute | 4.8.5 |
| EE-057 Queue isolation | covered | 4.8.6 |
| EE-214 to EE-219 Remediate | substitute (class B) | 4.11 |
| EE-220 `remediate` reason | covered | 4.11.7 |

| U-item | Rule in short | Subsection |
| --- | --- | --- |
| U-01 | EE excerpt numbers win | 4.6 |
| U-02 | Numbers of ADR-021 for the 9 reasons | 4.6 |
| U-03 | GitHub event map; GitLab and Bitbucket maps in M7 | 4.5.4 |
| U-04 | One zone setting, default `UTC` | 4.4.4 |
| U-05 | `always` = enqueue again at the job end, 5 min after the last start at the earliest | 4.4.2 |
| U-06 | ALL includes `disabled` | 4.4.1 |
| U-07 | `new` = no finished job; internal; HOT selects it | 4.2.3, 4.4.1 |
| U-11 | Suspend deletes `pending` entries and skips schedules; unsuspend enqueues `unsuspend` | 4.3.4 |
| U-12 | Discovery reasons | 4.2.4 |
| U-17 | Purge scope | 4.7.6 |
| U-21 | Delete refused with `409` | 4.8.3 |
| U-22 | `locked` = delete protection; the list has `main` | 4.8.1 |
| U-23 | One claim order over the queues of a pool | 4.9.4 |
| U-24 | Queue resolved at the claim | 4.8.2 |
| U-37 | One name `forkProcessing`; unknown values stop the start | 4.3.3 |
| U-40 | OSV `remediate` scheduler; no controller | 4.11 |
| U-41 | Batch size setting, default one installation | 4.2.5 |
| U-42 | "Has Renovate" = in the database and enabled | 4.5.7 |

[Section 1.3](01-requirements.md) states the functional requirements. This table gives the requirements that each subsection meets:

| Subsection | Requirements |
| --- | --- |
| 4.1 | FR-PLAT-001 to FR-PLAT-004, FR-PLAT-007, FR-PLAT-008, FR-PLAT-010, FR-PLAT-012 |
| 4.2 | FR-PLAT-009, FR-DISC-001 to FR-DISC-004, FR-DISC-008, FR-HOOK-012 (Section 4.2.6) |
| 4.3 | FR-DISC-005 to FR-DISC-007 |
| 4.4 | FR-SCHED-001 to FR-SCHED-008, FR-SCHED-012 |
| 4.5 | FR-HOOK-001 to FR-HOOK-011, FR-HOOK-013 |
| 4.6 | FR-SCHED-009 to FR-SCHED-011 |
| 4.7 | FR-QUEUE-001 to FR-QUEUE-005, FR-QUEUE-007 |
| 4.8 | FR-QUEUE-008 to FR-QUEUE-015 |
| 4.9 | FR-DISP-001 to FR-DISP-004 |
| 4.10 | FR-QUEUE-006 |
| 4.11 | FR-SUB-001 to FR-SUB-007 |

Sources: Appendix A; Section 1.3; r1 §1.1 to §1.5, §1.22, §3.
