# 7. APIs, reporting, package index and events

This section specifies the HTTP interfaces of `plumbline-api`. It also specifies the report data that the API serves, the package index, the Merge Confidence pass-through and the event streams.

This section owns 76 EE rows and 14 U-items. Section 7.12 lists them with their status and milestone.

This section uses these short source keys. The README also defines OA:

| Key | Source |
| --- | --- |
| OA | `renovate-ce-ee/docs/openapi-enterprise.yaml` (OpenAPI 3.1.0, info version 1.0.0, commit `e0b0aba1cf7c`) |
| GQL | `renovate-ce-ee/docs/graphql/packages.graphql` |
| RGQL | `renovate-ce-ee/docs/graphql/repository-packages.graphql` |
| PKG | `renovate-ce-ee/docs/package-api.md` |
| EV | `renovate-ce-ee/docs/events.md` |
| CO | `renovate-ce-ee/docs/configuration-options.md` |

The OpenAPI, GraphQL and documentation files of `renovate-ce-ee` have the MIT license. Plumbline uses them as data for wire compatibility. This is a design option, not legal advice (ADR-018).

The repository `coderpunch/plumbline` has copies of OA, GQL, RGQL, PKG and EV in the directory `third_party/mend/` (ADR-028). Section 7.3.1 gives the rules for these copies.

[Section 1.3](01-requirements.md) defines the FR IDs. The Sources line of each subsection names the requirements that it implements.

## 7.1 Listeners and API switches

### Listeners

| Component | Port | TLS | Paths | Callers | Exposure |
| --- | --- | --- | --- | --- | --- |
| `plumbline-api` | 8080 | Optional server TLS ([Section 11.8](11-security.md)) | `/api/`, `/system/`, `/plumbline/`, `/ui/`, `/oauth/`, `/health`, `/livez`, `/readyz`; `/metrics` only with the metrics switch | EE API clients, automation, browsers, kubelet | Cluster and LAN for the machine API. The internet route carries only `/ui/` and `/oauth/` (Q15). It also matches `/oauth2/callback` and `/oauth2/sign_out`, but the Envoy OIDC filter answers them, so they never reach `plumbline-api` ([Section 8.8](08-auth-rbac-ui.md)). |
| `plumbline-api` | 8444 | Always TLS with the internal CA (Q14) | `/job/v1/` (Section 7.5) | Job Pods in `plumbline-jobs` | A network policy allows only `plumbline-jobs` ([Section 5.7](05-execution.md)). |
| `plumbline-api` | 9090 | None | `/metrics` | Prometheus | A network policy allows only Prometheus. |
| `plumbline-webhook` | 8080 | Optional server TLS (Section 11.8) | `POST /webhook`, `/health`, `/livez`, `/readyz` | GitHub, kubelet | Public route for `/webhook` only ([Section 4.5](04-discovery-scheduling.md)). |
| `plumbline-webhook`, `plumbline-controller` | 9090 | None | `/metrics`, `/livez`, `/readyz` | Prometheus, kubelet | Cluster. |
| `depot-http` | 8443, 8445 | TLS | Mirror, Merge Confidence pass-through and admin paths | Job Pods; `plumbline-api` | [Section 6.6](06-depot.md). |

`plumbline-api` serves the Web UI on port 8080 ([Section 8.6](08-auth-rbac-ui.md)). [Section 12.5](12-h3xinfra-deployment.md) gives the routes of the coderpunch deployment.

### HTTP server limits

Plumbline ports the server timeouts of the prototype for `plumbline-webhook` (OD-1). The roles with long responses change them (ADR-030). The values of a role apply to each listener of that role.

| Role | `ReadHeaderTimeout` | `ReadTimeout` | `WriteTimeout` | `IdleTimeout` | Write deadline that the handler sets |
| --- | --- | --- | --- | --- | --- |
| `plumbline-webhook`, `plumbline-controller` | 10 s | 60 s. `POST /webhook`: a read deadline of 10 s (initial). | 30 s | 90 s | None |
| `plumbline-api` | 10 s | 60 s. The upload routes of the job API: a read deadline of 300 s (initial). | None | 90 s | 30 s for the full response. A log download and the live log stream are the exceptions: 30 s for each write. |
| `depot-http` | 10 s | None | None | 90 s | 60 s (initial) for each write |

These rules apply to the table:

- A handler sets its write deadline through `http.ResponseController`. (Design decision.)
- "For each write" means that the handler moves the deadline forward before each write. No deadline runs before the first write.
- The handler of each `PUT` route of the job API sets a read deadline of 300 s (initial) for the request body. One try of an upload lasts at most until the upload deadline of the wrapper, 300 s after the start of the uploads ([Section 5.3](05-execution.md)). The handler sets its write deadline of 30 s after it read the body. The body limits of Section 7.5 apply.
- The job API sets the write deadline of 30 s before it looks at the path. So a `401`, `404` or `405` answer has it too. It sets the deadline again when it has the answer, because a request can wait longer than 30 s for the memory budget of Section 7.5 or for a connection of the database pool. A request with a body has a read deadline of 10 s (initial) until the check of the token, because the server reads the rest of a short body before it writes a refusal. The read deadline of 300 s of an upload starts after that check. During the body read of a `PUT` route the write deadline is 330 s: the server writes `100 Continue` at the first read, and an upload can wait for memory before that (Section 7.5). (Design decision, ADR-040.)
- All other routes of `plumbline-api` keep the `ReadTimeout` of 60 s.
- `depot-http` has no server limit for the time before the first write. Its request rules bound that time: the budget queue wait and the upstream timeouts (Section 6.6, [Section 6.8](06-depot.md)). Thus a queue wait and a long body are legal.
- The handler of `POST /webhook` sets a read deadline of 10 s (initial) for the request body, because GitHub gives up after 10 s ([Section 4.5.1](04-discovery-scheduling.md)). The deadline starts after the header, which has 10 s of its own. A slow client then holds its connection for at most 20 s and not for 60 s. The deadline ends with the body, so it does not cut the insert. (Design decision, ADR-040.)
- The values of `plumbline-controller` are a design decision. Its port 9090 has only short responses, thus it keeps the prototype values.
- The Web UI on port 8080 has the same rules: a page has the write deadline of 30 s for the full response, and the UI log download and the UI live log stream move the deadline at each write ([Section 8.6](08-auth-rbac-ui.md)). (Design decision, ADR-038.)
- Each `plumbline-api` replica serves at most 50 (initial) live log streams at one time: the streams of `/plumbline/v1` and of `/ui` together (Section 7.4). (Design decision, ADR-038.)

| Body limit | Value | Scope |
| --- | --- | --- |
| EE API and extension API | 1 MiB (initial) | All request bodies on port 8080 |
| Job API | Section 7.5 | Port 8444 |
| `POST /webhook` | 25 MiB for one body, and a body budget for all bodies together ([Section 4.5.1](04-discovery-scheduling.md)) | Ports 8080 and 8443 of `plumbline-webhook` |

A request body of the EE API or the extension API above the limit gets `400` with `plumblineCode: body-too-large`. OA documents no `413` for the EE operations. (Design decision.) A UI form above the limit gets the `400` page ([Section 8.7](08-auth-rbac-ui.md)). (Design decision, ADR-038.)

### Connection limits

Each listener has a limit for the header of a request and for its open connections. The server keeps the header of a request in memory before a handler can refuse it, and a header of many short fields takes about 25 times its size. Thus only the size of the header and the number of the connections bound this memory. A job reaches the job API and the mirror before any check of a token. (Design decision, ADR-040.)

| Role | Listener | Port | Header | Open connections | For each client address | Socket buffers (read, write) |
| --- | --- | --- | --- | --- | --- | --- |
| `plumbline-webhook` | `api` | 8080 | 8 KiB | 128 | No limit | 32 KiB, 16 KiB |
| `plumbline-webhook` | `https` | 8443 | 8 KiB | 128 together with `api` | No limit | 32 KiB, 16 KiB |
| `plumbline-webhook` | `metrics` | 9090 | 8 KiB | 16 | No limit | 16 KiB, 64 KiB |
| `plumbline-api` | `api` | 8080 | 32 KiB | 128 | No limit | 64 KiB, 64 KiB |
| `plumbline-api` | `https` | 8443 | 32 KiB | 128 together with `api` | No limit | 64 KiB, 64 KiB |
| `plumbline-api` | `job-api` | 8444 | 8 KiB | 128 | 16 | 64 KiB, 64 KiB |
| `plumbline-api` | `metrics` | 9090 | 8 KiB | 16 | No limit | 16 KiB, 64 KiB |
| `plumbline-controller` | `metrics` | 9090 | 8 KiB | 16 | No limit | 16 KiB, 64 KiB |
| `depot-http` | `mirror` | 8443 | 8 KiB | 256 | 64 | 16 KiB, 32 KiB |
| `depot-http` | `admin` | 8445 | 8 KiB | 32 | No limit | 16 KiB, 64 KiB |
| `depot-http` | `metrics` | 9090 | 8 KiB | 16 | No limit | 16 KiB, 64 KiB |

All values are initial. These rules apply to the table:

- A request with a longer header gets `431`. The Go standard library reads 4 KiB more than the limit before it answers. The listeners of the Web UI have the larger value, because a gateway sends an ID token and a browser sends session cookies.
- The limits are for one replica. A listener without a row does not start.
- The server closes a connection above a limit at once and counts it in `plumbline_http_connections_refused_total` ([Section 10.4.2](10-operations.md)). It writes at most one log line each minute for each listener.
- An address without an open connection still gets one, up to 16 connections above the limit of the listener. So the probes of the kubelet and the first connection of another client get through while a few addresses hold all other places.
- A gateway has one address for all its clients, so the listeners behind it have no limit for each address. The gateway limits its clients itself.
- Each listener speaks HTTP/1.1 only. With HTTP/2 one connection carries up to 250 requests with their headers, and the limit of the connections would not bound the memory. A gateway still offers HTTP/2 to browsers. The HTTPS options of EE are for HTTP/1.1 too ([Section 11.8](11-security.md)).
- A listener with TLS closes a connection whose client sends more than 16 KiB before the end of the TLS handshake. The TLS library accepts a first message of 64 KiB and a client certificate of 256 KiB, and it keeps the buffer of the largest message for the life of the connection. A genuine client sends about 2 KiB, or less than 10 KiB with a client certificate.
- As a client, a role reads at most 64 KiB of the header of one answer (initial), so the receiver of an `http` sink, the log store or a registry cannot choose how much memory the role needs. `depot-http` has its own value for the upstream registries ([Section 6.6](06-depot.md)).
- The kernel uses up to two times the value of a socket buffer and counts it for the memory limit of the container, outside the soft limit of the Go runtime ([Section 10.2.5](10-operations.md)). Without a value, a client that does not read an answer makes the write buffer grow to about 4 MiB.

### API switches

No API operation is on in the product defaults, as in EE (EE-104). The product defaults of `api.enableExtension` and `api.enablePrometheusMetrics` are also `false`. The coderpunch values of [Section 12.10](12-h3xinfra-deployment.md) turn on all switches except `api.enablePrometheusMetrics`, because port 9090 serves the metrics.

| YAML key | Environment variable | EE variable | Product default | coderpunch value (Section 12.10) | Effect |
| --- | --- | --- | --- | --- | --- |
| `api.enabled` | `PLUMBLINE_API_ENABLED` | `MEND_RNV_API_ENABLED` | `false` | `true` | Master switch for all operations with a tag, and for the extension API |
| `api.enableSystem` | `PLUMBLINE_API_ENABLE_SYSTEM` | `MEND_RNV_API_ENABLE_SYSTEM` | `false` | `true` | Tag `System` |
| `api.enableJobs` | `PLUMBLINE_API_ENABLE_JOBS` | `MEND_RNV_API_ENABLE_JOBS` | `false` | `true` | Tag `Jobs`, except EE-122 |
| `api.enableReporting` | `PLUMBLINE_API_ENABLE_REPORTING` | `MEND_RNV_API_ENABLE_REPORTING` | `false` | `true` | Tag `Reporting` |
| `api.betaPackagesEnabled` | `PLUMBLINE_API_BETA_PACKAGES_ENABLED` | `MEND_RNV_API_BETA_PACKAGES_ENABLED` | `false` | `true` | Tag `Packages API (Beta)`. It also turns on the package index writes (Section 7.7). |
| `api.enablePrometheusMetrics` | `PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS` | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` | `false` | `false` | `GET /metrics` on port 8080. Port 9090 is always on. |
| `api.enableExtension` | `PLUMBLINE_API_ENABLE_EXTENSION` | — | `false` | `true` | The extension API `/plumbline/v1/` (Section 7.4). The Web UI does not need it. |
| `api.compatMode` | `PLUMBLINE_API_COMPAT_MODE` | — | `strict` | `strict` | Section 7.2, "Compatibility modes" |

[Section 9.2](09-configuration.md) owns these keys. Plumbline reads no `MEND_RNV_*` name (ADR-011).

An operation runs only if the master switch and the switch of each gate are on:

| Operations | Necessary switches |
| --- | --- |
| The 14 operations with tag `System` only (EE-114 to EE-116, EE-119 to EE-121, EE-123 to EE-130) | master, System |
| `downloadJobLogs` (EE-122, tags `System` and `Jobs`) | master, System (U-43) |
| `enqueueRepoJobPublic`, `downloadJobLogsPublic`, `getRepoJobs` (EE-131 to EE-133, tags `API` and `Jobs`) | master, Jobs |
| The 11 `Reporting` operations without the beta tag (EE-134, EE-138 to EE-147) | master, Reporting |
| Organization and repository package operations (EE-135 to EE-137) | master, Reporting, Packages |
| System package operations (EE-117, EE-118) | master, System, Reporting, Packages |
| `getPrometheusMetrics` (EE-113) | metrics switch only |
| Extension API (Section 7.4) | master, Extension |
| Job API (Section 7.5) | none; always on |

The Web UI ignores these switches. They gate only the REST exposure of the operations (EE-104). The UI calls the service layer in the process, also when a switch is off ([Section 8.6](08-auth-rbac-ui.md)). (Design decision, ADR-038.)

The master switch alone turns on no EE operation, because no operation has only the tag `API`. This follows `renovate-ce-ee/docs/api.md:L21-L31`. The other EE text, that the master switch alone turns on three groups (CO:L193), does not apply (EE-104).

A request to an operation that is off gets `404` with an `ErrorResponse` and `plumblineCode: api-disabled`. `GET /metrics` with the switch off gets `404` with `text/html`, as OA states.

The ingest always writes the job result and the report data of Section 7.6. The status map of [Section 5.9](05-execution.md), the webhook rules of [Section 4.5](04-discovery-scheduling.md) and the Web UI need them. EE collects report data only with the Reporting switch on (EE-148). Only the package index follows the switches (EE-156). (Design decision.)

Sources: ADR-038; OA:L9-L58, OA:L60-L84; renovate-ce-ee/docs/api.md:L17-L31; CO:L193-L213; r1 EE-104, EE-113, EE-156, EE-177, U-43; Renovate spec Section 6.9; prototype:cmd/renovate-orchestrator/main.go:L66-L74; ADR-011, ADR-013, ADR-014, ADR-020, ADR-030, ADR-033; OD-1; Q14, Q15; requirements FR-API-003, FR-API-019, FR-API-021.

## 7.2 Common contract

### Paths and the `orgRepo` parameter

`orgRepo` is the plain organization and repository path, for example `coderpunch/h3xinfra`. The client does not URL-encode it (OA:L1854-L1868). It can contain `/`. The router of `plumbline-api` applies these rules (EE-108):

1. The router matches the escaped path from `r.URL.EscapedPath()`. It decodes each segment one time.
2. For a path with `/-/`, `orgRepo` is the text between the fixed prefix and the first `/-/`.
3. For `GET /api/v1/repos/{orgRepo}`, `orgRepo` is the rest of the path.
4. For `/system/v1/repos/{orgRepo}/queue`, `orgRepo` is the text before the last segment `queue`.
5. `orgRepo` must have two or more segments. A segment must not be empty or `-`. Each decoded segment must be UTF-8 text without U+0000. Else the request gets `400`. On `repoPackagesGraphql` (row 24 of Section 7.3.1), this `400` is a `GraphqlResponse` with `extensions.code` `BAD_REQUEST` instead of the `ErrorResponse` (Section 7.7). (Design decision, ADR-039.)
6. On GitHub, name comparison is case-insensitive. The API returns the case that App Sync stored ([Section 4.2](04-discovery-scheduling.md)). Two `org` rows or two `repo` rows can have the same lower-case name, for example after a removal and a new installation. The lookup then takes the row with `removed_at IS NULL` first, then the row with the newest `id`. (Design decision, ADR-037.)

The read operations serve a removed repository and a repository of a suspended installation: the stats, jobs, logs, pull requests, dashboard, LibYears and post-run operations. They give `404` only when no row has the name. Only the enqueue operations (Section 7.3.2) and `assignRepoQueue` and `clearRepoQueue` (Section 7.3.3) refuse a removed repository. (Design decision, ADR-037.)

The prototype lowercases repository keys, because GitHub resolves repository names case-insensitively (`prototype:docs/components/http-api.md:L204-L209`). Plumbline keeps that rule.

```go
// SplitOrgRepo splits an escaped request path after prefix.
// prefix is, for example, "/api/v1/repos/" or "/api/v1beta1/repos/".
// It returns the decoded orgRepo and the decoded segments after "/-/".
func SplitOrgRepo(escapedPath, prefix string) (orgRepo string, rest []string, err error)
```

The path parameter `org` is one segment on GitHub. On GitLab it is the full group path of the project, for example `infrastructure/renovate`. On Bitbucket Data Center it is the project key (ADR-032, [Section 4.1.7](04-discovery-scheduling.md), M7). Thus an `org` value can contain `/` on GitLab. The router applies these rules:

1. A client can send `org` as one segment with `%2F` for each `/`, for example `/api/v1/orgs/infrastructure%2Frenovate/-/repos`. The router decodes the segment one time (rule 1 above). This form is correct for each path.
2. A client can also send the literal form. The next table tells how the router finds `org` then.
3. The router matches the fixed paths `/api/v1/orgs`, `/api/v1/orgs/-/libyears` and `/api/v1/orgs/-/rate-limit` before the paths with `{org}`.
4. A segment of `org` must not be empty or `-`, and it must be UTF-8 text without U+0000. Else the request gets `400` with `plumblineCode: invalid-org-repo`. On the GraphQL operations `systemPackagesGraphql`, `orgPackagesGraphql` and `repoPackagesGraphql` (rows 5, 23 and 24 of Section 7.3.1), a bad path gets `400` with a `GraphqlResponse` with `extensions.code` `BAD_REQUEST` instead (Section 7.7). OA documents only `GraphqlResponse` for their `400`. (Design decision, ADR-039.)
5. An `org` value can match no organization. On GitHub, each value with `/` is such a value. The answer then depends on the caller and on the operation:
   - A caller that has no scope on the value gets `403`. This is each caller with RBAC scopes only ([Section 8.4](08-auth-rbac-ui.md)). On `getOrgRepos`, such a caller also gets `403` for an organization that has a row, unless it has `repo:read` on one of its repositories ([Section 8.4](08-auth-rbac-ui.md)).
   - A caller that passes the scope check of the operation for each name gets `404` with `org-not-found`, but only on an operation whose OA entry has a `404`. These are `assignOrgQueue`, `clearOrgQueue`, `orgLibYears`, `getOrgRateLimitSnapshot` and `getOrgStats`. On the System operations `assignOrgQueue` and `clearOrgQueue`, this is a caller with the server API secret or the `system` grant. On the reporting reads `orgLibYears`, `getOrgRateLimitSnapshot` and `getOrgStats`, this is a caller with the server API secret or a static grant on `*` (API key or UI role) that meets the scope of the operation. A caller with only the `system` grant gets `403` on the reporting reads, because System access gives no RBAC scopes ([Section 8.4](08-auth-rbac-ui.md), EE-171).
   - Three operations have no `404` in OA (rows 23, 25 and 31 of Section 7.3.1). On them, a caller with the server API secret or a static grant on `*` that meets the scope of the operation gets the empty answer. On `getOrgRepos`, a caller with the `system` grant also gets it, because the `system` grant counts as a scope on the organization there ([Section 8.4](08-auth-rbac-ui.md)). `getOrgRepos` returns `200` with `[]`. `enqueueOrgPackageJobs` returns `202` with `{"matchedRepositories": 0}`. `orgPackagesGraphql` returns `200` with lists that have no nodes.
   - `repoPackagesGraphql` (row 24) has no `404` in OA either. A repository with no row, a removed repository and a disabled repository get the same answers as the three operations above: a caller with the server API secret, a static grant on `*` or the bypass, that meets `repo:write` on each name, gets `200` with lists that have no nodes; a caller with RBAC scopes only gets `403`. (Design decision, ADR-039.)
   - Thus, this rule adds no difference from OA to the table of Section 7.11.

| Path shape | `org` in the literal form |
| --- | --- |
| `/api/v1/orgs/{org}/-/...` and `/api/v1beta1/orgs/{org}/-/...` | The text between `/orgs/` and the first `/-/` |
| `GET /api/v1/orgs/{org}` (`getOrgStats`) | The rest of the path after `/orgs/` |
| `/system/v1/orgs/{org}/queue` | The text between `/orgs/` and the last segment `queue` |

The literal form has one meaning, because no group path has the segment `-`. (Inference from the GitLab path form `/-/`, which divides a group or project path from a route.) A group path whose last segment is `queue` is also clear: the path then ends with `/queue/queue`.

The path parameters `datasource` and `packageName` are one segment each. The router decodes them one time, so `%40angular%2Fcore` becomes `@angular/core` (OA:L1705-L1745).

### Authentication

[Section 8.2](08-auth-rbac-ui.md) specifies the EE authentication schemes. [Section 8.3](08-auth-rbac-ui.md) specifies the Plumbline API keys. The tables of this section use these short forms:

| Short form | Meaning |
| --- | --- |
| S | `serverApiSecret`, with or without the `Bearer ` prefix (OA:L1555-L1568) |
| A | `systemApiAllowedUser` (OA:L1569-L1589) |
| B | `rbacBypassUser` (OA:L1590-L1612) |
| R `x` | `githubRoleBasedAccessControl` or `bitbucketRoleBasedAccessControl` with scope `x`. One of the listed scopes is sufficient (OA:L1613-L1703). |
| G `x` | The Plumbline grant `x` of an API key or of a Web UI session ([Section 8.4](08-auth-rbac-ui.md), ADR-012) |

RBAC scopes never give access to a `System` operation (OA:L20). [Section 8.4](08-auth-rbac-ui.md) owns the grant of each operation and the role map of the Web UI sessions.

### Errors

All error bodies use the `ErrorResponse` schema: `reason`, `message` and `url` (OA:L2489-L2502). `reason` is the HTTP reason phrase, as in the OA examples. Plumbline adds the extension field `plumblineCode` with a machine code.

The `409` errors have one more rule. OA gives no example for its `ConflictError` (OA:L2167-L2172). ADR-016, U-21 and [Section 4.8](04-discovery-scheduling.md) put the machine code in `reason`, for example `reason: declared-in-config`. Thus:

- In `strict` mode, a `409` body has the machine code in `reason` and in `plumblineCode`.
- In `ee` mode, a `409` body has `reason: Conflict`, the HTTP reason phrase. The machine code is only in `plumblineCode`.
- All other statuses have the HTTP reason phrase in `reason`, in both modes.

| Status | Body | `reason` | Use |
| --- | --- | --- | --- |
| `400` | `ErrorResponse` | `Bad Request` | A parameter, a body or a cursor fails a check. |
| `401` | No body | — | The request has no credential, or the credential is not valid (OA:L2175-L2176). |
| `403` | `ErrorResponse` as `application/json` | `Forbidden` | The credential is valid, but it does not have the scope. |
| `404` | `ErrorResponse`, or `LogsNotFound` on the log operations | `Not Found` | The object does not exist, or the operation is off. |
| `409` | `ErrorResponse` | The machine code in `strict` mode; `Conflict` in `ee` mode | The change conflicts with the current state. |
| `413`, `415`, `422` | `ErrorResponse` | The HTTP reason phrase | Job API only: an upload that the API refuses (Section 7.5). |
| `500` | `ErrorResponse` with message `internal error` | `Internal Server Error` | Any internal fault, for example a database that is not reachable. |
| `502` | `ErrorResponse` with the list `replicas` | `Bad Gateway` | Extension API only: a `depot-http` replica did not answer (Section 7.4). |
| `503` | `ErrorResponse`, with the header `Retry-After` | `Service Unavailable` | The platform does not answer the permission lookup or the identity lookup of a caller with a platform token (Section 8.4). On `/api` and `/system`, only in `strict` mode. OA has no `503`. In `ee` mode, the same case gets `500` with `Retry-After` ("Compatibility modes", Section 7.11). The extension API is always `strict`, so it always answers `503` (ADR-037). Extension API: also a live log stream above the cap of the replica (Section 7.4, ADR-038). |

`url` is the URL of the request as the server received it: the scheme, the `Host` header and the escaped path. It has no query string. (Design decision.)

`plumbline-api` writes the full internal error and the request ID to its log. A response never contains database, driver or Kubernetes error text. The prototype uses the same rule, because driver errors can contain host, user and database names (`prototype:internal/httpserver/httpserver.go:L88-L89`).

```json
{
  "reason": "Not Found",
  "message": "installation does not include the given repository",
  "url": "https://plumbline.lan.example/system/v1/jobs/add",
  "plumblineCode": "repo-not-installed"
}
```

| `plumblineCode` | Status | Meaning |
| --- | --- | --- |
| `api-disabled` | `404` | The switch of the operation is off. |
| `body-too-large` | `400` | The request body is above the limit. |
| `invalid-body` | `400` | The body is not JSON, or a field fails the schema. A schema with `additionalProperties: false` refuses unknown fields. Job API: a report or a repository cache upload does not have the necessary format (Section 7.5). |
| `invalid-limit` | `400` | `limit` is not an integer, or it is below 1. |
| `invalid-cursor` | `400` | The cursor does not decode, or it belongs to other filters. |
| `invalid-parameter` | `400` | A query or path parameter fails its check, and no other code of this table applies. An example is a bad `from` value of the audit list (Section 7.4). |
| `invalid-org-repo` | `400` | `orgRepo` fails rule 5 of "Paths and the `orgRepo` parameter", or `org` has an empty segment, the segment `-`, or a segment that is not UTF-8 text without U+0000. Not on the three GraphQL operations (rows 5, 23 and 24 of Section 7.3.1): there a bad path gets `400` with a `GraphqlResponse` with `extensions.code` `BAD_REQUEST` (Section 7.7, ADR-039). |
| `repo-not-installed` | `404` | The repository is not in the database. For an enqueue, also a row with a `removed_at` time, a `state` other than `installed` or `enabled = false` (Section 7.3.2). For `assignRepoQueue` and `clearRepoQueue`, also a row with a `removed_at` time (Section 7.3.3). |
| `installation-suspended` | `404` | The installation of the organization is suspended. |
| `org-not-found` | `404` | The organization is not in the database. Only for a caller with the server API secret or a `system` grant, and only on an operation whose OA entry has a `404` (rule 5 of the `org` rules). |
| `rbac-unavailable` | `503` in `strict` mode; `500` in `ee` mode | The platform does not answer the permission lookup or the identity lookup of a caller with a platform token (`429`, `5xx` or a timeout). The response has `Retry-After` in both modes. No cache keeps the result (Section 8.4, ADR-034). The `500` body is the one `500` body of this table: `reason: Internal Server Error`, `message: internal error`, and `plumblineCode: rbac-unavailable` (ADR-037). The extension API always answers `503`. |
| `queue-not-found` | `404` | The worker queue does not exist. |
| `reserved-queue-name` | `400` | The name is `main`, `all` or `null` where OA refuses it. |
| `queue-exists` | `409` | A queue with this name exists. |
| `queue-locked` | `409` | The queue has `locked: true` (U-21). |
| `queue-assigned` | `409` | An organization or repository assignment names the queue (U-21). |
| `queue-in-use` | `409` | A job in state `pending` has the queue as its effective queue (U-21). |
| `declared-in-config` | `409` | The YAML file declares this queue or assignment (ADR-016, U-21). |
| `exec-pool-queue` | `409` | The queue belongs to a pool that allows commands. Only the YAML file can assign it (TM-23, [Section 11.5](11-security.md)). |
| `repo-cache-not-found` | `404` | The repository has no stored repository cache (Section 7.4), or the repository of the job is no longer in the tenant of the job token (Section 7.5). |
| `domain-not-found` | `404` | No trust domain of the configuration has this ID ([Section 6.3](06-depot.md)). |
| `depot-disabled` | `404` | Extension API: the depot part of the operation is off: `depot.http.enabled: false` for the stats read and the purge, `depot.kv.enabled: false` for the `depot-kv` purge (Section 7.4, ADR-036). |
| `attempt-not-active` | `409` | Job API: the token belongs to an attempt that is not the newest one, or the job went back to `pending`, or the repository of the job is now in another tenant than the token (Section 7.5). |
| `job-cancelled` | `409` | Job API: the job has a cancel request, so the API refuses its repository cache (Section 7.5). |
| `upload-in-progress` | `409` | Job API: another upload of the same kind for the same attempt runs (Section 7.5). |
| `content-sha256-mismatch` | `422` | Job API: the header `Plumbline-Content-SHA256` is absent or does not match the decoded body (Section 7.5). |
| `upload-too-large` | `413` | Job API: the decoded body is above the limit of the upload (Section 7.5). |
| `unsupported-encoding` | `415` | Job API: `Content-Encoding` is not `gzip` and not `identity` (Section 7.5). |
| `api-key-not-found` | `404` | Extension API: no API key has this ID (Section 7.4). |
| `depot-partial` | `502` | Extension API: one or more `depot-http` replicas did not answer a purge or stats call. The body lists the result of each replica (Section 7.4, ADR-027). |
| `job-not-found` | `404` | The job does not exist, or it belongs to another repository. The post-run operation also gives it for a repository without a finished job (Section 7.4). |
| `log-not-found` | `404` | No log exists for the job. |
| `log-expired` | `404` | The retention deleted the log (U-27). |
| `latest-needs-repository` | `400` | `latest` on EE-122 without the `repository` query parameter (U-43). |
| `job-finished` | `409` | A cancel request for a job that ended (Section 7.4). |
| `too-many-streams` | `503` | Extension API: the replica serves the maximum number of live log streams. The response has `Retry-After` (Section 7.4, ADR-038). |
| `internal` | `500` | Any internal fault. |

ADR-016 names the code `declared-in-config`. Plumbline always puts the code in `plumblineCode`. For a `409`, the `reason` rule above applies.

### Pagination

The `limit` rule applies to every operation with a `limit` parameter (EE-105, OA:L2038-L2058):

- `limit` is an integer from 1 to 10000. A value above 10000 becomes 10000.
- The default is 100. For `getRepoJobs` the default is 20.
- A value that is not an integer, or a value below 1, gets `400` with the message `Invalid limit`.

A cursor is opaque. OA marks the three cursor parameters with `x-no-backwards-compatibility-guarantees` (OA:L1807-L1821, L1919-L1955). The Plumbline format is a design decision. It can change in any version:

```text
cursor = base64url-without-padding(JSON)
JSON   = {"v":1,"op":"getOrgs","k":["coderpunch","12345"],"f":"9f86d081884c7d65"}
  v    format version
  op   operationId of the first page
  k    keyset values of the last row of the page
  f    first 16 hex digits of the SHA-256 of the canonical filter string
```

A cursor that does not decode, that has another `op`, or that has another `f` gets `400` with the message `Invalid cursor`. A cursor longer than 1024 bytes also gets `400`. The JSON of a cursor has no HTML escapes (`<`, `>` and `&` stay as they are). One encoder serves the REST operations, the GraphQL Package API and the Web UI. (Design decision, ADR-039.) A cursor whose keyset values are not UTF-8 text without U+0000 gets `400` `invalid-cursor`.

The filter string of an operation holds each query parameter that changes the rows, but not `limit` and `cursor`. For `getOrgRateLimitSnapshots`, these are `sort`, `state`, `q`, `usagePercentage` and `stale`. The core usage of `sort=usage` is a `numeric` value in SQL. The cursor holds its canonical text form. (Design decision, ADR-037.)

The API reads `limit + 1` rows with a keyset condition. If row `limit + 1` exists, the response has a next page. Then the response has these two headers, and the last page has none of them:

```http
Link: </api/v1/orgs?limit=100&state=installed&cursor=eyJ2IjoxLCJvcCI6ImdldE9yZ3MifQ>; rel="next"
x-next-cursor: eyJ2IjoxLCJvcCI6ImdldE9yZ3MifQ
```

The `Link` URL is relative. It keeps all query parameters of the request and changes only `cursor`. Only `rel="next"` exists (OA:L2039-L2058).

| Operation | Order | Keyset | Cursor |
| --- | --- | --- | --- |
| `getOrgs` | Name, A to Z | (`name_lower`, `id`) | OA |
| `getOrgRepos` | Full name, A to Z | (`full_name_lower`, `id`) | OA |
| `getRepoJobs` | `addedAt`, newest first | (`added_at`, `id`), newest first | OA |
| `getOrgRateLimitSnapshots` | Name, A to Z; with `sort=usage`, highest core usage first, then name | (`name_lower`, `id`); with `sort=usage`: (`usage` descending, `name_lower`, `id`) | OA |
| `getJobQueue` | Active jobs by `startedAt`, then `pending` jobs in claim order | (`group`, `priority`, `order_at`, `id`) | Extension |
| `getTaskQueue` | Priority, highest first, then `addedAt` | (`priority`, `added_at`, `id`) | Extension |
| `GET /plumbline/v1/audit` (Section 7.4) | `id`, newest first | (`id`) | Extension |
| `getPullRequests` | `prNumber`, highest first | — | None, as in OA (EE-145) |
| `listWorkerQueues` | `main` first, then name A to Z | — | None |
| `systemLibYears`, `orgLibYears` | `details` by total LibYears, highest first | — | None; `limit` cuts `details` |

This query shows the keyset form for `getOrgs`. The tables are in [Section 3.2](03-data-model.md). The repository lists read the effective queue from the view `repo_effective_queue` of Section 3.2.

```sql
SELECT o.id, o.name, o.enabled, o.suspended,
       coalesce(qa.queue_name, 'main') AS queue_name,
       o.installed_at, o.installation_id, o.removed_at
  FROM org o
  LEFT JOIN queue_assignment qa ON qa.scope = 'org' AND qa.target = o.name_lower
 WHERE ($1::text IS NULL OR o.name_lower LIKE '%' || lower($1) || '%' ESCAPE '\')
   AND <state filter of Section 7.3.5>
   AND ($2::text IS NULL OR (o.name_lower, o.id) > ($2, $3::bigint))
 ORDER BY o.name_lower, o.id
 LIMIT $4 + 1;
```

The API escapes `%`, `_` and `\` in `q` before it builds the `LIKE` pattern.

The index `job_history_repo_added` of migration 0002 serves the keyset of `getRepoJobs` ([Section 3.2.14](03-data-model.md)). The list of `getRepoJobs` is a `UNION ALL` of the active jobs and the history rows of the repository. (Design decision, ADR-037.)

### Timestamps and identifiers

- All timestamps are RFC 3339 in UTC with the suffix `Z` and milliseconds, for example `2026-11-28T10:15:30.123Z` (EE-107; the precision is a design decision).
- `jobId` is a UUID (OA:L3612-L3614).
- A task `id` is always a string. This fixes the EE type that changes with the database (EE-096).
- An organization or repository `id` is the string form of the `id` column of Section 3.2.

### Headers

| Header | Responses | Value |
| --- | --- | --- |
| `Plumbline-Version` | Every response of every listener | The Plumbline SemVer version (EE-110, ADR-011) |
| `Renovate-EE-Version` | Only in `ee` mode, port 8080, and only on `/api/` and `/system/`. Never on `/plumbline/` and `/job/`, because these APIs are always `strict`. | The Plumbline version, not an EE version (ADR-011, ADR-037) |
| `Plumbline-Request-Id` | Every response | A UUID. The log line of the request has the same value. |
| `Cache-Control` | Every response of `/api/`, `/system/`, `/plumbline/` and `/job/` | `no-store`, because the responses can contain names of private repositories |
| `Content-Type` | JSON bodies | `application/json; charset=utf-8` |
| `Content-Type` | GraphQL responses whose request `Accept` header names `application/graphql-response+json` (Section 7.7) | `application/graphql-response+json; charset=utf-8` (design decision, ADR-039) |
| `Content-Type` | Logs | `text/plain; charset=utf-8` (JSON Lines, OA:L2148-L2160) |

### Compatibility modes

`PLUMBLINE_API_COMPAT_MODE` has two values (ADR-011). `strict` is the default. It fixes the EE problems of r1 §4. `ee` keeps the EE behavior for clients that depend on it.

| Behavior | `strict` | `ee` | Source |
| --- | --- | --- | --- |
| `getPullRequests` for a repository that does not exist | `404` with `ErrorResponse` | `200` with `[]` | OA:L1460; EE-145 |
| GraphQL parse or validation error with the response media type `application/json` | `400` with `GraphqlResponse` | `200` with `GraphqlResponse` | OA:L2130-L2141; EE-164 |
| Header `Renovate-EE-Version` | Not sent | Sent | EE-110 |
| `reason` of a `409` body | The machine code, for example `declared-in-config` | `Conflict` | ADR-016; U-21; OA:L2167-L2172 |
| The platform does not answer the permission lookup of an RBAC caller | `503` with `rbac-unavailable` and `Retry-After` | `500` with the `ErrorResponse` and `Retry-After`, because OA has no `503` (OD-3) | ADR-034; Section 8.4 |

All other behavior is the same in both modes:

- Both modes accept the secret with and without the `Bearer ` prefix (OA:L1555-L1568).
- Both modes send the extension fields of the next table.
- Both modes return a task `id` as a string.
- The extension API and the job API are always `strict`. Thus their `409` bodies always have the machine code in `reason`. An extension operation answers `503` `rbac-unavailable` also in `ee` mode, and it never sends `Renovate-EE-Version`. (Design decision, ADR-037.)

### Extension fields

A response can contain extension fields. EE clients ignore unknown fields in all response schemas except two. `EnqueuePackageJobsResponse` and `GraphqlResponse` set `additionalProperties: false` (OA:L2205-L2215, OA:L2243-L2262; J §4.2). Plumbline sends no extension field in these two schemas.

Each extension field name starts with `plumbline`, except `build` (ADR-011):

| Schema | Field | Content |
| --- | --- | --- |
| `Status` | `build` | `version`, `commit`, `renovateVersion`, `jobImageDigest` |
| `Job`, `FinishedJob`, `JobReport` | `plumblineOutcome` | The closed outcome enum of [Section 5.9](05-execution.md), for example `cancelled` |
| `Job` | `plumblinePool` | The pool that claimed the job, or `null` for a job in state `pending` |
| `ErrorResponse`, `LogsNotFound` | `plumblineCode` | The machine code of "Errors" |
| `DashboardUpdate` | `plumblineResult` | The CLI branch `result` (Section 7.6) |

Seven request schemas set `additionalProperties: false`: `EnqueueJobOptions`, `AddJobRequest`, `CreateWorkerQueueRequest`, `UpdateWorkerQueueRequest`, `AssignOrgQueueRequest`, `AssignRepoQueueRequest` and `GraphqlRequest`. Plumbline refuses an unknown field in these bodies with `400`.

### Versions

- `/api/v1` and `/system/v1` follow SemVer. A Plumbline minor or patch version makes no incompatible change in them (EE-109).
- Seven items have the mark `x-no-backwards-compatibility-guarantees` (OA:L1821, L1933, L1955, L3290, L3308, L3330, L3352). These are the three cursors, the three `Notes` fields and `AnyObject`. Plumbline gives no guarantee for them either.
- `/api/v1beta1` and `/system/v1beta1` follow the EE beta rule (EE-166). An incompatible change goes to `v1beta2`. That version replaces `v1beta1`. A compatible change can go into `v1beta1` (PKG:L12-L20).
- `/plumbline/v1` has its own OpenAPI file (Section 7.4) and follows SemVer.
- Plumbline implements OA at commit `e0b0aba1cf7c`. A new OA version needs a manual review and a new conformance run (Section 7.11). (Design decision.)

Sources: OA:L1555-L1703, OA:L1705-L1868, OA:L2038-L2058, OA:L2148-L2215, OA:L2243-L2262, OA:L2489-L2502, OA:L3612-L3614; renovate-ce-ee/docs/api.md:L50-L54; PKG:L12-L20; r1 EE-096, EE-105 to EE-110, EE-145, EE-164, EE-166, U-21, §4; TM-23; ADR-011, ADR-012, ADR-016, ADR-018, ADR-027, ADR-032, ADR-034, ADR-036, ADR-037, ADR-038; ADR-039; J §4.2; prototype:internal/httpserver/httpserver.go:L88-L89; prototype:docs/components/http-api.md:L204-L209; OD-1, OD-3; requirements FR-API-005 to FR-API-012.

## 7.3 The 35 EE REST operations

### 7.3.1 Operation table

Plumbline serves all 35 operations of OA at the same paths, methods, parameters, JSON shapes and status codes (OD-3, ADR-011).

OA is a build input, and this specification does not copy its schemas. Thus the repository `coderpunch/plumbline` has the Mend files in the directory `third_party/mend/` (ADR-028). The copies come from commit `e0b0aba1cf7c` of `renovate-ce-ee`:

| File in `third_party/mend/` | Source key | Use |
| --- | --- | --- |
| `openapi-enterprise.yaml` | OA | Types and server interface of the 35 operations; conformance test (Section 7.11) |
| `packages.graphql`, `repository-packages.graphql` | GQL, RGQL | GraphQL schema (Section 7.7) |
| `package-api.md` | PKG | Example queries of the GraphQL conformance test |
| `events.md` | EV | Raw stream contract (Section 7.9) |
| `LICENSE` | — | The MIT license text of `renovate-ce-ee` |
| `SOURCE` | — | The commit and the SHA-256 of each copied file |

The generators and the conformance tests must read only these copies. They must not get a file from the network. The directory is in the repository since Draft 0.2. M0 checks its checksums ([Section 13.4](13-testing-milestones.md)). An OA schema that this section names by its line is the schema of the copy.

The "OA line" is the line of the method in OA. "Mode" tells whether `strict` and `ee` differ for the operation. Section 7.2 gives the short forms of the "Authentication" column.

| # | Method and path | `operationId` | Authentication | Request | Responses | Plumbline rule | Mode | EE row, OA line, milestone |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | `GET /metrics` | `getPrometheusMetrics` | None | — | `200` `text/plain`; `404` `text/html` | Section 7.3.7 | Same | EE-113, OA:L60, M1 |
| 2 | `POST /system/v1/sync` | `requestAppSync` | S, A, G `system` | — | `200` `MessageResponse`; `401`; `403`; `500` | Task `app-sync` | Same | EE-114, OA:L86, M1 |
| 3 | `POST /system/v1/jobs/purge` | `purgeFailedJobs` | S, A, G `system` | — | `200` `MessageResponse`; `401`; `403`; `500` | Task `purge` (U-17) | Same | EE-115, OA:L116, M3 |
| 4 | `POST /system/v1/jobs/add` | `enqueueRepoJob` | S, A, G `system` | `AddJobRequest` | `201`, `200` `EnqueueJobResponse`; `400`; `401`; `403`; `404`; `500` | Reason `api-request` | Same | EE-116, OA:L143, M1 |
| 5 | `POST /system/v1beta1/packages/graphql` | `systemPackagesGraphql` | S, A, G `system` | `GraphqlRequest` | `200`, `400` `GraphqlResponse`; `401`; `403`; `500` | Root `Query` over all organizations (Section 7.7) | Differs | EE-117, OA:L229, M5 |
| 6 | `POST /system/v1beta1/packages/{datasource}/{packageName}/jobs` | `enqueueSystemPackageJobs` | S, A, G `system` | Path `datasource`, `packageName`; query `registryUrl`, `currentValue`, `currentDigest`, `lockedVersion` | `202` `EnqueuePackageJobsResponse`; `400`; `401`; `403`; `500` | Task `package-fanout` (Section 7.7) | Same | EE-118, OA:L257, M5 |
| 7 | `GET /system/v1/status` | `getStatus` | S, A, G `system` | — | `200` `Status`; `401`; `403` | Full status from any replica (U-20) | Same | EE-119, OA:L290, M1 |
| 8 | `GET /system/v1/tasks/queue` | `getTaskQueue` | S, A, G `system` | Extension `cursor` | `200` array of `Task`, 100 at most; `401`; `403`; `500` | Section 7.3.2 | Same | EE-120, OA:L316, M1 |
| 9 | `GET /system/v1/jobs/queue` | `getJobQueue` | S, A, G `system` | Extension `cursor` | `200` `JobQueue`, 100 jobs at most; `401`; `403`; `500` | Section 7.3.2 | Same | EE-121, OA:L346, M1 |
| 10 | `GET /system/v1/jobs/logs/{jobId}` | `downloadJobLogs` | S, A, G `system` | `jobId` or `latest`; extension query `repository` | `200` JSON Lines; `400`; `401`; `403`; `404` `LogsNotFound`; `500` | System switch; `latest` needs `repository` (U-43) | Same | EE-122, OA:L369, M1 |
| 11 | `GET /system/v1/queues` | `listWorkerQueues` | S, A, G `system` | Query `name`, repeated | `200` array of `WorkerQueue`; `400`; `401`; `403`; `500` | Lists `main` (U-22) | Same | EE-123, OA:L448, M3 |
| 12 | `POST /system/v1/queues` | `createWorkerQueue` | S, A, G `system` | `CreateWorkerQueueRequest` | `201` with `Location`; `400`; `401`; `403`; `409`; `500` | New queue has `locked: true` | Same | EE-124, OA:L408, M3 |
| 13 | `PATCH /system/v1/queues/{queueName}` | `updateWorkerQueue` | S, A, G `system` | `UpdateWorkerQueueRequest` | `204`; `400`; `401`; `403`; `404`; `500` | `409` for a declared queue | Same | EE-125, OA:L485, M3 |
| 14 | `DELETE /system/v1/queues/{queueName}` | `deleteWorkerQueue` | S, A, G `system` | — | `204`; `400`; `401`; `403`; `404`; `409`; `500` | `409` also when in use (U-21) | Same | EE-126, OA:L520, M3 |
| 15 | `PATCH /system/v1/orgs/{org}/queue` | `assignOrgQueue` | S, A, G `system` | `AssignOrgQueueRequest` | `204`; `400`; `401`; `403`; `404`; `500` | Named queue only | Same | EE-127, OA:L552, M3 |
| 16 | `DELETE /system/v1/orgs/{org}/queue` | `clearOrgQueue` | S, A, G `system` | — | `204`; `400`; `401`; `403`; `404`; `500` | `204` also without an assignment | Same | EE-128, OA:L607, M3 |
| 17 | `PATCH /system/v1/repos/{orgRepo}/queue` | `assignRepoQueue` | S, A, G `system` | `AssignRepoQueueRequest` | `204`; `400`; `401`; `403`; `404`; `500` | Named queue or `main` | Same | EE-129, OA:L635, M3 |
| 18 | `DELETE /system/v1/repos/{orgRepo}/queue` | `clearRepoQueue` | S, A, G `system` | — | `204`; `400`; `401`; `403`; `404`; `500` | Routing falls back to the organization, then `main` | Same | EE-130, OA:L693, M3 |
| 19 | `POST /api/v1/repos/{orgRepo}/-/jobs/run` | `enqueueRepoJobPublic` | S, B, R or G `repo:write` or `org:write` | Optional `EnqueueJobOptions` | `201`, `200` `EnqueueJobResponse`; `400`; `401`; `403`; `404`; `500` | Reason `api-request` | Same | EE-131, OA:L723, M3 (S in M1) |
| 20 | `GET /api/v1/repos/{orgRepo}/-/jobs/{jobId}` | `downloadJobLogsPublic` | S, B, R or G `repo:read` or `org:write` | `jobId` or `latest` | `200` JSON Lines; `400`; `401`; `403`; `404` `LogsNotFound`; `500` | Job must belong to `orgRepo` | Same | EE-132, OA:L821, M3 |
| 21 | `GET /api/v1/repos/{orgRepo}/-/jobs` | `getRepoJobs` | S, B, R or G `repo:read` or `org:write` | `limit` (default 20), `cursor` | `200` array of `JobReport` with `Link`, `x-next-cursor`; `400`; `401`; `403`; `404`; `500` | Newest first; active jobs too | Same | EE-133, OA:L864, M3 |
| 22 | `GET /api/v1/orgs/-/libyears` | `systemLibYears` | S, B, R or G `org:write` | `state`, `details`, `limit` | `200` `LibYearsWithContext`; `400`; `401`; `403`; `404`; `500` | Sums (U-28); RBAC filter (U-53) | Same | EE-134, OA:L933, M3 |
| 23 | `POST /api/v1beta1/orgs/{org}/-/packages/graphql` | `orgPackagesGraphql` | S, B, R or G `org:write` | `GraphqlRequest` | `200`, `400` `GraphqlResponse`; `401`; `403`; `500` | The path fixes the organization | Differs | EE-135, OA:L978, M5 |
| 24 | `POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql` | `repoPackagesGraphql` | S, B, R or G `repo:write` | `GraphqlRequest` | `200`, `400` `GraphqlResponse`; `401`; `403`; `500` | Root `RepositoryQuery`; `repo:write` as EE | Differs | EE-136, OA:L1013, M5 |
| 25 | `POST /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs` | `enqueueOrgPackageJobs` | S, B, R or G `org:write` | As row 6, with path `org` | `202` `EnqueuePackageJobsResponse`; `400`; `401`; `403`; `500` | One organization | Same | EE-137, OA:L1046, M5 |
| 26 | `GET /api/v1/orgs/{org}/-/libyears` | `orgLibYears` | S, B, R or G `org:write` | `details`, `limit` | `200` `LibYearsWithContext`; `400`; `401`; `403`; `404`; `500` | `details` by total, highest first | Same | EE-138, OA:L1083, M3 |
| 27 | `GET /api/v1/orgs/-/rate-limit` | `getOrgRateLimitSnapshots` | S, B, R or G `org:read` | `limit`, `state`, `q`, `cursor`, `usagePercentage`, `stale`, `sort` | `200` array of `OrgRateLimitSnapshotItem` with `Link`, `x-next-cursor`; `400`; `401`; `403`; `500` | GitHub only | Same | EE-139, OA:L1130, M3 |
| 28 | `GET /api/v1/orgs/{org}/-/rate-limit` | `getOrgRateLimitSnapshot` | S, B, R or G `org:read` | — | `200` `OrgRateLimitSnapshot`; `204`; `400`; `401`; `403`; `404`; `500` | `isStale` (U-51) | Same | EE-140, OA:L1190, M3 |
| 29 | `GET /api/v1/repos/{orgRepo}/-/libyears` | `repoLibYears` | S, B, R or G `repo:read` or `org:write` | — | `200` `LibYearsWithContext`; `400`; `401`; `403`; `404`; `500` | CLI value | Same | EE-141, OA:L1225, M3 |
| 30 | `GET /api/v1/orgs` | `getOrgs` | S, B, R or G `org:write` | `limit`, `state`, `q`, `cursor` | `200` array of `OrgMeta` with `Link`, `x-next-cursor`; `400`; `401`; `403`; `500` | List filter (U-34) | Same | EE-142, OA:L1260, M3 |
| 31 | `GET /api/v1/orgs/{org}/-/repos` | `getOrgRepos` | S, B, R or G `repo:read` or `org:write` | `limit`, `state`, `status`, `q`, `cursor` | `200` array of `RepositoryInfo` with `Link`, `x-next-cursor`; `400`; `401`; `403`; `500` | List filter (U-34) | Same | EE-143, OA:L1319, M3 |
| 32 | `GET /api/v1/orgs/{org}` | `getOrgStats` | S, B, R or G `org:write` | — | `200` `OrgReport`; `400`; `401`; `403`; `404`; `500` | Enterprise fields | Same | EE-144, OA:L1388, M3 |
| 33 | `GET /api/v1/repos/{orgRepo}/-/pulls` | `getPullRequests` | S, B, R or G `repo:read` or `org:write` | `limit`, `state` | `200` array of `PullRequestStats`; `400`; `401`; `403`; `500` | Section 7.6 | Differs | EE-145, OA:L1420, M3 |
| 34 | `GET /api/v1/repos/{orgRepo}` | `getRepositoryStats` | S, B, R or G `repo:read` or `org:write` | `limit`, without effect (U-46) | `200` `RepositoryStats`; `400`; `401`; `403`; `404`; `500` | Enterprise fields | Same | EE-146, OA:L1476, M3 |
| 35 | `GET /api/v1/repos/{orgRepo}/-/dashboard` | `getRepositoryDashboard` | S, B, R or G `repo:read` or `org:write` | — | `200` `RenovateDashboard`; `400`; `401`; `403`; `404`; `500` | Section 7.6 | Same | EE-147, OA:L1519, M3 |

The milestones come from the parity map ([Appendix A](appendix-a-ee-parity.md)). Row 19 works with S in M1, and RBAC follows in M3.

### 7.3.2 System operations

**`requestAppSync` (EE-114).** The API inserts one task `app-sync` with executor `controller` ([Section 4.10](04-discovery-scheduling.md)). If a task `app-sync` waits already, its `dedup_key` merges the request into that task. Both cases return `200` with `{"message": "sync task successfully enqueued"}` (OA:L104-L108).

**`purgeFailedJobs` (EE-115).** The API inserts one task `purge` with executor `api` ([Section 4.10](04-discovery-scheduling.md)). If a task `purge` waits already, its `dedup_key` merges the request into that task. Both cases return `200` with `{"message": "purge failed jobs task successfully enqueued"}` (OA:L131-L135). [Section 4.7](04-discovery-scheduling.md) gives the scope of `purgeFailedJobs` (U-17). The task writes the audit row `jobs.purge` with the result `ok` and `deleted` in its purge transaction. The API writes only the rows `denied` and `failed` at the call ([Section 8.3](08-auth-rbac-ui.md)). (Design decision, ADR-037.)

**`enqueueRepoJob` (EE-116).** The body is `AddJobRequest` with `repository` and the optional `checkedBranches` (OA:L2310-L2336). The API applies these rules:

1. If `repository` is absent, the response is `400` with the message `Request body is missing a required field: repository` (OA:L198-L208). Each `checkedBranches` item is a non-empty string of at most 255 bytes without a control character (U+0000 to U+001F or U+007F to U+009F), and the list has at most 100 items; else `400` `invalid-body`. (Design decision.)
2. If the repository is not in the database, its row has a `removed_at` time, its `state` is not `installed`, or it has `enabled = false`, the response is `404` with the message `installation does not include the given repository` and `plumblineCode: repo-not-installed` (OA:L214-L224). This is the enqueue rule of [Section 4.7.2](04-discovery-scheduling.md). (Design decision, ADR-037.)
3. If the installation of the organization is suspended, the response is `404` with the same message and `plumblineCode: installation-suspended`. (Design decision; a suspended installation cannot mint tokens.)
4. Else the API runs the enqueue upsert of [Section 3.3](03-data-model.md) with reason `api-request`, priority 130 (ADR-021) and `not_before = now()`.

| Upsert result | Status | `message` | `change` | `status` |
| --- | --- | --- | --- | --- |
| A new entry in state `pending` | `201` | `Job added to queue and is pending.` | `inserted` | `pending` |
| The entry in state `pending` got a higher priority or new `checkedBranches` | `200` | `Existing job updated and is pending.` | `updated` | `pending` |
| No change | `200` | `Job already pending.` | `unchanged` | `pending` |

The messages are the OA examples (OA:L166-L196). If the repository has a job in state `running` and no entry in state `pending`, the upsert creates the follow-up entry. The response is then `201` (ADR-004). The response always names the entry in state `pending`, so `status` is always `pending`.

**`getStatus` (EE-119, U-20).** Any replica returns the full status from PostgreSQL. Section 7.3.8 gives the field rules.

**`getTaskQueue` (EE-120).** The response has at most 100 open `Task` items in claim order, as OA requires (OA:L332-L337). If more tasks wait, the response has `Link` and `x-next-cursor` as extension headers. A request can send the extension query parameter `cursor`. [Section 4.10](04-discovery-scheduling.md) gives the map from a task row to the `Task` schema.

**`getJobQueue` (EE-121).** The response has the lists `running` and `pending` with at most 100 jobs together (OA:L351). `running` contains the jobs in the states `claimed`, `starting`, `running` and `finishing`, by `startedAt`. `pending` contains the jobs in state `pending`, in the claim order of [Section 4.9](04-discovery-scheduling.md). If more jobs exist, the response has `Link` and `x-next-cursor` as extension headers. The `Job` fields map like this:

| `Job` field | Source |
| --- | --- |
| `jobId`, `priority`, `reason`, `addedAt`, `startedAt`, `lastAlive`, `attempts` | Job columns (U-14 gives `lastAlive` and `attempts`) |
| `repository` | Repository full name |
| `queueName` | For `pending`: the effective queue at the time of the request. For the other states: the queue at dequeue time (OA:L2563-L2569, U-24). |
| `organizationName`, `installationId`, `suspended`, `repositorySelection` | Organization columns |
| `plumblinePool` | Extension field |

**`downloadJobLogs` (EE-122, U-43).** The System switch gates this operation. `jobId` is a UUID or `latest`. `latest` needs the extension query parameter `repository=<org>/<repo>`. Without it, the response is `400` with `plumblineCode: latest-needs-repository`. An absent `jobId` gets `400` with the message `No jobId specified in the path` (OA:L388-L398). Section 7.3.4 gives the log rules.

### 7.3.3 Worker queue operations

[Section 4.8](04-discovery-scheduling.md) owns the semantics of worker queues, assignments and declared objects (EE-050 to EE-054, U-21, U-22). This section gives the wire rules. Each successful call of the 7 operations that change state writes one audit row with the result `ok`, also a call that changes nothing ([Section 8.3](08-auth-rbac-ui.md)). `listWorkerQueues` writes no audit row. Each successful call that changes a row also writes one `queue.changed` event (Section 7.9), if a sink takes typed events. A call that changes nothing writes no event. (Design decision, ADR-039.)

These rules apply to all 8 operations (design decision, ADR-037):

- Each change runs in one transaction. The transaction locks the `worker_queue` row of the queue with `FOR UPDATE` before its checks.
- An object is declared if its row has `declared = true`, or if the loaded YAML file declares the queue name or the assignment. Thus the API fails closed during a rollout of a new YAML file.
- A path `{queueName}` of `main`, `all` or `null` gets `400` `reserved-queue-name`. A path `{queueName}` that fails the pattern `^[a-z0-9_-]{1,64}$` gets `400` `invalid-parameter`.
- A body `name` or `queue` of `main`, `all` or `null`, where the operation refuses it, gets `400` `reserved-queue-name`. A body value that fails the pattern gets `400` `invalid-body`. The assign operations use the OA message.
- A `description` has at most 1024 bytes. It must not contain U+0000 or another control character of C0 (U+0001 to U+001F) or C1 (U+007F to U+009F), except tab and line feed. Else the response is `400` `invalid-body`.
- `description` is always a string in a `WorkerQueue` answer. An empty description is `""`.

| Operation | Rules |
| --- | --- |
| `listWorkerQueues` (EE-123) | The list has `main` first, with `locked: true` and `description: ""`, whatever the database row holds. Then the named queues follow by name. `jobs.pending` counts jobs in state `pending` by their effective queue at request time. `jobs.running` counts active jobs by their queue at dequeue time. An unknown `name` gives no row (OA:L455-L461). A `name` that fails the pattern `^[a-z0-9_-]{1,64}$` gets `400` `invalid-parameter`. |
| `createWorkerQueue` (EE-124) | The name must match `^[a-z0-9_-]{1,64}$` and must not be `main`, `all` or `null` (OA:L2344-L2371). The new queue has `locked: true` (OA:L416-L418). The response is `201` without a body and with `Location: /system/v1/queues/<name>`. A name that the YAML file declares gets `409` `declared-in-config`. Else a queue with the same name gets `409` with `plumblineCode: queue-exists`. |
| `updateWorkerQueue` (EE-125) | The body must have one or more of `description` and `locked` (OA:L2432-L2443). An empty `description` clears it. A reserved name gets `400` `reserved-queue-name`. An unknown queue gets `404` `queue-not-found`. A queue that the YAML file declares gets `409` with `plumblineCode: declared-in-config`. |
| `deleteWorkerQueue` (EE-126) | The API deletes the queue only if four conditions are true (U-21). `locked` is `false`, else `409` `queue-locked`. No assignment names the queue, else `409` `queue-assigned`. No job in state `pending` has it as its effective queue, else `409` `queue-in-use`. The YAML file does not declare it, else `409` `declared-in-config`. The API checks the conditions in this order and returns the first code that applies (Section 7.2 gives the `reason` rule). An unknown queue gets `404` `queue-not-found`. |
| `assignOrgQueue` (EE-127) | The body is `{"queue": "<name>"}`. `main`, `all`, `null` or a bad pattern get `400` with the OA message (OA:L590-L598). An organization without a row gets `404` with `org-not-found`. A removed organization keeps its row, so an assignment to it is possible. An unknown queue gets `404` with `queue-not-found`. A declared assignment gets `409` `declared-in-config`. A queue of a pool that allows commands gets `409` `exec-pool-queue` (TM-23). |
| `clearOrgQueue` (EE-128) | The response is `204`, also if no assignment exists. An organization without a row gets `404` `org-not-found`. A declared assignment gets `409` `declared-in-config`. |
| `assignRepoQueue` (EE-129) | The body is a named queue or `{"queue": "main"}`. `main` is an explicit assignment, not a clear operation (OA:L645-L651). `all` and `null` get `400` with the OA message (OA:L675-L683). A repository without a row, or with a `removed_at` time, gets `404` `repo-not-installed`. An unknown queue gets `404` `queue-not-found`. A declared assignment gets `409` `declared-in-config`. A queue of a pool that allows commands gets `409` `exec-pool-queue` (TM-23). |
| `clearRepoQueue` (EE-130) | The response is `204`, also if no assignment exists. Routing then falls back to the organization assignment, then to `main` (OA:L703). A repository without a row, or with a `removed_at` time, gets `404` `repo-not-installed`. A declared assignment gets `409` `declared-in-config`. |

The four assign and clear operations check in this order and return the first code that applies: the body (`400`), the path (`400` `invalid-org-repo`), the organization or repository (`404`), the queue (`404` `queue-not-found`), a declared assignment (`409` `declared-in-config`), then a queue of an exec pool (`409` `exec-pool-queue`). (Design decision, ADR-037.)

The check `queue-in-use` of `deleteWorkerQueue` comes after the check `queue-assigned`. The effective queue of a `pending` entry other than `main` comes from an assignment, so the check `queue-in-use` normally finds nothing. The API keeps it in the same transaction as a guard. CT-04 does not seed this case. (Design decision, ADR-037.)

OA documents no `409` for `updateWorkerQueue`, `assignOrgQueue`, `clearOrgQueue`, `assignRepoQueue` and `clearRepoQueue`. A `409` with `declared-in-config` occurs only if the YAML file declares the object. A `409` with `exec-pool-queue` occurs only for a queue of a pool that allows commands. Section 7.11 lists both as allowed differences.

### 7.3.4 Repository job operations

**`enqueueRepoJobPublic` (EE-131).** The path gives the repository. The body is optional. It is empty, `{}`, or `EnqueueJobOptions` with `checkedBranches` (OA:L2296-L2309). The enqueue rules and responses are the same as for `enqueueRepoJob`. Each `checkedBranches` item is a non-empty string of at most 255 bytes without a control character (U+0000 to U+001F or U+007F to U+009F), and the list has at most 100 items; else `400` `invalid-body`. (Design decision.) The reason is `api-request`. The Web UI uses the reason `web-ui` through its own call path ([Section 8.6](08-auth-rbac-ui.md)).

**Log content (EE-100).** The two log operations return JSON Lines as `text/plain` (OA:L2148-L2160). The API selects the source in this order:

1. The log of record: the debug `LOG_FILE` that the wrapper uploaded (Section 7.5, ADR-023).
2. For a job without that upload: the stdout chunks that the controller captured ([Section 5.11](05-execution.md)).
3. For an active job: the stdout chunks so far.

The API sends the stored lines without change. It reads the log in parts and holds at most 4 MiB for each download ([Section 3.5.5](03-data-model.md)). (Design decision, ADR-040.) The CLI writes `LOG_FILE` as JSON lines at level `debug` by default (`renovate/lib/logger/bunyan.ts:L56`, L75-L85).

**`LogsNotFound`.** The body has `message`, `jobId` and `logLocation` (OA:L2846-L2856). `message` is `log not found` if no log exists. It is `log expired` if the retention deleted the log (U-27). `logLocation` is the full address of the last attempt ([Section 3.5.3](03-data-model.md)): `job_artifact.location` of the stored debug log, else the address that the store of the row gives for the key `<org>/<repo>/<YYYYMMDD_HHmmss UTC>_<jobId>.log`, for example `s3://<bucket>/<prefix>/<key>`. For the store `postgres`, the address is the key. (Design decision, ADR-037.)

For `latest`, a repository without a finished job gets `LogsNotFound` with the nil UUID `00000000-0000-0000-0000-000000000000` as `jobId`. An unknown repository gets the same body with `plumblineCode` `repo-not-installed`. The reason: `jobId` has the format `uuid` (OA:L2846-L2856). (Design decision.)

A repository name in the query or in the body that is not UTF-8 text without U+0000 is a name that no row can have. (Design decision.)

```json
{
  "message": "log expired",
  "jobId": "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb",
  "logLocation": "coderpunch/h3xinfra/20261028_101530_fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb.log",
  "plumblineCode": "log-expired"
}
```

**`downloadJobLogsPublic` (EE-132).** `latest` is the job of the repository with the newest `completedAt` (OA:L1795-L1800). A job of another repository gets `404` `LogsNotFound`. If a path parameter is absent, the response is `400` with the message `Missing jobId or orgRepo path params` (OA:L843-L854).

**`getRepoJobs` (EE-133).** The list contains the active jobs and the finished jobs of the repository, newest `addedAt` first. The default `limit` is 20 (Section 7.2). An unknown repository gets `404`. The `JobReport` fields map like this:

| `JobReport` field | Source |
| --- | --- |
| `jobId`, `reason`, `addedAt`, `startedAt`, `completedAt`, `queueName` | Job or history columns |
| `status` | `pending` or `running` for an active job. For a finished job, the `TerminationSummary` value of [Section 5.9](05-execution.md). |
| `logLocation` | The full address of the log of the newest attempt, as for `LogsNotFound`. It is present only if the newest attempt has a `log_key`, the log is not expired (`completed_at` at or after now minus `retention.jobLogDays`), and a stored `debug-log` artifact or a `job_log_chunk` row exists. (Design decision, ADR-037.) |
| `artifactErrors` | `job_result.artifact_errors`, redacted by the ingest (Section 7.6, EE-079) |
| `error` | `name` and `message` of the job error, if one exists |
| `plumblineOutcome` | Extension field |

### 7.3.5 Reporting operations

Section 7.6 specifies the data of these operations. This section gives the filters and the shapes.

**State filters (EE-082).** OA defines the organization states by the installation status (OA:L1956-L1976). Plumbline maps them to SQL like this:

| Filter value | Organizations | Repositories |
| --- | --- | --- |
| `installed` (default) | `removed_at IS NULL` | `removed_at IS NULL` |
| `active` | `removed_at IS NULL AND NOT suspended` | — |
| `suspended` | `removed_at IS NULL AND suspended` | — |
| `uninstalled` | `removed_at IS NOT NULL` | `removed_at IS NOT NULL` |
| `all` | No filter | No filter |

The organization filter uses `removed_at`, not `enabled`. `org.enabled` means that the organization has an enabled repository, and a removal does not clear `suspended`. `OrgMeta.enabled` is the column `org.enabled`. (Design decision, ADR-037.)

The repository filter `status` takes one `RepositoryStatus` value. Without it, the list has all statuses (OA:L2001-L2010). The filter uses the inverse of the status map below: `unknown` selects the internal statuses `new` and `unknown`, `resource-limit` selects `resource-limit` and `kernel-out-of-memory`, and each other value selects the same internal status. (Design decision, ADR-037.)

The API decodes each stored JSON value of a report or a snapshot into typed values before it answers: the LibYears values, the dashboard and the rate-limit snapshot. A stored value that does not have the expected shape gives the zero value of the schema, and the API writes a warning to its log. Thus each answer passes the OA schema. (Design decision, ADR-037.)

**Status values in responses (EE-080, EE-084).** The API maps the internal status of [Section 5.9](05-execution.md) to the OA enum (OA:L3141-L3151). The internal status `new` becomes `unknown` (U-07). The internal status `kernel-out-of-memory` becomes `resource-limit` (ADR-022).

**`getOrgs` (EE-142).** Each item is `OrgMeta` (OA:L2976-L3012). `queueName` is the organization assignment, or `main`. `q` is a case-insensitive substring of the name. With RBAC, the list has only the organizations that the caller can access ([Section 8.4](08-auth-rbac-ui.md), U-34).

**`getOrgRepos` (EE-143).** Each item is `RepositoryInfo` (OA:L3068-L3096). `name` is the repository name without the organization. `queueName` is the effective queue. `q` is a case-insensitive substring of `name` (OA:L1319-L1335).

A value of `q` that is not UTF-8 text, or that has U+0000, gets `400` `invalid-parameter`, as the audit filters of Section 7.4.

**`getOrgStats` (EE-144, EE-151).** The response is `OrgReport` (OA:L3200-L3212). It has the `OrgMeta` fields and these counts:

| Field | Rule |
| --- | --- |
| `repositories.installed` | Repositories with `removed_at IS NULL` |
| `repositories.uninstalled` | Repositories with `removed_at IS NOT NULL` |
| `repositories.total` | Sum of the two |
| `renovateStatuses` | One count for each of the 8 `RepositoryStatus` values over the installed repositories, and `total` (EE-084). A status without repositories has the count 0. |
| `pullRequests` | `merged`, `open`, `ignored` and `total` of Section 7.6 (U-29) |

The API reads `repositories`, `renovateStatuses` and `pullRequests` from the `org_aggregate` row of the organization (Section 7.6). An organization without a row has the value 0 for each count. The ingest and the finalize keep the row current (U-49).

**`getRepositoryStats` (EE-146, EE-152).** The response is `RepositoryStats` (OA:L3249-L3284). `state` is `removed` if `removed_at` has a value, `org-suspended` if the organization is suspended, else `installed`. `status` is the mapped status. `pullRequestStats` has the counts of Section 7.6 for one repository. The API checks `limit` with the common rule, but `limit` has no other effect (U-46).

**`getPullRequests` (EE-145, EE-153).** Each item is `PullRequestStats` (OA:L3219-L3248). The order is by `prNumber`, highest first. The first `limit` rows go into the response, without a cursor. `state` takes `merged`, `closed`, `open` or `all`. Without `state`, the list has all states. An unknown repository gets `404` in `strict` mode and `[]` in `ee` mode. OA marks the operation `GitHub-Only`. Plumbline fills it from the report and from the platform webhooks. Thus it can serve other platforms in M7.

**`getRepositoryDashboard` (EE-147, EE-154).** The response is `RenovateDashboard` from the last report of the repository (Section 7.6). A repository without a report gets `200` with `{}`, because all fields of the schema are optional. A stored dashboard that does not have the shape of the schema also gives `{}` and a warning in the log. An unknown repository gets `404`.

**LibYears operations (EE-134, EE-138, EE-141, EE-149).** Each response is `LibYearsWithContext` (OA:L2934-L2975). Section 7.6 gives the values.

| Operation | `type` | `id`, `name` | `details` |
| --- | --- | --- | --- |
| `repoLibYears` | `repo` | Repository `id` and full name | Absent |
| `orgLibYears` | `org` | Organization `id` and name | With `details=true`: the installed repositories, highest total first, cut at `limit` |
| `systemLibYears` | `system` | `system` and `system` | With `details=true`: the organizations of the `state` filter, highest total first, cut at `limit` |

With RBAC, `systemLibYears` adds only the organizations where the caller has `org:write` (U-53). A system response without any organization has the value 0 for all totals and counts. It is not a `404`.

These rules apply to the LibYears values (design decision, ADR-037):

- The totals sum over all entities of the filter. `limit` cuts only the list `details`.
- An organization without an `org_aggregate` row has the value 0, and `updatedAt` is `coalesce(org.installed_at, org.created_at)`.
- A repository without a report has the value 0, and `updatedAt` is `coalesce(repo.installed_at, repo.created_at)`.
- A repository with a report whose `libyears` is `NULL` has the value 0, and `updatedAt` is the time of the report.
- In `details`, entries with the same total are in the order of the lower-case name, then in the numeric order of `id`.
- `systemLibYears` without a visible organization has `updatedAt` equal to the time of the request.
- In an organization or repository entry, `installed` is `removed_at IS NULL`, and `suspended` is `org.suspended`.
- If the sum of `systemLibYears` is not a finite number, the answer has the value 0, and the API writes a warning to its log. The entries of `details` keep their values. (Design decision.)

**Rate-limit operations (EE-139, EE-140, EE-155).** The controller stores the last GitHub snapshot of each organization ([Section 6.7](06-depot.md), EE-013). The API reads it.

| Item | Rule |
| --- | --- |
| `snapshot` | The stored `GET /rate_limit` body: `resources.core` and other resources, and `rate` (OA:L3013-L3045) |
| `updatedAt` | Time of the snapshot |
| `isStale` | `true` if `updatedAt` is older than `rateLimits.github.staleAfter` (`PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER`, default `10m`, as the EE default of CO:L476) (U-51) |
| Core usage | `used × 100 / limit` of `resources.core`. If `limit` is 0, the usage is 0. A `limit` or `used` value that is not a JSON number gives the usage 0. |
| `usagePercentage` filter | Core usage at or above the value. The value is a number from 0 to 100 (OA:L1829-L1837). |
| `stale` filter | `isStale` equal to the value |
| `sort=usage` | Highest core usage first (OA:L1845-L1853) |
| `q`, `state` | As for `getOrgs` (OA:L1139-L1140) |
| No snapshot | `getOrgRateLimitSnapshot` returns `204`. `getOrgRateLimitSnapshots` omits the organization. |
| Snapshot of an old installation | The API joins the snapshot on `installation_id`, as the gauges and the dispatcher do. A snapshot of another installation of the organization counts as no snapshot. (Design decision, ADR-037.) |

### 7.3.6 Package operations

Section 7.7 specifies the GraphQL operations (EE-117, EE-135, EE-136) and the package job triggers (EE-118, EE-137).

### 7.3.7 Metrics operation

`GET /metrics` on port 8080 (EE-113) has no authentication, as in OA (`security: []`, OA:L71). With `PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS=true`, it returns the Plumbline metrics and the Go runtime metrics in the Prometheus text format. Go runtime metrics replace the Node.js metrics of EE (EE-199). With the switch off, it returns `404` with `text/html`.

Port 9090 serves the same metrics on every role and is always on. [Section 10.4](10-operations.md) gives the metric catalogue. A network policy allows only Prometheus to reach port 9090 ([Section 11.5](11-security.md)).

### 7.3.8 Status response

The fields of `Status` map like this (OA:L2730-L2769):

| Field | Rule |
| --- | --- |
| `bootTime` | The start time of the `plumbline-api` process that answers |
| `platform` | `github` (M1 to M6) |
| `endpoint` | The configured platform endpoint, for example `https://api.github.com/` |
| `app.repositoryCount` | Repositories with `removed_at IS NULL` |
| `app.organizationCount` | Organizations with `removed_at IS NULL` |
| `scheduler` | `allJobs`, `hotJobs`, `coldJobs`, `cappedJobs` and `sync`, each with `cron` and `lastScheduling` from the scheduler state of [Section 4.4](04-discovery-scheduling.md) |
| `webhooks.lastValidWebhookReceived` | The newest `received_at` of a webhook that the inbox task mapped. The inbox task stores it in the `platform` row of [Section 3.2](03-data-model.md). |
| `jobs.history.processed` | Finished jobs with `completed_at` at or after `bootTime` |
| `jobs.history.lastEnqueueDate` | Newest `added_at` over active and finished jobs |
| `jobs.history.lastDispatchDate` | Newest `started_at` over active and finished jobs |
| `jobs.history.lastFinished` | The newest finished job as `FinishedJob` |
| `jobs.queue.size` | Jobs in state `pending` |
| `jobs.queue.inProgress` | Active jobs as `Job` |
| `renovateVersion` | The CLI version of the default pool image ([Section 5.3](05-execution.md)) |
| `license` | `{}` (EE-250) |
| `build` | Extension: `version`, `commit`, `renovateVersion`, `jobImageDigest` |

Each replica answers from the same database. Thus each replica gives the full status, but `bootTime` and `processed` belong to the replica that answers (U-20).

```json
{
  "bootTime": "2026-11-28T06:00:01.120Z",
  "platform": "github",
  "endpoint": "https://api.github.com/",
  "app": { "repositoryCount": 8, "organizationCount": 1 },
  "scheduler": {
    "allJobs": { "cron": "30 0 1 * *", "lastScheduling": "2026-11-01T00:30:00.000Z" },
    "hotJobs": { "cron": "0 * * * *", "lastScheduling": "2026-11-28T10:00:00.000Z" },
    "coldJobs": { "cron": "5 * * * *", "lastScheduling": "2026-11-28T10:05:00.000Z" },
    "cappedJobs": { "cron": "20 0 * * 0", "lastScheduling": "2026-11-22T00:20:00.000Z" },
    "sync": { "cron": "0 0,4,8,12,16,20 * * *", "lastScheduling": "2026-11-28T08:00:00.000Z" }
  },
  "webhooks": { "lastValidWebhookReceived": "2026-11-28T10:11:42.007Z" },
  "jobs": {
    "history": {
      "processed": 41,
      "lastEnqueueDate": "2026-11-28T10:11:52.007Z",
      "lastDispatchDate": "2026-11-28T10:12:03.550Z"
    },
    "queue": { "size": 2, "inProgress": [] }
  },
  "renovateVersion": "44.249.1",
  "license": {},
  "build": {
    "version": "0.3.0",
    "commit": "0123abc",
    "renovateVersion": "44.249.1",
    "jobImageDigest": "sha256:<digest>"
  }
}
```

The cron values in the example are the coderpunch values: HOT and COLD of [Section 9.7](09-configuration.md), the other ones at their defaults ([Section 9.2](09-configuration.md)). The other values are examples.

Sources: OA:L60-L1552 (all 35 operations), OA:L1795-L1799, OA:L1956-L2010, OA:L2296-L2336, OA:L2489-L2502, OA:L2554-L2626, OA:L2730-L2856, OA:L2934-L3284; renovate/lib/logger/bunyan.ts:L51-L85; CO:L476; r1 EE-080, EE-082 to EE-084, EE-100, EE-113 to EE-147, EE-149, EE-151 to EE-155, EE-199, EE-250, U-07, U-14, U-17, U-20 to U-24, U-27, U-28, U-34, U-43, U-46, U-51, U-53; ADR-004, ADR-011, ADR-016, ADR-021, ADR-022, ADR-023, ADR-028, ADR-037; ADR-039; TM-23; P2 §7.2; P1 §7.2; P3 §7.1; OD-3; requirements FR-API-001, FR-API-004, FR-API-013 to FR-API-018, FR-RPT-009, FR-RPT-011, FR-RPT-013.

## 7.4 Plumbline extension API

The extension API serves functions that EE does not have. Its paths start with `/plumbline/v1/`. `plumbline-api` serves its own OpenAPI 3.1 file at `GET /plumbline/v1/openapi.yaml`. The extension API uses the error model, the pagination and the headers of Section 7.2, always in `strict` mode. (ADR-011.)

The contract file is `api/plumbline-v1.yaml` (OpenAPI 3.1) in the repository `coderpunch/plumbline`. `GET /plumbline/v1/openapi.yaml` serves this file. The tables of this section are the normative content of the file. Test CT-05 compares the file with the server (Section 7.11). A field name is in camel case. "Timestamp" is the string form of Section 7.2. (Design decision.)

| Method and path | Function | Authentication | Milestone |
| --- | --- | --- | --- |
| `GET /plumbline/v1/openapi.yaml` | The OpenAPI file of the extension API | None | M1 |
| `GET /plumbline/v1/jobs/{jobId}` | One job with all Plumbline fields ("Job detail") | R or G `repo:read` or `org:write` on the repository of the job | M1 |
| `POST /plumbline/v1/jobs/{jobId}/cancel` | Cancel a job | R or G `repo:write` or `org:write` on the repository of the job | M1 |
| `GET /plumbline/v1/jobs/{jobId}/log/stream` | Live log as server-sent events | R or G `repo:read` or `org:write` on the repository of the job | M4 |
| `GET /plumbline/v1/repos/{orgRepo}/-/post-run` | `PostRunRepositoryInfo` of the last finished job (EE-083) | R or G `repo:read` or `org:write` | M3 |
| `GET /plumbline/v1/pools` | Pools, their queues, caps and active jobs ("Pools") | G `system` | M3 |
| `GET /plumbline/v1/depot/stats` | `depot-http` statistics for each host and result ("Depot administration") | G `system` | M2 |
| `POST /plumbline/v1/depot/purge` | Delete `depot-http` entries for one URL or one host (L2) | G `system` | M2 |
| `POST /plumbline/v1/depot/kv/purge` | Delete all `depot-kv` keys of one trust domain prefix (L1) | G `system` | M2 |
| `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` | Delete the newest repository cache generation of one repository (L3) | G `system` | M2 |
| `DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache` | Delete all repository cache generations of one repository (L3) | G `system` | M2 |
| `GET /plumbline/v1/api-keys`, `POST /plumbline/v1/api-keys` | List or create API keys ([Section 8.3](08-auth-rbac-ui.md); "API keys") | G `system` | M3 |
| `DELETE /plumbline/v1/api-keys/{id}` | Revoke an API key ("API keys") | G `system` | M3 |
| `GET /plumbline/v1/audit` | Audit log, newest first, with filters, `limit` and `cursor` ("Audit log") | G `system` | M3 |

All paths except the OpenAPI file need the master switch and `api.enableExtension` (Section 7.1). The server API secret meets every row. [Section 8.4](08-auth-rbac-ui.md) owns the grants and the roles of the Web UI.

The contract file holds only the operations that the release serves. Thus the live log stream comes into the file in M4. Test CT-05 checks that the paths of the file are the extension routes of the server. At M3, the file has the version `1.2.0` and 14 operations. (Design decision, ADR-037.) At M4, the file has the version `1.3.0` and 15 operations: M4 adds the live log stream, a compatible change of the minor version. (Design decision, ADR-038.)

The contract file declares three security schemes: `serverApiSecret`, `plumblineApiKey` (HTTP bearer, `bearerFormat: plb_<id>_<secret>`) and `githubRoleBasedAccessControl`. Only the four scoped rows (job detail, cancel, the live log stream and post-run) list `githubRoleBasedAccessControl` (Section 8.4). Thus a platform token can read the live log stream with RBAC on, and gets `403` with RBAC off (ADR-038). The file copies the OA schemas `PostRunRepositoryInfo` and `PostRunPullRequestSummary` with the MIT notice of OA. A test checks that each copy has the same members as OA. (Design decision, ADR-037.)

The contract file gives these operation IDs. "Depot administration" gives the IDs of the 5 depot operations (ADR-036, ADR-037):

| Method and path | Operation ID |
| --- | --- |
| `GET /plumbline/v1/openapi.yaml` | `getPlumblineOpenAPI` |
| `GET /plumbline/v1/jobs/{jobId}` | `getJobDetail` |
| `POST /plumbline/v1/jobs/{jobId}/cancel` | `cancelJob` |
| `GET /plumbline/v1/jobs/{jobId}/log/stream` | `streamJobLog` |
| `GET /plumbline/v1/repos/{orgRepo}/-/post-run` | `getPostRunRepositoryInfo` |
| `GET /plumbline/v1/pools` | `listPools` |
| `GET /plumbline/v1/api-keys` | `listApiKeys` |
| `POST /plumbline/v1/api-keys` | `createApiKey` |
| `DELETE /plumbline/v1/api-keys/{id}` | `revokeApiKey` |
| `GET /plumbline/v1/audit` | `listAuditLog` |

### Cancel

`POST /plumbline/v1/jobs/{jobId}/cancel` has no body. The API applies these rules. [Section 5.10](05-execution.md) specifies what the controller does.

| Job state | Action of `plumbline-api` | Response |
| --- | --- | --- |
| `pending` | Deletes the entry. Writes a history row with outcome `cancelled` and EE status `purged`. | `200` `{"jobId": "<id>", "state": "cancelled"}` |
| `claimed`, `starting`, `running`, `finishing` | Inserts a `job_cancel` row and sends `NOTIFY plumbline_jobs` with the payload `cancel` ([Section 3.3](03-data-model.md)). The controller stops the Pod. From now on, the job API refuses the repository cache of the job (Section 7.5). | `202` `{"jobId": "<id>", "state": "cancel-requested"}` |
| Finished | No action | `409` with `plumblineCode: job-finished` |
| Unknown | No action | `404` with `plumblineCode: job-not-found` |

### Live log stream

`GET /plumbline/v1/jobs/{jobId}/log/stream` returns `text/event-stream`. The source is the stdout chunks of the job ([Section 5.11](05-execution.md)). The API reads new chunks each 1 s (initial) and sends one event for each JSON line:

```text
id: 17:4
event: log
data: {"level":30,"msg":"Repository started","repository":"coderpunch/h3xinfra","logContext":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","time":"2026-11-28T10:12:05.002Z"}

event: end
data: {"jobId":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","status":"success"}
```

The event `id` is `<chunk seq>:<line number in the chunk>`. A client that reconnects sends `Last-Event-ID`. The stream then continues after that line. The event `end` follows when the job ends. A comment line `: keep-alive` goes out each 15 s (initial).

These rules apply to the stream at `/plumbline/v1` and to the stream of the Web UI ([Section 8.6](08-auth-rbac-ui.md)). (Design decision, ADR-038.)

- The chunk `seq` counts across the attempts of a job ([Section 5.11](05-execution.md)). Thus an `id` names one line of the job, also after a retry. The line number starts at 0 and counts each line of the chunk, also a line that is not JSON and thus has no event. Thus the `id` values stay the same at each read.
- A JSON line holds one JSON object. A carriage return in a JSON line ends a `data:` field, so the line goes out as several `data:` fields.
- `Last-Event-ID` has the form `<digits>:<digits>`. Another value gets `400` `invalid-parameter` before the stream starts. An `id` after the stored chunks is valid: the stream waits for these lines. The stream has no query parameter, and it starts at the first line without `Last-Event-ID`.
- A job that does not exist, or that belongs to another repository on the UI path, gets `404` `job-not-found` before the stream starts. A `pending` job gets keep-alive comments until its first chunk.
- A job that ended before the connection gets the stored lines after the position, then `end`, then the close. Without stored chunks, for example after the retention, it gets only `end`.
- When the job ends, the server reads the chunks one more time and then sends `end`. A chunk that the controller commits after this read is only in the log of record (Section 5.11).
- The `status` of `end` is the EE status of the job, as `JobReport` and the job detail show it.
- The server closes each stream 4 minutes (initial) after its start, also while lines arrive. The close sends no event. The client then connects again with `Last-Event-ID`. The stream sends no `retry:` field. A client closes the connection at `end`. Thus a revoked key or a deleted session stops a stream within 4 minutes.
- Each replica reads the chunks of one job one time each second for all its streams of that job.
- A stream above the cap of the replica (Section 7.1) gets `503` with `Retry-After: 10` (initial) and `plumblineCode: too-many-streams`, before the stream starts. The UI path answers `503` with `Retry-After` and the error page. Plumbline has no metric for the cap.
- At the start of the drain of a replica ([Section 10.1](10-operations.md)), the server ends each open stream without `end`. The clients then connect again to another replica. A stream that starts in the drain gets `200` and ends at once. A job that the retention removes during the stream ends it without `end`.
- `HEAD` gets `200` with the headers of the stream and no body. It reads no chunk.

### Post-run repository information

`PostRunRepositoryInfo` is in OA, but only the internal schema `PostRunResults` refers to it (OA:L3097-L3127, OA:L3532-L3545). Plumbline serves it on the extension path:

| Field | Rule |
| --- | --- |
| `status` | The mapped status of the repository row (Section 7.3.5) |
| `result` | `repo_report.result`: the CLI `result` of the `Repository finished` line of the newest attempt of the last finished job (Section 7.6). `""` if the value is `null`. |
| `prStats` | `merged`, `open`, `closed` and `total` bot pull requests of the repository (`PostRunPullRequestSummary`). The API counts the `pull_request` rows at the request, as for `getRepositoryStats`. `total` counts all bot pull request rows, also the ignored rows. The response always has `prStats`, though OA makes it optional. |
| `isStale` | `true` if the last finished job is older than two intervals of the scheduler that selects the repository now (U-10). The rules follow this table. |

A repository without a finished job gets `404` `job-not-found` with the message `the repository has no finished job`. An unknown repository gets `404` `repo-not-installed`. A removed repository is served (Section 7.2). (Design decision, ADR-037.)

[Section 4.4](04-discovery-scheduling.md) tells which scheduler selects a repository. `isStale` follows these rules (design decision, ADR-037):

1. A repository that no scheduler selects has `isStale: false`. These are a repository with `enabled = false`, a removed repository, and a repository of an organization that is suspended or removed (Section 4.4.1).
2. The candidates are HOT, COLD, CAPPED and ALL, with the value of a repository rule in place of the global value (Section 4.4.7). A candidate counts if its status set contains the current status of the repository, and its value is a cron expression or `always`.
3. The interval of a cron expression is `Next(Last(now)) − Last(now)` in the zone of the top-level key `timeZone` (Section 9.2). The interval of `always` is `schedulers.alwaysMinInterval`.
4. `isStale` is `true` if now minus `completedAt` of the last finished job is above two times the smallest interval of the candidates.
5. A scheduler with the value `off` is not a candidate. No candidate, or no finished job, gives `false`.

### Depot administration

The API forwards the `depot-http` paths to the admin port 8445 of each `depot-http` replica. It finds the replicas through the DNS records of the headless Service `depot.http.replicaService`, default `depot-http-headless` ([Section 6.6](06-depot.md), ADR-027). The expected set is each ordinal of the StatefulSet, also a replica that is not ready. A replica without a DNS record or without an answer counts as failed. The body of `POST /plumbline/v1/depot/purge` is `{"url": "<url>"}` or `{"host": "<host>"}`, with the checks of Section 6.6. A body that fails them gets `400` `invalid-body`. The response is `200` with exactly `{"deleted": <count>}`, the sum over the replicas. Only the `502` body has `replicas[].deleted`.

The admin client has these rules (design decision, ADR-036):

- It calls the replicas in parallel, each with a timeout of 10 s (a constant of the code).
- It sends line 1 of `depot.http.adminTokenFile` as the bearer token.
- It trusts only the internal CA ([Section 11.8](11-security.md)). The TLS server name is the Pod name of the replica, for example `depot-http-0.depot-http-headless.plumbline.svc`. The minimum TLS version is 1.2.
- A timeout gives `timeout`. A refused connection, a DNS failure and a TLS failure give `unreachable`. A status other than `200` gives `status-<code>`, for example `status-401`. A `200` whose body does not decode gives `invalid-answer`.
- With `depot.http.enabled: false`, the stats read and the purge get `404` `depot-disabled`. The API sends no call.

`GET /plumbline/v1/depot/stats` returns `200` with this object, if each replica answers:

| Field | Type | Null rule | Meaning |
| --- | --- | --- | --- |
| `total` | `DepotStats` | Never `null` | The sum over the replicas |
| `replicas` | array of object | Never `null` | One entry for each replica, in the order of the Pod names |
| `replicas[].replica` | string | Never `null` | The Pod name, for example `depot-http-0` |
| `replicas[].stats` | `DepotStats` | Absent if the replica did not answer | The answer of `GET /admin/v1/stats` of the replica |
| `replicas[].deleted` | integer | Only in the answer to a purge call | The count of entries that the replica deleted |
| `replicas[].error` | string | Absent if the replica answered | `timeout`, `unreachable`, `invalid-answer` or `status-<code>` |

`DepotStats` has the two fields of Section 6.6. `hosts` is a map from the host to its counts. `total` has the counts of all hosts. The counts are the integers `entries`, `bytes`, `hit`, `miss` and `error`. Thus the sum over the replicas is at `total.total`. The contract file explains this form.

If one or more replicas do not answer a purge or stats call, the response is `502` with `plumblineCode: depot-partial`. The body is the `ErrorResponse` and the list `replicas` of this table. An entry of a replica that answered has `stats` or `deleted`. An entry of a replica that did not answer has `error`. The body has no `total`. The caller can send the call again.

```json
{
  "reason": "Bad Gateway",
  "message": "1 of 2 depot-http replicas did not answer",
  "url": "https://plumbline.lan.example/plumbline/v1/depot/purge",
  "plumblineCode": "depot-partial",
  "replicas": [
    { "replica": "depot-http-0", "deleted": 3 },
    { "replica": "depot-http-1", "error": "timeout" }
  ]
}
```

The other three operations act on L1 and L3 ([Section 6.5](06-depot.md), "Invalidation"):

| Operation | Request | Action | Response |
| --- | --- | --- | --- |
| `POST /plumbline/v1/depot/kv/purge` | `{"domain": "<domainId>"}`, for example `{"domain": "coderpunch"}` | The API inserts one task `depot-kv-purge` with executor `controller` and the domain in `payload` ([Section 4.10](04-discovery-scheduling.md)). The dedup key of the task is `depot-kv-purge:<domainId>` ([Section 4.10](04-discovery-scheduling.md)). If an equal task waits, the API inserts no second task. The controller deletes the keys of the prefix `plb:<domainId>:` page by page ([Section 6.5](06-depot.md)). | `202` with `{"taskId": "<id>"}`: the new task, or the task that waits. A domain ID that does not match the pattern of Section 6.3, or that is not a known domain, gets `404` `domain-not-found`. The known domains are each tenant ID, and `<tenantId>.<credentialSetId>` for each tenant and each `repositoryRules` entry with `hostRulesFiles`. With `depot.kv.enabled: false`, the call gets `404` `depot-disabled`. (Design decision, ADR-036.) |
| `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` | No body | The API deletes the newest `repo_cache` generation of the repository in one transaction. The previous copy is then the current copy ([Section 6.2](06-depot.md)). | `200` with `{"deletedGeneration": <n>, "currentGeneration": <n or null>}`. No stored copy gets `404` `repo-cache-not-found`. |
| `DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache` | No body | The API deletes all `repo_cache` rows of the repository. | `200` with `{"deleted": <count>}`, also for 0 |

A job of the repository that runs during a roll back or a delete can still upload a new copy. The upload rules of Section 7.5 apply to it. The roll back and the delete lock the `repo` row with `FOR UPDATE` first. Thus they and an upload of the same repository run one after the other ([Section 3.8](03-data-model.md), ADR-036). A repository that the database does not have gets `404` `repo-not-installed`. The roll back and the delete also accept a removed repository and a repository of a suspended installation, so that an administrator can remove a bad copy at once. (Design decision, ADR-036.)

Each call of the four depot operations that change state writes one audit row: the two purges, the roll back and the delete ([Section 8.3](08-auth-rbac-ui.md)). The stats read writes no audit row. (Design decision.)

The contract file gives these operation IDs (ADR-036):

| Method and path | Operation ID |
| --- | --- |
| `GET /plumbline/v1/depot/stats` | `getDepotStats` |
| `POST /plumbline/v1/depot/purge` | `purgeDepotHttp` |
| `POST /plumbline/v1/depot/kv/purge` | `purgeDepotKv` |
| `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` | `rollbackRepoCache` |
| `DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache` | `deleteRepoCache` |

### Job detail

`GET /plumbline/v1/jobs/{jobId}` returns `200` with one object. The source is the `job` row of an active job, or the `job_history` row of a finished job ([Section 3.2](03-data-model.md)). An unknown job gets `404` `job-not-found`. The EE operations do not change: they do not return `flags`.

| Field | Type | Null rule | Meaning |
| --- | --- | --- | --- |
| `jobId` | string (UUID) | Never `null` | The job ID |
| `repository` | string | Never `null` | The repository full name |
| `organizationName` | string | Never `null` | The organization name |
| `state` | string | Never `null` | `pending`, `claimed`, `starting`, `running` or `finishing` for an active job; `finished` for a history row |
| `status` | string | Never `null` | The value of `JobReport.status` (Section 7.3.4) |
| `plumblineOutcome` | string | `null` for an active job | The outcome enum of [Section 5.9](05-execution.md) |
| `flags` | array of string | Never `null`; `[]` if empty | The outcome flags of Section 5.9: `child-oom`, `logged-errors`, `ingest-timeout`, `no-report`. The source is the column `flags` of `job_history` (ADR-026). An active job has `[]`. |
| `reason` | string | Never `null` | The job reason |
| `priority` | integer | Never `null` | The priority |
| `checkedBranches` | array of string | Never `null`; `[]` if empty | The checked branches of the request |
| `requestedBy` | string | `null` if no actor asked for the job | The actor of the request |
| `triggerRef` | string | `null` if absent | The webhook delivery ID or the scheduler fire |
| `addedAt` | timestamp | Never `null` | Time of the enqueue |
| `notBefore` | timestamp | `null` for a finished job | Earliest claim time |
| `claimedAt` | timestamp | `null` in state `pending`, and for a job that ended in state `pending` | Time of the newest claim |
| `startedAt` | timestamp | `null` before the state `running` | Start time of the container of the newest attempt |
| `lastAlive` | timestamp | `null` before the controller stored the first stdout chunk of the newest attempt | Time of the newest stored log line |
| `completedAt` | timestamp | `null` for an active job | Time of the history row |
| `durationMs` | integer | `null` for an active job | Run time of the job |
| `attempts` | integer | Never `null` | Count of the attempts |
| `queueName` | string | `null` only for a job that ended in state `pending` | The rule of `Job.queueName` (Section 7.3.2): the effective queue in state `pending`, else the column `queue_at_dequeue` |
| `pool` | string | `null` in state `pending`, and for a job that ended in state `pending` | The pool that claimed the job. The claim writes it. |
| `sizeClass` | string | `null` in the states `pending` and `claimed`, and for a job that ended before the state `starting` | `s`, `m` or `l`. The change to `starting` writes it. |
| `imageDigest`, `renovateVersion` | string | `null` in the states `pending` and `claimed`, and for a job that ended before the state `starting` | The job image digest and its CLI version. The change to `starting` writes them. |
| `podName` | string | `null` in the states `pending` and `claimed`; `null` if the newest attempt had no Pod; `null` for a caller without `system` | The Pod of the newest attempt. For a finished job, the source is the newest `job_attempt` row. |
| `nodeName` | string | `null` before the state `running`; `null` if the newest attempt did not start; `null` for a caller without `system` | The node of the newest attempt. For a finished job, the source is the newest `job_attempt` row. |
| `cancelRequested` | boolean | Never `null` | `true` if the job has a `job_cancel` row |
| `logLocation` | string | `null` in state `pending`, and for a job that ended in state `pending` | The log key of the newest attempt (Section 7.3.4). The claim writes it, thus it can name a log that does not exist yet. |
| `exitCode` | integer | `null` if no container ended | The exit code that Kubernetes reported |
| `k8sReason` | string | `null` if absent | The container reason, for example `OOMKilled` |
| `error` | object | `null` if the job has no error | `name` and `message`, as in `JobReport.error` |
| `repositoryStatusAfter` | string | `null` for an active job, or if the status did not change | The repository status after the job, as an OA `RepositoryStatus` value |
| `retriedInto` | string (UUID) | `null` if no retry followed | The job ID of the retry |
| `peakDiskBytes` | integer | `null` if the wrapper sent no disk data | The largest disk use |
| `peakMemoryBytes` | integer | Always `null` in version 1 (ADR-031) | Reserved |
| `result` | object | `null` before the ingest wrote `job_result` | The checked CLI data of the newest attempt (next table) |
| `artifactErrors` | object | `null` if absent | The map of `JobReport.artifactErrors` |
| `attemptList` | array of object | Never `null`; `[]` in state `pending` before the first claim | One entry for each `job_attempt` row, oldest first (table after the next one) |

| Field of `result` | Type | Null rule | Source column of `job_result` |
| --- | --- | --- | --- |
| `cliStatus`, `cliResult` | string | `null` if the check of Section 7.6 failed | `cli_status`, `cli_result` |
| `exitCodeReported` | integer | `null` without `JobStats` | `exit_code_reported` |
| `reportPresent`, `debugLogPresent`, `repoCacheStored` | boolean | Never `null` | Same names |
| `diskUsedBytes` | integer | `null` without disk data | `disk_used_bytes` |
| `contentCreated` | integer | `null` without a debug log | `content_created` |
| `httpRequests` | object | Never `null`; `{}` if empty | `http_requests`: a map from the host to the request count |

| Field of an `attemptList` entry | Type | Null rule | Source column of `job_attempt` |
| --- | --- | --- | --- |
| `attempt` | integer | Never `null` | `attempt` |
| `claimedAt` | timestamp | Never `null` | `claimed_at` |
| `startedAt` | timestamp | `null` if the attempt did not reach the state `running` | `started_at` |
| `endedAt` | timestamp | `null` while the attempt is active | `ended_at` |
| `pool`, `queueName` | string | Never `null` | `pool`, `queue_name` |
| `podName` | string | `null` if the attempt did not reach the state `starting`; `null` for a caller without `system` | `pod_name` |
| `nodeName` | string | `null` if the attempt did not reach the state `running`; `null` for a caller without `system` | `node_name` |
| `outcome` | string | `null` while the attempt is active | `outcome` |
| `flags` | array of string | Never `null`; `[]` if empty | `flags` (ADR-026) |
| `exitCode` | integer | `null` if absent | `exit_code` |
| `k8sReason` | string | `null` if absent | `k8s_reason` |
| `logLocation` | string | Never `null` | `log_key` |

The response never has these columns: `valkey_user`, `token_expires_at`, `claimed_epoch` and the data of `job_token`. (Design decision.)

### Pools

`GET /plumbline/v1/pools` returns `200` with a JSON array. It has one object for each pool of the configuration ([Section 9.2](09-configuration.md)), in the order of the YAML file. The operation has no parameters and no cursor.

| Field | Type | Null rule | Meaning |
| --- | --- | --- | --- |
| `name` | string | Never `null` | `pools[].name` |
| `queues` | array of string | Never `null` | `pools[].queues`; `all` is the wildcard |
| `class` | string | Never `null` | The size class `s`, `m` or `l` |
| `image` | string | Never `null` | The job image with its digest, from the configuration |
| `renovateVersion` | string | `null` if the controller did not read the image label yet | The CLI version label of the image, from the `pool_state` row of the pool |
| `exec` | boolean | Never `null` | `true` if the pool allows commands (rule 2 of the read-only rules of [Section 6.3](06-depot.md)) |
| `caps.maxConcurrentJobs` | integer | Never `null` | The cap of active jobs of the pool |
| `caps.jobTimeoutMinutes` | integer | Never `null` | The job timeout of the pool |
| `depot` | object | Never `null` | The effective switches `kv` (`rw`, `ro` or `off`), `http`, `state` and `mergeConfidence` ([Section 6.8](06-depot.md)) |
| `activeJobs` | array of object | Never `null`; `[]` if empty | The active jobs that the pool claimed, by `claimedAt`, then by `jobId`. Each entry has `jobId`, `repository`, `state`, `sizeClass` (`null` before the state `starting`) and `startedAt` (`null` before the start). |
| `configCheck.state` | string | Never `null` | The state of the configuration check of the pool: `pending`, `running`, `passed`, `failed` or `error` ([Section 5.16](05-execution.md), ADR-025). It is `pending` if no `pool_check` row has the current checksum. |
| `configCheck.configChecksum` | string | Never `null` | The current checksum of the pool configuration: `pool_state.config_checksum`. Without a `pool_state` row, the checksum of the newest `pool_check` row of the pool, else `""`. |
| `configCheck.message` | string | `null` if absent | The column `message` of the row: the end of the validator output, or the reason of an `error` |
| `configCheck.finishedAt` | timestamp | `null` before the end of the check | The end time of the last attempt of the check |

The dispatch gate `config-check` of a pool is open only if `configCheck.state` is `passed` (Section 5.16).

The API cannot compute the checksum of Section 5.16.2, because the controller alone reads the files of the check configuration (ADR-013). Thus the controller leader writes the table `pool_state` ([Section 3.2.14](03-data-model.md)): at each computation of a checksum and at each image check, in a fenced transaction. It deletes the row of a pool that the configuration no longer has. `configCheck` uses the `pool_check` row of the checksum of `pool_state`. A database of schema 1 has no `pool_state` table. The API then answers `renovateVersion: null`, and `configCheck` uses the newest `pool_check` row of the pool. (Design decision, ADR-037.)

### Audit log

`GET /plumbline/v1/audit` returns `200` with a JSON array of audit items, newest first. It uses the `limit` and cursor rules of Section 7.2, with the `Link` and `x-next-cursor` headers. The source is the table `audit_log` (Section 3.2).

| Query parameter | Rule |
| --- | --- |
| `actor` | Exact match of `actor` |
| `action` | Exact match of `action` |
| `from` | Timestamp. Only items with `at` at or after the value. |
| `to` | Timestamp. Only items with `at` before the value. |
| `limit`, `cursor` | Section 7.2 |

A `from` or `to` value that is not a timestamp gets `400` with `plumblineCode: invalid-parameter`. `from` and `to` accept each RFC 3339 form. The answer uses the form of Section 7.2. A `from` value after the `to` value gives an empty list. An `actor` or `action` value above 256 bytes gets `400` `invalid-parameter`. An `actor` or `action` value that is not UTF-8 or that has NUL gets `400` `invalid-parameter`. The primary key serves the keyset. (Design decision, ADR-037.)

| Field | Type | Null rule | Meaning |
| --- | --- | --- | --- |
| `id` | string | Never `null` | The row ID as a decimal string |
| `at` | timestamp | Never `null` | Time of the action |
| `actor` | string | Never `null` | The principal, never a secret |
| `actorKind` | string | Never `null` | `server-secret`, `api-key`, `oidc`, `gateway`, `github` or `system` |
| `action` | string | Never `null` | The action name |
| `target` | string | `null` if the action has no single object | The object of the action, in the form `<kind>:<name>` |
| `result` | string | Never `null` | `ok`, `denied` or `failed` |
| `details` | object | Never `null`; `{}` if empty | More data of the action |

"Audit catalogue" in Section 8.3 gives the full list of the `action` names, the kinds of `target` and the keys of `details` for each action. For the results `denied` and `failed`, `details` also has the key `code` with the `plumblineCode` of the answer. The key is present only when the answer has a `plumblineCode`. A `401` has no body and thus no `code`.

### API keys

Section 8.3 owns the key format, the scopes and the lifetime rules. This subsection gives the wire shapes. The object `ApiKey` has these fields:

| Field | Type | Null rule | Meaning |
| --- | --- | --- | --- |
| `id` | string | Never `null` | The key ID, the `<id>` part of the key |
| `name` | string | Never `null` | The name that the creator gave |
| `scopes` | array of string | Never `null`; one or more items | Scopes in the grammar of Section 8.3 |
| `createdBy` | string | Never `null` | The principal that made the key |
| `createdAt` | timestamp | Never `null` | Time of the create call |
| `expiresAt` | timestamp | Never `null` | End of the lifetime |
| `lastUsedAt` | timestamp | `null` before the first use | Last successful check |
| `revokedAt` | timestamp | `null` for a key that is not revoked | Time of the revoke call |

| Operation | Request | Response |
| --- | --- | --- |
| `POST /plumbline/v1/api-keys` | JSON object with `name` (string, 1 to 100 Unicode code points, without a control character), `scopes` (array of one or more scope strings) and the optional `expiresIn` (a Go duration string, for example `2160h` or `90m`). The schema refuses other fields. | `201` with the `ApiKey` fields and the field `secret`. `secret` is the full key `plb_<id>_<secret>`. It appears only in this response. |
| `GET /plumbline/v1/api-keys` | — | `200` with a JSON array of `ApiKey`, newest `createdAt` first, without a cursor. An item never has `secret` and never has the hash. |
| `DELETE /plumbline/v1/api-keys/{id}` | — | `204`, also for a key that is revoked already. An unknown `id` gets `404` `api-key-not-found`. |

The create call applies these checks:

- Without `expiresIn`, the lifetime is `api.keys.defaultLifetime`. A value above `api.keys.maxLifetime`, or a value that is not a positive duration, gets `400` `invalid-body`. Each positive duration up to `api.keys.maxLifetime` is valid.
- A `name` with a control character, or with more than 100 code points, gets `400` `invalid-body`.
- A scope that fails the grammar gets `400` `invalid-body`. The API removes a duplicate scope and keeps the order of the first occurrences.
- A scope that the caller does not hold gets `403` (Section 8.3).

The rules for `name`, for the lifetime and for a duplicate scope are a design decision (ADR-037).

Sources: OA:L3097-L3127, OA:L3532-L3545; r1 EE-083, U-10; ADR-009, ADR-011, ADR-012, ADR-013, ADR-014, ADR-023, ADR-025, ADR-026, ADR-027, ADR-031, ADR-036, ADR-037, ADR-038; Section 4.4; P2 §7.9; P1 §7.1; P3 §7.6; I-04; Section 3.2, Section 5.9, Section 5.16, Section 6.2, Section 6.5, Section 6.6, Section 8.3, Section 9.2; requirements FR-API-020, FR-RPT-010, FR-DEPOT-011.

## 7.5 Job API (I-02)

The job API is the only interface between a job VM and the control plane after the start of the job. It replaces the internal Worker API of EE (EE-112, U-13). `plumbline-api` serves it on port 8444 with TLS from the internal CA (Q14). Only Pods in `plumbline-jobs` can reach the port ([Section 5.7](05-execution.md)). The controller never receives job uploads (ADR-013).

### Credential

The job Secret has the files `job-api` and `job-token` (I-01, [Section 5.2](05-execution.md)). They hold the job API URL `https://plumbline-api.plumbline.svc:8444` and the job API token. The token has 256 random bits. PostgreSQL holds only its SHA-256 hash, in the table `job_token` ([Section 3.2](03-data-model.md), ADR-008).

| Rule | Value |
| --- | --- |
| Header | `Authorization: Bearer <job API token>` |
| Scope | One attempt of one job, thus one repository and one tenant |
| Check | `plumbline-api` hashes the presented token and reads the `job_token` row of the hash |
| Valid | `revoked_at` is empty and `expires_at` is in the future |
| `expires_at` | At dispatch: the deadline of the job plus the grace. At the Pod end: now plus `limits.jobTokenGrace` (initial 60 s, the ingest wait of ADR-013; [Section 9.2](09-configuration.md)). [Section 3.3](03-data-model.md) gives the SQL. |
| Not valid, expired or revoked | `401` without a body |
| Other credentials | Port 8444 accepts no other credential ([Section 8.4](08-auth-rbac-ui.md)). |

### Endpoints

| Method and path | Request body | Limit | Success | Errors |
| --- | --- | --- | --- | --- |
| `GET /job/v1/repo-cache` | — | — | `200` with the stored repository cache file without change. The API sends `Content-Encoding: gzip` if the request allows it. | `401`; `404`: no cache exists, or the repository is no longer in the tenant of the token |
| `PUT /job/v1/stats` | `JobStats` JSON | 64 KiB (fixed) | `204` | `400`, `401`, `409`, `413`, `415` |
| `PUT /job/v1/log` | The debug log, JSON Lines | `limits.uploads.logMaxBytes`, 128 MiB (initial) | `204` | `401`, `409`, `415` |
| `PUT /job/v1/report` | The CLI report of `reportType: file` | `limits.uploads.reportMaxBytes`, 16 MiB (initial) | `204` | `400`, `401`, `409`, `413`, `415` |
| `PUT /job/v1/repo-cache` | The repository cache file of the `local` type | `depot.state.maxBytes` of [Section 6.2](06-depot.md), 32 MiB (initial) | `204` | `400`, `401`, `409`, `413`, `415`, `422` |

The wrapper of [Section 5.3](05-execution.md) sends the uploads in the order of the table. One try of an upload lasts at most until its upload deadline, 300 s after the start of the uploads (Section 5.3.3). Thus the handler of each `PUT` route sets a read deadline of 300 s (initial) for the body, in place of the `ReadTimeout` of 60 s (Section 7.1, ADR-030). It sends each body with `Content-Type: application/octet-stream` and `Content-Encoding: gzip`. The API also accepts `identity`. It answers `415` with `plumblineCode: unsupported-encoding` for other values of `Content-Encoding`. The limit applies to the decoded size, also as a guard against a compression bomb. A body above the limit gets `413` with `plumblineCode: upload-too-large`, except the debug log ("Upload rules"). A body that does not have the necessary format gets `400` with `plumblineCode: invalid-body`.

The limits of this table are the job API limits of Plumbline ([Section 9.2](09-configuration.md) uses the same values). The controller writes the same values into the job `env` file as `PLUMBLINE_LOG_MAX_BYTES=134217728`, `PLUMBLINE_REPORT_MAX_BYTES=16777216` and `PLUMBLINE_CACHE_MAX_BYTES=33554432` ([Section 5.2](05-execution.md)). Thus the wrapper and the API apply the same caps. The three values are initial. No source gives the sizes (not measured). Test T10 (r3 §7) measures the sizes of logs and reports in M0. The pilot runs record the repository cache sizes (Section 6.2). The owner sets the final limits from these measurements ([Section 13.3](13-testing-milestones.md)).

The job API uses the `ErrorResponse` body of Section 7.2. A second upload of the same kind replaces the first one. A second concurrent upload of the same kind and attempt gets `409` `upload-in-progress` before the API reads its body. In each replica, an attempt has one restore of the repository cache at a time. A second one waits until the response of the first one ends. Thus a job cannot fill the memory budget below with restores that it does not read. (Design decision, ADR-040.) The API reads the body before it opens a database connection for the write. A replica sees a concurrent upload of another replica only during the database transactions of that write; the write of a debug log holds no database connection during its request to the log store. A later write replaces an earlier one. The write of a debug log to the log store ends after 30 s plus 1 s for each MiB of the body; then the upload gets `500`. (Design decision.) The counter `plumbline_ingest_total` counts each upload by `kind` and `result`. A `409` refusal, for example `attempt-not-active`, has the result `conflict` ([Section 10.4](10-operations.md)).

### Content hash

Each `PUT` has the header `Plumbline-Content-SHA256` with the lowercase hex SHA-256 of the decoded body ([Section 5.3](05-execution.md)). The API computes the SHA-256 of the decoded body while it reads it.

- `PUT /job/v1/repo-cache`: the header is necessary. An absent header or another value gets `422` `content-sha256-mismatch`, and the API stores nothing ([Section 3.8](03-data-model.md), data-safety rule 1).
- The other uploads: the API stores the body also on a mismatch, writes a warning to its log, and keeps its own SHA-256 in `job_artifact.sha256`. A damaged log is still useful. (Design decision.)

### Upload rules

- **Stats.** The body is the JSON that the wrapper writes (Section 5.3). A body that is not a `JobStats` object gets `400` `invalid-body`. The list `disks` has at most 16 elements (initial). The decode of a longer list stops at its 17th element, and the upload gets `400` `invalid-body`. (Design decision, ADR-040.) `sigterm: true` means that the wrapper got `SIGTERM`, so the log is partial. The API stores the disk data in `job_result.disk_use` and the largest `usedBytes` in `job_result.disk_used_bytes`. It applies the disk warning rule of Section 5.3 (EE-068, U-52).
- **Debug log.** The API writes the log to the log store of [Section 3.5](03-data-model.md) under the key of ADR-023. The header `Plumbline-Truncated: true` tells that the wrapper kept only the end of a large file. The API does not refuse a body above the limit. It stores the first part up to the limit and records the cut, as Section 3.5 specifies. The API then sets `job_result.debug_log_present`.
- **Report.** The API stores the report as a job artifact. It refuses a body that is not JSON with `400` `invalid-body`. It does not parse the report in the request. The ingest task of Section 7.6 parses it.
- **Repository cache.** The wrapper uploads it only after exit code 0 or a `Repository finished` line, and only without `SIGTERM` (ADR-006). A refused upload never replaces the stored copy. The API applies these checks in this order:
  1. The token belongs to the newest attempt of the job. No `job_attempt` row of the job has a higher attempt number, and the job row is not back in state `pending`. Else `409` `attempt-not-active` ([Section 3.3](03-data-model.md), retry case A).
  2. The job has no `job_cancel` row. Else `409` `job-cancelled`.
  3. No other repository cache upload of the attempt runs. Else `409` `upload-in-progress`.
  4. The size rule and the `Content-Encoding` rule of the table above (`413` `upload-too-large`, `415` `unsupported-encoding`).
  5. The content hash rule (`422` `content-sha256-mismatch`).
  6. The body is not empty, it is the CLI cache format `{revision, repository, fingerprint, payload, hash}` (`renovate/lib/util/cache/repository/impl/base.ts:L80-L101`), and its `repository` is the repository of the job. Else `400` `invalid-body`. The names of the members have their exact case, and the last member of a name counts. The check makes no copy of the file or of a member, because the job selects the number of the members and their sizes. (Design decision, ADR-040.)

  Check 1 is a second guard after a retry. The retry revokes the token of the old attempt ([Section 3.3](03-data-model.md)), but an upload can start before the revoke. [Section 6.2](06-depot.md) gives the two generations of `depot-state` (EE-233). After a stored upload, the API sets `job_result.repo_cache_stored`.

  In its write transaction, after the second check of checks 1 and 2, the API locks the `repo` row of the job (`FOR SHARE`) and reads the tenant of the organization of the repository. If that tenant is not the `job_token.tenant_id` of the token, the upload gets `409` `attempt-not-active` and the API stores nothing. App Sync locks the `repo` rows before it deletes their `repo_cache` rows at a tenant change, so an upload commits before that delete or reads the new tenant ([Section 6.3](06-depot.md), rule I9; [Section 4.2](04-discovery-scheduling.md)). `GET /job/v1/repo-cache` returns a stored copy only while the repository is in the tenant of the token; else `404` `repo-cache-not-found`. (Design decision.)

A `plumbline-api` replica uses at most 512 MiB (initial) of memory for the uploads and the restores of the repository cache at one time. An upload reserves its memory before it reads its body. A restore reserves its memory before it reads the stored copy, and keeps the reservation until the response ends. A request waits while the budget is used. (Design decision.) The reservation is the most memory that the request can use, for each body that the checks let pass (design decision, ADR-040):

| Request | Reservation (initial) | Largest use |
| --- | --- | --- |
| Debug log | The limit plus 6 MiB. After the body read: the size of the compressed copy plus 6 MiB. | The API keeps the body compressed in memory. A log that does not compress has its full size. |
| Report | The limit plus 5 MiB | The body and the zstd encoder |
| Repository cache | 3.25 times the limit plus 5 MiB | The compressed copy and two buffers of the database client; the second buffer is 1/4 larger. Before that, the body and the compressed copy. |
| Restore | The decoded size plus 4 MiB | The decoded copy and the zstd decoder; then the decoded copy and the gzip writer of the response |

With the initial limits, 3 debug logs or 4 repository caches of the largest size fit into the budget at one time. An upload of stats has no reservation, because it uses less than 1 MiB. A limit that makes a reservation larger than the budget lets such an upload run alone, and its memory is then above the budget. An error text and a log line of the job API hold at most 256 bytes (initial) of a path, a method, a member name or a mount point. (Design decision, ADR-040.) The ingest of the reports has a separate budget of 2 times the memory limit of one decoded report entry (128 MiB, initial) (Section 7.6, step 2). (Design decision, ADR-037.)

### Cancel and the job API

[Section 5.10](05-execution.md) gives the cancel of an active job. The job API takes part in it like this:

1. `POST /plumbline/v1/jobs/{jobId}/cancel` inserts the `job_cancel` row (Section 7.4).
2. From that commit, `PUT /job/v1/repo-cache` of the job gets `409` `job-cancelled`. A cancelled run must not replace the stored copy.
3. The controller revokes the GitHub token, deletes the Valkey user and deletes the Pod with its grace period of 30 s (`limits.jobTerminationGrace`).
4. The Pod end sets `job_token.expires_at` to now plus `limits.jobTokenGrace` (initial 60 s). Until then, the wrapper can send `PUT /job/v1/stats`, `PUT /job/v1/log` and `PUT /job/v1/report`. The stats have `sigterm: true`, and the log is partial.
5. After `expires_at`, each call gets `401`. Finalize deletes the `job_cancel` row ([Section 3.3](03-data-model.md)).

The cancel request (user and system) and the write transaction of a repository cache upload take the same transaction advisory lock of the job, `pg_advisory_xact_lock(1886153315, <first 32 bits of the job ID>)`; the upload takes it before its second check of checks 1 and 2. A cancel then commits before that check (the upload gets 409) or after the commit of the upload. Finalize and case B of a retry ([Section 3.3](03-data-model.md)) take the same lock first in their fenced transaction. After the lock, a cancel request that finds no job row inserts no `job_cancel` row, and the response is `409` `job-finished`. Thus no `job_cancel` row stays after a finalize. (Design decision.)

### Ingest task

Each upload also inserts the task `ingest` with the `dedup_key` `ingest:<job ID>` and `not_before = now() + 5 s` (initial) ([Section 4.10](04-discovery-scheduling.md)). A later upload finds the `pending` task and adds no task, because the insert does nothing on a `dedup_key` conflict ([Section 3.3](03-data-model.md)). If an upload comes after the ingest started, a new task runs the ingest again. The ingest gives the same rows on each run (Section 7.6).

### Sequence

```mermaid
flowchart TD
    S["wrapper starts"] --> G["GET /job/v1/repo-cache"]
    G --> R["renovate runs"]
    R --> T["PUT /job/v1/stats"]
    T --> L["PUT /job/v1/log"]
    L --> P["PUT /job/v1/report"]
    P --> Q{"exit 0 or 'Repository finished' line, and no SIGTERM?"}
    Q -->|"yes"| C["PUT /job/v1/repo-cache"]
    Q -->|"no"| E["wrapper exits"]
    C --> E
    T -.->|"each upload"| I["task ingest of the job"]
```

The controller waits for the `job_result` row at most `limits.ingestTimeout` after the container end (initial 60 s, ADR-013; [Section 9.2](09-configuration.md)). If the row is not there, the controller maps the outcome from the Kubernetes data only ([Section 5.9](05-execution.md)).

### Interface

```go
// JobStats is the body of PUT /job/v1/stats, as the wrapper of
// Section 5.3 writes it. All values come from the job VM and are
// untrusted (Section 7.6).
type JobStats struct {
	ExitCode int       `json:"exitCode"` // exit code of the renovate process
	Sigterm  bool      `json:"sigterm"`  // the wrapper got SIGTERM
	Disks    []DiskUse `json:"disks"`    // df of /tmp and /opt/containerbase
}

type DiskUse struct {
	Source      string `json:"source"` // device name, for the disk usage filter
	Target      string `json:"target"` // mount point
	SizeBytes   int64  `json:"sizeBytes"`
	UsedBytes   int64  `json:"usedBytes"`
	UsedPercent int    `json:"usedPercent"`
}

// JobAPI is the server side of port 8444. A handler gets the job
// identity only from the verified token, never from the request.
// contentSHA256 is the value of the header Plumbline-Content-SHA256.
type JobAPI interface {
	GetRepoCache(ctx context.Context, job JobIdentity) (io.ReadCloser, error) // ErrNoCache gives 404
	PutStats(ctx context.Context, job JobIdentity, stats JobStats) error
	PutLog(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string, truncated bool) error
	PutReport(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error
	// PutRepoCache returns ErrAttemptNotActive, ErrJobCancelled or ErrContentHash
	// for the 409 and 422 refusals of "Upload rules", and ErrInvalidBody for the 400 refusal.
	PutRepoCache(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error
}

type JobIdentity struct {
	JobID    string // UUID
	Attempt  int
	RepoID   int64
	TenantID string
	FullName string // "<org>/<repo>"
}
```

The job API has no Merge Confidence path. Merge Confidence goes through `depot-http` (Section 7.8, OD-4).

Sources: r1 EE-063, EE-068, EE-097, EE-112, EE-233, U-13, U-52; r3 §5.3, §7 (T10); renovate/lib/util/cache/repository/impl/base.ts:L80-L101; renovate/lib/util/compress.ts:L8-L32; ADR-006, ADR-008, ADR-009, ADR-013, ADR-023, ADR-030, ADR-040; I-01, I-02, I-08; P3 §7.2; OD-4; Q14; reconcile.md (job API limits, token grace, attempt rule); Section 3.3, Section 3.8, Section 5.2, Section 5.3, Section 5.10; requirements FR-API-021, FR-API-022, FR-DEPOT-004, FR-DEPOT-005.

## 7.6 Result ingest and the reporting model

### Inputs

The task `ingest` runs in `plumbline-api` (executor `api`, [Section 4.10](04-discovery-scheduling.md)). It reads only the uploads of one job and the stdout chunks of that job. All of them are untrusted data from a VM that ran repository code ([Section 11.5](11-security.md), r3 §5.11). The task has these inputs:

| Input | Producer | Content that the ingest uses |
| --- | --- | --- |
| Report (`reportType: file`) | CLI | `repositories["<org>/<repo>"]`: `problems`, `branches`, `packageFiles`, `libYearsWithStatus`, `platform`, `defaultBranch`, `dependencyDashboardIssue`, `configFileName`, `status`, `onboardingPrNumber` (`renovate/lib/instrumentation/types.ts:L49-L84`) |
| Repository cache | CLI | `scan` (its keys are the base branches), `branches[].automerge`, `configFileName`, `platform.github.pullRequestsCache.items` (bot pull requests) (`renovate/lib/util/cache/repository/types.ts:L147-L183`). The ingest uses the copy that this job uploaded, else the newest stored generation, because the wrapper does not upload an unchanged file ([Section 6.2](06-depot.md)). |
| Debug log | CLI | The lines `Repository finished`, `Repository config`, `package.json>renovate config`, `HTTP statistics`, `HTTP cache statistics`, `Datasource cache statistics`, `PR created`, `Comment added`, `Issue created` and `artifactErrors` |
| Stdout chunks | Controller | The line `Repository finished`, if the debug log is absent, or if its store cannot serve it on the last attempt of the task ([Section 4.10](04-discovery-scheduling.md)). An earlier attempt with that store error fails, so the task retries. (Design decision.) |
| `JobStats` | Wrapper | `exitCode`, `sigterm`, `disks` |

The controller sets `reportType: file`, `reportPath`, `repositoryCache: enabled` and `repositoryCacheType: local` as fixed keys ([Section 5.4](05-execution.md)). Thus every job writes these inputs (EE-148). A dry-run job writes no repository cache (Section 6.2). Plumbline does not need the EE variable `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` (U-48, [Section 6.13](06-depot.md)).

### Ingest steps

1. Load the inputs with the limits of Section 7.5. Decode the repository cache payload (Base64, then Brotli, `renovate/lib/util/compress.ts:L8-L32`) with a limit of 256 MiB (initial) for the decoded JSON. The repository of the cache must be the job repository. Each failure of the cache input is a warning in the log, not a task error. The ingest then continues without the cache.
2. Decode JSON with a strict decoder. The decoder allows a depth of 64 levels (initial), ignores unknown fields and cuts each string at 64 KiB (initial). The ingest reads the repository cache payload as a stream and keeps only the members in the table "Inputs". It does not hold the whole decoded JSON in memory. (Design decision.) The ingest also reads the report as a stream. It keeps only the entry of the job repository, and in that entry only the members in the table "Inputs". It checks all other values of the report with the same decoder, and then drops them. The decoded values of the entry use at most 4 times `limits.uploads.reportMaxBytes` of memory (64 MiB, initial), whatever the form of the JSON. This memory includes the buffer of a long number, because the decoder does not cut a number. The decoder counts the real size of each value: the size that the memory allocator gives to it and, while a list grows, the old list and the new one. (Design decision, ADR-040.) The ingest does not use an entry above this limit. It writes a warning, as for a report that does not decode. The decoded values of one debug log line use at most 32 MiB (initial; design decision, ADR-040), and the text of the line has at most 16 MiB. The buffer of the line does not grow above 16 MiB. From a line `HTTP cache statistics`, the ingest adds the counts of only the first 200 hosts, so the work memory of the line does not grow with its hosts. From all lines of the debug log, the ingest keeps at most 4 MiB of artifact errors (initial): it counts the JSON text of each item and of each branch name, and 32 bytes for each of them. The redaction can make a text up to 3 times longer (U+0000 becomes U+FFFD), so the ingest keeps a copy of the cut text only. From the line `Repository finished`, the ingest keeps only a string, or a number of at most 20 bytes, for each field that it reads. Another value fails its check. The ingest also keeps at most 1000 entries of `Datasource cache statistics` (the counts of one datasource, registry host and action add up). It drops the rest and writes a warning. Thus the memory of the facts of the debug log does not grow with the log. A `plumbline-api` replica holds decoded report entries of at most 2 times the limit of one entry in memory at one time (128 MiB, initial). Thus an entry at its limit always fits in this budget, also with a higher `limits.uploads.reportMaxBytes`. Before the decode, the ingest reserves the limit of the entry from this budget. After the decode, it keeps the reservation only for the memory that the entry uses, until the ingest of the attempt ends. An ingest waits while the budget is used. At most 2 ingests run at the same time in one replica ([Section 4.10.3](04-discovery-scheduling.md)). Each of them uses at most 100 MiB outside this budget (initial). (Design decision, ADR-040.) The ingest then converts the entry for the steps 5 and 6. This memory is not in the budget. The cap of the list elements (the checks below) and the limits of the JSON texts keep it below 64 MiB for each ingest. Step 8 maps the decoded entry without a copy of it and writes the index in batches of at most 1000 usages, 5000 update targets and 1.5 MiB of values (initial), so it uses less than 8 MiB for each ingest, with the copies of the database driver. (Design decision, ADR-037; the 1.5 MiB: ADR-040.) The ingest checks the limit of the JSON text of `problems` and of `libYearsWithStatus` before their other checks. The check of the keys of a value then uses at most 4 times this text, because it sorts a copy of the keys of one object at a time (16 bytes for each member). The JSON text of a decoded value can be 3 times its text in the report, because the decoder replaces each byte that is not valid UTF-8 with U+FFFD (3 bytes). Thus the ingest stops the JSON text of the dashboard, of `problems` and of `libYearsWithStatus` at the limit of 4 MiB each (initial). It also stops the texts of `notes.repoProblems` at this limit, and the dashboard is then above its limit. It writes the values that it stores as they are without HTML escapes, as the CLI does. The ingest reads the stored copy of the repository cache in parts of 1 MiB (initial). The database driver makes one more copy of each row, and the connection keeps its last row also while it is idle. (Design decision, ADR-040.) The decode of the repository cache first counts the bytes of the envelope, and then decodes the envelope into a buffer of that size. It reads the Base64 text of the payload from the envelope as a stream and undoes the JSON escapes in the stream, so it makes no copy of this text. Thus the decode holds at most the stored copy and the envelope at one time, and each of them has at most about the size of the envelope (at most `depot.state.maxBytes` at the upload). Of a title of a pull request in the cache, the ingest keeps only the first 256 characters ("Pull requests"). It compacts the kept pull requests of the cache after each 4 MiB of new titles and branch names. Thus they use at most about 14 MiB after the decode (10000 pull requests with titles of 256 characters of 4 bytes) and 4 MiB more during it. (Design decision, ADR-037; the 256 characters: ADR-040.) The ingest drops them after step 5. It keeps no text of a key of `scan` that fails its check. (Design decision, ADR-040.)
3. Use only the report entry of the job repository. Write one warning with the number of the other entries to the log of `plumbline-api`. (Design decision, ADR-040.)
4. Write the `job_result` row (I-08).
5. Write the `pull_request` rows of the repository ("Pull requests"), and each event of step 9 together with its row. The events of one report have up to 30 MiB of values, so the ingest does not keep them until the last step. (Design decision, ADR-040.)
6. Write the `repo` columns of the report and the `repo_report` row ("Repository report").
7. Recompute the aggregate of the organization ("LibYears"). The ingest runs this step after step 8, because the lock of the organization stays until the commit, and step 8 of a large report takes several seconds. (Design decision, ADR-040.)
8. Replace the package index rows of the repository if the conditions of Section 7.7 are true.
9. Write the `event_outbox` rows of Section 7.9 (at step 5).

Steps 4 to 9 run in one transaction. A rerun of the task gives the same rows, because each step replaces the rows of the job or of the repository. An update writes only the values that change (`IS DISTINCT FROM`). Thus a rerun keeps `updated_in_db` of a pull request row.

These rules limit steps 5 to 8 (design decision, ADR-037; step 8: ADR-039):

- An attempt without a report entry for its repository writes no steps 5 to 8.
- Only the newest attempt of the job writes steps 5 to 8. It writes them only if no attempt of another job of the repository with a later `claimed_at` has a `job_result` row with `report_present`. Else the ingest writes only step 4 (and the events of step 9 for the rows that it writes). Thus a late ingest does not replace the data or the package index of a newer job.
- The claim writes `job_attempt.dry_run` from `pools[].dryRun` ([Section 3.2.14](03-data-model.md)). The ingest of a dry-run attempt skips step 5 and the clear of `repo.vulnerable_at`. It writes `job_result`, the problems, the LibYears, the dashboard and the aggregate. Thus the pull requests that a dry run would make do not enter the table `pull_request`.
- A value of the report or of the repository cache that fails its check never stops the transaction. The ingest keeps the stored value of the repository (a `NOT NULL` column or a column of the report), or it writes `NULL`, and it writes a warning to its log. This extends the rule of `job_result` to each column.
- A value that the ingest keeps stays in the database: the ingest does not read a stored value only to write it back. The log of the ingest has one line for each kind of warning of the report, the cache and the debug log, with the number of these warnings. (Design decision, ADR-040.)
- The checks are: a branch name of 1 to 255 bytes without a control character, valid as a Git reference; at most 100 base branches; a name of a package file of at most 4096 bytes; at most 1000 automerge branches; at most 10000 pull requests in the repository cache (initial): above it, the ingest uses the 10000 items with the highest numbers and writes a warning; a dashboard issue number and a pull request number from 1 to 2147483647; a pull request title of 1 to 1024 characters; a `configFileName` of 1 to 4096 bytes without a control character; at most 1000 problems; a dashboard of at most 4 MiB as JSON; `problems` and `libYearsWithStatus` of at most 4 MiB each as JSON (initial). The limit of `problems` is a check of the stored value only: the notes of the dashboard read the problems with the limits of the dashboard. (Design decision, ADR-037.)
- `repo.package_files` has at most 10000 names, and at most 2 MiB of names in all (initial). Above one of these limits, the ingest stores the one entry `*` and writes a warning. This entry stands for each path ([Section 4.5.3](04-discovery-scheduling.md)). Thus each push to a base branch starts a job, unless `webhook.pushTrigger` is `config`. The list of an older report does not stay, because it does not have the new package files, and a push to them would start no job. (Design decision, ADR-040.)
- The limit of 4 MiB of `problems` and of the dashboard also applies to the text that PostgreSQL gives back, because each reader gets this text. `jsonb` writes each number with all its digits, so `1e131000` has 131001 bytes, and it puts a space after each `:` and each `,`. The ingest counts the size of this text before it stores a value. A value above the limit fails its check. The 32 bytes for each artifact error of step 2 cover the spaces in `artifact_errors`. (Design decision, ADR-040.)
- The ingest converts at most 100000 (initial) list elements of the report entry for the dashboard and the pull requests. These are the elements of `branches` and of their `upgrades`, the members of `packageFiles`, their package files, the `deps` of the package files and the `updates` of the deps if the report has a base branch, and the `problems` with their `warnings` and `files`, in all. The ingest reads the fields of step 5 of all elements of `branches` first, and then their `upgrades`. Thus the `upgrades`, which only the dashboard uses, do not take the elements that step 5 needs. Above this number, the ingest ignores the other elements, writes a warning and stores the dashboard as NULL. It still reads all package files for `repo.package_files`. `branches` also has a cap of its own of 25000 elements (initial; design decision, ADR-040). Above it, the ingest ignores the other branches, writes a warning and stores the dashboard as NULL. Step 5 has no rows for these branches. It then does not change the `ignored` flag of a pull request, because it does not know the results of the other branches. If the report has no base branch, the dashboard has no deps ("Dashboard model"). Thus the ingest does not convert the `deps` and the `updates`, and they do not count against this number. This number does not change with `limits.uploads.reportMaxBytes`. (Design decision, ADR-037.)
- `problems` (the ingest stores it as it is) and `libYearsWithStatus` fail their check when an object in the value has a key twice, when a key or a string in it holds U+0000, or when a number in it is outside PostgreSQL `numeric`: more than 131072 digits before the decimal point, or more than 16383 digits after it (the digits after the point minus the exponent). A pull request title with U+0000 fails its check. A dashboard with U+0000 in a string is stored as NULL. In `artifact_errors`, U+0000 becomes U+FFFD, and a line whose branch holds U+0000 is dropped. (Design decision, ADR-037.)
- Step 8 writes the package index only with the conditions and the rules of Section 7.7. Step 9 writes the `event_outbox` rows of the ingest (`pr.created` and `pr.merged`, Section 7.9) only if a sink takes typed events.

### Job result (I-08)

The ingest writes these columns of `job_result` ([Section 3.2](03-data-model.md)). The job API writes `debug_log_present`, `repo_cache_stored`, `disk_use` and `disk_used_bytes` at the upload (Section 7.5).

| Column | Source | Check |
| --- | --- | --- |
| `exit_code_reported` | `JobStats.exitCode` | Integer from 0 to 255 |
| `cli_status` | `status` of the `Repository finished` line, else report `status` | One of `disabled`, `onboarded`, `activated`, `onboarding`, `unknown` (`renovate/lib/workers/repository/result.ts:L20-L43`) |
| `cli_result` | `result` of the `Repository finished` line (`renovate/lib/workers/repository/index.ts:L229-L239`) | Pattern `^[a-z][a-z-]{0,39}$` of Section 3.2 |
| `duration_ms` | `durationMs` of the `Repository finished` line | Integer from 0 to 86400000 |
| `report_present` | The report decoded and had the entry of the job repository | Boolean |
| `http_requests` | `{"<host>": <count>}` from `hosts.<host>.count` of the `HTTP statistics` debug line (`renovate/lib/util/stats.ts:L489-L558`) | At most 200 hosts; host names of 253 characters or less that match a DNS pattern; counts from 0 to 10000000 ([Section 6.10](06-depot.md)) |
| `content_created` | The count of the lines `PR created`, `Comment added` and `Issue created` ([Section 6.7](06-depot.md)) | Integer from 0 to 10000000 |
| `artifact_errors` | The `artifactErrors` lines (next table) | Redacted, at most 1000 branches, at most 64 KiB for each `stderr`, at most 4 MiB in all (initial, Section 7.6, step 2) |

The ingest also updates three counters of [Section 10.4](10-operations.md) ([Section 6.10](06-depot.md)). The line `HTTP cache statistics` feeds `plumbline_job_http_revalidated_total`. The line `Datasource cache statistics` feeds `plumbline_job_datasource_cache_total`. The value `http_requests` feeds `plumbline_job_upstream_requests_total`. These counters have no repository label. The ingest counts the statistics of an attempt once: only in the transaction that first writes `content_created` of the attempt (the first ingest with the debug log). A later ingest of the same attempt, a later upload or the ingest of a retry does not count it again. (Design decision.)

A value that fails its check becomes `null`, and the ingest writes a warning to its log. The `JobResult` of [Section 5.9](05-execution.md) reads these columns: `FinishedLine` is true if `cli_result` has a value. The controller maps the final status from the Pod status and these columns only (ADR-013, ADR-022). The depot measurement of [Section 6.10](06-depot.md) uses `http_requests`.

**Artifact errors (EE-079).** The CLI logs `logger.warn({ artifactErrors }, 'artifactErrors')` for each branch with an artifact error (`renovate/lib/workers/repository/update/branch/index.ts:L734-L738`). Each record has the field `branch` (`renovate/lib/workers/repository/process/write.ts:L200-L204`). The ingest builds the EE map `ArtifactErrors` (OA:L2637-L2651) like this:

| Item | Rule |
| --- | --- |
| Map key | The `branch` field of the record |
| `fileName`, `stderr` | The fields of each CLI `ArtifactError` (`renovate/lib/modules/manager/types.ts:L382-L385`). The CLI type has no `lockFile`, so that EE field is absent. |
| Redaction of `stderr` | The patterns of the list after this table |

The ingest replaces each match of these patterns with `**redacted**`, the text of the CLI (`renovate/lib/util/sanitize.ts:L30-L45`):

- user information in a URL, for example `https://user:secret@`
- the value of an `Authorization` header
- the value after `_authToken=`, `password=` or `token=`
- a string with one of the GitHub token prefixes `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_` and `github_pat_`

The CLI already replaces the secrets that it knows, by value, before it writes the log (`renovate/lib/util/sanitize.ts:L30-L45`; Renovate spec Section 5.10). Any further replace by exact value happens inside the job VM, in the job wrapper, where the values are present ([Section 5.3](05-execution.md)). `plumbline-api` holds no tenant secret values (ADR-013). Thus it redacts by pattern only, as a second layer. (Design decision.)

### Repository report

The ingest writes these items of the repository ([Section 3.2](03-data-model.md)):

| Column | Source |
| --- | --- |
| `repo.default_branch` | Report `defaultBranch` |
| `repo.config_file_name` | Report `configFileName`, else the repository cache `configFileName`. The report leaves out the field when the repository has no configuration file (`renovate/lib/instrumentation/types.ts:L71-L75`); the column is then `NULL`. |
| `repo.dashboard_issue` | Report `dependencyDashboardIssue`. `null` gives `NULL` (`renovate/lib/instrumentation/types.ts:L67-L70`). |
| `repo.effective_base_branches` | The keys of the repository cache `scan` map, in document order. Without a cache, the report `defaultBranch` as one item. |
| `repo.effective_branch_prefix` | The derived branch prefix (rule after this table) |
| `repo.package_files` | The `packageFile` values of the report `packageFiles`, sorted, without duplicates; the entry `*` above the limits ("Ingest steps") |
| `repo.vulnerable_at` | Set to `NULL` if the job reason is `remediate`, `exit_code_reported` is 0, `cli_result` is `done` or `automerged`, and `vulnerable_at` is not after `job_attempt.claimed_at` of the attempt ([Section 4.11](04-discovery-scheduling.md)). A match during the run keeps the value. Else no change. |
| `repo_report.status`, `repo_report.result` | `cli_status` and `cli_result` of the job |
| `repo_report.problems` | The report `problems` |
| `repo_report.dashboard` | `RenovateDashboard` of the next subsection |
| `repo_report.libyears` | The known members of the report `libYearsWithStatus` ("LibYears") |
| `repo_report.pr_summary` | `PostRunPullRequestSummary` of "Pull requests" |
| `repo_report.automerge_branches` | Names of the repository cache `branches` with `automerge: true` (`renovate/lib/util/cache/repository/types.ts:L68-L72`). The webhook rules of [Section 4.5](04-discovery-scheduling.md) use this list (ADR-021). |

**Branch prefix.** The CLI report has no `branchPrefix` field (`renovate/lib/instrumentation/types.ts:L54-L84`), and the repository cache has none either (`renovate/lib/util/cache/repository/types.ts:L147-L183`). The CLI logs the resolved configuration only at trace level (`renovate/lib/workers/repository/init/merge.ts:L678`). It logs the parsed repository configuration file at debug level. The line is `Repository config` with the fields `fileName` and `config` (`merge.ts:L181-L184`). For a `package.json` file, the line is `package.json>renovate config` (`merge.ts:L156`). The CLI writes that line only when it searches for the file. When the repository cache has a `configFileName`, the CLI reads that file and writes no such line (`merge.ts:L89-L116`). Thus the line is in the log of the first run and of a run after a cache loss.

The ingest takes the first value of these that is a string of 1 to 100 characters with no space:

1. `config.branchPrefix` of that debug line, if the line is in the log.
2. The value that the column has now.
3. `branchPrefix` of the pool configuration of the job: the merged admin value that the job configuration computes for the pool of `job_attempt.pool`, the tenant and the repository rules ([Section 9.5](09-configuration.md); design decision, ADR-037).
4. None: the column is `NULL`, and the webhook rules use only `renovate/` and `webhook.branchPrefixes` ([Section 4.5](04-discovery-scheduling.md)).

Limits: the rule does not see a `branchPrefix` that comes from a preset in `extends` or from `packageRules`. It sees a change of `branchPrefix` in the file only after a cache loss or a cache delete (Section 7.4). The owner adds such a prefix to `webhook.branchPrefixes`. (Design decision. Test: a repository whose configuration file sets `branchPrefix` gets that value in `repo.effective_branch_prefix` on its first run.)

The base branch of the report is the first key of the `scan` map with a `packageFiles` value that is not empty. Without a repository cache, the base branch is the report `defaultBranch`. The CLI puts the package files of the first base branch into the report (`renovate/lib/workers/repository/process/index.ts:L276-L291`). This definition is the one of steps 6 and 7: `repo.effective_base_branches`, the `deps` of the dashboard ("Dashboard model") and the count of the list elements. There the keys of `scan` are one value: if they fail their check (a key fails the branch check, or more than 100 keys), `repo.effective_base_branches` keeps the stored value and the report has no base branch. A `scan` map without a key with package files also gives the report no base branch. Step 8 uses the base branch of the index (Section 7.7 "Index writes"). (Design decision; M5 tests it with a repository that has two base branches.)

### Dashboard model (EE-154)

The API builds `RenovateDashboard` (OA:L3523-L3531) from the report:

- `notes.repoProblems`: one text for each report problem without `artifactErrors`, in the CLI format `<emoji> <LEVEL>: <msg> (<depName> in <packageFile>)` (`renovate/lib/workers/repository/common.ts:L25-L70`). The emoji is ⚠️ for `WARN` and ❌ for `ERROR` and `FATAL`. The text follows the CLI exactly: the CLI removes duplicate texts as a set, and the part in brackets has `depName`, `packageFile` or both, as the problem gives them. The CLI problem stream keeps records at level `warn` and higher (`renovate/lib/logger/bunyan.ts:L37-L42`).
- `notes.warningMessages`: the union of the `warnings` arrays of the report problems at level `warn`.
- `notes.warningAffectedFiles`: the union of the `files` arrays of the same problems.
- `deps`: `deps[<base branch>][<manager>]` is the list of package files of that manager. Each dependency maps to `DashboardDependency` (OA:L3446-L3478). The CLI stores package files in the same form, base branch first, then manager (`renovate/lib/workers/repository/package-files.ts:L14-L25`). (Inference: the two map levels of `Deps` are base branch and manager.) If the report has no base branch, `deps` is an empty object. (Design decision, ADR-037.)
- `updates`: the 11 lists of `BranchUpdates` (OA:L3359-L3405) from the report `branches`, with the tests of the next table.

| `BranchUpdates` list | CLI section | Test on a report branch |
| --- | --- | --- |
| `pendingApproval` | `Pending Approval`, `Group Size Not Met` | `result` is `needs-approval` or `minimum-group-size-not-met` |
| `awaitingSchedule` | `Awaiting Schedule` | `result` is `not-scheduled` |
| `rateLimited` | `Rate-Limited` | `result` is `branch-limit-reached`, `pr-limit-reached`, `commit-per-run-limit-reached` or `commit-hourly-limit-reached` |
| `errored` | `Errored` | `result` is `error` |
| `prCreationApprovalRequired` | `PR Creation Approval Required` | `result` is `needs-pr-approval` |
| `editedOrBlocked` | `PR Edited (Blocked)` | `result` is `pr-edited` |
| `pendingStatusChecks` | `Pending Status Checks` | `result` is `pending` |
| `pendingBranchAutomerge` | `Pending Branch Automerge` | `prBlockedBy` is `BranchAutomerge` |
| `otherBranches` | `Other Branches` | `result` is not in the CLI list of other results, `prBlockedBy` is not `BranchAutomerge`, and `prBlockedBy` has a value or `prNo` is absent |
| `open` | `Open` | As `otherBranches`, but `prNo` has a value and `prBlockedBy` is absent |
| `ignoredOrBlocked` | `PR Closed (Blocked)` | `result` is `already-existed` |

The tests are the tests of the CLI dashboard (`renovate/lib/workers/repository/dependency-dashboard.ts:L509-L637`). The CLI list of other results is at L591-L605 of that file. The column "CLI section" gives the headings of the issue of the pinned CLI. The test ET-08 holds a table of these headings from the source of the pinned CLI. Each CLI update checks the table again with CT-07. (Design decision, ADR-037.) A branch with `result` `automerged` goes into no list, as in the CLI. EE has no list for `minimum-group-size-not-met`. Plumbline puts it into `pendingApproval`, because both lists need an approval checkbox. (Design decision.)

Each `DashboardUpdate` gets `branchName`, `prTitle`, `prNo` (`null` without a pull request), the extension field `plumblineResult`, and `upgrades`. The report branches have no `dependencyDashboardCategory` (`renovate/lib/workers/repository/finalize/repository-statistics.ts:L87-L150`). Thus the field is absent. Each entry of `upgrades` maps to `DashboardBranchUpgrade` with `depName`, `packageName`, `currentValue`, `currentDigest` and one entry in `updates` (`newValue`, `newVersion`, `updateType`). A field that the report does not have is absent. Thus `lockedVersion` and `skipReason` are always absent. An `updateType` that is not a value of the OA enum `RenovateUpdateType` is absent, and the ingest writes a warning. CT-07 lists the values of the enum at each CLI pin. (Design decision, ADR-037.)

The CLI dashboard can show branches whose remediation is not possible. The report has no mark for them. Thus the model can put such a branch into another list or into no list. ET-08 uses sandbox repositories without such branches. (Design decision, ADR-037.)

### Pull requests (EE-153, U-29)

The `pull_request` table ([Section 3.2](03-data-model.md)) has one row for each bot pull request of a repository. Three inputs write it:

| Input | Writer | Fields |
| --- | --- | --- |
| Repository cache `platform.github.pullRequestsCache.items` | Ingest | `number`, `title`, `sourceBranch`, `state` (`open`, `closed`, `merged`), `createdAt`, `updated_at`. The CLI keeps only pull requests of the bot user in this cache (`renovate/lib/modules/platform/github/pr.ts:L137-L149`, `common.ts:L13-L53`). |
| Report `branches` | Ingest | `branchName`, `prNo`, `prTitle`, `result` |
| `pull_request` webhooks of the bot user | Inbox mapping task ([Section 4.5](04-discovery-scheduling.md)) | `opened`, `edited`, `closed` with or without merge, `reopened` |

`PullRequestStats` maps like this:

| Field | Rule |
| --- | --- |
| `repoId` | Repository `id` |
| `prNumber`, `prTitle`, `branchName`, `state` | Columns `number`, `title`, `branch`, `state` |
| `prCreatedAt` | Column `pr_created_at`: `createdAt` of the platform |
| `createdInDb` | Column `created_in_db`: the time of the first insert of the row |
| `updatedInDb` | Column `updated_in_db`: `updated_at` of the last platform change that the row took (cache item or webhook); `now()` for a row that the report inserts. Setting `ignored` does not change it. |
| `link` | Column `link`. The platform adapter builds it, for example `https://github.com/coderpunch/h3xinfra/pull/42` ([Section 4.1](04-discovery-scheduling.md)). |

The counters of `PullRequestSummary` (OA:L3184-L3199) and `PostRunPullRequestSummary` have these definitions:

| Counter | Definition |
| --- | --- |
| `open` | Rows with `state` `open` |
| `merged` | Rows with `state` `merged` |
| `closed` | Rows with `state` `closed` (only in `PostRunPullRequestSummary`) |
| `ignored` | Rows with `ignored` true. The ingest sets `ignored` for a row with `state` `closed` whose branch has `result` `already-existed` in the last report. These are the closed bot pull requests that the CLI keeps as ignored. |
| `total` | All rows of the repository |

The webhooks keep the states current between two jobs. The rows stay while the repository is installed ([Section 3.6](03-data-model.md)).

These rules apply to the writes (design decision, ADR-037):

- A report branch with `prNo` and without a row inserts a row with the state `open`, the title `prTitle` and the branch `branchName`. The report never changes the state of a row that exists.
- The ingest and the webhook inbox write only the first 256 characters of a title. GitHub refuses a longer title, so a genuine title does not change. (Design decision, ADR-040.)
- The ingest changes the state of a row only for a new row, or when `updated_at` of the cache item is newer than `updated_in_db` of the row.
- A webhook write changes the row when `updated_at` of its payload is newer than `updated_in_db`. The webhook author is the bot user: the user ID matches, or else the login matches without regard to case. The action `reopened` clears `ignored`.
- The link builder of the platform adapter builds `link` from the endpoint ([Section 4.1](04-discovery-scheduling.md)).
- `pull_request.last_check_conclusion` is reserved. Version 1 does not write it. A later contract step can remove it.

### LibYears (EE-149, EE-150, U-28, U-49)

The repository value has the known members of the CLI `libYearsWithStatus`. The CLI computes it in `renovate/lib/workers/repository/process/libyear.ts:L18-L148`. The organization and system values are sums (U-28):

| Value | Organization | System |
| --- | --- | --- |
| `libYears.total` | Sum of the totals of the installed repositories with a report | Sum of the organization totals of the `state` filter |
| `libYears.managers` | Sum for each manager key, at most 200 keys and `other` | Sum for each manager key |
| `dependencyStatus.outdated`, `dependencyStatus.total` | Sums | Sums |
| `updatedAt` | Time of the aggregate | Newest `updatedAt` of the organizations |
| `installed`, `suspended` | Organization columns | `true`, `false` |

A repository without a report has the value 0 and `updatedAt` equal to `coalesce(repo.installed_at, repo.created_at)` (Section 7.3.5).

The ingest checks the CLI value: `libYears.total` is a finite number from 0 to 1000000000; `libYears.managers` has at most 200 keys, each with 1 to 100 characters of `A-Z`, `a-z`, `0-9`, `.`, `_` and `-` and a value from 0 to 1000000000; `dependencyStatus.outdated` and `dependencyStatus.total` are integers from 0 to 2147483647, and `outdated` is not above `total`. The bound keeps the organization and system sums finite: a hostile job cannot hide the values of other repositories ("Limits of the report data"). Of a value that passes, the ingest stores only these four members, written again from the checked values. Else `repo_report.libyears` is `NULL`, and the ingest writes a warning. Thus the query of this subsection reads only checked values. (Design decision, ADR-037.) An unknown member has no reader, and its numbers can have 131072 digits each in the text that PostgreSQL gives back. A number that the ingest writes again has the digits of a 64-bit floating-point number. A value of `libYears` below 0.000000000001 (initial) is stored as 0, because `jsonb` writes each digit after the decimal point, and a very small number has more than 300 of them. One millisecond is 0.00000000003 years, so this changes no genuine value. The value of a repository then has at most 28 KiB of text. (Design decision, ADR-040.)

The organization value keeps 200 manager names (initial) and adds the other names to the name `other`. It keeps the names that the most repositories have, and of names with the same number of repositories those with the largest sums. Each repository can have 200 names of its own, so without this limit the value would grow with the number of the repositories. A hostile job can give the largest value to 200 names of its own. With the order of the sums alone, these names would hide each manager of the other repositories. The CLI has fewer than 200 managers, so a genuine organization keeps each name. (Design decision, ADR-040.)

The ingest updates the aggregate of the organization at each job end (U-49). The ingest runs step 7 before the finalize writes `repo.status` ([Section 3.3.7](03-data-model.md)). Thus the finalize also runs the query of this subsection for the organization of the job, in its transaction. The status counts then follow each job end. (Design decision, ADR-037.) The controller also runs the task `rollup-repair` on the cron `schedulers.libyearsRepair` (`PLUMBLINE_CRON_LIBYEARS_MV_REFRESH`, [Section 9.2](09-configuration.md)). Its default is `20 * * * *`, the value of OA and of `renovate-ce-ee/docs/api.md` (OA:L32-L33). The repair recomputes all aggregates from the checked columns. It parses no job data (ADR-013).

This query shows the recompute of one organization. The columns follow Section 3.2:

```sql
WITH r AS (
  SELECT rp.id, rp.status, rp.state, rr.libyears
    FROM repo rp
    LEFT JOIN repo_report rr ON rr.repo_id = rp.id
   WHERE rp.org_id = $1
),
i AS (SELECT * FROM r WHERE state = 'installed'),
pr AS (
  SELECT count(*) FILTER (WHERE p.state = 'open')   AS open,
         count(*) FILTER (WHERE p.state = 'merged') AS merged,
         count(*) FILTER (WHERE p.ignored)          AS ignored,
         count(*)                                   AS total
    FROM pull_request p JOIN i ON i.id = p.repo_id
)
INSERT INTO org_aggregate (org_id, repo_counts, status_counts, pr_counts, libyears, updated_at)
SELECT $1,
       jsonb_build_object(
         'installed',   (SELECT count(*) FROM r WHERE state = 'installed'),
         'uninstalled', (SELECT count(*) FROM r WHERE state = 'removed'),
         'total',       (SELECT count(*) FROM r)),
       (SELECT coalesce(jsonb_object_agg(s, n), '{}'::jsonb)
                 || jsonb_build_object('total', coalesce(sum(n), 0))
          FROM (SELECT CASE status WHEN 'new' THEN 'unknown'
                                   WHEN 'kernel-out-of-memory' THEN 'resource-limit'
                                   ELSE status END AS s,
                       count(*) AS n
                  FROM i GROUP BY 1) c),
       (SELECT to_jsonb(pr) FROM pr),
       jsonb_build_object(
         'libYears', jsonb_build_object(
            'total',    (SELECT coalesce(sum((libyears -> 'libYears' ->> 'total')::numeric), 0) FROM i),
            'managers', (SELECT coalesce(jsonb_object_agg(k, v), '{}'::jsonb) FROM (
                           SELECT CASE WHEN n <= 200 THEN key ELSE 'other' END AS k, sum(v) AS v
                             FROM (SELECT m.key, sum(m.value::numeric) AS v,
                                          row_number() OVER (ORDER BY count(*) DESC, sum(m.value::numeric) DESC, m.key) AS n
                                     FROM i, jsonb_each_text(i.libyears -> 'libYears' -> 'managers') m
                                    GROUP BY m.key) s
                            GROUP BY 1) x)),
         'dependencyStatus', jsonb_build_object(
            'outdated', (SELECT coalesce(sum((libyears -> 'dependencyStatus' ->> 'outdated')::int), 0) FROM i),
            'total',    (SELECT coalesce(sum((libyears -> 'dependencyStatus' ->> 'total')::int), 0) FROM i))),
       now()
ON CONFLICT (org_id) DO UPDATE
   SET repo_counts   = EXCLUDED.repo_counts,
       status_counts = EXCLUDED.status_counts,
       pr_counts     = EXCLUDED.pr_counts,
       libyears      = EXCLUDED.libyears,
       updated_at    = EXCLUDED.updated_at;
```

The ingest runs this query in step 7, and the finalize runs it after the update of `repo.status`. The task `rollup-repair` runs it for each `org` row, also for a removed organization until the retention deletes its row, in one fenced transaction for each organization. Each writer first takes a transaction advisory lock of the organization in its own statement, so the writers of one organization run the query one after the other. If the recompute of one organization fails, the task `rollup-repair` continues with the next organization and fails at the end. `status_counts` has only the statuses that occur. The API adds each missing status of the OA enum with the count 0 (Section 7.3.5). (Design decision, ADR-037.)

### Limits of the report data

- The report and the cache show the state at the end of the job. A pull request state between two jobs comes only from the webhooks.
- The report has the package files of one base branch only (step "Repository report").
- `abandoned` needs release timestamps. Tags without timestamps, for example on `lscr.io`, give no value (EE-161).
- A hostile job can write false data for its own repository only, because ingest uses only the entry of the job repository.
- The model does not mark a branch whose remediation is not possible ("Dashboard model").

Sources: renovate/lib/instrumentation/types.ts:L49-L99; renovate/lib/instrumentation/reporting.ts:L32-L178; renovate/lib/util/cache/repository/types.ts:L10-L134; renovate/lib/util/cache/repository/impl/base.ts:L80-L101; renovate/lib/util/compress.ts:L8-L32; renovate/lib/modules/platform/github/pr.ts:L137-L149; renovate/lib/modules/platform/github/common.ts:L13-L53; renovate/lib/workers/repository/dependency-dashboard.ts:L509-L637; renovate/lib/workers/repository/common.ts:L25-L70; renovate/lib/workers/repository/package-files.ts:L14-L25; renovate/lib/workers/repository/process/index.ts:L276-L291; renovate/lib/workers/repository/finalize/repository-statistics.ts:L87-L150; renovate/lib/workers/repository/result.ts:L20-L43; renovate/lib/workers/repository/index.ts:L229-L239; renovate/lib/workers/repository/init/merge.ts:L89-L116, L156, L181-L184, L678; renovate/lib/util/stats.ts:L489-L558; renovate/lib/util/sanitize.ts:L30-L45; renovate/lib/logger/bunyan.ts:L37-L42; OA:L32-L33, OA:L3184-L3199, OA:L3219-L3248, OA:L3359-L3531; r1 EE-148 to EE-155, EE-161, U-28, U-29, U-48, U-49; r3 §5.11; ADR-013, ADR-022, ADR-037; ADR-039; ADR-040; reconcile.md (ingest columns, redaction); Section 4.5, Section 4.11, Section 6.7, Section 6.10; https://www.postgresql.org/docs/18/explicit-locking.html (accessed 2026-12-05); P3 §7.3; P1 §7.3; P2 §7.6; requirements FR-RPT-001 to FR-RPT-008, FR-RPT-012, FR-HOOK-007.

## 7.7 Package index and GraphQL Package API

### Index writes (EE-156, U-30)

The ingest task writes the package index after each successful job (step 8 of Section 7.6). These conditions must all be true:

- The Reporting switch and the Packages switch are on (PKG:L49-L52): `api.enableReporting` and `api.betaPackagesEnabled` are both `true`. `api.enabled` is not a condition. (Design decision, ADR-039.)
- `exit_code_reported` is 0, and `cli_result` is `done`, `automerged` or `onboarding`. These are the results of a run without an error (`renovate/lib/workers/repository/result.ts:L54-L61`).
- The pool of the job has `packageIndex: true` (`pools[].packageIndex`, default `true`, [Section 9.2](09-configuration.md)). This pool switch replaces the Worker variable `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED` (CO:L531).

Each write replaces all `package_usage` and `package_update_target` rows of the repository in one transaction (U-30). App Sync deletes the rows after it removes the repository, in batches of 1000 usages in separate fenced transactions; each App Sync run also deletes the rows of repositories that are already removed ([Section 3.6](03-data-model.md), ADR-039). Plumbline does not backfill earlier scans, as EE (PKG:L49-L52). The queries include only enabled repositories in enabled organizations (PKG:L57-L58). This filter applies at query time. Thus a disabled repository keeps its rows until App Sync removes the repository.

These rules complete the write (design decision, ADR-039):

- A false condition writes nothing, and the rows of the last indexed scan stay, as EE. A job pool that is not in the configuration also writes nothing, with a warning in the log of the ingest.
- A dry-run attempt writes the index. Section 7.6 limits a dry-run attempt only for step 5 and the `vulnerable_at` clear.
- Step 8 has the gate of steps 5 to 7 ("Ingest steps", Section 7.6): only the newest attempt writes, and only if no newer report of another job exists. Thus a late ingest never replaces the index of a newer job.
- The writer locks the `repo` row (`FOR NO KEY UPDATE`, the ingest repository lock) and writes only if `repo.state` is `installed`. The lock serializes the write with the removal of App Sync. A disabled repository that is installed gets its rows.
- The base branch of the index is the base branch of the report (Section 7.6 "Repository report"). If no `scan` key has package files, it is the first `scan` key that passes the branch check of Section 7.6, else the report `defaultBranch`. Unlike steps 6 and 7, the writer checks each `scan` key alone: more than 100 keys, or another key that fails the branch check, do not change the base branch of the index. Thus a report `packageFiles` `{}` of a repository whose base branches have no package files deletes the rows. Without a base branch (no valid cache scan key and no valid report `defaultBranch`, or a base branch of the report that fails the branch check), the writer writes nothing and logs a warning. The existing rows stay. (Design decision, ADR-039.)
- A value that fails its check never stops the transaction (the column rule of Section 7.6). A required field that fails its check (`datasource`, `manager`, `packageName`, `packageFilePath`, `baseBranch`) skips the dependency with a warning. A nullable field that fails its check (`depName`, `currentValue`, `currentDigest`, `lockedVersion`, `sourceUrl`, `deprecationMessage`, `skipReason`, `replacement.newName`) is stored as `NULL` with a warning, and the usage stays. `deprecated` comes from the reported message also when the stored message is `NULL`. An update whose `branchName` fails the branch check of Section 7.6 skips only that update target.
- The checks of a value are: valid UTF-8 without U+0000, not empty for a required field, no control character in `datasource`, `packageName` and `registryUrl`, and the size caps: `datasource` 64 bytes, `manager` 100 bytes, `packageName` and `registryUrl` 300 bytes each, each other value 4096 bytes.
- The caps of the triple keep each `searchPackages` cursor below the 1024 bytes of Section 7.2: the largest cursor of the caps is 975 bytes. The writer also encodes the `searchPackages` cursor of each triple with the encoder of the API, and skips with a warning a dependency whose cursor is above 1024 bytes (for example after the JSON escapes of `"`, `\`, U+2028 and U+2029).
- A repository has at most 100000 usages, from at most 1000 managers of `packageFiles` (initial). A usage has at most 1000 update targets, and the text values of its update targets have at most 1 MiB together. Above a cap, the writer indexes the first entries and logs a warning. It writes with batched `INSERT ... RETURNING id`, because `package_update_target` needs the identity IDs of the usages.
- `registryUrl` without user and password: the writer parses the value with the URL parser of Go. A value that does not parse becomes `__unknown__`. A value without user information and without `@` in its authority (for a value without a scheme: the text after any leading `/` and `\` up to the first `/`, `\`, `?` or `#`; Renovate prefixes such a value with `https://`) is stored byte for byte. If the parser finds user information, the writer removes exactly that text and its `@` from the raw value, and does not build the value again. If an `@` is still in the authority, or in the opaque part (`user:pass@ghcr.io` without a scheme), the value becomes `__unknown__`. A value without a host for the Go parser becomes `__unknown__` if the first segment after its scheme (if any) and after any leading `/` and `\`, up to the first `/`, `\`, `?` or `#`, holds an `@`: WHATWG URL reads that segment as the authority. An `@` in the path, as in an npm scope, stays.
- An update of the type `replacement` without a `newName`, or with a `newName` that fails its check, is stored as `replacement_name = ''`. The CLI never reports an empty `newName`. The filter `replacementAvailable` thus matches it, and the read gives `replacement` with `newName` `null` ([Section 3.2](03-data-model.md)).
- A report without `packageFiles` (absent, `null`, or above the limit of the ingest) writes nothing, and the rows stay. A `packageFiles` value that is not a JSON object also writes nothing, with a warning. An empty object deletes the rows of the repository. A `packageName` that is an empty string counts as absent, so the index takes `depName`. A `depType` that fails its check is stored as an empty string with a warning. A base branch that fails the branch check of Section 7.6 counts as no base branch. The log of a write has one line for each kind of warning, with the number of these warnings and the place of the first one. (Design decision, ADR-040.)

The index rows come from the report `packageFiles` (the CLI puts the package files of the base branch of the report there, Section 7.6). Each dependency gives one `Usage`:

| `Usage` field | Source in the report dependency | Rule |
| --- | --- | --- |
| `repository.fullName` | — | Repository full name |
| `packageName` | `packageName`, else `depName` | The index skips a dependency without both. |
| `registryUrl` | `updates[0].registryUrl`, else `registryUrls[0]` | Without user and password. `__unknown__` if absent (GQL:L104-L107). |
| `baseBranch` | — | The base branch of the index ("Index writes") |
| `packageFilePath` | `packageFile` of the package file | — |
| `manager` | Key of `packageFiles` | — |
| `depType` | `depType` | Empty string if absent, because the field is non-null |
| `depName`, `currentValue`, `currentDigest`, `lockedVersion`, `sourceUrl`, `datasource`, `skipReason`, `deprecationMessage` | Same names | `datasource` is non-null. The index skips a dependency without it. |
| `abandoned` | `isAbandoned` | `null` if absent |
| `deprecated` | `deprecationMessage` | `true` if not empty, else `null` (GQL:L166-L169) |
| `replacement.newName` | `newName` of an update with `updateType` `replacement` | `replacement` is `null` without such an update. With such an update, `replacement` is not `null`, and `newName` is `null` if the update has no valid `newName`. |
| `indexedAt` | — | Time of the index write, RFC 3339 UTC |
| `updateTargets` | `updates[]` | One `UpdateTarget` for each update with a `branchName` |

| `UpdateTarget` field | Source |
| --- | --- |
| `updateType` | `updateType` |
| `toVersion`, `toDigest`, `toValue` | `newVersion`, `newDigest`, `newValue` |
| `updateState.branchName` | `branchName` of the update |
| `updateState.prNumber` | `prNo` of the report branch with that name, else `null` |
| `updateState.state` | `result` of that report branch, else `unknown` |
| `updateState.indexedAt` | Time of the index write |

The dependency fields come from `renovate/lib/modules/manager/types.ts:L170-L334`.

### Schema summary

Plumbline serves the two MIT SDL files without change (EE-157 to EE-163). `gqlgen` generates the server schema-first from them (ADR-002). The generator reads only the copies `third_party/mend/packages.graphql` and `third_party/mend/repository-packages.graphql` of the repository (Section 7.3.1, ADR-028). These files give the type and the null rule of each field. The tables below are a summary.

| SDL file | Root | Root fields | Endpoints |
| --- | --- | --- | --- |
| `packages.graphql` (232 lines) | `Query` | `searchPackages`, `searchUsages` | `POST /system/v1beta1/packages/graphql` (all organizations); `POST /api/v1beta1/orgs/{org}/-/packages/graphql` (one organization) |
| `repository-packages.graphql` | `RepositoryQuery` (`schema { query: RepositoryQuery }`) | `searchUsages` | `POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql` (one repository) |

| Type | Fields |
| --- | --- |
| `PackageConnection` | `nodes: [PackageSummary!]!`, `pageInfo: PageInfo!` |
| `PackageSummary` | `datasource`, `packageName`, `registryUrl` (all non-null) |
| `UsageConnection` | `nodes: [Usage!]!`, `pageInfo: PageInfo!` |
| `Usage` | `repository { fullName }`, `packageName`, `registryUrl`, `baseBranch`, `packageFilePath`, `manager`, `depType`, `depName`, `currentValue`, `currentDigest`, `lockedVersion`, `sourceUrl`, `datasource`, `abandoned`, `deprecated`, `deprecationMessage`, `skipReason`, `replacement { newName }`, `indexedAt`, `updateTargets` |
| `UpdateTarget` | `updateType`, `toVersion`, `toDigest`, `toValue`, `updateState` |
| `UpdateState` | `branchName`, `prNumber`, `state`, `indexedAt` |
| `PageInfo` | `hasNextPage`, `endCursor` (`null` for an empty page) |

| Argument | `searchPackages` | `searchUsages` |
| --- | --- | --- |
| `datasource`, `packageName`, `currentValue`, `currentDigest`, `lockedVersion` | — | Yes |
| `packageNameContains`, `registryUrl`, `abandoned`, `deprecated`, `replacementAvailable` | Yes | Yes |
| `first` (default 50), `after` | Yes | Yes |

The scope of an endpoint comes from the path. A GraphQL argument cannot change it (OA:L983-L988, EE-157).

### Filter semantics (EE-161)

Each supplied filter must match the same usage. The filters combine with AND (GQL:L3, L39). This query shows `searchUsages`. The columns follow [Section 3.2](03-data-model.md):

```sql
SELECT u.*, r.full_name
  FROM package_usage u
  JOIN repo r ON r.id = u.repo_id
  JOIN org  o ON o.id = r.org_id
 WHERE r.enabled AND r.removed_at IS NULL AND o.enabled
   AND ($1::bigint IS NULL OR o.id = $1)                   -- organization endpoint
   AND ($2::bigint IS NULL OR r.id = $2)                   -- repository endpoint
   AND ($3::text  IS NULL OR u.datasource = $3)            -- exact
   AND ($4::text  IS NULL OR u.package_name = $4)          -- exact, case-sensitive
   AND ($5::text  IS NULL OR lower(u.package_name) LIKE '%' || lower($5) || '%' ESCAPE '\')
   AND ($6::text  IS NULL OR u.registry_url = $6)          -- exact; '__unknown__' is stored as is
   AND ($7::text  IS NULL OR u.current_value = $7)         -- exact; ranges are not evaluated
   AND ($8::text  IS NULL OR u.current_digest = $8)
   AND ($9::text  IS NULL OR u.locked_version = $9)        -- no fallback
   AND ($10::bool IS NULL OR u.abandoned = $10)
   AND ($11::bool IS NULL OR ($11 AND u.deprecated))       -- false matches nothing
   AND ($12::bool IS NULL OR ($12 AND u.replacement_name IS NOT NULL))
   AND ($13::text IS NULL OR (r.full_name, u.id) > ($13, $14::bigint))
 ORDER BY r.full_name, u.id
 LIMIT $15 + 1;
```

| Filter | Rule | Source |
| --- | --- | --- |
| `datasource` | Exact | GQL:L42-L43 |
| `packageName` | Exact, case-sensitive. The index stores `depName` when `packageName` is absent. | GQL:L45-L46 |
| `packageNameContains` | Case-insensitive substring. The API escapes `%`, `_` and `\`. | GQL:L6-L9 |
| `registryUrl` | Exact, without URL normalization. `__unknown__` matches usages without a registry URL. | GQL:L11-L14; OA:L1746-L1756 |
| `currentValue` | Exact string | GQL:L58-L61 |
| `currentDigest`, `lockedVersion` | Exact | GQL:L63-L69 |
| `abandoned` | Matches the CLI result | GQL:L16-L19 |
| `deprecated`, `replacementAvailable` | `true` matches a reported value. `false` matches nothing. | GQL:L21-L29 |

`searchPackages` returns the distinct triples (`datasource`, `package_name`, `registry_url`) of the usages that match. The order and the keyset are that triple.

The first cast of a parameter fixes its type for the statement. Thus `$1`, `$2` and `$14` have the cast `::bigint` (the IDs and the keyset ID), as the keyset query of `getOrgs` has `$3::bigint` ("Pagination", Section 7.2). A test prepares this statement on PostgreSQL. (Design decision, ADR-039.)

The filter of the searches shows the last indexed data of each installed repository (`r.removed_at IS NULL` is the same as `r.state = 'installed'`). Each path that enqueues jobs from the index (the package job trigger, the task `package-fanout` and the scan of [Section 4.11](04-discovery-scheduling.md)) also excludes a suspended organization (`o.suspended`) and a removed organization (`o.removed_at IS NOT NULL`), because the dispatcher and purge drop the jobs of these organizations. (Design decision, ADR-039.)

### Pagination (EE-163)

- `first` is from 1 to 10000. A larger value becomes 10000 (GQL:L31-L32). A value below 1 gives a GraphQL error with `extensions.code` `BAD_USER_INPUT`. An explicit `first: null` counts as 50. (Design decision, ADR-039.)
- `after` is an opaque cursor with the format of Section 7.2. Its `op` is the root field. Its `f` is the hash of the filters and of the scope.
- A cursor with other filters, or a cursor that does not decode, gives a GraphQL error with `extensions.code` `INVALID_CURSOR`. The root fields are non-null, so the null of the field goes up to the root: `data` is `null`. The HTTP status is `200`, because the operation ran. (Design decision, ADR-039.)
- `pageInfo.hasNextPage` is `true` if row `first + 1` exists, or if the page ended before `first` nodes (next rule). `endCursor` is the cursor of the last node, or `null` for an empty page.
- A page of `searchUsages` holds at most 8 MiB. It ends before the usage that goes above this size, with fewer than `first` nodes and `hasNextPage` `true`, and it always has at least one usage. The size counts a fixed part for each usage and for each update target that the query selects, and the length of each stored value as a JSON string. A usage of a normal report has about 1 to 2.5 KiB, so only very large values or many update targets end a page early. A client follows `hasNextPage` and `endCursor`, and does not compare the number of the nodes with `first`. The list of the Packages screen has the same rule. At the cut, the API ends the statement with a cancel request on its connection, so PostgreSQL neither reads nor sends the rest; the connection serves the next page. This end is no database error (`plumbline_db_errors_total`, Section 10.4.2). Inside a transaction the page reads the rest instead. (Design decision, ADR-039.)
- Pages read live data, not a snapshot (GQL:L110-L118; OA:L2063-L2066).

### Transport and limits (EE-164)

| Rule | Value |
| --- | --- |
| Method | `POST` only. Another method gets `405` with `ErrorResponse` without `plumblineCode`, and the header `Allow: POST`. The method check comes before the API switch check: a `GET` to an endpoint whose switch is off gets `405`, not `api-disabled`. (Design decision, ADR-039.) |
| Request | `GraphqlRequest`: `query` (necessary), `variables`, `operationName`, `extensions` (OA:L2216-L2242). `variables` and `operationName` can be `null`. `extensions` is an object or `null`, and Plumbline ignores it. The request `Content-Type` is not checked. |
| Operation types | `query` only. A `mutation` or a `subscription` gets `400`. |
| Response media type | `application/graphql-response+json; charset=utf-8` if the `Accept` header names `application/graphql-response+json`; else `application/json; charset=utf-8` (OA:L2119-L2141) |
| `200` | The operation ran. The body can have `data`, `errors` or both. |
| `400` | No operation ran. The body is a `GraphqlResponse` without `data`, in both modes. The cases are in the table "Request errors" below. |
| `401`, `403` | As in Section 7.2, with `ErrorResponse`, not `GraphqlResponse` |
| `500` | `ErrorResponse` with `plumblineCode: internal`: a fault before the operation starts (the scope lookup, the wait for a free place of the row "Memory budget", the database connection, the time limit). (Design decision, ADR-039.) |
| Introspection | On, as in EE (PKG:L60-L106) |
| Depth limit | `api.graphql.maxDepth`, 10 levels (initial). A deeper query gets `400` with `extensions.code` `QUERY_TOO_DEEP`. The fields of the subtree of `__schema` and `__type` count against a fixed limit of 16 levels instead, because the standard introspection query of the GraphQL tools nests 13 to 15 levels. A root field is level 1. Fragment spreads and inline fragments add no level. The check runs before the validation of the document. (Design decision, ADR-039.) |
| Parser limit | A query document with more than 10000 tokens, or with selection sets, list and object values and list types nested deeper than 1000 levels in total (the gqlparser limit, parser.MaxNestingDepth), gets the parse error (`GRAPHQL_PARSE_FAILED`). (Design decision, ADR-039.) After the depth limit and before the validation, a document with more than 300 selections gets `400` with `extensions.code` `GRAPHQL_VALIDATION_FAILED`, in both modes. The selections are the fields and the fragment spreads of all operations and fragment definitions of the document, counted as written: a spread counts once and is not expanded, and an inline fragment does not count (its fields count). A document with a name longer than 255 bytes (for example an alias) gets the same answer. The validation compares same-named sibling fields, and the fragment spreads of one selection set, in pairs, and one conflict repeats the names of all pairs of subfields in its message; these limits bound that work. The rule of the field conflicts runs after the other rules, only if they found no error. A response holds at most 100 errors, the errors of the operation included: the first 100. The message of a validation error ends after 1000 bytes with `...`. (Design decision, ADR-039.) |
| Complexity limit | `api.graphql.maxCost`, 10000 (initial), in `gqlgen` complexity units. The engine computes the cost with the rule of the `gqlgen` extension `FixedComplexityLimit` (`99designs/gqlgen` `graphql/handler/extension/complexity.go:L41-L49`, `complexity/complexity.go`, accessed 2026-11-28), with one change. The default `gqlgen` cost of a field is 1 plus the cost of its children (`complexity/complexity.go:L132-L139`, accessed 2026-11-28). The `gqlgen` rule gives the field `__schema` and its whole subtree the cost 0 (`complexity/complexity.go:L48-L50`). Plumbline gives each field of this subtree the default cost, as every other field, because nothing else bounds the width of the subtree: the depth limit bounds its nesting, the selection limit counts a fragment once, and aliases and fragment spreads multiply its fields. The standard introspection query of the GraphQL tools costs 199. Plumbline adds a complexity function for `searchPackages` and `searchUsages` that multiplies the cost of the children by `first`: cost = 1 + (cost of the children) × min(max(`first`, 1), 10000), where `first` is 50 (the SDL default) if the argument is absent. (Design decision, ADR-039.) A query above the limit gets `400` with `extensions.code` `COMPLEXITY_LIMIT_EXCEEDED` and the message of the extension (`complexity.go:L14`, `:L77-L84`). The engine computes this cost before the executor, and it computes the cost of each named fragment once, because the cost of a fragment does not depend on the place of its spread. Thus a document whose fragments each spread the next one twice gets `400` at once, also when the fragments select only `__schema`. The engine does not run the extension itself, because its walker expands each spread again and does not stop at the time limit. The product of the complexity function and each sum stop at the largest integer, so a cost cannot wrap around. The metric result is `rejected-cost`. (Design decision, ADR-039.) |
| Memory budget | 4 KiB for each unit of `api.graphql.maxCost`, and at least the budget of its initial value, about 39 MiB. The cost does not see the length of a response key (an alias), the elements of the lists of introspection and of `updateTargets`, and the size of the stored values. The budget counts them while the operation runs: each page of the index when it is read, each object of the answer with its selected fields before it is made, and each string of the answer. An operation above its budget stops. It gets `200` with `data` `null` and exactly one error, with `extensions.code` `COMPLEXITY_LIMIT_EXCEEDED`, in both modes, and the metric result is `rejected-cost`. A query with one root field that selects each field one time never goes above the budget, for any data of the index, because of the size of a page ("Pagination") and the caps of the index ("Index writes"). Thus no repository can stop a client that reads all pages. The engine makes the elements of a list one after the other (`exec.worker_limit` of `gqlgen`), not with one goroutine for each element. A replica serves at most 4 GraphQL requests at the same time (initial). A request takes its place before the parse and keeps it until its response is written, at most until its write deadline (Section 7.1). A further request waits for a place within its time limit, then it gets `500` `internal`. Thus the GraphQL requests of a replica together use at most 4 budgets ([Section 10.2.3](10-operations.md)). (Design decision, ADR-039.) |
| Time limit | 10 s for each request (initial), from the start of the handler. Before the operation starts, the expiry gives `500` `internal`. During the operation, it gives `200` with a GraphQL error with `extensions.code` `INTERNAL_SERVER_ERROR` and the message `time limit`, and `null` for the fields that did not finish. The engine checks the context of the request before each field resolves, the fields of introspection included, whose resolvers do not read it. After the expiry, a field that has not started gets this error, and its children do not resolve. The end of the client connection stops the operation in the same way. The context of the request cancels the database statement. (Design decision, ADR-039.) |

EE documents no depth or complexity limit (EE-164). The limits are a design decision. The `gqlgen` handler extensions are `apq.go`, `complexity.go` and `introspection.go`; none of them limits the depth (`gh api repos/99designs/gqlgen/contents/graphql/handler/extension`, accessed 2026-11-28). Plumbline checks the depth on the parsed document before the run.

The `gqlgen` POST transport answers `422` for a parse or validation error with `application/json`, and `400` with `application/graphql-response+json` (`graphql/handler/transport/http_get.go:L112-L129`, accessed 2026-11-28). Neither matches the status rules of this table. Thus Plumbline sets the HTTP status itself, from the error kind, before it writes the response. (Design decision.)

`errors[].extensions.code` takes these values: `GRAPHQL_PARSE_FAILED` and `GRAPHQL_VALIDATION_FAILED` (the `gqlgen` codes, `graphql/errcode/codes.go:L7-L10`), `BAD_REQUEST`, `BAD_USER_INPUT`, `INVALID_CURSOR`, `QUERY_TOO_DEEP`, `COMPLEXITY_LIMIT_EXCEEDED`, `INTERNAL_SERVER_ERROR`. `GraphqlError.extensions` allows them (OA:L2263-L2295). `GraphqlResponse` itself gets no extension field. `BAD_REQUEST` is for a request that Plumbline cannot read; `BAD_USER_INPUT` stays for the value of an argument (for example `first` below 1). (Design decision, ADR-039.)

Request errors. These cases get `400` with a `GraphqlResponse` without `data` (design decision, ADR-039):

| Case | `extensions.code` | `ee` mode with `application/json` |
| --- | --- | --- |
| A body that is not a JSON object, an unknown member, a `query` that is missing or not a string, `variables` that is not an object or `null`, `operationName` that is not a string or `null`, `extensions` that is not an object or `null` | `BAD_REQUEST` | `400` |
| A bad `org` path (rule 4) or `orgRepo` path (rule 5) of Section 7.2 on the three GraphQL operations | `BAD_REQUEST` | `400` |
| A parse error | `GRAPHQL_PARSE_FAILED` | `200` with `errors` and no `data` |
| A failed rule of the validation of the document | `GRAPHQL_VALIDATION_FAILED` | `200` with `errors` and no `data` |
| More than 300 selections, or a name longer than 255 bytes | `GRAPHQL_VALIDATION_FAILED` | `400` |
| A `mutation` or `subscription`, an unknown `operationName`, a variable that does not coerce | `GRAPHQL_VALIDATION_FAILED` or `BAD_USER_INPUT` | `400` |
| Above the depth limit | `QUERY_TOO_DEEP` | `400` |
| Above the complexity limit | `COMPLEXITY_LIMIT_EXCEEDED` | `400` |

With `application/graphql-response+json`, each case gets `400` in both modes. A body above the limit of Section 7.1 keeps the `ErrorResponse` with `plumblineCode: body-too-large`, which Section 7.11 allows. OA documents only `GraphqlResponse` for the `400` of these operations ("Invalid GraphQL request parameters"), so the `BAD_REQUEST` answer to a bad path adds no difference from OA.

Faults. Plumbline resolves the scope and gets a database connection before the operation starts. A fault there gets `500` with `ErrorResponse` `internal`. A fault during the operation gets `200` with a GraphQL error with `extensions.code` `INTERNAL_SERVER_ERROR` and `null` data for the fields of the fault. An operation above its memory budget is not a fault: it gets the answer of the row "Memory budget". (Design decision, ADR-039.)

A repository that is not installed, removed or disabled on `repoPackagesGraphql` follows rule 5 of Section 7.2: a caller whose grant covers each name gets `200` with empty lists, and a caller with only RBAC grants gets `403`. The filter of the queries gives the empty lists. (Design decision, ADR-039.)

The unit of `api.graphql.maxCost` is the `gqlgen` complexity unit, not a count of nodes. With the initial limit of 10000, a query that selects all fields of `Usage` with `updateTargets` gets a `first` of about 300 at most. The owner can raise `api.graphql.maxCost` ([Section 9.2](09-configuration.md)); the memory budget grows with it, so the container then needs a higher memory limit ([Section 10.2.3](10-operations.md)). The text of FR-PKG-006 ("10000 nodes") stays; the owner accepts FR-PKG-006 on this unit in the record of M5 (Section 13.4.7). (Design decision, ADR-039.)

### Package job trigger (EE-118, EE-137, EE-165, U-31)

`POST .../packages/{datasource}/{packageName}/jobs` applies these steps:

1. Decode `datasource` and `packageName` one time. An empty value gets `400`.
2. Count the distinct repositories with a usage that matches `datasource`, `packageName` and the optional query filters `registryUrl`, `currentValue`, `currentDigest` and `lockedVersion`. The scope is all organizations (EE-118) or one organization (EE-137). Only enabled repositories in enabled organizations count; a suspended or removed organization does not count ("Filter semantics").
3. If the count is not 0, insert one task `package-fanout` (executor `api`) with the list of repository IDs.
4. Return `202` with `{"matchedRepositories": <count>}` (OA:L2110-L2118). The body has no other field.

The task enqueues each repository with reason `package-api-request`, priority 25 and the normal queue routing (ADR-021, U-31). Each job uses the configuration of its repository. A job does not guarantee an update (OA:L265-L267; PKG:L420-L425). The dispatcher caps of [Section 4.9](04-discovery-scheduling.md) limit the load of a large fan-out.

These rules complete the trigger (design decision, ADR-039):

- Query filters: a value that is not UTF-8 text, a value with U+0000, or a parameter that is in the query more than one time gets `400` with `plumblineCode: invalid-parameter`. An empty value is an exact filter on the empty string, not an absent filter. Plumbline sets no length limit beyond the URL limits of the server. Unknown parameters are ignored, as on the other EE operations.
- The task row: `payload` is `{"repoIds": [...], "requestedBy": "<actor>"}`, and the column `repositories` stays empty ([Section 4.10](04-discovery-scheduling.md)). A fan-out to 10000 repositories would otherwise put about 400 KB of names into one row of `getTaskQueue`. The system path inserts a task of the type `internal` with `org_id` `NULL`; the organization path inserts a task of the type `external` with the `org_id` of the organization. The reason is `api-request`, and the `dedup_key` is `package-fanout:<Plumbline-Request-Id>`.
- Audit: `enqueueSystemPackageJobs` writes `package-jobs.enqueue` with the result `ok` in the transaction of the task insert, also for 0 matches (`details` `{"repositories": 0}`). It writes `denied` for a `403`, with the decoded target, or `NULL` for a path that does not decode. The System scope action of the Packages screen writes the same row through the service layer ([Section 8.3](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md)). The organization trigger (REST or UI) writes no row.
- The handler of the task works in batches of 500 repositories, one transaction for each batch. It checks each repository again with the enqueue rule of [Section 4.7.2](04-discovery-scheduling.md) and skips a repository that is removed, disabled, not installed or in a suspended organization, without an error. The priority comes from the rules of [Section 4.6](04-discovery-scheduling.md): 25 plus the offset of the repository rule, at least 0, with the override of `limits.jobPriorities`. `not_before` is now, and `requested_by` is the `requestedBy` of the payload. The queue layer writes `job.queued` (Section 7.9). Each upsert counts in `plumbline_jobs_enqueued_total{role="api",reason="package-api-request",result}` with the result `inserted`, `updated` or `unchanged` ([Section 10.4](10-operations.md)).
- Checkpoint: each batch transaction also runs `UPDATE plumbline.task SET payload = jsonb_set(payload, '{done}', to_jsonb($n)) WHERE id = $1 AND claimed_by = $2 AND state = 'running'`, and rolls the batch back unless exactly one row changed. A retry, or a worker that claims the task after an expired lease, starts at `payload.done`. Thus a repository of a finished batch never gets a second `package-api-request` job, also if its first job is already claimed.

Sources: GQL:L1-L232; RGQL:L1-L184; PKG:L12-L120, PKG:L378-L425; OA:L229-L288, OA:L978-L1081, OA:L1705-L1789, OA:L2060-L2141, OA:L2205-L2295; CO:L213, CO:L531; renovate/lib/modules/manager/types.ts:L170-L334; https://github.com/99designs/gqlgen/blob/master/graphql/handler/extension/complexity.go, https://github.com/99designs/gqlgen/blob/master/complexity/complexity.go, https://github.com/99designs/gqlgen/blob/master/graphql/handler/transport/http_get.go, https://github.com/99designs/gqlgen/blob/master/graphql/errcode/codes.go (master at 4c4858a47825, accessed 2026-11-28); https://github.com/vektah/gqlparser/blob/v2.5.64/validator/rules/overlapping_fields_can_be_merged.go, https://url.spec.whatwg.org/#authority-state (accessed 2026-12-25); r1 EE-117, EE-118, EE-135 to EE-137, EE-156 to EE-166, U-30, U-31; ADR-002, ADR-011, ADR-021, ADR-028; ADR-039; P2 §7.7.1, §7.7.2; P1 §7.4; P3 §7.4; requirements FR-PKG-001 to FR-PKG-008.

## 7.8 Merge Confidence pass-through (class B)

### Decision

The owner decided on 2026-11-28 to pass Merge Confidence through to Mend (OD-4, ADR-024). Plumbline has no substitute algorithm. EE-223 to EE-227 thus have the status `pass-through`. EE-223, EE-224, EE-225 and EE-227 need the own Mend key of the owner. EE-226 (badges) needs no key. Merge Confidence is off for coderpunch until the owner adds a Mend key (OD-4, U-50).

### CLI contract

These facts come from the CLI at `317eb0752dd7`:

| Item | Fact | Source |
| --- | --- | --- |
| Token | A host rule with `hostType: merge-confidence` that matches the base URL. Without a token, the CLI sends no request and uses no confidence. | `renovate/lib/util/merge-confidence/index.ts:L24`, L230-L236, L271-L276 |
| Base URL | `mergeConfidenceEndpoint`, a global-only option. The default is `https://developer.mend.io/`. The CLI adds a `/` at the end. | `renovate/lib/config/options/index.ts:L163-L171`; `index.ts:L252-L269` |
| Start-up call | `GET <base>api/mc/availability`, one time for each process | `index.ts:L238-L243`; `renovate/lib/workers/global/initialize.ts:L138` |
| Lookup call | `GET <base>api/mc/json/<datasource>/<package>/<current>/<new>` for `major`, `minor` and `patch` only. In the package name, `/` becomes `%2f` and `:` becomes `%3A`. `url-join` keeps the path of the base, for example `/mc/` ([Section 6.12](06-depot.md)). | `index.ts:L119-L133`, L169-L179; `renovate/lib/util/url.ts:L18-L23` |
| Fixed values | `high` for `pin` and `pinDigest`; `neutral` for `digest`, `bump`, `lockFileMaintenance`, `lockfileUpdate`, `rollback`, `replacement` | `index.ts:L74-L87` |
| Response | JSON `{"confidence": "<level>"}`. Levels: `low`, `neutral`, `high`, `very high`. | `schema.ts:L3-L5`; `common.ts:L1-L6` |
| Authentication header | `Authorization: Bearer <token>`, the default for a host type without a platform rule | `renovate/lib/util/http/auth.ts:L26-L67` |
| CLI cache | Package cache namespace `merge-confidence`, 60 minutes. The key contains the SHA-256 of the token and the URL. | `index.ts:L180-L214` |
| Errors | `ETIMEDOUT`, `ECONNRESET`, `403` or a `5xx` stop the run. Other errors, also `401` and `ECONNREFUSED`, give a warning and `neutral`. | `index.ts:L284-L300`; `renovate/lib/util/http/status.ts:L58-L60`, `:L119-L122` |
| Datasources | `mergeConfidenceDatasources`, default `go`, `maven`, `npm`, `nuget`, `packagist`, `pypi`, `rubygems`. `allowedValues` limits the option to this list. | `renovate/lib/config/options/index.ts:L173-L182`; `renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11` |

### Wire path in Plumbline

The Mend key must not enter a job VM (OD-4). ADR-024 records the design. The path of a lookup is:

```mermaid
flowchart LR
    J["plumbline-job (CLI)"] -->|"GET /mc/api/mc/json/... with the placeholder token"| D["depot-http :8443"]
    D -->|"same escaped path with the Mend key"| M["developer.mend.io"]
    M -->|"confidence JSON"| D
    D -->|"same status and body"| J
```

1. The owner puts the Mend key into a SealedSecret in the namespace `plumbline`. Only `depot-http` mounts it, at `depot.mergeConfidence.keyFile` (ADR-020, ADR-024). [Section 11.12](11-security.md) gives the rules for the key.
2. The owner sets `depot.mergeConfidence.enabled: true` ([Section 9.2](09-configuration.md)). A pool can also turn the feature off for its jobs ([Section 6.8](06-depot.md)).
3. The feature can be on for a tenant (`tenants[].mergeConfidence`) and a pool (`pools[].depot.mergeConfidence`). For each job of them, the controller writes the fixed keys of the example into `config.json` ([Section 5.4](05-execution.md)). It also writes `mergeConfidenceDatasources` with `depot.mergeConfidence.datasources` (FR-SUB-016).
4. The CLI calls `depot-http` with the placeholder token.
5. `depot-http` forwards only the two paths, with the Mend key ([Section 6.12](06-depot.md)).

```json
{
  "mergeConfidenceEndpoint": "https://depot-http.plumbline.svc:8443/mc/",
  "mergeConfidenceDatasources": ["go", "maven", "npm", "nuget", "packagist", "pypi", "rubygems"],
  "hostRules": [
    {
      "hostType": "merge-confidence",
      "matchHost": "https://depot-http.plumbline.svc:8443/mc/",
      "token": "plumbline-mc-placeholder"
    }
  ]
}
```

The placeholder token `plumbline-mc-placeholder` (`depot.mergeConfidence.placeholderToken`) is not a secret. The CLI needs a token to turn on the feature (`index.ts:L233-L236`). Without the feature, the controller writes no `merge-confidence` host rule. The CLI then sends no Merge Confidence request.

### Proxy contract

[Section 6.12](06-depot.md) specifies the implementation. This table is the contract that the EE rows need:

| Rule | Value |
| --- | --- |
| Paths | `GET /mc/api/mc/availability` and `GET /mc/api/mc/json/<datasource>/<package>/<from>/<to>` only. Section 6.12 gives the answer for other paths and methods. |
| Path form | The proxy keeps the escaped path of the job, so `%2f` and `%3A` reach Mend as the CLI sent them (ADR-024). |
| Upstream | `depot.mergeConfidence.upstream`, default `https://developer.mend.io/`, the CLI default |
| Datasources | `depot.mergeConfidence.datasources`, default the 7 datasources of the CLI. The proxy refuses another datasource with `404`. |
| Credential | The proxy removes the request headers of the job, with the placeholder `Authorization`. It sends `Authorization: Bearer <Mend key>`, the form that the CLI sends to Mend direct (`auth.ts:L66-L67`). The key comes from the file `depot.mergeConfidence.keyFile` (`PLUMBLINE_MC_KEY_FILE`). |
| Single flight | One upstream request for identical concurrent paths |
| Response cache in the proxy | Off by default (`depot.mergeConfidence.responseCacheTTL: 0s`), because nobody checked the Mend terms for a cache |
| Status and body | The proxy returns the upstream status and body without change. It never makes up a level. Thus a Mend `403` or `5xx` stops the run, as with a direct call (ADR-024). |
| No answer from Mend | `502` or `504`. The CLI then stops the run. |
| Log | The proxy never writes the key or the `Authorization` header to a log or a metric. |
| Egress | `depot-http` needs TCP 443 to `developer.mend.io` ([Section 12.4](12-h3xinfra-deployment.md)). |

The CLI cache of Merge Confidence results goes to `depot-kv` under the tenant prefix ([Section 6.4](06-depot.md)). The key has the hash of the placeholder token. Thus the jobs of one trust domain share a result for 60 minutes. This is the normal CLI behavior with a shared package cache (`index.ts:L180-L214`). (Inference.)

If `depot-http` itself is not reachable, the CLI gets a connection error. `ECONNREFUSED` is not in the list of stop errors. Thus the CLI logs a warning and uses `neutral` (`index.ts:L284-L300`). A connection timeout (`ETIMEDOUT`) stops the run instead. Not verified: which of the two errors a job gets when the Service of `depot-http` has no ready endpoint. Test: remove the ready endpoints of the Service `depot-http`; the replicas and the headless Service stay, so the gate of Section 6.7 stays open (FR-DEPOT-012). Then run one job with Merge Confidence on (ET-14).

### EE rows

| EE row | Rule in Plumbline | Status |
| --- | --- | --- |
| EE-223 Merge Confidence Workflows | The Mend key file (`depot.mergeConfidence.keyFile`, `PLUMBLINE_MC_KEY_FILE`) and `depot.mergeConfidence.enabled` replace `MEND_RNV_MC_TOKEN` (CO:L57). `depot.mergeConfidence.upstream` replaces `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` (CO:L443-L445; [Section 9.4](09-configuration.md)). Off without a key (U-50). | `pass-through` |
| EE-224 API contract (CLI side) | The two paths reach Mend through the proxy without change. | `pass-through` |
| EE-225 `matchConfidence` and the status check | They work without a CLI change, because the CLI gets the Mend levels. | `pass-through` |
| EE-226 Badges | Public images on `https://developer.mend.io/api/mc/badges/...` in the pull request body (`renovate/lib/config/options/index.ts:L3510-L3519`). The presets `mergeConfidence:all-badges` and `mergeConfidence:age-confidence-badges` add the columns (`merge-confidence.preset.ts:L13-L40`). The browser of the reader loads the images direct from Mend, with no key. Plumbline has no part (class TC-19 of [Section 6.1](06-depot.md), from r2 §3; OD-4). | `pass-through` |
| EE-227 Supported datasources | The controller writes `depot.mergeConfidence.datasources` into `mergeConfidenceDatasources`. The CLI allows only its own list (`allowedValues`). | `pass-through` |

U-36 has a new rule (OD-4): Plumbline does not support the EE value `auto`. Only an explicit Mend key turns the feature on. The controller passes the endpoint to the job through `config.json`, not through `Settings.env`.

Sources: renovate/lib/util/merge-confidence/index.ts:L24-L301; renovate/lib/util/merge-confidence/common.ts:L1-L6; renovate/lib/util/merge-confidence/schema.ts:L1-L5; renovate/lib/util/http/auth.ts:L16-L67; renovate/lib/util/http/status.ts:L58-L60, L119-L122; renovate/lib/util/url.ts:L18-L23; renovate/lib/workers/global/initialize.ts:L138; renovate/lib/config/options/index.ts:L163-L182, L3510-L3519; renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L40; CO:L57, CO:L443-L447; reconcile.md (MC endpoint and setting names, EE-226); Renovate spec Sections 5.12, 7.16; r1 EE-223 to EE-227, EE-234, U-36, U-50; r2 §3 (classes TC-14 and TC-19 of Section 6.1); OD-4; ADR-009, ADR-013, ADR-020, ADR-024; requirements FR-SUB-008 to FR-SUB-016.

## 7.9 Events

This section specifies the two event streams, the writers of the outbox, the publisher and the sinks `log`, `http` and `kafka`.

### Streams

Plumbline has two event streams (ADR-015):

| Stream | Content | Source | Sinks | Key |
| --- | --- | --- | --- | --- |
| EE raw stream | Each CLI stdout line at level `info` (30) or higher. The value is the JSON line with the added field `org` (EE-196, ADR-033). | Stdout chunks of the jobs ([Section 5.11](05-execution.md)) | `kafka` only, as in EE | The value of the first key of `events.kafka.partitionKeyCandidates` that the line has, else `null` (EV:L54-L82) |
| Typed events | One JSON object for each state change, with a schema version (U-25) | `event_outbox` rows ([Section 3.2](03-data-model.md)) | `log`, `http`, `kafka` | `<org>/<repo>`, or `<org>` for an organization event |

`events.rawStream` and `events.typed` turn each stream on or off ([Section 9.2](09-configuration.md)). Both are `true` by default.

The controller removes the exact bytes of the job credentials from each chunk before it stores the chunk (ADR-023). Thus the raw stream carries the lines of the stored stdout log. The publisher adds one field to each raw line: `org`, the organization name, as EE has it (ADR-033). If a line has the field `org` already, the publisher replaces its value and removes each further `org` of the line. The stored stdout log does not get the field. A record header also carries the organization (see "Kafka sink"). (Inference: the field `org` of the EE example comes from EE, not from the CLI.)

Job VMs never reach a sink (EE-194 note, FR-EVT-008). Plumbline reads FR-EVT-008 in this way: a job Pod holds no sink credential (no HMAC key, no SASL password, no TLS client key) and has no network path to a sink in the cluster or in a private address range. A public sink on TCP port 443 is reachable at the network level through the `public443` egress of the jobs ([Section 5.7](05-execution.md)), but a job cannot sign a batch (HMAC) or authenticate (SASL or mTLS). [Section 11.7](11-security.md) lists this residual risk. DT-06 and ST-10 prove that the sinks in the cluster are not reachable. The owner accepted this reading on 2026-12-25 (record of M5, Section 13.4.7). (Design decision, ADR-039.)

### Writers of the outbox

The role that writes a state change also writes the `event_outbox` row in the same transaction (ADR-015). `pending_sinks` of the row starts with the configured sinks that take typed events. If no sink takes typed events, the writers insert no row ([Section 3.2](03-data-model.md)).

| Type | Writer | Trigger |
| --- | --- | --- |
| `job.queued` | The role that runs the enqueue upsert: `plumbline-api` (API, inbox mapping, package fan-out, remediate scan) or `plumbline-controller` (schedulers, start-up) | Upsert result `inserted` or `updated`. A retry of a job and the release of a claim write no `job.queued`: `job.started` of the next attempt and `job.finished` cover them. (Design decision, ADR-039.) |
| `job.started` | `plumbline-controller` | Job state changes to `running` |
| `job.finished` | The role that writes the `job_history` row: `plumbline-controller` (finalize, [Section 5.9](05-execution.md)), `plumbline-api` (cancel of a pending job, purge) or the role of App Sync (a pending job of a removed repository) | History row written. For a job that never ran, `durationMs` is `null`. (Design decision, ADR-039.) |
| `repo.status_changed` | `plumbline-controller` | Repository status changes at finalization. `data.from` and `data.to` are EE values (`new` becomes `unknown`, `kernel-out-of-memory` becomes `resource-limit`). The event is written only when the two differ. (Design decision, ADR-039.) |
| `pr.created` | `plumbline-api` (ingest or inbox mapping) | First insert of a `pull_request` row. A first insert in the state `merged` writes `pr.created` and `pr.merged`. (Design decision, ADR-039.) |
| `pr.merged` | `plumbline-api` (ingest or inbox mapping) | Row state changes to `merged`, also on a first insert in the state `merged` |
| `queue.changed` | `plumbline-api` | A worker queue operation of Section 7.3.3 changes a row. The REST operations and the Queues screen of the Web UI call the same service function, which writes the row ([Section 8.6](08-auth-rbac-ui.md)). A call that changes no row writes no event; its audit row stays. The reconcile of [Section 9.6](09-configuration.md) writes no event. (Design decision, ADR-039.) |
| `org.installed` | The role that writes the organization row ([Section 4.2](04-discovery-scheduling.md)) | A new organization row, or an update that clears `removed_at` or sets a new `installation_id` (a new installation). A suspend or an unsuspend writes no event. `data.repositorySelection` is `null` when the column is `NULL`. (Design decision, ADR-039.) |
| `org.uninstalled` | The role that writes the organization row | The removal of the installation changes the row. A suspend or an unsuspend writes no event, because no type exists for it. (Design decision, ADR-039.) |

For the raw stream, the controller sets `job_log_chunk.raw_pending` to `true` when it stores a chunk, if the `kafka` sink and the raw stream are on.

Row layout (design decision, ADR-039):

- `event_key` is `<org>/<repo>` for an event of a repository and `<org>` for an event of an organization. For `queue.changed`, it is the target (`<org>` or `<org>/<repo>`) for `assigned` and `cleared`, and else the name of the queue.
- `payload` is a JSON object `{"org", "repository", "jobId", "data"}`. A member without a value is absent. The envelope takes `id`, `type` and `schemaVersion` from the columns, and `time` from `created_at`.
- `pr.merged` takes `mergedAt` from `merged_at` of the GitHub webhook payload. A write from the repository cache of the ingest takes `updated_in_db` of the row, else the time of the write.

### Typed event schema

All typed events share one envelope. `schemaVersion` starts at 1. A compatible change adds a field. An incompatible change increments `schemaVersion`. (Design decision.)

```json
{
  "id": "981",
  "type": "job.finished",
  "schemaVersion": 1,
  "time": "2026-11-28T10:21:44.310Z",
  "org": "coderpunch",
  "repository": "coderpunch/h3xinfra",
  "jobId": "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb",
  "data": {
    "status": "success",
    "plumblineOutcome": "success",
    "reason": "schedule-cold",
    "durationMs": 192034,
    "repositoryStatus": "activated"
  }
}
```

| Type | `data` fields |
| --- | --- |
| `job.queued` | `reason`, `priority`, `change` (`inserted`, `updated`), `queueName`, `notBefore` |
| `job.started` | `pool`, `class`, `node`, `attempt`, `queueName` |
| `job.finished` | `status` (`TerminationSummary`), `plumblineOutcome`, `reason`, `durationMs`, `repositoryStatus` (an OA `RepositoryStatus` value: the repository status when the history row is written) |
| `repo.status_changed` | `from`, `to` (OA `RepositoryStatus` values) |
| `pr.created` | `prNumber`, `prTitle`, `branchName`, `link` |
| `pr.merged` | `prNumber`, `branchName`, `link`, `mergedAt` |
| `queue.changed` | `queue`, `action` (`created`, `updated`, `deleted`, `assigned`, `cleared`), `target` (organization or repository, if any) |
| `org.installed`, `org.uninstalled` | `installationId`, `repositorySelection` |

`id` is the outbox row ID as a string. Consumers must accept duplicates and can use `id` to find them.

Field rules (design decision, ADR-039):

- `time` and each time value in `data` have the RFC 3339 form in UTC with milliseconds and `Z`, for example `2026-11-28T10:21:44.310Z`.
- A `data` field whose value can be unknown (`durationMs`, `node`, `queueName`, `notBefore`, `target`) is present with the JSON value `null`, so the schema of each type is stable.
- `org` and `repository` are present only for an event with an organization or a repository. A `queue.changed` event without a target has neither.
- `jobId` is present only when a job is the cause of the event: the three `job.*` types, `repo.status_changed`, and `pr.created` and `pr.merged` from the ingest of a job. The events of a queue, of an organization and of a webhook pull request have no job. FR-EVT-007 says "the nine types"; its text stays, and the owner accepts this rule in the record of M5 (Section 13.4.7).

### Publisher

The publisher runs in `plumbline-api` under the lease `events` (U-19, ADR-005; [Section 3.4](03-data-model.md)). Only the holder of the lease publishes. Each event arrives one or more times (U-25).

1. For each configured sink, the publisher reads up to 500 typed rows (initial) that name the sink in `pending_sinks`, ordered by `id`.
2. It sends them to the sink: one `PublishTyped` call for each slice of `events.http.batchMaxEvents` rows for the `http` sink, and one call for the 500 rows for the other sinks.
3. After the sink accepts a call, it removes the sink from `pending_sinks` of the rows of that call.
4. For the raw stream, it reads the chunks with `raw_pending` of each job in `seq` order. It sends the lines at level 30 or higher. It sets `raw_pending` to `false` after the `kafka` sink accepts the lines.

```sql
SELECT id, type, schema_version, event_key, payload, created_at
  FROM event_outbox
 WHERE $1 = ANY (pending_sinks) AND pending_sinks <> '{}'
 ORDER BY id
 LIMIT 500;

-- after the sink $1 accepted the batch
UPDATE event_outbox
   SET pending_sinks = array_remove(pending_sinks, $1),
       attempts = attempts + 1, last_attempt_at = now(), last_error = NULL
 WHERE id = ANY ($2);
```

The `SELECT` runs in a short read transaction that commits before the send. It takes no row lock: only the holder of the lease sends, and a lock with `SKIP LOCKED` would skip the rows that the read or the `UPDATE` of the loop of another sink holds, so that sink would send later rows first. The condition `pending_sinks <> '{}'` changes no result, because a row that names the sink is not empty, but it lets the planner use the partial index `event_outbox_open` ([Section 3.2](03-data-model.md)) instead of a walk over the delivered rows of the 7-day retention. The send runs outside each transaction. The `UPDATE` runs in a short transaction behind the fence of the lease `events` ([Section 3.4.7](03-data-model.md)). Thus the fence is not held during an HTTP `POST` or a Kafka produce, and the renewal of the lease does not wait for a sink. Two publishers can send a row two times after a change of the lease holder; consumers accept duplicates (U-25). (Design decision, ADR-039.)

A chunk contains whole lines ([Section 3.2](03-data-model.md)). Thus a line never spans two chunks.

Run rules of the publisher (design decision, ADR-039):

- Pacing: the publisher polls each 1 s when it has no work, and loops at once after a full batch. Plumbline adds no `NOTIFY` channel for it. After a failed send, the sink waits 5 s, then 10 s and so on, with jitter, up to 5 minutes. A success resets the wait.
- Call bound: each call of a sink has a deadline. For the `http` sink it is 3 × `events.http.timeout` + 2 × 60 s + 10 s, so that the 3 attempts of the retry rule fit. For the other sinks it is 2 minutes (initial). The `kafka` sink also ends each call at 30 s (initial), and the client ends the records of the call with it, also with `enable.idempotence: true`; a record whose request went out can still arrive later (U-25).
- Failure records: behind the fence, the publisher adds 1 to `attempts`, and sets `last_attempt_at` and `last_error` of the rows of a failed call. `last_error` holds the code of `plumbline_events_sink_errors_total` ([Section 10.4](10-operations.md)), never a secret.
- Raw batches: the publisher reads at most 20 chunks (initial) by `chunk_id` and sorts them again by (`job_id`, `seq`). A read ends with the chunk that reaches 8 MiB of stored data. A read that ends at 8 MiB counts as a full batch ("Pacing"). It sends only lines that are JSON objects with a numeric `level` of 30 or higher. A cut line and a line that is not JSON are skipped without a count, as in the live log ([Section 7.4](07-api-reporting-events.md)). The publisher decodes one chunk at a time. One call of the `kafka` sink has at most 5000 lines and ends with the line that reaches 1 MiB, because the memory of a call grows with its lines (Section 10.2.3; ADR-039). A chunk loses `raw_pending` after the call with its last line; after a failed call the publisher sends only the other chunks again.
- Raw key: the publisher computes the key after it sets `org`. A string value is the key as it is. A number or a boolean gives its JSON text. `null`, an object or an array counts as absent, and the next candidate applies. A value longer than 4096 bytes (initial) counts as absent too, because the code of a job writes the line. The length of a string counts after its JSON decode.
- Poison items: a chunk that does not decode, and a record that the broker refuses with an error that a retry cannot fix (`MESSAGE_TOO_LARGE`, `INVALID_RECORD`), are skipped. The publisher counts them in `plumbline_events_sink_errors_total{code}` and `plumbline_events_dropped_total`, and clears their `raw_pending` or their `pending_sinks` entry behind the fence. The broker refuses a whole partition batch, so the `kafka` sink sends the records of a refused batch again in smaller groups, down to one record, before it counts a record as a poison item; only a record that the broker refuses alone is skipped, and each poison item counts with its own code. A typed row that the `http` sink refuses with a `4xx` other than `429` keeps its retries, because the cause is a configuration problem; the backlog alert shows it.
- Raw drops: when the publisher skips a chunk older than 7 days, it sets `raw_pending` to `false` behind the fence and counts it in `plumbline_events_dropped_total{stream="raw",sink="kafka"}`. While the raw stream is on, the retention of the controller counts the chunks with `raw_pending` that the publisher never reached ([Section 3.6](03-data-model.md), [Section 10.4](10-operations.md)). Thus each chunk counts one time.
- Configuration changes: when the publisher of a replica starts, it reads the clock of the database and the highest `chunk_id` of `job_log_chunk` one time, before its first take of the lease. At each take of the lease, the publisher removes the sinks that are not configured from `pending_sinks` of the rows with `created_at` before that time, and clears `raw_pending` of the chunks up to that `chunk_id` if the raw stream is off. A writer that runs a new configuration starts after each replica that still runs the old one. Thus a replica of the old configuration that takes the lease during a rollout never removes a new sink from the rows of such a writer, and never clears `raw_pending` of its chunks. It counts these items as dropped and writes a warning. A cleanup that fails with an error other than the fence is tried again inside the term, with the waits of a failed send ("Pacing"), beside the loops, until it passes, the fence fails or the term ends. It keeps the bounds of the start. The dropped series of a sink that is no longer configured, and of the raw stream after `rawStream` is off, has no 0 sample before the cleanup, so it first appears with the count; the alert `PlumblineEventsDropped` uses the first-event form for this reason (Section 10.5.2). A writer of the old configuration can still write items for a removed sink or for the raw stream after the start of each new replica. These items stay until the retention deletes them after 7 days. The retention does not count them, and the backlog gauges do not show them, because both use only the sinks and streams of the configuration ([Section 3.6](03-data-model.md)). With `events.sinks: []`, `plumbline-api` takes the lease `events` one time at the start, runs this cleanup, and releases the lease. Then `plumbline_leader{lease="events"}` is 0 on each replica.
- Backlog gauges: each `plumbline-api` replica computes `plumbline_events_backlog` and `plumbline_events_oldest_undelivered_seconds` from the database, in the same read cycle as the queue gauges and with their 15 s cache (Section 10.4.4), so a standby replica shows no old value. If the read fails, the replica removes the series of the two gauges until a read succeeds. (Design decision, ADR-039.) The typed values are the count and the oldest `created_at` of the open rows of each configured sink. The raw values are the sum of `line_count` and the oldest `first_time` of the chunks with `raw_pending`; this count is an upper bound, because it includes the lines below level 30. The value is 0 without items. Only the valid pairs of stream and sink have a series.

A row that commits late gets a lower `id` than a row that the publisher sent. The `pending_sinks` list prevents a loss in that case. The order is thus by `id` in most cases, but it is not strict.

The retention deletes rows and chunks after 7 days. It counts the rows and chunks without delivery in `plumbline_events_dropped_total`, for the sinks and streams of the configuration of the controller ([Section 3.6](03-data-model.md), ADR-015). The retention must keep a chunk with `raw_pending` set until that bound, also when the debug log arrived. This 7-day bound is the backlog limit of the events; Plumbline has no limit on the number of rows. (Design decision, ADR-039.)

### Sinks

`events.sinks` (`PLUMBLINE_EVENTS_SINKS`) lists the sinks. The empty list `[]` is the sink `none` and the default. The coderpunch value is `[]`, because Loki collects the stdout of all Pods (Q17). [Section 9.2](09-configuration.md) owns the keys of this subsection. The configuration accepts only `[]`, or an empty environment value, for no sink. The value `none` gets a load error that says that "none" is the empty list. A configuration in which no stream reaches a configured sink (for example `events.typed: false` with only `log` or `http`) gets a load warning. (Design decision, ADR-039.)

| Sink | Streams | Delivery |
| --- | --- | --- |
| `none` (`[]`) | None | — |
| `log` | Typed | One JSON line for each event on stdout of the publisher: `{"time":"<RFC 3339 UTC, ms, Z>","level":"info","msg":"plumbline event","role":"api","version":"...","replica":"...","event":{...}}` |
| `http` | Typed | HTTPS `POST` of a JSON batch with an HMAC signature |
| `kafka` | Typed and raw | One record for each event or line |

The `log` and `http` sinks take no raw lines. Loki has the job stdout already, and the raw stream is a Kafka feature in EE (EV:L3-L4).

**Log sink.** The sink writes each line with one write call straight to the stdout of the role, through the redaction writer of [Section 10.6](10-operations.md). The line has the common fields of Section 10.6 (`time`, `level`, `msg`, `role`, `version`, `replica`) and the field `event`, in this order. The line is always JSON at level `info`: `PLUMBLINE_LOG_LEVEL` and `PLUMBLINE_LOG_FORMAT=text` do not change it. (Design decision, ADR-039.)

**HTTP sink.** The settings are `events.http.url` (`PLUMBLINE_EVENTS_HTTP_URL`, `https://` only), `events.http.hmacSecretFile` (`PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE`), `events.http.batchMaxEvents` (100, initial) and `events.http.timeout` (10 s, initial).

```http
POST /plumbline-events HTTP/1.1
Content-Type: application/json
Plumbline-Delivery: 2b0f6f38-6a0e-4b41-9f39-0c7c3e1b7a55
Plumbline-Timestamp: 1764325304
Plumbline-Signature: sha256=<hex of HMAC-SHA256(key, timestamp + "." + body)>

{"events":[{"id":"981","type":"job.finished","schemaVersion":1,"...":"..."}]}
```

A `2xx` answer accepts the batch. For `429`, `500`, `502`, `503` and `504`, and for network errors, the sink uses the retry rule of the prototype (`prototype:internal/httpx/httpx.go:L14-L63`). The rule makes 3 attempts. The wait starts at 500 ms and doubles. For a `429`, a `Retry-After` value of up to 60 s replaces the wait. A longer value ends the retries immediately. After that, and for other answers, the publisher waits up to 5 minutes (initial) and tries the batch again. A receiver must check the signature and the timestamp.

HTTP sink details (design decision, ADR-039):

- One `POST` has at most `events.http.batchMaxEvents` events. Its `Plumbline-Delivery` UUID stays the same for the retries of that `POST`; a new UUID comes after the backoff of the publisher. Each attempt computes `Plumbline-Timestamp` and `Plumbline-Signature` again.
- The sink follows no redirect. A `3xx` answer is an error with the code `3xx`.
- `events.http.timeout` applies to each attempt.
- The HTTP client of the sink uses the client HTTPS options of the role ([Section 11.8](11-security.md)): the system roots and the configured CAs, and the client certificate and key for mTLS.
- An `http://` URL is accepted only with `PLUMBLINE_DEV_MODE` ([Section 9.3](09-configuration.md)).

### Kafka sink

The Kafka sink uses `franz-go` (ADR-002). EE uses `node-rdkafka` with `librdkafka` settings (EV:L22-L26). Plumbline accepts the same settings as YAML maps, but only the keys of the next tables (EE-194, status `partial`). Another key stops the start with an error that names the key.

| YAML key | Environment variable | EE variable | Rule |
| --- | --- | --- | --- |
| `events.kafka.producerGlobalConfig` | — | `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG`, `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH` | Map of global keys. The YAML file replaces the path variable. |
| `events.kafka.topic` | `PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME` | `MEND_RNV_KAFKA_TOPIC_NAME` | Default `plumbline-events`. EE has `mend-renovate-ee` (EV:L28). |
| `events.kafka.topicConfig` | — | `MEND_RNV_KAFKA_TOPIC_CONFIG` | Map of topic keys |
| `events.kafka.partitionKeyCandidates` | `PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES` | `MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES` | Comma-separated keys for the raw stream. The publisher removes spaces around a key. Without a value, the key is `null` (EV:L54-L58). |

Each value of the two maps, except the `ssl.*.location` keys, accepts `file://<ABSOLUTE_PATH>` and `base64://<DATA>` (EE-197, EV:L45-L49). Secret values, for example `sasl.password` and `ssl.key.password`, must use `file://`, because the ConfigMap is not secret ([Section 9.2](09-configuration.md)). The maps are typed maps of strings in the YAML file. Plumbline does not accept a whole map as one string with a JSON object, as EE does: the closed schema lets `plumbline config check` check each key. A `file://` value of one key covers the secrets. This rule and the location rule below reduce the parity of EE-197 ([Appendix A](appendix-a-ee-parity.md)). (Design decision, ADR-039.)

FR-EVT-006 says that each sink setting accepts `file://` and `base64://`. EE-197 and this section limit the forms to the two Kafka maps; the other sink settings use their own file keys (for example `events.http.hmacSecretFile`). The text of FR-EVT-006 stays, and the owner accepts this scope in the record of M5 (Section 13.4.7). (Design decision, ADR-039.)

| Global key | Alias | Accepted values | `franz-go` effect |
| --- | --- | --- | --- |
| `metadata.broker.list` | `bootstrap.servers` | Comma-separated `host` or `host:port` (port 9092 by default, as `librdkafka`) | Seed brokers. (Design decision, ADR-039.) |
| `client.id` | — | String | Client ID |
| `security.protocol` | — | `plaintext`, `ssl`, `sasl_plaintext`, `sasl_ssl` | TLS dialer and SASL |
| `sasl.mechanisms` | `sasl.mechanism` | `PLAIN`, `SCRAM-SHA-256`, `SCRAM-SHA-512` | `pkg/sasl/plain` or `pkg/sasl/scram` |
| `sasl.username`, `sasl.password` | — | String | SASL credentials |
| `ssl.ca.location`, `ssl.certificate.location`, `ssl.key.location`, `ssl.key.password` | — | Path, password | TLS configuration |
| `compression.codec` | `compression.type` | `none`, `gzip`, `snappy`, `lz4`, `zstd` | Batch compression |
| `enable.idempotence` | — | `true`, `false` | Idempotent writes |
| `queue.buffering.max.ms` | `linger.ms` | 0 to 900000 | Producer linger |

| Topic key | Alias | Accepted values | `franz-go` effect |
| --- | --- | --- | --- |
| `request.required.acks` | `acks` | `-1`, `0`, `1`. `librdkafka` allows -1 to 1000; Plumbline accepts only these three. (Design decision.) | Required acks |
| `message.timeout.ms` | `delivery.timeout.ms` | 0 to 2147483647 | Record delivery timeout |
| `compression.codec` | `compression.type` | As the global key, and `inherit` | Batch compression |

The keys, aliases and ranges come from the `librdkafka` configuration list that EV:L37 links (commit `6d8ce88`, CONFIGURATION.md L7-L178, accessed 2026-11-28). In that list, `linger.ms` is the alias of `queue.buffering.max.ms`, and the topic key `compression.codec` has the extra value `inherit`. The minimal EE example uses `metadata.broker.list` (EV:L41-L43). Thus Plumbline must accept that key. The `franz-go` packages `pkg/sasl/plain` and `pkg/sasl/scram` exist (`gh api repos/twmb/franz-go/contents/pkg/sasl`, accessed 2026-11-28). The map from each key to a `franz-go` option must pass a test (UT-15, IT-21). Plumbline v1 does not accept `GSSAPI` and `OAUTHBEARER`. One table of keys in the configuration package serves the check of CHK-15 ([Section 9.8](09-configuration.md)) and the option map of the sink, so the two cannot differ.

Kafka option rules (design decision, ADR-039):

- Defaults: an absent key takes the `librdkafka` default, set explicitly on the `franz-go` client, for the parity with EE. `client.id` takes the default `plumbline`. `enable.idempotence: true` with acks other than `-1` stops the start with an error that names both keys. `message.timeout.ms: 0` means no record timeout, but each publish call keeps a context deadline, so the publisher backs off. The records of a call end with the deadline of the call also with `enable.idempotence: true`. A record whose request went out can arrive later, a duplicate that U-25 allows.
- Location keys: `ssl.ca.location`, `ssl.certificate.location` and `ssl.key.location` take a plain absolute path only. A `file://` or `base64://` value on a location key stops the start with an error that names the key, because `file://` means the content of a file in each other value. CHK-03 checks that the path is readable in the role `api`. The role reads the files at the start; a new certificate needs a restart (ADR-016). `ssl.certificate.location` and `ssl.key.location` are set together, and `ssl.key.password` needs `ssl.key.location`. Otherwise the start stops with an error that names the keys, and CHK-15 refuses the same cases.
- Key password: `ssl.key.password` decrypts a legacy encrypted PEM key (`DEK-Info`) and an encrypted PKCS#8 key (`-----BEGIN ENCRYPTED PRIVATE KEY-----`, PBES2 with PBKDF2 and AES-CBC, the default of OpenSSL 3). A wrong password, or an encrypted key without `ssl.key.password`, stops the start with an error that names `ssl.key.location`. The error never shows the value.
- Trust: without `ssl.ca.location`, the TLS client trusts the system roots and the CAs of the client HTTPS options ([Section 11.8](11-security.md)), as each other outbound TLS client of the role. `ssl.ca.location` adds its CAs to that pool.

Each record has these headers:

| Header | Value |
| --- | --- |
| `plumbline-stream` | `raw` or `typed` |
| `plumbline-event-type` | The type, for typed events |
| `plumbline-job-id` | The job ID, if any |
| `plumbline-org`, `plumbline-repository` | Organization and repository full name |

Plumbline does not create topics, as EE (EV:L30-L31). A topic that does not exist, or a broker fault, does not stop a job, the dispatcher or the API. This fixes EE-195. The publisher retries with a backoff up to 5 minutes (initial). The backlog metrics grow, and the alert `PlumblineEventsBacklog` of [Section 10.5](10-operations.md) fires.

### Interface

```go
// Sink sends events to one destination. A call returns nil only after
// the destination accepted every item of the batch.
type Sink interface {
	Name() string // "log", "http" or "kafka"
	PublishTyped(ctx context.Context, events []TypedEvent) error
	PublishRaw(ctx context.Context, lines []RawLine) error // ErrStreamOff if the sink takes no raw lines
	Close(ctx context.Context) error
}

type TypedEvent struct {
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	SchemaVersion int             `json:"schemaVersion"`
	Time          time.Time       `json:"time"`
	Org           string          `json:"org,omitempty"`
	Repository    string          `json:"repository,omitempty"`
	JobID         string          `json:"jobId,omitempty"`
	Data          json.RawMessage `json:"data"`
	Key           string          `json:"-"`
}

type RawLine struct {
	JobID      string
	Org        string
	Repository string
	Line       []byte // one CLI JSON log line with the added field "org"
}
```

### Metrics of the events

[Section 10.4](10-operations.md) owns the metric catalogue. The events use these metrics of that catalogue: `plumbline_events_backlog{stream,sink}`, `plumbline_events_oldest_undelivered_seconds{stream,sink}`, `plumbline_events_published_total{stream,sink}`, `plumbline_events_dropped_total{stream,sink}` and `plumbline_events_sink_errors_total{sink,code}`. The alert `PlumblineEventsBacklog` reads `plumbline_events_oldest_undelivered_seconds` ([Section 10.5](10-operations.md)).

Sources: EV:L1-L85; https://raw.githubusercontent.com/confluentinc/librdkafka/6d8ce88c6a2d02881e6c93f405c4518dcec9570a/CONFIGURATION.md (accessed 2026-11-28); https://github.com/twmb/franz-go/tree/master/pkg/sasl (accessed 2026-11-28); prototype:internal/httpx/httpx.go:L14-L63; r1 EE-194 to EE-197, U-19, U-25; ADR-002, ADR-005, ADR-015, ADR-016, ADR-023, ADR-033, ADR-037, ADR-039; P2 §7.8; P1 §7.5; P3 §7.5; Q17; requirements FR-EVT-001 to FR-EVT-009.

## 7.10 Health endpoints

All roles serve `/livez` and `/readyz`. `plumbline-api` and `plumbline-webhook`, the two public listeners, also serve `/health` on port 8080 for the EE probe path (EE-111, ADR-033). The prototype gives the rule for the two probes (OD-1).

| Path | Check | `200` body | `503` body |
| --- | --- | --- | --- |
| `/livez` | The process serves HTTP. No database access. | `ok` | — |
| `/readyz` | Start-up is complete, a database ping answers within 2 s, and the schema version is current ([Section 3.7](03-data-model.md)) | `ready` | `not ready`, `database unavailable` or `schema behind` |
| `/health` (`plumbline-api` and `plumbline-webhook`) | Same as `/readyz` (U-44) | `ready` | Same as `/readyz` |

All bodies are `text/plain`. The probes need no authentication. `plumbline-api` is also not ready if the certificate of port 8444 did not load.

`depot-http` has no database. Its `/readyz` on ports 8443 and 9090 uses one check: the store is writable, the index is loaded, the certificate is loaded, and the process does not stop. The `503` bodies are `not ready` and `store unavailable` ([Section 6.6](06-depot.md), ADR-036). A full disk does not make the store directory not writable: `depot-http` serves without a store and counts `bypass` ([Section 6.9](06-depot.md)). (Design decision.)

Liveness never touches the database. A failover of CNPG then does not restart all Pods. Readiness removes a Pod from the Service while its database is not reachable. Thus a webhook delivery fails at the Gateway, and the redelivery check of App Sync asks GitHub to deliver it again ([Section 4.2.6](04-discovery-scheduling.md)). GitHub does not send a failed delivery again by itself: "GitHub does not automatically redeliver failed webhook deliveries" (https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries, accessed 2026-11-28). The prototype documents both reasons (`prototype:docs/components/http-api.md:L349-L370`).

The readiness of `plumbline-controller` does not depend on the leader lease. A replica without the lease is ready. [Section 10.1](10-operations.md) gives the probe periods of the chart.

Sources: prototype:internal/httpserver/httpserver.go:L68-L86; prototype:docs/components/http-api.md:L131-L150, L349-L370; renovate-ce-ee/docs/overview.md:L116 (r1 EE-111); r1 EE-111, U-44; ADR-033; ADR-036; OD-1; requirements FR-API-023.

## 7.11 OpenAPI conformance tests

The conformance test proves the wire compatibility of OD-3. M0 builds the harness. At the M3 exit, test CT-04 must pass for the 30 operations that exist at M3. These are all operations except the 5 package operations of M5 (rows 5, 6, 23, 24 and 25 of Section 7.3.1). At the M5 exit, CT-04 must pass for all 35 operations in both modes (ADR-031; [Section 13.4](13-testing-milestones.md)). [Section 13.2](13-testing-milestones.md) gives the test IDs, and [Section 13.1](13-testing-milestones.md) gives the test levels.

### Method

1. Plumbline has hand-written Go types and a hand-written router. No generator makes them from OA (ADR-002, ADR-037). The conformance tests and the OpenAPI 3.1 validator of the repository are the proof of the wire shapes. The tests read only the copies in `third_party/mend/` of the repository (Section 7.3.1, ADR-028). A test fails if the SHA-256 of a copy differs from its value in the file `SOURCE`. The tests build the handler of `plumbline-api` with the builder of the role. Thus they use the real authentication chain, with a fake GitHub for the platform calls. (Design decision.)
2. A seeded PostgreSQL database holds one or more objects for each schema of OA. It has these objects:
   - organizations in every state, and repositories with every status
   - jobs in every state
   - logs that exist, and logs that expired
   - queues that are locked, assigned and declared
   - reports and pull requests
   - package usages and update targets, and one `external` task `package-fanout`

   SQL fixtures write most of the data set. The declared queues and assignments come from the reconcile of [Section 9.6](09-configuration.md), so the column `declared` and the YAML file agree. The test computes the organization aggregates with the query of Section 7.6. (Design decision.)
3. The test calls each of the 35 operations one time for each documented status code. (Design decision.)
   - For the three GraphQL operations, it checks the request errors of Section 7.7 in both modes: `400` in `strict` mode, `200` with `errors` and no `data` in `ee` mode for a parse or validation error with `application/json`, and `400` in both modes with `application/graphql-response+json`. A broken database pool gives `500` on the three endpoints. (Design decision, ADR-039.)
   - The package operations need three or four switches ("API switches", Section 7.1). The test checks that each of these switches alone turns the operation off with `api-disabled`. (Design decision, ADR-039.)
   - The test calls each operation with an RBAC scheme with S (with and without `Bearer `), B, R and G, and each System operation with S, A and G `system`.
   - It checks `403` with R on a System operation and with B when `rbac.enabled` is `false`.
   - It checks `503` in `strict` mode and `500` in `ee` mode, with `Retry-After`, with a fake GitHub that does not answer. No cache keeps that answer.
4. It checks the status code, the headers (`Link`, `x-next-cursor`, `Location`, `Content-Type`, `Plumbline-Version`) and the body against the OA schema with an OpenAPI 3.1 validator.
5. It runs the full set two times: one time in `ee` mode and one time in `strict` mode.
6. For each GraphQL endpoint, it compares the introspection result with the SDL file. The two schemas must be equal: the full type system with the descriptions and the deprecation reasons, without the built-in scalars, the built-in directives and the `__` types. One helper serves this step and CT-06. (Design decision, ADR-039.)
7. It checks that `EnqueuePackageJobsResponse` and `GraphqlResponse` have no extension field. It checks that all other extension fields are in the list of Section 7.2.
8. The same method checks the extension API against its contract file `api/plumbline-v1.yaml` (Section 7.4, test CT-05).

M0 selects the library for step 4. (Design decision.)

### Allowed differences

In `ee` mode, each response must match OA except the differences that this table marks "Both". In `strict` mode, each response must match OA except all differences of this table:

| Operation | Difference | Mode |
| --- | --- | --- |
| `getPullRequests` | `404` for an unknown repository; OA documents no `404` | `strict` |
| `getStatus` | `500` with `ErrorResponse` when the PostgreSQL read fails; OA documents no `500` for this operation. (Design decision.) | Both |
| `systemPackagesGraphql`, `orgPackagesGraphql`, `repoPackagesGraphql` | `400` for a parse or validation error with `application/json` | `strict` |
| `updateWorkerQueue`, `assignOrgQueue`, `clearOrgQueue`, `assignRepoQueue`, `clearRepoQueue` | `409` with `declared-in-config` | Both; only with a declared object |
| `assignOrgQueue`, `assignRepoQueue` | `409` with `exec-pool-queue` (TM-23) | Both; only for a queue of a pool that allows commands |
| `createWorkerQueue`, `deleteWorkerQueue` and the operations of the two rows above | The machine code in `reason` of a `409` (Section 7.2). The body still passes the `ErrorResponse` schema. | `strict` |
| `getTaskQueue`, `getJobQueue`, `downloadJobLogs` | Extension query parameters and headers | Both |
| `Status` | `license: {}` and the extension `build`. The test must show that `{}` passes the schema (ADR-011). | Both |
| Each operation with an RBAC scheme (rows 19 to 35 of Section 7.3.1); for a caller with a platform token, which needs the identity lookup, also each System operation (rows 2 to 18) | `503` with `rbac-unavailable` and `Retry-After`, when the platform does not answer the permission lookup or the identity lookup ([Section 8.4](08-auth-rbac-ui.md)). OA documents no `503`. In `ee` mode, the answer is `500`, which OA documents. | `strict`; only for a caller that needs the lookup |
| `getStatus` and the other System operations whose OA entry documents no `500` | In `ee` mode, the answer of the row above is `500` with `rbac-unavailable` and `Retry-After`. Where OA documents no `500`, this `500` is allowed. (Design decision, ADR-037.) | Both; only for a caller that needs the lookup |
| `getPullRequests` | OA `PullRequestStateExtended` (OA:L2023-L2031) is an `allOf` that no value meets. Plumbline accepts `merged`, `closed`, `open` and `all` for `state`. (Design decision, ADR-037.) | Both |
| Each operation except `getPrometheusMetrics` | `404` with `api-disabled` when the switch of the operation is off (Section 7.1). OA documents no `404` for 11 of these operations. (Design decision.) | Both |
| Each operation | `400` with `body-too-large` when the request body is above the limit of Section 7.1, also on an operation without a request body. OA documents no `400` for some of these operations. The limit protects the server. (Design decision.) | Both |

A failure of the conformance test stops the merge of the pull request in `coderpunch/plumbline`.

Sources: OA (all); GQL; RGQL; ADR-002, ADR-011, ADR-016, ADR-018, ADR-028, ADR-031, ADR-034, ADR-037, ADR-039; OD-3; TM-23; U-21; P2 §7.2; P3 §7.1; J §4.2; Section 13.2, Section 13.4 (M0, M3, M5); requirements FR-API-002.

## 7.12 Owned EE rows and U-items

### EE rows (76)

The status values are those of [Appendix A](appendix-a-ee-parity.md). OD-4 changes EE-223 to EE-227 to `pass-through`.

| EE row | Feature | Status | Rule | Milestone |
| --- | --- | --- | --- | --- |
| EE-082 | State filters | covered | Section 7.3.5 | M3 |
| EE-083 | Post-run repository information | covered | Section 7.4 | M3 |
| EE-084 | Status counts for each organization | covered | Sections 7.3.5, 7.6 | M3 |
| EE-100 | Log download | covered | Section 7.3.4 | M1 |
| EE-104 | API group switches | covered | Section 7.1 | M1 |
| EE-105 | Page size and pagination | covered | Section 7.2 | M1 |
| EE-106 | Error responses | covered | Section 7.2 | M1 |
| EE-107 | Timestamps | covered | Section 7.2 | M1 |
| EE-108 | `orgRepo` path parameter | covered | Section 7.2 | M1 |
| EE-109 | API compatibility policy | covered | Section 7.2 | M3 |
| EE-110 | Server version header | covered | Section 7.2 | M1 |
| EE-111 | Health endpoint | covered | Section 7.10 | M1 |
| EE-112 | Internal Worker API | substitute | Section 7.5 | M1 |
| EE-113 to EE-147 | The 35 OA operations | covered | Section 7.3.1, rows 1 to 35 | As each row |
| EE-148 | Report data collection | covered | Section 7.6 | M3 |
| EE-149 | LibYears model | covered | Section 7.6 | M3 |
| EE-150 | LibYears refresh | covered | Section 7.6 | M3 |
| EE-151 | Organization report (Enterprise fields) | covered | Section 7.3.5 | M3 |
| EE-152 | Repository statistics (Enterprise fields) | covered | Section 7.3.5 | M3 |
| EE-153 | Pull request report | covered | Section 7.6 | M3 |
| EE-154 | Repository dashboard model | covered | Section 7.6 | M3 |
| EE-155 | Rate-limit report | covered | Section 7.3.5 | M3 |
| EE-156 | Package index | covered | Section 7.7 | M5 |
| EE-157 | Scope of the endpoints | covered | Section 7.7 | M5 |
| EE-158 | `Query.searchPackages` | covered | Section 7.7 | M5 |
| EE-159 | `Query.searchUsages` | covered | Section 7.7 | M5 |
| EE-160 | `RepositoryQuery.searchUsages` | covered | Section 7.7 | M5 |
| EE-161 | Filter semantics | covered | Section 7.7 | M5 |
| EE-162 | Result types | covered | Section 7.7 | M5 |
| EE-163 | Pagination | covered | Section 7.7 | M5 |
| EE-164 | GraphQL transport | covered | Section 7.7 | M5 |
| EE-165 | Package job trigger | covered | Section 7.7 | M5 |
| EE-166 | Beta version policy | covered | Section 7.2 | M5 |
| EE-194 | Enable events | partial | Section 7.9 (only the mapped Kafka keys) | M5 |
| EE-195 | Topic | covered | Section 7.9 | M5 |
| EE-196 | Record content and key | covered | Section 7.9 | M5 |
| EE-197 | `file://` and `base64://` values | partial | Section 7.9 (plain paths for the `ssl.*.location` keys; no JSON string form of a map, ADR-039) | M5 |
| EE-223 | Merge Confidence Workflows | pass-through | Section 7.8 | M5 |
| EE-224 | Merge Confidence API contract (CLI side) | pass-through | Section 7.8 | M5 |
| EE-225 | `matchConfidence` and the confidence status check | pass-through | Section 7.8 | M5 |
| EE-226 | Merge Confidence badges | pass-through | Section 7.8 | — |
| EE-227 | Supported datasources | pass-through | Section 7.8 | M5 |

### U-items (14)

| U | Rule in Plumbline | Section |
| --- | --- | --- |
| U-10 | `isStale` is `true` if the last finished job is older than two intervals of the scheduler that selects the repository. | 7.4 |
| U-20 | Any replica returns the full status from PostgreSQL. | 7.3.8 |
| U-25 | Typed events with a schema version; at-least-once delivery; a backlog of 7 days at most. | 7.9 |
| U-28 | Organization and system LibYears are sums of repository values. | 7.6 |
| U-29 | `open`, `merged`, `closed`, `ignored` and `total` have the definitions of Section 7.6. The ingest and the webhooks update them. | 7.6 |
| U-30 | Each indexed job replaces the index rows of its repository. A removed repository loses its rows. | 7.7 |
| U-31 | Package jobs have reason `package-api-request`, priority 25 and the normal queue routing. | 7.7 |
| U-36 | Changed by OD-4: no `auto` value. An explicit Mend key in `depot-http` turns the feature on. The job gets the endpoint through `config.json`. | 7.8 |
| U-43 | The System switch gates `downloadJobLogs`. `latest` without the `repository` query parameter gets `400`. | 7.3.2 |
| U-44 | `/livez` is process liveness. `/readyz` checks the database and the schema. `/health` is `/readyz`. | 7.10 |
| U-46 | No path uses the parameter `Sha`. `limit` on `getRepositoryStats` has no effect. | 7.3.5 |
| U-49 | Aggregates change at each job end. A repair task runs on the cron `20 * * * *`. | 7.6 |
| U-50 | Merge Confidence is off without a Mend key. | 7.8 |
| U-51 | A rate-limit snapshot is stale if it is older than `PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER` (default `10m`). | 7.3.5 |

Sources: r1 §1.7, §1.10, §1.12 to §1.15, §1.18, §1.24, §3; Appendix A; OD-4; ADR-011, ADR-015; ADR-039.
