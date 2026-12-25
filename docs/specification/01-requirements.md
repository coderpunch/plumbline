# 1. Requirements

[Contents](README.md) | Next: [Section 2](02-architecture.md)

This section gives the requirements of Plumbline. Each requirement has one ID, one "must" statement, a trace, an owner section and a verification. The other sections give the details. [Appendix A](appendix-a-ee-parity.md) maps each EE feature row to its requirements.

## 1.1 Goals

On 2026-11-28, the owner asked for this product: "Create renovate orchestrator specs to essentially make scalable orchestrator of EE offering. Running in Kubernetes, with Kata MicroVM isolation, with dedicated cached registry." The owner chose the name Plumbline and added two statements (ctx):

1. The cache "should cache upstream packages, so that each repo does not cause renovate hit same endpoints multiple times, reducing the chances of hitting rate limits".
2. "I want all the features of EE."

The goals of Plumbline follow from the request:

| No. | Goal | Source | Main requirements |
| --- | --- | --- | --- |
| 1 | Plumbline offers each EE 15.12.0 feature that does not need a Mend service (class A). For each class B feature, it offers an open substitute or a pass-through to Mend. | Owner statement 2; r1 §0.1; OD-4 | All FR areas; [Appendix A](appendix-a-ee-parity.md) |
| 2 | The depot keeps upstream package data and tool files for all jobs. Thus repeated upstream requests and rate-limit hits go down. | Owner statement 1; ADR-009 | `FR-DEPOT`, `FR-GOV`, `NFR-RATE` |
| 3 | Plumbline runs on Kubernetes (k3s on h3xinfra) and follows the GitOps and Terraform rules of the cluster. | Request; ADR-020 | `FR-OPS`, `NFR-GITOPS` |
| 4 | Each Renovate run has its own Kata microVM. | Request; ADR-006 | `FR-EXEC`, `NFR-ISO` |
| 5 | The control plane scales past the 8 repositories of coderpunch without a design change. | Request ("scalable"); P1 §8.3 | `NFR-SCALE`, `NFR-HA` |
| 6 | Plumbline fixes three problems of Mend Renovate Cloud for coderpunch: daily runs only, automerge windows without a run, and a Mend secret that disappeared. | ctx; Renovate spec Section 10.3 | FR-SCHED-012, FR-HOOK-005, FR-JOBCFG-009 |
| 7 | One owner can run Plumbline with plain automation. The owner deploys each change. | ctx | `NFR-OPS` |
| 8 | Plumbline obeys the Renovate brand rule and the licenses of its sources. | ctx; ADR-018; ADR-019 | `NFR-BRAND`, `NFR-LIC` |

Sources: ctx (request, owner statements, observed problems); r1 §0.1; OD-4; ADR-006, ADR-009, ADR-018, ADR-019, ADR-020; P1 §8.3; Renovate spec Section 10.3.

## 1.2 Actors

The actors of Plumbline are:

| Actor | What it is | Interfaces with Plumbline | Secrets and credentials |
| --- | --- | --- | --- |
| The owner | The person who owns and runs h3xinfra and the coderpunch repositories. The Plumbline role is `admin`. | Git (`h3xinfra-apps`, `h3xinfra-private`), Terraform, Argo CD, the Web UI and the extension API | A Keycloak account in the group `k8s-admins`. The owner puts the GitHub App key and the optional Mend key into Secrets. |
| Repository user | A GitHub user with access to repositories of an installation | Pull requests, the Dependency Dashboard issue and the Web UI (RBAC) | GitHub sign-in, or OIDC sign-in with a linked GitHub login |
| EE API client | Automation that calls the EE REST API or the GraphQL Package API | `/api`, `/system` and the GraphQL paths | Server API secret, platform token (RBAC) or Plumbline API key |
| GitHub | The platform: GitHub.com from M1, GitHub Enterprise Server from M7 (OD-2) | Webhooks to `plumbline-webhook`. REST and GraphQL calls from the controller, the API and the jobs. | Webhook secret, App JWT and installation tokens |
| Job VM | One Kata microVM that runs one Renovate CLI run for one repository | Job API, `depot-kv`, `depot-http`, GitHub and the upstream hosts | Job token for one repository, job API token, Valkey user and tenant host rules |
| Upstream hosts | Registries, tool download hosts and the OSV data | Lookups from job VMs. Mirror requests from `depot-http`. | Tenant host rules in the job. `depot-http` is anonymous. |
| Mend Merge Confidence API | An optional external service (OD-4) | Requests from the proxy in `depot-http` only | The Mend key of the owner |
| Cluster services | Keycloak, Envoy Gateway, CNPG, Sealed Secrets, Argo CD, Prometheus, Alertmanager and Loki | OIDC, routes, the database, Secrets, deployment, metrics, alerts and logs | [Section 12](12-h3xinfra-deployment.md) specifies them. |

Sources: ctx (environment); OD-2; OD-4; ADR-008, ADR-012, ADR-013; design.md Part B, Part C.2.

## 1.3 Functional requirements

Each table row is one requirement. The columns are:

- **ID.** `FR-<AREA>-nnn`. Only this section defines FR IDs.
- **Requirement.** One statement with "must". The word "can" marks an option.
- **Trace.** The sources that the row fulfils:
  - EE rows (EE-nnn) and open EE behaviors (U-nn).
  - Decisions (ADR-nnn), owner decisions (OD-n) and owner questions (Qn).
  - R1 to R10: the requirements of Renovate spec Section 10.4.
  - Keys of the design evidence (README).
- **Owner.** The section that specifies the details.
- **Verification.** A test of r3 §7 (T1 to T14) or of P3 §10.6 (V1 to V3, D1 to D4). Otherwise the test level of [Section 13.1](13-testing-milestones.md): unit, integration, conformance, end-to-end, measurement or inspection. [Section 13.3](13-testing-milestones.md) gives the acceptance criterion. Its requirement matrix (Section 13.3.4) gives the test IDs of each requirement. A test ID of Section 13 has the level of its family (Section 13.1.1).

An "initial" value is a start value to tune. A "target" value has no measurement yet.

### 1.3.1 Platforms and connection

GitHub.com comes first, behind an adapter interface. The other EE platforms follow in M7 (OD-2).

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-PLAT-001 | Plumbline must reach each platform through one adapter interface for discovery, webhook checks, event mapping, job tokens, RBAC lookups and webhook reconcile. | EE-001, ADR-017, OD-2 | [Section 4.1](04-discovery-scheduling.md) | Section 13 (unit) |
| FR-PLAT-002 | Plumbline must support GitHub.com from milestone M1. | EE-001, OD-2 | Section 4.1 | Section 13 (end-to-end) |
| FR-PLAT-003 | Plumbline must support GitHub Enterprise Server, GitLab and Bitbucket Data Center in milestone M7. | EE-001, EE-008, EE-009, OD-2, ADR-017 | Section 4.1 | Section 13 (end-to-end) |
| FR-PLAT-004 | Plumbline must take the platform type and the API endpoint from settings and stop at start if the endpoint does not end with `/`. | EE-002 | Section 4.1 | Section 13 (unit) |
| FR-PLAT-005 | Only `plumbline-controller` must read the GitHub App ID and the private key, and it reads the key from a mounted file. | EE-003, ADR-008, ADR-013 | [Section 5.5](05-execution.md) | Section 13 (integration) |
| FR-PLAT-006 | The GitHub App must have the permissions of Renovate spec Section 5.3, the events of EE-004 and a name without the word `renovate`. | EE-004, R2, R3, ADR-019 | Section 5.5 | Section 13 (end-to-end) |
| FR-PLAT-007 | The controller must get the bot user ID for `gitAuthor` through the authenticated App API, never through an unauthenticated call. | EE-005 | Section 4.1 | Section 13 (unit) |
| FR-PLAT-008 | On GitHub Enterprise Server, each job must get the pagination link rewrite and a github.com token for changelogs. | EE-006, EE-007, OD-2 | Section 4.1 | Section 13 (end-to-end) |
| FR-PLAT-009 | On GitLab and Bitbucket Data Center, the controller must add, check and repair the repository webhooks at each App Sync. | EE-010 | [Section 4.2](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-PLAT-010 | The Plumbline roles must send the user agent `plumbline/<version>`, and the CLI keeps its default user agent. | EE-011, ADR-019 | Section 4.1 | Section 13 (unit) |
| FR-PLAT-011 | All roles and jobs must accept `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, and jobs accept the CLI option `enableHttp2`. | EE-012 | [Section 6.8](06-depot.md) | Section 13 (integration) |
| FR-PLAT-012 | On GitLab and Bitbucket Data Center, each job must get a short-lived token for its one project by default; the bot user token is an explicit setting. | ADR-017, ADR-032, OD-2 | Section 4.1 | Section 13 (end-to-end) |

### 1.3.2 App Sync and repository discovery

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-DISC-001 | App Sync must store each organization and repository of all GitHub App installations with the fields of the EE organization and repository records. | EE-014, EE-020, EE-021 | Section 4.2 | Section 13 (integration) |
| FR-DISC-002 | The controller leader must run App Sync on a cron setting with the EE default `0 0,4,8,12,16,20 * * *`. | EE-015, ADR-005 | Section 4.2 | Section 13 (unit) |
| FR-DISC-003 | The controller must run the start-up sync and the start-up enqueue only at the first lease take after a process start. | EE-016, EE-019, ADR-005 | Section 4.2 | Section 13 (integration) |
| FR-DISC-004 | App Sync must offer the modes `bulk` (default) and `batch`, with a batch size setting whose default is one installation for each task. | EE-017, U-41 | Section 4.2 | Section 13 (unit) |
| FR-DISC-005 | Plumbline must accept the repository filter as a YAML list in the `autodiscoverFilter` syntax and enqueue no job for an excluded repository. | EE-018 | [Section 4.3](04-discovery-scheduling.md) | Section 13 (unit) |
| FR-DISC-006 | Plumbline must accept one fork setting, `forkProcessing`, with the EE values, and stop at start on any other value. | EE-022, U-37 | Section 4.3 | Section 13 (unit) |
| FR-DISC-007 | A suspension must delete the `pending` jobs of the organization and stop its schedules; an unsuspend enqueues one `unsuspend` job for each enabled repository. | EE-023, U-11 | Section 4.3 | Section 13 (integration) |
| FR-DISC-008 | Plumbline must use `installed` for a new installation, `repositories-added` for the webhook and `repositories-added-sync` for a repository that App Sync finds. | EE-033, U-12 | Section 4.2 | Section 13 (unit) |

### 1.3.3 Schedulers, job reasons and priorities

The EE defaults stay the product defaults. The coderpunch values run COLD each hour, as R7 needs (ADR-021).

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-SCHED-001 | The controller must run the HOT, COLD, CAPPED and ALL schedulers with the EE status selection and the EE default crons. | EE-024 to EE-027, U-07 | [Section 4.4](04-discovery-scheduling.md) | Section 13 (unit) |
| FR-SCHED-002 | The ALL scheduler must also select `disabled` repositories, and HOT selects repositories with the internal status `new`. | EE-024, EE-027, U-06, U-07 | Section 4.4 | Section 13 (unit) |
| FR-SCHED-003 | Each scheduler must accept `off`, `always` or a cron; `always` enqueues again when the job ends, at least 5 min after the last start. | EE-028, U-05 | Section 4.4 | Section 13 (unit) |
| FR-SCHED-004 | The cron parser must accept 5-field expressions with day of week 0 to 7 and refuse each croner extension that it does not support. | EE-029, ADR-002 | Section 4.4 | Section 13 (unit) |
| FR-SCHED-005 | Plumbline must evaluate all schedules in one time zone setting with the default `UTC`. | EE-029, U-04 | Section 4.4 | Section 13 (unit) |
| FR-SCHED-006 | Each scheduler fire must enqueue its repositories in random order with `not_before` = fire time plus a random spread (initial 10 min). | EE-030, ADR-004 | Section 4.4 | Section 13 (integration) |
| FR-SCHED-007 | `GET /system/v1/status` must report each scheduler as `CronMeta` with `cron` and `lastScheduling` in UTC. | EE-031 | Section 4.4 | Section 13 (conformance) |
| FR-SCHED-008 | Each cron fire must run as one task with one unique `scheduler_fire` record; a new leader replays a missed fire one time only. | EE-032, ADR-005 | Section 4.4 | Section 13 (integration) |
| FR-SCHED-009 | Plumbline must accept all 23 EE job reasons and give each job the reason that [Section 4.6](04-discovery-scheduling.md) specifies. | EE-033 | Section 4.6 | Section 13 (conformance) |
| FR-SCHED-010 | The dispatcher must order jobs by the priority table of ADR-021: a higher number runs first, and a setting can change each number. | EE-034, U-01, U-02, ADR-021 | Section 4.6 | Section 13 (unit) |
| FR-SCHED-011 | The queue metrics must group jobs into `schedule-all`, `schedule-hot`, `schedule-cold`, `schedule-capped` and `requested`. | EE-035 | Section 4.6 | Section 13 (unit) |
| FR-SCHED-012 | Repository rules must allow a schedule override for each organization and repository, for example an hourly COLD run. | EE-025, R7, ADR-016 | Section 4.4 | Section 13 (integration) |

### 1.3.4 Webhooks

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-HOOK-001 | `plumbline-webhook` must serve `POST /webhook` as the only role that the internet can reach, with its own Deployment and route. | EE-036, ADR-013 | [Section 4.5](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-HOOK-002 | `plumbline-webhook` must check the HMAC signature, ignore a repeated delivery ID, refuse a body above 25 MiB and answer `202` after the inbox insert of the raw body. | EE-038, ADR-013, ADR-029 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-003 | Plumbline must have no default webhook secret and no signature skip switch outside a development build. | EE-038, r1 §4 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-004 | `plumbline-api` must map each inbox event to a job reason with the GitHub event map of Section 4.5. | EE-037, U-03, ADR-021 | Section 4.5 | Section 13 (integration) |
| FR-HOOK-005 | The event map must give `automerge` for a passed check only on a branch whose last report has `automerge: true`. | EE-037, ADR-021 | Section 4.5 | Section 13 (integration) |
| FR-HOOK-006 | The event map must treat `master`, `main`, `develop`, the configured extra names and the base branches of the last report as base branches. | EE-039 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-007 | The event map must treat `renovate/`, the configured extra prefixes and the `branchPrefix` of the last report as bot branch prefixes. | EE-040 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-008 | For a repository whose last status is `disabled`, the event map must apply the setting `minimal` (default) or `full`. | EE-041 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-009 | Plumbline must ignore each webhook for a repository that is absent from the database or not enabled. | EE-042, U-42 | Section 4.5 | Section 13 (unit) |
| FR-HOOK-010 | Plumbline must show the time of the last valid webhook in the status and as a metric, with an alert rule on it. | EE-043 | Section 4.5 | Section 13 (integration) |
| FR-HOOK-011 | A webhook entry must get `not_before` = receive time plus a debounce (initial 10 s). Thus a burst of events gives one run. | ADR-004 | Section 4.5 | Section 13 (integration) |
| FR-HOOK-012 | After an intake outage, App Sync must list the failed App webhook deliveries and ask GitHub to deliver them again. | P1 §4.1 | [Section 4.2](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-HOOK-013 | A push whose payload has no complete file list must give a `main-commit` job. | EE-037, ADR-021 | Section 4.5 | Section 13 (unit) |

### 1.3.5 Job queue, task queue and worker queues

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-QUEUE-001 | The job queue must hold at most one `pending` and one active entry for each repository; a trigger raises the priority of the `pending` entry. | EE-044, ADR-004 | [Section 4.7](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-QUEUE-002 | A trigger during a run must create or update exactly one follow-up `pending` entry for that repository. | ADR-004 | Section 4.7 | Section 13 (integration) |
| FR-QUEUE-003 | An enqueue must run as one upsert and return `inserted` with `201`, or `updated` or `unchanged` with `200`. | EE-045 | Section 4.7 | Section 13 (conformance) |
| FR-QUEUE-004 | The job record must carry the EE `Job` fields; `lastAlive` is the time of the newest stdout chunk, and `attempts` counts claims. | EE-046, U-14 | Section 4.7 | Section 13 (conformance) |
| FR-QUEUE-005 | The queue must merge the `checkedBranches` of all triggers of an entry and give the result to the job configuration. | EE-047 | Section 4.7 | Section 13 (integration) |
| FR-QUEUE-006 | The task queue must hold fan-out work with string IDs and name the executor role of each task. | EE-048, EE-096 | [Section 4.10](04-discovery-scheduling.md) | Section 13 (unit) |
| FR-QUEUE-007 | A purge must delete `pending` entries of removed, disabled or suspended repositories and write `purged` history rows; a suspend or a removal stops the active jobs as `cancelled`. | EE-049, U-17, ADR-026 | Section 4.7 | Section 13 (integration) |
| FR-QUEUE-008 | Worker queues must follow the EE rules for names, reserved names, `locked` and delete, and the queue list includes `main`. | EE-050, U-22 | [Section 4.8](04-discovery-scheduling.md) | Section 13 (conformance) |
| FR-QUEUE-009 | A queue delete must fail with `409` while the queue is locked, assigned, used by `pending` jobs or declared in the YAML file. | EE-126, U-21 | Section 4.8 | Section 13 (conformance) |
| FR-QUEUE-010 | Plumbline must resolve the effective queue at dequeue time: repository assignment, then organization assignment, then `main`. | EE-051, U-24 | Section 4.8 | Section 13 (unit) |
| FR-QUEUE-011 | Organization and repository queue assignments must follow the EE rules for queue names, `main`, clears and status codes. | EE-052, EE-053 | Section 4.8 | Section 13 (conformance) |
| FR-QUEUE-012 | API objects must show the effective queue with the EE rules for organizations, repositories, `pending` jobs and finished jobs. | EE-054 | Section 4.8 | Section 13 (conformance) |
| FR-QUEUE-013 | Queues and assignments that the YAML file declares must refuse an API change with `409` and the error code `declared-in-config` of [Section 7.2](07-api-reporting-events.md). | ADR-016 | Section 4.8 | Section 13 (conformance) |
| FR-QUEUE-014 | Each pool must list the queues that it serves, with `all` as the wildcard; the dispatcher claims only jobs of those queues. | EE-055, EE-056, ADR-004 | Section 4.8 | Section 13 (integration) |
| FR-QUEUE-015 | Plumbline must raise an alert when a queue has `pending` jobs and no pool serves it. | EE-057 | Section 4.8 | Section 13 (integration) |

### 1.3.6 Dispatcher

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-DISP-001 | Only the controller leader must claim jobs, each claim in one transaction with `FOR UPDATE SKIP LOCKED` and the leader epoch check. | EE-059, ADR-004, ADR-005 | [Section 4.9](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-DISP-002 | An enqueue must wake the dispatcher through `NOTIFY plumbline_jobs`, with a 5 s poll as the fallback. | EE-059, ADR-004 | Section 4.9 | Section 13 (integration) |
| FR-DISP-003 | The dispatcher must claim in this order: priority, then tenant round robin, then organization round robin, then age. | U-23 | Section 4.9 | Section 13 (unit) |
| FR-DISP-004 | The dispatcher must keep the job count within the cluster cap, the pool cap and the tenant cap, and the starts within the start rate. | EE-090, ADR-006, Q16 | Section 4.9 | Section 13 (integration) |
| FR-DISP-005 | The cluster cap must be the minimum of its setting and the ready Kata nodes times the per-node cap, with topology spread `maxSkew: 1` and `DoNotSchedule`. | ADR-006, Q16 | [Section 5.12](05-execution.md) | Section 13 (integration) |
| FR-DISP-006 | The dispatcher must refuse a pool image whose CLI version label the controller does not support. | EE-061, U-38 | [Section 5.3](05-execution.md) | Section 13 (unit) |
| FR-DISP-007 | The controller must revoke the token and requeue the job if the Pod does not start within `maxPending` (initial 300 s). | ADR-006, ADR-008 | [Section 5.10](05-execution.md) | Section 13 (integration) |

### 1.3.7 Job runs in Kata microVMs

There is no EE Worker process. The controller starts one Kata Pod for each run (ADR-006). Thus many Worker rows of EE become substitutes.

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-EXEC-001 | The controller must run each repository run as one bare Pod with `runtimeClassName: kata-ci`, `restartPolicy: Never` and `activeDeadlineSeconds`. | EE-058, EE-065, ADR-006 | [Section 5.1](05-execution.md) | Section 13 (integration) |
| FR-EXEC-002 | The controller must name the Pod and Secret `plumbline-job-<jobId>`, give the Secret an ownerReference to the Pod and adopt Pods by label after a restart. | ADR-006, U-14 | [Section 5.2](05-execution.md) | Section 13 (integration) |
| FR-EXEC-003 | Plumbline must keep no idle job VM: each VM runs one job and stops. | EE-059, EE-066, U-16 | Section 5.1 | Section 13 (integration) |
| FR-EXEC-004 | The controller must write the job input into the Secret `plumbline-job-<jobId>`: `config.json`, the `env` file, the job API token and the job API URL. | EE-062, U-13 | Section 5.2 | Section 13 (integration) |
| FR-EXEC-005 | A job must return its results only through job API uploads and its Pod status. | EE-063, EE-112, U-13 | [Section 5.9](05-execution.md) | Section 13 (integration) |
| FR-EXEC-006 | Each job must reach the job API with its own token over TLS; no job VM holds a secret that another job can use. | EE-060, EE-209, ADR-008 | Section 5.5 | Section 13 (integration) |
| FR-EXEC-007 | The controller must mint each job token with `repositories: ["<repo>"]` and the permission list of Renovate spec Section 5.3. | ADR-008 | Section 5.5 | T13 |
| FR-EXEC-008 | The controller must revoke each job token at the Pod end, on cancel, after `maxPending`, on node loss and before each requeue. | ADR-008 | Section 5.5 | T14 |
| FR-EXEC-009 | The job token must exist only in the job Secret, never in PostgreSQL. | ADR-008 | Section 5.5 | Section 13 (integration) |
| FR-EXEC-010 | The job image must add the wrapper and `RENOVATE_X_EXEC_GPID_HANDLE=true` to the slim Renovate image; the wrapper adds the internal CA at run time; a pool can select the full image. | EE-071, EE-072, ADR-007, ADR-027 | Section 5.3 | Section 13 (integration) |
| FR-EXEC-011 | Each Plumbline release must pin one CLI version equal to the `RENOVATE_VERSION` of CI and report it as `renovateVersion`; a pool can pin another digest. | EE-073, R8, ADR-007 | Section 5.3 | Section 13 (integration) |
| FR-EXEC-012 | The controller must watch the job Pod instead of a Worker health endpoint and export the resource use of each job. | EE-074, EE-200 | Section 5.1 | Section 13 (integration) |
| FR-EXEC-013 | The wrapper must wait for IPv6 DAD, get the repository cache, run `renovate`, record disk use and upload the log and the report. | ADR-006 | Section 5.3 | T7 |
| FR-EXEC-014 | The wrapper must log a warning for each device above the disk threshold (default 70, `0` is off) and report disk use as a metric. | EE-068, U-52 | Section 5.3 | Section 13 (integration) |
| FR-EXEC-015 | `activeDeadlineSeconds` must limit each job to at most 3000 s (50 min), because one installation token lives one hour. | EE-064, Q9, ADR-008 | [Section 5.6](05-execution.md) | T3, T9 |
| FR-EXEC-016 | The controller must delete the Pod, its Secret and its disks after each job; thus Plumbline needs no file cleanup setting. | EE-067, U-47 | Section 5.1 | Section 13 (integration) |
| FR-EXEC-017 | The wrapper must handle `SIGTERM` with a partial log upload and the exit code 143. | EE-069, U-15 | Section 5.10 | T3 |
| FR-EXEC-018 | A controller rollout must never stop a job, and a node drain ends the job and puts it back in the queue. | EE-069, U-15 | Section 5.10 | Section 13 (integration) |
| FR-EXEC-019 | The controller must retry a job one time after an infrastructure failure, with the old priority, and alert after two such failures in a row. | EE-075, U-14, ADR-022 | Section 5.10 | Section 13 (integration) |
| FR-EXEC-020 | Plumbline must map each job end to one value of a closed `outcome` enum, one EE `TerminationSummary` and one repository status, as ADR-022 states. | EE-076 to EE-081, U-08, U-09, ADR-022 | Section 5.9 | T2, T3, T4 |
| FR-EXEC-021 | The EE API must show the internal status `new` as `unknown` and the internal status `kernel-out-of-memory` as `resource-limit`. | EE-080, U-07 | Section 5.9 | Section 13 (conformance) |
| FR-EXEC-022 | Every role and every job must run with `readOnlyRootFilesystem: true`; each job gets a writable ext4 work disk. | EE-212 | Section 5.2 | T12 |
| FR-EXEC-023 | The job `env` file must give `NODE_OPTIONS` and `RENOVATE_NODE_OPTIONS` to the CLI. | EE-070 | [Section 5.4](05-execution.md) | Section 13 (unit) |
| FR-EXEC-024 | The wrapper must upload the debug `LOG_FILE`, with `LOG_CONTEXT` = job ID and the key `<org>/<repo>/<YYYYMMDD_HHmmss UTC>_<logContext>.log`. | EE-097, U-27, ADR-023 | [Section 5.11](05-execution.md) | T10 |
| FR-EXEC-025 | The controller must store job stdout as zstd chunks within approximately 1 s, after it replaces the exact bytes of the job secrets. | ADR-023 | Section 5.11 | Section 13 (integration) |
| FR-EXEC-026 | The extension API must offer a job cancel that revokes the token, deletes the Pod and gives the outcome `cancelled` (EE `purged`). | ADR-022 | Section 5.10 | Section 13 (integration) |

### 1.3.8 Job configuration

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-JOBCFG-001 | The controller must write the fixed keys of Section 5.4 into `config.json`, and no configuration layer can change them. | EE-229, EE-232, ADR-016 | Section 5.4 | Section 13 (unit) |
| FR-JOBCFG-002 | Plumbline must accept Renovate admin configuration as JSON-compatible data at pool, tenant and rule level, never as a `config.js` file. | EE-228, ADR-016 | Section 5.4 | Section 13 (unit) |
| FR-JOBCFG-003 | Plumbline must accept the global-only options that allow commands or scripts only in pool configuration, and check this list at each CLI update. | EE-236, ADR-016 | Section 5.4 | Section 13 (unit) |
| FR-JOBCFG-004 | The job `env` file must contain only allowlisted names, for example `RENOVATE_X_*`, `PIP_INDEX_URL` and `URL_REPLACE_<n>_FROM`. | EE-006, EE-229, EE-231, ADR-007 | Section 5.4 | Section 13 (unit) |
| FR-JOBCFG-005 | Plumbline must give an `npmrc` value from a Secret to the job configuration. | EE-230 | Section 5.4 | Section 13 (integration) |
| FR-JOBCFG-006 | Plumbline must give a `privateKey` from a Secret to the job configuration only if the owner configures `encrypted` values. | EE-237, ADR-008 | [Section 11.3](11-security.md) | Section 13 (integration) |
| FR-JOBCFG-007 | Jobs must resolve presets, for example `github>mend/herodevs-replacements:all`, through normal CLI preset resolution with host rules from Secrets. | EE-222 | Section 5.4 | Section 13 (end-to-end) |
| FR-JOBCFG-008 | Plumbline must offer no switch that turns off TLS verification; the CA that each job gets at run time covers the internal hosts. | EE-208, EE-235, ADR-027 | [Section 11.8](11-security.md) | Section 13 (unit) |
| FR-JOBCFG-009 | The job configuration must carry the tenant host rules (Phase 1: a read-only GHCR token); a Docker Hub token needs a measurement that shows `429`. | R5, R6, Q8, ADR-008 | Section 5.5 | Section 13 (integration) |
| FR-JOBCFG-010 | The job configuration must set an own `prFooter` and the bot identity as `gitAuthor`. | R1, ADR-019 | Section 5.4 | Section 13 (unit) |
| FR-JOBCFG-011 | Presets in another private repository must use a second token with only `contents: read` in a URL-prefix host rule. | ADR-008 | Section 5.5 | T13 |

### 1.3.9 Depot cache

The depot has three layers: `depot-kv` (L1), `depot-http` (L2) and `depot-state` (L3) (ADR-009).

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-DEPOT-001 | `depot-kv` must serve the Renovate package cache over TLS with one key prefix `plb:<tenant>:` for each trust domain. | EE-234, ADR-009 | [Section 6.2](06-depot.md) | Section 13 (integration) |
| FR-DEPOT-002 | The controller must create one Valkey ACL user for each job at dispatch and delete it at the job end. | ADR-009 | [Section 6.3](06-depot.md) | V1 |
| FR-DEPOT-003 | The ACL user must be read-only for each repository that a rule marks untrusted and for each pool that allows commands. | ADR-009, Q6 | Section 6.3 | V3 |
| FR-DEPOT-004 | `depot-state` must keep two generations of each repository cache and give them to a job only through the job API and its token. | EE-233, U-48, ADR-009 | Section 6.2 | Section 13 (integration) |
| FR-DEPOT-005 | An empty or failed repository cache upload must never replace a stored copy; the wrapper uploads only after exit code 0 or `Repository finished`. | ADR-006, ADR-009 | Section 6.2 | Section 13 (integration) |
| FR-DEPOT-006 | `depot-http` must serve allowlisted upstream files in mirror mode `/m/<host>/<path>`, with single flight for each key in each replica. | ADR-009 | [Section 6.6](06-depot.md) | D1, D2 |
| FR-DEPOT-007 | `depot-http` must follow redirects only to allowlisted targets and store the body under the original URL. | ADR-009 | Section 6.6 | D1 |
| FR-DEPOT-008 | `depot-http` must never store a response to a request with `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token`. | ADR-009 | Section 6.6 | D4 |
| FR-DEPOT-009 | `depot-http` must apply its token bucket and its concurrency cap for each host to misses only. | ADR-009 | Section 6.6 | D3 |
| FR-DEPOT-010 | `depot-http` must keep negative entries for `404` and `410` for 5 min and use the TTL classes of [Section 6.5](06-depot.md). | ADR-009 | Section 6.5 | Section 13 (unit) |
| FR-DEPOT-011 | `depot-http` must offer a delete of cache entries for one URL or one host on its admin port. | ADR-009 | Section 6.6 | Section 13 (integration) |
| FR-DEPOT-012 | The controller must pause dispatch while `depot-http` is down. | ADR-009 | [Section 6.9](06-depot.md) | Section 13 (integration) |
| FR-DEPOT-013 | `depot-http` must export metrics by host and result, and each job reports its upstream request counts by host. | ADR-009 | [Section 6.10](06-depot.md) | Section 13 (measurement) |
| FR-DEPOT-014 | Each job must set `cachePrivatePackages: true` only inside one trust domain, with `cacheHardTtlMinutes: 10080`. | ADR-009 | Section 6.8 | Section 13 (unit) |

### 1.3.10 Fleet rate governance

Renovate limits requests only inside one process. N jobs give N times the load on a host (r2 §0). The controller thus sets limits for the fleet.

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-GOV-001 | For each job, the controller must set `concurrentRequestLimit` for `api.github.com` to max(1, min(16, floor(B / active jobs of the installation))), with B initial 50. | ADR-009, r2 §4 | [Section 6.7](06-depot.md) | Section 13 (unit) |
| FR-GOV-002 | The controller must divide a fleet budget of `maxRequestsPerSecond` into values for each job ([Section 6.7](06-depot.md)). It writes integer values until the fractional test SP-19 of Section 13.2 passes. Then it writes `budget / N` without a floor. The budgets apply to hosts with a limit for each IP address: initial 8 for `rubygems.org`, 1 for the crates.io API scope `https://crates.io/api/`. | ADR-009, r2 §4 | Section 6.7 | Section 13 (unit) |
| FR-GOV-003 | At dispatch, the controller must read `GET /rate_limit` if the snapshot of the organization is older than the stale-after setting (default 10 min). | EE-013, U-51 | Section 6.7 | Section 13 (integration) |
| FR-GOV-004 | The controller must hold dispatch for an installation while `core` or `graphql` has 10 % or less of its limit left; a switch gives EE behavior. | EE-013, ADR-009 | Section 6.7 | Section 13 (integration) |
| FR-GOV-005 | The controller must refresh the rate-limit snapshot after each job and store it for each organization. | EE-013, EE-155 | Section 6.7 | Section 13 (integration) |
| FR-GOV-006 | After a Valkey restart, the controller must start one job for each trust domain first, before more jobs of that domain. | ADR-009 | Section 6.7 | Section 13 (integration) |
| FR-GOV-007 | The controller must keep a content-creation counter for each installation against the GitHub limits of 80 for each minute and 500 for each hour. | ADR-009, r2 §4 | Section 6.7 | Section 13 (integration) |

The budgets of FR-GOV-002 are fleet budgets, not values for each job. The CLI option `maxRequestsPerSecond` has the type `integer`, but the Renovate documentation allows fractional values. Until a test shows that the CLI accepts a fractional value, each job gets at least 1. Thus the `crates.io` budget of 1 does not meet NFR-RATE-003 when more than one job runs. The test of fractional values, SP-19 of [Section 13.2](13-testing-milestones.md), decides the fix. The CLI also has its own interval for each process: 125 ms for `rubygems.org` and 1000 ms for `https://crates.io/api/`. A host rule can make an interval longer, not shorter.

### 1.3.11 EE REST API, extension API and job API

The REST API is wire-compatible with all 35 operations of the MIT OpenAPI file (OD-3). Plumbline names apply everywhere else.

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-API-001 | `plumbline-api` must serve all 35 operations of the MIT OpenAPI file with the same paths, methods, parameters, JSON shapes, status codes and authentication schemes. | EE-113 to EE-147, OD-3, ADR-011 | [Section 7.3](07-api-reporting-events.md) | Section 13 (conformance) |
| FR-API-002 | An OpenAPI conformance test must check each response of a seeded database against the schemas of the MIT OpenAPI file. | OD-3, ADR-011 | [Section 7.11](07-api-reporting-events.md) | Section 13 (conformance) |
| FR-API-003 | Each API group must have its own switch with the EE default `off`; the coderpunch values turn the switches on. | EE-104, ADR-011 | [Section 7.1](07-api-reporting-events.md) | Section 13 (unit) |
| FR-API-004 | The System switch must gate `GET /system/v1/jobs/logs/{jobId}`, and `latest` without a repository gives `400`. | EE-122, U-43 | Section 7.3 | Section 13 (conformance) |
| FR-API-005 | Each list operation must apply the EE `limit` rules and paginate with a `Link` header (`rel="next"`), `x-next-cursor` and an opaque cursor. | EE-105 | [Section 7.2](07-api-reporting-events.md) | Section 13 (conformance) |
| FR-API-006 | Error answers must use the EE `ErrorResponse` body; a `401` answer has no body. | EE-106 | Section 7.2 | Section 13 (conformance) |
| FR-API-007 | All API timestamps must be RFC 3339, and status and package times are in UTC. | EE-107 | Section 7.2 | Section 13 (conformance) |
| FR-API-008 | The router must accept an `orgRepo` with `/` characters and split it at `/-/`. | EE-108 | Section 7.2 | Section 13 (unit) |
| FR-API-009 | The REST API must change in an incompatible way only in a major version (SemVer); the Package API beta has its own rule. | EE-109 | Section 7.2 | Section 13 (inspection) |
| FR-API-010 | Each API response must carry the header `Plumbline-Version`; the header `Renovate-EE-Version` appears only in `ee` mode. | EE-110, ADR-011 | Section 7.2 | Section 13 (conformance) |
| FR-API-011 | `PLUMBLINE_API_COMPAT_MODE` must offer `strict` (default), which fixes the EE problems of r1 §4, and `ee`, which keeps them. | EE-145, OD-3, ADR-011 | Section 7.2 | Section 13 (conformance) |
| FR-API-012 | Responses can carry extension fields, but `EnqueuePackageJobsResponse` and `GraphqlResponse` must carry none. | ADR-011 | Section 7.2 | Section 13 (conformance) |
| FR-API-013 | `GET /system/v1/status` must return the full status from any replica, with `license: {}` and a `build` object. | EE-088, EE-119, U-20 | Section 7.3 | Section 13 (conformance) |
| FR-API-014 | The System operations for sync, purge, job add, task queue, job queue and logs must follow the EE contract. | EE-114, EE-115, EE-116, EE-120, EE-121, EE-122 | Section 7.3 | Section 13 (conformance) |
| FR-API-015 | The worker queue operations must follow the EE contract and also give `409` for a queue in use. | EE-123 to EE-130, U-21 | Section 7.3 | Section 13 (conformance) |
| FR-API-016 | The public job operations must enqueue with the reason `api-request`, return job logs and list jobs newest first. | EE-131, EE-132, EE-133 | Section 7.3 | Section 13 (conformance) |
| FR-API-017 | The operations with the tag `Reporting` must follow the EE contract for organizations, repositories, LibYears, rate limits, pull requests and dashboards. | EE-134, EE-138 to EE-147 | Section 7.3 | Section 13 (conformance) |
| FR-API-018 | `GET /api/v1/repos/{orgRepo}` must accept `limit` and ignore it, and the unused OpenAPI parameter `Sha` gets no meaning. | EE-146, U-46 | Section 7.3 | Section 13 (conformance) |
| FR-API-019 | `GET /metrics` must follow the EE contract on the API port when its switch is on; every role also serves metrics on port 9090. | EE-113, ADR-011 | Section 7.1 | Section 13 (conformance) |
| FR-API-020 | `plumbline-api` must serve the extension API under `/plumbline/v1/` with its own OpenAPI file. | ADR-011 | [Section 7.4](07-api-reporting-events.md) | Section 13 (conformance) |
| FR-API-021 | `plumbline-api` must serve the job API on a separate TLS port (8444) that only the namespace `plumbline-jobs` can reach. | EE-112, U-13, ADR-013 | [Section 7.5](07-api-reporting-events.md) | Section 13 (integration) |
| FR-API-022 | The job API must refuse an upload above its size cap and a token after the job end plus the grace period. | U-13, ADR-008 | Section 7.5 | Section 13 (integration) |
| FR-API-023 | `/livez` must show the process state; `/readyz` and `/health` show the database state and the schema version, with `/health` on the two public listeners. | EE-111, U-44, ADR-033 | [Section 7.10](07-api-reporting-events.md) | Section 13 (unit) |

### 1.3.12 Reports, logs and retention

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-RPT-001 | The ingest must take report data from the CLI report and the repository cache upload at job completion. | EE-063, EE-148 | [Section 7.6](07-api-reporting-events.md) | Section 13 (integration) |
| FR-RPT-002 | The ingest must store LibYears for each repository and compute organization and system LibYears as sums of repository values. | EE-149, U-28 | Section 7.6 | Section 13 (unit) |
| FR-RPT-003 | The ingest must update the aggregates at job completion; a repair task runs on the cron `20 * * * *` (default). | EE-150, U-49 | Section 7.6 | Section 13 (integration) |
| FR-RPT-004 | The organization report must carry the Enterprise fields, with `ignored` = closed bot pull requests without merge whose branch Renovate keeps as ignored. | EE-151, U-29 | Section 7.3 | Section 13 (conformance) |
| FR-RPT-005 | The repository stats must carry the Enterprise fields `status` and `pullRequestStats`. | EE-152 | Section 7.3 | Section 13 (conformance) |
| FR-RPT-006 | The pull request report must use the CLI report and the webhooks, and give `404` for an unknown repository in `strict` mode. | EE-145, EE-153 | Section 7.6 | Section 13 (conformance) |
| FR-RPT-007 | The ingest must build the dashboard model from the branch `result` and `prBlockedBy` of the report; a test compares it with the Dependency Dashboard issue. | EE-154 | Section 7.6 | Section 13 (end-to-end) |
| FR-RPT-008 | The rate-limit report must serve the stored snapshots, with `isStale` = older than the stale-after setting. | EE-139, EE-140, EE-155, U-51 | Section 7.3 | Section 13 (conformance) |
| FR-RPT-009 | The state and status filters must follow the EE rules for organizations, repositories and LibYears. | EE-082 | Section 7.3 | Section 13 (conformance) |
| FR-RPT-010 | `PostRunRepositoryInfo` must carry `isStale` = the last finished job is older than two intervals of the scheduler that selects the repository. | EE-083, U-10 | Section 7.4 | Section 13 (unit) |
| FR-RPT-011 | The organization report must count the repositories for each `RepositoryStatus` value. | EE-084 | Section 7.6 | Section 13 (conformance) |
| FR-RPT-012 | The ingest must redact secret patterns in artifact errors before it stores them. The wrapper in the VM already replaces the exact values of the job secrets. | EE-079 | Section 7.6 | Section 13 (unit) |
| FR-RPT-013 | Log answers must be JSON Lines; an absent or expired log gives `404` `LogsNotFound`, with the message `log expired` for an expired log. | EE-100, U-27 | Section 7.3 | Section 13 (conformance) |
| FR-RPT-014 | Plumbline must offer the log stores `postgres` (default), `s3` and `filesystem`, with the EE key layout in UTC. | EE-098, EE-099, U-26 | [Section 3.5](03-data-model.md) | Section 13 (integration) |
| FR-RPT-015 | The `filesystem` log store must have one writer or a ReadWriteMany volume. | EE-098 | Section 3.5 | Section 13 (integration) |
| FR-RPT-016 | The S3 log store credentials must stay in `plumbline-api` and never enter a job VM. | EE-099 | Section 3.5 | Section 13 (integration) |
| FR-RPT-017 | The controller must delete logs older than 30 days in every store and history rows older than 120 days, on the EE default crons. | EE-102, EE-103, U-26 | [Section 3.6](03-data-model.md) | Section 13 (integration) |

### 1.3.13 Package index and GraphQL Package API

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-PKG-001 | After each successful job of a pool with `packageIndex` on, the ingest must replace all index rows of that repository. | EE-156, U-30 | [Section 7.7](07-api-reporting-events.md) | Section 13 (integration) |
| FR-PKG-002 | The index must delete the rows of a removed repository, and it has no backfill of earlier scans by default. | EE-156, U-30 | Section 7.7 | Section 13 (integration) |
| FR-PKG-003 | The GraphQL endpoints must have the EE scopes: all organizations for the system path, the path organization, or one repository with `searchUsages` only. | EE-117, EE-135, EE-136, EE-157 | Section 7.7 | Section 13 (conformance) |
| FR-PKG-004 | The GraphQL server must implement `Query.searchPackages`, `Query.searchUsages` and `RepositoryQuery.searchUsages` from the MIT SDL files without change. | EE-158, EE-159, EE-160 | Section 7.7 | Section 13 (conformance) |
| FR-PKG-005 | Filters, result types and pagination must follow the EE rules, for example `__unknown__` for `registryUrl` and pages of live data. | EE-161, EE-162, EE-163 | Section 7.7 | Section 13 (conformance) |
| FR-PKG-006 | The GraphQL transport must follow the EE contract and add a depth limit (initial 10) and a cost limit (initial 10000 nodes). | EE-164 | Section 7.7 | Section 13 (conformance) |
| FR-PKG-007 | A package job trigger must match current usages, count each repository one time, answer `202` and enqueue `package-api-request` jobs (priority 25) through a task. | EE-118, EE-137, EE-165, U-31 | Section 7.7 | Section 13 (integration) |
| FR-PKG-008 | The Package API must follow the EE beta version rule: an incompatible change moves `v1beta1` to `v1beta2`. | EE-166 | Section 7.2 | Section 13 (inspection) |

### 1.3.14 Events

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-EVT-001 | The writer of each state change must write an `event_outbox` row in the same transaction. | U-25, ADR-015 | [Section 7.9](07-api-reporting-events.md) | Section 13 (integration) |
| FR-EVT-002 | The event publisher must run in `plumbline-api` under the lease `events` and deliver each event one or more times to the configured sink. | EE-194, U-25, ADR-015 | Section 7.9 | Section 13 (integration) |
| FR-EVT-003 | The `kafka` sink must accept only mapped producer keys, with the default topic `plumbline-events`. | EE-194, EE-195 | Section 7.9 | Section 13 (integration) |
| FR-EVT-004 | A sink outage or an absent topic must never stop or delay a job; the backlog keeps 7 days and counts drops. | EE-195, ADR-015 | Section 7.9 | Section 13 (integration) |
| FR-EVT-005 | The raw stream must carry each captured CLI stdout line at `info` or higher, with the key from the partition key candidates. | EE-196 | Section 7.9 | Section 13 (integration) |
| FR-EVT-006 | Each sink setting must accept `file://` and `base64://` values. | EE-197 | Section 7.9 | Section 13 (unit) |
| FR-EVT-007 | Typed events must carry `type`, `schemaVersion`, `time` and `jobId`, for the nine event types of Section 7.9. | U-25, ADR-015 | Section 7.9 | Section 13 (unit) |
| FR-EVT-008 | Job VMs must never reach an event sink. | ADR-015 | Section 7.9 | Section 13 (integration) |
| FR-EVT-009 | The sink setting must offer `none` (default), `log`, `http` with an HMAC signature, and `kafka`. | EE-194, ADR-015, Q17 | Section 7.9 | Section 13 (unit) |

### 1.3.15 API authentication and RBAC

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-AUTH-001 | Plumbline must read the server API secret from a file, refuse a value below 32 bytes or a public default and compare in constant time. | EE-167, ADR-012 | [Section 8.2](08-auth-rbac-ui.md) | Section 13 (unit) |
| FR-AUTH-002 | The API must accept the server API secret with and without the prefix `Bearer `. | EE-167, ADR-011 | Section 8.2 | Section 13 (conformance) |
| FR-AUTH-003 | `systemApiAllowedUser` must give System access to the listed platform users, and an OIDC group map can give the same role. | EE-168, ADR-012 | Section 8.2 | Section 13 (integration) |
| FR-AUTH-004 | `rbacBypassUser` must give `repo:write` and `org:write` on all items without System access; an empty list gives normal RBAC. | EE-169, U-32 | Section 8.2 | Section 13 (integration) |
| FR-AUTH-005 | RBAC must have its own switch (default off) and support GitHub from M3 and Bitbucket Data Center from M7. | EE-170, U-45 | Section 8.2 | Section 13 (integration) |
| FR-AUTH-006 | RBAC must take the highest permission of the user on the repository and on the organization, with the EE scopes and rule. | EE-171 | [Section 8.4](08-auth-rbac-ui.md) | Section 13 (unit) |
| FR-AUTH-007 | The GitHub permission map must follow EE, with `triage` = `repo:read` and a setting for the OpenAPI rule `repo:write`. | EE-172, U-33 | Section 8.4 | Section 13 (unit) |
| FR-AUTH-008 | The Bitbucket Data Center permission map must follow EE, with the lowest permission for a request on more than one repository. | EE-173 | Section 8.4 | Section 13 (unit) |
| FR-AUTH-009 | RBAC must accept the EE token types: GitHub fine-grained and classic personal access tokens, and Bitbucket HTTP tokens. | EE-174 | Section 8.2 | Section 13 (integration) |
| FR-AUTH-010 | Each API replica must cache RBAC scopes for 5 min and identities for 1 h, with the SHA-256 of the token as key. | EE-175, U-54 | Section 8.4 | Section 13 (unit) |
| FR-AUTH-011 | List operations must return only accessible items; for system LibYears, these are the organizations where the caller has `org:write`. | EE-134, EE-142, U-34, U-53 | Section 8.4 | Section 13 (conformance) |
| FR-AUTH-012 | The chart and the YAML file must offer each RBAC setting as a first-class value. | EE-176 | Section 8.4 | Section 13 (unit) |
| FR-AUTH-013 | Plumbline API keys must have the form `plb_<id>_<secret>`, with a stored hash, scopes, an expiry and an audit record. | ADR-012 | [Section 8.3](08-auth-rbac-ui.md) | Section 13 (unit) |

### 1.3.16 Web UI

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-UI-001 | `plumbline-api` must serve the Web UI under `/ui` as server-rendered pages. | EE-178, ADR-014, ADR-034 | [Section 8.6](08-auth-rbac-ui.md) | Section 13 (integration) |
| FR-UI-002 | The UI must call the API in process with the user identity, never with an admin secret. | EE-179, U-35 | Section 8.6 | Section 13 (integration) |
| FR-UI-003 | The UI must offer OIDC sign-in through Keycloak with PKCE and the native GitHub sign-in, and let an OIDC user link a GitHub login. | EE-180, ADR-012 | [Section 8.5](08-auth-rbac-ui.md) | Section 13 (end-to-end) |
| FR-UI-004 | UI sessions must live in PostgreSQL with a default lifetime of 12 h and with `HttpOnly`, `Secure` and `SameSite=Lax` cookies. | U-35, ADR-012 | Section 8.5 | Section 13 (integration) |
| FR-UI-005 | Gateway mode must replace the EE mode `noauth`: Plumbline verifies the forwarded ID token and never trusts a plain user header. | EE-181, ADR-012 | Section 8.5 | Section 13 (integration) |
| FR-UI-006 | The UI must map the Keycloak group `k8s-admins` to the role `admin`; other groups can map to `operator` or `viewer`. | EE-168, ADR-012 | Section 8.5 | Section 13 (integration) |
| FR-UI-007 | The UI must offer the EE screens: sign-in page, organization list, repository list, job history, `Run job`, log viewer and Dependency Dashboard tab. | EE-182 to EE-188 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-008 | The `Run job` action must use the reason `web-ui`; the `Create/Rebase` action gives the selected branches as `checkedBranches`. | EE-047, EE-186, EE-188 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-009 | The log viewer must also show a live view of an active job through server-sent events. | EE-187, ADR-014 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-010 | The UI must offer dark and light mode on all pages and keep the choice in the local storage of the browser. | EE-189 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-011 | The UI must link to the documentation of the pinned CLI version. | EE-190 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-012 | The UI must show only the organizations, repositories and job logs that RBAC allows for the user. | EE-191 | Section 8.6 | Section 13 (end-to-end) |
| FR-UI-013 | The UI must offer the EE UI settings under `PLUMBLINE_UI_*` names, for example the page size and the `Run job` switch. | EE-192 | Section 8.6 | Section 13 (unit) |
| FR-UI-014 | The UI must serve the probes `/readyz` and `/livez` behind a Service. | EE-193 | Section 8.6 | Section 13 (integration) |
| FR-UI-015 | The UI must use a strict CSP and CSRF tokens and load no script from a CDN. | ADR-014 | [Section 8.7](08-auth-rbac-ui.md) | Section 13 (end-to-end) |

### 1.3.17 Configuration

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-CFG-001 | Plumbline must read configuration in three layers, highest first: `PLUMBLINE_*` environment, one YAML file, then API-managed database objects. | ADR-016 | [Section 9.1](09-configuration.md) | Section 13 (unit) |
| FR-CFG-002 | Plumbline must stop at start on an unknown key or a wrong type in the YAML file or in the chart values. | EE-243, ADR-016 | [Section 9.2](09-configuration.md) | Section 13 (unit) |
| FR-CFG-003 | Each environment name must follow the rule that `MEND_RNV_<SUFFIX>` becomes `PLUMBLINE_<SUFFIX>`, and each secret comes from a `*_FILE` path. | ADR-011, ADR-016 | [Section 9.3](09-configuration.md) | Section 13 (unit) |
| FR-CFG-004 | Plumbline must read no `MEND_RNV_*` name; [Section 9.4](09-configuration.md) gives the name map for a manual migration. | OD-3, ADR-011 | Section 9.4 | Section 13 (unit) |
| FR-CFG-005 | Rules must use this order: exact rules win over glob rules; within the same kind, higher `precedence` wins, then the later rule in the file. The order applies to each job value of Section 9.2. | ADR-016 | Section 9.2 | Section 13 (unit) |
| FR-CFG-006 | A changed ConfigMap must cause a rolling restart through a checksum annotation; Plumbline has no hot reload. | ADR-016 | Section 9.1 | Section 13 (integration) |
| FR-CFG-007 | The product defaults must keep plain HTTP on, RBAC off, alternative avatars off and the pagination rewrite off. | U-45 | [Section 9.9](09-configuration.md) | Section 13 (unit) |
| FR-CFG-008 | Each pool must be a YAML entry with name, queues, size class, job image digest, admin configuration, depot access, `maxConcurrentJobs` and `packageIndex`. | EE-241, ADR-004 | Section 9.2 | Section 13 (unit) |

### 1.3.18 Operations, storage, TLS and release

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-OPS-001 | `plumbline-api` and `plumbline-webhook` must run as stateless replicas over PostgreSQL, and `plumbline-controller` as two replicas with one leader. | EE-085, ADR-013 | [Section 10.1](10-operations.md) | Section 13 (integration) |
| FR-OPS-002 | The leader must hold a PostgreSQL lease row with a fencing epoch (initial TTL 15 s, renewal 5 s) and check it in each write. | EE-086, U-18, ADR-005 | [Section 3.4](03-data-model.md) | Section 13 (integration) |
| FR-OPS-003 | All periodic tasks must run on the controller leader; the event publisher holds the API lease `events`. | EE-087, U-19 | Section 10.1 | Section 13 (integration) |
| FR-OPS-004 | Kubernetes Services must balance the replicas of each role, with `/webhook` as the only public route without OIDC. | EE-089, EE-177, Q15 | Section 10.1 | Section 13 (integration) |
| FR-OPS-005 | Plumbline must connect to PostgreSQL with the libpq `PG*` names and a CA file; an RDS IAM token provider can follow in M7. | EE-092, EE-093 | [Section 3.1](03-data-model.md) | Section 13 (integration) |
| FR-OPS-006 | The controller must apply forward-only, expand-and-contract migrations at start under an advisory lock; a binary refuses an older schema. | EE-094, U-39 | [Section 3.7](03-data-model.md) | Section 13 (integration) |
| FR-OPS-007 | PostgreSQL must hold all durable control state; Kubernetes holds only the Pod and the Secret of each active job. | EE-095, ADR-003 | [Section 3.2](03-data-model.md) | Section 13 (integration) |
| FR-OPS-008 | Plumbline must run only on Kubernetes with PostgreSQL; SQLite and Docker Compose are out of scope (Q1 default). | EE-091, EE-246, Q1 | Section 3.1 | Section 13 (inspection) |
| FR-OPS-009 | Component logs must be JSON lines on stdout, at `info` by default, with no debug mode that prints secrets. | EE-101, R10 | [Section 10.6](10-operations.md) | Section 13 (unit) |
| FR-OPS-010 | Every role must serve Go runtime metrics and Plumbline metrics on port 9090; the chart can add a ServiceMonitor. | EE-198, EE-199 | [Section 10.4](10-operations.md) | Section 13 (integration) |
| FR-OPS-011 | Plumbline must export the queue metrics with `plumbline_*` names and give recording rules for the EE names. | EE-201 to EE-205 | Section 10.4 | Section 13 (unit) |
| FR-OPS-012 | Plumbline must give the CPU, memory and disk use of each job instead of Worker runtime metrics; CPU and memory come from the kubelet series of the Pod through recording rules. | EE-200, ADR-031 | Section 10.4 | Section 13 (integration) |
| FR-OPS-013 | Each role must offer an HTTPS listener with the Go TLS subset of `ServerHttpsConfig` and refuse the options that only Node.js knows. | EE-206 | Section 11.8 | Section 13 (unit) |
| FR-OPS-014 | Each role must offer a switch that turns plain HTTP off. | EE-207 | Section 11.8 | Section 13 (unit) |
| FR-OPS-015 | Client TLS options must add CAs to the system list; `replaceSystemCAs` gives the EE behavior. | EE-208 | Section 11.8 | Section 13 (unit) |
| FR-OPS-016 | The job API must use TLS with the internal CA, and each job gets this CA at run time through its Secret. | EE-209, ADR-027 | Section 11.8 | Section 13 (integration) |
| FR-OPS-017 | The Web UI must offer TLS with a certificate file and a key file. | EE-210 | Section 11.8 | Section 13 (integration) |
| FR-OPS-018 | The documentation must give a TLS example with cert-manager. | EE-211 | Section 11.8 | Section 13 (inspection) |
| FR-OPS-019 | All Plumbline Pods must run as non-root with `RuntimeDefault` seccomp, no privilege escalation and all capabilities dropped. | EE-213 | [Section 11.4](11-security.md) | Section 13 (integration) |
| FR-OPS-020 | Plumbline must publish its own attested multi-arch server image and an amd64 job image that keeps the user 12021. | EE-238, EE-239, ADR-007 | [Section 10.9](10-operations.md) | Section 13 (integration) |
| FR-OPS-021 | The chart must have no shared PVC, pools in its values, own Secret names and index digests in its image pins. | EE-240, EE-241, EE-242, EE-244 | Section 10.9 | Section 13 (unit) |
| FR-OPS-022 | The chart must use rolling updates and network policies and have no PodDisruptionBudget; a ServiceMonitor is optional. | EE-244, ADR-020 | [Section 12.4](12-h3xinfra-deployment.md) | Section 13 (unit) |
| FR-OPS-023 | Plumbline must publish the chart as an OCI chart on GHCR, with the chart version equal to the application version. | EE-245 | Section 10.9 | Section 13 (inspection) |
| FR-OPS-024 | Plumbline versions must follow SemVer. | EE-247 | Section 10.9 | Section 13 (inspection) |
| FR-OPS-025 | An update must apply Terraform (controller, migrations) before the Argo CD application; an API one version behind works with the new schema. | ADR-020 | [Section 10.7](10-operations.md) | Section 13 (integration) |
| FR-OPS-026 | A new job image digest must run first in a canary pool with one repository and never through an automerge. | ADR-007 | Section 10.7 | Section 13 (inspection) |

### 1.3.19 Class B rows: substitutes and pass-through

The class B rows depend on Mend services (r1 §0.1). These rules apply:

- **Mend Remediate rows (EE-214 to EE-219).** An open substitute: an OSV `remediate` scheduler. The Q5 default is on, with the minimum severity `HIGH`. The severity values are those of Renovate and the GitHub advisories: `LOW`, `MODERATE`, `HIGH` and `CRITICAL`.
- **Merge Confidence (EE-223 to EE-227).** A pass-through to the Mend Merge Confidence API with the Mend key of the owner (OD-4). Plumbline has no own Merge Confidence algorithm.

The CLI reads the token of the `merge-confidence` host rule and sends it as `Authorization: Bearer <token>`. The CLI keeps each result for 60 min in its package cache, with a key from the token hash and the URL. Thus the jobs of one trust domain share the results through `depot-kv`. Merge Confidence stays off for coderpunch until the owner adds a Mend key (OD-4).

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| FR-SUB-001 | `plumbline-api` must download the OSV database through `depot-http` each hour and match new advisories by ecosystem and name against the package index. | EE-214, EE-215, U-40 | [Section 4.11](04-discovery-scheduling.md) | Section 13 (integration) |
| FR-SUB-002 | Each match must enqueue the repository with the reason `remediate` (priority 85); the CLI then selects the fix version with `osvVulnerabilityAlerts`. | EE-214, EE-220, ADR-021 | Section 4.11 | Section 13 (end-to-end) |
| FR-SUB-003 | Each `remediate` job must get the security preset of the organization as the highest configuration layer. | EE-216 | Section 4.11 | Section 13 (unit) |
| FR-SUB-004 | An organization policy must set the minimum severity (`LOW`, `MODERATE`, `HIGH` or `CRITICAL`; default `HIGH`, Q5); Plumbline reads no `.whitesource` file. | EE-217, Q5 | Section 4.11 | Section 13 (unit) |
| FR-SUB-005 | A normal setting must turn the OSV `remediate` scheduler on or off, without a Mend controller and without an activation key. | EE-218, U-40 | Section 4.11 | Section 13 (unit) |
| FR-SUB-006 | The scheduled jobs of a repository with a known vulnerable dependency must get a priority boost of 5 while the `remediate` scheduler is on. | EE-219 | Section 4.11 | Section 13 (unit) |
| FR-SUB-007 | A `security_advisory` webhook must start an OSV scan immediately. | EE-214, P2 §7.7.4 | Section 4.11 | Section 13 (integration) |
| FR-SUB-008 | `depot-http` must offer a Merge Confidence proxy that forwards only `GET <base>api/mc/availability` and `GET <base>api/mc/json/<datasource>/<pkg>/<from>/<to>` to the Mend endpoint. | EE-223, EE-224, OD-4, ADR-024 | [Section 6.12](06-depot.md) | Section 13 (integration) |
| FR-SUB-009 | The Mend key of the owner must stay in `depot-http`, which sends it upstream as `Authorization: Bearer <key>`; no job VM gets it. | EE-224, OD-4, ADR-024 | Section 6.12 | Section 13 (integration) |
| FR-SUB-010 | Each job must get `mergeConfidenceEndpoint` = the proxy URL and a non-secret placeholder token in a host rule of the type `merge-confidence`. | EE-223, EE-224, U-36, OD-4, ADR-024 | Section 6.12 | Section 13 (integration) |
| FR-SUB-011 | The proxy must join identical concurrent requests with single flight and keep no response cache by default. | OD-4, ADR-024 | Section 6.12 | Section 13 (unit) |
| FR-SUB-012 | The proxy must pass the upstream status to the job; then the CLI stops the run on `403`, `5xx`, a timeout or a reset. | EE-224, OD-4, ADR-024 | Section 6.12 | Section 13 (unit) |
| FR-SUB-013 | Merge Confidence must stay off until the owner configures a Mend key; the coderpunch values keep it off. | U-50, OD-4, ADR-024 | [Section 7.8](07-api-reporting-events.md) | Section 13 (unit) |
| FR-SUB-014 | `matchConfidence` and the confidence status check must work through the proxy without a CLI change. | EE-225 | Section 7.8 | Section 13 (end-to-end) |
| FR-SUB-015 | Plumbline must not change the public badge presets; the browser gets the badges direct from Mend without a key. | EE-226 | Section 7.8 | Section 13 (inspection) |
| FR-SUB-016 | Each job must give `mergeConfidenceDatasources` to the CLI, which limits the list to its `allowedValues`. | EE-227 | Section 7.8 | Section 13 (unit) |

Sources: r1 §1, §3, §4; design.md Part A, Part C.6, Part D.2, Part D.3; OD-1 to OD-4; Q1, Q5, Q6, Q8, Q9, Q13, Q15, Q16; Renovate spec Section 5.3, Renovate spec Section 10.4; r2 §0, §4; r3 §7; P1 §4.1; P2 §7.7.4; P3 §10.6; renovate/lib/util/merge-confidence/index.ts:L24, L172-L181, L214, L238, L252-L268, L284-L298; renovate/lib/util/http/auth.ts:L66-L67; renovate/lib/util/http/rate-limits.ts:L27-L37, L99-L121; renovate/lib/config/options/index.ts:L3382-L3390; renovate/docs/usage/configuration-options.md:L2538-L2543; renovate/lib/util/vulnerability/utils.ts:L51-L58; prototype:internal/httpserver/httpserver.go:L32; ADR-026, ADR-029, ADR-031, ADR-033; review.

## 1.4 Non-functional requirements

The columns are the same as in Section 1.3. Only this section defines NFR IDs. All performance and scale numbers are targets. No source gives a measured value for this cluster.

### 1.4.1 Security

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-SEC-001 | Only `plumbline-controller` must hold the GitHub App key, and it never parses job uploads, report JSON or webhook payloads. | ADR-013 | [Section 11.2](11-security.md) | [Section 13](13-testing-milestones.md) (integration) |
| NFR-SEC-002 | No component must start without its secrets, and each component refuses a known public default value. | EE-038, EE-167, r1 §4 | [Section 11.3](11-security.md) | Section 13 (unit) |
| NFR-SEC-003 | Each job secret must work for one job only: the repository token (at most 1 h), the job API token and the Valkey user. | ADR-008, ADR-009 | Section 11.3 | T13, T14, V1 |
| NFR-SEC-004 | The UI, the jobs and the owner must not share an admin secret. | EE-060, EE-179, ADR-012 | Section 11.3 | Section 13 (integration) |
| NFR-SEC-005 | `plumbline-webhook` must hold only the webhook secret, no Kubernetes rights, and on `webhook_inbox` only `INSERT` and the column-level `SELECT (delivery_id)` that `ON CONFLICT` needs. | ADR-013 | [Section 11.4](11-security.md) | Section 13 (integration) |
| NFR-SEC-006 | The Mend key of the owner must never enter a job VM. | OD-4, ADR-024 | Section 11.3 | Section 13 (integration) |
| NFR-SEC-007 | Plumbline must replace the exact bytes of the job secrets in stored stdout chunks and never print secrets in a debug mode. | EE-101, ADR-023 | [Section 11.5](11-security.md) | Section 13 (unit) |
| NFR-SEC-008 | Plumbline must run only attested images pinned by digest, and the admission policy of the job namespace pins the job image digests. | ADR-007, ADR-020 | [Section 11.10](11-security.md) | Section 13 (integration) |
| NFR-SEC-009 | `plumbline-controller` must run on nodes without Kata, never next to job VMs. | ADR-013, r3 §5.9 | Section 11.2 | Section 13 (integration) |

### 1.4.2 Isolation

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-ISO-001 | Each Renovate run must run in its own Kata microVM, and the admission policy refuses each job Pod without `runtimeClassName: kata-ci`. | ADR-006, ADR-020 | [Section 5.8](05-execution.md) | Section 13 (integration) |
| NFR-ISO-002 | No file, process or secret of one run must survive into another run; jobs share only depot data inside one trust domain. | ADR-006, ADR-009 | [Section 5.1](05-execution.md) | Section 13 (integration) |
| NFR-ISO-003 | The job namespace must allow no ingress and only the egress of ADR-010: DNS, the depot, the job API and public TCP 443. | ADR-010, Q7 | [Section 5.7](05-execution.md) | T6 |
| NFR-ISO-004 | Job Pods must get no service account token and run without privilege escalation, with `RuntimeDefault` seccomp and all capabilities dropped. | EE-213, ADR-020 | Section 5.8 | Section 13 (integration) |
| NFR-ISO-005 | `depot-kv` must keep the keys of each trust domain apart, and the Valkey user of a job reaches only its own prefix. | ADR-009, Q6 | [Section 6.3](06-depot.md) | V1, V3 |

### 1.4.3 Upstream politeness and rate limits

The owner sets the acceptance ratio for warm against cold runs after the first measurement (P1 §8.3 G7). The r2 §9 plan gives the method.

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-RATE-001 | For each repository, a warm run must send at most the acceptance ratio (initial: 0.5) of the upstream requests of a cold run; the owner tunes the ratio after the first measurement. | ADR-009, P1 §8.3 | [Section 6.10](06-depot.md) | Section 13 (measurement) |
| NFR-RATE-002 | The fleet must stay below the GitHub secondary limit of 100 concurrent requests and its content-creation limits. | ADR-009, r2 §4 | [Section 6.7](06-depot.md) | Section 13 (measurement) |
| NFR-RATE-003 | The fleet must stay below the documented limits for each IP address, for example 10 requests for each second on RubyGems.org. | ADR-009, r2 §4 | Section 6.7 | Section 13 (measurement) |
| NFR-RATE-004 | Plumbline must fetch each allowlisted tool file and the OSV database from upstream one time for each TTL, not one time for each job. | ADR-009 | [Section 6.6](06-depot.md) | D1, T11 |
| NFR-RATE-005 | The pilot must measure the GitHub budget and the Docker Hub pulls of each job in dry runs before the cut-over (r2 §9 plan). | Q8, r2 §9 | Section 6.10 | Section 13 (measurement) |

### 1.4.4 Availability

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-HA-001 | Leader failover must take less than 30 s (target, not measured). | ADR-005, P1 §8.3 | [Section 10.1](10-operations.md) | Section 13 (integration) |
| NFR-HA-002 | A controller restart must lose no trigger and no active job; the new leader adopts the job Pods by label. | ADR-004, ADR-006 | Section 10.1 | Section 13 (integration) |
| NFR-HA-003 | Active job VMs must continue while PostgreSQL, the Kubernetes API or the controller is down. | ADR-003, ADR-006, P1 §8.1 | Section 10.1 | Section 13 (integration) |
| NFR-HA-004 | Plumbline must keep no queue or run state in etcd. | ADR-003, r4 §5 | [Section 3.1](03-data-model.md) | Section 13 (integration) |
| NFR-HA-005 | Plumbline must have no PodDisruptionBudget; two replicas and topology spread give the availability. | ADR-020 | Section 10.1 | Section 13 (inspection) |

### 1.4.5 Performance

All rows are targets. No measurement exists yet.

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-PERF-001 | `plumbline-webhook` must answer `202` within 1 s at p99 (target); GitHub wants a `2XX` answer within 10 s. | P1 §8.3, P2 §8.3 | [Section 10.3](10-operations.md) | Section 13 (measurement) |
| NFR-PERF-002 | A webhook must become a `pending` job within 5 s at p95 after its debounce (target). | P2 §8.3 | Section 10.3 | Section 13 (measurement) |
| NFR-PERF-003 | A `pending` job must get its Pod within 5 s at p95 when a slot is free (target). | P1 §8.3, P2 §8.3 | Section 10.3 | Section 13 (measurement) |
| NFR-PERF-004 | The time from Pod create to `Renovate started` must have a target only after test T1. | P2 §8.3 | Section 10.3 | T1 |
| NFR-PERF-005 | One dispatcher pass must take less than 1 s with 10,000 `pending` entries (target). | P1 §8.3 | Section 10.3 | Section 13 (measurement) |
| NFR-PERF-006 | The EE list operations must answer within 500 ms at p95 with 10,000 repositories (target). | P2 §8.3 | Section 10.3 | Section 13 (measurement) |
| NFR-PERF-007 | `searchUsages` with `first: 50` over 1 million usages must answer within 1 s at p95 (target). | P2 §8.3 | Section 10.3 | Section 13 (measurement) |

### 1.4.6 Scale

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-SCALE-001 | The control plane must handle 5,000 repositories, 20 installations and 100 concurrent jobs without a design change (target). | P1 §8.3 | [Section 10.2](10-operations.md) | Section 13 (measurement) |
| NFR-SCALE-002 | The number of Kubernetes objects must not grow with the number of repositories: one Pod and one Secret for each active job only. | ADR-003, P1 §8.3 | Section 10.2 | Section 13 (integration) |
| NFR-SCALE-003 | A new Kata node must raise the cluster cap without a configuration change. | ADR-006 | Section 10.2 | Section 13 (integration) |
| NFR-SCALE-004 | The initial caps must be cluster 6, node 2, tenant 2 and 2 starts for each minute; the owner tunes them after T8 and T9. | Q16, ADR-006 | Section 10.2 | T8, T9 |

### 1.4.7 Simple operation

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-OPS-001 | Plumbline must be one Go binary, one server image, one chart and one YAML file, with no CRDs and one durable store. | ADR-002, ADR-003, ADR-016 | [Section 2.2](02-architecture.md) | Section 13 (inspection) |
| NFR-OPS-002 | Plumbline automation must stay plain and readable, with schema checks and simple code instead of large validator programs. | ctx | [Section 9.8](09-configuration.md) | Section 13 (inspection) |
| NFR-OPS-003 | The build must port the prototype modules that fit and record, for each prototype package, what Plumbline reuses, changes or drops. | OD-1, ADR-001 | [Section 2.8](02-architecture.md) | Section 13 (inspection) |
| NFR-OPS-004 | Plumbline must never change its own deployment; the owner deploys each change. | ctx | [Section 12.1](12-h3xinfra-deployment.md) | Section 13 (inspection) |
| NFR-OPS-005 | The documentation must give a runbook for each failure in the failure table of Section 10.1. | design.md Part D.0 (M6) | [Section 10.10](10-operations.md) | Section 13 (inspection) |

### 1.4.8 GitOps

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-GITOPS-001 | Git must hold all instance configuration with the declared queues; API-managed objects exist only for EE clients. | ADR-016 | [Section 9.6](09-configuration.md) | Section 13 (inspection) |
| NFR-GITOPS-002 | The Argo CD application must use only AppProject kinds, no cluster-scoped kind, at most 2 replicas and at most 10 Pods for each namespace. | ADR-020 | [Section 12.3](12-h3xinfra-deployment.md) | Section 13 (integration) |
| NFR-GITOPS-003 | The Terraform layer `35-plumbline` must own the cluster-scoped objects, the App key, the controller, PostgreSQL and the job namespace. | ADR-020 | [Section 12.2](12-h3xinfra-deployment.md) | Section 13 (inspection) |
| NFR-GITOPS-004 | Git must hold secrets only as SealedSecrets; Terraform writes the other Secrets. | EE-242, ADR-020 | [Section 12.4](12-h3xinfra-deployment.md) | Section 13 (inspection) |

### 1.4.9 Data safety

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-DATA-001 | PostgreSQL must be the only durable store, with `plumbline-pg` in the backup layer `30-postgres-backup`. | ADR-003, ADR-020 | [Section 3.8](03-data-model.md) | Section 13 (integration) |
| NFR-DATA-002 | A restore test must prove that a backup brings back the queue, the history and the assignments. | ADR-003 | Section 3.8 | Section 13 (integration) |
| NFR-DATA-003 | A migration must never delete data without a backup step, and a binary refuses an older schema. | U-39, ADR-003 | [Section 3.7](03-data-model.md) | Section 13 (integration) |
| NFR-DATA-004 | A loss of `depot-kv` or of a `depot-http` disk must lose only cache data that Plumbline can build again. | ADR-003, ADR-009 | [Section 6.9](06-depot.md) | Section 13 (integration) |
| NFR-DATA-005 | Retention must keep history rows 120 days and logs 30 days, in every store. | EE-102, EE-103, ADR-023 | [Section 3.6](03-data-model.md) | Section 13 (integration) |

### 1.4.10 Observability

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-OBS-001 | Every role must expose `plumbline_*` metrics on port 9090; EE metric names come only from documented recording rules. | ADR-011, EE-198 | [Section 10.4](10-operations.md) | Section 13 (integration) |
| NFR-OBS-002 | All roles and jobs must log JSON lines on stdout, with the job ID and the repository as fields, not as Loki labels. | R10, ADR-023 | [Section 10.6](10-operations.md) | Section 13 (unit) |
| NFR-OBS-003 | Alert rules must cover a queue without a pool, two infrastructure failures in a row, no valid webhook, `depot-http` down and a rate-limit hold. | EE-043, EE-057, ADR-009, ADR-022 | [Section 10.5](10-operations.md) | Section 13 (integration) |
| NFR-OBS-004 | Plumbline must show upstream requests for each host and each job, and the cache results of `depot-http`. | ADR-009, r2 §9 | Section 6.10 | Section 13 (measurement) |

### 1.4.11 Brand

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-BRAND-001 | Plumbline must call itself "Plumbline, an orchestrator for Renovate" and never look like "the real Renovate app" or a Mend product. | ctx, ADR-019 | Section 2.2 | Section 13 (inspection) |
| NFR-BRAND-002 | The GitHub App name and the bot login must not contain the word `renovate`; the placeholder is `coderpunch-plumbline`. | Q13, ADR-019, R3 | [Section 12.8](12-h3xinfra-deployment.md) | Section 13 (inspection) |
| NFR-BRAND-003 | Variables, metrics, headers, topics and user agents must use Plumbline names; EE names appear only in `ee` mode or in recording rules. | ADR-011, ADR-019 | [Section 9.3](09-configuration.md) | Section 13 (inspection) |

### 1.4.12 Licensing

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-LIC-001 | The Plumbline source must use the MIT license (Q11 default; not legal advice). | Q11, ADR-018 | Section 11.10 | Section 13 (inspection) |
| NFR-LIC-002 | Plumbline must copy no Mend proprietary code; the API comes from the MIT OpenAPI and GraphQL files with their notices. | ADR-001, ADR-018 | Section 11.10 | Section 13 (inspection) |
| NFR-LIC-003 | The server must never import, link or bundle Renovate code; the CLI runs as a separate AGPL-3.0 program in the job image. | ADR-018 | Section 11.10 | Section 13 (inspection) |
| NFR-LIC-004 | Each file with copied mogenius code must keep the MIT text and a header with the source path and the commit `b8be46c`. | ADR-001 | Section 11.10 | Section 13 (inspection) |
| NFR-LIC-005 | The job image must keep the upstream license files, point `org.opencontainers.image.source` to the upstream source and publish its Dockerfile. | ADR-018 | Section 11.10 | Section 13 (inspection) |

### 1.4.13 Documentation

| ID | Requirement | Trace | Owner | Verification |
| --- | --- | --- | --- | --- |
| NFR-DOC-001 | All Plumbline documentation must use ASD-STE100 Simplified Technical English as `STYLE.md` specifies, checked with `ste_check.py`. | ctx | [Section 13.3](13-testing-milestones.md) | Section 13 (inspection) |
| NFR-DOC-002 | Each fact in the documentation must keep its source; a number without a source is a target, an initial value or not measured. | design.md Part 0 | Section 13.3 | Section 13 (inspection) |
| NFR-DOC-003 | The documentation must have a page about personal data in logs, reports and the package index. | design.md Part D.0 (M6) | [Section 11.9](11-security.md) | Section 13 (inspection) |

Sources: ctx (owner preferences, brand rule, licensing facts); OD-1, OD-4; Q6, Q7, Q8, Q11, Q13, Q16; ADR-001 to ADR-023; design.md Part 0, Part D.0; r2 §4, §9; r3 §5.9, §7; r4 §5; P1 §8.1, §8.3; P2 §8.3; P3 §10.6; renovate/docs/usage/logo-brand-guidelines.md:L5-L12; https://www.postgresql.org/docs/current/sql-insert.html (privileges of `ON CONFLICT`), https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, https://docs.github.com/en/webhooks/using-webhooks/best-practices-for-using-webhooks, https://guides.rubygems.org/rubygems-org-rate-limits/ (all accessed 2026-11-28); review.

## 1.5 Out of scope

Plumbline does not offer these items. The owner can change a default decision.

| Item | Reason | Source |
| --- | --- | --- |
| The 8 class C rows: EE-221 and EE-248 to EE-254 | They are about Mend products, licenses, terms, support, prices and retired Mend names. [Appendix A](appendix-a-ee-parity.md) gives each row. | r1 §0.1, §1.27 |
| SQLite (EE-091) and Docker Compose (EE-246) | Kubernetes and PostgreSQL only. A developer uses a PostgreSQL that is easy to delete. | Q1 default |
| Exit after inactivity (EE-066) | No idle Worker exists. Each job VM stops after its run. | design.md Part D.2 |
| TLS verification switches (EE-235) | A switch that turns off TLS verification is an EE problem to avoid. A CA bundle covers internal hosts. | r1 §4 |
| Platforms beyond EE, for example Gitea, Forgejo and Bitbucket Cloud | EE supports only GitHub.com, GitHub Enterprise Server, GitLab and Bitbucket Data Center. | ADR-017 |
| RBAC for GitLab | EE has no GitLab RBAC. | EE-170 |
| An own Merge Confidence algorithm and the EE token value `auto` | The owner chose a pass-through to Mend. | OD-4; U-36 |
| A Mend Remediate controller, `.whitesource` files and an activation key | The OSV `remediate` scheduler replaces them. | U-40; EE-217; EE-251 |
| A reader for `MEND_RNV_*` names and EE metric names in code | Plumbline names apply. [Section 9.4](09-configuration.md) gives a name map, and recording rules give the EE metric names. | OD-3; ADR-011 |
| Azure Container Registry with workload identity | coderpunch uses GHCR. The prototype code can stay as an optional registry provider if it costs little. | OD-1 |
| A Kafka producer in the job VM | The event publisher runs in `plumbline-api`. Job VMs never reach a sink. | ADR-015 |
| A warm pool of job VMs (r3 model 2) | Not in version 1. Only test T1 can show a need for it. | ADR-006 |
| Kubernetes TokenReview for callers in the cluster | Not in version 1. | ADR-012 |
| Release timestamps for registries that have none, for example `lscr.io` | No design decision covers it. Age gates do not apply to these tags. | ctx; r1 §1.15 (EE-161) |
| Job VMs on arm64 (part of EE-071 and EE-238) | Kata runs only on the amd64 nodes. The job image is linux/amd64 only. | ADR-006; ADR-033 |
| A separate Deployment for the Web UI (part of EE-178) | The role `api` serves the Web UI. A later version can add a separate UI role with its own design. | ADR-034 |
| Free Pod settings of a pool, for example `nodeSelector`, `tolerations`, `affinity`, extra volumes and init containers (part of EE-241) | The pool keys are a closed set, and the admission policy pins the Pod shape. | ADR-016; ADR-033 |
| The one-line and `base64://` forms of the App key, and the client HTTPS options `passphrase` and `pfx` (parts of EE-003 and EE-208) | The key is a PEM file in one role. The TLS options are a safe subset. | ADR-008; ADR-033 |

Sources: r1 §0.1, §1.27, §4; design.md Part D.2, Part F; OD-1, OD-3, OD-4; Q1; ADR-006, ADR-008, ADR-011, ADR-012, ADR-015, ADR-016, ADR-017, ADR-033; ctx.

## 1.6 Traceability summary

The table gives the number of requirements in each area and the EE rows and U-items that they trace. The row All counts each EE row and each U-item one time.

| Area | Title | FR count | EE rows traced | U-items traced |
| --- | --- | --- | --- | --- |
| `FR-PLAT` | Platforms and connection | 12 | 12 | 0 |
| `FR-DISC` | App Sync and repository discovery | 8 | 11 | 4 |
| `FR-SCHED` | Schedulers, job reasons and priorities | 12 | 12 | 6 |
| `FR-HOOK` | Webhooks | 13 | 8 | 2 |
| `FR-QUEUE` | Job queue, task queue and worker queues | 15 | 16 | 5 |
| `FR-DISP` | Dispatcher | 7 | 3 | 2 |
| `FR-EXEC` | Job runs in Kata microVMs | 26 | 28 | 10 |
| `FR-JOBCFG` | Job configuration | 11 | 11 | 0 |
| `FR-DEPOT` | Depot cache | 14 | 2 | 1 |
| `FR-GOV` | Fleet rate governance | 7 | 2 | 1 |
| `FR-API` | EE REST API, extension API and job API | 23 | 45 | 6 |
| `FR-RPT` | Reports, logs and retention | 17 | 21 | 7 |
| `FR-PKG` | Package index and GraphQL Package API | 8 | 16 | 2 |
| `FR-EVT` | Events | 9 | 4 | 1 |
| `FR-AUTH` | API authentication and RBAC | 13 | 12 | 6 |
| `FR-UI` | Web UI | 15 | 18 | 1 |
| `FR-CFG` | Configuration | 8 | 2 | 1 |
| `FR-OPS` | Operations, storage, TLS and release | 26 | 35 | 3 |
| `FR-SUB` | Class B rows: substitutes and pass-through | 16 | 12 | 3 |
| **All** | | **260** | **246** | **54** |

The script `gen.py` checked the traces. The results are:

- 235 of 235 class A rows and 11 of 11 class B rows have one or more FRs. Thus 246 of 246 class A and B rows have a trace.
- 0 of 8 class C rows have an FR. Section 1.5 and [Appendix A](appendix-a-ee-parity.md) give the class C rows.
- 54 of 54 U-items have one or more FRs.
- 260 FRs and 64 NFRs exist. 54 FRs trace no EE row. They come from decisions (ADR, OD) beyond parity, for example the depot, the job tokens and the follow-up runs.
- Each trace refers to an EE row, a U-item, an ADR, an OD, a Q or an R that exists.
- Each requirement has exactly one "must".

Each EE row has one treatment (Appendix A). ADR-033 changed the treatment of 10 class A rows after the review of 2026-11-28. ADR-039 moved EE-197 from covered to partial. The class A and B rows have these treatments:

| Treatment | Class A | Class B |
| --- | --- | --- |
| covered | 192 | 0 |
| partial | 14 | 0 |
| substitute | 25 | 6 |
| pass-through | 0 | 5 |
| not covered | 4 | 0 |
| **All** | **235** | **11** |

To trace a requirement:

1. Find the EE row in Appendix A. The column FR gives its requirements.
2. Find the requirement in Section 1.3 or Section 1.4. The column Owner gives the section with the details.
3. Read the column Verification. [Section 13.3](13-testing-milestones.md) gives the acceptance criterion. Its matrix (Section 13.3.4) gives the test IDs of the requirement. [Section 13.2](13-testing-milestones.md) gives each test, also T1 to T14, V1 to V3 and D1 to D4.

Sources: r1 §1, §2, §3; design.md Part D.2, Part D.3, Part E; Appendix A; ADR-039; script `scratchpad/plumbline/write/requirements/gen.py` (reads r1, design.md and the requirement data as text with `python3 -I`); ADR-033; `tools/spec_check.py` (parity counts after the review of 2026-11-28).
