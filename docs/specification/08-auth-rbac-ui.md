# 8. Authentication, RBAC and Web UI

This part tells who can call Plumbline and how Plumbline checks each credential. It also tells how Plumbline decides what a caller can do, and how the Web UI works. It owns 26 EE rows (EE-167 to EE-176 and EE-178 to EE-193) and 6 undocumented items (U-32 to U-35, U-53, U-54). [Section 9.2](09-configuration.md) gives the configuration keys. [Section 11.2](11-security.md) gives the trust boundaries and the API exposure warning (EE-177).

On 2026-11-28, the owner decided that GitHub.com comes first (OD-2). The owner also decided that the API is wire-compatible with the 35 operations of the MIT OpenAPI file (OD-3). Thus, this part gives the GitHub rules in full. It marks the Bitbucket Data Center rules as milestone M7.

## 8.1 Callers and credentials

Each caller has one credential kind. Each credential kind has one use. Plumbline shares no credential between the UI, the jobs and the owner. This fixes the EE defect "one shared secret for Workers, Web UI and admins" (r1 §4).

| Caller | Listener and paths | Credential | Check | Result |
| --- | --- | --- | --- | --- |
| EE API client | `plumbline-api` port 8080: `/api`, `/system` | Server API secret (`serverApiSecret`) | Constant-time comparison | Full access (Section 8.2) |
| Plumbline automation | `plumbline-api` port 8080: `/api`, `/system`, `/plumbline` | Plumbline API key `plb_<id>_<secret>` | Hash lookup | The scopes of the key (Section 8.3) |
| Platform user (EE RBAC) | `plumbline-api` port 8080: `/api`, `/system`, `/plumbline` (only the scoped rows of Section 8.4) | GitHub personal access token (M3); Bitbucket Data Center HTTP token (M7) | Identity call, then permission calls | Allowlist, bypass list or RBAC scopes (Section 8.4) |
| Browser user | `plumbline-api` port 8080: `/ui`, `/oauth` | Session cookie, or the ID token that the Gateway forwards | Session lookup, or ID token verification | Role from the group map, plus an optional GitHub account link (Section 8.5) |
| GitHub | `plumbline-webhook` port 8080: `/webhook` | HMAC signature `X-Hub-Signature-256` | Constant-time comparison | Inbox row ([Section 4.5](04-discovery-scheduling.md)) |
| Job VM | `plumbline-api` port 8444: `/job/v1` | Job API token (one job) | Hash lookup | One repository, until the job ends plus the grace period ([Section 7.5](07-api-reporting-events.md)) |
| Job VM | `depot-http` port 8443 | None, or a placeholder token for host type `merge-confidence` | Network policy | Mirror reads ([Section 6.6](06-depot.md)); Merge Confidence pass-through (Section 6.12, ADR-024) |
| `plumbline-api` | `depot-http` port 8445 (administration) | Bearer token from a Secret | Constant-time comparison | Statistics and `purge` (I-04) |
| Prometheus | Port 9090 on each role | None | Network policy | Metrics ([Section 10.4](10-operations.md)) |
| Kubernetes | `/livez`, `/readyz`; also `/health` on `plumbline-api` and `plumbline-webhook` (EE probe path, ADR-033) | None | None | Health (Section 7.10) |

These rules apply to all credentials (design decision):

- REST paths (`/api`, `/system`, `/plumbline`) read only the `Authorization` header. They ignore all cookies. Thus, a browser cannot send a REST request with the authority of a UI session, and the REST API has no CSRF risk.
- UI paths (`/ui`, `/oauth`) read only the session cookie or the Gateway header. They ignore the `Authorization` header.
- Plumbline never trusts a user name header, for example `X-Forwarded-User`. In gateway mode, it verifies a signed ID token (ADR-012).
- The order of the checks is: route, API switch ([Section 7.1](07-api-reporting-events.md)), authentication, authorization, handler.
- A request without a credential, or with a credential that Plumbline cannot verify, gets `401` without a body (EE-106).
- A fault of the check itself, for example a database that is not reachable, is not such a credential: it gives `500` `internal` ([Section 7.2](07-api-reporting-events.md)), and the role logs the error ([Section 10.6](10-operations.md)). (Design decision, ADR-037.)
- A caller that Plumbline knows, but that does not have the grant, gets `403` with an `ErrorResponse` body (EE-106).
- No response and no log line contains a token, a secret or a database error text. The owner's prototype has the same rule for database errors (prototype:internal/httpserver/httpserver.go:L88-L89).
- The job VMs never get the server API secret, an API key, a session or the Valkey admin password (ADR-008, ADR-013).
- The REST layer maps the result of `Check` as follows: `ErrForbidden` gives `403`, `ErrUnauthenticated` gives `401` without a body (the platform refused the token at a scope refresh, Section 8.4 "Caches"), `*UnavailableError` gives `rbac-unavailable` ([Section 7.2](07-api-reporting-events.md)), and each other error gives `500` `internal`. A list filter leaves out a name without a scope. It fails the full request on `*UnavailableError` and on `ErrUnauthenticated` (Section 8.4). (Design decision, ADR-037.)
- The principal keeps the platform token only in memory, for the RBAC calls of the same request. Only the `rbac` package reads it. The string form of a principal shows only `Kind` and `Subject`. (Design decision, ADR-037.)

The code of `plumbline-api` uses one principal type for all callers. The UI and the REST handlers call the same service layer with the principal (ADR-014, EE-179).

```go
package auth

type Scope uint8

const (
	ScopeNone Scope = iota
	ScopeRepoRead
	ScopeRepoWrite
	ScopeOrgRead
	ScopeOrgWrite
)

// Grant is one static scope. Org and Repo can be "*".
type Grant struct {
	Scope Scope
	Org   string
	Repo  string // "" for an organization scope
}

type Principal struct {
	Kind      string        // "server-secret", "api-key", "platform-token", "ui-session"
	Subject   string        // audit name, never a secret
	ActorKind string        // audit_log.actor_kind of the caller (Section 8.3)
	System    bool          // System API and the admin operations of /plumbline/v1
	Grants    []Grant       // API key scopes, UI role, bypass list
	Platform  *PlatformUser // set when Plumbline resolved a platform user
	tokenSum  [32]byte      // SHA-256 of the platform token: the RBAC cache key
	token     string        // the platform token for the RBAC calls of this request; never logged, printed or cached
}

// UnavailableError: the platform did not answer an identity or permission
// lookup (429, 5xx, a rate-limit 403 or the timeout). The REST layer maps it
// to rbac-unavailable (Section 7.2, Section 8.4). No cache keeps it.
type UnavailableError struct {
	RetryAfter time.Duration // Retry-After of the platform, else 60 s
}

type Requirement struct {
	System bool    // only a System principal passes
	AnyOf  []Scope // one scope is sufficient (EE-171)
	Org    string
	Repo   string // "" for an organization operation
}

type Authenticator interface {
	AuthenticateAPI(ctx context.Context, r *http.Request) (*Principal, error) // Authorization header only
	AuthenticateUI(ctx context.Context, r *http.Request) (*Principal, *Session, error) // cookie or Gateway header only
}

type Authorizer interface {
	Check(ctx context.Context, p *Principal, req Requirement) error // nil, ErrForbidden, ErrUnauthenticated or *UnavailableError
	FilterOrgs(ctx context.Context, p *Principal, anyOf []Scope, orgs []string) ([]string, error)
	FilterRepos(ctx context.Context, p *Principal, anyOf []Scope, org string, repos []string) ([]string, error)
}
```

Sources: ADR-008; ADR-012; ADR-013; ADR-014; ADR-024; ADR-033; ADR-037; r1 §4, EE-106, EE-179; design.md Part B, C.1, C.2; OD-4; prototype:internal/httpserver/httpserver.go:L88-L89; renovate-ce-ee/docs/openapi-enterprise.yaml:L1553-L1703; Section 7.2, Section 7.10, Section 10.6.

## 8.2 EE authentication schemes

Plumbline offers the five security schemes of the MIT OpenAPI file with the same header forms (OD-3, ADR-011). The schemes use the same names in the OpenAPI file of Plumbline. Section 8.4 gives the scopes that each scheme can reach.

### `serverApiSecret` (EE-167)

| Item | Rule |
| --- | --- |
| Header | `Authorization: Bearer <secret>` or `Authorization: <secret>`. Both forms work in the `strict` and the `ee` mode (renovate-ce-ee/docs/openapi-enterprise.yaml:L1555-L1568). The scheme name `Bearer` is case-insensitive. |
| Source | The file `api.serverSecretFile` (`PLUMBLINE_API_SERVER_SECRET_FILE`). There is no environment variable that holds the value, and there is no default. |
| File format | One or two lines. Each line is one secret. Two lines let the owner rotate the secret without downtime. A final line break is not part of the secret. |
| Checks at start | Each secret must have 32 bytes or more. The values `abc123`, `renovate` and `renovate-api-secret` stop the start. `abc123` is the default of the EE chart (Renovate spec Section 7.17). `renovate` is the EE default of the webhook secret (renovate-ce-ee/docs/configuration-options.md:L156). `renovate-api-secret` is the OpenAPI example (renovate-ce-ee/docs/openapi-enterprise.yaml:L1566-L1568). |
| Comparison | `crypto/subtle.ConstantTimeCompare` against each line. The prototype uses `hmac.Equal` for the same purpose (prototype:internal/httpserver/httpserver.go:L108-L110). |
| Grant | Full access: all 35 EE operations and all operations of `/plumbline/v1`. |
| Absent file | The scheme is off. Other schemes still work. |
| Use | Only for EE clients that cannot change their credential. New automation must use an API key (Section 8.3). |

### `systemApiAllowedUser` (EE-168)

- The list is `rbac.systemAllowedUsers` (`PLUMBLINE_API_SYSTEM_ALLOWED_USERS`). It has user names, with an exact and case-sensitive match.
- Plumbline resolves the user name from the platform token (Section 8.4). A listed user gets the `system` grant: all System operations, as with the secret (renovate-ce-ee/docs/openapi-enterprise.yaml:L1569-L1589).
- The list works with or without `rbac.enabled`. It gives no RBAC scope.
- GitHub supports it from M3, and Bitbucket Data Center from M7. GitLab cannot resolve a user name from a token. Thus, GitLab deployments use the secret or API keys (r1 EE-168).
- Plumbline also maps OIDC groups to the `admin` role (Section 8.5). This is beyond parity (r1 EE-168 note).

### `rbacBypassUser` (EE-169, U-32)

- The list is `rbac.bypassUsers` (`PLUMBLINE_API_RBAC_BYPASS_USERS`), with an exact and case-sensitive match.
- A listed user gets `repo:write` and `org:write` on every organization and repository. The user gets no System access.
- The list gives its grant only with `rbac.enabled: true`. With RBAC off, a request that needs RBAC and comes with a bypass token gets `403` (renovate-ce-ee/docs/openapi-enterprise.yaml:L1590-L1612).
- `403` is the only status for this case (ADR-034). A list with an entry makes Plumbline resolve the platform user, also with RBAC off (step 5 of the check order). The user is then a known caller without a grant.
- **U-32 rule.** An empty list gives normal RBAC. A token of a user who is not on the list goes to the RBAC resolution. This is the rule of the OpenAPI file (OA:L1603). The other EE document says that only the secret works then (r1 U-32).

### `githubRoleBasedAccessControl` (EE-170 to EE-172, EE-174)

- `rbac.enabled: true` (`PLUMBLINE_SERVER_RBAC_ENABLED`) turns on the scheme. The product default is `false` (U-45, [Section 9.9](09-configuration.md)).
- The caller sends a GitHub personal access token. A fine-grained token needs the organization permission `Members: Read-only` and the repository permission `Metadata: Read-only`. A classic token needs the scopes `repo` and `read:org` (renovate-ce-ee/docs/rbac.md:L49-L89).
- A fine-grained token has one resource owner. An outside collaborator must use a classic token (renovate-ce-ee/docs/rbac.md:L51-L58).
- EE does not test other token kinds, and Plumbline does not test them (EE-174). Plumbline refuses one kind: a token with the prefix `ghs_` gets `401`. Renovate names this prefix a server-to-server token (renovate/lib/util/check-token.ts:L68-L70). Each job VM holds such an installation token. Thus, a job cannot use its token on the API (design decision).
- Section 8.4 gives the permission map.

### `bitbucketRoleBasedAccessControl` (EE-170, EE-173, M7)

- The caller sends a Bitbucket Data Center HTTP token with `Project read` and `Repository Write` (renovate-ce-ee/docs/rbac.md:L119-L122).
- For a request about more than one repository, the lowest permission applies (renovate-ce-ee/docs/openapi-enterprise.yaml:L1662-L1703).
- The platform adapter of M7 supplies the calls (ADR-017). Section 8.4 gives the map.

### Order of the checks

`AuthenticateAPI` checks the `Authorization` value in this order. The first rule that applies gives the result.

1. Remove the scheme name `Bearer` if it is there. An empty value gives `401`.
2. A value that starts with `plb_` goes to the API key check (Section 8.3).
3. A value that is equal to a server secret gives the secret principal.
4. A value that starts with `ghs_` gives `401`.
5. If `rbac.enabled` is `false`, and `rbac.systemAllowedUsers` and `rbac.bypassUsers` are both empty, the result is `401`. Plumbline then resolves no platform user.
6. Plumbline resolves the platform user (Section 8.4). If the platform refuses the token, the result is `401`.
7. Plumbline builds the principal. A user on the allowlist gets `system`. With RBAC on, the same user also gets the RBAC scopes for the scoped operations (Section 8.4). With RBAC on, a user on the bypass list gets all write scopes. With RBAC on, other users get RBAC scopes. With RBAC off, a user who is not on the allowlist gets no grant. Each request of that user gets `403` in the authorization step.

```mermaid
flowchart TD
  A["Authorization value"] --> B{"Starts with plb_ ?"}
  B -- "yes" --> K["API key check (8.3)"]
  B -- "no" --> C{"Equal to a server secret?"}
  C -- "yes" --> S["Full access"]
  C -- "no" --> D{"Starts with ghs_ ?"}
  D -- "yes" --> U["401"]
  D -- "no" --> E{"RBAC on, or a list has an entry?"}
  E -- "no" --> U
  E -- "yes" --> F["Resolve platform user (8.4)"]
  F -- "token refused" --> U
  F -- "user known" --> G["Allowlist, bypass list, RBAC scopes"]
```

Sources: ADR-011; ADR-012; ADR-017; ADR-034; ADR-037; OD-2; OD-3; r1 §4, EE-167 to EE-174, U-32, U-45; renovate-ce-ee/docs/openapi-enterprise.yaml:L1555-L1703; renovate-ce-ee/docs/rbac.md:L9-L122; renovate-ce-ee/docs/configuration-options.md:L156; Renovate spec Section 7.17; renovate/lib/util/check-token.ts:L64-L74; prototype:internal/httpserver/httpserver.go:L100-L115; Renovate spec Section 7.8.

## 8.3 Plumbline API keys

API keys are the credential for new automation. They have scopes, an expiry and an audit trail. EE has no such credential (ADR-012, P2 §7.4).

### Format and storage

| Part | Rule |
| --- | --- |
| Format | `plb_<id>_<secret>`. `<id>` is 16 lower-case hexadecimal characters (64 random bits). `<secret>` is 43 base64url characters without padding (256 random bits). |
| Example | `plb_3f9c0a7e5d1b2c48_<43 characters>` |
| Stored data | One `api_key` row ([Section 3.2](03-data-model.md)): `id`, `name`, `scopes`, `secret_hash`, `created_by`, `created_at`, `expires_at`, `last_used_at`, `revoked_at`. |
| Secret | Plumbline shows the full key one time, in the create response. It stores only the SHA-256 of `<secret>` in `secret_hash`. A 256-bit random secret needs no slow hash. (Design decision.) |
| Check | Plumbline gets the row by `<id>`. It compares the SHA-256 values with `crypto/subtle.ConstantTimeCompare`. For an unknown `<id>`, it compares against a fixed value, so the time is the same. |
| Failure | Unknown, expired or revoked key: `401`. |
| `last_used_at` | Plumbline writes it at most one time each minute for each key (initial). The limit is in the statement: `UPDATE ... SET last_used_at = now() WHERE id = $id AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`. Thus the limit applies to all replicas together. (Design decision, ADR-037.) |

### Scopes

A key has one or more scopes. The grammar is:

```text
scope      = "system" / org-scope / repo-scope
org-scope  = ( "org:read" / "org:write" ) "@" ( org / "*" )
repo-scope = ( "repo:read" / "repo:write" ) "@" ( org / "*" ) "/" ( repo / "*" )
org        = segment *( "/" segment )
repo       = segment
segment    = 1*( ALPHA / DIGIT / "-" / "_" / "." )
```

On GitHub and Bitbucket Data Center, `org` has one segment. On GitLab (M7), `org` is the full group path and can have more segments, for example `infrastructure/renovate` (ADR-032). In a `repo-scope`, the last segment is always the repository, and the segments before it are the `org`.

| Scope | Grant |
| --- | --- |
| `system` | All System operations and the administration operations of `/plumbline/v1` (Section 8.4). It gives no RBAC scope. |
| `org:read@<org>` | `org:read` on the organization |
| `org:write@<org>` | `org:write` on the organization. It also gives `repo:write` on each repository of the organization (Section 8.4). |
| `repo:read@<org>/<repo>` | `repo:read` on the repository |
| `repo:write@<org>/<repo>` | `repo:write` on the repository |

- A key never resolves platform RBAC. Its scopes are static.
- A key for an organization that Plumbline does not know grants nothing. It does not cause an error.
- A key with full access has the two scopes `system` and `org:write@*`.
- **Held scopes.** The create rule "a caller can give only scopes that it holds" uses these rules (design decision, ADR-037):
  - `system` needs the `system` grant of the caller.
  - Another scope is held when each organization and repository that it can name has a static grant of the caller with an equal or higher scope. `org:write@<org>` covers `org:read@<org>` and each `repo` scope in `<org>`. `*` is covered only by `*`.
  - The server API secret, and a caller with both `system` and `org:write@*`, hold all scopes.
  - Platform RBAC scopes do not count, because they are not static.
  - A requested scope that the caller does not hold gives `403` for the create.

### Lifetime and management

| Item | Rule |
| --- | --- |
| Default lifetime | `api.keys.defaultLifetime`, initial `2160h` (90 days) |
| Maximum lifetime | `api.keys.maxLifetime`, initial `8760h` (365 days). A key without an expiry is not possible. |
| Create | `POST /plumbline/v1/api-keys` with `name`, `scopes` and `expiresIn` ([Section 7.4](07-api-reporting-events.md)), or the API keys screen (Section 8.6). The caller needs `system`. A caller can give only scopes that it holds. The response field `secret` holds the full key `plb_<id>_<secret>`. Plumbline shows it only this one time. `name`, `expiresIn` and duplicate scopes follow the rules of [Section 7.4](07-api-reporting-events.md): `expiresIn` accepts each positive duration up to `api.keys.maxLifetime`, and a duplicate scope is removed. |
| Revoke | `DELETE /plumbline/v1/api-keys/{id}`, or the screen. The effect is immediate on each replica, because each check reads the row. An `id` that has no row gets `404` with `plumblineCode: api-key-not-found` (Section 7.4). |
| List | `GET /plumbline/v1/api-keys` returns all fields except `secret_hash`. |
| First key | The owner creates it in the UI with the `admin` role, or with the server API secret. No command-line tool is necessary. |
| Audit | Create, revoke and failed checks (key ID only, never the secret) go to the audit log (Section 3.2). Failed checks have the limit of the audit catalogue below. The catalogue gives the action names. |

### Audit catalogue

This catalogue is the full list of the actions that write an `audit_log` row (Section 3.2). No other action writes a row. `GET /plumbline/v1/audit` and the Audit screen show these rows ([Section 7.4](07-api-reporting-events.md), Section 8.6). (Design decision, ADR-011.)

Rules for the columns:

| Column | Rule |
| --- | --- |
| `actor` | The `Subject` of the principal (Section 8.1). The table after this one gives the forms. |
| `actor_kind` | The value of Section 3.2 for the caller: `server-secret`, `api-key`, `oidc`, `gateway`, `github` or `system`. |
| `action` | One name of the action table. The form is `<object>.<verb>`, in lower case with hyphens. |
| `target` | `<kind>:<name>`, or `NULL` if the action has no single object. The kinds are `api-key`, `session`, `queue`, `org`, `repo`, `package`, `depot-http` and `depot-kv`. |
| `result` | `ok`: the action ran. `denied`: the authentication or the authorization refused it. `failed`: the action started and gave an error. |
| `details` | One JSON object with only the keys of the action table. For `denied` and `failed`, it also has the key `code`, but only when the answer has a `plumblineCode`. A `401` answer has no body and thus no `code`. It never holds a token, a secret, a request body or a URL query. |

| Caller | `actor` |
| --- | --- |
| Server API secret | `server-secret` |
| API key | `api-key:<id>` |
| Platform token | `github:<user id>` |
| UI session | The `subject` of the session (Section 8.5): `oidc:<iss>#<sub>` or `github:<user id>` |
| A Plumbline role | `system:config` for the reconcile of [Section 9.6](09-configuration.md) |
| Caller that Plumbline cannot identify | `unknown`, with the `actor_kind` of the credential kind that the caller sent |

| `action` | Written at | `target` | `details` keys |
| --- | --- | --- | --- |
| `api-key.create` | `POST /plumbline/v1/api-keys`; the API keys screen | `api-key:<id>` | `name`, `scopes`, `expiresAt` |
| `api-key.revoke` | `DELETE /plumbline/v1/api-keys/{id}`; the API keys screen | `api-key:<id>` | — |
| `api-key.check-failed` | A failed check of a `plb_` value. The result is `denied`. The `actor` is `unknown` with the `actor_kind` `api-key`, for each cause. | `api-key:<id>`; `api-key:unknown` for an ID that has no row | `cause`: `unknown`, `expired`, `revoked` or `secret` |
| `session.sign-in` | The callback of the mode `oidc` or `github`; the first valid request of a `gateway` session. A sign-in that fails has the result `denied`. | `session:<subject>`, or `NULL` if no subject is known | `mode`; `cause` for `denied` |
| `session.sign-out` | Sign-out | `session:<subject>` | `mode` |
| `session.delete` | The Sessions screen | `session:<subject>` | — |
| `account.link`, `account.unlink` | The Account page | `session:<subject>` | `platformLogin` |
| `queue.create`, `queue.update`, `queue.delete` | `createWorkerQueue`, `updateWorkerQueue`, `deleteWorkerQueue`; the Queues screen; the reconcile of Section 9.6 | `queue:<name>` | The fields that changed: `description`, `locked`, `declared` |
| `assignment.set`, `assignment.clear` | `assignOrgQueue`, `clearOrgQueue`, `assignRepoQueue`, `clearRepoQueue`; the Queues screen; the reconcile of Section 9.6 | `org:<org>` or `repo:<org>/<repo>` | `queue` |
| `sync.request` | `requestAppSync` | `NULL` | — |
| `jobs.purge` | The purge task, in the transaction that deletes the entries. The `actor` is the `requestedBy` of the task payload. The `actor_kind` follows from the form of the actor in the caller table: `server-secret`, `api-key` for `api-key:<id>`, `github` for `github:<user id>`, else `system`. The payload holds only `requestedBy`, so that a plumbline-api replica of the release before can run the task (Section 3.7.5, Section 10.7.2). The API writes only `denied` and `failed` rows. A request that the API merges with a waiting task has no own row. The task writes a `failed` row only at its final failure. (Design decision.) | `NULL` | `deleted`, the number of entries |
| `job.enqueue` | `enqueueRepoJob` (System API) | `repo:<org>/<repo>` | `jobId`, `enqueueResult` |
| `package-jobs.enqueue` | `enqueueSystemPackageJobs` | `package:<datasource>/<packageName>` | `repositories`, the number of repositories |
| `depot.purge` | `POST /plumbline/v1/depot/purge`; the Rate limits and depot screen | `depot-http:<host>` | `url` without its query, or `host`; `deleted` |
| `depot.kv-purge` | `POST /plumbline/v1/depot/kv/purge` | `depot-kv:<domainId>` | `taskId` |
| `repo-cache.rollback`, `repo-cache.delete` | The two repository cache operations of Section 7.4 | `repo:<org>/<repo>` | `deletedGeneration`, or `deleted` |

- Each row of the action table is an operation that changes state and needs `system` (Section 8.4), or a sign-in event, or a key event.
- A read operation writes no row. An operation that needs only RBAC scopes writes no row.
- A System operation of the table that gets `403` writes one row with the result `denied`.
- When the platform does not answer an RBAC lookup (`rbac-unavailable`), the authorization did not decide and the action did not start: the API writes no audit row, at the authentication step and at the authorization step. (Design decision.)
- A `denied` or `failed` row has the `details` keys that Plumbline knew at the refusal or the error, and `code`. For `depot.purge`, these are `url` or `host`, and for `failed`, `deleted` with the sum of the replicas that answered. (Design decision, ADR-036.)
- The target `repo:<org>/<repo>` uses the stored `repo.full_name`, also for a `404` answer about a repository that the database has (for example `repo-cache-not-found`). When the database has no repository with this name (`404` `repo-not-installed`), the target uses the spelling of the request. A name that no `repo` row can have ([Section 3.2.4](03-data-model.md)) gives the target `NULL`. (Design decision, ADR-036.)
- Plumbline writes at most one `api-key.check-failed` row each minute for each target (initial). Thus a caller cannot fill the table with false key IDs. The limit applies to all replicas together, also for checks that run at the same time: in one READ COMMITTED transaction, Plumbline first runs `SELECT pg_advisory_xact_lock(1886151019, hashtext(<target>))` and then, as the next statement, a conditional `INSERT ... SELECT ... WHERE NOT EXISTS` for a row with the same `action` and `target` and `at > now() - interval '1 minute'`. The INSERT takes its snapshot after the lock is granted, so it sees the row of a check that committed before it. (Design decision, ADR-037.)
- Each successful call of an operation of the action table writes one `ok` row, also when the call changes nothing (for example, the same values, a clear without an assignment or the revoke of a revoked key). For `queue.*` and `assignment.*`, `details` then holds only the fields that changed, and `{}` if none changed. (Design decision, ADR-037.)
- An error after the authorization (`400`, `404` or `409`) writes one `failed` row with `code`. A `403` writes one `denied` row. Plumbline sets the target before it checks for the error, so `failed` and `denied` rows have the target. (Design decision, ADR-037.)
- The target `api-key:<id>` uses the ID of the request if an `api_key` row can have it, else `NULL`. A `denied` or `failed` row of `api-key.create` has the target `NULL`, because the key has no ID yet. (Design decision, ADR-037.)
- The target `queue:<name>` uses the name of the request if the name matches the queue name pattern ([Section 4.8](04-discovery-scheduling.md)), else `NULL`. The target `org:<org>` uses the stored organization name when the row exists, else the spelling of the request if a row can have it, else `NULL`. (Design decision, ADR-037.)
- For `queue.create` and `job.enqueue` the target is in the request body. For a denied row, Plumbline reads the body after the authorization refused the request, up to the body limit of Section 7.1. A body above the limit, or one that does not decode, gives the target NULL. (Design decision.)
- The reconcile of Section 9.6 writes a row only for an object that it changes.

Sources: ADR-011; ADR-012; ADR-032; ADR-036; ADR-037; P2 §7.4; P3 §7.6; design.md Part B, C.2 (E-04); TM-12 ([Section 11.5](11-security.md)); Section 3.2; Section 7.3; Section 7.4; Section 9.6.

## 8.4 RBAC model

### Scopes and the rule

- The scopes are `none`, `repo:read`, `repo:write`, `org:read` and `org:write` (EE-171).
- `repo:write` includes `repo:read`. `org:write` includes `org:read`.
- `org:write` on an organization includes `repo:write` on each repository of that organization. The OpenAPI text gives `repo:write` to an organization owner, and gives `org:write` only to an organization owner (renovate-ce-ee/docs/openapi-enterprise.yaml:L1643-L1661).
- Plumbline takes the highest scope of the caller on the repository and on the organization (EE-171).
- If an operation lists two scopes, one of them is sufficient (EE-171).
- RBAC never gives System access (EE-171).
- RBAC tokens work on the `API`, `Reporting` and `Jobs` operations under `/api`, and on the scoped operations of `/plumbline/v1` (renovate-ce-ee/docs/rbac.md:L32-L38).

### Grants of each principal

| Principal | `system` | Static grants | Platform RBAC |
| --- | --- | --- | --- |
| Server API secret | yes | `org:write@*` | no |
| API key | if it has `system` | its scopes | no |
| Allowlist user | yes | none | yes, if `rbac.enabled` |
| Bypass user (`rbac.enabled` only) | no | `org:write@*` | not used |
| Other platform user (`rbac.enabled` only) | no | none | yes |
| UI user | from the role | from the role | only with a GitHub account link, or in `github` sign-in mode |

An allowlist user with `rbac.enabled: true` has `system` and the platform RBAC scopes. With RBAC off, the user has `system` only. (ADR-037.)

UI roles (Section 8.5):

| Role | `system` | Static grants |
| --- | --- | --- |
| `admin` | yes | `org:write@*` |
| `operator` | no | `org:write@*` |
| `viewer` | no | `org:read@*`, `repo:read@*/*` |

### GitHub map (EE-172, U-33)

Plumbline uses the two GitHub calls that EE uses (renovate-ce-ee/docs/rbac.md:L104-L113). It sends them with the token of the caller. It never uses the App key for RBAC, because `plumbline-api` does not hold it (ADR-013).

| Purpose | GitHub call | Plumbline rule |
| --- | --- | --- |
| User of the token | `GET /user` (Renovate uses the same path, renovate/lib/modules/platform/github/user.ts:L50) | `login` and `id`. A `401` from GitHub gives `401`. |
| Organization scope | `GET /user/memberships/orgs?state=active&per_page=100` ("List organization memberships for the authenticated user") | `role` `admin` gives `org:write`. `member` and `billing_manager` give `org:read`. No active membership gives `none`. |
| Repository scope | `GET /repos/{owner}/{repo}/collaborators/{username}/permission` ("Get repository permissions for a user") | See the table below. |

Repository scope from the permission answer. GitHub gives `role_name`, which can be a custom role, and `permission` with the values `admin`, `write`, `read` and `none`. In `permission`, GitHub maps `maintain` to `write` and `triage` to `read`. The answer is the highest role from all grants: repository, teams, organization and enterprise (GitHub REST documentation, accessed 2026-11-28).

| `role_name` | Scope | Source |
| --- | --- | --- |
| `admin`, `maintain`, `write` | `repo:write` | EE map: `push`, `maintain`, `admin` (renovate-ce-ee/docs/rbac.md:L95-L104) |
| `triage` | `repo:read` | U-33 rule. `rbac.githubTriageScope: repo:write` gives the OpenAPI rule. |
| `read` | `repo:read` | EE map: `pull` |
| Other value (custom role) | From `permission`: `admin` and `write` give `repo:write`, `read` gives `repo:read`, `none` gives `none` | Design decision |

- A public repository gives `repo:read` to every caller with a valid token (EE-172). Plumbline reads the column `repo.private` for this rule ([Section 3.2](03-data-model.md)). App Sync copies the GitHub field `private` into it. A row with `private = false` needs no permission call for `repo:read`. GitHub gives `private: true` for an internal repository.
- For an internal repository, the permission answer decides. The OpenAPI file gives `repo:read` to a member of the enterprise that owns an internal repository (renovate-ce-ee/docs/openapi-enterprise.yaml:L1642). The permission answer includes enterprise grants (see above). (Inference: thus an enterprise member gets `read` on an internal repository from the answer. Not verified. A test with an internal repository of an enterprise account settles it, in M7 with the GHES and GHE.com tests of OD-2.)
- **U-33 rule.** `rbac.md` maps `triage` to `repo:read`. The OpenAPI scope text puts `Triage` under `repo:write` (renovate-ce-ee/docs/openapi-enterprise.yaml:L1648). Plumbline uses `repo:read`, the lower risk (r1 U-33).
- On GitHub, each `orgRepo` names one repository. Thus, the "lowest permission of several repositories" rule applies only to Bitbucket Data Center.

Answers of the GitHub calls that are not `200` (ADR-034):

| Answer | Call | Plumbline rule |
| --- | --- | --- |
| `401` | Each call | The request gets `401`. The refused-token cache keeps the token (see "Caches"). |
| `403` or `404` | Organization scope, repository scope | The scope is `none` for that organization or repository. This is not an error. The `rbac` cache keeps the scope. |
| `403` or `404` | `GET /user` | The request gets `401`, because Plumbline cannot resolve the user. |
| `429`, `5xx` or a timeout of 10 s (initial) | Each call | In the `strict` mode, the request gets `503` with an `ErrorResponse`, `plumblineCode: rbac-unavailable` and `Retry-After`. In the `ee` mode, it gets `500` with the EE `ErrorResponse` and the header `Retry-After`. The value is the `Retry-After` of GitHub, else `60` (initial). In both modes, no cache keeps this answer. |

- The status `503` is not in the MIT OpenAPI file. Plumbline uses it only in the `strict` mode, and the table of allowed differences in [Section 7.11](07-api-reporting-events.md) lists it. In the `ee` mode, the status `500` keeps each response inside that file (OD-3, ADR-034).
- The answer for `429`, `5xx` or a timeout also applies to `GET /user` for each platform token on a System operation. Plumbline knows if the user is on the allowlist only after `GET /user` answers. On the extension API, the status is always `503` ([Section 7.2](07-api-reporting-events.md)). No identity cache entry is removed. (ADR-037.)
- The platform lookups of one request share one budget: the identity lookup, the permission lookups and the lookups of a list filter end 25 s after the start of the request, 5 s before the write deadline of 30 s ([Section 7.1](07-api-reporting-events.md)). A lookup that the budget ends gives the answer of a timeout, with `Retry-After` `60`. No cache keeps it, and `plumbline_github_requests_total` does not count it with `code` `error`. (Design decision.)
- A `403` with the header `Retry-After` or with `x-ratelimit-remaining: 0` is a rate limit. It counts as `429` (GitHub REST documentation "Rate limits for the REST API").
- A list call can have more than one page. Plumbline follows the `Link` header for at most 10 pages (initial), thus 1,000 memberships. If more pages exist, Plumbline logs one warning and ignores the rest.
- A list filter (see "List filters") that gets `429`, `5xx` or a timeout for one item returns the same answer for the full request: `503` in the `strict` mode, `500` in the `ee` mode. It never returns a partial list without a mark.

Lookup method for the repository scope (ADR-034, spike SP-21):

- The call of the table above is the EE call. GitHub can refuse it when a user without push access asks for the own permission. (Not verified. Spike SP-21 of [Section 13.2](13-testing-milestones.md) tests it before M3.)
- If SP-21 shows such a refusal, the primary source is `GET /repos/{owner}/{repo}` with the token of the caller.
- The `permissions` object of that answer has the booleans `admin`, `maintain`, `push`, `triage` and `pull`. The highest value that is `true` gives the scope.
- `admin`, `maintain` and `push` give `repo:write`. `triage` follows the U-33 rule. `pull` gives `repo:read`. No value that is `true` gives `none`.
- The answer table above applies to both calls.
- The default is the EE call. The code has the second call behind a release constant. A release turns it on only after a record of SP-21 shows the refusal. (ADR-037.)

### Bitbucket Data Center map (EE-173, M7)

| Bitbucket permission | Scope |
| --- | --- |
| `REPO_READ` | `repo:read` |
| `REPO_WRITE`, `REPO_ADMIN` | `repo:write` |
| `PROJECT_READ` | `org:read` |
| `PROJECT_WRITE`, `PROJECT_ADMIN` | `org:write` |

The calls are "Search for repositories" and "Search for projects". For more than one repository, the lowest permission applies (r1 EE-173). The map and the rule of the lowest permission are pure functions from M3, and UT-11 tests them. The calls come in M7. (ADR-037.)

### Caches (EE-175, U-54)

| Namespace | Content | Default | Maximum | EE default |
| --- | --- | --- | --- | --- |
| `rbac` | Scope of a token on one organization or one repository | `5m` | `1h` (initial) | `5m` |
| `rbac-identity` | Platform user of a token | `1h` | `8h` (initial) | `8h` |
| Refused token (Plumbline) | A token that the platform refused | `5m` (initial) | `5m` | none |

- The caches are in the memory of each API replica. Plumbline does not share them between replicas, and it does not write them to disk.
- **U-54 rule.** The cache key is the SHA-256 of the token. Plumbline never keeps the token itself in a cache.
- **U-54 rule.** Each scope refresh calls the platform with the token. A `401` there deletes the identity entry, and the request gets `401`. Thus, a revoked token fails within the `rbac` lifetime on scoped operations.
- A System operation uses an identity entry only if the entry is younger than the `rbac` lifetime. Else Plumbline calls `GET /user` again. (Design decision: an allowlist user has full System access, so the shorter limit applies.)
- `rbac.cacheTtl` changes the lifetimes. The environment form is `PLUMBLINE_CACHE_TTL_OVERRIDES_MAP`, for example `rbac=15m,rbac-identity=1h` (EE-175). An unknown name or a value above the maximum stops the start. A value of `0s` turns that cache off: Plumbline keeps no entry, and with `rbac: 0s` each System operation calls `GET /user` again. (Design decision: as for the other `0s` durations of Section 9.2.)
- `rbac.cacheMaxEntries` limits the entries of each replica, initial `10000`. The cache removes the least recently used entry.
- The allowlist and the bypass list are configuration. A change takes effect at the rolling restart that the configuration change starts (ADR-016). In EE, a removal takes effect immediately (r1 EE-175).
- The RBAC calls use the rate limit of the user who owns the token, not the budget of the App installation. GitHub has one limit of 5,000 requests each hour for each user. All tokens and applications that act for the user share it (GitHub REST documentation "Rate limits for the REST API", accessed 2026-11-28).
- The chart has first-class values for all RBAC settings (EE-176). [Section 9.2](09-configuration.md) lists them.

### List filters (U-34, U-53)

**U-34 rule.** A list operation returns only the items that meet the scope of the operation. It never returns `403` for a partial list. A principal that has no static grant, no `system` grant and no platform RBAC gets `403` on a list operation. Each other principal gets the filtered list, which can be empty. (ADR-034, ADR-037.)

`getOrgRepos` names one organization, so the rule for a named organization below also applies to it. A caller has a scope on the organization when it meets the scope of the operation on each name (the server API secret, a static grant on `*`), has the `system` grant, has `org:write` on the organization, or has `repo:read` on one of its repositories in any state. Such a caller gets the filtered list, which can be empty after the filters `state`, `status` and `q`. Each other caller gets `403`, also when the organization has a row. Thus, the status does not show if Plumbline has the organization. (Design decision.)

| Operation | Items in the answer |
| --- | --- |
| `getOrgs` (EE-142) | Organizations where the caller has `org:write` |
| `getOrgRepos` (EE-143) | With `org:write` on the organization: all repositories. Else: the repositories where the caller has `repo:read`. |
| `systemLibYears` (EE-134) | **U-53 rule.** Only organizations where the caller has `org:write`. The sums cover only these organizations. |
| `getOrgRateLimitSnapshots` (EE-139) | Organizations where the caller has `org:read` |
| UI lists (Section 8.6) | Organizations where the caller has any scope; repositories where the caller has `repo:read` |

- The filter runs before the page cut. Thus, a page has up to `limit` accessible items, and the cursor stays opaque ([Section 7.2](07-api-reporting-events.md)).
- A caller with `system` but without RBAC scopes gets empty lists from the `/api` operations. System access does not give RBAC scopes (EE-171).
- `getOrgRepos` makes one permission call for each repository that is not in the cache. Not measured: the call count for a large organization. The coderpunch fleet has 8 repositories (context.md).
- An operation that names one organization or repository returns `403` if the caller has no scope on it. This is also true for a name that does not exist. Thus, the answer does not show if a private repository exists. (Design decision.)
- This rule is for an RBAC caller: a caller whose scope on the name comes from the platform or from a scope for one name. Such a caller never gets `404` `org-not-found`. Thus a static grant for one name (API key, UI role) on an organization or repository that has no row gives `403`, not `404` `org-not-found` or `repo-not-installed`. (ADR-037.)
- `404` `org-not-found` is only for a caller with the server API secret, or with the `system` grant on a System operation ([Section 7.2](07-api-reporting-events.md)). The same applies to a static grant on `*` of an API key or a UI role, because it passes the scope check for each name, as the server API secret does.

### Permission matrix

The table gives the grant that each operation needs. "System" means the `system` grant. "Roles" lists the UI roles that meet the grant. The server API secret meets every row. Section 7.3 owns the behavior of each operation.

| Operation | Method and path | EE schemes | Plumbline grant | Roles |
| --- | --- | --- | --- | --- |
| `getPrometheusMetrics` | `GET /metrics` | none | None; API switch and network policy (EE-113) | — |
| `requestAppSync` | `POST /system/v1/sync` | secret, allowlist | System | `admin` |
| `purgeFailedJobs` | `POST /system/v1/jobs/purge` | secret, allowlist | System | `admin` |
| `enqueueRepoJob` | `POST /system/v1/jobs/add` | secret, allowlist | System | `admin` |
| `systemPackagesGraphql` | `POST /system/v1beta1/packages/graphql` | secret, allowlist | System | `admin` |
| `enqueueSystemPackageJobs` | `POST /system/v1beta1/packages/{datasource}/{packageName}/jobs` | secret, allowlist | System | `admin` |
| `getStatus` | `GET /system/v1/status` | secret, allowlist | System | `admin` |
| `getTaskQueue` | `GET /system/v1/tasks/queue` | secret, allowlist | System | `admin` |
| `getJobQueue` | `GET /system/v1/jobs/queue` | secret, allowlist | System | `admin` |
| `downloadJobLogs` | `GET /system/v1/jobs/logs/{jobId}` | secret, allowlist | System | `admin` |
| `listWorkerQueues` | `GET /system/v1/queues` | secret, allowlist | System | `admin` |
| `createWorkerQueue` | `POST /system/v1/queues` | secret, allowlist | System | `admin` |
| `updateWorkerQueue` | `PATCH /system/v1/queues/{queueName}` | secret, allowlist | System | `admin` |
| `deleteWorkerQueue` | `DELETE /system/v1/queues/{queueName}` | secret, allowlist | System | `admin` |
| `assignOrgQueue` | `PATCH /system/v1/orgs/{org}/queue` | secret, allowlist | System | `admin` |
| `clearOrgQueue` | `DELETE /system/v1/orgs/{org}/queue` | secret, allowlist | System | `admin` |
| `assignRepoQueue` | `PATCH /system/v1/repos/{orgRepo}/queue` | secret, allowlist | System | `admin` |
| `clearRepoQueue` | `DELETE /system/v1/repos/{orgRepo}/queue` | secret, allowlist | System | `admin` |
| `enqueueRepoJobPublic` | `POST /api/v1/repos/{orgRepo}/-/jobs/run` | secret, bypass, RBAC | `repo:write` or `org:write` | `admin`, `operator` |
| `downloadJobLogsPublic` | `GET /api/v1/repos/{orgRepo}/-/jobs/{jobId}` | secret, bypass, RBAC | `repo:read` or `org:write` | all |
| `getRepoJobs` | `GET /api/v1/repos/{orgRepo}/-/jobs` | secret, bypass, RBAC | `repo:read` or `org:write` | all |
| `systemLibYears` | `GET /api/v1/orgs/-/libyears` | secret, bypass, RBAC | `org:write`, filtered (U-53) | `admin`, `operator` |
| `orgPackagesGraphql` | `POST /api/v1beta1/orgs/{org}/-/packages/graphql` | secret, bypass, RBAC | `org:write` | `admin`, `operator` |
| `repoPackagesGraphql` | `POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql` | secret, bypass, RBAC | `repo:write` (as EE, r1 EE-136) | `admin`, `operator` |
| `enqueueOrgPackageJobs` | `POST /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs` | secret, bypass, RBAC | `org:write` | `admin`, `operator` |
| `orgLibYears` | `GET /api/v1/orgs/{org}/-/libyears` | secret, bypass, RBAC | `org:write` | `admin`, `operator` |
| `getOrgRateLimitSnapshots` | `GET /api/v1/orgs/-/rate-limit` | secret, bypass, RBAC | `org:read`, filtered | all |
| `getOrgRateLimitSnapshot` | `GET /api/v1/orgs/{org}/-/rate-limit` | secret, bypass, RBAC | `org:read` | all |
| `repoLibYears` | `GET /api/v1/repos/{orgRepo}/-/libyears` | secret, bypass, RBAC | `repo:read` or `org:write` | all |
| `getOrgs` | `GET /api/v1/orgs` | secret, bypass, RBAC | `org:write`, filtered (U-34) | `admin`, `operator` |
| `getOrgRepos` | `GET /api/v1/orgs/{org}/-/repos` | secret, bypass, RBAC | `repo:read` or `org:write`, filtered | all |
| `getOrgStats` | `GET /api/v1/orgs/{org}` | secret, bypass, RBAC | `org:write` | `admin`, `operator` |
| `getPullRequests` | `GET /api/v1/repos/{orgRepo}/-/pulls` | secret, bypass, RBAC | `repo:read` or `org:write` | all |
| `getRepositoryStats` | `GET /api/v1/repos/{orgRepo}` | secret, bypass, RBAC | `repo:read` or `org:write` | all |
| `getRepositoryDashboard` | `GET /api/v1/repos/{orgRepo}/-/dashboard` | secret, bypass, RBAC | `repo:read` or `org:write` | all |

Plumbline operations. Section 7.4 owns the paths. This table owns the grants. An API key and a UI session can call them. Platform tokens can call only the scoped rows, with RBAC on. A principal of the kind `platform-token` gets `403` on each System row of this table, also an allowlist user who has `system`. It also gets `403` on the scoped rows when `rbac.enabled` is `false`. (ADR-037.)

| Operation | Plumbline grant | Roles |
| --- | --- | --- |
| `GET /plumbline/v1/openapi.yaml` | None | — |
| `GET /plumbline/v1/jobs/{jobId}` | `repo:read` or `org:write` on the repository of the job | all |
| `POST /plumbline/v1/jobs/{jobId}/cancel` | `repo:write` or `org:write` on the repository of the job | `admin`, `operator` |
| `GET /plumbline/v1/jobs/{jobId}/log/stream` | `repo:read` or `org:write` on the repository of the job | all |
| `GET /plumbline/v1/repos/{orgRepo}/-/post-run` | `repo:read` or `org:write` | all |
| `GET /plumbline/v1/pools` | System | `admin` |
| `GET /plumbline/v1/depot/stats`, `POST /plumbline/v1/depot/purge` | System | `admin` |
| `POST /plumbline/v1/depot/kv/purge` | System | `admin` |
| `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` | System | `admin` |
| `DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache` | System | `admin` |
| `GET`, `POST /plumbline/v1/api-keys`; `DELETE /plumbline/v1/api-keys/{id}` | System | `admin` |
| `GET /plumbline/v1/audit` | System | `admin` |

This part adds no operation. The table names each operation of Section 7.4. If Section 7.4 adds an operation and this table does not name it yet, the operation needs System. Thus an operation without a row fails closed. The job API on port 8444 accepts only job API tokens. No other credential works there (Section 7.5).

Sources: ADR-012; ADR-013; ADR-034; ADR-037; OD-2; OD-3; r1 EE-113 to EE-147, EE-171 to EE-176, U-33, U-34, U-53, U-54; renovate-ce-ee/docs/openapi-enterprise.yaml:L60-L1552, L1613-L1703; renovate-ce-ee/docs/rbac.md:L20-L144; renovate/lib/modules/platform/github/user.ts:L50; https://docs.github.com/en/rest/collaborators/collaborators (accessed 2026-11-28); https://docs.github.com/en/rest/orgs/members (accessed 2026-11-28); https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api (accessed 2026-11-28); Section 7.4; Renovate spec Section 7.8; context.md.

## 8.5 OIDC sign-in, sessions, gateway mode, group map, GitHub sign-in and account link

### Sign-in modes

`ui.signInModes` selects the modes. An empty list turns the UI off, so `/ui` returns `404`. This is the product default, because EE also deploys its Web UI only on request (EE-178).

| Mode | Who checks the user | Input to Plumbline | Use |
| --- | --- | --- | --- |
| `oidc` | Plumbline, with the OIDC authorization code flow and PKCE (`S256`) | Callback `/oauth/oidc/callback` | A route without the Gateway OIDC filter |
| `github` | GitHub, with the OAuth flow of the GitHub App | Callback `/oauth/github/callback` (the path of the EE example, renovate-ce-ee/docs/web-ui.md:L72-L76) | EE parity (EE-180) |
| `gateway` | The OIDC filter of Envoy Gateway | The ID token in the header `ui.gateway.idTokenHeader` | coderpunch (Q15) |

- `gateway` must be the only mode in the list. `oidc` and `github` can be in the list together. The sign-in page then shows two buttons.
- Plumbline has no `noauth` mode. The `gateway` mode replaces it (EE-181, ADR-012).

### Mode `oidc`

1. `GET /ui/sign-in` shows the button.
2. `GET /oauth/oidc/start?return=<path>` makes a random `state` (128 bits), a random `nonce` (128 bits) and a PKCE verifier (32 random bytes). It stores them in the cookie `__Host-plb_auth` (Section 8.7). Then it redirects to the authorization endpoint with `response_type=code`, the scopes `ui.oidc.scopes` and `code_challenge_method=S256`.
3. `GET /oauth/oidc/callback` compares `state` in constant time. It exchanges the code with the PKCE verifier and the client secret `ui.oidc.clientSecretFile`.
4. Plumbline verifies the ID token: the signature against the JWKS of the issuer, `iss` equal to `ui.oidc.issuerUrl`, `aud` with `ui.oidc.clientId`, `exp`, and `nonce`.
5. Plumbline reads the claims `sub`, `preferred_username` and `ui.oidc.groupsClaim`. It makes a new session (new ID) and deletes `__Host-plb_auth`.
6. It redirects to the `return` path. Only a relative path under `/ui/` is valid. Any other value gives `/ui/`. This prevents an open redirect.

Rules:

- Plumbline gets the endpoints and the JWKS through OIDC discovery of `ui.oidc.issuerUrl` (`go-oidc`, ADR-002). It gets the JWKS again when a token has an unknown key ID.
- The groups come only from the sign-in. A group change takes effect at the next sign-in, at the latest after `ui.sessionAge`. An `admin` can delete a session immediately (Section 8.6, Sessions screen).
- Sign-out deletes the session. Then Plumbline redirects to the `end_session_endpoint` of the discovery document, if there is one, with `client_id` and `post_logout_redirect_uri`.

### Mode `gateway`

The Envoy Gateway SecurityPolicy has an OIDC filter with `forwardIDToken`. The filter "drops a client-supplied header and sets it from the validated session" (h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L51-L52, L74-L77). The Envoy Gateway API v1.10.0 has the field `forwardIDToken.header`. For a header other than `Authorization`, Envoy sends the raw token value, and Envoy owns the header (envoyproxy/gateway@v1.10.0:api/v1alpha1/oidc_types.go:L122-L134, accessed 2026-11-28). The Loki route removes this header before Loki (h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/httproute.yaml:L54-L60). The Plumbline route must keep it, because Plumbline verifies the token. [Section 12.5](12-h3xinfra-deployment.md) gives the route.

For each request under `/ui`, Plumbline does these checks:

| Check | Rule |
| --- | --- |
| Header | `ui.gateway.idTokenHeader`, default `X-Oidc-Id-Token` (the h3xinfra value, h3xinfra-private:terraform/charts/h3xinfra-logging-post/values.yaml:L87-L89) |
| Signature | JWKS from OIDC discovery of `ui.gateway.issuerUrl`; algorithm in `ui.gateway.signingAlgorithms`, initial `[RS256]`. The h3xinfra Keycloak Terraform sets no signature algorithm, so the realm default applies (h3xinfra:playbooks/10-keycloak/terraform). (Inference: the default is `RS256`. Not verified on the live realm. The M4 gateway test reads the `alg` header of a real ID token.) |
| Issuer | `iss` equal to `ui.gateway.issuerUrl` |
| Audience | `aud` contains `ui.gateway.audience`, the client ID of the Gateway OIDC filter |
| Time | `exp` and `nbf` with the clock skew `ui.gateway.clockSkew`, initial `60s` |
| Result | Valid: the principal of the claims. Not there or not valid: `401` page with a reload link. The Gateway then signs the user in again. |

- Plumbline makes a `ui_session` row for the pair (`iss`, `sub`) at the first valid request. It sets its own session cookie, because the CSRF token comes from the session (Section 8.7).
- Each request must also carry a valid ID token for the same `iss` and `sub`. If the subject changes, Plumbline deletes the session and makes a new one.
- The role comes from the groups of the token of each request. Thus, a group change takes effect at the next token from the Gateway.
- Sign-out deletes the session. Then Plumbline redirects to `ui.gateway.signOutPath`, default `/oauth2/sign_out`, the logout path of the h3xinfra Envoy filter (h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L72-L73). The Envoy Gateway default is `/logout` (oidc_types.go:L96-L99). A deployment without the h3xinfra value must set `ui.gateway.signOutPath`.
- The Gateway also checks the group `k8s-admins` before a request reaches Plumbline (Q15). Plumbline still maps the groups. Thus, a route without the group check gives no access by itself. (Design decision.)
- The ID token is a bearer credential for its lifetime. Network policy lets only Envoy and named in-cluster clients reach port 8080 (Section 8.8).

### Group map

- `rbac.oidcGroups` maps a group name to a role: `admin`, `operator` or `viewer` (Section 8.4). The map applies to the `oidc` and the `gateway` modes.
- The claim is `ui.oidc.groupsClaim` (for `gateway`: `ui.gateway.groupsClaim`), default `groups`. The h3xinfra Keycloak mapper writes the claim `groups` with `full_path = false`, so the values are plain names such as `k8s-admins` (h3xinfra:playbooks/10-keycloak/terraform/clients.tf:L28-L40).
- If a user has more than one mapped group, the highest role applies: `admin`, then `operator`, then `viewer`.
- A user without a mapped group has no role. The UI then shows only the Account page, unless a GitHub account link gives scopes.
- coderpunch: `k8s-admins: admin` (ADR-012, C.5). The group `k8s-viewers` exists in Keycloak (h3xinfra-private:EXPOSURE_MATRIX.md:L51). It can map to `viewer` only if the Gateway route also allows it.

### Mode `github` (EE-180)

- Plumbline uses the OAuth flow of the GitHub App with `ui.github.clientId` and `ui.github.clientSecretFile`. The Client ID is not the App ID (renovate-ce-ee/docs/web-ui.md:L64-L71).
- The redirect URI is `ui.github.redirectUri`. The default is `<ui.publicUrl>/oauth/github/callback`. The EE rule applies: set it if the App has more than one callback URL (renovate-ce-ee/docs/web-ui.md:L72-L76).
- The callback checks `state` in constant time, as in mode `oidc`.
- Plumbline stores the user token encrypted in the session with AES-256-GCM and the key `PLUMBLINE_ENCRYPTION_KEY_FILE`. It never sends the token to the browser. It uses the token only for the RBAC calls of Section 8.4.
- A GitHub App user access token expires after 8 hours, unless the App owner turned the expiry off (GitHub documentation "Refreshing user access tokens", accessed 2026-11-28). Plumbline does not keep the refresh token (design decision). Thus, a `github` session ends at the expiry of the user token if that comes before `created_at` + `ui.sessionAge`. The token answer gives the expiry in `expires_in`, if the App uses the expiry.
- **U-35 rule.** In the UI, a GitHub user gets the scopes of the GitHub map also when `rbac.enabled` is `false`. `rbac.enabled` turns on only platform tokens on the REST API. The allowlist gives `system`, and the bypass list gives `org:write@*`, also in the UI.
- GHES uses `platform.endpoint` for the OAuth endpoints (M7, ADR-017).

### GitHub account link (modes `oidc` and `gateway`)

- The Account page shows "Link GitHub account" if `ui.github.clientId` has a value.
- The link uses the same OAuth flow as mode `github`. Plumbline stores the token encrypted in the current session.
- The scopes of the user are then the highest of the role grants and the GitHub map, for each organization and repository.
- The link ends with the session, or at the expiry of the user token if that comes first. "Unlink" deletes the stored token immediately.

### Sessions (U-35)

**U-35 rule.** Sessions are rows of `ui_session` in PostgreSQL. The default lifetime is 12 hours. The UI uses the service layer with the identity of the user, never with the server API secret (r1 U-35). [Section 3.2](03-data-model.md) owns the DDL. The row has these columns:

| Column | Content |
| --- | --- |
| `id_hash` | HMAC-SHA-256 of the cookie value with the key `PLUMBLINE_SESSION_KEY_FILE` |
| `mode` | The sign-in mode of the session: `oidc`, `gateway` or `github`. The column has a `CHECK` on these three values. API keys never make a session. The subject prefix `oidc:` is the same for `oidc` and `gateway`, so the audit log and the Sessions screen read the mode from this column. |
| `subject` | `oidc:<iss>#<sub>` for the modes `oidc` and `gateway`; `github:<user id>` for the mode `github` |
| `display_name` | `preferred_username` or the GitHub user name |
| `groups` | The groups of the ID token at sign-in (`gateway`: of the last request) |
| `roles` | The mapped roles. The highest role applies (Section 8.4). |
| `platform_login`, `platform_token_enc` | The GitHub user name and the user token, encrypted with AES-256-GCM, if the session has a GitHub token |
| `csrf_hash` | SHA-256 of the CSRF token of the session (Section 8.7) |
| `created_at`, `last_seen_at`, `expires_at` | `expires_at` = `created_at` + `ui.sessionAge`. A `github` session can end earlier, at the expiry of its user token (mode `github` above). Plumbline writes `last_seen_at` at most one time each minute (initial). |

- `ui.sessionAge` (`PLUMBLINE_UI_SESSION_AGE_OVERRIDE`) is a Go duration from `15m` to `24h` (initial range). EE uses `0` for "disabled" and has no documented lifetime for it (r1 EE-192). Plumbline has no `0` value.
- The lifetime is absolute. Use of the session does not make it longer.
- The task `session-expire` of `plumbline-api` deletes expired rows each day ([Section 3.6.2](03-data-model.md), [Section 4.10](04-discovery-scheduling.md)). The controller cannot read `ui_session`. The `history-cleanup` task of the controller only inserts the `session-expire` task.
- A new `PLUMBLINE_SESSION_KEY_FILE` ends all sessions, because no stored `id_hash` matches.
- The file `ui.encryptionKeyFile` can have two lines (ADR-034). Line 1 encrypts. Both lines decrypt. This is the two-line pattern of the server API secret file (Section 8.2).
- To change the encryption key, put the new key in line 1 and the old key in line 2. Remove line 2 after the maximum session age of `24h`.
- If no line decrypts a stored user token, Plumbline deletes the token. The account link ends, and a `github` session ends.
- The audit log gets: sign-in (success or failure, mode, subject), sign-out, account link and unlink, and each session that an `admin` deletes. It never gets a token.

Sources: ADR-002; ADR-012; ADR-014; ADR-017; ADR-034; Q15; r1 EE-168, EE-178, EE-180, EE-181, EE-192, U-35; design.md C.5; P1 §7.6; P2 §7.10; renovate-ce-ee/docs/web-ui.md:L16-L87; h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L51-L82; h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/httproute.yaml:L54-L60; h3xinfra-private:terraform/charts/h3xinfra-logging-post/values.yaml:L80-L89; h3xinfra:playbooks/10-keycloak/terraform/clients.tf:L28-L40; h3xinfra-private:EXPOSURE_MATRIX.md:L51; https://raw.githubusercontent.com/envoyproxy/gateway/v1.10.0/api/v1alpha1/oidc_types.go (accessed 2026-11-28); https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens (accessed 2026-11-28); https://openid.net/specs/openid-connect-rpinitiated-1_0.html (accessed 2026-11-28); RFC 7636 Section 4.1.

## 8.6 Web UI

### Technology (ADR-014, EE-178, EE-179)

- `plumbline-api` serves the UI under `/ui`. Go `html/template` renders the pages on the server.
- Small TypeScript modules add the live log, the Dependency Dashboard selection and the theme toggle. CI compiles them with pinned tools. The binary embeds the output with Go `embed`. The pages that only show data work without JavaScript. (Design decision.)
- The UI loads nothing from a CDN, and the browser does not transpile code. The mogenius UI loads Tailwind and Babel from CDNs and transpiles JSX in the browser (r4 §2.9). Plumbline does not take this approach.
- Static files have a content hash in the name, for example `/ui/static/app.3f9c0a7e.js`. They get `Cache-Control: public, max-age=31536000, immutable`.
- The UI handlers call the service layer in the same process with the session principal (EE-179). There is no backend address and no backend secret.
- Version 1 has no separate UI role (design decision, ADR-034). The role `api` always serves `/ui`. A later version can add a separate UI role with its own design.
- Probes: `/readyz` and `/livez` on port 8080 (EE-193). The chart Service is the Service of `plumbline-api` ([Section 10.9](10-operations.md)).

### Screens

All screens show only what the principal can access (EE-191). The server checks each grant. A hidden button is not the control.

| Screen | Path | Content | Actions (grant) | EE rows |
| --- | --- | --- | --- | --- |
| Sign-in | `/ui/sign-in` | One button for each mode; footer with the Plumbline version and the CLI version of the default pool. Mode `gateway` has no sign-in page. | Sign in | EE-180, EE-182 |
| Organizations | `/ui/` | Accessible organizations: name, install date, state, status counts, link to the platform | — | EE-183, EE-191 |
| Repositories | `/ui/orgs/{org}` | Accessible repositories: name, installed at, status, effective queue, last job, link to the platform; filters by status and name | — | EE-184, EE-191 |
| Jobs | `/ui/repos/{orgRepo}/-/jobs` | Job ID, status, reason, time added, time completed; `ui.pageSize` rows on each page | `Run job`, reason `web-ui` (`repo:write` or `org:write`; only with `ui.enableRunJob`) | EE-185, EE-186 |
| Job log | `/ui/repos/{orgRepo}/-/jobs/{jobId}` | Log viewer; live view for an active job; outcome, artifact errors | Download (`repo:read` or `org:write`); Cancel (`repo:write` or `org:write`) | EE-187 |
| Dependency Dashboard | `/ui/repos/{orgRepo}/-/dashboard` | The 11 lists of the last report ([Section 7.6](07-api-reporting-events.md)), with a checkbox for each entry | `Create/Rebase` (`repo:write` or `org:write`) | EE-188 |
| Pull requests | `/ui/repos/{orgRepo}/-/pulls` | Pull request report | — | EE-145, EE-153 |
| LibYears | `/ui/repos/{orgRepo}/-/libyears`, `/ui/orgs/{org}/-/libyears` | Repository and organization LibYears | — | EE-138, EE-141 |
| Organization report | `/ui/orgs/{org}/-/report` | Status counts and pull request counts (`org:write`) | — | EE-144, EE-151 |
| Packages (M5) | `/ui/packages` | `searchPackages` and `searchUsages` | Run for the repositories that use a package (System, or `org:write` for one organization) | EE-158, EE-159, EE-165 |
| Queues and pools | `/ui/admin/queues` | Worker queues, counts, assignments, pools, caps, the `declared` flag, the configuration check state of each pool ([Section 5.16](05-execution.md)) | Queue create, change and delete; queue assignment and clear (System; not for declared objects, [Section 9.6](09-configuration.md)) | EE-050 to EE-054, EE-123 to EE-130 |
| Rate limits and depot | `/ui/admin/limits` | GitHub snapshots and dispatch holds; depot hit ratios | Depot `purge` (System) | EE-139, EE-140 |
| API keys | `/ui/admin/api-keys` | Keys without secrets | Create (shows the key one time), revoke (System) | — |
| Sessions | `/ui/admin/sessions` | Active sessions: subject, mode, created, last seen | Delete (System) | — |
| Audit | `/ui/admin/audit` | Audit log | — (System) | — |
| Account | `/ui/account` | Subject, role, groups, GitHub account link | Link, unlink, sign out | — |
| About | `/ui/about` | Plumbline version, CLI version and job image digest of each pool, license notices (MIT; AGPL-3.0 of the CLI, ADR-018), CLI documentation links | — | EE-190 |

The Packages, Queues, Rate limits, API keys, Sessions and Audit screens need the `system` grant, except the per-organization rows that the grant column names.

### Settings (EE-192)

| EE variable | Plumbline key | Default |
| --- | --- | --- |
| `MEND_RNV_SESSION_AGE_OVERRIDE` | `ui.sessionAge` | `12h` |
| `MEND_RNV_PAGE_SIZE` | `ui.pageSize` | `20` |
| `MEND_RNV_UI_ENABLE_RUN_JOB` | `ui.enableRunJob` | `true` |
| `MEND_RNV_CSP_FORM_ACTION` | `ui.csp.formAction` | `'self'` |
| `MEND_RNV_CSP_CONNECT_SRC` | `ui.csp.connectSrc` | `'self'` |
| `MEND_RNV_CSP_IMG_SRC` | `ui.csp.imgSrc` | `'self' data: https:` |
| `MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS` | `ui.enableAlternativeAvatars` | `false` (U-45) |
| `MEND_RNV_HTTPS_ENABLED`, `MEND_RNV_CERT_FILE`, `MEND_RNV_KEY_FILE`, `MEND_RNV_LISTEN_ADDR` | `server.httpsConfigFile`, `server.httpPort` (the listener of `plumbline-api`) | Section 9.2 |
| `MEND_RNV_BACKEND_ADDR`, `MEND_RNV_BACKEND_SECRET`, `MEND_RNV_CLIENT_CA_CERT` | Not applicable: no backend connection | — |
| `LOG_LEVEL` | `PLUMBLINE_LOG_LEVEL` | `info` |

The defaults are the EE defaults, except the session age. Section 9.4 gives the full map.

### Job log viewer and live log (EE-187)

Finished job:

- The viewer reads the log of record of the job, as JSON Lines ([Section 5.11](05-execution.md), ADR-023). It loads pages of 5000 lines (initial).
- It highlights the syntax of the extended JSON context of each line. It has `Collapse all` and a selector for the minimum log level. The level filter runs on the server.
- Download returns the full file, the same content as `downloadJobLogsPublic` (EE-132).
- An expired log shows the message `log expired` (U-27, [Section 3.5](03-data-model.md)).

Active job:

- The source is the `job_log_chunk` rows. The controller writes them within approximately 1 second (ADR-023).
- The endpoint is `GET /ui/repos/{orgRepo}/-/jobs/{jobId}/log/stream` with `Content-Type: text/event-stream`. It has the same events as the Plumbline operation `GET /plumbline/v1/jobs/{jobId}/log/stream` (Section 7.4).

| Event | Content |
| --- | --- |
| `log` | `id: <chunk seq>:<line number in the chunk>`, `data:` one JSON log line |
| `end` | `data:` the job ID and the status of the job; the server then closes the stream |
| comment `: keep-alive` | Each 15 seconds (initial) |

- The browser sends `Last-Event-ID` after a reconnect. The server continues after that line.
- The server closes a stream after 4 minutes (initial). The browser `EventSource` then connects again. This keeps the stream below the request timeout of 300 s of the Gateway route ([Section 12.5](12-h3xinfra-deployment.md), ADR-034).
- The viewer inserts each line as a text node. It never uses `innerHTML` (Section 8.7).
- The lines are as the CLI and the controller redacted them (ADR-023). The UI adds no secret.

### Dependency Dashboard action (EE-188)

- The lists come from the last report of the repository (Section 7.6). Each entry has a branch name.
- `Create/Rebase` sends the selected branch names as `checkedBranches` (EE-047). It uses the enqueue path of `enqueueRepoJobPublic` with the reason `web-ui` (r1 EE-186).
- The page shows the enqueue result `inserted`, `updated` or `unchanged` (EE-045).
- `Run job` uses the same path without `checkedBranches`.

### Dark and light mode (EE-189)

- The default follows the browser setting `prefers-color-scheme`.
- The toggle has three values: `light`, `dark` and `system`. The browser local storage keeps the choice under the key `plumbline-theme`.
- A small script file in the page head reads the key before the first paint. CSS custom properties hold the colors of the two themes. All pages support both themes.
- If local storage is not available, the UI uses `system` and shows no error.

### CLI documentation (EE-190, partial)

- The About page links to the documentation of each pinned CLI version. The link template is `ui.cliDocsUrlTemplate`. The default is `https://github.com/renovatebot/renovate/tree/{version}/docs/usage`.
- Plumbline does not embed the CLI documentation. The documentation is in the AGPL-3.0 repository (ADR-018). Thus, EE-190 is partial.
- The release tags of the CLI are the plain version, for example `45.3.2`, without a `v` prefix. Only tags up to `v11.35.4` have the prefix. The URL `https://github.com/renovatebot/renovate/tree/45.3.2/docs/usage` answers `200`, and the `v45.3.2` form answers `404` (`git ls-remote --tags` and `curl`, 2026-11-28). Thus `{version}` is the value of the label `plumbline.h3x.cat/renovate-version` of the job image ([Section 5.3](05-execution.md)).

Sources: ADR-012; ADR-014; ADR-018; ADR-023; ADR-025; ADR-034; r1 EE-045, EE-047, EE-132, EE-178 to EE-193, U-27, U-45; r4 §2.9; P1 §7.7; P2 §7.9, §7.10; P3 §7.7; renovate-ce-ee/docs/web-ui.md:L1-L191; Renovate spec Section 7.9; `git ls-remote --tags https://github.com/renovatebot/renovate` (2026-11-28).

## 8.7 UI security: CSP, CSRF and cookies

### Cookies

| Cookie | Content | Attributes | Lifetime |
| --- | --- | --- | --- |
| `__Host-plb_session` | 32 random bytes, base64url | `Secure; HttpOnly; SameSite=Lax; Path=/` | Until `expires_at` of the session |
| `__Host-plb_auth` | `state`, `nonce`, PKCE verifier and return path, encrypted with AES-256-GCM (`PLUMBLINE_ENCRYPTION_KEY_FILE`) | `Secure; HttpOnly; SameSite=Lax; Path=/` | `Max-Age=600`; deleted at the callback |

- A cookie name with the prefix `__Host-` must have `Secure`, must have no `Domain`, and must have `Path=/`. The browser then sends it only to the host that set it (MDN `Set-Cookie`, accessed 2026-11-28).
- `SameSite=Lax` sends the cookie on a cross-site top-level navigation with a safe method, but not on a cross-site `POST` (MDN `Set-Cookie`). The callback from the identity provider is such a navigation, because Plumbline uses the default response mode `query` of the code flow (a `GET` redirect). The response mode `form_post` is a cross-site `POST`, so Plumbline does not use it. With `Strict`, the browser does not send the cookie on the callback, and the sign-in fails.
- `ui.publicUrl` must start with `https://`. Only `PLUMBLINE_DEV_MODE=true` allows `http://`.
- Plumbline makes a new session ID at each sign-in. This prevents session fixation.

### CSRF

- The CSRF token of a session is `base64url(HMAC-SHA-256(session key, "csrf:" + cookie value))`. Plumbline computes it again for each request. The token changes with each new session.
- `ui_session.csrf_hash` holds the SHA-256 of the token. The check compares the SHA-256 of the sent token with `csrf_hash`.
- Each form has the token in the hidden field `_csrf`. The TypeScript modules send it in the header `X-CSRF-Token`. They read it from `<meta name="csrf-token">`.
- Plumbline checks the token in constant time on each `POST`, `PUT`, `PATCH` and `DELETE` under `/ui` and `/oauth`. A wrong or absent token gives `403`.
- Plumbline also refuses such a request if `Sec-Fetch-Site` is `cross-site`, or if `Origin` is there and differs from the origin of `ui.publicUrl`.
- `GET` and `HEAD` never change state. Sign-out is a `POST`.
- The REST API ignores cookies (Section 8.1). Thus, it needs no CSRF token.

### Content Security Policy

Each UI response has this header. The three values in angle brackets come from `ui.csp` (EE-192):

```text
Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self';
  img-src <ui.csp.imgSrc>; connect-src <ui.csp.connectSrc>; font-src 'self';
  form-action <ui.csp.formAction>; frame-ancestors 'none'; base-uri 'none'; object-src 'none'
```

- The server adds origins after the value of `ui.csp.formAction` (ADR-034). It adds the origin of the `end_session_endpoint` of the identity provider. It also adds the origin of `ui.gateway.signOutPath` if that value is an absolute URL.
- In the mode `gateway`, the `end_session_endpoint` comes from the discovery document of `ui.gateway.issuerUrl`. The Envoy logout path redirects to it.
- The reason: sign-out is a form `POST`, and its answer redirects to the identity provider. Chromium applies `form-action` also to the redirects of a form submission. (Inference. Test KT-05 of [Section 13.2](13-testing-milestones.md) checks the sign-out in the browser.)
- The sign-in buttons and the "Link GitHub account" control are `GET` links, not forms. Thus `form-action` does not apply to the sign-in redirects.
- The UI has no inline script, no inline style attribute and no `eval`.
- The start check refuses a `ui.csp` value with `*`, `'unsafe-inline'`, `'unsafe-eval'` or a character outside the CSP source grammar.
- The EE default `img-src 'self' data: https:` allows avatar images from the platform. With `ui.enableAlternativeAvatars: true`, the UI shows generated initials and loads no image from another host (EE-192).

### Other headers and rules

| Rule | Value |
| --- | --- |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `same-origin` |
| `Cross-Origin-Opener-Policy` | `same-origin` |
| `Cache-Control` on pages with user data | `no-store` |
| `Strict-Transport-Security` | `max-age=31536000` (initial), only if `ui.publicUrl` starts with `https://` |
| Output | `html/template` escapes by context. Log lines and report data go into text nodes only. |
| Errors | The UI shows an error ID, never a stack trace, a database error or a token. |
| Redirects | Only relative paths under `/ui/` (Section 8.5). |

Sources: ADR-012; ADR-014; ADR-034; r1 EE-192; https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie (accessed 2026-11-28); renovate-ce-ee/docs/web-ui.md:L118-L138; prototype:internal/httpserver/httpserver.go:L88-L89.

## 8.8 Exposure (Q15)

The owner did not change the default of Q15 on 2026-11-28 (owner-decisions.md). Thus, the UI uses an internet route behind the Envoy Gateway OIDC filter with the `k8s-admins` gate. Machine API clients use only the cluster or the LAN. The owner can change this default.

| Path | Backend | Exposure | Authentication |
| --- | --- | --- | --- |
| `/webhook` | `plumbline-webhook` | Internet route | HMAC ([Section 4.5](04-discovery-scheduling.md)) |
| `/ui`, `/oauth/github/*` | `plumbline-api` port 8080 | Internet route, Gateway OIDC filter and `k8s-admins` | Mode `gateway` (Section 8.5) |
| `/oauth2/callback`, `/oauth2/sign_out` | The Envoy OIDC filter | Internet route | Envoy (h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L72-L73) |
| `/api`, `/system`, `/plumbline`, `/metrics`, `/health` | `plumbline-api` port 8080 | Cluster Service; a LAN route only if the owner adds one | Section 8.2, Section 8.3 |
| `/job/v1` | `plumbline-api` port 8444 | `plumbline-jobs` only | Job API token ([Section 7.5](07-api-reporting-events.md)) |
| `/metrics` on port 9090 | Each role | Prometheus only | None |

- The internet route must not match `/api`, `/system` or `/plumbline`. The API can show the names of private repositories (EE-177, [Section 11.2](11-security.md)).
- The Plumbline paths `/oauth/...` and the Envoy paths `/oauth2/...` do not overlap.
- A LAN route for the machine API can follow the `k8s-mcp` pattern: LAN or pod CIDR, plus a Gateway JWT check (h3xinfra-private:EXPOSURE_MATRIX.md:L51). This is an option for the owner.
- The network policy of `plumbline-api` accepts port 8080 only from Envoy Gateway and named in-cluster clients ([Section 12.4](12-h3xinfra-deployment.md)).
- Section 12.5 gives the HTTPRoute, the SecurityPolicy, the Keycloak client and the `EXPOSURE_MATRIX.md` row.

Sources: Q15; owner-decisions.md; ADR-012; ADR-020; r1 EE-177; design.md C.2; P2 §5.8; h3xinfra-private:EXPOSURE_MATRIX.md:L36, L51; h3xinfra-private:terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L65-L82.

## 8.9 Parity trace for this part

EE rows that this part owns:

| EE row | Plumbline rule | Section | Milestone | Requirements |
| --- | --- | --- | --- | --- |
| EE-167 Server API secret | From a file, no default, 32 bytes or more, public defaults refused, constant time, one or two lines | 8.2 | M1 | FR-AUTH-001, FR-AUTH-002 |
| EE-168 System API allowlist | `rbac.systemAllowedUsers`; plus the OIDC group map | 8.2, 8.5 | M3 | FR-AUTH-003, FR-UI-006 |
| EE-169 RBAC bypass users | `rbac.bypassUsers`; needs RBAC; U-32 | 8.2 | M3 | FR-AUTH-004 |
| EE-170 RBAC switch and platforms | `rbac.enabled`; GitHub in M3, Bitbucket Data Center in M7 | 8.2 | M3, M7 | FR-AUTH-005 |
| EE-171 RBAC scopes and rule | Same scopes; highest scope; one listed scope is sufficient | 8.4 | M3 | FR-AUTH-006 |
| EE-172 GitHub permission map | EE map; `triage` = `repo:read` (U-33) | 8.4 | M3 | FR-AUTH-007 |
| EE-173 Bitbucket DC permission map | EE map; lowest permission over several repositories | 8.4 | M7 | FR-AUTH-008 |
| EE-174 Token types | Fine-grained and classic tokens; `ghs_` refused | 8.2 | M3 | FR-AUTH-009 |
| EE-175 RBAC caches | Token-hash key; `rbac` 5 min; identity 1 h; override map | 8.4 | M3 | FR-AUTH-010 |
| EE-176 Chart gap for RBAC variables | First-class keys and chart values | 8.4, [Section 9.2](09-configuration.md) | M3 | FR-AUTH-012 |
| EE-178 Web UI component | Embedded in `plumbline-api`; no separate UI Deployment in version 1 (ADR-034) | 8.6 | M4 | FR-UI-001 |
| EE-179 Backend connection | Substitute: in-process calls with the user identity; no server API secret in the UI | 8.6 | M4 | FR-UI-002 |
| EE-180 Native GitHub sign-in | Mode `github`; plus OIDC | 8.5 | M4 | FR-UI-003 |
| EE-181 `noauth` mode | Substitute: mode `gateway` with ID token verification | 8.5 | M4 | FR-UI-005 |
| EE-182 Sign-in page | Buttons and version footer | 8.6 | M4 | FR-UI-007 |
| EE-183 Organization list | Accessible organizations | 8.6 | M4 | FR-UI-007 |
| EE-184 Repository list | Accessible repositories | 8.6 | M4 | FR-UI-007 |
| EE-185 Job history | Columns of EE; `ui.pageSize` | 8.6 | M4 | FR-UI-007 |
| EE-186 Run job action | Reason `web-ui`; `ui.enableRunJob` | 8.6 | M4 | FR-UI-007, FR-UI-008 |
| EE-187 Job log viewer | EE functions plus the live view | 8.6 | M4 | FR-UI-007, FR-UI-009 |
| EE-188 Dependency Dashboard tab | `Create/Rebase` sends `checkedBranches` | 8.6 | M4 | FR-UI-007, FR-UI-008 |
| EE-189 Dark and light mode | Local storage key `plumbline-theme` | 8.6 | M4 | FR-UI-010 |
| EE-190 CLI documentation | Partial: a link to the pinned version, not embedded | 8.6 | M4 | FR-UI-011 |
| EE-191 Access by RBAC | Server checks on each screen and action | 8.6 | M4 | FR-UI-012 |
| EE-192 Web UI settings | `ui.*` keys with the EE defaults; `PLUMBLINE_UI_*` names | 8.6, Section 9.2 | M4 | FR-UI-013 |
| EE-193 Web UI probes and Service | `/readyz`, `/livez` on port 8080 | 8.6 | M4 | FR-UI-014 |

Undocumented items that this part owns:

| U | Rule | Section | Requirements |
| --- | --- | --- | --- |
| U-32 | An empty bypass list gives normal RBAC (OpenAPI rule) | 8.2 | FR-AUTH-004 |
| U-33 | `triage` gives `repo:read`; `rbac.githubTriageScope: repo:write` gives the OpenAPI rule | 8.4 | FR-AUTH-007 |
| U-34 | Lists filter to accessible items; never `403` for a partial list | 8.4 | FR-AUTH-011 |
| U-35 | Sessions in PostgreSQL, 12 h default, in-process calls with the user identity; the UI does not need `rbac.enabled` | 8.5 | FR-UI-002, FR-UI-004 |
| U-53 | System LibYears covers only organizations where the caller has `org:write` | 8.4 | FR-AUTH-011 |
| U-54 | Cache key is the SHA-256 of the token; identity lifetime 1 h; each scope refresh uses the token | 8.4 | FR-AUTH-010 |

This part also meets these requirements:

- FR-AUTH-013: API keys (Section 8.3).
- FR-UI-015: CSP, CSRF and no CDN (Section 8.7).
- NFR-SEC-004: no shared admin secret (Section 8.1).

[Section 1.3](01-requirements.md) gives the requirements. [Appendix A](appendix-a-ee-parity.md) gives the full parity map.

Sources: design.md Part D.2, D.3, E; r1 EE-167 to EE-193, U-32 to U-35, U-53, U-54; Section 1.3, Section 1.4.
