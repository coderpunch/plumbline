# Appendix B. Decision records

This appendix gives the full text of each architecture decision record (ADR) of Plumbline. It also gives the decision log, the four owner decisions of 2026-11-28, the defaults for the other open questions, the review resolutions ADR-025 to ADR-034, the M1 implementation decisions (ADR-035), the M2 implementation decisions (ADR-036), the M3 implementation decisions (ADR-037), the M4 implementation decisions (ADR-038), the M5 implementation decisions (ADR-039) and the memory bounds of the roles (ADR-040). [Section 2.6](02-architecture.md) gives a summary of each decision.

Each record has five parts: Status, Context, Decision, Alternatives and Consequences. "Design decision" marks a choice of the design. "(Inference.)" marks a conclusion that no source states. "Initial" marks a start value to tune. "Not measured" marks a number that no source gives.

## B.1 Decision log

| ADR | Title | Status | Date | Owner decision | Main sections |
| --- | --- | --- | --- | --- | --- |
| ADR-001 | Build strategy | Accepted | 2026-11-28 | OD-1 (changed by the owner); Q12 default | [Section 2.8](02-architecture.md), [Section 13.4](13-testing-milestones.md) |
| ADR-002 | Language and frameworks | Accepted | 2026-11-28 | — | [Section 2.7](02-architecture.md) |
| ADR-003 | State stores | Accepted | 2026-11-28 | Q1 default | [Section 3.1](03-data-model.md) |
| ADR-004 | Job queue, worker queues and pools | Accepted | 2026-11-28 | Q16 default | [Section 3.3](03-data-model.md), [Section 4.7](04-discovery-scheduling.md), [Section 4.8](04-discovery-scheduling.md) |
| ADR-005 | Leader election and periodic work | Accepted | 2026-11-28 | — | [Section 3.4](03-data-model.md), [Section 10.1](10-operations.md) |
| ADR-006 | Execution model | Accepted | 2026-11-28 | Q16, Q18 defaults | [Section 5.1](05-execution.md), [Section 5.12](05-execution.md) |
| ADR-007 | Image strategy | Accepted | 2026-11-28 | Q14 default | [Section 5.3](05-execution.md) |
| ADR-008 | Token minting and job credentials | Accepted | 2026-11-28 | Q8, Q9 defaults | [Section 5.5](05-execution.md) |
| ADR-009 | Depot layers | Accepted | 2026-11-28 | Q6, Q16 defaults | [Section 6.2](06-depot.md) |
| ADR-010 | Job network egress | Accepted | 2026-11-28 | Q7 default | [Section 5.7](05-execution.md) |
| ADR-011 | API compatibility level with EE | Accepted | 2026-11-28 | OD-3 (confirmed by the owner) | [Section 7.2](07-api-reporting-events.md) |
| ADR-012 | Authentication and RBAC | Accepted | 2026-11-28 | Q15 default | [Section 8.2](08-auth-rbac-ui.md) |
| ADR-013 | Component split and trust boundaries | Accepted | 2026-11-28 | — | [Section 2.3](02-architecture.md) |
| ADR-014 | UI technology | Accepted | 2026-11-28 | — | [Section 8.6](08-auth-rbac-ui.md) |
| ADR-015 | Events | Accepted | 2026-11-28 | Q17 default | [Section 7.9](07-api-reporting-events.md) |
| ADR-016 | Configuration model | Accepted | 2026-11-28 | — | [Section 9.1](09-configuration.md) |
| ADR-017 | Platform scope and order | Accepted | 2026-11-28 | OD-2 (confirmed by the owner) | [Section 4.1](04-discovery-scheduling.md) |
| ADR-018 | Licensing | Accepted | 2026-11-28 | Q11 default | [Section 2.8](02-architecture.md), [Section 11.10](11-security.md) |
| ADR-019 | Naming | Accepted | 2026-11-28 | Q13 default | [Section 2.2](02-architecture.md), [Section 12.8](12-h3xinfra-deployment.md) |
| ADR-020 | Deployment split on h3xinfra | Accepted | 2026-11-28 | Q14, Q15 defaults | [Section 12.1](12-h3xinfra-deployment.md) |
| ADR-021 | Job reasons and priorities | Accepted | 2026-11-28 | Q5 default | [Section 4.6](04-discovery-scheduling.md) |
| ADR-022 | Status mapping, retries and cancel | Accepted | 2026-11-28 | — | [Section 5.9](05-execution.md), [Section 5.10](05-execution.md) |
| ADR-023 | Logs | Accepted | 2026-11-28 | — | [Section 5.11](05-execution.md), [Section 3.5](03-data-model.md) |
| ADR-024 | Merge Confidence pass-through | Accepted | 2026-11-28 | OD-4 (new record) | [Section 7.8](07-api-reporting-events.md), [Section 6.12](06-depot.md) |
| ADR-025 | Configuration check job | Accepted (review default) | 2026-11-28 | — | [Section 5.16](05-execution.md), [Section 9.5](09-configuration.md) |
| ADR-026 | Dispatch refusals, system stops, retries and outcome flags | Accepted (review default) | 2026-11-28 | — | [Section 4.9](04-discovery-scheduling.md), [Section 5.10](05-execution.md) |
| ADR-027 | Product chart, job-namespace objects and the CA of the jobs | Accepted (review default; long-term option of 2026-11-29) | 2026-11-29 | — | [Section 10.9](10-operations.md), [Section 5.3](05-execution.md) |
| ADR-028 | Build inputs in the repository | Accepted (review default) | 2026-11-28 | — | [Section 2.8](02-architecture.md), [Section 7.11](07-api-reporting-events.md) |
| ADR-029 | Webhook intake stores the raw body | Accepted (review default) | 2026-11-28 | — | [Section 3.2](03-data-model.md), [Section 4.5](04-discovery-scheduling.md) |
| ADR-030 | Listener timeouts and `depot-http` request rules | Accepted (review default) | 2026-11-28 | — | [Section 7.1](07-api-reporting-events.md), [Section 6.6](06-depot.md) |
| ADR-031 | Acceptance rule and milestone corrections | Accepted (review default) | 2026-11-28 | — | [Section 13.3](13-testing-milestones.md), [Section 13.4](13-testing-milestones.md) |
| ADR-032 | GitLab and Bitbucket Data Center: organizations, event maps and job credential | Accepted (review default; long-term option of 2026-11-29) | 2026-11-29 | OD-2 | [Section 4.1](04-discovery-scheduling.md), [Section 4.5](04-discovery-scheduling.md) |
| ADR-033 | Parity corrections | Accepted (review default) | 2026-11-28 | — | [Appendix A](appendix-a-ee-parity.md), [Section 9.9](09-configuration.md) |
| ADR-034 | Security and access corrections | Accepted (review default; long-term option of 2026-11-29) | 2026-11-29 | — | [Section 11.5](11-security.md), [Section 8.4](08-auth-rbac-ui.md) |
| ADR-035 | M1 implementation decisions | Accepted | 2026-11-29 | — | [Section 5.3](05-execution.md), [Section 10.5](10-operations.md), [Section 13.1](13-testing-milestones.md) |
| ADR-036 | M2 implementation decisions | Accepted | 2026-12-04 | — | [Section 6.3](06-depot.md), [Section 6.6](06-depot.md), [Section 6.7](06-depot.md), [Section 7.4](07-api-reporting-events.md), [Section 9.8](09-configuration.md) |
| ADR-037 | M3 implementation decisions | Accepted | 2026-12-05 | — | [Section 3.2](03-data-model.md), [Section 3.5](03-data-model.md), [Section 7.2](07-api-reporting-events.md), [Section 7.3](07-api-reporting-events.md), [Section 7.4](07-api-reporting-events.md), [Section 7.6](07-api-reporting-events.md), [Section 7.11](07-api-reporting-events.md), [Section 8.1](08-auth-rbac-ui.md), [Section 8.3](08-auth-rbac-ui.md), [Section 8.4](08-auth-rbac-ui.md), [Section 9.8](09-configuration.md), [Section 10.2](10-operations.md), [Section 11.5](11-security.md) |
| ADR-038 | M4 implementation decisions | Accepted | 2026-12-08 | — | [Section 7.4](07-api-reporting-events.md), [Section 8.1](08-auth-rbac-ui.md), [Section 8.3](08-auth-rbac-ui.md), [Section 8.5](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md), [Section 8.7](08-auth-rbac-ui.md), [Section 10.9](10-operations.md), [Section 11.8](11-security.md), [Section 12.4](12-h3xinfra-deployment.md) |
| ADR-039 | M5 implementation decisions | Accepted | 2026-12-25 | — | [Section 3.2](03-data-model.md), [Section 4.11](04-discovery-scheduling.md), [Section 6.12](06-depot.md), [Section 7.6](07-api-reporting-events.md), [Section 7.7](07-api-reporting-events.md), [Section 7.9](07-api-reporting-events.md), [Section 8.6](08-auth-rbac-ui.md), [Section 9.8](09-configuration.md), [Section 10.4](10-operations.md), [Section 10.9](10-operations.md), [Section 11.7](11-security.md) |
| ADR-040 | Bounded memory of the roles | Accepted | 2026-12-26 | — | [Section 3.1](03-data-model.md), [Section 4.4](04-discovery-scheduling.md), [Section 4.5](04-discovery-scheduling.md), [Section 4.11](04-discovery-scheduling.md), [Section 5.11](05-execution.md), [Section 6.6](06-depot.md), [Section 7.1](07-api-reporting-events.md), [Section 7.4](07-api-reporting-events.md), [Section 7.5](07-api-reporting-events.md), [Section 7.6](07-api-reporting-events.md), [Section 7.9](07-api-reporting-events.md), [Section 8.6](08-auth-rbac-ui.md), [Section 10.2](10-operations.md) |

ADR-025 to ADR-034 record the resolutions of the specification review of 2026-11-28. Their status "Accepted (review default)" means that the owner did not confirm them yet. The owner can change each of them. On 2026-11-29, the owner asked for the long-term option in each decision. Six decisions changed: the CA of the job image and the update strategy (ADR-027), the job credential on GitLab and Bitbucket Data Center (ADR-032), and the workflow rule, the UI role and the RBAC failure status (ADR-034).

A change of a decision gets a new record, or a status change in this table with the date and the reason. The status "Superseded by ADR-nnn" then replaces "Accepted".

Sources: ADR-036, ADR-037, ADR-038, ADR-039, ADR-040; design.md Part A, Part E, Part F; owner-decisions.md; OD-1 to OD-4; review.

## B.2 Owner decisions of 2026-11-28

The owner answered four open questions on 2026-11-28. The record is in the design evidence file `owner-decisions.md`. These decisions override the design baseline where they differ.

| ID | Question | Owner answer | Effect |
| --- | --- | --- | --- |
| OD-1 | Q10: how to use the prototype `h3xcat/renovate-orchestrator` | Reuse its code in a new repository `coderpunch/plumbline` with the split webhook, API and controller design. Port the queue SQL, the webhook map, the token mint code, the test fakes, and other modules that fit. | ADR-001 changes: strategy D with the prototype as the main code source. The owner holds the copyright, so the port needs no license step beyond the Plumbline license. ACR and Azure workload identity are not requirements. |
| OD-2 | Q2: platforms | GitHub first. A platform adapter interface from day one. GitHub.com in the first milestones. GHES, GitLab and Bitbucket Data Center in M7. | ADR-017 as written. The token mint code for GHE.com and GHES comes with the port. Their acceptance tests are in M7. |
| OD-3 | Q3: EE API compatibility | Wire-compatible with all 35 operations of the MIT OpenAPI file, with a conformance test. Plumbline names in all other places, with an opt-in `ee` mode. | ADR-011 as written. |
| OD-4 | Q4: Merge Confidence | Pass through to Mend. No Plumbline substitute algorithm. | New ADR-024. EE-223 to EE-227 become a pass-through to the Mend Merge Confidence API with the owner's own Mend key. The Mend key must not enter the job VMs. Merge Confidence is off for coderpunch until the owner adds a Mend key. |

Sources: owner-decisions.md; design.md Part F (Q2, Q3, Q4, Q10).

## B.3 Defaults for the other open questions

The owner did not change these questions. Thus the recommended defaults of design.md Part F apply. The owner can change each default. A change gets a status change in Section B.1.

| Q | Question | Default | Status | Date | Affects |
| --- | --- | --- | --- | --- | --- |
| Q1 | SQLite single-node mode and Docker Compose | Out of scope. Plumbline runs only on Kubernetes. | Accepted (default) | 2026-11-28 | ADR-003; EE-091, EE-246 |
| Q5 | OSV `remediate` scheduler for coderpunch | On, with the minimum severity `HIGH` (class B substitute). The values are those of Renovate and the GitHub advisories: `LOW`, `MODERATE`, `HIGH`, `CRITICAL` ([Section 4.11](04-discovery-scheduling.md)). | Accepted (default) | 2026-11-28 | ADR-021; EE-214 to EE-220 |
| Q6 | Writable `depot-kv` inside one trust domain | Accepted. Read-only for pools that allow commands and for untrusted repositories. | Accepted (default) | 2026-11-28 | ADR-009; r2 §5 |
| Q7 | Job egress in Phase 1 | Public TCP 443, plus DNS, the depot and the job API. FQDN allowlist after test T6. | Accepted (default) | 2026-11-28 | ADR-010 |
| Q8 | Credentials in the VM in Phase 1 | A narrow, rotated GHCR read-only token. No Docker Hub credential until a measurement shows HTTP `429`. | Accepted (default) | 2026-11-28 | ADR-008; Renovate spec Section 10.4 R5, R6 |
| Q9 | Maximum run time | 50 minutes with one installation token. Measure the job times in M0 and M1 (test T9). | Accepted (default) | 2026-11-28 | ADR-008; EE-064 |
| Q11 | License of Plumbline | MIT (not legal advice) | Accepted (default) | 2026-11-28 | ADR-018 |
| Q12 | Repository and visibility | New private repository `coderpunch/plumbline`. The owner decides the visibility after M2. | Accepted (default) | 2026-11-28 | ADR-001 |
| Q13 | Names | GitHub App `coderpunch-plumbline`, bot login `coderpunch-plumbline[bot]`, label prefix `plumbline.h3x.cat/` (placeholders) | Accepted (default) | 2026-11-28 | ADR-019 |
| Q14 | Internal CA for the depot and the job API TLS | A new cert-manager CA issuer in layer `35-plumbline` | Accepted (default) | 2026-11-28 | ADR-007, ADR-020 |
| Q15 | UI exposure | Internet route behind the Envoy OIDC filter with the `k8s-admins` gate. Machine API clients only in the cluster or on the LAN. | Accepted (default) | 2026-11-28 | ADR-012, ADR-020; EE-177 |
| Q16 | Start values of the caps | Cluster 6, per node 2, per tenant 2, start rate 2 per minute. Tune after tests T8 and T9. | Accepted (default) | 2026-11-28 | ADR-004, ADR-006, ADR-009 |
| Q17 | Event sink for coderpunch | `none`. Loki collects stdout. | Accepted (default) | 2026-11-28 | ADR-015 |
| Q18 | Guest seccomp for Kata Pods | The current Kata default for v1. Test it as a separate h3xinfra change. | Accepted (default) | 2026-11-28 | ADR-006; r3 §6 |

Sources: owner-decisions.md ("Defaults taken for the other open questions"); design.md Part F.

## B.4 ADR-001 Build strategy

- **Status.** Accepted, 2026-11-28. The owner changed this decision (OD-1).
- **Context.**
  - r4 §6 compares four strategies. The mogenius operator has a state model that does not fit EE parity. All run state is in the `RenovateProject` status, it keeps one last run, and the cron is in memory (r4 §5).
  - Its upstream had 217 commits in 90 days and six major versions in approximately ten months (r4 §2.16).
  - P3 proposes a "fork once, then own" hard fork. Its own count shows that only 65 of 254 rows reuse mogenius code, and 165 rows need only new code (P3 §11.2).
  - The owner's prototype `h3xcat/renovate-orchestrator` (commit `9a1b608`, 2026-07-16) has a PostgreSQL queue with `FOR UPDATE SKIP LOCKED` and a webhook map. It also has the GitHub App token mint code for github.com, GHE.com and GHES, and end-to-end test fakes (r4 §3.1; prototype:docs/architecture.md:L81-L101).
  - The prototype has no license file, but the owner holds its copyright (r4 §3.1; OD-1).
- **Decision.**
  - Build Plumbline as a new Go project in the new repository `coderpunch/plumbline` (strategy D of r4 §6). The repository is private. The owner decides the visibility after M2 (Q12 default).
  - The prototype is the main code source (OD-1). Port the queue SQL, the webhook map, the token mint code and the test fakes. Also port the HTTP retry helper, the signature check, the configuration helpers and the host-rule type. [Section 2.8](02-architecture.md) gives the decision for each prototype package.
  - The ACR provider of the prototype is only an optional registry-credential provider. Do not port it in M0 to M7, because coderpunch uses GHCR (OD-1).
  - Reuse these mogenius parts under MIT with attribution (r4 §6.1, P3 §2.3):
    - The Pod and container security-context merge helpers.
    - The checkbox change detection.
    - The GitLab payload types and the signature selection (M7).
    - The log parser, as a fallback.
  - The GitHub App JWT signer comes from the prototype, not from mogenius. The prototype signer uses only the standard library (prototype:internal/ghapp/ghapp.go:L78-L97). (Design decision.)
  - Take only ideas from koshin and `BlackDark/renovate-server` (r4 §6.1).
  - Never copy Mend proprietary code.
- **Alternatives.**
  - (A) From scratch without reuse: slower for the parts that the prototype already solves.
  - (B) Hard fork of mogenius (P3): rejected. The state layer must change anyway. With a fork, the first release runs on etcd state (P3 §3.3). Security fixes need manual ports. r4 §6 rates a fork "Poor" for one owner.
  - (C) Upstream contributions to mogenius: rejected (r4 §6).
  - (E) Continue in the prototype repository: rejected. The owner chose a new repository with the split webhook, API and controller design (OD-1).
- **Consequences.**
  - The owner owns all code, and the code stays small.
  - The port needs no license step beyond the Plumbline license (OD-1). The prototype code needs no notice entry.
  - `THIRD_PARTY_NOTICES.md` keeps the MIT text and "Copyright (c) 2025 mogenius". Each copied mogenius file has a header with the source path and the commit `b8be46c` (r4 §6.2).

Sources: OD-1; r4 §3.1, §5, §6, §6.1, §6.2; P3 §1.2, §2.3, §11.2; J §3.6, §3.7; prototype:go.mod:L1-L5; prototype:docs/architecture.md:L81-L101; mog:LICENSE:L1-L3.

## B.5 ADR-002 Language and frameworks

- **Status.** Accepted, 2026-11-28.
- **Context.** The operators that r4 checked use Go. The owner's prototype is Go with one direct dependency, `pgx/v5` (prototype:go.mod:L3-L5). Renovate is TypeScript under AGPL-3.0 and changes its internals often (r4 §7).
- **Decision.** Use Go for all Plumbline roles. The start version is `go 1.26`, the version of the prototype module (prototype:go.mod:L3). Pin each library. Renovate updates them. The libraries are:
  - `client-go`: informers for Pods and Secrets in `plumbline-jobs`, and for Nodes (read only). No controller-runtime, because there are no CRDs.
  - `pgx/v5`.
  - `net/http` with a small router that splits `orgRepo` at `/-/` (EE-108).
  - Hand-written Go types for the REST operations. The conformance tests CT-04 and CT-05 and an OpenAPI 3.1 validator check them against the MIT OpenAPI 3.1 file and the Plumbline contract file. Draft 0.2 named `oapi-codegen` for the types and a strict server. ADR-037 changes this item: the 3.1 support of `oapi-codegen` is partial, and a strict server does not fit the router rules of EE-108.
  - `gqlgen`, schema-first from the MIT SDL files.
  - `franz-go` (Kafka without cgo).
  - `valkey-go` (ACL administration).
  - `go-oidc`.
  - `prometheus/client_golang`.
  - `klauspost/compress` (zstd).
  - `golang.org/x/sync/singleflight` (`depot-http`).
  - The standard library `crypto/rsa` for the App JWT, as in the prototype. No JWT library.
  - The cron parser: chosen in M0 by a conformance list from the croner documentation. The candidate is `netresearch/go-cron` v0.19.0: 5 fields, day of the week 0 to 7, `CRON_TZ`, `DowOrDom`; no `L`, `#`, `W` (P3 §4.2).
  - Configuration checks: the JSON schema that Renovate publishes checks the structure. `renovate-config-validator` in a Kata job of mode `validate` checks the semantics (r4 §7, P1 §1.3).
- **Alternatives.** TypeScript: shared types, but the server then depends on AGPL internals (r4 §7). controller-runtime: only necessary with CRDs (P1, P3).
- **Consequences.** Static binaries for amd64 and arm64. The controller can run on the Raspberry Pi nodes. EE-029 is partial until a parser with the croner extensions exists.

Sources: r4 §7; P2 §2.1; P3 §4.2, §7.1, §7.4; P1 §1.3; prototype:go.mod:L1-L13; ADR-037.

## B.6 ADR-003 State stores

- **Status.** Accepted, 2026-11-28. Q1 default applies.
- **Context.** EE parity needs a queue, 120 days of history, reports and a package index (r4 §5). The Kubernetes control plane runs on Raspberry Pi nodes. etcd went down on 2026-09-09 and 2026-11-17 (r4 §5, owner records). The cluster has no S3-compatible store (r2 §6.e).
- **Decision.**
  - PostgreSQL 18.x through CNPG is the only durable control store. The cluster is `plumbline-pg` with two instances on Longhorn.
  - It holds organizations, repositories, worker queues and assignments, the job queue and history, and tasks.
  - It also holds the scheduler state and fire records, the leader lease, the webhook inbox, the logs (default log store), reports and the package index.
  - It also holds the repository caches (`depot-state`), UI sessions, API keys, the event outbox and the audit log.
  - Kubernetes holds only the Pod and the Secret of each active job. Valkey and the `depot-http` disk hold only cache data that Plumbline can build again.
  - S3 is an optional log store.
  - The daily logical backup leaves out the large tables that Plumbline can lose: log chunks and repository caches (P1 §10.5).
  - SQLite (EE-091) and Docker Compose (EE-246) are out of scope (Q1 default). Plumbline does not port the mode of the prototype without a database ([Section 2.8](02-architecture.md)).
- **Alternatives.** Configuration and active runs in CRDs (P1). Run state in CRD status (mogenius, P3 M1). SQLite (EE-091, no HA). S3 as the default log store (the cluster has no S3 store).
- **Consequences.** A PostgreSQL outage stops the intake and the dispatch, but the VMs that run continue. App Sync builds the organizations and repositories again after a loss. The backup covers the queue, the history and the assignments.

Sources: r4 §5; r2 §6.e, §10 Q8; P2 §3.1; P1 §3.1, §10.5; J §3.4; Q1.

## B.7 ADR-004 Job queue, worker queues and pools

- **Status.** Accepted, 2026-11-28. Q16 default applies.
- **Context.** EE keeps one queue entry for each repository and raises its priority (EE-044). mogenius loses a trigger that arrives during a run (r4 §2.5). Webhooks arrive in bursts. The prototype already has the core of this queue in SQL (prototype:internal/store/store.go:L53-L77, L147-L222, L248-L292).
- **Decision.**
  - Use the tables `job` (active entries) and `job_history` (finished entries). Partial unique indexes allow one `pending` entry and one active entry (`claimed`, `starting`, `running`, `finishing`) for each repository (P2 §3.3).
  - Enqueue is one upsert. The higher priority wins, the earlier `not_before` wins, and the `checkedBranches` lists merge. The result is `inserted` (`201`), `updated` or `unchanged` (`200`) (EE-045, P2 §3.3).
  - One follow-up entry can wait while a job runs. This is a deliberate difference from mogenius (all three proposals).
  - Webhook entries get `not_before = now + 10 s` (initial), so a burst gives one run (P1 §4.3). Scheduled entries get `not_before = fire time + random(0, spread)`, with an initial spread of 10 minutes. API entries get `not_before = now`.
  - Only the controller leader dispatches. A claim is one transaction with `FOR UPDATE SKIP LOCKED` and the leader epoch check. `NOTIFY plumbline_jobs` on enqueue wakes the dispatcher. A 5 s poll is the fallback (P2 §3.3).
  - The dispatcher resolves the effective queue at dequeue time: the repository assignment, then the organization assignment, then `main` (EE-051, U-24).
  - Worker queues are database objects that the EE System API manages (EE-050, EE-123 to EE-130).
  - A pool is a YAML entry (P2 §4.7). It has a name, a queue list (`all` is the wildcard), a size class and a job image digest. It also has Renovate admin configuration, depot access, `maxConcurrentJobs` and `packageIndex`. The dispatcher claims for a pool only jobs whose effective queue the pool lists (substitute for EE-055).
  - The `task` table carries fan-out work. Workers claim tasks with `SKIP LOCKED` (EE-048). Each task row names its executor role, `api` or `controller`.
  - Code source: Plumbline keeps the partial unique index, the claim with `SKIP LOCKED`, the priority escalation with `GREATEST` and the guarded finish of the prototype. The leader epoch replaces the `claimed_by` guard. The prototype polls each 2 s and uses no `NOTIFY` (prototype:internal/pgqueue/pgqueue.go:L11-L13).
  - The start values of the caps are the Q16 defaults. They are: cluster 6, per node 2, per tenant 2, start rate 2 for each minute.
- **Alternatives.**
  - The queue in CRD status (mogenius): r4 rejects it.
  - An external broker (koshin: NATS): one more component.
  - Claims on all controller replicas with a pool row lock (P2 §3.3): this is the scale path. It is not in v1, because one dispatcher is enough for the Kata capacity of 6 jobs, and it is simpler. (Inference.)
- **Consequences.** Plumbline loses no trigger. A burst of events costs at most one run plus one follow-up. Duplicates cannot occur, also with two API replicas.

Sources: P2 §3.3, §4.6, §4.7; P1 §4.3, §4.5; P3 §4.4; r4 §2.5, §3.1; r1 EE-044 to EE-057, U-21 to U-24; prototype:internal/store/store.go:L53-L77, L147-L222, L248-L292; prototype:internal/pgqueue/pgqueue.go:L11-L13; Q16.

## B.8 ADR-005 Leader election and periodic work

- **Status.** Accepted, 2026-11-28.
- **Context.** EE names only "check every 30 seconds" for the primary (U-18). P1 uses a Kubernetes Lease plus a session advisory lock. P3 uses a Kubernetes Lease. The Lease lives in the etcd on the Raspberry Pi nodes. A session advisory lock "is held until explicitly released or the session ends" and has no fence token (PostgreSQL documentation, quoted in P2 §3.4). The prototype has no leader. Its schedule ticks in every replica (prototype:docs/architecture.md:L250).
- **Decision.**
  - A lease row in PostgreSQL (`leader_lease`, name `controller`) has a holder, an epoch and an expiry. The TTL is 15 s and the renewal comes each 5 s (initial).
  - Each leader write checks the epoch in the same transaction.
  - Each cron fire inserts `scheduler_fire(name, fire_at)` with `ON CONFLICT DO NOTHING`. Only the insert that succeeds enqueues.
  - A new leader replays a missed fire one time if the fire is younger than one interval of that cron.
  - The start-up tasks (`sync.onStartup`, `sync.enqueueOnStartup`; EE `syncOnStartup`, `enqueueJobsOnStartup`) run at the first lease take after a process start (EE-016, EE-019).
  - In `plumbline-api`, the event publisher holds its own lease row `events`. All other API work needs no leader: its tasks use `SKIP LOCKED`, and the inbox worker claims a delivery with an advisory lock (ADR-040).
  - Schema migrations use `pg_advisory_xact_lock` in one transaction, as in the prototype (prototype:internal/store/store.go:L115-L138; U-39).
- **Alternatives.** Kubernetes Lease (P1, P3). Lease plus session advisory lock (P1).
- **Consequences.** A leader exists exactly when the queue store can take writes. The failover time is the lease TTL plus one renewal. The target is below 30 s (not measured).

Sources: P2 §3.4; P1 §8.1; r4 §5; r1 EE-016, EE-019, EE-085 to EE-087, U-18, U-19, U-39; prototype:internal/store/store.go:L115-L138; prototype:docs/architecture.md:L250.

## B.9 ADR-006 Execution model

- **Status.** Accepted, 2026-11-28. Q16 and Q18 defaults apply.
- **Context.** r3 compares a Pod for each job (model 1), a warm single-use pool (model 2) and long-lived workers (model 3). No test measured the Kata start time on this cluster yet (r3 T1). The Kata nodes share their root disk (48 to 60 GiB free) with the ARC runners (r3 §5.10). The prototype runs the CLI as a child process in the server Pod (prototype:internal/runner/runner.go:L174-L213).
- **Decision.**
  - Use r3 model 1: one bare Pod for each repository run, with one CLI process. The Pod exits after the run. The Pod has `restartPolicy: Never`, `runtimeClassName: kata-ci` and `activeDeadlineSeconds`.
  - The Pod and the Secret have the explicit name `plumbline-job-<jobId>`. The Secret has an ownerReference to the Pod.
  - The leader creates, watches, adopts (by label after a restart) and deletes them. `maxPending` is 300 s (initial).
  - Topology spread uses `maxSkew: 1` and `whenUnsatisfiable: DoNotSchedule`. The cluster cap is `min(setting, ready Kata nodes x per-node cap)`. With a per-node cap of 2, each node gets at most 2 jobs (P1 §4.6).
  - The controller reads Node objects (read-only ClusterRole) to count the ready Kata nodes. (Design decision.)
  - Size classes `s`, `m` and `l` come from r3 §5.5.
  - The wrapper waits for the IPv6 DAD, gets the repository cache, runs `renovate`, records the disk use, and uploads the debug log and the report. It uploads the repository cache only after exit code 0 or a `Repository finished` line (P3 §5.5).
  - The start values of the caps are the Q16 defaults. The guest seccomp setting stays at the current Kata default for v1 (Q18 default).
- **Alternatives.**
  - Warm pool (model 2): only after test T1 shows a large start time (r3 §4.10).
  - Kubernetes Jobs with `backoffLimit: 0` (P3): one more object and a second controller.
  - A `Run` CRD (P1): more etcd writes and finalizers.
  - EE-style workers (model 3): rejected (r3 §4.2).
- **Consequences.** Kubernetes enforces the deadline, the memory and the disk, with reasons that the job cannot forge (r3 §5.11). No residue survives a run.

Sources: r3 §4, §5.1 to §5.5, §5.10, §6; P1 §4.6; P2 §5.1 to §5.3; P3 §5.5; J §3.4; prototype:internal/runner/runner.go:L174-L213; Q16; Q18.

## B.10 ADR-007 Image strategy

- **Status.** Accepted, 2026-11-28. Q14 default applies.
- **Context.** The default (slim) Renovate image is approximately 6.7 times smaller than the full image (r3 §4.3). The depot uses TLS with an internal CA. Containerbase wants the CA in the image store, not a mount over `/etc/ssl/certs` (r2 §8.8). The owner already builds and attests `ghcr.io/coderpunch/h3xinfra-runner` (ctx). The prototype puts the server and the CLI in one image on `renovate/renovate:43-full` (prototype:Dockerfile:L12, L27).
- **Decision.**
  - The job image is `ghcr.io/coderpunch/plumbline-job:<renovate-version>`, `FROM ghcr.io/renovatebot/renovate:<version>@sha256:<index digest>` (slim, `binarySource=install`). It adds these items:
    - No CA of a deployment. ADR-027 changed this item on 2026-11-29: the internal CA comes to each job at run time. The CA issuer is the new cert-manager CA issuer of layer `35-plumbline` (Q14 default).
    - The wrapper `/usr/local/sbin/plumbline-job`.
    - `ENV RENOVATE_X_EXEC_GPID_HANDLE=true` (EE-072, `renovate/lib/util/exec/common.ts:L263`) and `NODE_EXTRA_CA_CERTS`.
    - OCI labels for the Renovate version and the Plumbline release.
  - The job image is linux/amd64 only. The ARC Kata runners build and attest it (P2 §5.4, P3 §5.5).
  - The Pod spec has one `env` entry, `PLUMBLINE_JOB_DIR`. The wrapper exports only allowlisted names from the Secret file `env` (P2 §5.3, §5.4).
  - A pool can use the full image as an opt-in (EE-071), with a second admission pattern.
  - The server image is `ghcr.io/coderpunch/plumbline`, multi-arch and attested. It contains no Renovate code.
  - Each Plumbline release pins one CLI version. A pool can pin another digest (EE-073). The version is the `RENOVATE_VERSION` of CI (Renovate spec Section 10.4 R8). The controller refuses a pool image whose version label it does not support (EE-061, U-38).
  - Renovate never automerges the job image digest. A canary pool with one repository gets a new digest first (P1 §13.1 R-7).
  - The image build keeps the test gate of the prototype (prototype:Dockerfile:L23-L25, L32-L34). The final stage copies the binary from a stage that runs `gofmt`, `go vet` and `go test -race`.
- **Alternatives.** The stock image with a ConfigMap wrapper, and a CA bundle that the wrapper builds at run time (P1, r3 §5.2). The wrapper then changes outside the pinned digest. The full image by default: rejected (r3 §5.4).
- **Consequences.** One image build for each Renovate release, through a normal Renovate pull request in the Plumbline repository.

Sources: r2 §8.8; r3 §4.3, §5.4; P2 §5.3, §5.4; P3 §5.5; P1 §13.1; Renovate spec Section 10.4 R8; prototype:Dockerfile:L12-L34; Q14.

## B.11 ADR-008 Token minting and job credentials

- **Status.** Accepted, 2026-11-28. Q8 and Q9 defaults apply.
- **Context.** A GitHub installation token without `repositories` and `permissions` gets all repositories and permissions of the installation, and it expires after one hour (r3 §5.6). The CLI reads its token one time (r3 §5.5). mogenius sends no request body (`mog:src/github/githubAppToken.go:L174`). The prototype also sends no body, and it mints a new token for each run (prototype:internal/ghapp/ghapp.go:L101-L123, L233-L254).
- **Decision.**
  - The controller mints `POST /app/installations/{id}/access_tokens` with `repositories: ["<repo>"]` and the permission list of Renovate spec Section 5.3:
    - Administration: read.
    - Checks, Commit statuses, Contents, Issues, Merge queues, Pull requests and Workflows: read and write.
    - Dependabot alerts and Metadata: read.
    - Organization Members: read.
  - The code source is the GitHub client of the prototype. Plumbline adds the request body and the revoke, and never caches a job token ([Section 2.8](02-architecture.md)).
  - The token is only in the job Secret (`config.json`). Plumbline does not store it in PostgreSQL (P1, P3; against P2 §3.2).
  - The controller revokes the token (`DELETE /installation/token`) at the Pod end, at cancel, after `maxPending` and at node loss. It always revokes before a requeue (r3 §4.6).
  - `activeDeadlineSeconds` is at most 3000 s: the token life of 3600 s minus `maxPending` (300 s) minus a margin of 300 s (r3 §5.5). EE-064 is partial. The owner accepted the 50-minute maximum (Q9 default). M0 and M1 measure the job times (test T9).
  - Job API token: 256 random bits. PostgreSQL stores only the hash, in the table `job_token` with one row for each attempt ([Section 3.2](03-data-model.md)). The token is valid until the job ends plus the grace period (initial 60 s, `limits.jobTokenGrace`).
  - Valkey user: one for each job (ADR-009).
  - In Phase 1, the VM also gets these credentials as tenant host rules (Renovate spec Section 10.4 R5, R6):
    - A narrow, rotated GHCR read-only token (Q8 default).
    - No Docker Hub credential until a measurement shows HTTP `429` (Q8 default).
    - `privateKey`, only if the owner uses `encrypted` values (EE-237).
  - These credentials are residual risks ([Section 11.7](11-security.md)).
  - Presets in another private repository: a second token with only `contents: read` in a URL-prefix host rule, after a test (r3 §5.6).
  - The Mend Merge Confidence key never enters a VM (ADR-024).
  - The port contains the token mint code for GHE.com and GHES. Their acceptance tests are in M7 (OD-2).
  - A crash between the mint and the Secret create leaves a token that nobody can revoke. It expires within one hour. The design accepts this risk (P1 §5.2).
- **Alternatives.** One token for the full installation for all runs (mogenius). The token stored encrypted in the database (P2).
- **Consequences.** A stolen token is valid for one repository and at most one hour.

Sources: r3 §4.6, §5.5, §5.6; Renovate spec Section 5.3; Renovate spec Section 10.4; P1 §5.2, §5.5; P2 §5.6; P3 §5.4; prototype:internal/ghapp/ghapp.go:L101-L123, L233-L254; mog:src/github/githubAppToken.go:L174; OD-2; Q8; Q9.

## B.12 ADR-009 Depot layers

- **Status.** Accepted, 2026-11-28. Q6 and Q16 defaults apply.
- **Context.** Owner request 1: "cache upstream packages, so that each repo does not cause renovate hit same endpoints multiple times". A new VM starts with an empty `cacheDir` (r2 §0). The Renovate package cache on Redis covers almost all lookups, but its clients write it, and its privacy gates are not even (r2 §2.2, §5). Rate controls live in one process, so N jobs give N times the load (r2 §2.5). Authorized `304` answers do not count against the GitHub primary limit, but the ETags live in the repository cache (r2 §0 finding 4).
- **Decision.** Use the r2 §8 design, with these choices:
  - **L1 `depot-kv`.** Valkey (upstream image by digest), one replica, no persistence, `maxmemory` with `allkeys-lru`, TLS (`rediss://`) with the internal CA.
    - The key prefix is `plb:<tenant>:`. One tenant is one trust domain.
    - One ACL user for each job. The controller makes it at dispatch and deletes it at the end: `ACL SETUSER plb-job-<id> on ><password> resetkeys ~plb:<tenant>:* resetchannels -@all +<commands>`. Test V1 gives the command list.
    - Read-write for trusted tenants. Read-only (`%R~`) for repositories that a rule marks untrusted, and for each pool that allows commands: `allowedCommands` or `allowedUnsafeExecutions` not empty, or `allowScripts: true` (P1 §6.2). [Section 6.3](06-depot.md) also adds `allowPlugins: true`, because install plugins run code of the repository (design decision of Section 6.3). The owner accepted the writable cache inside one trust domain (Q6 default).
    - `cachePrivatePackages: true` only inside the domain (r2 I5).
    - Placement after the L1 memory measurement (r2 §9), with a preference for nodes without Kata (r3 §6, VM escape).
  - **L3 `depot-state`.** The `repo_cache` table with two generations. Only the job API reads and writes it, with a token for one repository (r2 I9). An empty or failed upload never replaces a stored copy (r2 §7.6).
  - **L2 `depot-http`.** A Go role of the Plumbline binary, two replicas, each with a Longhorn PVC.
    - Mirror mode `/m/<host>/<path>` for an allowlist: the Containerbase download hosts and the osv-offline files.
    - Single flight for each key in each replica.
    - It follows redirects only to allowlisted targets and stores the body under the original URL.
    - A token bucket and a concurrency cap for each host, for misses only.
    - It never stores a response to a request with `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token`.
    - Negative entries live 5 minutes for `404` and `410`. The TTL classes are those of r2 §8.4 Table L2.
    - An admin purge for each URL or host, and metrics by host and result (r2 §7.2, §7.5, §8.1 to §8.5).
    - It fails closed: dispatch pauses when it is down.
    - It also carries the Merge Confidence pass-through under `/mc/`, the only route with an upstream credential (ADR-024).
  - **Governance (controller).**
    - Computed host rules for each job. `concurrentRequestLimit` for `api.github.com` = max(1, min(16, floor(B / active jobs of the installation))), with B initial 50. B is half of the documented 100 concurrent requests (P2 §6.5).
    - `maxRequestsPerSecond` initial 8 for `rubygems.org` (documented 10) and 1 for `crates.io` (r2 §4).
    - A dispatch hold while the `core` or `graphql` remainder of `GET /rate_limit` is at or below 10 %. This is the EE default threshold, but EE only warns (EE-013). The snapshot refreshes after each job.
    - Start spread, webhook debounce and a start rate for each tenant (Q16 default).
    - The cold-L1 rule: after a Valkey restart, one job for each trust domain runs first.
    - A content-creation counter: 80 for each minute, 500 for each hour (r2 §4).
  - **Phases.** Phase 1b: a Go module mirror for child `go` commands after a test (r2 §8.8). Phase 2: a forward proxy with selective TLS interception, off by default (r2 §6.b).
- **Alternatives.**
  - nginx as `depot-http` (P3): no test covers redirect follow (D1) for the main tool traffic, and hit metrics need LogQL.
  - Mirrors for each ecosystem through `registryUrls`: rejected, because the lockfiles and the identities change (r2 §6.c).
  - Static ACL users for each tenant (r2 I2): a stolen password lives longer.
  - No writable L1 (r3 §6): every job starts cold, and the first owner request fails.
- **Consequences.** The repositories of a domain share their lookups (L1). `304` answers save GitHub budget (L3). Plumbline fetches tools and OSV data one time (L2). Governance bounds the fleet load. In-domain cache poisoning stays a residual risk (Q6). The r2 §9 plan measures the effect: requests for each host for each repository, cold against warm.

Sources: r2 §0, §2, §4 to §10; r3 §6; P1 §6; P2 §6; P3 §6.1; J §3.3; ctx (owner request 1); Q6; Q16; ADR-024; renovate/lib/config/options/index.ts:L1273-L1287, L213, L3788; Section 6.3.

## B.13 ADR-010 Job network egress

- **Status.** Accepted, 2026-11-28. Q7 default applies.
- **Context.** In Phase 1, Renovate sends its lookups direct to the registries (r2 §8.8). r3 §5.7 wants no general public egress. The ARC runner policy allows public addresses on 443, 80 and 22, and the runner rollout proved it inside Kata (r3 §2.1). The prototype chart has an egress policy for public addresses with the private, CGNAT, link-local and NAT64-mapped ranges denied (prototype:charts/renovate-orchestrator/templates/networkpolicy.yaml:L26-L60).
- **Decision.**
  - The namespace `plumbline-jobs` has no ingress.
  - Egress goes only to kube-dns (53), `depot-kv` (6379), `depot-http` (8443), the job API port of `plumbline-api` (8444), and public TCP 443. Public means `0.0.0.0/0` and `::/0` except RFC 1918, ULA, loopback, link-local, CGNAT, NAT64-mapped private ranges, the node, Pod and Service ranges, and the metadata addresses.
  - No port 80 or 22 unless the owner adds them.
  - `internalHostAccess: block`, with administrator host rules for the depot hosts and the job API (Renovate spec Section 5.8).
  - Phase 1b: a Cilium `toFQDNs` allowlist (`api.github.com`, `github.com` and the registry hosts from the pilot logs) after test T6 (Q7 default).
  - Terraform owns the policies. A Pod label `plumbline.h3x.cat/egress` (`public443` or `allowlist`) selects the profile. The admission policy allows only these values (P1 §5.6).
- **Alternatives.** Egress to GitHub only (r3 option A now): this breaks every lookup. The depot as a CONNECT proxy (r3 option B): this puts the depot in the GitHub write path.
- **Consequences.** Job code can reach any public HTTPS host, which is a channel for data theft. The token scope limits the damage (Q7).

Sources: r3 §2.1, §5.7; r2 §8.8; P1 §5.6; P2 §5.8; P3 §5.6; Renovate spec Section 5.8; prototype:charts/renovate-orchestrator/templates/networkpolicy.yaml:L26-L60; Q7.

## B.14 ADR-011 API compatibility level with EE

- **Status.** Accepted, 2026-11-28. The owner confirmed this decision (OD-3).
- **Context.** The Mend OpenAPI and GraphQL files are MIT (`renovate-ce-ee/LICENSE`). EE names carry the Mend and Renovate brands (r1 §5). r1 §4 lists EE defects that Plumbline must not copy.
- **Decision.**
  - Wire compatibility for all 35 operations of OA (P2 §7.2, §7.3). They have the same paths, methods, parameters, JSON shapes and status codes. They also have the same pagination (`Link` with `rel="next"`, `x-next-cursor`), error bodies and authentication schemes. An M3 conformance test checks each response of a seeded database against the OA schemas (OD-3).
  - Each undocumented item U-01 to U-54 has a written Plumbline rule ([Appendix A](appendix-a-ee-parity.md)).
  - `PLUMBLINE_API_COMPAT_MODE` has two values. `strict` (default) fixes the r1 §4 defects, for example `404` for an unknown repository in `getPullRequests` (EE-145). `ee` keeps the listed quirks for EE clients.
  - Both modes accept the secret with and without `Bearer ` (OA:L1555-L1568).
  - Own names in all other places (OD-3): header `Plumbline-Version` (`Renovate-EE-Version` only in `ee` mode, with the Plumbline version as its value), metrics `plumbline_*`, variables `PLUMBLINE_*`. EE metric names exist only through documented Prometheus recording rules.
  - No runtime reader for `MEND_RNV_*` names. The configuration file of the spec gives a map table ([Section 9.4](09-configuration.md)).
  - Extension fields (for example `plumblineOutcome`) can occur in responses. `EnqueuePackageJobsResponse` and `GraphqlResponse` set `additionalProperties: false` (OA:L2208, OA:L2246; J §4.2). Thus these two responses get no extension field.
  - `GET /system/v1/status` returns `license: {}` plus a `build` object (EE-119, EE-250). M3 checks that `{}` passes the schema.
  - The API switches keep the EE defaults (all off) in the product. The coderpunch values turn them on.
  - The extension API is under `/plumbline/v1/`, with its own OpenAPI file.
- **Alternatives.** An own API only (r4 §9 Q3). Drop-in EE names by default (brand rule).
- **Consequences.** An EE API client changes only the base URL and its credential, and selects `ee` mode if it depends on a quirk.

Sources: OD-3; r1 §4, §5, EE-104 to EE-147; P2 §7.2, §7.3, Appendix A; P1 §7.1, §7.2; P3 §7.1; OA:L1555-L1568, L2208, L2246; ctx (licensing facts).

## B.15 ADR-012 Authentication and RBAC

- **Status.** Accepted, 2026-11-28. Q15 default applies.
- **Context.** EE has a static admin secret, a System allowlist, bypass users, and RBAC from the caller's platform token (EE-167 to EE-175). EE `noauth` gives an admin UI without authentication (EE-181).
- **Decision.**
  - EE schemes as in OA:
    - `serverApiSecret` from a file, with no default and at least 32 bytes. Plumbline refuses known public defaults (`abc123`, `renovate`) and compares in constant time.
    - `systemApiAllowedUser`.
    - `rbacBypassUser`. An empty list gives normal RBAC (U-32).
    - GitHub RBAC (M3) with the EE-172 map and `triage` = `repo:read` (U-33). A setting gives the OA rule.
    - Bitbucket Data Center RBAC (M7).
  - Each API replica keeps the RBAC caches in memory, with the SHA-256 of the token as the key. The scope TTL is 5 minutes and the identity TTL is 1 hour (EE: 8 hours; U-54). An override map exists. Lists show only accessible items (U-34). System LibYears show only organizations where the caller has `org:write` (U-53).
  - Plumbline API keys `plb_<id>_<secret>`: hashed, with scopes (`system`, `reporting`, `jobs`, `packages`, `org:read@<org>` and other scopes), expiry and audit (P2 §7.4).
  - Web UI:
    - OIDC with Keycloak (authorization code with PKCE). Sessions live in PostgreSQL (12 hours by default, U-35).
    - `HttpOnly`, `Secure`, `SameSite=Lax` cookies and CSRF tokens.
    - Native GitHub sign-in as the EE-180 mode. An OIDC user can link a GitHub login to get platform RBAC.
    - Group map: `k8s-admins` to `admin`. The `operator` and `viewer` roles can map to other groups.
  - Gateway mode replaces EE `noauth`. Behind the Envoy Gateway OIDC filter, Plumbline checks the forwarded ID token: JWKS, issuer, audience and expiry. It never trusts a plain user header (P1 §7.6). The h3xinfra Loki route uses this pattern (`terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L51-L59`, as cited by P1).
  - Exposure: the UI has an internet route behind the Envoy OIDC filter with the `k8s-admins` gate. Machine API clients reach the API only in the cluster or on the LAN (Q15 default).
- **Alternatives.** Header trust with a shared secret (P3). Kubernetes TokenReview for callers in the cluster (P1): this needs cluster RBAC for the API role. It is not in v1.
- **Consequences.** The UI, the jobs and the owner share no admin credential. This fixes the r1 §4 defect.

Sources: r1 EE-167 to EE-181, U-32 to U-35, U-53, U-54; P1 §7.6; P2 §7.4, §7.5, §7.10; P3 §7.6; Q15.

## B.16 ADR-013 Component split and trust boundaries

- **Status.** Accepted, 2026-11-28.
- **Context.** Three kinds of untrusted input reach Plumbline. They are webhook payloads from the internet, uploads and log output from the job VMs, and OSV data. The job output comes from repository and dependency code (Renovate spec Section 5.14). The GitHub App key gives write access to every installed repository. P2 serves the job API and ingests reports in the process that holds the App key. P3 runs every role in one process (J §3.2).
- **Decision.** Three Deployments of one binary:
  - `plumbline-webhook`: the only role on the internet. It checks the HMAC, removes duplicates by delivery ID and inserts into `webhook_inbox`. It has no Kubernetes rights. Its database role has `INSERT` on the inbox and `SELECT` of the column `delivery_id` only. `ON CONFLICT` needs this read of the conflict target (PostgreSQL INSERT documentation). It holds only the webhook secret.
  - `plumbline-api`: EE REST, GraphQL, the extension API, the UI, and the job API on a separate port (8444) that only `plumbline-jobs` can reach.
    - Its task workers map inbox rows to jobs and ingest job uploads: reports, debug logs and repository caches.
    - Its task workers also fan out package jobs, run the OSV `remediate` scan and publish events.
    - It holds no App key, no Valkey admin password, no Mend key and no Kubernetes rights.
    - It writes the validated scalar results of a job into `job_result`: exit code, CLI status, result, duration and report presence.
  - `plumbline-controller`: it holds the App key, the Valkey admin password and the Kubernetes rights in `plumbline-jobs`. It also has read-only access to Node objects (ADR-006).
    - The leader runs the migrations, App Sync, the schedulers, the dispatcher, token mint and revoke, ACL users, and the Pod and Secret lifecycle.
    - It also does stdout capture as opaque bytes, status finalization, rate-limit snapshots and retention.
    - It never parses job uploads, report JSON or webhook payloads. It reads the Pod status (trusted) and the scalar `job_result` columns.
    - The ingest can be late. If it is not done 60 s after the Pod end (initial), the controller uses only the Kubernetes data and the exit code.
  - `depot-http` is not a control-plane role, but it holds the optional Mend key of the Merge Confidence pass-through (ADR-024).
- **Alternatives.** Job API and ingest in the executor (P2). One process for all roles (P3). A fourth Deployment for the job API: more parts for little gain, because the port and the network policy separate it. (Design decision.)
- **Consequences.** A compromised API or webhook role gets no App key and no Kubernetes rights. An attack on the controller needs a bug in the Kubernetes or GitHub client, not in a parser of job data.

Sources: P1 §1.2 K5, §2.2; P2 §2.1, §2.3; P3 §2.1; r3 §5.9, §6; J §3.2; Renovate spec Section 5.14; ADR-024; https://www.postgresql.org/docs/current/sql-insert.html (accessed 2026-11-28).

## B.17 ADR-014 UI technology

- **Status.** Accepted, 2026-11-28.
- **Context.** mogenius downloads Tailwind and Babel from CDNs at run time and compiles JSX in the browser (r4 §2.9). The owner wants simple automation that a person can review (ctx).
- **Decision.**
  - Server-rendered Go `html/template` pages under `/ui`, served by `plumbline-api`.
  - Small TypeScript modules: the log viewer with live follow through server-sent events, the Dependency Dashboard checkboxes, and the theme. CI compiles them with pinned tools. The binary embeds them.
  - No CDN, no compile step in the browser, a strict CSP.
  - Dark and light mode in the local storage of the browser (EE-189).
  - The UI calls the API in the same process with the user identity, never with an admin secret (EE-179).
  - A role flag can run the UI as its own Deployment (EE-178). ADR-034 supersedes this point: version 1 has no separate UI role, and the role `api` always serves the UI ([Section 8.6](08-auth-rbac-ui.md); ADR-038).
- **Alternatives.** The mogenius React front end (P3).
- **Consequences.** One build chain. The UI is part of the attested server image.

Sources: P1 §7.7; P2 §7.10; P3 §7.7; r4 §2.9, §6.1; ADR-034; ADR-038.

## B.18 ADR-015 Events

- **Status.** Accepted, 2026-11-28. Q17 default applies.
- **Context.** EE Workers send CLI log lines at `INFO` and higher to Kafka. A topic that does not exist stops the Workers (EE-194 to EE-197). The cluster has no Kafka (ctx).
- **Decision.**
  - The writer of a state change also writes an `event_outbox` row in the same transaction.
  - The publisher runs in `plumbline-api` under the lease `events`, with at-least-one delivery (U-25).
  - Sinks:
    - `none` (default).
    - `log`: stdout JSON for Loki.
    - `http`: HTTPS POST of JSON batches with an HMAC signature.
    - `kafka`: franz-go; topic default `plumbline-events`; partition key candidates; only mapped producer keys; `file://` and `base64://` values.
  - Two streams:
    - The EE raw stream: each captured CLI stdout line at `info` or higher. The value is the JSON line (EE-196).
    - Typed events with a schema version: `job.queued`, `job.started`, `job.finished`, `repo.status_changed`, `pr.created`, `pr.merged`, `queue.changed`, `org.installed`, `org.uninstalled`.
  - A sink that is down only grows a backlog. The backlog has a bound of 7 days and a drop counter.
  - Job VMs never reach a sink.
  - The coderpunch sink is `none`, because Loki already collects stdout (Q17 default).
- **Alternatives.** Publisher in the job VM (EE). Kubernetes Events only.
- **Consequences.** Events never block jobs. This fixes the EE-195 defect.

Sources: r1 EE-194 to EE-197, U-25; P1 §7.5; P2 §7.8; P3 §7.5; Q17.

## B.19 ADR-016 Configuration model

- **Status.** Accepted, 2026-11-28.
- **Context.** EE uses environment variables and its API (for queues). P1 uses six CRDs. P2 uses variables and a YAML file. P3 uses CRDs. The owner works with GitOps, and CRDs at `v1alpha1` add versioning work (J §3.7).
- **Decision.** No CRDs. Three layers, highest first:
  1. Environment `PLUMBLINE_*`: the role, the configuration file path, secret file paths (`*_FILE`) and scalar overrides. The names follow this rule: "`MEND_RNV_<SUFFIX>` becomes `PLUMBLINE_<SUFFIX>` for the same concept" (P2 Appendix B.1).
  2. One YAML file, rendered from Helm values with a `values.schema.json`, delivered as a ConfigMap. An unknown key stops the start (fixes EE-243). The sections are: `platform`, `github`, `timeZone`, `sync`, `schedulers`, `webhook`, `tenants`, `pools`, `queues`, `assignments`, `repositoryRules`, `depot`, `rateLimits`, `limits`, `api`, `rbac`, `ui`, `events`, `logStore`, `retention`.
  3. Database objects that the EE System API manages: worker queues and queue assignments of organizations or repositories. Plumbline writes the queues and assignments of the YAML file into the database at start and marks them `declared`. The API refuses a change of them with `409` and the error code `declared-in-config` ([Section 7.2](07-api-reporting-events.md) gives the field) (P1 §3.3 O3 idea).
  - `repositoryRules` match a repository by its exact name or by a glob. The rule order is: exact rules win over glob rules; within the same kind, higher `precedence` wins, then the later rule in the file. The order applies to each field. A rule sets `enabled`, the size class, the trust tier and a schedule override. It also sets a priority offset, Renovate admin configuration and host-rule Secret names.
  - Renovate admin configuration is JSON-compatible data at pool, tenant and rule level. It merges under the fixed keys of [Section 5.4](05-execution.md) (no `config.js`, EE-228).
  - Plumbline accepts the global-only options that grant execution only in pool configuration. The list is: `allowedCommands`, `allowShellExecutorForPostUpgradeCommands`, `allowScripts`, `allowPlugins`, `exposeAllEnv`, `allowedEnv`, `customEnvVariables`, `allowCustomCrateGitRegistries`, `allowCustomJuliaRegistries`, `detectHostRulesFromEnv`, `allowedUnsafeExecutions`. Two other global-only options of this kind have a stricter rule. The pool image fixes `binarySource` (`install`, or `global` for the full image), and no layer can set `dockerSidecarImage` ([Section 5.4](05-execution.md), [Section 9.5](09-configuration.md)). Check the list again at each CLI update (P1 §9.4, with the option lines in `renovate/lib/config/options/index.ts`).
  - When Merge Confidence is on, the fixed key `mergeConfidenceEndpoint` points to the `depot-http` pass-through (ADR-024).
  - A changed ConfigMap causes a rolling restart through a checksum annotation. No hot reload.
  - The configuration loader keeps the rule of the prototype (prototype:internal/config/config.go:L234-L424). It collects all problems into one list. It does not start if the list is not empty.
- **Alternatives.** CRDs (P1, P3). Environment only (EE).
- **Consequences.** Git shows all instance configuration, also the declared queues. API-managed queues exist for EE clients. No CRD versioning.

Sources: P2 §1.1, §4.7, Appendix B; P1 §3.2, §3.3, §9.4; r1 EE-228, EE-236, EE-243; r4 §9 Q2; J §3.5, §3.8; prototype:internal/config/config.go:L234-L424; ADR-024.

## B.20 ADR-017 Platform scope and order

- **Status.** Accepted, 2026-11-28. The owner confirmed this decision (OD-2).
- **Context.** EE supports GitHub.com, GitHub Enterprise Server, GitLab (cloud and self-managed) and Bitbucket Data Center (EE-001). The coderpunch fleet uses only GitHub.com (ctx). The prototype already derives the git host and the API base for github.com, GHE.com with data residency and GHES (prototype:internal/config/config.go:L152-L172; prototype:internal/ghapp/ghapp.go:L1-L4).
- **Decision.**
  - A platform adapter interface from M1, from day one (OD-2). It covers discovery, webhook check and map, job credentials, RBAC resolution and webhook reconcile. [Section 2.2](02-architecture.md) gives the split of the interface by role.
  - GitHub.com in M1 to M6.
  - M7 adds these platforms:
    - GHES: endpoint, `RENOVATE_X_REBASE_PAGINATION_LINKS`, a github.com token for changelogs (EE-006, EE-007).
    - GitLab and Bitbucket Data Center: bot accounts, automatic webhooks that each sync reconciles, Bitbucket RBAC (EE-008 to EE-010, EE-173).
  - The port contains the GHE.com and GHES token mint code of the prototype. The acceptance tests for GHE.com and GHES are in M7 (OD-2).
  - Platforms beyond EE (Gitea, Forgejo, Bitbucket Cloud) are out of scope.
- **Alternatives.** All EE platforms in the first release: this delays the cut-over of the 8 GitHub.com repositories. (Inference.)
- **Consequences.** On GitLab and Bitbucket Data Center, the EE credential is a long-lived bot token. ADR-032 makes a short-lived token for one project the default on those platforms. The bot token enters a VM only with the explicit setting `bot-token`. M7 tests both.

Sources: OD-2; r1 EE-001 to EE-010, §6 Q3; P1 §12; P2 §12; P3 §2.3; prototype:internal/config/config.go:L152-L172; prototype:internal/ghapp/ghapp.go:L1-L4.

## B.21 ADR-018 Licensing

- **Status.** Accepted, 2026-11-28. Q11 default applies.
- **Context.** The Renovate CLI is AGPL-3.0 (`renovate/license`). The Mend server is proprietary. Its documentation, charts and OpenAPI files are MIT (`renovate-ce-ee/LICENSE`). mogenius is MIT (mog:LICENSE:L1-L3). The owner's public h3xinfra repository is MIT (`h3xinfra/LICENSE:L1`). The owner holds the copyright of the prototype (OD-1).
- **Decision.** This is not legal advice.
  - The Plumbline source is under MIT (Q11 default).
  - `THIRD_PARTY_NOTICES.md` contains the MIT texts of mogenius and of the Mend OpenAPI and GraphQL files. Generated code keeps the source notice. The prototype code needs no entry (OD-1). [Section 2.8](02-architecture.md) gives the content.
  - The CLI runs as a separate program in the job image. The server never imports, links or bundles Renovate code.
  - Configuration checks use the published JSON schema as data, and the validator program inside a job.
  - The server embeds only a minimal derived extract of `renovate-global-schema.json`, not the full generated file: the JSON types and the enum of each option. A generator script in `tools/` makes it from the pinned job base image. CI makes it again and fails on a difference. The same script also writes `cli-names-extract.json`, which holds the datasource names (keys of `dist/modules/datasource/api.js`) and the converted `RENOVATE_X_*` names. The datasource names of the pinned CLI come from that extract ([Section 10.4.1](10-operations.md)). `THIRD_PARTY_NOTICES.md` names the source, the CLI version and the license of the extract ([Section 9.5](09-configuration.md)). This rule came from the M1 integration on 2026-11-30. (Design decision.)
  - The derived job image redistributes AGPL software without changes. It keeps the upstream license files, points `org.opencontainers.image.source` to the upstream source, and the Plumbline repository publishes the Dockerfile.
  - If Plumbline ever needs a Renovate patch, publish the patch under AGPL-3.0.
- **Alternatives.** Apache-2.0 (patent grant). AGPL-3.0 (the same license as the CLI).
- **Consequences.** The MIT license is the same as the public h3xinfra repository and the reused mogenius code.

Sources: ctx (licensing facts); r4 §6.2, §7; P2 §13.1 K11; OD-1; Q11; h3xinfra/LICENSE:L1; M1 integration of 2026-11-30 (owner records).

## B.22 ADR-019 Naming

- **Status.** Accepted, 2026-11-28. Q13 default applies.
- **Context.** The brand rule forbids that Plumbline looks like the official Renovate application. Bot and App names must not be "renovate" (ctx). Three `auto-release.yml` workflows check `github.actor == 'renovate[bot]'` (Renovate spec Section 10.4 R3). The prototype uses the name `renovate-orchestrator` for its module, binary, chart and user agent (prototype:go.mod:L1; prototype:internal/ghapp/ghapp.go:L114).
- **Decision.**
  - The product is "Plumbline", described as "an orchestrator for Renovate".
  - Components: `plumbline-webhook`, `plumbline-api`, `plumbline-controller`, `plumbline-job` (image and Pod prefix), `depot-kv`, `depot-http`, `depot-state` (logical), `plumbline-pg` (CNPG cluster). The server image is `plumbline`, and the chart is `plumbline`.
  - Namespaces: `plumbline-system` (controller, database, App key), `plumbline` (API, webhook, depot), `plumbline-jobs` (job Pods) (P1 §2.3).
  - Label prefix `plumbline.h3x.cat/` (Q13 default).
  - GitHub App `coderpunch-plumbline` (a placeholder, Q13 default) with the bot login `coderpunch-plumbline[bot]`. The three `auto-release.yml` checks change before the cut-over.
  - `PLUMBLINE_` variables, `plumbline_` metrics, the `Plumbline-Version` header, the topic `plumbline-events` and the server user agent `plumbline/<version>` (EE-011).
  - The CLI keeps its default user agent, which identifies the CLI. crates.io wants an agent that identifies the client (r2 §4).
  - `prFooter` gets an own text, because the CLI default names "Mend Renovate CLI" (`renovate/lib/config/options/index.ts:L2986`).
  - Job reasons, statuses and API fields keep the EE names (wire compatibility).
  - All prototype names change to Plumbline names at the port ([Section 2.8](02-architecture.md)).
- **Alternatives.** EE names by default: against the brand rule (ctx).
- **Consequences.** The cut-over must change the actor checks of the three `auto-release.yml` workflows (Renovate spec Section 10.4 R3).

Sources: ctx; r1 §5, EE-004, EE-011; P1 §1.2 K8; P2 §1.2 P7, §5.5; Renovate spec Section 10.4 R3; renovate/lib/config/options/index.ts:L2981-L2986; prototype:go.mod:L1; prototype:internal/ghapp/ghapp.go:L114; Q13.

## B.23 ADR-020 Deployment split on h3xinfra

- **Status.** Accepted, 2026-11-28. Q14 and Q15 defaults apply.
- **Context.**
  - h3xinfra-apps allows only ConfigMap, Service, ServiceAccount, Deployment, NetworkPolicy, CiliumNetworkPolicy, HTTPRoute and SealedSecret. It allows no cluster-scoped kind and no PodDisruptionBudget (`terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L29-L47`).
  - GitOps Deployments have at most 2 replicas, at most 10 Pods for each namespace, a PriorityClass from the allowlist and no tolerations (`terraform/layers/32-gitops/README.md:L50-L51`, `:L392`).
  - Layer `34-gha-runners` owns "All objects that are cluster-scoped or that hold a secret" (`terraform/layers/34-gha-runners/README.md:L20`).
  - CNPG clusters are Terraform objects (`terraform/layers/20-openwebui/main.tf:L64-L65`).
- **Decision.**
  - **Terraform layer `35-plumbline`** owns these objects:
    - The namespaces `plumbline-system` (PSA `restricted`) and `plumbline-jobs` (enforce `baseline` while the root `chown` init container exists; warn and audit `restricted`).
    - The ValidatingAdmissionPolicy `plumbline-job-pods` and its binding, the ResourceQuota of `plumbline-jobs` (r3 §5.14 values) and the PriorityClass `plumbline-job`.
    - ServiceAccounts, Roles, and the read-only ClusterRole for `nodes` of the controller (ADR-006).
    - The job network policies (ADR-010).
    - The CNPG `Cluster` `plumbline-pg` and its roles.
    - Secrets: the App key (SOPS, write-only) and the tenant host-rule credentials.
    - Secrets that Terraform writes into the namespaces that need them: the Valkey admin password and the database credentials.
    - The Helm release of the chart with the controller part only.
    - A cert-manager CA issuer (Q14 default) and the certificates for `depot-kv`, `depot-http` and the job API.
    - The UI HTTPRoute `plumbline-ui` with its OIDC SecurityPolicy `plumbline-ui` (Keycloak, `k8s-admins`; Q15 default), both in `edge.tf`, and the Keycloak client. "Git must never control who can reach an app or how it logs in" (`terraform/layers/33-media-edge/main.tf:L4`). The AppProjects allow no `gateway.envoyproxy.io` kind (`terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L32`, `:L50`), and the kind list of `h3xinfra-plumbline` adds none ([Section 12.3.2](12-h3xinfra-deployment.md)).
    - ServiceMonitors, PrometheusRules and the Grafana dashboard.
    - `plumbline-pg` in layer `30-postgres-backup`.
  - **Layer `32-gitops`.** The namespace `plumbline` (an `apps` entry with project `plumbline` and `longhorn_storage`). The AppProject `h3xinfra-plumbline` with the kinds ConfigMap, Service, ServiceAccount, Deployment, StatefulSet, PersistentVolumeClaim, NetworkPolicy, CiliumNetworkPolicy, HTTPRoute and SealedSecret. It has the same admission limits as the other projects.
  - **`coderpunch/h3xinfra-apps` `apps/plumbline`.** A local umbrella chart with 7 Pods:
    - `plumbline-api` (2), `plumbline-webhook` (2), `depot-kv` (Deployment, 1), `depot-http` (StatefulSet, 2, Longhorn PVCs).
    - The configuration ConfigMap.
    - SealedSecrets: the webhook secret, the API secret, and the session and encryption keys.
    - SealedSecrets: the OIDC and GitHub OAuth client secrets, and the optional Mend Merge Confidence key (ADR-024). The OIDC client secret is a SealedSecret only for the sign-in mode `oidc`. In the mode `gateway` of h3xinfra, the SecurityPolicy reads the Terraform Secret `plumbline-ui-oidc` of `edge.tf` ([Section 12.2.4](12-h3xinfra-deployment.md)).
    - The HTTPRoute `plumbline-webhook` for `/webhook` only, without a sign-in policy, and the network policies of `plumbline`.
  - Reuse the RuntimeClass `kata-ci` of layer `34-gha-runners`. Move it to a shared layer if both layers must own it (P1 §10.1).
  - No PodDisruptionBudget anywhere. The upgrade order is Terraform first (controller and migrations), then the Argo CD application. The API tolerates a schema that is one version older (P1 §10.5).
- **Alternatives.** All in Argo CD (P2, P3): this breaks the AppProject rules (J §3.5). All in Terraform: against the GitOps direction of the owner (owner records, "Media stack -> GitOps migration").
- **Consequences.** Two deployers for one product. The owner deploys Terraform first, then Argo CD.

Sources: P1 §10; J §3.5, §4.1; r3 §5.8, §5.14; `terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L29-L47`; `terraform/layers/32-gitops/README.md:L50-L51`; `terraform/layers/34-gha-runners/README.md:L20`; `terraform/layers/20-openwebui/main.tf:L64-L65`; Q14; Q15; ADR-024.

## B.24 ADR-021 Job reasons and priorities

- **Status.** Accepted, 2026-11-28. Q5 default applies.
- **Context.** EE documents 23 reasons and the numbers of 14 (EE-033, EE-034). The text and the excerpt do not agree on the top reason (U-01). Nine reasons have no number (U-02). The proposals differ for `package-api-request` (25, 15, 65), `remediate` (95, 65, 85) and `repositories-added-sync` (60, 55, 60).
- **Decision.** A higher number runs first.

  | Priority | Reasons |
  | --- | --- |
  | 130 | `api-request`, `web-ui` |
  | 120 | `rebase-request` |
  | 110 | `dependency-dashboard` |
  | 100 | `onboarding-update` |
  | 90 | `pr-update` |
  | 85 | `remediate` (above every reason that has no user action, below user actions; EE-219 "vulnerability-driven updates are prioritized over routine ones") |
  | 80 | `closed-pr-rename` |
  | 70 | `manual-pr-merge` |
  | 60 | `repositories-added`, `repositories-added-sync` |
  | 50 | `installed`, `unsuspend` |
  | 40 | `main-commit`, `renovate-config-commit` |
  | 30 | `automerge` |
  | 25 | `package-api-request` (one trigger can enqueue many repositories; it must stay below webhook jobs) |
  | 20 | `manual-pr-close` |
  | 10 | `hourly`, `schedule-hot`, `schedule-cold`, `schedule-capped`, `schedule-all` |

  - The EE excerpt numbers win (U-01). A setting can override any number.
  - Scheduled jobs of a repository with a known vulnerable dependency get +5 when the `remediate` scheduler is on (EE-219). For coderpunch, the scheduler is on with the minimum severity `HIGH` (Q5 default).
  - The GitHub event map is P2 §4.4, with the refinements of P3 §4.3:
    - `pull_request` `synchronize` on a bot pull request by a user gives `pr-update`.
    - A passed check gives `automerge` only for a branch whose last report has `automerge: true` (`renovate/lib/util/cache/repository/types.ts:L72`, cited by P3).
    - A push whose payload has no complete file list gives `main-commit`. This is a safe over-trigger with no compare call. The prototype has the same rule for 2048 commits or more (prototype:internal/hook/hook.go:L174-L191).
  - The bot loop guard matches the bot by its numeric user ID first, then by its login (prototype:internal/hook/hook.go:L230-L240).
- **Alternatives.** The numbers of one proposal without changes (P1, P2 or P3).
- **Consequences.** For coderpunch, COLD runs each hour (`5 * * * *`), as Renovate spec Section 10.4 R7 asks. A passed `ci-ok` check starts an `automerge` run.

Sources: r1 EE-033, EE-034, EE-219, U-01 to U-03; P1 §4.3, §4.4; P2 §4.3 to §4.5; P3 §4.3, §4.5; Renovate spec Section 10.4 R7; prototype:internal/hook/hook.go:L174-L191, L230-L240; Q5.

## B.25 ADR-022 Status mapping, retries and cancel

- **Status.** Accepted, 2026-11-28.
- **Context.** EE `TerminationSummary` has `success`, `cli-error`, `unknown-error`, `timeout`, `worker-failure`, `error-fetching-new-job`, `access-token-error` and `purged` (OA:L2652-L2662). `RepositoryStatus` has no `new` and no `kernel-out-of-memory` (OA:L3141-L3151).
- **Decision.** A closed Plumbline `outcome` enum. The first rule that matches gives the outcome (P2 §5.10):
  - Cancel gives `cancelled`, and EE `purged` with `plumblineOutcome: cancelled`.
  - A token failure gives `access-token-error` and one retry.
  - A Pod that did not start, a lost node or sandbox, or a node drain gives `infra-failure` (EE `worker-failure`). The job gets one retry with the old priority.
  - `DeadlineExceeded` gives `timeout`.
  - `OOMKilled` with an exit code that is not 0, or the Renovate result `out-of-memory`, gives the internal status `kernel-out-of-memory` (EE `cli-error`, repository status `resource-limit`).
  - `Evicted` for ephemeral storage, or the result `disk-space`, gives `resource-limit`.
  - Exit 0 with `Repository finished` gives `success` and the status of that line.
  - Exit 4 to 7 gives `cli-error` and `failed`.
  - Exit 8, or exit 1 or 2 without the line, gives `unknown-error` and `unknown`.
  - Plumbline never sets `error-fetching-new-job`.
  - The controller reads the final Pod status again after a short delay when the reason is `Error` with exit 137 (r3 §5.11).
  - The EE API shows the internal status `new` as `unknown`.
  - CAPPED also selects `kernel-out-of-memory`.
  - Revoke always comes before a requeue. Two infrastructure failures in a row for one repository raise an alert.
- **Alternatives.** The EE enum only (P3 §5.8 mixed own values into the EE enum; J §4.3).
- **Consequences.** Each EE client sees only EE values. The extension field gives the Plumbline outcome.

Sources: r3 §5.11, §5.13; P2 §5.10, §5.11; P1 §5.8; J §4.3; OA:L2652-L2662, L3141-L3151.

## B.26 ADR-023 Logs

- **Status.** Accepted, 2026-11-28.
- **Context.** The kubelet rotates container logs at 10 Mi, and a follower of a rotated file loses lines (r3 §5.12). EE keeps one CLI log file for each job for 30 days (EE-097, EE-102).
- **Decision.**
  - stdout stays at `info` JSON. The controller follows the container log and stores it as opaque zstd chunks in PostgreSQL within approximately 1 s. Before it stores a chunk, it replaces the exact bytes of the job's own credentials, which it knows. The chunks feed the UI live view, the EE raw event stream and the fallback log when no upload arrives.
  - The log of record is the debug `LOG_FILE`. The wrapper uploads it to the job API with a size cap.
  - Stores: `postgres` (default), `s3`, `filesystem` (one writer or RWX only). The key layout is `<org>/<repo>/<YYYYMMDD_HHmmss UTC>_<logContext>.log` (EE-097, U-27). `LOG_CONTEXT` is the job ID (`renovate/lib/logger/index.ts:L22-L25`).
  - The CLI redacts the secrets that it knows (Renovate spec Section 5.10). Plumbline revokes or deletes the per-job credentials at the job end, so a value in an uploaded log is dead. (Inference.)
  - Retention is 30 days for every store. An expired log gives `404` `LogsNotFound` with `log expired` (U-26, U-27).
  - Loki gets stdout through the cluster pipeline. The job ID and the repository are JSON fields, not labels (P1 §5.10).
- **Alternatives.** The live view through `pods/log` in `plumbline-api` (P1 §5.10): this needs Kubernetes rights in the API role. (Design decision.)
- **Consequences.** A log rotation does not lose the log of record.

Sources: r3 §5.12; P1 §5.10; P2 §5.12; P3 §5.10; r1 EE-097 to EE-102, U-26, U-27; Renovate spec Section 5.10; renovate/lib/logger/index.ts:L22-L25.

## B.27 ADR-024 Merge Confidence pass-through

- **Status.** Accepted, 2026-11-28. New record for the owner decision OD-4.
- **Context.**
  - EE Merge Confidence Workflows use the Mend Merge Confidence API with a Mend token on the EE Server (EE-223). The algorithm of Mend is private (Renovate spec Section 5.12).
  - The design baseline proposed an own substitute algorithm (design.md Q4). The owner rejected it: "Pass through to Mend. No Plumbline substitute algorithm." (OD-4)
  - The design rule of OD-4: the Mend key must not enter the job VMs.
  - The CLI uses the host type `merge-confidence` (renovate/lib/util/merge-confidence/index.ts:L24). It turns the feature on only if a host rule gives a token for the endpoint (L37-L51, L111-L113, L271-L276).
  - At start, the CLI sends `GET <base>api/mc/availability` (L230-L243).
  - For `major`, `minor` and `patch` updates, it sends `GET <base>api/mc/json/<datasource>/<package>/<current>/<new>`. In the package name, `/` becomes `%2f` and `:` becomes `%3A` (L158-L179).
  - The answer is a JSON object with a string field `confidence` (renovate/lib/util/merge-confidence/schema.ts:L3-L5). The levels are `low`, `neutral`, `high` and `very high` (L30-L35).
  - Updates of the types `pin`, `pinDigest`, `digest` and other types get a fixed level with no request (L74-L87, L119-L126).
  - The CLI stores each result for 60 minutes in its package cache. The key comes from the SHA-256 of the token and the URL (L180-L214).
  - A timeout, a connection reset, a `403` or a `5xx` answer aborts the run (L284-L298).
  - For this host type, the CLI sends `Authorization: Bearer <token>`, unless the host rule sets `authType` (renovate/lib/util/http/auth.ts:L26-L67).
  - The default base is `https://developer.mend.io/`. `mergeConfidenceEndpoint` and `mergeConfidenceDatasources` are global-only options (renovate/lib/config/options/index.ts:L163-L182).
  - The supported datasources are `go`, `maven`, `npm`, `nuget`, `packagist`, `pypi` and `rubygems` (renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11).
- **Decision.**
  - `depot-http` has a Merge Confidence pass-through on its mirror port 8443, under the path prefix `/mc/`. It is off by default. [Section 6.12](06-depot.md) gives the full proxy contract.
  - Three switches must be on: `depot.mergeConfidence.enabled`, the tenant switch and the pool switch. Merge Confidence stays off for coderpunch until the owner adds a Mend key (OD-4).
  - The pass-through holds the owner's Mend key. `depot-http` reads it from the file in `PLUMBLINE_MC_KEY_FILE`, from a SealedSecret in the namespace `plumbline` (ADR-020). No other component holds it.
  - It forwards only these two requests. Every other path gets `404`, and every other method gets `405`. Neither makes an upstream call:

    | Request from the job | Request to Mend |
    | --- | --- |
    | `GET /mc/api/mc/availability` | `GET <mendBase>api/mc/availability` |
    | `GET /mc/api/mc/json/<datasource>/<package>/<current>/<new>` | `GET <mendBase>api/mc/json/<datasource>/<package>/<current>/<new>` |

  - `<mendBase>` is `depot.mergeConfidence.upstream`, by default `https://developer.mend.io/`.
  - The pass-through keeps the escaped path of the job request without a change, so `%2f` and `%3A` reach Mend as the CLI sent them. It refuses a query string. It requires exactly four path segments after `json/`. It refuses a `<datasource>` outside `depot.mergeConfidence.datasources`. The default list is the list of the pinned CLI.
  - It drops all request headers of the job, also the placeholder `Authorization`. It sends only `Authorization: Bearer <Mend key>`, `Accept: application/json` and `User-Agent: plumbline/<version>`.
  - Single flight: identical upstream requests in one replica make one upstream call. All callers that wait get the same status and body.
  - No response cache by default, because nobody checked the terms of Mend for a cache. `depot.mergeConfidence.responseCacheTTL` is `0s` by default. The owner can set a value after a check of the terms.
  - Answers:
    - It passes the status and the body of Mend to the job without changes. [Section 6.12](06-depot.md) gives the status table and the body cap.
    - If Mend does not answer or the connection fails, it answers `502` or `504`. The CLI then aborts the run, as it does when a direct connection to Mend fails (index.ts:L284-L298).
    - It never makes up an answer such as `neutral`. A false level can allow an automerge through `matchConfidence`. (Design decision.)
  - The per-host budget of `depot-http` applies to the Mend host (ADR-009). The pass-through does not retry.
  - The network policy of `depot-http` allows TCP 443 to the Mend host. [Section 12.4](12-h3xinfra-deployment.md) gives the policy.
  - Job configuration: when the three switches are on, the controller writes these fixed keys into `config.json` ([Section 5.4](05-execution.md)). It also writes `mergeConfidenceDatasources`.

    ```json
    {
      "mergeConfidenceEndpoint": "https://depot-http.plumbline.svc:8443/mc/",
      "hostRules": [
        {
          "hostType": "merge-confidence",
          "matchHost": "https://depot-http.plumbline.svc:8443/mc/",
          "token": "plumbline-mc-placeholder"
        }
      ]
    }
    ```

  - The placeholder token is not a secret. Its only function is to turn on the CLI feature.
  - When a switch is off, the controller writes neither the endpoint nor the `merge-confidence` host rule. The CLI then turns the feature off (index.ts:L111-L113).
  - Metrics: requests by path class and status, single-flight shares, upstream latency, and refused requests.
  - Parity: EE-223 to EE-227 become a pass-through with the owner's own Mend key ([Section 7.8](07-api-reporting-events.md), [Appendix A](appendix-a-ee-parity.md)). U-36 needs no `auto` token mode, because the owner gives a normal key. U-50: Merge Confidence is off unless the owner sets it.
- **Alternatives.**
  - (A) An own substitute algorithm from fleet data (design.md Q4): rejected by the owner (OD-4).
  - (B) The Mend key in each job configuration as a host rule: rejected, because the key then enters each VM (OD-4).
  - (C) The pass-through on the job API port of `plumbline-api`: rejected. OD-4 puts it in `depot-http`, which already fetches upstream data with single flight and budgets. (Design decision.)
  - (D) A response cache in the pass-through by default: rejected until the owner checks the terms of Mend.
- **Consequences.**
  - The Mend key lives in `depot-http`, which serves requests from the job VMs. A bug in its request handler can expose the key. The key gives access only to the Merge Confidence API. (Inference.)
  - If the scheduler puts `depot-http` on a Kata node, a VM escape on that node can expose the key. The preferred node affinity of [Section 6.2](06-depot.md) lowers this risk (r3 §6).
  - All jobs of a trust domain use the same placeholder and the same URL. Thus the CLI cache key is the same, and the jobs share each result through `depot-kv` for 60 minutes. This is the normal CLI behavior (index.ts:L180-L214). (Inference.)
  - A Mend outage aborts the runs while the feature is on. EE with a direct connection to Mend has the same effect.
  - Any job VM can send requests to Mend through the pass-through. The network policy, the path rules and the budget bound this.

Sources: OD-4; r1 EE-223 to EE-227, U-36, U-50; Renovate spec Section 5.12; renovate/lib/util/merge-confidence/index.ts:L24-L51, L74-L87, L111-L126, L158-L216, L230-L254, L271-L298; renovate/lib/util/merge-confidence/schema.ts:L3-L5; renovate/lib/util/http/auth.ts:L26-L67; renovate/lib/config/options/index.ts:L163-L182; renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11; ADR-009, ADR-013, ADR-020.

## B.28 ADR-025 Configuration check job

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - ADR-002 and ADR-018 put the semantic check of the Renovate configuration into a Kata job of mode `validate`. The dispatch gate `config-check` depends on it ([Section 4.9](04-discovery-scheduling.md)).
  - The review of 2026-11-28 found no specification of this job. The table `job` needs a repository, the wrapper runs only the CLI, and no store keeps the result.
- **Decision.** [Section 5.16](05-execution.md) gives the full contract.
  - The check is not a row of the table `job`. The table `pool_check` keeps one row for each pool and configuration checksum ([Section 3.2](03-data-model.md)).
  - The checksum is the SHA-256 of the pool name, the merged pool configuration as canonical JSON (RFC 8785), and the job image reference of the pool. A restart with the same checksum and a `passed` row starts no new check.
  - A `failed` row stays until the checksum changes. An `error` row starts again at a controller start.
  - The controller starts one bare Kata Pod `plumbline-validate-<checksum prefix>` with the label `plumbline.h3x.cat/kind: validate`. The Pod has no token, no host rules and no network egress.
  - The wrapper branch `PLUMBLINE_MODE=validate` runs `renovate-config-validator --strict` on the mounted configuration. The exit code and the termination message give the result.
  - Exit code 0 gives `passed`. Exit code 1 gives `failed`. Each other end of a Pod that ran gives `error` and a retry after 1, 5 and 15 minutes (initial).
  - A quota refusal at the create of the Pod is not an error. The row stays `pending`, and the controller tries again every 30 s (initial).
  - The cleanup keeps the newest 10 rows of each pool. It also keeps each row in `pending` or `running` and each row of a checksum that a pool uses.
  - The gate `config-check` is open only for `passed`. The states `failed` and `error` hold the pool and raise an alert ([Section 10.5](10-operations.md)).
  - The admission policy `plumbline-job-pods` has a second allowed Pod shape for the label `kind: validate`. It stays one policy object ([Section 5.8](05-execution.md)).
- **Alternatives.** A row of the table `job` with a mode column: rejected, because each job rule then needs an exception. A check in the server process: rejected by ADR-018.
- **Consequences.** A pool does not dispatch while the check infrastructure fails. The alert shows this state. The job namespace needs one more network policy and one more admission shape.

Sources: review (Section 4.9, Section 5.4, Section 9.5); ADR-002, ADR-016, ADR-018; Renovate spec Section 3.8.

## B.29 ADR-026 Dispatch refusals, system stops, retries and outcome flags

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.** The review found these open cases between Section 4 and Section 5:
  - A Pod create that the quota refuses had two different results.
  - A suspend or a removal must stop active jobs, but no cancel path existed for the system.
  - An installation whose account is in no tenant made App Sync fail.
  - A retry used the Secret name of the last attempt before the garbage collector removed that Secret.
  - The status classifier made flags that no column kept.
- **Decision.**
  - The controller knows a quota refusal by the answer `403` with the text `exceeded quota`. (Inference. A test of M1 confirms it.)
  - A quota refusal, or an API server that is not available, releases the claim. The row goes back to `pending`, and `attempts` goes down by one ([Section 3.3](03-data-model.md)). The gate `quota` or `kube-api` then closes ([Section 4.9](04-discovery-scheduling.md)).
  - An admission denial or an invalid object stays an `infra-failure` with the alert `PlumblineJobPodCreateDenied`, because it shows a Plumbline bug. The metric `plumbline_dispatch_total` has the result `released` for a released claim.
  - The table `job_cancel` has a column `reason` with the values `user`, `suspend` and `removed`. App Sync writes a row for each active job of a suspended or removed organization or repository. The outcome is `cancelled`, without a retry ([Section 5.10](05-execution.md)).
  - A purge changes only `pending` rows. Adoption handles an active row without a Pod.
  - App Sync skips an installation whose account is in no tenant. It logs a warning and sets a gauge. The inbox map ignores the webhooks of that installation.
  - A release for the quota moves `not_before` of the entry 30 s ahead (initial), so one entry cannot loop between claim and release.
  - A release deletes the `job_attempt` row of the released attempt and revokes its token row. If a follow-up entry waits for the same repository, the release uses case B of the retry with the outcome `infra-failure`.
  - Before a retry, the controller deletes the Pod and the Secret and waits until both are gone.
  - The controller flushes the stdout of one job at most one time each second (initial). This bounds the number of fenced transactions (RISK-24).
  - The task insert of a scheduler fire does nothing if a task with the same key waits.
  - The columns `job_attempt.flags` and `job_history.flags` keep the flags of the classifier. The extension API shows them, and a counter counts them.
  - The redelivery of failed webhook deliveries keeps its position in `platform.redelivery_after` and compares deliveries by their GUID ([Section 4.2](04-discovery-scheduling.md)).
- **Alternatives.** A quota refusal as a final failure: rejected, because a full quota is a normal state. A default tenant for unknown installations: rejected, because any GitHub account can install a public App.
- **Consequences.** A released claim does not use an attempt. A job that the quota refuses many times stays `pending`, and the gate metric shows it.

Sources: review (Section 4.2, Section 4.3, Section 4.9, Section 5.1, Section 5.9, Section 5.10); ADR-004, ADR-006, ADR-022.

## B.30 ADR-027 Product chart, job-namespace objects and the CA of the jobs

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - Only the h3xinfra examples of Section 12 named the chart values. The objects of the job namespace were only in a private Terraform layer, but the product tests on kind need them.
  - The job image copied a certificate file of one deployment.
  - Two controller replicas with a required anti-affinity on two nodes cannot make a rolling update with a surge Pod.
  - `plumbline-api` must reach each `depot-http` replica, but only a load-balanced Service existed.
- **Decision.**
  - [Section 10.9](10-operations.md) gives a reference of all chart values with type, default and meaning. It is the source of `values.schema.json`. It also gives the panels of the Grafana dashboard.
  - The PrometheusRule `plumbline` has the alerts and the rule groups `plumbline-depot` and `plumbline-job-resources` ([Section 10.4](10-operations.md)).
  - The product repository has a second chart, `plumbline-job-namespace`. It has the admission policy, the ResourceQuota, the PriorityClass, the RBAC objects and the network policies of the job namespace.
  - The two charts have the same version. The second chart does not make the namespace.
  - The kind tests install both charts. On h3xinfra, Terraform layer `35-plumbline` applies the rendered output of the second chart. Thus the ownership split of ADR-020 stays.
  - The chart value `controller.strategy` gives the update strategy of the controller Deployment. Its default is the Kubernetes default. A deployment with a required anti-affinity and only as many controller nodes as replicas must set `maxSurge: 0` and `maxUnavailable: 1`. h3xinfra sets these values.
  - The chart has the headless Service `depot-http-headless` with `publishNotReadyAddresses: true`. The key `depot.http.replicaService` names it. The expected replicas are the ordinals of the StatefulSet up to the key `depot.http.replicas`, so a replica that is down counts as failed. The API and the controller find each replica through it ([Section 6.6](06-depot.md)).
  - The job image has no CA of a deployment. The controller writes its internal CA into each job Secret as the key `ca.crt`. The wrapper adds it to a CA bundle and sets the trust variables before the first connection ([Section 5.3](05-execution.md)).
  - Tests show that each client that connects to an internal host accepts the run-time CA. If a client does not, a new image release adds the setting of that client to the wrapper.
- **Alternatives.** The CA in the image at build time, with a fingerprint label: the review default of 2026-11-28. The owner changed it on 2026-11-29, because each deployment then needs its own job image. One chart with all objects: rejected, because the Argo CD application must not own cluster-wide policy (ADR-020). A fixed `maxSurge: 0` in the chart: changed, because it comes from the node count of one deployment.
- **Consequences.** One job image works for each deployment, and a change of the internal CA needs no image build. Only the wrapper knows the trust settings, so a new client in the image needs a check. On h3xinfra, one controller replica runs during an update.

Sources: review (Section 5.3, Section 6.6, Section 10.7, Section 10.9, Section 12.2, Section 12.4); ADR-007, ADR-016, ADR-020.

## B.31 ADR-028 Build inputs in the repository

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - The generators and the conformance tests read the Mend OpenAPI file and the two GraphQL schema files. The specification cited them by line number, but the repository did not have them.
  - Section 2.8 and Section 4.5 cited code of the prototype and of mogenius for behavior that the specification did not write out.
  - The scripts that checked the traces were only on the local disk of the owner.
- **Decision.**
  - The repository keeps a copy of these Mend files from `renovate-ce-ee` at `e0b0aba1cf7c` in `third_party/mend/`: `openapi-enterprise.yaml`, `packages.graphql`, `repository-packages.graphql`, `package-api.md`, `events.md` and the MIT `LICENSE`.
  - The file `third_party/mend/SOURCE` gives the commit and the SHA-256 of each file. The generators and the tests read only these copies. The copy is in the repository since Draft 0.2.
  - The contract of the extension API is the file `api/plumbline-v1.yaml`. The tables of [Section 7.4](07-api-reporting-events.md) are its content.
  - [Section 4.5](04-discovery-scheduling.md) writes out the Renovate marker and the built-in package file patterns. The port of the prototype compares the pattern list and records each difference in a new ADR.
  - The prototype checkout of the owner is a build input of M0 (OD-1). The specification README lists all build inputs that are not in the repository.
  - The script `tools/spec_check.py` checks the section references, the links, the IDs and the "Sources:" lines of the specification. It also compares the 35 rows of the operation table with the copy of the OpenAPI file: method, path, operation ID and line.
- **Alternatives.** A download of the Mend files in each build: rejected, because a build must not depend on a file that can change or disappear.
- **Consequences.** `THIRD_PARTY_NOTICES.md` covers the copied files (ADR-018). An update of the EE baseline is a visible change of `third_party/mend/`.

Sources: review (Section 2.8, Section 4.5, Section 7.3, Section 7.4, Section 7.7, Section 7.11); OD-1, OD-3; ADR-001, ADR-011, ADR-018.

## B.32 ADR-029 Webhook intake stores the raw body

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - Section 2 said that `plumbline-webhook` does not parse the body. Section 4 and the schema made it read the field `action` and store the body as `jsonb`.
  - PostgreSQL `jsonb` refuses the escape `\u0000` and does not keep the signed bytes. One such delivery fails at each redelivery.
- **Decision.**
  - `plumbline-webhook` checks the headers, the size and the signature. It does not parse the body.
  - The column `webhook_inbox.body` has the type `bytea` and holds the signed bytes. The inbox worker of `plumbline-api` parses the body and sets `action` ([Section 4.5](04-discovery-scheduling.md)).
  - A body that is not a JSON object gets the result `ignored` with the error `invalid-json`.
- **Alternatives.** A parse in the webhook role: rejected, because the role that faces the internet then handles untrusted JSON (ADR-013).
- **Consequences.** The inbox has no SQL access to body fields. No statement of the specification needs it.

Sources: review (Section 2.2, Section 2.3, Section 3.2, Section 4.5); ADR-013.

## B.33 ADR-030 Listener timeouts and `depot-http` request rules

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - One write timeout of 30 s applied to each listener of each role. `depot-http` stores an object of up to 1 GiB before it answers, and a request can wait 30 s in a queue.
  - Three statements about credentials in `depot-http` requests did not agree.
  - The single-flight rule did not say what a waiter gets when the answer of the leader is not stored.
- **Decision.**
  - [Section 7.1](07-api-reporting-events.md) gives the timeouts for each role. `plumbline-webhook` keeps the values of the prototype. `plumbline-api` sets a write limit in each handler. `depot-http` has a write limit that moves forward at each write.
  - `depot-http` never sends a credential upstream. A request with `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token` gets `400` with the code `credentials-not-allowed` ([Section 6.6](06-depot.md)).
  - If the answer of the leader is not stored, each waiter makes its own upstream request under the host budget. The key gets the mark `uncacheable` and skips single flight for 60 s (initial).
  - The release allowlist of the mirror has four hosts: three tool hosts and the host of the OSV export for the `remediate` scan.
  - A purge or a statistics call goes to each replica. If one replica fails, the answer is `502` with the code `depot-partial` and the result of each replica.
  - The gate that closes dispatch for a failed depot closes only when all replicas fail.
- **Alternatives.** A relay of the credential without a store: rejected, because the depot then sends a job credential from its own address.
- **Consequences.** A job that needs a credential for a host must reach that host directly. The mirror serves only anonymous data.

Sources: review (Section 6.2, Section 6.6, Section 6.9, Section 7.1); ADR-009, ADR-013.

## B.34 ADR-031 Acceptance rule and milestone corrections

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.**
  - 38 requirements listed a test of a later milestone, but the acceptance rule needed each listed test to pass.
  - The exit of M3 needed all 35 EE operations, but M5 delivers five of them.
  - FR-OPS-012 needed job memory and CPU values at M1, but no trusted source existed in version 1.
- **Decision.** [Section 13.3](13-testing-milestones.md) and [Section 13.4](13-testing-milestones.md) give the details.
  - The owner accepts a requirement at its milestone when each listed test of that milestone or of an earlier milestone passes.
  - A listed test of a later milestone must pass at its own milestone. If it fails there, the requirement is open again.
  - The conformance test covers the 30 operations of M3 at the exit of M3, and all 35 operations at the exit of M5. FR-API-001 is accepted at M5.
  - FR-OPS-012 uses the kubelet series of the Pod sandbox for CPU and memory. Its milestone is M2, after test T8.
  - FR-OPS-013 to FR-OPS-015, FR-JOBCFG-008 and test UT-22 move from M6 to M4, because EE-210 needs the TLS options in M4. Spike SP-17 moves to M2.
  - Each requirement must have one or more tests that are due at its milestone or earlier. The check of Section 13.3 proves it.
  - The spikes SP-20 and SP-21 and the risk RISK-24 are new ([Section 13.2](13-testing-milestones.md), [Section 13.6](13-testing-milestones.md)).
  - If test T1 fails, a new ADR and a design task for a warm pool come before the exit of M1. The estimate does not contain this task.
- **Alternatives.** A move of each requirement to the milestone of its last test: rejected. Most later tests are chaos tests and measurements of a function that works earlier.
- **Consequences.** The count of accepted requirements of a milestone can go down at a later milestone.

Sources: review (Section 13.3, Section 13.4); ADR-011; OD-3.

## B.35 ADR-032 GitLab and Bitbucket Data Center: organizations, event maps and job credential

- **Status.** Accepted (review default), 2026-11-28. The owner can change it. The work is in M7 (OD-2).
- **Context.** Section 4 gave only two short tables for these platforms. The event maps were open, the organization model was not defined, and the job credential was "not decided".
- **Decision.**
  - On GitLab, an organization is the full group path of a repository. On Bitbucket Data Center, it is the project key (Renovate spec Section 6.5, Section 7.5).
  - [Section 4.1](04-discovery-scheduling.md), [Section 4.2](04-discovery-scheduling.md) and [Section 4.5](04-discovery-scheduling.md) give the discovery steps and the event maps of the two platforms.
  - The default job credential is a short-lived token for the one project of the job. The controller makes it for each job and revokes it at the job end. The key `jobCredential` of the platform connection has the default `project-token` ([Section 9.2](09-configuration.md)).
  - The value `bot-token` gives the job the token of the bot user, as in EE. It is an explicit setting. Plumbline does not fall back to it by itself.
  - Plumbline maps only the event set of EE. Thus some job reasons of GitHub have no source on these platforms. Personal projects of Bitbucket Data Center are not organizations.
  - The API paths and the payload fields of the two platforms come from the public platform documentation. (Inference. The tests IT-26 and ET-17 confirm them in M7.)
  - The EE paths accept an organization value with `/` in the percent-encoded form ([Section 7.2](07-api-reporting-events.md)).
- **Alternatives.** The bot user token as the default: the review default of 2026-11-28. The owner changed it on 2026-11-29, because it breaks the rule that a job credential works for one repository only (NFR-SEC-003).
- **Consequences.** The bot user needs a role that can make project tokens, and not each instance or product tier allows them. With `bot-token`, a job VM holds a token that can reach each repository of the bot user. [Section 11.7](11-security.md) records this residual risk for that setting only.

Sources: review (Section 4.1, Section 4.5); OD-2; ADR-008, ADR-017; Renovate spec Section 6.4, Section 6.5.

## B.36 ADR-033 Parity corrections

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.** A comparison with the Renovate specification found rows with the treatment "covered" where Plumbline changes an EE contract or a default.
- **Decision.**
  - EE-003, EE-071, EE-208, EE-238 and EE-241 are `partial`. [Appendix A](appendix-a-ee-parity.md) gives each limit: one form of the App key, job VMs on amd64 only, a subset of the HTTPS client options and a closed set of pool keys.
  - EE-201 to EE-205 are `substitute`: recording rules give the EE metric names ([Section 10.4](10-operations.md)).
  - [Section 9.9](09-configuration.md) lists each default that is different from the EE default.
  - `/health` is on the public listeners of `plumbline-api` and `plumbline-webhook`.
  - A raw Kafka record has the field `org`, as in EE.
  - `RENOVATE_NODE_ARGS` is a legal key of `pools[].env`. The wrapper sets `HOME` to `/tmp/home` in the writable volume.
  - Section 4.11 lists the functions of Mend Remediate that the OSV substitute does not have.
  - [Section 1.5](01-requirements.md) names job VMs on arm64 and free Pod settings of a pool as out of scope.
- **Alternatives.** Job VMs on arm64: not possible on h3xinfra, because Kata runs only on the amd64 nodes.
- **Consequences.** The parity counts are 193 covered, 13 partial and 31 substitute rows.

Sources: review (Appendix A); Renovate spec Section 6, Section 7, Section 9, Appendix C; ADR-006, ADR-011.

## B.37 ADR-034 Security and access corrections

- **Status.** Accepted (review default), 2026-11-28. The owner can change it.
- **Context.** The review found these items in Section 8 and Section 11:
  - The ruleset that requires `ci-ok` does not stop a job token that has write access to workflows.
  - No check verified the attestation of the controller image and of the job image at deploy time.
  - Five secrets had no change procedure.
  - The GitHub permission lookup had no rule for errors, for pages and for public repositories.
  - The default CSP stopped the redirect of the sign-out to the identity provider.
- **Decision.**
  - Each repository that Plumbline serves must have a ruleset that requires a pull request and a review from the code owners. The owner is the code owner of `/.github/workflows/` and of the `CODEOWNERS` file. The Plumbline App is not a code owner and not a bypass actor ([Section 11.5](11-security.md), [Section 12.8](12-h3xinfra-deployment.md)).
  - Thus a pull request that changes a workflow file waits for an approval of the owner. Other pull requests automerge as before. Spike SP-20 confirms the control in M0.
  - The inbox worker counts a suspect push. This is a `push` event on the default branch from the bot. Its commit is not the merge commit of a pull request of the bot. An alert fires on the first one ([Section 11.5](11-security.md)).
  - This detection covers the direct push path. The ruleset closes the pull request path.
  - The admin token file of `depot-http` can have two lines, so a token change has no gap.
  - The CI gate of `h3xinfra-private` verifies the attestation of the two image digests ([Section 12.2](12-h3xinfra-deployment.md)).
  - [Section 11.3](11-security.md) gives a change procedure for each secret.
  - [Section 8.4](08-auth-rbac-ui.md) gives the error map and the page rule of the permission lookup. The column `repo.private` tells if a repository is public. Spike SP-21 confirms the lookup call before M3.
  - If GitHub does not answer the lookup, the `strict` mode answers `503` with the code `rbac-unavailable`. The `ee` mode answers `500`, so each response stays inside the EE OpenAPI file (OD-3, [Section 7.11](07-api-reporting-events.md)).
  - The server adds the origin of the sign-out endpoint to the CSP directive `form-action`. The UI encryption key file can have two lines for a key change.
  - A bypass token with RBAC off gets `403`. Step 5 of the check order gives `401` only when both user lists are empty ([Section 8.2](08-auth-rbac-ui.md)).
  - A configuration key without an environment name in [Section 9.2](09-configuration.md) has none. A `PLUMBLINE_*` name for such a key stops the start.
  - Version 1 has no separate UI role. The role `api` always serves the Web UI ([Section 8.6](08-auth-rbac-ui.md)). A later version can add a separate UI role with its own design.
- **Alternatives.** An accepted risk until the result of SP-20: the review default of 2026-11-28, changed by the owner on 2026-11-29. A job token without the Workflows permission: rejected, because Renovate then cannot update workflow files at all. A separate UI role: the four sentences of Draft 0.1 gave no design, and the depot admin port accepts only the role `api`.
- **Consequences.** A GitHub Actions update of Renovate needs one approval of the owner and does not automerge. A repository without the ruleset keeps the risk of TM-28; a deployment check finds it. EE has a separate Web UI Deployment; Plumbline has none in version 1.

Sources: review (Section 8.4, Section 8.5, Section 8.6, Section 11.3, Section 11.5, Section 11.7, Section 11.10); ADR-008, ADR-012.

## B.38 ADR-035 M1 implementation decisions

- **Status.** Accepted, 2026-11-29.
- **Context.** The integration of milestone M1 found three gaps in the specification:
  - Section 13.1.2 gave the stub job image the tag `0.0.0`. Check 3 of [Section 5.3.2](05-execution.md) refuses this image, because the tag must equal the CLI version label.
  - Rule 10 of Section 5.9.3 named an alert for exit code 80. [Section 10.5](10-operations.md) had no such alert, and Section 10.4 had no metric for it.
  - Section 5.3.2 named an optional registry read token, but [Section 9.2](09-configuration.md) had no key for it. Thus, the controller could not read a private pool image.
- **Decision.**
  - The stub job image has the tag of the pinned CLI version and the labels of the real job image. Its label `plumbline.h3x.cat/release` is `0.0.0`. The extra label `plumbline.h3x.cat/stub="true"` marks it ([Section 13.1](13-testing-milestones.md)).
  - CI and the `kind` setup build the stub and load it into the nodes. No workflow pushes it to a registry.
  - The release workflow refuses to push an image with the label `plumbline.h3x.cat/stub="true"`. Test DT-01 checks it. The image check of the dispatcher does not change.
  - The controller counts each exit code 80 of a job in `plumbline_job_wrapper_input_refused_total{pool}` (Section 10.4).
  - The alert `PlumblineWrapperInputRefused` fires on each increase in 15 min, with the severity `warning`. Its runbook is Section 10.10.19.
  - Version 1 needs a job image that the controller and the kubelet can read without credentials, as the public `ghcr.io/coderpunch/plumbline-job`.
  - The image check refuses a pool image that needs credentials. Its message tells the cause. Section 9.2 has no key for a registry token.
- **Alternatives.**
  - A stub with the tag `0.0.0` and an exception in the image check: rejected, because the tests then do not run the real check.
  - Exit code 80 only in the log: rejected, because a protocol mismatch or a changed job Secret then stays hidden.
  - A registry token key in version 1: rejected, because the Secret, its change procedure and the pull of the kubelet need their own design. A later version can add registry credentials with their own design.
- **Consequences.** A stub image cannot go to `ghcr.io` by mistake. A private job image needs a later version. The owner gets an alert for each job input that a wrapper refuses.

Sources: M1 integration of 2026-11-29 (owner records); ADR-007, ADR-022, ADR-025; Section 5.3.2, Section 5.9.3, Section 10.4, Section 10.5, Section 13.1.2.

## B.39 ADR-036 M2 implementation decisions

- **Status.** Accepted, 2026-12-04.
- **Context.** The plan of milestone M2 found gaps in the specification of `depot-kv`, `depot-http`, the depot operations of the extension API and the rate governance. The main points were these:
  - The job ACL user has the same name for each attempt. `#<hash>` only adds a password, so an old password stayed valid.
  - The failure row of step 4 of Section 5.1.5 stopped a job when one `ACL SETUSER` failed, but `depot-kv` down lets a job run without L1.
  - Section 6.7 gave the cold-L1 rule for each trust domain, but the gate and the claim filter work for each tenant.
  - `depot-http` had no error code for several refusals, no readiness rule for port 9090 and no drain rule.
  - The admin client of the extension API had no timeout, no error value for a bad answer and no TLS rule.
  - Section 6.7 had a periodic refresh of the snapshots from M1 and no rule for the refresh at dispatch.
  - The configuration had no start check for `depot.kv.jobCommands`, the `depot.http` allowlist, `rateLimits.hostBudgets` and the queues of dry-run pools.
- **Decision.**
  - `ACL SETUSER` has `resetpass` before `#<hash>` ([Section 6.3](06-depot.md)). The read-only user gets `depot.kv.jobCommands` without `set` and `del`, and the pattern `%R~`.
  - A failed `ACL SETUSER` at dispatch fails open: the job runs without `RENOVATE_REDIS_URL` ([Section 5.1](05-execution.md)). A failed `ACL DELUSER` gets no own retry; the ACL reconcile deletes the user. The reconcile also creates a missing user of a `starting` or `running` job again.
  - The controller keeps the cold state for each trust domain. A tenant is cold while one of its domains is cold. The gate applies only to pools with `depot-kv`. Only the job that started after the cold mark makes a domain warm ([Section 6.7](06-depot.md)).
  - `depot-http` has the error codes of [Section 6.6](06-depot.md), one readiness check for ports 8443 and 9090, the drain of the api role, and the timeouts of the upstream client. It ignores the proxy variables. Until M5, each `/mc/` path gets `404`.
  - The admin client calls the replicas in parallel with a timeout of 10 s, trusts only the internal CA, and gives `invalid-answer` for a bad body ([Section 7.4](07-api-reporting-events.md)). The code `depot-disabled` answers an operation whose depot part is off. A roll back and a delete lock the `repo` row.
  - The snapshots refresh at dispatch, after each job end and each 5 min during a hold. There is no other periodic refresh. `holdEnabled: false` turns off both holds ([Section 6.7](06-depot.md)).
  - The start checks CHK-22 to CHK-25 and two load warnings are in [Section 9.8](09-configuration.md).
  - The egress divisor is the setting `limits.clusterMaxJobs`. A release constant turns on the fractional `maxRequestsPerSecond` after SP-19.
- **Alternatives.**
  - `reset` in each `ACL SETUSER`: not selected. It has the same effect on the passwords, and `resetkeys` and `resetchannels` already reset the other parts. `resetpass` is the smaller change.
  - An infrastructure failure for a failed `ACL SETUSER`: rejected, because a job without L1 still gives a correct result.
  - A cold state for each tenant only: rejected, because one restart of a credential set then holds all repositories of the tenant.
  - A pool gate for `depot-http`: rejected, because FR-DEPOT-012 stops all dispatch while `depot-http` is down.
  - A configuration key for the fractional rate: rejected, because the behavior belongs to the pinned CLI.
- **Consequences.** A retry never leaves an old Valkey password valid. A `depot-kv` problem slows jobs but does not fail them. The owner gets clear refusals from `depot-http` and from the extension API. The configuration check finds a wrong depot or budget value before the start.

Sources: M2 plan of 2026-12-04 (owner records); ADR-008, ADR-009, ADR-027, ADR-030; FR-DEPOT-012; Section 5.1.5, Section 6.3, Section 6.6, Section 6.7, Section 7.4, Section 9.8.

## B.40 ADR-037 M3 implementation decisions

- **Status.** Accepted, 2026-12-05.
- **Context.** The plan of milestone M3 found gaps in the specification of the EE-compatible API, the worker queue API, the reporting and ingest, the RBAC, the API keys, the `s3` log store and the migration of M3. The main points were these:
  - The scope of the CT-04 conformance part of M3 was not clear.
  - Section 2.7 named a code generator for the REST types, but the contract file of the EE API has types that the generator cannot read.
  - Several error rows, audit rows and list rules of Section 7.2, Section 7.3, Section 8.3 and Section 8.4 had no defined result for a missing object, a no-op call or a removed repository.
  - The report operations had no rule for the source of the counts, for unknown status values and for a bad LibYears value.
  - The extension API had no exact operation IDs, no `isStale` rule and no table for the pool state.
  - The ingest had no rule for a stale or dry-run report and no limits for the values that it stores.
  - The `s3` log store had no rules for the region, the path style, the credentials and a second upload of the same attempt.
- **Decision.**
  - CT-04 at M3 covers 30 operations, including the worker queue API, the RBAC and the API keys ([Section 13.4](13-testing-milestones.md)). The list of M3 deliverables is a list of deliverables, not a list of exclusions.
  - The REST types are hand-written Go types with a small builder. The CT-04 data set comes from SQL fixtures and from the reconcile of the declared objects ([Section 7.11](07-api-reporting-events.md)). The package operations stay unrouted until M5 ([Section 2.7](02-architecture.md), [Section 7.11](07-api-reporting-events.md)).
  - An RBAC lookup failure gives `rbac-unavailable`: `503` in `strict` mode and `500` with the EE body in `ee` mode. The extension API always gives `503` ([Section 7.2](07-api-reporting-events.md)). Platform tokens get `403` on each System row of `/plumbline/v1`, and on the scoped rows when `rbac.enabled` is `false` ([Section 8.4](08-auth-rbac-ui.md)).
  - Each successful call of the worker queue API writes one audit row, also for a no-op. A missing queue gives `404`. The delete order stays: locked, assigned, in use, declared. The `main` queue always has the description `""` ([Section 7.3.3](07-api-reporting-events.md)).
  - The purge task writes the audit row of `jobs.purge` in its transaction, with the executor `api` ([Section 7.3.2](07-api-reporting-events.md), [Section 8.3](08-auth-rbac-ui.md)).
  - Reads serve removed repositories. A duplicate lower-case name resolves to the row with `removed_at IS NULL` first, then to the newest ID ([Section 7.2](07-api-reporting-events.md)).
  - `getOrgStats` reads the counts from `org_aggregate` and gives zeros without a row. Unknown status values decode to the zero value. A LibYears value is stored without change when it is valid, else as `NULL` ([Section 7.3.5](07-api-reporting-events.md), [Section 7.6](07-api-reporting-events.md)).
  - The extension API has the operation IDs, the post-run fields, the `isStale` rules and the pool fields of [Section 7.4](07-api-reporting-events.md). `isStale` is `false` for a repository that no scheduler selects. `configChecksum` is never `null`. `logLocation` is the full address. The contract file has version 1.2.0 and holds only the served operations.
  - An API key has a name of 1 to 100 Unicode code points and a lifetime with no lower limit. A duplicate scope is removed ([Section 8.3](08-auth-rbac-ui.md)).
  - The ingest does not let a late report replace the repository data of a newer job: it writes only step 4 ([Section 7.6](07-api-reporting-events.md)). For a dry run it writes no pull request rows and does not clear `repo.vulnerable_at`. It writes `job_result`, the problems, the LibYears, the dashboard and the aggregate ([Section 7.6](07-api-reporting-events.md)). It applies the value checks and limits of Section 7.6. The rollup repair works for each organization in a fenced transaction.
  - The ingest stores no value with a duplicate key or U+0000, and the writers of an organization aggregate take an advisory lock of the organization first ([Section 7.6](07-api-reporting-events.md)).
  - A fault of an authentication check gives `500` `internal`, not `401` ([Section 8.1](08-auth-rbac-ui.md)).
  - The `s3` store has the rules of [Section 3.5.2](03-data-model.md). An answer with a status of 500 or more counts as an S3 outage at start. A region whose client host differs from the host of the rules stops the start. A second upload of the same attempt replaces the log. The start check CHK-26 refuses the default credentials `minioadmin` ([Section 9.8](09-configuration.md)).
  - Migration 0002 adds `job_attempt.dry_run`, the index `job_history_repo_added` and the table `pool_state` ([Section 3.2.14](03-data-model.md)).
  - Two load warnings report `events.sinks` and `api.betaPackagesEnabled` before M5 ([Section 9.8](09-configuration.md)).
  - A task payload that a release writes also decodes in the release before. Thus the purge payload holds only `requestedBy`, and the purge task finds the `actor_kind` from the form of the actor ([Section 8.3](08-auth-rbac-ui.md), [Section 10.7](10-operations.md)).
  - A cache lifetime of `0s` in `rbac.cacheTtl` turns that cache off. `getOrgRepos` gives `403` to a caller without a scope on the organization, also when the organization has a row ([Section 8.4](08-auth-rbac-ui.md)).
  - A path segment, a cursor value, `q` and a repository name must be UTF-8 text without U+0000 ([Section 7.2](07-api-reporting-events.md), [Section 7.3.5](07-api-reporting-events.md)).
  - The ingest reads the repository cache as a stream and uses at most 10000 pull requests of the cache ([Section 7.6](07-api-reporting-events.md)).
  - The ingest reads the report as a stream and keeps only the entry of the job repository. The decoded values of the entry use at most 4 times the report limit of memory (64 MiB, initial). The decoded entries of one `plumbline-api` replica use at most 2 times this limit at one time (128 MiB, initial), from a budget that is separate from the upload budget of the job API. The ingest converts at most 100000 list elements of the entry for the dashboard and the pull requests, and it stops the JSON text of the dashboard, of `problems` and of `libYearsWithStatus` at 4 MiB each. From the debug log, it keeps at most 4 MiB of artifact errors and 1000 entries of `Datasource cache statistics`, and it writes one warning for each kind of problem, with a count (ADR-040). It compacts the pull requests of the repository cache after each 4 MiB of new titles and branch names. Each Plumbline role process (`plumbline serve`) sets the soft memory limit of the Go runtime to 90 % of the memory limit of its container. The memory limit of the `plumbline-api` container is above the sum of the memory budgets and of the memory outside them. Its initial value is 2048 MiB since ADR-040, and it was 1536 MiB before ([Section 7.5](07-api-reporting-events.md), [Section 7.6](07-api-reporting-events.md), [Section 10.2](10-operations.md), [Section 11.5](11-security.md)).
- **Alternatives.**
  - The code generator `oapi-codegen`: rejected, because it cannot read the EE contract file without changes.
  - Live counts for `getOrgStats`: rejected, because a count over all repositories of a large organization is slow, and `org_aggregate` already holds the counts.
  - An own SigV4 client for `s3`: rejected, because `minio-go` is a tested client with a small set of dependencies.
  - A new delete order of the worker queue API: rejected (critic item C-17), because clients can see the order of the error codes.
  - A lower limit of 1 min for the key lifetime: rejected (critic item C-4), because the EE API has no such limit.
  - A limit on the number of decoded values of a report: rejected, because the memory of a value depends on its type. The decoder counts the memory of the values that it keeps.
  - The upload budget of the job API for the report decode: rejected, because the ingest would then wait for the uploads, and the uploads for the ingest.
  - A cost for each converted list element in the decode limit: rejected, because the cost depends on the member, and a valid report at the report limit would then be above the limit.
  - A refusal of a report that is not valid UTF-8 at the upload: rejected, because the limits of the JSON texts also bound the stored values of a report with valid UTF-8, and the job API then needs no new refusal.
- **Consequences.** CT-04 tests all 30 operations of M3. Each refusal of the API has a defined code. The reports stay correct when a report comes late, and a dry run makes no pull request rows. The `s3` store works with each S3-compatible service that supports the path style or the virtual-host style. Each part of the memory of the ingest has a bound: the decoded entries stay in the budget, and the conversion, the debug log, the decode of the repository cache and its pull requests of each task worker have limits of their own. Section 10.2.5 has the sum of these bounds and of all other parts of the role (ADR-040), which is below the soft memory limit of the container. Thus a hostile report, debug log or repository cache cannot fill the memory of a `plumbline-api` replica with the initial values. With higher limits, the operator must raise the memory limit of the container above the new sum (Section 10.2).

Sources: M3 plan of 2026-12-05 (owner records and critic items C-1 to C-17); ADR-002, ADR-012, ADR-035, ADR-036; Section 2.7, Section 3.2, Section 3.5, Section 7.2, Section 7.3, Section 7.4, Section 7.6, Section 7.11, Section 8.1, Section 8.3, Section 8.4, Section 9.8, Section 10.2, Section 10.7, Section 11.5, Section 13.4.

## B.41 ADR-038 M4 implementation decisions

- **Status.** Accepted, 2026-12-08.
- **Context.** The plan of milestone M4 found gaps in the specification of the Web UI, the sign-in modes, the sessions, the UI security, the live log stream and the TLS options. The main points were these:
  - The UI paths had no defined path for the sign-out, the account link, the actions and the session handle, and no answer for a page request without a session in the modes `oidc` and `github`.
  - Section 8.1 gave one order of the checks for the REST paths, but the UI has no API switch and has the CSRF and origin checks.
  - The audit catalogue had no `cause` values, no limit for failed sign-ins and no `cause` key for the actions that Plumbline itself takes on a refused or undecryptable GitHub token.
  - The session rules had no rule for a GitHub account link (a change of the privilege), for a change of `rbac.oidcGroups`, for a mode that is no longer configured, and for the content of the auth cookie.
  - The live log stream had no rule for a retry of a job: the chunk `seq` started again at each attempt, so two lines could have one event `id`. It also had no rule for `Last-Event-ID` errors, a finished or pending job, a load limit and the drain.
  - The TLS options had no rule for arrays, the case of the keys, the `SNIConfig` names, a certificate that does not load, the labels of the certificate expiry metric and the client key in the environment variable.
  - The chart had no value for the certificate of the HTTPS listener and for a UI route of a generic deployment.
- **Decision.**
  - The UI ignores the API switches ([Section 7.1](07-api-reporting-events.md)). The UI pages have the write deadline of 30 s, and the UI log download and stream move it at each write. A UI form above the body limit gets the `400` page.
  - The sign-in paths are `GET /oauth/<mode>/start`, `GET /oauth/<mode>/callback`, `GET /oauth/github/link`, `POST /ui/sign-out` and `POST /ui/account/unlink`. The actions are `POST` paths under `/ui` with Post/Redirect/Get; the session handle is the base64url form of `id_hash` ([Section 8.5](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md)).
  - A page request without a session gets `303` to the sign-in page in the modes `oidc` and `github`. The UI has its own order of the checks, with the CSRF check before the route lookup ([Section 8.1](08-auth-rbac-ui.md), [Section 8.7](08-auth-rbac-ui.md)). The static files need no session. With the UI off, `/ui` and `/oauth` get the plain `404` of the REST layer. Only a `GET` or `HEAD` request for `/ui` gets `308` to `/ui/`; another method goes through the origin, session and CSRF checks.
  - In the mode `gateway`, a discovery or JWKS failure is a fault: the `503` page, never `401`, no `invalid` count and no audit row. Plumbline runs the OIDC discovery at the first need, with a backoff, and fetches the JWKS for an unknown key ID at most one time each 10 s. The mode `oidc` takes the algorithms of the discovery document and has no clock skew. The mode `gateway` checks `exp` and `nbf` itself with `ui.gateway.clockSkew`, and logs `alg` and `kid` at a new session ([Section 8.5](08-auth-rbac-ui.md)).
  - The audit catalogue has the `cause` values of [Section 8.3](08-auth-rbac-ui.md), a `cause` key for `session.sign-out` and `account.unlink`, and a limit of one `denied` `session.sign-in` row each minute for each target and cause, with the lock form of `api-key.check-failed`. A gateway request without a valid token writes no row.
  - A GitHub account link makes a new session ID. Plumbline maps the stored groups at each request. A session of a mode that is no longer configured is not valid. A new sign-in deletes the session of the incoming cookie. The groups claim is a string or an array of strings, with exact matches. A link adds only the GitHub map; the mode `github` applies the allowlist with an identity check younger than the `rbac` lifetime ([Section 8.4](08-auth-rbac-ui.md), [Section 8.5](08-auth-rbac-ui.md)). The check of a session needs no answer of GitHub, and sign-out and Unlink never need GitHub.
  - The key lines are hexadecimal and decode to 32 bytes. The stored GitHub token is a versioned JSON value whose encryption is bound to `id_hash`. The auth cookie holds the purpose, the session of a link and an expiry time that the server checks. The session cookie has the expiry of the row. The cookies keep `__Host-` and `Secure` also in the development mode ([Section 8.7](08-auth-rbac-ui.md)).
  - The return path has the strict form of [Section 8.7](08-auth-rbac-ui.md), checked at the start and at the callback.
  - The GitHub OAuth endpoints on github.com come from `platform.webUrl`. `plumbline_github_requests_total` counts the code exchange with the endpoint `/login/oauth/access_token` ([Section 10.4](10-operations.md)).
  - The screens have the rules of [Section 8.6](08-auth-rbac-ui.md): English and UTC, the state filter of the Organizations screen, `ui.pageSize` for each table with pages, avatars through `platform.LinkBuilder`, the CLI version from `pool_state`, the image digest from `pools[].image`, the license notices, the log level selector, the download headers, `ui.enableRunJob` only for `Run job`, and the bounds of `Create/Rebase`. The status counts of the Organizations screen need `org:read` or `org:write`.
  - The contract file of the extension API has the version 1.3.0 with 15 operations; the stream has the ID `streamJobLog` and the scheme `githubRoleBasedAccessControl`. The chunk `seq` counts across the attempts of a job. The stream has the rules of [Section 7.4](07-api-reporting-events.md) for `Last-Event-ID`, a pending or finished job, the 4-minute close of both endpoints, the cap of 50 streams for each replica with the code `too-many-streams`, and the drain ([Section 3.2](03-data-model.md), [Section 5.11](05-execution.md), [Section 7.2](07-api-reporting-events.md), [Section 10.1](10-operations.md), [Section 10.2](10-operations.md)).
  - The start checks CHK-11 and CHK-12 check the origin form of `ui.publicUrl`, the form of `ui.gateway.signOutPath`, `'none'` in `ui.csp.formAction` and the template of the CLI documentation link. The refused job environment names include the known TLS switches of the package managers and the five run-time CA names. The check compares the TLS switch names without regard to case, and reads `-` as `_` for the npm and Yarn names ([Section 9.8](09-configuration.md), [Section 11.8](11-security.md)).
  - The TLS file rules of [Section 11.8](11-security.md): `ca` as a string or an array, a refusal of other arrays and of keys with another case, exact `SNIConfig` names, a warning for `rejectUnauthorized` without `requestCert`, a stop of the start for a certificate that does not load and the last good certificate on a failed reload. "Each role" of FR-OPS-013 and FR-OPS-014 means each role with a plain listener. The client key in `PLUMBLINE_CLIENT_HTTPS_CONFIG` is a `file://` value. The expiry metric has the endpoints `https`, `https-<n>` and `client`.
  - The chart has `api.secretMounts.httpsTls` and `webhook.secretMounts.httpsTls`, the values `uiRoute.*`, `api.egressHosts` entries with a port, and `PLUMBLINE_HTTP_SERVER_DISABLED` in `<component>.env` with `config.existingConfigMap` ([Section 10.9](10-operations.md)). The network policy of `plumbline-api` allows the entries of `api.egressHosts` with each log store, with one `toFQDNs` rule for each port. An OIDC issuer outside the cluster belongs in the list ([Section 12.4](12-h3xinfra-deployment.md)).
  - The SecurityPolicy of the UI route has `refreshToken: true`. The apply order starts with the Keycloak client. The optional certificate of the HTTPS listener of `plumbline-api` is in [Section 12.2](12-h3xinfra-deployment.md).
  - The modules of M4 are `go-oidc` v3.21.0, `go-jose` v4.1.9 and `golang.org/x/oauth2` v0.37.0. The UI uses `tsc` without a bundler, and the compiled JavaScript is in the repository. KT-05 uses Playwright 1.63.0 ([Section 2.7](02-architecture.md), [Section 11.10](11-security.md)).
  - Plumbline stores no e-mail address of a UI user ([Section 11.9](11-security.md)). ADR-034 supersedes the UI role flag of ADR-014.
- **Alternatives.**
  - A separate `UIAuthenticator` interface: rejected (critic item C-5), because the Go block of [Section 8.1](08-auth-rbac-ui.md) already has `AuthenticateUI` in `Authenticator`.
  - A `401` page for each request without a session in the modes `oidc` and `github`: rejected, because a user then must find the sign-in page alone.
  - A required client certificate for `requestCert` alone: rejected (critic item C-4), because [Section 11.8](11-security.md) makes it optional.
  - An event for each line that is not JSON in the live log stream: rejected (critic item C-7), because Section 7.4 sends one event for each JSON line.
  - An event `id` with the attempt number: rejected, because it changes the normative `id` form. A count of `seq` across the attempts keeps it.
  - No limit of the JWKS fetches: rejected, because any caller on port 8080 could then make Plumbline fetch the JWKS for each request.
  - A new migration for the token expiry and the user ID of a link: rejected, because the versioned JSON value in `platform_token_enc` needs no DDL.
  - A Node.js stage in the image build: rejected, because `go build` and the image build then need Node.js.
- **Consequences.** The Web UI has a defined answer for each request and each refusal. A GitHub account link cannot keep an old cookie valid. The audit log shows each failed sign-in with its cause, and a caller cannot fill it with false callbacks. The live log stream gives each line of a job one `id`, also after a retry, and its load on the database stays bounded. The TLS files stop the start with a clear error instead of an unclear handshake failure.

Sources: M4 plan of 2026-12-08 (decisions Q-1 to Q-96 and critic items C-1 to C-22); decisions of the main session of 2026-12-08; ADR-012, ADR-014, ADR-018, ADR-020, ADR-023, ADR-031, ADR-034, ADR-037; Section 3.2, Section 5.11, Section 7.1, Section 7.2, Section 7.4, Section 8.1, Section 8.3, Section 8.4, Section 8.5, Section 8.6, Section 8.7, Section 9.8, Section 10.1, Section 10.4, Section 10.9, Section 11.8, Section 11.9, Section 12.1, Section 12.4, Section 12.5.

## B.42 ADR-039 M5 implementation decisions

- **Status.** Accepted, 2026-12-25.
- **Context.** The plan of milestone M5 found gaps in the specification of the package index, the GraphQL Package API, the package job trigger, the typed events and their sinks, the OSV scan, the Merge Confidence proxy, the start checks and the chart. The main points were these:
  - The index write had no rule for a bad value, no size cap and no rule for a cursor above the limit. The query SQL had parameters without a type, so PostgreSQL could not prepare it.
  - The GraphQL transport had no answer for a malformed body or a bad path, no exact cost formula and no limit for the introspection depth.
  - The typed events had no writer list for each event, no row layout, no rule for a removed sink and no rule for a poison item. Two roles could count the same lost raw chunk.
  - The OSV scan had one watermark for all ecosystems, no table for its state in a migration, no cap for the untrusted archive and no disk for the spool.
  - The Merge Confidence proxy had no rule for a redirect, a large body of an error answer, a dot segment in the escaped path, the TLS roots and the exact upstream headers.
  - FR-EVT-008 says that job VMs never reach a sink, but a job can reach each public host on TCP 443.
  - Several normative texts still described the state before M5.
- **Decision.**
  - Package index: the write condition is `api.enableReporting` and `api.betaPackagesEnabled`. The index has rules for each bad value, the caps 64, 100, 300, 300 and 4096 bytes, a cursor check at the write (skip above 1024 bytes), the credential strip of `registryUrl`, and the encoding `replacement_name = ''` for a replacement without a valid `newName`. A repository has at most 100000 usages. A usage has at most 1000 update targets, and the text values of its update targets have at most 1 MiB together. App Sync deletes the rows in batches of 1000 usages in separate fenced transactions ([Section 3.2](03-data-model.md), [Section 3.6](03-data-model.md), [Section 7.7](07-api-reporting-events.md)).
  - The query SQL casts each parameter at its declaration. One cursor encoder without HTML escapes serves REST, GraphQL and the UI ([Section 7.2](07-api-reporting-events.md)).
  - GraphQL: `405` with `Allow: POST` before the switch; `400` with a GraphqlResponse and the code `BAD_REQUEST` for a bad body or a bad path, in both modes; a parser limit of 10000 tokens and of 1000 nesting levels (`GRAPHQL_PARSE_FAILED`); at most 300 selections and no name longer than 255 bytes before the validation, and at most 100 errors in a response, with at most 1000 bytes for the message of a validation error; an introspection depth of 16; the cost `1 + children × min(max(first, 1), 10000)` with the default `first` 50, in `gqlgen` complexity units, with the subtree of `__schema` counted as every other field, computed before the executor with the cost of each named fragment once, in place of the `gqlgen` extension `FixedComplexityLimit`; a time limit checked before each field ([Section 7.7](07-api-reporting-events.md)).
  - The memory of GraphQL: the cost limit does not see the length of an alias, the lists of introspection and of `updateTargets`, and the size of the stored values, so a legal query could use more memory than the container has. Thus each operation has a memory budget of 4 KiB for each unit of `api.graphql.maxCost` (at least about 39 MiB), which counts them while it runs; above it, the answer is `200` with `data` `null` and one `COMPLEXITY_LIMIT_EXCEEDED` error. A replica serves at most 4 GraphQL requests at the same time. A page of `searchUsages` ends at 8 MiB, and the update targets of one usage have at most 1 MiB of text values, so a query with one root field and each field one time always gets its answer. A lower `api.graphql.maxCost` alone does not bound this memory, and it makes the page of a normal client smaller ([Section 7.7](07-api-reporting-events.md), [Section 10.2.3](10-operations.md)).
  - The package job trigger excludes suspended and removed organizations, writes one task row with `{repoIds, requestedBy}`, enqueues in batches of 500 with a checkpoint, and writes the audit row only for the System scope. The Packages screen has a System path and an organization path ([Section 8.3](08-auth-rbac-ui.md), [Section 8.6](08-auth-rbac-ui.md)).
  - Events: each `job_history` writer writes `job.finished`; `queue.changed` comes only from a call that changes a row; the publisher drops and counts poison items and the items of a removed sink; the publisher sets `raw_pending` to `false` when it skips a chunk, so each lost chunk counts once; with `events.sinks: []` the API takes the lease `events` once at start, runs the cleanup and releases it; the cleanup of a take changes only the items that existed when the replica started, and the retention counts only the sinks and streams of its configuration. The log sink writes JSON lines that bypass the level and format settings ([Section 3.4](03-data-model.md), [Section 7.9](07-api-reporting-events.md), [Section 10.6](10-operations.md)).
  - Kafka: the option rules, the defaults, plain absolute paths for the `ssl.*.location` keys, a client key in the legacy PEM form or in PKCS#8, and no JSON string form of the maps. These rules reduce EE-197 parity, and the owner confirms them in the record of M5 ([Section 9.8](09-configuration.md), [Appendix A](appendix-a-ee-parity.md)).
  - FR-EVT-008 means: a job Pod holds no sink credential and has no network path to an in-cluster or private-range sink. Section 11.7 records the rest as a residual risk that the owner accepted on 2026-12-25.
  - OSV scan: one watermark for each ecosystem with a lookback of 24 h and a seen set (migration 0003, [Section 3.2.15](03-data-model.md)); a schema check before the scan, because the `requiredSchema` of `plumbline-api` stays 1 (Section 3.7.3 allows a value below the `schemaVersion` of the release before, and each API code path that reads an object of the file 0002 or 0003 has a fallback); a first scan without an enqueue; a resume from the stored watermark; a spool on the emptyDir `remediate-spool` with a cap of 512 MiB and limits for the entries; the severity from the first CVSS vector that is present (`CVSS_V4`, then `CVSS_V3`, then `affected[].database_specific.cvss`; a parse failure gives `UNKNOWN`, and a present vector never falls through; `go-cvss`); the Go standard library rule; the alert `PlumblineRemediateScanFailed` ([Section 4.11](04-discovery-scheduling.md), [Section 10.5](10-operations.md)). The incremental read of `modified_id.csv` is a later option.
  - A `remediate` enqueue that the upsert of Section 3.3.2 merges into a pending entry with a higher priority keeps the reason of that entry, whether that entry came before or after the scan, so that job runs without the remediate preset and keeps `vulnerable_at`. Step 8 of the scan enqueues again each marked repository whose mark no `remediate` job covers (a pending entry, a job claimed at or after the mark, or a pending entry cancelled at or after it). The ingest clears `vulnerable_at` only after an attempt that was claimed at or after the mark ([Section 4.11.3](04-discovery-scheduling.md), [Section 7.6](07-api-reporting-events.md)).
  - The remediate scheduler has settings for each tenant (`enabled`, `minSeverity`, `spread`, `preset`), and the keys of `schedulers.remediate.orgs` name organizations of a tenant ([Section 9.2](09-configuration.md)).
  - When the remediate scheduler is on for any tenant, CHK-23 ([Section 9.8](09-configuration.md)) stops the start without these settings: `true` for `depot.http.enabled`, `api.enableReporting` and `api.betaPackagesEnabled`; the path `/<ECOSYSTEM>/all.zip` of the OSV export host in the allowlist for each ecosystem; at least one pool with `packageIndex: true`. A scan without these settings cannot read the export, or matches nothing. A start problem is better than a security feature that silently does nothing. A pool with `packageIndex: false` beside a pool with `packageIndex: true` gives a warning. A later option is an index write for remediate whatever the API switches say. It relaxes CHK-23 and breaks no valid configuration.
  - Merge Confidence: the refusal of dot segments in any escaped form, no redirect (`502`), an empty body for a large answer that is not `200`, the pass-through of each other status, the client HTTPS options of `depot-http`, no transport compression, a reduced address guard that allows private ranges for the one fixed upstream, the key `mergeConfidenceDatasources` in the job configuration, and the rules of CHK-16 ([Section 5.4](05-execution.md), [Section 6.6](06-depot.md), [Section 6.12](06-depot.md), [Section 11.12](11-security.md)).
  - The chart fails a render for a sink or a Merge Confidence upstream that the egress lists do not cover, and for a missing secret mount, with an inline configuration. The values `api.egressEndpoints` and `depotHttp.egressEndpoints` add egress to peers in the cluster ([Section 10.9](10-operations.md), [Section 12.4](12-h3xinfra-deployment.md)). The S3 host of the log store uses the same "Covered" rule; an IPv4 S3 endpoint fails the render.
  - Each generated GraphQL file starts with the source notice that `tools/gqlnotice` writes ([Section 11.10](11-security.md)). The modules of M5 are `gqlgen` v0.17.98, `gqlparser` v2.5.64, `franz-go` v1.22.4, `go-cvss` v0.6.4 and `youmark/pkcs8`; the Kafka test image is `apache/kafka:4.4.0` ([Section 2.7](02-architecture.md)).
  - No normative text describes the state before M5.
- **Alternatives.**
  - A refusal of public sink hosts by a DNS check at start: rejected, because DNS answers change.
  - One global watermark of the OSV scan: rejected, because each ecosystem export has its own delay, which can give an under-trigger.
  - A spool in `/tmp`: rejected, because a large npm export would evict the Pod instead of failing the task.
  - A `replacement` of `null` when the update has no `newName`: rejected, because the table of Section 7.7 and the MIT SDL make only `newName` nullable.
  - A refusal of only the literal `.` and `..` segments: rejected, because the upstream can normalize `%2e%2e`.
  - A source notice only in a package `doc.go`: rejected, because each generated file holds a copy of the MIT schema.
  - No render check for sinks: rejected, because a wrong egress list then fails only at run time.
  - The remediate preset for every job of a repository with `vulnerable_at`: rejected, because it needs the mark in the claim, the job configuration and the ingest, and it changes the configuration of jobs that users start.
  - A check for the merge in the scan alone: rejected, because a merge after the scan, during the spread, has the same effect.
  - A warning in place of the start problem of CHK-23: rejected, because a warning that later becomes a problem breaks configurations.
- **Consequences.** The package index has a bounded size and gives the same cursor in each interface. A bad GraphQL request gets a defined answer in both modes. The event publisher cannot block on a removed sink or a poison item, and each lost event counts once. The OSV scan does not miss an advisory of a late export and cannot fill the disk of the API. A configuration in which the OSV scan cannot read the export, or matches nothing, does not start. The Merge Confidence proxy cannot reach other Mend paths with the key of the owner. Two EE-197 forms are not accepted, and the owner confirms this reduction.

Sources: M5 plan of 2026-12-25 (decisions Q-1 to Q-104 and critic items C-1 to C-17); decisions of the main session of 2026-12-25; ADR-013, ADR-015, ADR-021, ADR-024, ADR-036, ADR-037, ADR-038; Section 2.7, Section 3.2, Section 3.3, Section 3.4, Section 3.6, Section 4.11, Section 5.4, Section 6.6, Section 6.12, Section 7.2, Section 7.6, Section 7.7, Section 7.9, Section 8.3, Section 8.6, Section 9.2, Section 9.8, Section 10.4, Section 10.5, Section 10.6, Section 10.9, Section 11.5, Section 11.7, Section 11.10, Section 11.12, Section 12.4, Appendix A.

## B.43 ADR-040 Bounded memory of the roles

- **Status.** Accepted, 2026-12-26.
- **Context.** Each role sets the soft memory limit of the Go runtime to 90 % of the memory limit of its container (ADR-037). The garbage collector then works in time, but it cannot free memory that is in use. When that memory reaches the limit of the container, the kernel stops the role. Before this record, Section 10.2.3 had a sum only for `plumbline-api`, and only for the uploads, the reports, the task workers and the GraphQL requests. An audit during M5 measured each place in the four roles where memory grows with input. It found places without a bound in each role:
  - The code of a job chose the size in most of them: the header fields of a request, the members of a repository cache, the digits of a number in a report, the length of a log line, the URLs that the mirror keeps.
  - A user with a slow client, a large webhook and a large answer of an upstream were the others.
  - A role that starts again reads the same rows of the database, so one hostile repository could stop a role again and again.
- **Decision.**
  - Each part of a role that can hold more than about 3 MiB has a bound and a row in the table of [Section 10.2.5](10-operations.md). The sum of a role stays at least 40 MiB below its soft limit, and the socket buffers of the kernel fit into the rest of the container. A test compares the table with the code and the chart, and a test of each part sends hostile input.
  - The first bound is on one unit of work: a stream in place of a list, a cut at the write or in the query, a page that ends early and gives a cursor. The second bound is on the number of the units at the same time (places). A caller waits a short time for a place, then gets `503` with `Retry-After`. A caller holds at most one place, so two waits cannot block each other.
  - Each listener has a limit for the header, for the connections, for the connections of one client address and for the socket buffers. It speaks HTTP/1.1 only. As a client, a role reads at most 64 KiB of the header of an answer ([Section 7.1](07-api-reporting-events.md)).
  - The reservation of an upload covers all copies that the upload makes, not only the body ([Section 7.5](07-api-reporting-events.md)).
  - The size of a value that goes into a `jsonb` column is the size of the text that PostgreSQL gives back. PostgreSQL writes a number with all its digits, so `1e131000` has 8 bytes in the report and 131001 bytes in the answer ([Section 7.6](07-api-reporting-events.md)).
  - The values of one job cannot hide the values of the other repositories. The LibYears of an organization keep the 200 manager names that the most repositories have, not those with the largest sums. A value below 1e-12 is stored as 0. The package index takes at most 1000 managers of one report. The index write (step 8) runs before the write of the organization (step 7), because the lock of the organization stays until the commit ([Section 7.6](07-api-reporting-events.md), [Section 7.7](07-api-reporting-events.md)).
  - A replica ingests at most two reports at the same time. The other task workers stay free for the other tasks (Section 7.6, [Section 10.2.3](10-operations.md)).
  - The webhook role reads the first 64 KiB of a body without the body budget. A client that sends slowly then holds a connection for at most 20 s, but no bytes of the budget. The inbox worker maps one delivery at a time. It claims the row with an advisory lock before it reads the body, so a second replica does not read the same body. The parser copies only the members that the map needs. A delivery that the parser refuses is final at once, because the users of GitHub choose its texts, and the deliveries of all organizations wait behind it ([Section 4.5](04-discovery-scheduling.md)).
  - The log capture of a job waits when the database is slow. The log stays on the node, so the wait loses nothing. The stored standard output of one attempt has a limit too, because one job could fill the volume of PostgreSQL ([Section 5.11](05-execution.md)).
  - The index of the HTTP cache has a limit in bytes, also during the start ([Section 6.6](06-depot.md)). The purge of a cache namespace runs in a script on the Valkey server, which returns only counts, because a job chooses the length of the key names ([Section 6.2](06-depot.md)).
  - A database connection that carried a large value does not go back to the pool, because the driver keeps the last parameters and the last row of each connection ([Section 3.1](03-data-model.md)).
  - PostgreSQL stores a repository cache without a compression of its own. Plumbline reads the value in parts, and each part of a value that PostgreSQL compressed itself costs a read from the first byte. A job can choose such a value: a restore of 32 MiB took 7 s, and it takes 0.3 s without the compression ([Section 3.2.10](03-data-model.md)).
  - The same rule applies to `depot-kv`, which is not a role of Plumbline. A job talks to Valkey directly, and with the earlier settings one job could stop it within a second. Valkey now has limits for one value, for the buffers of all connections and for the number of connections. Its allocator gives freed memory back at once, and the kernel buffers of a connection are small. Four ways to use memory went around these limits: the log of refused commands, the names of a connection, small keys that Valkey deletes too slowly for a large value, and the gaps that deleted keys leave. Each has its own setting now, and the memory limit of the container is 2048 MiB (initial, before 1536 MiB). The wrapper starts the CLI with the cache only after a full login, because a full Valkey still accepts the TCP connection ([Section 6.2](06-depot.md), [Section 6.8](06-depot.md)).
  - The memory limit of the `plumbline-api` container is 2048 MiB (initial, before 1536 MiB). The sum of its bounds is above the old soft limit, and smaller bounds would refuse genuine uploads and reports.
- **Alternatives.**
  - Only a higher memory limit: rejected, because it moves the limit, and a place without a bound reaches each limit.
  - One budget for all memory of a role: rejected, because a slow client of the Web UI could then stop the uploads of the jobs, and a wait for a second reservation can block for ever.
  - HTTP/2 with a limit for the streams: rejected, because one connection then still holds the headers of all its streams (3.9 MiB with 32 streams, measured), and the clients in the cluster gain nothing from HTTP/2.
  - Configuration keys for the bounds: rejected for now, because the bounds of a role depend on each other. An operator who changes one of them alone breaks the sum.
  - The restart after an out-of-memory stop as the only protection: rejected, because the same input comes again.
  - For `depot-kv`, one Valkey for each tenant: rejected for now. A job could still stop the Valkey of its own tenant, and each instance needs its own memory limit, certificate and users.
- **Consequences.** One hostile job, user or upstream can make a role slow for others, but it cannot stop it. Some answers are shorter than before: a list can end before its `limit` and give a cursor, a screen shows the first part of a very long list and says so, and a refused value stays as it was. During a flood, genuine requests can get `503`. A change of a limit in the configuration (`limits.uploads.*`, `depot.state.maxBytes`, `api.graphql.maxCost`) needs a new sum.

Sources: memory audit of 2026-12-26 (main session); ADR-037, ADR-038, ADR-039; Section 3.1, Section 3.2, Section 3.5, Section 4.4, Section 4.5, Section 4.11, Section 5.11, Section 6.2, Section 6.6, Section 6.12, Section 7.1, Section 7.4, Section 7.5, Section 7.6, Section 7.7, Section 7.9, Section 8.6, Section 10.2, Section 11.5.
