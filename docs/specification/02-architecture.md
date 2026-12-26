# 2. Architecture

This file describes the parts of Plumbline and how they work together. It gives the context, the components, the trust boundaries and the runtime flows. It also gives the interfaces, a summary of the decisions, the technology stack and the code sources. Other files give the detailed contracts, and this file points to them. [Appendix B](appendix-b-decisions.md) gives the full text of each decision record.

Plumbline is "an orchestrator for Renovate". It is not the official Renovate application, and it is not a Mend product (ADR-019).

## 2.1 Context and actors

### 2.1.1 Context diagram

```mermaid
flowchart LR
  OWNER(["Owner"])
  DEV(["Repository user"])
  CLIENT(["EE API client"])
  GH(("GitHub.com"))
  UP(("Package registries and tool hosts"))
  MEND(("Mend Merge Confidence API, optional"))
  KC["Keycloak"]
  EG["Envoy Gateway"]
  subgraph CL["k3s cluster h3xinfra"]
    PL["Plumbline control plane"]
    DEPOT["depot-kv and depot-http"]
    JOBS["plumbline-job Pods in Kata VMs"]
    PG[("plumbline-pg")]
    OBS["Prometheus, Loki, Grafana"]
  end
  DEV -->|"pull requests, issues, pushes"| GH
  GH -->|"webhook deliveries"| EG
  OWNER -->|"browser with OIDC"| EG
  KC -.->|"OIDC"| EG
  EG -->|"/webhook and /ui"| PL
  CLIENT -->|"EE REST and GraphQL, cluster or LAN"| PL
  PL -->|"App JWT, tokens, App Sync"| GH
  PL -->|"create and watch"| JOBS
  PL --> PG
  JOBS -->|"git, REST, GraphQL"| GH
  JOBS -->|"lookups on public TCP 443"| UP
  JOBS --> DEPOT
  DEPOT -->|"anonymous GET, mirror"| UP
  DEPOT -->|"pass-through with the owner key"| MEND
  OBS -.->|"scrape and collect"| PL
```

### 2.1.2 Actors

| Actor | What it does with Plumbline | Interfaces (Section 2.5) | Authentication |
| --- | --- | --- | --- |
| Owner | Writes the configuration in Git. Uses the Web UI. Starts and cancels jobs. | E-04, E-05; Git through Argo CD and Terraform | OIDC through Keycloak with the group `k8s-admins` (ADR-012, Q15 default) |
| Repository user | Changes pull requests, branches and the Dependency Dashboard issue on GitHub. GitHub then sends webhooks. | E-01, indirect | GitHub account |
| EE API client | Calls the 35 EE REST operations and the GraphQL Package API. | E-02, E-03 | EE schemes and Plumbline API keys (ADR-012) |
| GitHub.com | Sends webhooks. Serves the App API, the REST and GraphQL API, and git. | E-01, I-10, E-09 | HMAC for webhooks; App JWT and installation tokens |
| Job VM | Runs one Renovate CLI run for one repository. | I-01 to I-04, E-09 | Job token, job API token, Valkey job user |
| Package registries and tool hosts | Serve package metadata and files. | E-09 | Anonymous, or tenant host rules |
| Mend Merge Confidence API | Gives a confidence level for an update. Optional. | E-10 | The owner's Mend key, only in `depot-http` (ADR-024) |
| Prometheus and Loki | Scrape the metrics and collect stdout. | E-06 | Network policy |

### 2.1.3 Namespaces and deployers

| Namespace | Deployer | Contents | Pod Security |
| --- | --- | --- | --- |
| `plumbline-system` | Terraform layer `35-plumbline` | `plumbline-controller`, `plumbline-pg`, the App key and the controller Secrets | `restricted` |
| `plumbline` | Terraform makes the namespace in layer `32-gitops`. Argo CD deploys the content from `apps/plumbline`. | `plumbline-api`, `plumbline-webhook`, `depot-kv`, `depot-http`, the configuration ConfigMap, SealedSecrets, network policies, the HTTPRoute for `/webhook` | `restricted` |
| `plumbline-jobs` | Terraform layer `35-plumbline` | Job Pods and job Secrets, ResourceQuota, admission binding, job network policies | enforce `baseline`; warn and audit `restricted` |

[Section 12.1](12-h3xinfra-deployment.md) gives the full split between Terraform and Argo CD.

Sources: ADR-012, ADR-013, ADR-019, ADR-020, ADR-024; P1 §2.1, §2.3; P2 §2.2; design.md Part C.2; ctx.

## 2.2 Component catalogue

All Plumbline roles are one Go binary in one multi-arch image `ghcr.io/coderpunch/plumbline`. The environment variable `PLUMBLINE_ROLE` selects the role: `webhook`, `api`, `controller` or `depot-http`. The `api` role always serves the Web UI. Version 1 has no separate UI role ([Section 8.6](08-auth-rbac-ui.md), EE-178, ADR-034). The job image `ghcr.io/coderpunch/plumbline-job` is a separate image (ADR-007). Replica counts are initial values. In the tables of this file, the column Requirements gives the main FR and NFR IDs of [Section 1.3](01-requirements.md) and [Section 1.4](01-requirements.md). The list is not complete.

### 2.2.1 Summary

| Component | Kind and replicas | Role | Namespace | Placement | Deployer | Requirements |
| --- | --- | --- | --- | --- | --- | --- |
| `plumbline-webhook` | Deployment, 2 | `webhook` | `plumbline` | Spread over nodes; prefer a node without the label `h3xinfra.io/kata-ci=true` ([Section 12.4.3](12-h3xinfra-deployment.md)) | Argo CD | FR-HOOK-001, FR-HOOK-002, NFR-SEC-005 |
| `plumbline-api` | Deployment, 2 | `api` | `plumbline` | Spread over nodes; prefer a node without the label `h3xinfra.io/kata-ci=true` (Section 12.4.3) | Argo CD | FR-API-001, FR-API-020, FR-API-021, FR-UI-001 |
| `plumbline-controller` | Deployment, 2; one leader | `controller` | `plumbline-system` | arm64 nodes (`nodeSelector`), one replica on each node, never a Kata node ([Section 12.2.8](12-h3xinfra-deployment.md)) | Terraform | FR-OPS-001, FR-OPS-002, NFR-SEC-001, NFR-SEC-009 |
| `plumbline-job` | Bare Pod for each run; 0 to the cluster cap (initial 6) | job image | `plumbline-jobs` | Kata nodes through RuntimeClass `kata-ci` | The controller | FR-EXEC-001, FR-EXEC-003, NFR-ISO-001 |
| `depot-kv` | Deployment, 1 | Valkey image | `plumbline` | After the L1 memory measurement; prefer a node without the label `h3xinfra.io/kata-ci=true` | Argo CD | FR-DEPOT-001 to FR-DEPOT-003 |
| `depot-http` | StatefulSet, 2; one Longhorn PVC each | `depot-http` | `plumbline` | Any node with Longhorn; prefer a node without the label `h3xinfra.io/kata-ci=true` ([Section 6.2](06-depot.md), [Section 12.4](12-h3xinfra-deployment.md)) | Argo CD | FR-DEPOT-006 to FR-DEPOT-013, FR-SUB-008 |
| `depot-state` | Logical: table `repo_cache` and job API endpoints | part of `plumbline-api` | — | — | — | FR-DEPOT-004, FR-DEPOT-005 |
| `plumbline-pg` | CNPG `Cluster`, 2 instances | PostgreSQL 18.x | `plumbline-system` | As the other CNPG clusters | Terraform | FR-OPS-005, FR-OPS-007, NFR-DATA-001 |
| Platform adapter | Logical: Go interfaces | all roles | — | — | — | FR-PLAT-001 |

The namespace `plumbline` has 7 Pods (2 + 2 + 1 + 2). The GitOps limits are 2 replicas and 10 Pods for each namespace (`terraform/layers/32-gitops/README.md:L50-L51`).

### 2.2.2 `plumbline-webhook`

The only component on the internet route. It has these tasks:

- It accepts `POST /webhook` and refuses a body larger than 25 MiB. GitHub caps payloads at 25 MB.
- It checks the HMAC signature in `X-Hub-Signature-256` with a constant-time comparison.
- It inserts the raw delivery into `webhook_inbox`, with `X-GitHub-Delivery` as a unique key. The row holds the event header and the body as bytes (ADR-029). A repeated delivery does nothing.
- It answers `202` immediately. It does not parse the JSON body. It refuses a request only for a bad header, size or signature, for a body that does not arrive in 10 s, or when its body budget is in use.

It holds only the webhook secret. It has no Kubernetes rights. Its database role can only insert into `webhook_inbox` and read the column `delivery_id`, because `ON CONFLICT` needs that read (Section 2.3.5). [Section 4.5](04-discovery-scheduling.md) gives the intake rules.

### 2.2.3 `plumbline-api`

It has these tasks:

- The EE REST API (35 operations), the GraphQL Package API and the Plumbline extension API under `/plumbline/v1/` ([Section 7.3](07-api-reporting-events.md)).
- The Web UI under `/ui`, the OIDC and GitHub sign-in and the sessions ([Section 8.5](08-auth-rbac-ui.md)).
- RBAC from the caller's own platform token (ADR-012).
- The job API on the separate port 8444. Only `plumbline-jobs` can reach this port.
- Task workers: inbox mapping, ingest of job uploads, package job fan-out, the OSV `remediate` scan, and the `purge` task.
- The event publisher, under the lease row `events` (ADR-015).

It holds no App key, no Valkey admin password and no Kubernetes rights. It writes only validated scalar results of a job into `job_result`.

### 2.2.4 `plumbline-controller`

The holder of the GitHub App key. Each replica runs the schema migrations at its start, before it competes for the lease. The migration lock lives only for the migration (U-39, [Section 3.7](03-data-model.md)). The leader runs these tasks:

- The leader lease and the cron fire records ([Section 3.4](03-data-model.md)).
- App Sync and the start-up tasks.
- The schedulers HOT, COLD, CAPPED and ALL.
- The dispatcher with its gates and caps ([Section 4.9](04-discovery-scheduling.md)).
- Token mint and revoke, Valkey ACL users, the job Secret and the job Pod.
- The configuration check job of each pool ([Section 5.16](05-execution.md), ADR-025).
- Pod watch and adoption, stdout capture as opaque bytes, status finalization.
- Rate-limit snapshots and retention.

It never parses job uploads, report JSON or webhook payloads. About a job, it reads only two inputs: the Pod status from the Kubernetes API, which it trusts, and the scalar columns of `job_result`. The ingest can be late. If it is not done 60 s after the Pod end (initial), the controller uses only the Kubernetes data and the exit code (ADR-013).

The controller also reads Node objects. The cluster cap uses the count of ready Kata nodes (ADR-006). The node-loss flow uses the Node status (Section 2.4.6). This needs a read-only ClusterRole on `nodes`. (Design decision. design.md Part B lists only rights in `plumbline-jobs`.)

### 2.2.5 `plumbline-job`

One bare Pod (`restartPolicy: Never`, `runtimeClassName: kata-ci`) for each repository run. It runs one Renovate CLI process for one repository, then it stops. The wrapper `/usr/local/sbin/plumbline-job` does these steps:

1. It waits for the IPv6 address to leave the DAD state. Before its first connection, it adds the internal CA of the job Secret to the trust settings of its clients ([Section 5.3](05-execution.md), ADR-027).
2. It gets the repository cache from the job API.
3. It runs `renovate` with the fixed `config.json`.
4. It records the disk use.
5. It uploads the disk statistics, the debug log and the report, in this order ([Section 7.5](07-api-reporting-events.md)).
6. It uploads the repository cache only after exit code 0 or a `Repository finished` line.

The Pod has no ServiceAccount token (`automountServiceAccountToken: false`). [Section 5.1](05-execution.md) gives the lifecycle.

The same image also runs the configuration check of a pool, with the wrapper mode `validate` (ADR-025). This Pod has the name `plumbline-validate-<first 16 hex characters of the pool checksum>`. It has no repository, no token and no egress. It is not a row of the table `job`. [Section 5.16](05-execution.md) gives its rules, and the table `pool_check` holds its result ([Section 3.2](03-data-model.md)).

### 2.2.6 Depot components

| Component | Layer | Function | Details |
| --- | --- | --- | --- |
| `depot-kv` | L1 | Valkey as the Renovate package cache. One key prefix for each trust domain. One ACL user for each job. TLS. No persistence. | [Section 6.2](06-depot.md) |
| `depot-http` | L2 | Mirror cache `/m/<host>/<path>` with single flight for Containerbase tools and the OSV database. Also the Merge Confidence pass-through under `/mc/` (ADR-024). | [Section 6.6](06-depot.md), [Section 6.12](06-depot.md) |
| `depot-state` | L3 | The repository cache of each repository in PostgreSQL. Only the job API reads and writes it, with a token for one repository. | Section 6.2 |

`depot-http` holds no upstream credential, except the optional Mend key of the Merge Confidence pass-through. It fails closed: dispatch pauses when it is down (ADR-009).

### 2.2.7 `plumbline-pg`

The only durable control store (ADR-003). A CNPG `Cluster` with two instances on Longhorn. Each component has its own database role (Section 2.3.5). [Section 3.2](03-data-model.md) gives the schema.

### 2.2.8 Platform adapter and its split by role

The platform adapter is a set of Go interfaces from M1 (ADR-017). GitHub.com is the only implementation in M1 to M6. M7 adds GitHub Enterprise Server, GitLab and Bitbucket Data Center.

Each part of the adapter runs only in one role. The split keeps the trust boundaries of ADR-013. [Section 4.1](04-discovery-scheduling.md) gives the Go interfaces and their method signatures. This table gives the role of each part:

| Part | Role | Credential of the part |
| --- | --- | --- |
| `WebhookVerifier` | `plumbline-webhook` | Webhook secret. It reads the headers and the raw body. It does not parse the body. |
| `EventMapper` | `plumbline-api`, task `inbox-map` | None |
| `RBACLookup` | `plumbline-api` | The token of the caller (RBAC) |
| `Discoverer` | `plumbline-controller` | GitHub App key |
| `CredentialIssuer` | `plumbline-controller` | GitHub App key |
| `RateLimiter` | `plumbline-controller` | GitHub App key |
| `HookReconciler` | `plumbline-controller` | Admin token of the platform (M7) |

The binary contains all packages. The protection is the mount: only the controller Pod mounts the App key file (ADR-013).

Sources: ADR-003, ADR-006, ADR-007, ADR-009, ADR-013, ADR-017, ADR-024, ADR-025, ADR-027, ADR-029, ADR-034; design.md Part B; P1 §2.2; P2 §2.1, §2.3; r3 §5.9; `terraform/layers/32-gitops/README.md:L50-L51`.

## 2.3 Trust boundaries and the credential map

### 2.3.1 Trust zones

```mermaid
flowchart LR
  subgraph Z0["Z0 internet"]
    GHW["GitHub webhook sender"]
    BR["Browser"]
  end
  subgraph Z1["Z1 edge"]
    EG["Envoy Gateway with OIDC filter"]
  end
  subgraph Z2["Z2 namespace plumbline, runc"]
    WH["plumbline-webhook"]
    API["plumbline-api"]
    KV["depot-kv"]
    DH["depot-http"]
  end
  subgraph Z3["Z3 namespace plumbline-system"]
    CTRL["plumbline-controller with App key"]
    PG[("plumbline-pg")]
  end
  subgraph Z4["Z4 namespace plumbline-jobs, Kata VMs"]
    JOB["plumbline-job, untrusted code"]
  end
  GHW -->|"TB-1"| EG
  BR -->|"TB-2"| EG
  EG --> WH
  EG --> API
  JOB -->|"TB-3 job API"| API
  JOB -->|"TB-4"| KV
  JOB -->|"TB-4"| DH
  API -->|"TB-5 rows only"| PG
  WH --> PG
  CTRL --> PG
  CTRL -->|"TB-6"| JOB
```

| ID | Boundary | What crosses it | Controls | Requirements |
| --- | --- | --- | --- | --- |
| TB-1 | Internet to `plumbline-webhook` | Webhook payloads (untrusted) | Route for `/webhook` only; 25 MiB cap; HMAC check; delivery-ID dedup; a narrow database role (Section 2.3.5) | FR-HOOK-001 to FR-HOOK-003, FR-OPS-004 |
| TB-2 | Browser to `plumbline-api` through the Gateway | UI requests | Envoy OIDC filter with the `k8s-admins` gate; Plumbline checks the forwarded ID token; CSRF tokens (ADR-012) | FR-UI-003, FR-UI-005, FR-UI-015 |
| TB-3 | Job VM to `plumbline-api:8444` | Uploads: log, report, repository cache, statistics (untrusted) | Job API token for one job; size cap for each upload; TLS with the internal CA; network policy | FR-EXEC-006, FR-API-021, FR-API-022 |
| TB-4 | Job VM to `depot-kv` and `depot-http` | Cache keys, mirror requests, Merge Confidence requests | Valkey ACL user for one job and one key prefix; mirror allowlist; the Mend key stays in `depot-http`; network policy | FR-DEPOT-002, FR-DEPOT-003, NFR-ISO-005, NFR-SEC-006 |
| TB-5 | `plumbline-api` to `plumbline-controller` | Only PostgreSQL rows: validated `job_result` scalars, tasks, cancel requests | The controller never parses job uploads, report JSON or webhook payloads | NFR-SEC-001 |
| TB-6 | `plumbline-controller` to the job | The Pod spec and the job Secret | Admission policy `plumbline-job-pods`; Role in `plumbline-jobs` only; no App key in any Secret of a job | NFR-ISO-001, NFR-ISO-004, NFR-SEC-008 |
| TB-7 | Job VM to GitHub and the upstreams | Renovate traffic | Token for one repository with a life of 1 hour or less; egress only to public TCP 443 (ADR-010) | FR-EXEC-007, FR-EXEC-008, NFR-ISO-003 |
| TB-8 | Kata VM to its node | A VM escape | Kata hardening; the App key and the controller stay off the Kata nodes (r3 §5.9, §6) | NFR-SEC-009 |

[Section 11.2.2](11-security.md) adds the boundaries TB-9 to TB-12 for the threat model. TB-9 is the controller to GitHub, the Kubernetes API and `depot-kv`. TB-10 is `depot-http` to the upstreams and the Mend API. TB-11 is Git and Terraform to the cluster configuration. TB-12 is `plumbline-api` to the event sinks and S3.

### 2.3.2 Untrusted inputs and their parsers

| Input | Origin | Parsed by | Never parsed by |
| --- | --- | --- | --- |
| Webhook payload JSON | Internet | `plumbline-api`, task `inbox-map` | `plumbline-webhook` (headers and HMAC only), `plumbline-controller` |
| Report JSON, debug log, repository cache, disk statistics | Job VM | `plumbline-api`, task `ingest` | `plumbline-controller` |
| Container stdout | Job VM | `plumbline-api` reads the JSON lines for the UI and the EE raw event stream | `plumbline-controller` (it stores opaque chunks) |
| OSV data | Upstream through `depot-http` | `plumbline-api`, task `remediate-scan` | `plumbline-controller` |
| Merge Confidence answers | Mend | Nobody in Plumbline. `depot-http` passes the bytes to the job. | All roles |
| Termination message of a configuration check ([Section 5.16](05-execution.md)) | Job VM, through the Pod status | Nobody in Plumbline. The controller stores it as opaque text of at most 4096 bytes in `pool_check.message`. | All roles |
| Pod status | Kubernetes API (trusted) | `plumbline-controller` | — |
| `job_result` scalars | `plumbline-api` writes validated values | `plumbline-controller` reads columns | — |

Before it stores a stdout chunk, the controller replaces the exact bytes of the job's own credentials. It knows these values because it created them (ADR-023).

### 2.3.3 Credential map

| Credential | Holder | Store | Made by | Life | Enters a job VM | Rotation or revoke |
| --- | --- | --- | --- | --- | --- | --- |
| GitHub App private key | `plumbline-controller` | Secret in `plumbline-system`, Terraform, SOPS, write-only | Owner | Long | Never | Owner rotates it in GitHub and in Terraform |
| Job installation token, one repository | Job VM (`config.json`) | Job Secret `plumbline-job-<jobId>` only; not in PostgreSQL | Controller | 1 hour or less | Yes | `DELETE /installation/token` at the Pod end, at cancel, after `maxPending`, at node loss, and before each requeue |
| Controller installation tokens for its own calls | `plumbline-controller` | Memory | Controller | 1 hour or less; reused with a 5-minute margin | Never | Expiry |
| Webhook secret | `plumbline-webhook` | SealedSecret `plumbline-webhook-secret` in `plumbline`; at least 32 bytes | Owner | Long | Never | Owner |
| Server API secret | `plumbline-api` | SealedSecret `plumbline-api-secrets` in `plumbline`; at least 32 bytes | Owner | Long | Never | Owner |
| Session and encryption keys | `plumbline-api` | SealedSecret `plumbline-api-secrets` | Owner | Long | Never | Owner |
| OIDC client secret | `plumbline-api` in the sign-in mode `oidc`; Envoy Gateway in the mode `gateway` ([Section 8.5](08-auth-rbac-ui.md)) | For the mode `gateway` of h3xinfra: the Terraform Secret `plumbline-ui-oidc` in `plumbline` ([Section 12.2.4](12-h3xinfra-deployment.md)). Terraform owns the Keycloak client. | Owner | Long | Never | Owner |
| GitHub OAuth client secret (optional, mode `github` and the account link) | `plumbline-api` | SealedSecret | Owner | Long | Never | Owner |
| GitHub tokens of UI users | `plumbline-api` | `ui_session`, AES-256-GCM with the encryption key | GitHub, at the sign-in or the account link | Session life, 12 h at most (U-35) | Never | Sign-out; task `session-expire` |
| Plumbline API keys `plb_<id>_<secret>` | API clients; hash in `plumbline-pg` | PostgreSQL (hash only) | `plumbline-api` | Expiry of each key; each key has an expiry | Never | Revoke through the extension API |
| Job API token, 256 random bits | Job VM (Secret file `job-token`) | Hash in the table `job_token` ([Section 3.2](03-data-model.md)), one row for each attempt | Controller | Job end plus the grace period (initial 60 s, `limits.jobTokenGrace`) | Yes | Expiry; revoke at a retry |
| Valkey admin password | `plumbline-controller`. `depot-kv` gets only its SHA-256 hash. | Terraform Secrets `plumbline-depot-kv-admin` in `plumbline-system` and `plumbline-depot-kv-acl` (hash only) in `plumbline` | Owner, in SOPS; Terraform writes the Secrets | Long | Never | Owner ([Section 11.3.3](11-security.md)) |
| Valkey password of the job user `plb-job-<jobId>` | Job VM (`RENOVATE_REDIS_URL` in the `env` key of the job Secret) | Job Secret; Valkey gets only its SHA-256 hash | Controller (`ACL SETUSER`) | Until the job ends | Yes | `ACL DELUSER` |
| `depot-http` admin token | `plumbline-api`, `depot-http` | SealedSecret `plumbline-depot-http-admin` in `plumbline` | Owner | Long | Never | Owner |
| Mend Merge Confidence key (optional) | `depot-http` only | SealedSecret `plumbline-mc-key` in `plumbline`, a file at `PLUMBLINE_MC_KEY_FILE` ([Section 11.12](11-security.md)) | Owner | Long (Mend) | Never | Owner, in the Mend portal; restart of `depot-http` |
| Merge Confidence placeholder token | Job VM (`hostRules`) | Fixed value, not a secret | — | — | Yes | — |
| Tenant host-rule credentials, for example the GHCR read-only token | Job VM (`config.json` `hostRules`) | Terraform Secret in `plumbline-system` | Owner | Owner rotates it | Yes (residual risk, Q8 default) | Owner |
| `privateKey` for `encrypted` values (optional) | Job VM | Secret | Owner | Long | Yes, only if the owner uses it (EE-237) | Owner |
| Database role passwords | Each component | Secrets that Terraform writes into each namespace | Terraform | Long | Never | Terraform |
| S3 log store and event sink credentials (optional) | `plumbline-api` | SealedSecret | Owner | Long | Never | Owner |
| Internal CA certificate (public) | All clients. A job VM gets it at run time as the key `ca.crt` of its job Secret. The job image holds no CA of a deployment (ADR-027). | cert-manager CA issuer in layer 35 (Q14 default). The controller copies the PEM text of its CA file (`server.internalCaFile`) into each job Secret. | Terraform | Life of the CA | Yes, public data | Terraform. During a change, the CA file holds the old and the new certificate. No image build ([Section 11.8](11-security.md)). |
| Job token for one project on GitLab and Bitbucket Data Center (M7) | Job VM (`config.json`) | Job Secret only; not in PostgreSQL | Controller, with the token of the bot user. This is the default `project-token` of `platform.jobCredential` (ADR-032, [Section 5.5](05-execution.md)). | One day at most | Yes | The controller revokes it at the job end. |
| Token of the bot user on GitLab and Bitbucket Data Center (M7) | `plumbline-controller` | Secret in `plumbline-system` | Owner | Long | Only with the explicit setting `platform.jobCredential: bot-token`, as in EE (residual risk, [Section 11.7](11-security.md)) | Owner |
| TLS server keys of `depot-kv`, `depot-http` and the job API | Those listeners | cert-manager `Certificate` objects | cert-manager | Certificate life | Never | cert-manager |
| ServiceAccount token | `plumbline-controller` only | Projected token | Kubernetes | Short | Never | Kubernetes |

A crash between the token mint and the Secret create leaves a token that nobody can revoke. It expires within one hour. The design accepts this risk (ADR-008). [Section 11.3](11-security.md) gives the full inventory.

### 2.3.4 Kubernetes rights

| ServiceAccount | Namespace | Rights |
| --- | --- | --- |
| `plumbline-controller` | `plumbline-system` | Role in `plumbline-jobs`: `pods` (create, get, list, watch, delete); `secrets` (create, get, list, watch, delete, patch); `pods/log` (get). The `patch` adds the ownerReference of step 7 of [Section 5.1.5](05-execution.md). ClusterRole: `nodes` (get, list, watch). [Section 5.8.3](05-execution.md) owns the Role. |
| `plumbline-api` | `plumbline` | None; `automountServiceAccountToken: false` |
| `plumbline-webhook` | `plumbline` | None; `automountServiceAccountToken: false` |
| `depot-kv`, `depot-http` | `plumbline` | None |
| Job Pods | `plumbline-jobs` | None; `automountServiceAccountToken: false` |

### 2.3.5 Database roles

| Role | Used by | Rights (summary) |
| --- | --- | --- |
| `plumbline_webhook` | `plumbline-webhook` | `INSERT` on `webhook_inbox` and the column-level `SELECT (delivery_id)`. `INSERT ... ON CONFLICT (delivery_id) DO NOTHING` needs `SELECT` on the columns of the conflict target (PostgreSQL INSERT documentation). It also reads `schema_migrations` for the readiness check. No other read ([Section 3.2.12](03-data-model.md)). |
| `plumbline_api` | `plumbline-api` | It reads most tables. It writes the job queue (enqueue and cancel requests), tasks, `job_result`, reports and `repo_cache`. It writes `job_history` rows only for `pending` entries that a cancel or a purge removes (U-17). It also writes sessions, API keys, the event outbox and uploaded logs. Its inbox worker deletes `webhook_inbox` rows older than 7 days ([Section 3.6.2](03-data-model.md)). Its tasks `log-expire` and `session-expire` delete expired logs and sessions. No DDL. |
| `plumbline_controller` | `plumbline-controller` | It writes queue states, history, the lease and fire records. It also writes organizations, repositories, rate-limit snapshots, log chunks and the results of the configuration checks. It inserts `job_cancel` rows for the system stops of ADR-026. It deletes rows for retention, except the rows of `webhook_inbox`, `ui_session` and the log store. On `webhook_inbox`, it has only the column-level `SELECT (delivery_id)`, for the redelivery check of [Section 4.2.6](04-discovery-scheduling.md). It never reads a payload. It cannot read `ui_session` or `api_key`. No DDL. |
| `plumbline_migrate` | `plumbline-controller` at start | DDL |

[Section 3.2](03-data-model.md) gives the writer role of each table. [Section 11.4](11-security.md) gives the full grants.

Sources: ADR-008, ADR-009, ADR-010, ADR-012, ADR-013, ADR-020, ADR-023, ADR-024, ADR-025, ADR-026, ADR-027, ADR-032; design.md Part B, Part C.1; P1 §1.2 K5, §5.5, §9.2; P2 §2.3, §9.2, §9.3; r3 §5.6, §5.9, §6; J §3.2.

## 2.4 Runtime flows

The diagrams use these short names:

- `C`: the controller leader.
- `A`: `plumbline-api`.
- `W`: `plumbline-webhook`.
- `DB`: `plumbline-pg`.
- `K`: the Kubernetes API.
- `J`: the job Pod.

### 2.4.1 Common path: dispatch, run and finish

All job reasons share this path after the enqueue.

```mermaid
sequenceDiagram
  autonumber
  participant C as plumbline-controller leader
  participant DB as plumbline-pg
  participant GH as GitHub API
  participant KV as depot-kv
  participant K as Kubernetes API
  participant J as plumbline-job Kata VM
  participant A as plumbline-api
  C->>DB: claim one job with SKIP LOCKED and the epoch check
  C->>GH: POST access_tokens for one repository
  C->>KV: ACL SETUSER plb-job-id
  C->>K: create Secret, then Pod plumbline-job-id
  K->>J: start the Pod in a Kata VM
  C->>K: follow pods/log, store stdout chunks
  J->>A: GET /job/v1/repo-cache
  J->>J: run renovate
  J->>A: PUT stats, log, report, repo-cache
  A->>DB: ingest, write job_result
  K-->>C: Pod ended, from the watch
  C->>GH: DELETE /installation/token
  C->>KV: ACL DELUSER plb-job-id
  C->>K: delete Pod, the Secret follows
  C->>DB: finalize history, status and outbox
```

| Step | Rule |
| --- | --- |
| 1 | The dispatcher claims only a job that passes all gates. The gates are time, repository, caps, start rate, rate-limit hold, `depot-http` ready, image version and the configuration check of the pool. [Section 4.9](04-discovery-scheduling.md) gives the full list and the order. |
| 2 | The request body has `repositories: ["<repo>"]` and the permission list of ADR-008. If the mint fails, the outcome is `access-token-error` with one retry. |
| 3 | The ACL user is read-only for a repository that a rule marks untrusted and for a pool that allows commands (ADR-009). [Section 6.9](06-depot.md) gives the behavior when `depot-kv` is down. |
| 4 | The Secret has an ownerReference to the Pod. Both have the name `plumbline-job-<jobId>`. If the quota refuses the create, or the Kubernetes API does not answer, the controller releases the claim. The row goes back to `pending` without a history row ([Section 3.3](03-data-model.md), ADR-026). An admission denial gives `infra-failure`. |
| 5 | If the Pod does not start within `maxPending` (initial 300 s), the controller revokes the token, deletes the Pod and requeues the job. |
| 6 | The controller stores stdout as opaque zstd chunks within approximately 1 s (ADR-023). The newest chunk sets `last_alive` (U-14). |
| 7 | `404` means that the repository has no cache. |
| 8 | The CLI reads its token one time. The run must end within `activeDeadlineSeconds`, at most 3000 s (ADR-008). |
| 9 | The wrapper uploads the repository cache only after exit code 0 or a `Repository finished` line. An empty or failed upload never replaces a stored copy. |
| 10 | `plumbline-api` validates the report and writes only scalar values into `job_result` (I-08). |
| 11 | If the reason is `Error` with exit code 137, the controller reads the final Pod status again after a short delay (ADR-022). |
| 12, 13 | Revoke always comes before a requeue. Before a requeue, the controller also deletes the Pod and the Secret and waits until both are gone ([Section 5.10](05-execution.md), ADR-026). |
| 14 | The status map of ADR-022 gives the outcome. If the ingest is not done 60 s after the Pod end (initial), the controller uses only the Kubernetes data and the exit code. |
| 15 | The garbage collector of Kubernetes deletes the Secret through its ownerReference. |

### 2.4.2 Scheduled run

```mermaid
sequenceDiagram
  participant C as plumbline-controller leader
  participant DB as plumbline-pg
  C->>DB: INSERT scheduler_fire name and fire_at, ON CONFLICT DO NOTHING
  alt insert succeeded
    C->>DB: INSERT task schedule-fire in the same transaction
    C->>DB: the task selects repositories by status, random order
    C->>DB: enqueue upsert, not_before is fire time plus a random spread
    C->>DB: NOTIFY plumbline_jobs
  else row exists
    C->>C: skip, another leader did this fire
  end
  Note over C,DB: dispatch continues as in Section 2.4.1
```

- Each leader write includes the epoch check in the same transaction (ADR-005).
- The scheduler gives each entry `not_before = fire time + random(0, spread)`. The initial spread is 10 minutes (ADR-004).
- The reasons are `schedule-hot`, `schedule-cold`, `schedule-capped` and `schedule-all`, with priority 10 (ADR-021).
- For coderpunch, COLD runs each hour (`5 * * * *`), because Renovate spec Section 10.4 R7 asks for one run each hour.
- [Section 4.4](04-discovery-scheduling.md) gives the statuses that each scheduler selects.

### 2.4.3 Webhook run

```mermaid
sequenceDiagram
  participant G as GitHub.com
  participant E as Envoy Gateway
  participant W as plumbline-webhook
  participant DB as plumbline-pg
  participant A as plumbline-api task worker
  participant C as plumbline-controller leader
  G->>E: POST /webhook
  E->>W: forward, route for /webhook only
  W->>W: check size and HMAC
  W->>DB: INSERT webhook_inbox, delivery ID is unique
  W-->>G: 202
  DB-->>A: NOTIFY plumbline_inbox
  A->>DB: claim the inbox row with an advisory lock, count the attempt
  A->>A: map the event to a reason, bot loop guard
  A->>DB: enqueue upsert, not_before is now plus 10 s
  DB-->>C: NOTIFY plumbline_jobs
  Note over C: dispatch as in Section 2.4.1
```

| Condition at the intake | Answer | Effect |
| --- | --- | --- |
| Body larger than 25 MiB | `413` | No row |
| Body budget in use ([Section 4.5.1](04-discovery-scheduling.md)) | `503` with `Retry-After` | No row. The controller redelivers it later (Section 2.4.8). |
| Signature absent or wrong | `401` | No row; metric |
| Header `X-GitHub-Event` or `X-GitHub-Delivery` absent | `400` | No row |
| Body that does not arrive in 10 s after the header | `400` | No row; the server closes the connection |
| Delivery ID seen before | `202` | No new row |
| Database down | `503` | GitHub shows a failed delivery. The controller redelivers it later (Section 2.4.8). |
| Valid delivery | `202` | One inbox row |

- `plumbline-webhook` stores the body as bytes and does not parse it. The inbox worker of `plumbline-api` parses the body and reads `action`. A body that is not a JSON object gets the result `ignored` with the error `invalid-json` (ADR-029).
- The 10 s delay (initial) merges a burst of events into one run (ADR-004).
- If the repository has an active job, the enqueue makes one follow-up entry. More events change only that entry.
- An event of a repository that is not in the database, or not enabled, makes no job (U-42).
- [Section 4.5](04-discovery-scheduling.md) gives the event map. [Section 4.6](04-discovery-scheduling.md) gives the reasons and priorities.

### 2.4.4 API run

```mermaid
sequenceDiagram
  participant X as EE API client
  participant A as plumbline-api
  participant DB as plumbline-pg
  participant C as plumbline-controller leader
  X->>A: POST /system/v1/jobs/add
  A->>A: check the credential and the API switches
  A->>DB: look up the repository in the repo table
  alt repository not in the installation
    A-->>X: 404, installation does not include the given repository
  else repository known
    A->>DB: enqueue upsert, reason api-request, priority 130
    A-->>X: 201 inserted, or 200 updated or unchanged
    DB-->>C: NOTIFY plumbline_jobs
  end
```

- The answers and the `404` text come from OA (OA:L142-L227). `change` is `inserted`, `updated` or `unchanged` (EE-045).
- `checkedBranches` of the request merges into the entry (EE-047).
- An API entry gets `not_before = now()`. Only webhook entries and scheduled entries have a delay (ADR-004).
- The UI action "Run job" uses the same path with the reason `web-ui` (EE-186).
- [Section 7.3](07-api-reporting-events.md) gives the rule of each EE operation.

### 2.4.5 Cancel

Cancel is a Plumbline extension. EE has no cancel operation.

```mermaid
sequenceDiagram
  participant U as Owner, UI or extension API
  participant A as plumbline-api
  participant DB as plumbline-pg
  participant C as plumbline-controller leader
  participant GH as GitHub API
  participant K as Kubernetes API
  participant J as plumbline-job
  U->>A: cancel the job
  alt job waits in the queue
    A->>DB: delete the entry, write a history row with outcome cancelled (EE purged)
    A-->>U: done
  else job is active
    A->>DB: write the cancel request, NOTIFY plumbline_jobs
    A-->>U: accepted
    C->>GH: DELETE /installation/token
    C->>K: delete the Pod with its grace period
    K->>J: SIGTERM
    J->>A: PUT partial log, then exit 143
    C->>DB: finalize with outcome cancelled
  end
```

- The controller revokes the GitHub token first. The job then cannot push. The job API token stays valid until the job ends plus the grace period, so the partial log can arrive (U-15).
- The controller also deletes the Valkey job user.
- The system uses the same path. App Sync writes a cancel request with the reason `suspend` or `removed` for each active job of a suspended or removed organization or repository (ADR-026).
- The EE API shows the outcome `cancelled` as `purged`, with the extension field `plumblineOutcome: cancelled` (ADR-022).
- [Section 5.10](05-execution.md) gives the full rules. [Section 7.4](07-api-reporting-events.md) gives the extension API.

### 2.4.6 Node loss and node drain

```mermaid
sequenceDiagram
  participant N as Kata node
  participant K as Kubernetes API
  participant C as plumbline-controller leader
  participant GH as GitHub API
  participant DB as plumbline-pg
  N--xK: node stops, for example power loss or link loss
  K-->>C: Node NotReady, from the Node watch
  C->>C: lower the cluster cap to ready Kata nodes x per-node cap
  K-->>C: job Pod lost or failed
  C->>GH: DELETE /installation/token
  C->>DB: outcome infra-failure, EE worker-failure
  alt first infrastructure failure
    C->>DB: requeue with the old priority
  else second failure in a row
    C->>DB: no retry, raise an alert
  end
```

- The controller treats a job as lost after the node-loss delay of [Section 5.10](05-execution.md). It revokes the job token and the job API token before the requeue. A VM that still runs behind a network partition then cannot write to GitHub. (Design decision.)
- A node drain (kured) gives the Pod a grace period of 180 s, because the kured setting `drain_grace_period` replaces the 30 s of the Pod spec ([Section 5.10.3](05-execution.md)). The wrapper uploads a partial log. The outcome is `infra-failure`, and the job goes back to the queue with its old priority (U-15).
- A rollout of the controller never stops jobs. The new leader adopts them (Section 2.4.7).

### 2.4.7 Leader change

```mermaid
sequenceDiagram
  participant L1 as controller replica 1, old leader
  participant DB as plumbline-pg
  participant L2 as controller replica 2
  participant K as Kubernetes API
  L1--xDB: renewals stop, crash or partition
  loop each 5 s
    L2->>DB: try to take the lease
  end
  L2->>DB: lease taken, epoch n+1
  L2->>K: list job Pods and Secrets by label
  L2->>L2: adopt live Pods, finish ended Pods
  L2->>DB: replay one missed fire if younger than one interval
  L2->>DB: dispatch with epoch n+1
  L1->>DB: late write with epoch n
  DB-->>L1: no row, the epoch check fails
  L1->>L1: stop all leader work
```

- The lease row `controller` has a TTL of 15 s and a renewal each 5 s (initial). The failover time is the TTL plus one renewal. The target is below 30 s (not measured; test in M6).
- A leader that cannot renew for 10 s stops all leader work. It cannot prove its lease. The step-down time is the TTL of 15 s minus one renewal interval ([Section 3.4](03-data-model.md)).
- Adoption follows each live Pod again: status watch, and a log follow from the time of the last stored line (`sinceTime`, [Section 5.10](05-execution.md)). The new leader revokes the tokens of Pods that ended while no leader was active (r3 §5.13).
- The first lease take of a process runs the start-up tasks of `sync.onStartup` and `sync.enqueueOnStartup`, but only if no other leader held the lease in the last TTL (EE-016, EE-019; [Section 9.2](09-configuration.md)). Thus, a leader change in a fleet that runs does not repeat them ([Section 3.4](03-data-model.md)).
- The event publisher in `plumbline-api` uses its own lease row `events` with the same rules (ADR-005).
- [Section 3.4](03-data-model.md) gives the SQL. [Section 10.1](10-operations.md) gives the HA table.

### 2.4.8 PostgreSQL failover

```mermaid
sequenceDiagram
  participant G as GitHub.com
  participant W as plumbline-webhook
  participant A as plumbline-api
  participant C as plumbline-controller
  participant DB as plumbline-pg
  participant J as plumbline-job
  Note over DB: primary fails, CNPG promotes the replica
  G->>W: POST /webhook
  W-->>G: 503
  J->>A: PUT report
  A-->>J: 503, the wrapper retries with back-off
  C->>C: lease renewal fails, leader work stops
  Note over DB: new primary ready
  C->>DB: reconnect, take the lease with epoch n+1
  C->>C: adopt the job Pods
  J->>A: PUT report again
  A->>DB: ingest
  C->>G: list failed deliveries and redeliver them
```

| Component | During the failover | After the failover |
| --- | --- | --- |
| `plumbline-webhook` | `/readyz` fails. Inserts fail. GitHub gets `503`. | The controller redelivers the failed deliveries. |
| `plumbline-api` | API calls and uploads get `503`. | Uploads arrive on retry. |
| `plumbline-controller` | Lease renewal fails. Leader work stops after the TTL. No dispatch. | It reconnects, takes the lease, adopts the Pods and continues. |
| Job VMs | The runs continue. The wrapper retries uploads with back-off until its upload deadline (Section 5.3.3). | The uploads succeed. |
| `depot-kv`, `depot-http` | No effect. | — |

- Liveness never touches the database. Thus a failover does not restart the Pods. Readiness checks the database (U-44; prototype:internal/httpserver/httpserver.go:L68-L86).
- The connection pool replaces each connection after 30 minutes and checks health each 30 s. Thus the pool does not keep sessions on a demoted primary (prototype:internal/store/store.go:L95-L99).
- App Sync lists the App webhook deliveries (`GET /app/hook/deliveries`) and redelivers the failed ones (`POST /app/hook/deliveries/{delivery_id}/attempts`). Both calls need the App JWT (P1 §4.1, https://docs.github.com/en/rest/apps/webhooks, accessed 2026-11-28).

Sources: ADR-004, ADR-005, ADR-006, ADR-008, ADR-009, ADR-013, ADR-021, ADR-022, ADR-023, ADR-026, ADR-029; design.md Part C; P1 §4.1, §5.2, §5.9, §8.1; P2 §3.4, §4.4, §5.2, §5.11, §8.1; r3 §5.1, §5.11, §5.13; U-14, U-15, U-42, U-44; OA:L142-L227; Renovate spec Section 10.4.

## 2.5 Interfaces

### 2.5.1 Internal interfaces

| ID | Interface | From and to | Transport and authentication | Content | Contract | Requirements |
| --- | --- | --- | --- | --- | --- | --- |
| I-01 | Job Secret contract | Controller to job VM | Secret `plumbline-job-<jobId>`, mounted read-only at `/plumbline/job` | `config.json` (fixed keys of [Section 5.4](05-execution.md)), `env` (allowlisted `KEY=VALUE` lines), `job-token`, `job-api` URL, `ca.crt` (the internal CA as PEM text, ADR-027) | [Section 5.2](05-execution.md) | FR-EXEC-004, FR-JOBCFG-001, FR-JOBCFG-004 |
| I-02 | Job API | Job VM to `plumbline-api:8444` | HTTPS with the internal CA; `Authorization: Bearer <job token>`; valid until the job ends plus the grace period; size cap for each upload | `GET /job/v1/repo-cache` (`404` = none), `PUT /job/v1/repo-cache`, `PUT /job/v1/log`, `PUT /job/v1/report`, `PUT /job/v1/stats` | [Section 7.5](07-api-reporting-events.md) | FR-EXEC-005, FR-API-021, FR-API-022 |
| I-03 | `depot-kv` | Job VM to `depot-kv:6379`; controller to `depot-kv` as admin | `rediss://` with the internal CA; ACL user for one job; admin user for the controller | Renovate package cache keys `plb:<tenant>:<namespace>-<key>` (Plumbline never parses them); `ACL SETUSER`, `ACL DELUSER`, `INFO` (`run_id` for the cold-L1 rule) | [Section 6.4](06-depot.md) | FR-DEPOT-001 to FR-DEPOT-003 |
| I-04 | `depot-http` | Job VM to `depot-http:8443`; controller to `depot-http:8443` (`/readyz`); `plumbline-api` to `depot-http:8443` (OSV data, [Section 4.11](04-discovery-scheduling.md)) and to `depot-http:8445` | HTTPS with the internal CA. Admin port: bearer token from a Secret; network policy to `plumbline-api` only. `plumbline-api` and the controller reach each replica through the headless Service `depot-http-headless` (ADR-027). | `GET` and `HEAD /m/<host>/<path>`; `GET /mc/api/mc/availability`; `GET /mc/api/mc/json/<datasource>/<package>/<current>/<new>`; `GET /readyz`; `GET /admin/v1/stats`; `POST /admin/v1/purge` (URL or host) | [Section 6.6](06-depot.md), [Section 6.12](06-depot.md); ADR-024 | FR-DEPOT-006 to FR-DEPOT-011, FR-SUB-008 |
| I-05 | PostgreSQL schema | All roles to `plumbline-pg` | TLS; one role for each component | Tables of [Section 3.2](03-data-model.md); the writer role of each table | [Section 3.2](03-data-model.md) | FR-OPS-006, FR-OPS-007 |
| I-06 | NOTIFY channels | Writer to listener | PostgreSQL `LISTEN` and `NOTIFY`; 5 s poll as the fallback | `plumbline_jobs` (enqueue and cancel request, to the controller), `plumbline_tasks` (task insert, to the executor role), `plumbline_inbox` (webhook insert, to `plumbline-api`) | [Section 3.3](03-data-model.md) | FR-DISP-002 |
| I-07 | Task actions | Scheduler or API to task workers | `task` rows with `executor` = `api` or `controller` | Controller: `app-sync`, `schedule-fire`, `retention`, `rollup-repair`, `depot-kv-purge`, `webhook-reconcile` (M7). API: `ingest`, `package-fanout`, `remediate-scan`, `purge`, `log-expire`, `session-expire`. The `inbox-map` work of the API uses the `webhook_inbox` rows, not `task` rows. | [Section 4.10](04-discovery-scheduling.md) | FR-QUEUE-006 |
| I-08 | Job result | `plumbline-api` ingest to controller finalize | Row `job_result`, validated scalars only | `exit_code_reported`, `cli_status`, `cli_result`, `duration_ms`, `report_present`, `content_created` (the count of the CLI lines `PR created`, `Comment added` and `Issue created`, [Section 6.7](06-depot.md)). Also `http_requests`: the upstream request counts by host, a JSON object of integers. | [Section 7.6](07-api-reporting-events.md) | FR-EXEC-005, FR-RPT-001, FR-DEPOT-013 |
| I-09 | Kubernetes API | Controller to the API server | ServiceAccount token; Role in `plumbline-jobs`; ClusterRole for `nodes` | Pod and Secret create, watch, delete; `pods/log` follow; Node watch | Section 5.2 | FR-EXEC-001, FR-EXEC-002, FR-DISP-005 |
| I-10 | GitHub API | Controller to `api.github.com`; `plumbline-api` to `api.github.com` | App JWT and installation tokens (controller); the caller's own token for RBAC (API) | Installations, `access_tokens`, `installation/repositories`, `GET /rate_limit`, `DELETE /installation/token`, `GET /app/hook/deliveries` and redelivery; user identity and permission calls for RBAC | [Section 4.1](04-discovery-scheduling.md), [Section 8.4](08-auth-rbac-ui.md) | FR-PLAT-001, FR-EXEC-007, FR-EXEC-008, FR-GOV-003, FR-HOOK-012 |

### 2.5.2 External interfaces

| ID | Interface | Clients | Authentication | Contract | Requirements |
| --- | --- | --- | --- | --- | --- |
| E-01 | `POST /webhook` | GitHub; in M7 also GitLab and Bitbucket Data Center | HMAC `X-Hub-Signature-256`; dedup by `X-GitHub-Delivery` | [Section 4.5](04-discovery-scheduling.md) | FR-HOOK-001, FR-HOOK-002 |
| E-02 | EE REST API: `/api/v1`, `/api/v1beta1`, `/system/v1`, `/system/v1beta1` (35 operations) | EE clients, automation, the UI | EE schemes and Plumbline API keys (ADR-012) | [Section 7.3](07-api-reporting-events.md) | FR-API-001 to FR-API-019 |
| E-03 | GraphQL Package API: `POST /system/v1beta1/packages/graphql`, `/api/v1beta1/orgs/{org}/-/packages/graphql`, `/api/v1beta1/repos/{orgRepo}/-/packages/graphql` | The same | The same; depth and cost limits | [Section 7.7](07-api-reporting-events.md) | FR-PKG-003 to FR-PKG-006 |
| E-04 | Extension API `/plumbline/v1/`: job cancel, live log stream (server-sent events), pools, depot statistics and purge, API keys, audit | UI, the owner | API keys, OIDC session | [Section 7.4](07-api-reporting-events.md) | FR-API-020, FR-EXEC-026, FR-AUTH-013 |
| E-05 | Web UI `/ui`, `/oauth/*` | Browsers | OIDC, GitHub sign-in, gateway mode | [Section 8.6](08-auth-rbac-ui.md) | FR-UI-001 to FR-UI-015 |
| E-06 | Metrics `:9090/metrics` on each role; EE `GET /metrics` on the API port when its switch is on | Prometheus | Network policy | [Section 10.4](10-operations.md) | FR-OPS-010, FR-API-019, NFR-OBS-001 |
| E-07 | Health: `/livez` (process), `/readyz` (database reachable and schema current), `/health` = `/readyz` (U-44) | Kubernetes, load balancer | None | [Section 7.10](07-api-reporting-events.md) | FR-API-023 |
| E-08 | Event sinks: `log`, `http`, `kafka` | Owner systems | Sink credentials; HMAC for `http` | [Section 7.9](07-api-reporting-events.md) | FR-EVT-002, FR-EVT-003, FR-EVT-009 |
| E-09 | Upstreams | Job VM for lookups, git and GitHub; `depot-http` for the allowlist | Job token and tenant host rules; anonymous for `depot-http` | [Section 5.7](05-execution.md), Section 6.6 | NFR-ISO-003, FR-DEPOT-006 |
| E-10 | Mend Merge Confidence API: `GET <mendBase>api/mc/availability`, `GET <mendBase>api/mc/json/...` | `depot-http` only | `Authorization: Bearer <owner Mend key>` | [Section 7.8](07-api-reporting-events.md), [Section 6.12](06-depot.md); ADR-024 | FR-SUB-008, FR-SUB-009 |

### 2.5.3 Listeners

| Component | Port | Protocol | Paths | Who can reach it |
| --- | --- | --- | --- | --- |
| `plumbline-webhook` | 8080 | HTTP | `/webhook`, `/livez`, `/readyz` | Envoy Gateway; kubelet probes |
| `plumbline-webhook` | 9090 | HTTP | `/metrics`, `/livez`, `/readyz` | Prometheus; kubelet probes ([Section 7.1](07-api-reporting-events.md)) |
| `plumbline-api` | 8080 | HTTP | `/api`, `/system`, `/plumbline`, `/ui`, `/oauth`, `/health`, `/livez`, `/readyz`, EE `/metrics` | Envoy Gateway (UI route), clients in the cluster or on the LAN |
| `plumbline-api` | 8444 | HTTPS, internal CA | `/job/v1/*` | `plumbline-jobs` only |
| `plumbline-api` | 9090 | HTTP | `/metrics` | Prometheus |
| `plumbline-controller` | 9090 | HTTP | `/metrics`, `/livez`, `/readyz` | Prometheus; kubelet probes |
| `depot-kv` | 6379 | TLS | Valkey protocol | `plumbline-jobs`, `plumbline-controller` |
| `depot-http` | 8443 | HTTPS, internal CA | `/m/<host>/<path>`, `/mc/api/mc/...`, `/readyz` | `plumbline-jobs`; `plumbline-controller` for `/readyz` of each replica, through the headless Service `depot-http-headless`; `plumbline-api` for the OSV data |
| `depot-http` | 8445 | HTTPS, internal CA | `/admin/v1/*` | `plumbline-api` only. It reaches each replica through the headless Service `depot-http-headless`. |
| `depot-http` | 9090 | HTTP | `/metrics`, `/livez`, `/readyz` | Prometheus; kubelet probes ([Section 6.6](06-depot.md)) |
| `plumbline-pg` | 5432 | TLS | PostgreSQL protocol | The four login roles of [Section 3.2.2](03-data-model.md): `plumbline_migrate`, `plumbline_controller`, `plumbline_api` and `plumbline_webhook` |

[Section 11.8](11-security.md) gives the TLS options of each listener. [Section 5.7](05-execution.md) gives the job network policies. [Section 12.4](12-h3xinfra-deployment.md) gives the network policies of the namespace `plumbline`.

Sources: design.md Part C.1, Part C.2; ADR-009, ADR-010, ADR-012, ADR-013, ADR-015, ADR-024, ADR-027; P1 §4.1; P2 §7.1; U-44; renovate/lib/util/merge-confidence/index.ts:L172-L179, L238.

## 2.6 Decision summary

[Appendix B](appendix-b-decisions.md) gives the full text and the decision log. The owner decided four open questions on 2026-11-28 (OD-1 to OD-4). The other open questions use their recommended defaults (Appendix B, Section B.3).

| ADR | Decision in short | Owner input | Main sections |
| --- | --- | --- | --- |
| ADR-001 | New Go project `coderpunch/plumbline`; the owner's prototype is the main code source; selected mogenius parts under MIT | OD-1; Q12 default | Section 2.8 |
| ADR-002 | Go for all roles; few, pinned libraries; no controller-runtime | — | Section 2.7 |
| ADR-003 | PostgreSQL (CNPG) is the only durable control store | Q1 default | [Section 3.1](03-data-model.md) |
| ADR-004 | One `pending` and one active entry for each repository, one follow-up, debounce, `SKIP LOCKED` claims | Q16 default | [Section 3.3](03-data-model.md), [Section 4.7](04-discovery-scheduling.md) |
| ADR-005 | Leader lease row with an epoch; one fire record for each cron fire | — | [Section 3.4](03-data-model.md) |
| ADR-006 | One bare Kata Pod for each repository run; per-node cap through topology spread | Q16, Q18 defaults | [Section 5.1](05-execution.md) |
| ADR-007 | Thin derived job image from the slim Renovate image; separate server image | Q14 default | [Section 5.3](05-execution.md) |
| ADR-008 | Token for one repository with explicit permissions; revoke at the end; at most 50 minutes | Q8, Q9 defaults | [Section 5.5](05-execution.md) |
| ADR-009 | Depot layers L1 `depot-kv`, L2 `depot-http`, L3 `depot-state`, and fleet rate governance | Q6, Q16 defaults | [Section 6.2](06-depot.md) |
| ADR-010 | Job egress: public TCP 443 only in Phase 1; FQDN allowlist after test T6 | Q7 default | [Section 5.7](05-execution.md) |
| ADR-011 | Wire compatibility with all 35 OA operations; `strict` mode by default, `ee` mode opt-in | OD-3 | [Section 7.2](07-api-reporting-events.md) |
| ADR-012 | EE authentication schemes, RBAC from the caller's token, OIDC for the UI | Q15 default | [Section 8.2](08-auth-rbac-ui.md) |
| ADR-013 | Three Deployments; the App-key holder never parses untrusted input | — | Section 2.3 |
| ADR-014 | Server-rendered UI with small TypeScript modules; no CDN | — | [Section 8.6](08-auth-rbac-ui.md) |
| ADR-015 | Event outbox; sinks `none`, `log`, `http`, `kafka`; jobs never reach a sink | Q17 default | [Section 7.9](07-api-reporting-events.md) |
| ADR-016 | No CRDs; environment, one YAML file, and database objects for EE queues | — | [Section 9.1](09-configuration.md) |
| ADR-017 | Platform adapter from M1; GitHub.com first; GHES, GitLab, Bitbucket Data Center in M7 | OD-2 | [Section 4.1](04-discovery-scheduling.md) |
| ADR-018 | Plumbline source under MIT; the CLI runs as a separate AGPL program | Q11 default | [Section 11.10](11-security.md) |
| ADR-019 | Own names: Plumbline, `plumbline-*`, `PLUMBLINE_*`, `plumbline_*` | Q13 default | Section 2.2, [Section 12.8](12-h3xinfra-deployment.md) |
| ADR-020 | Terraform layer `35-plumbline` and an Argo CD application with a new AppProject; no PodDisruptionBudget | Q14, Q15 defaults | [Section 12.1](12-h3xinfra-deployment.md) |
| ADR-021 | Job reasons and priorities; higher number runs first | Q5 default | [Section 4.6](04-discovery-scheduling.md) |
| ADR-022 | Closed `outcome` enum and its map to the EE statuses; one retry for infrastructure failures | — | [Section 5.9](05-execution.md) |
| ADR-023 | stdout at `info` as live log; the uploaded debug file is the log of record | — | [Section 5.11](05-execution.md), [Section 3.5](03-data-model.md) |
| ADR-024 | Merge Confidence pass-through in `depot-http`; the Mend key never enters a job VM | OD-4 | [Section 7.8](07-api-reporting-events.md), [Section 6.12](06-depot.md) |
| ADR-025 | Configuration check job: one `validate` run for each pool decides the gate `config-check` | Review default | [Section 5.16](05-execution.md) |
| ADR-026 | Dispatch refusals, system stops, retries and outcome flags | Review default | [Section 3.3](03-data-model.md), [Section 5.9](05-execution.md), [Section 5.10](05-execution.md) |
| ADR-027 | Product chart and job-namespace objects; the job gets the internal CA at run time from its Secret, not from the image; the controller update strategy is a chart value | Owner: long-term option | [Section 10.9](10-operations.md), [Section 5.3](05-execution.md) |
| ADR-028 | Build inputs in the repository | Review default | Section 2.8 |
| ADR-029 | Webhook intake stores the raw body | Review default | [Section 4.5](04-discovery-scheduling.md), [Section 3.2](03-data-model.md) |
| ADR-030 | Listener timeouts and `depot-http` request rules | Review default | [Section 7.1](07-api-reporting-events.md), [Section 6.6](06-depot.md) |
| ADR-031 | Acceptance rule and milestone corrections | Review default | [Section 13.3](13-testing-milestones.md), [Section 13.4](13-testing-milestones.md) |
| ADR-032 | GitLab and Bitbucket Data Center: organizations and event maps; the default job credential is a short-lived token for one project, and the bot user token needs an explicit setting | Owner: long-term option | [Section 4.1](04-discovery-scheduling.md), [Section 5.5](05-execution.md) |
| ADR-033 | Parity corrections | Review default | [Section 9.9](09-configuration.md), [Appendix A](appendix-a-ee-parity.md) |
| ADR-034 | Security and access corrections: a workflow change needs a review of the owner through a ruleset and `CODEOWNERS`; no separate UI role in version 1; an RBAC lookup failure gives `503` in `strict` mode and `500` in `ee` mode | Owner: long-term option | [Section 11.5](11-security.md), [Section 8.4](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md) |
| ADR-035 | M1 implementation decisions: the stub job image has the tag of the CLI version and the label `plumbline.h3x.cat/stub="true"`, and no workflow pushes it; exit code 80 has a counter and an alert; version 1 reads job images without registry credentials | — | [Section 5.3](05-execution.md), [Section 10.5](10-operations.md), [Section 13.1](13-testing-milestones.md) |
| ADR-036 | M2 implementation decisions: `resetpass` in the job ACL user, a failed `ACL SETUSER` fails open, the cold-L1 state for each trust domain, the `depot-http` error codes and readiness, the admin client rules, the refresh points of `GET /rate_limit`, the start checks CHK-22 to CHK-25 | — | [Section 6.3](06-depot.md), [Section 6.6](06-depot.md), [Section 6.7](06-depot.md), [Section 7.4](07-api-reporting-events.md), [Section 9.8](09-configuration.md) |
| ADR-037 | M3 implementation decisions: CT-04 covers 30 operations, hand-written REST types, the RBAC failure codes, the audit and `404` rules of the worker queue API, counts from `org_aggregate`, the operation IDs and `isStale` rules of the extension API, the ingest guards and limits, the report memory limits, the `s3` store rules, migration 0002, the start check CHK-26 | — | [Section 3.2](03-data-model.md), [Section 3.5](03-data-model.md), [Section 7.2](07-api-reporting-events.md), [Section 7.3](07-api-reporting-events.md), [Section 7.4](07-api-reporting-events.md), [Section 7.6](07-api-reporting-events.md), [Section 7.11](07-api-reporting-events.md), [Section 8.1](08-auth-rbac-ui.md), [Section 8.3](08-auth-rbac-ui.md), [Section 8.4](08-auth-rbac-ui.md), [Section 9.8](09-configuration.md), [Section 10.2](10-operations.md), [Section 11.5](11-security.md) |
| ADR-038 | M4 implementation decisions: the sign-in paths, the UI answers and the order of the UI checks, the auth cookie, the session rules (new ID at a link, roles from the stored groups, a mode that is no longer configured), the audit causes, the return path rule, the live log stream rules (contract 1.3.0, `seq` across attempts, the stream cap), the screen and action rules, the TLS file rules, the chart values of the UI, the modules of M4 | — | [Section 7.1](07-api-reporting-events.md), [Section 7.4](07-api-reporting-events.md), [Section 8.1](08-auth-rbac-ui.md), [Section 8.3](08-auth-rbac-ui.md), [Section 8.4](08-auth-rbac-ui.md), [Section 8.5](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md), [Section 8.7](08-auth-rbac-ui.md), [Section 10.9](10-operations.md), [Section 11.8](11-security.md), [Section 12.4](12-h3xinfra-deployment.md) |
| ADR-039 | M5 implementation decisions: the package index write rules and limits, the GraphQL transport, cost and error rules, the package job trigger, the typed event writers and the publisher rules, the Kafka option rules, the reading of FR-EVT-008, the OSV scan with one watermark for each ecosystem and migration 0003, the remediate settings for each tenant, the Merge Confidence proxy rules and the reduced address guard, the start checks of CHK-15, CHK-16 and the remediate part of CHK-23, the chart render rules for sinks, the modules of M5 | — | [Section 3.2](03-data-model.md), [Section 4.11](04-discovery-scheduling.md), [Section 6.12](06-depot.md), [Section 7.7](07-api-reporting-events.md), [Section 7.9](07-api-reporting-events.md), [Section 8.6](08-auth-rbac-ui.md), [Section 9.8](09-configuration.md), [Section 10.4](10-operations.md), [Section 10.9](10-operations.md), [Section 11.7](11-security.md) |
| ADR-040 | Bounded memory of the roles: a bound and a row in one memory table for each part of a role that can hold more than about 5 MiB, the places for the units of work at the same time, the limits of the listeners and their connections with HTTP/1.1 only, the size of a stored JSON value as PostgreSQL writes it, the limits of the log capture, of the index of the HTTP cache and of a database connection, the memory limit of 2048 MiB for `plumbline-api` | — | [Section 7.1](07-api-reporting-events.md), [Section 10.2](10-operations.md), [Section 11.5](11-security.md) |

ADR-025 to ADR-034 record the defaults of the specification review of 2026-11-28. The owner can change each of them. For ADR-027, ADR-032 and ADR-034, the owner chose the long-term option after the review.

Sources: ADR-001 to ADR-040; OD-1 to OD-4; design.md Part A, Part F; owner-decisions.md.

## 2.7 Technology stack

All libraries are pinned in `go.mod`. Renovate pull requests in the Plumbline repository update them (ADR-002).

| Area | Choice | Notes | Source |
| --- | --- | --- | --- |
| Language | Go, start version `go 1.26` | Version of the prototype module; Renovate updates it | ADR-002; prototype:go.mod:L3 |
| Binary | One static binary for amd64 and arm64 | The controller can run on the Raspberry Pi nodes | ADR-002 |
| PostgreSQL driver | `github.com/jackc/pgx/v5` (the prototype pins `v5.10.0`) | Pool settings of the prototype | prototype:go.mod:L5; prototype:internal/store/store.go:L86-L110 |
| Kubernetes client | `client-go` informers for Pods and Secrets in `plumbline-jobs`, and for Nodes | No controller-runtime, because there are no CRDs | ADR-002 |
| HTTP server | `net/http` with method patterns; a small router splits `orgRepo` at `/-/` | EE-108 | ADR-002 |
| REST types | Hand-written Go types and the router of the HTTP server row. No code generator. | The conformance tests CT-04 and CT-05 and the OpenAPI 3.1 validator of the repository check each answer against the copy in `third_party/mend/` (Section 2.8.7) and against `api/plumbline-v1.yaml`. Conformance test in M3. | ADR-002, ADR-011, ADR-028, ADR-037 |
| GraphQL | `github.com/99designs/gqlgen` v0.17.98 (MIT, a `tool` directive of `go.mod`), schema-first from the MIT SDL files, with `github.com/vektah/gqlparser/v2` v2.5.64 (MIT) as a direct module | The copies in `third_party/mend/`. Depth and cost limits. Each generated file keeps the source notice ([Section 11.10.3](11-security.md)). | ADR-002, ADR-028, ADR-039 |
| Kafka | `github.com/twmb/franz-go` v1.22.4 with `pkg/kmsg` v1.15.2 (BSD-3-Clause) and `github.com/pierrec/lz4/v4` v4.1.34 (BSD-3-Clause); `github.com/youmark/pkcs8` at the pseudo-version of `go.mod` (MIT) for an encrypted PKCS#8 client key | Optional sink; no cgo; `plumbline-api` only ([Section 7.9](07-api-reporting-events.md)) | ADR-015, ADR-039 |
| CVSS | `github.com/pandatix/go-cvss` v0.6.4 (MIT) | The severity of an OSV advisory from a CVSS 3.0, 3.1 or 4.0 vector ([Section 4.11.5](04-discovery-scheduling.md)); `plumbline-api` only | ADR-039 |
| Kafka test broker | The image `apache/kafka:4.4.0` (KRaft, one node), pinned by its index digest; `PLUMBLINE_TEST_KAFKA_IMAGE` replaces it ([Section 9.3](09-configuration.md)) | UT-15 and IT-21; a test tool, not in an image of Plumbline | ADR-039 |
| Valkey client | `valkey-go` | ACL administration only | ADR-009 |
| Valkey server | Upstream Valkey image, pinned by index digest | `depot-kv` | ADR-009 |
| OIDC | `github.com/coreos/go-oidc/v3` v3.21.0 (Apache-2.0), with `github.com/go-jose/go-jose/v4` v4.1.9 (Apache-2.0) for the key set of [Section 8.5](08-auth-rbac-ui.md) | UI sign-in and gateway mode; `plumbline-api` only | ADR-012, ADR-038 |
| OAuth 2.0 client | `golang.org/x/oauth2` v0.37.0 (BSD-3-Clause) | The code exchange and PKCE of the modes `oidc` and `github` and of the GitHub account link; `plumbline-api` only | ADR-038 |
| Metrics | `prometheus/client_golang` | Names `plumbline_*` | ADR-019 |
| Compression | `klauspost/compress` (zstd) | Log chunks | ADR-023 |
| Brotli decoder | `github.com/andybalholm/brotli` v1.3.0 (MIT, pure Go) | The repository cache payload in the ingest ([Section 7.6](07-api-reporting-events.md)); `plumbline-api` only | ADR-037 |
| S3 client | `github.com/minio/minio-go/v7` v7.4.1 (Apache-2.0) | The log store `s3` ([Section 3.5](03-data-model.md)); static credentials from the two key files only, one `PutObject` for each log; `plumbline-api` only | ADR-037 |
| Single flight | `golang.org/x/sync/singleflight` | `depot-http` mirror and Merge Confidence pass-through | ADR-009, ADR-024 |
| App JWT | Standard library `crypto/rsa`, RS256 | No JWT library | prototype:internal/ghapp/ghapp.go:L77-L97 |
| Outbound retry | `httpx.DoWithRetry`: retries `429`, `500`, `502`, `503`, `504` and network errors; honors `Retry-After` up to 60 s | Ported from the prototype with one change: the context deadline bounds the total wait ([Section 6.13](06-depot.md)) | prototype:internal/httpx/httpx.go:L14-L63 |
| Cron parser | Chosen in M0 by a conformance list; candidate `netresearch/go-cron` v0.19.0 | EE-029 is partial without `L`, `#`, `W` | ADR-002; P3 §4.2 |
| Renovate configuration checks | The Renovate JSON schema as data; `renovate-config-validator` in a Kata job of mode `validate` | No Renovate code in the server. [Section 5.16](05-execution.md) specifies the job. | ADR-002, ADR-018, ADR-025 |
| Web UI | Go `html/template` and small TypeScript modules, compiled in CI and embedded | Strict CSP; no CDN. The compiler is the npm package `typescript` at the exact version of `web/ui/package.json`, without a bundler. The compiled JavaScript is in the repository, and CI checks that a new compile gives the same files ([Section 8.6](08-auth-rbac-ui.md)). | ADR-014, ADR-038 |
| Browser test | The npm package `playwright` 1.63.0 with its pinned Chromium | KT-05 and ST-06 on kind; a test tool, not in an image | ADR-038 |
| Job image | `FROM ghcr.io/renovatebot/renovate:<version>@sha256:<index digest>` (slim), plus the wrapper. The image holds no CA of a deployment. The job gets the internal CA at run time from its job Secret. | linux/amd64 only | ADR-007, ADR-027 |
| Database | PostgreSQL 18.x through CNPG; PostgreSQL 19 is blocked | Two instances on Longhorn | ADR-003; ctx |
| VM runtime | Kata Containers 4.4.0 (runtime-rs and QEMU), RuntimeClass `kata-ci` | Only on `h3xsrv01` to `h3xsrv03` | ADR-006; ctx |
| Build | CI on the ARC Kata runners; images attested | The image uses the output of a test stage: `gofmt`, `go vet`, `go test -race` | ADR-007; prototype:Dockerfile:L14-L25, L32-L34 |

Sources: ADR-002, ADR-003, ADR-006, ADR-007, ADR-009, ADR-011, ADR-012, ADR-014, ADR-015, ADR-018, ADR-023, ADR-024, ADR-025, ADR-027, ADR-028, ADR-037, ADR-038, ADR-039; r4 §7; P2 §2.1; P3 §4.2, §7.1; ctx; prototype:go.mod:L1-L13.

## 2.8 Code sources and the prototype port map

### 2.8.1 Rules

- On 2026-11-28 the owner decided to reuse the code of the prototype `h3xcat/renovate-orchestrator` in the new repository `coderpunch/plumbline` (OD-1).
- The source is commit `9a1b608` of 2026-07-16: the Go module `renovate-orchestrator` with 24 `.go` files (prototype:go.mod:L1).
- The port needs the prototype checkout of the owner. It is a build input of M0 (ADR-028, Section 2.8.7). The line numbers of this section point into that checkout.
- The owner holds the copyright of the prototype. Thus the port needs no license step beyond the Plumbline license (OD-1). The prototype has no license file (r4 §3.1).
- Copy each kept file without changes in one commit. Make the changes in later commits. The diff then shows each change. (Design decision.)
- Name `h3xcat/renovate-orchestrator@9a1b608` in the message of the first port commit.
- Give each "renovate-orchestrator" name a Plumbline name (ADR-019). This applies to the module, the binary, the user agent, the chart and the labels.
- Do not put prototype code into the job image. The CLI runs as a separate program (ADR-018).
- Never copy Mend proprietary code (ADR-001).

### 2.8.2 Package layout of Plumbline (initial)

The module path is `github.com/coderpunch/plumbline`. The layout is a design decision. Other files can add packages.

| Package | Used by role | Content | Code source |
| --- | --- | --- | --- |
| `cmd/plumbline` | all | Role selection, server wiring, signals | prototype:cmd/renovate-orchestrator, changed |
| `internal/config` | all | YAML and environment loader with one list of all problems | prototype:internal/config, changed |
| `internal/httpx` | controller, api | Outbound retry and strict JSON helpers | prototype:internal/httpx, with one change |
| `internal/platform` | all | Adapter interfaces, split by role (Section 2.2.8) | New |
| `internal/platform/github` | webhook (verify), api (event map, RBAC), controller (App, tokens, sync) | GitHub App client and GitHub event map | prototype:internal/ghapp, prototype:internal/hook, `VerifySignature` of prototype:internal/httpserver |
| `internal/store` | all | pgx pool, migrations, migration lock | prototype:internal/store (pool and lock) |
| `internal/queue` | api (enqueue, cancel request), controller (claim, finalize) | Queue SQL | prototype:internal/store (queue SQL) |
| `internal/leader` | controller, api | Lease rows `controller` and `events` | New |
| `internal/scheduler` | controller | Crons and fire records | New |
| `internal/dispatch` | controller | Gates, caps, claim loop | Ideas of prototype:internal/pgqueue |
| `internal/jobpod` | controller | Pod and Secret templates, adoption | mogenius security-context merge (MIT), new |
| `internal/jobconfig` | controller | `config.json` and `env` builder, host rules | prototype:internal/registry and parts of prototype:internal/runner |
| `internal/credprovider` | controller | Registry credential providers: static rules; optional `acr` | prototype:internal/registry, prototype:internal/acr (optional) |
| `internal/webhook` | webhook | Intake handler and inbox insert | Webhook handler of prototype:internal/httpserver, changed |
| `internal/jobapi` | api | Job API server | New |
| `internal/ingest` | api | Report and upload ingest | New; mogenius log parser as the fallback (MIT) |
| `internal/restapi` | api | The EE operations (30 at M3, 35 at M5) and the extension API | New, hand-written (ADR-037) |
| `internal/pkgapi` | api | GraphQL Package API | New, generated from the SDL files |
| `internal/pkgindex` | api, controller (delete at removal) | Package index: the query store, the index writer and the delete in batches ([Section 7.7](07-api-reporting-events.md)) | New (ADR-039) |
| `internal/remediate` | api | OSV reader, CVSS severity, matcher and the `remediate-scan` task ([Section 4.11](04-discovery-scheduling.md)) | New (ADR-039) |
| `internal/ui` | api | Web UI pages | New |
| `internal/events` | api, controller (writers) | Outbox writers, publisher and sinks | New |
| `internal/events/kafkatest` | tests | KRaft test broker of UT-15 and IT-21 | New (ADR-039) |
| `internal/depot/kvadmin` | controller | Valkey ACL users | New |
| `internal/depot/httpcache` | depot-http | Mirror cache | New |
| `internal/depot/mcproxy` | depot-http | Merge Confidence pass-through | New (ADR-024) |
| `internal/dbtest` | tests | Scratch databases for tests | prototype:internal/dbtest, as is |
| `internal/testfake/github` | tests | Fake GitHub API | Fakes of prototype:internal/app/e2e_test.go, changed |
| `internal/testfake/mend` | tests | Fake Mend Merge Confidence API (IT-25, ST-18, ET-14) | New (ADR-039) |
| `internal/conformance/gqlschema` | tests | Schema and mode checks of the GraphQL endpoints for CT-06 and step 3 of Section 7.11 | New (ADR-039) |

### 2.8.3 Prototype packages: reuse, change or drop

"Lines" counts the non-test lines and the test lines of each package at `9a1b608`.

| Prototype package | Lines | What it does in the prototype | Decision | Plumbline target |
| --- | --- | --- | --- | --- |
| `internal/store` | 515 / 437 | Table `jobs`: enqueue, claim, heartbeat, finish, stale recovery, prune, queries | Reuse with changes. Main source of the queue SQL. | `internal/queue`, `internal/store`; `plumbline-api` (enqueue), `plumbline-controller` (claim, finalize, retention) |
| `internal/pgqueue` | 394 / 361 | Claim loop with local slots, 2 s poll, heartbeat, stale recovery, drain | Change. Keep the patterns, drop the local execution. | `internal/dispatch`; `plumbline-controller` |
| `internal/queue` | 248 / 236 | In-memory queue with the same semantics | Drop the code. Keep the tests as test vectors. | Test vectors of `internal/queue` |
| `internal/hook` | 461 / 456 | Map from a GitHub event to jobs; bot loop guard | Reuse with changes. | `internal/platform/github`; `plumbline-api`, task `inbox-map` |
| `internal/ghapp` | 254 / 0 | App JWT, installation tokens, installations, bot identity | Reuse with changes. | `internal/platform/github`; `plumbline-controller` |
| `internal/httpserver` | 277 / 36 | `/webhook`, health, `/status`, trigger endpoints, `/api/jobs*` | Split. Keep the signature check and the health rules. Drop the other endpoints. | `internal/webhook`, `internal/platform/github`; `plumbline-webhook` |
| `internal/httpx` | 107 / 107 | Retry helper, strict JSON | Reuse with a change. | `internal/httpx`; `plumbline-controller`, `plumbline-api` |
| `internal/config` | 471 / 336 | Environment loader | Change. Keep the helpers and the fail-fast rule. | `internal/config`; all roles |
| `internal/runner` | 263 / 96 | Starts the CLI as a child process | Drop the child-process model. Keep two functions. | `internal/jobconfig`; `plumbline-controller` |
| `internal/registry` | 22 / 0 | Type `HostRule` | Reuse with changes. | `internal/jobconfig`, `internal/credprovider` |
| `internal/acr` | 209 / 103 | ACR tokens through Entra workload identity | Optional. Do not port in M0 to M7. | `internal/credprovider/acr`, only on request |
| `internal/app` | 376 / 784 | Composition root; end-to-end tests | Drop the code. Port the test fakes and the scenarios. | `internal/testfake/github`; end-to-end tests |
| `internal/dbtest` | 83 / 0 | Scratch PostgreSQL database for each test | Reuse as is, with a new name prefix. | `internal/dbtest` |
| `cmd/renovate-orchestrator` | 146 / 0 | `serve` command, ticker, graceful drain | Change. | `cmd/plumbline` |

#### `internal/store`

Keep these parts:

- The partial unique index for one `pending` row for each key (prototype:internal/store/store.go:L71).
- The claim: one `UPDATE` with `FOR UPDATE SKIP LOCKED` and `NOT EXISTS` for an active row of the same key (L192-L222).
- The enqueue: `ON CONFLICT ... DO NOTHING`, then `priority = GREATEST(priority, $new)` on a hit (L147-L185). A higher priority wins and a lower one never replaces it.
- The guarded finish: a row changes only if the writer still owns it (L248-L292). In Plumbline the leader epoch replaces `claimed_by`.
- The requeue that escalates the priority of a parked row (L278-L289).
- The latest job of each repository with `DISTINCT ON (repo)` (L487-L498).
- The pool settings for CNPG failovers: connection life 30 minutes, idle time 5 minutes, health check each 30 s (L95-L99).
- The schema lock with `pg_advisory_xact_lock` in one transaction (L115-L138). It becomes the migration lock of U-39.

Change these parts:

- Split the table into `job` (active entries) and `job_history` (finished entries). Add the partial unique index for one active entry for each repository (ADR-004).
- Add the states `claimed`, `starting`, `running`, `finishing`, and the columns for `not_before`, `checkedBranches`, the reason and the effective queue.
- Return `inserted`, `updated` or `unchanged` (EE-045) instead of `queued`, `coalesced` or `rerun-scheduled`.
- Use string job IDs (EE-096) instead of `BIGINT` identity values.
- Replace the heartbeat and `RecoverStale` with the Pod watch and the adoption by label (U-14).
- Replace `CREATE ... IF NOT EXISTS` with forward-only migrations (U-39).
- Replace the 7-day delete of old `pending` rows (L354-L359) with an alert. An old entry means that dispatch does not work. (Design decision.)

[Section 3.3](03-data-model.md) gives the final SQL.

#### `internal/pgqueue`

- Keep the wake channel with a poll ticker (prototype:internal/pgqueue/pgqueue.go:L109-L154). Plumbline wakes it with `NOTIFY plumbline_jobs` and polls each 5 s as the fallback. The prototype polls each 2 s and uses no `NOTIFY` (L11-L13).
- Keep `finishWithRetry` with back-off (L233-L258) for the status finalization after a short database outage.
- Replace the local slots with the caps of the dispatcher (ADR-006).
- Drop the in-process run, the heartbeat loop, the stale recovery and the drain. The job runs in its own Pod.

#### `internal/queue`

PostgreSQL is mandatory (ADR-003). Thus the in-memory queue goes away. Port these tests as cases for the SQL queue: `TestCoalescesDuplicatePendingJobs`, `TestRerunScheduledWhileRunning`, `TestPriorityOrderingAndPromotion`, `TestRerunKeepsHighestPriority`.

#### `internal/hook`

Keep these parts:

- The `Payload` type as the base of the GitHub payload types (prototype:internal/hook/hook.go:L243-L281).
- `ValidRepoName` and the lower-case `RepoKey` (L196-L218).
- The bot match by numeric user ID first, then by login (L230-L240).
- The rule that a push with 2048 commits or more always triggers (L174-L191). This is the "safe over-trigger" of ADR-021.
- The conclusions that count as passed: `success`, `neutral`, `skipped` (L73-L75).
- The list of Renovate configuration file names (L79-L89), changed to the CLI list of [Section 4.5](04-discovery-scheduling.md). Compare it with `renovate/lib/config/app-strings.ts` at each CLI update.
- The package file patterns (L100-L138) and their match rules. They add to the package files of the last report. Section 4.5 gives the list, and the port compares it with the prototype (ADR-028).
- The push modes `config`, `package-files` and `any` as the key `webhook.pushTrigger`, and the check modes `renovate-branches` and `off` as the key `webhook.checkTrigger` (Section 4.5).

Change these parts:

- The map gives the EE reasons and priorities of ADR-021, not free-text reasons and two priority classes.
- Add the checkbox detection of mogenius (`rebase-request`, `dependency-dashboard`).
- Add the edits of the first pull request that Renovate opens in a repository (`onboarding-update`).
- Add the title change of a closed bot pull request (`closed-pr-rename`).
- Add installation suspend and delete, and `installation_repositories` `removed`.
- `check_suite` and `status` give `automerge` only for a branch whose last report has `automerge: true`.
- The base branches and the branch prefix also come from the last report (EE-039, EE-040).

Drop the job kinds `installation` and `full`. App Sync and the schedulers replace them. Drop the value `none` for the branch prefixes. The port drops no other part of the package (Section 4.5).

#### `internal/ghapp`

Keep these parts:

- `AppJWT`: RS256 with the standard library, `iat` 60 s in the past, a life of 9 minutes, cached (prototype:internal/ghapp/ghapp.go:L78-L97).
- The request headers `Accept: application/vnd.github+json` and `X-GitHub-Api-Version: 2022-11-28` (L101-L123).
- `GetApp`, `BotLogin` and `BotUserID` (L126-L196). EE-005 and the bot loop guard use them.
- `ListInstallations` with pages of 100 (L198-L211) for App Sync.
- `FindInstallationForRepo` with its check for path segments that contain only dots (L214-L227).
- The token cache with a 5-minute margin, only for the controller's own calls (L233-L254).
- The base URLs for github.com, GHE.com with data residency and GHES (L1-L4). The acceptance tests for GHE.com and GHES are in M7 (OD-2).

Change these parts:

- A job token request sends a body with `repositories` and `permissions` (ADR-008). The prototype sends no body (L103).
- The controller never caches a job token.
- The user agent is `plumbline/<version>` (EE-011), not `renovate-orchestrator` (L114).

Add `DELETE /installation/token`, `GET /installation/repositories`, `GET /rate_limit`, and the webhook delivery list and redelivery.

#### `internal/httpserver`

Keep these parts:

- `VerifySignature`: `sha256=` prefix, hex decode, `hmac.Equal` (prototype:internal/httpserver/httpserver.go:L35-L47). It goes into `plumbline-webhook`.
- The 25 MB body cap (L32).
- The health split: liveness never touches the database; readiness pings it (L68-L86). This is the U-44 rule for `/livez` and `/readyz`.
- No database error text in a response (L88-L89).

Change the webhook handler (L155-L190). It inserts the raw delivery and answers `202`. It does not parse the JSON body and does not enqueue.

Drop `/status`, `/trigger/full`, `/trigger/repo/{owner}/{repo}`, `/api/jobs`, `/api/jobs/{id}` and `/api/repos`. The EE operations replace them: `GET /system/v1/status`, `POST /system/v1/jobs/add` and the job and repository endpoints ([Section 7.3](07-api-reporting-events.md)). The authentication of ADR-012 replaces `TRIGGER_TOKEN`.

#### `internal/httpx`

Reuse with a change (prototype:internal/httpx/httpx.go:L14-L100). The change is that the context deadline bounds the total wait of the retries ([Section 6.13](06-depot.md)). The GitHub clients of the controller and of `plumbline-api` use it. The `depot-http` mirror does not use it, because it has its own budgets (ADR-009). The Merge Confidence pass-through does not retry (ADR-024).

#### `internal/config`

Keep these parts:

- One list of all problems, and no start if the list is not empty (prototype:internal/config/config.go:L234-L424).
- `ParsePrivateKey` for PKCS#1 and PKCS#8 (L176-L193).
- `DeriveGitHost` for github.com, GHE.com and GHES (L152-L172).
- The strict integer parse: a malformed number stops the start (L397-L408).
- The strict JSON check of host rules. It now checks the host rules of the YAML file.

Change the names to `PLUMBLINE_*`. Add the YAML file with its schema (ADR-016). Read the App key only from a file (EE-003). `PUSH_TRIGGER`, `PUSH_TRIGGER_EXTRA_PATTERNS` and `CHECK_TRIGGER` become the keys `webhook.pushTrigger`, `webhook.pushExtraPatterns` and `webhook.checkTrigger` ([Section 9.2](09-configuration.md)).

Drop these variables:

- The Azure and ACR variables, unless the optional provider comes.
- `REGISTRY_<N>_*`. Tenant host-rule Secrets replace them.
- `WORKER_CONCURRENCY`, `SCHEDULE_EVERY_MINUTES` and `RUN_FULL_ON_STARTUP`. The caps and the schedulers replace them.
- `TRIGGER_TOKEN`, `RENOVATE_BINARY`, `RENOVATE_BASE_DIR` and `SHUTDOWN_GRACE_SECONDS`.
- `JOB_TIMEOUT_MINUTES`. `PLUMBLINE_JOB_EXECUTION_TIMEOUT` (maximum 50) replaces it.

#### `internal/runner`

ADR-006 replaces the child process with one Kata Pod for each run. Keep these two functions in `internal/jobconfig`:

- `MergeHostRules` (prototype:internal/runner/runner.go:L36-L50). Plumbline refuses an invalid host-rule list at the configuration load, so the merge never ignores user input.
- `staticHostRules` (L233-L245): a credential without a user name becomes a `token`, because the Renovate Docker datasource uses basic credentials only with both fields.

The scrub list (L115-L130) becomes an allowlist: the `env` file of I-01 contains only allowlisted names, not a scrubbed copy of a server environment. Drop the work directory for each slot, the signal forward and the timeout timer (L199-L207). `activeDeadlineSeconds` replaces the timer.

#### `internal/registry` and `internal/acr`

- Keep `HostRule` (prototype:internal/registry/registry.go:L16-L22) and its note about basic credentials. Add the fields that tenant host rules need.
- The ACR provider is not a Plumbline requirement, because coderpunch uses GHCR (OD-1). The `credprovider` interface keeps a place for it. If an owner needs it, port the package without changes.
- If the ACR provider comes, the controller runs it and needs Azure workload identity on its ServiceAccount. ACR refresh tokens live approximately 3 hours (prototype:internal/acr/acr.go:L38-L41). This is longer than a job. [Section 11.7](11-security.md) must then list it as a residual risk.

#### `internal/app`, `internal/dbtest` and `cmd/renovate-orchestrator`

- The role wiring of `cmd/plumbline` replaces the composition root `internal/app`.
- Port the fake GitHub API with its App JWT check (prototype:internal/app/e2e_test.go:L49-L123). Add fakes for the token body, `DELETE /installation/token`, `GET /rate_limit` and `installation/repositories`.
- The stub `renovate` that records its environment (L203-L210) becomes the stub job image of M0. The stub records `config.json` and `env`, writes a fake report and exits with a chosen code.
- Keep `internal/dbtest` as is. Change the database name prefix `renovate_test_` to `plumbline_test_` (prototype:internal/dbtest/dbtest.go:L34).
- Keep the server timeouts of the prototype for the webhook role (prototype:cmd/renovate-orchestrator/main.go:L69-L75). They are `ReadHeaderTimeout` 10 s, `ReadTimeout` 60 s, `WriteTimeout` 30 s and `IdleTimeout` 90 s. The API role keeps the header, read and idle values, but it has no server `WriteTimeout`, because the live log stream is a long response. Each API handler sets a write deadline of 30 s. The log download and the live log stream move the deadline forward at each write. `depot-http` has its own values. [Section 7.1](07-api-reporting-events.md) gives the timeouts of each role (ADR-030).
- Drop the internal ticker (L85-L102) and the drain grace for jobs (L110-L138).

### 2.8.4 Prototype tests, chart, build files and documents

| Item | Decision | Target and notes |
| --- | --- | --- |
| `internal/store/store_test.go` (13 tests) | Port and change | Queue tests. Examples: `TestClaimParkingAndOrder`, `TestFinishIsGuarded`, `TestPriorityClaimOrderAndEscalation`, `TestRequeueEscalatesParkedBatchRow`. Add tests for the active-entry index, `not_before` and the epoch fence. |
| `internal/pgqueue/pgqueue_test.go` (6 tests) | Port the exclusivity cases | `TestCrossReplicaExclusivityAndRerun` checks that two concurrent claims never take one repository. |
| `internal/hook/hook_test.go` (23 tests) | Port and change | Event map tests. The expected reasons change to the EE reasons. |
| `internal/config/config_test.go` (15 tests) | Port the tests of kept functions | `TestDeriveGitHost`, `TestGheCloudEndpoint`, `TestMalformedIntegersFailFast`, `TestWebhookSecretRequired` |
| `internal/httpx/httpx_test.go` (5 tests) | Port as is | Add one case for the context deadline that bounds the total wait. |
| `internal/httpserver/httpserver_test.go` (1 test) | Port as is | `TestVerifySignature` for the webhook role |
| `internal/runner/runner_test.go` (5 tests) | Port 2 and change 1 | `TestMergeHostRulesAppendsToUserRules`, `TestStaticHostRulesUsernameLessBecomesToken`; `TestMergeHostRulesIgnoresInvalidUserJSON` becomes a refusal at the configuration load |
| `internal/queue/queue_test.go` (7 tests) | Port as SQL test vectors | Section 2.8.3 |
| `internal/acr/acr_test.go` (1 test) | Only with the ACR provider | — |
| `internal/app/e2e_test.go` (14 tests) | Port the fakes and the scenarios | End-to-end tests with the stub job image ([Section 13.1](13-testing-milestones.md)). The scenarios are: webhook to run, wrong signature, bot skipped by ID, check suite trigger, database history. |
| `charts/renovate-orchestrator/` | Drop the chart. Keep the patterns. | The chart guards with `fail` become `values.schema.json` (ADR-016). Keep the CNPG `-app` Secret key layout and the mount of only `ca.crt` with `sslmode=verify-full` (prototype:charts/renovate-orchestrator/values.yaml:L299-L323). The egress policy for public addresses with the private and NAT64-mapped ranges denied (prototype:charts/renovate-orchestrator/templates/networkpolicy.yaml:L26-L60) becomes the job profile `public443` (ADR-010). The Ingress for `/webhook` only becomes the HTTPRoute for `/webhook` only. Terraform owns the CNPG `Cluster` (ADR-020). |
| `Dockerfile` | Change | Keep the test stage gate (prototype:Dockerfile:L23-L25, L32-L34) and the static build with `-trimpath -ldflags="-s -w"` (L21). The server image contains no Renovate. The job image starts `FROM` the slim Renovate image (ADR-007). Drop the base `renovate/renovate:43-full` (L12, L27). The build stage also copies `api/`, the contract file that the binary embeds ([Section 7.4](07-api-reporting-events.md)). The test stage also copies `config.schema.json` ([Section 9.8](09-configuration.md)) and the other files that the tests read. |
| `docs/` (9 files, 5 of them in `docs/components/`) and `README.md` | Write again | Source text for the Plumbline documentation, in STE (`h3xinfra/docs/style/STYLE.md`). Keep the GitHub App registration steps with the Plumbline names. |
| `examples/values-ghe-aks.yaml` | Drop | AKS and ACR example |
| `.devcontainer/` | Do not port | Development environment; the owner decides |

### 2.8.5 mogenius parts under MIT

The mogenius operator is MIT, "Copyright (c) 2025 mogenius" (mog:LICENSE:L1-L3). Copy these parts from commit `b8be46c` (ADR-001):

| mogenius source | Item | Plumbline package | Milestone |
| --- | --- | --- | --- |
| `mog:src/internal/renovate/jobDefinitions.go:L356-L450` | Hardened Pod and container security context, and the per-field merge that keeps the defaults | `internal/jobpod` | M1 |
| `mog:src/webhook/renovateCheckbox.go:L9-L60` | Checkbox change detection through the HTML comment markers of Renovate | `internal/platform/github` | M1 |
| `mog:src/webhook/gitlab.go:L13-L40`, `mog:src/webhook/resolver.go:L170-L225` | GitLab payload types; the choice between token and HMAC headers; Standard Webhooks check | `internal/platform/gitlab`, `internal/webhook` | M7 |
| `mog:src/internal/parser/logParser.go` | Log parser for pull request activity and problems | `internal/ingest`, fallback only | M3 |

The Bitbucket types of mogenius are for Bitbucket Cloud (mog:src/webhook/bitbucket.go:L13-L25). Bitbucket Data Center needs new payload types in M7 (P3 §2.3).

Take these items as ideas only, with no code (r4 §6.1):

- The CEL rules.
- The policy guard rails.
- The threat vectors 1 to 8.
- The fairness rule.
- The orphan reset.
- The metric set.
- The structure of the personal data page.

The GitHub App JWT signer comes from the prototype, not from mogenius (ADR-001).

Each copied mogenius file must start with this header:

```go
// Derived from mogenius/renovate-operator, commit b8be46c,
// file <source path>. Copyright (c) 2025 mogenius. MIT License.
// See THIRD_PARTY_NOTICES.md.
```

### 2.8.6 `THIRD_PARTY_NOTICES.md`

The Plumbline repository must have a file `THIRD_PARTY_NOTICES.md` with these entries (ADR-018):

| Entry | Content |
| --- | --- |
| mogenius/renovate-operator | The full MIT text with "Copyright (c) 2025 mogenius"; the commit `b8be46c`; the list of copied files and their Plumbline paths |
| Mend Renovate CE/EE documentation | The MIT text of `renovate-ce-ee/LICENSE` with "Copyright 2020 Mend Ltd"; the files of `third_party/mend/` at commit `e0b0aba1cf7c` (Section 2.8.7); the generated code that derives from them |
| Renovate CLI | No entry for the server. The job image redistributes the AGPL-3.0 CLI without changes. It keeps the upstream license files and points `org.opencontainers.image.source` to the upstream source. |
| Owner prototype | No entry. The owner holds the copyright (OD-1). |
| Go dependencies | The license texts of the modules in `go.mod`, from a tool in CI |

This is a design rule, not legal advice.

### 2.8.7 Build inputs (ADR-028)

The build of Plumbline needs two inputs that the text of this specification does not contain. Both are deliverables of M0.

| Input | Place | Use |
| --- | --- | --- |
| The prototype `h3xcat/renovate-orchestrator` at commit `9a1b608` | The checkout of the owner. The owner gives it to the developers before the port starts. It does not become a part of the Plumbline repository. | The port of Section 2.8.3 and Section 2.8.4: the files to copy, the tests and the fakes. |
| The Mend files of `renovate-ce-ee` at commit `e0b0aba1cf7c` (MIT) | The directory `third_party/mend/` of the Plumbline repository | The generators of Section 2.7 and the conformance tests of [Section 7.11](07-api-reporting-events.md) read only these copies. |

The directory `third_party/mend/` holds these files:

- `openapi-enterprise.yaml`.
- `packages.graphql` and `repository-packages.graphql`.
- `package-api.md` and `events.md`.
- `LICENSE`, the MIT license text of Mend.
- `SOURCE`, with the commit and the SHA-256 of each file.

The SQL of [Section 3.3](03-data-model.md) and [Section 3.4](03-data-model.md) is complete without the prototype. The mogenius parts of Section 2.8.5 come from the mogenius repository at commit `b8be46c` (MIT).

Sources: OD-1; ADR-001, ADR-018, ADR-019, ADR-028, ADR-030, ADR-037; ADR-039; r4 §3.1, §6.1, §6.2; P3 §2.3; prototype:go.mod:L1-L13; prototype:internal/store/store.go; prototype:internal/pgqueue/pgqueue.go; prototype:internal/hook/hook.go; prototype:internal/ghapp/ghapp.go; prototype:internal/httpserver/httpserver.go; prototype:internal/config/config.go; prototype:internal/runner/runner.go; prototype:internal/acr/acr.go:L38-L41; prototype:internal/app/e2e_test.go; prototype:Dockerfile; prototype:charts/renovate-orchestrator/; mog:LICENSE:L1-L3; mog:src/internal/renovate/jobDefinitions.go:L356-L450; mog:src/webhook/; renovate-ce-ee/LICENSE:L1-L3; renovate-ce-ee/docs/graphql/.
