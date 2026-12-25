# Appendix A. EE parity map

[Contents](README.md) | Previous: [Section 13](13-testing-milestones.md) | Next: [Appendix B](appendix-b-decisions.md)

This appendix maps each feature row of the EE catalogue (r1 §1) to its treatment in Plumbline. It also gives the Plumbline rule for each EE behavior that the sources leave open (r1 §3).

A script generated the tables. It read r1 and the parts D.2 and D.3 of design.md as text. It applied the owner decision OD-4 to EE-223 to EE-227. Then it added the owner sections and the FR IDs of [Section 1.3](01-requirements.md).

## A.1 Legend and counts

Each row has one of these treatments:

| Treatment | Meaning |
| --- | --- |
| covered | Plumbline offers the EE behavior. Where EE has a contract, for example an API shape, Plumbline keeps it. |
| partial | Plumbline offers the behavior with a limit. The note gives the limit. |
| substitute | Plumbline gets the same result with a different mechanism, for example a Kata Pod for each job in place of a Worker. |
| pass-through | Plumbline sends the feature to the Mend service with the key of the owner (OD-4). |
| not covered | Plumbline does not offer this class A row. [Section 1.5](01-requirements.md) gives the reason. |
| not applicable | A class C row: a Mend product, license, term or service. |

The other columns of Section A.2 are:

- **Class.** A, B or C as r1 §0.1 defines.
- **Component.** The component names of ADR-019. "All roles" means `plumbline-webhook`, `plumbline-api` and `plumbline-controller`.
- **Owner.** The section that specifies the row. Each row has one owner section.
- **Milestone.** The milestones M0 to M7 of [Section 13.4](13-testing-milestones.md). A dash means that the row needs no work.
- **FR.** The functional requirements of [Section 1.3](01-requirements.md) that trace the row.

The counts for each class and treatment are:

| Treatment | Class A | Class B | Class C | All |
| --- | --- | --- | --- | --- |
| covered | 192 | 0 | 0 | 192 |
| partial | 14 | 0 | 0 | 14 |
| substitute | 25 | 6 | 0 | 31 |
| pass-through | 0 | 5 | 0 | 5 |
| not covered | 4 | 0 | 0 | 4 |
| not applicable | 0 | 0 | 8 | 8 |
| **All** | **235** | **11** | **8** | **254** |

OD-4 changed the counts of design.md Part D.1. The rows EE-223, EE-224, EE-225 and EE-227 moved from substitute to pass-through. EE-226 moved from covered to pass-through. ADR-033 changed the counts again after the review of 2026-11-28. EE-003, EE-071, EE-208, EE-238 and EE-241 moved from covered to partial. EE-201 to EE-205 moved from covered to substitute. ADR-031 moved the first milestone of EE-206, EE-207 and EE-208 from M6 to M4. ADR-039 moved EE-197 from covered to partial.

The first milestone of each row is:

| Milestone | M1 | M2 | M3 | M4 | M5 | M6 | M7 | None | All |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Rows | 128 | 3 | 51 | 20 | 31 | 1 | 7 | 13 | 254 |

Each section owns these rows:

| Owner | [Section 3](03-data-model.md) | [Section 4](04-discovery-scheduling.md) | [Section 5](05-execution.md) | [Section 6](06-depot.md) | [Section 7](07-api-reporting-events.md) | [Section 8](08-auth-rbac-ui.md) | [Section 9](09-configuration.md) | [Section 10](10-operations.md) | [Section 11](11-security.md) | [Section 12](12-h3xinfra-deployment.md) | Appendix A | All |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| EE rows | 10 | 60 | 35 | 4 | 76 | 26 | 0 | 24 | 10 | 1 | 8 | 254 |
| U-items | 4 | 18 | 9 | 1 | 14 | 6 | 1 | 1 | 0 | 0 | 0 | 54 |

The partial rows are EE-003, EE-029, EE-064, EE-071, EE-093, EE-098, EE-101, EE-190, EE-194, EE-197, EE-206, EE-208, EE-238 and EE-241. 4 class A rows are not in Plumbline: EE-066, EE-091, EE-235, EE-246.

The script made these checks:

- r1 has 254 unique rows from EE-001 to EE-254 and 54 U-items. design.md Part D.2 has the same rows and classes.
- The class totals are 235 A, 11 B and 8 C, as in r1 §2.
- The owner file of each row is the file that design.md Part D.2 and Part E name.
- 246 of 246 class A and B rows have one or more FRs. No class C row has an FR.
- Each FR in the column FR traces the row in [Section 1.3](01-requirements.md). Each EE row or U-item in a trace of Section 1.3 has that FR in its column FR.

A second check on 2026-11-28 compared the owner sections with the headings and the parity tables of the owner files. Each owner section exists. The owner file of each row lists the row in its own parity table. Three owner sections changed to the subsection that gives the rule: EE-213 to Section 11.4, U-45 to Section 9.9 and U-48 to Section 6.13.

Sources: r1 §0.1, §1, §2, §3; design.md Part D.0 to Part D.3, Part E; OD-4; ADR-039; Section 1.3; the parity tables of Section 3 to Section 12 (Section 10.11, Section 11.15, Section 12.11 and the others); scripts `scratchpad/plumbline/reconcile/F6/parity.py`, `uitems2.py` and `trace.py` (read the files as text with `python3 -I`).

## A.2 All rows

The table has one row for each EE feature of r1 §1.

| ID | Feature | Class | Treatment | Component | Owner | Milestone | FR | Note |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| EE-001 | Supported SCM platforms | A | covered | `plumbline-controller`, `plumbline-api` | [Section 4.1](04-discovery-scheduling.md) | M1, M7 | FR-PLAT-001, FR-PLAT-002, FR-PLAT-003 | GitHub.com in M1; GHES, GitLab, Bitbucket DC in M7 behind a platform adapter |
| EE-002 | Platform selection and API endpoint | A | covered | all roles | Section 4.1 | M1 | FR-PLAT-004 | `PLUMBLINE_PLATFORM` and `PLUMBLINE_ENDPOINT`. Plumbline stops at start if the endpoint does not end with `/`. |
| EE-003 | GitHub App credentials | A | partial | `plumbline-controller` | [Section 5.5](05-execution.md) | M1 | FR-PLAT-005 | The key file is only in `plumbline-controller` (Terraform Secret). Limit: only the PEM file form. No key in the environment, no one-line form and no `base64://` form (ADR-033). |
| EE-004 | GitHub App permissions and events | A | covered | documentation | Section 5.5 | M1 | FR-PLAT-006 | Own App name; OSS permission list (P2 §5.6) |
| EE-005 | Bot user ID for `gitAuthor` | A | covered | `plumbline-controller` | Section 4.1 | M1 | FR-PLAT-007 | Authenticated App API, stored in `platform` |
| EE-006 | GHES pagination link rewrite | A | covered | `plumbline-controller`, `plumbline-job` | Section 4.1 | M7 | FR-PLAT-008, FR-JOBCFG-004 | `RENOVATE_X_REBASE_PAGINATION_LINKS` in the job `env` file. |
| EE-007 | github.com token for changelogs | A | covered | `plumbline-job` | Section 4.1 | M7 | FR-PLAT-008 | Host rule in `config.json` when the platform is not github.com |
| EE-008 | GitLab bot account | A | covered | all roles | Section 4.1 | M7 | FR-PLAT-003 | Platform adapter |
| EE-009 | Bitbucket DC bot account | A | covered | all roles | Section 4.1 | M7 | FR-PLAT-003 | Platform adapter |
| EE-010 | Automatic webhooks (GitLab, Bitbucket DC) | A | covered | `plumbline-controller` | [Section 4.2](04-discovery-scheduling.md) | M7 | FR-PLAT-009 | Reconciled on each sync (fixes issue #762) |
| EE-011 | User agents | A | covered | all roles, `plumbline-job` | Section 4.1 | M1 | FR-PLAT-010 | `plumbline/<version>`; CLI user agent set in `config.json` |
| EE-012 | Outbound proxy and HTTP/2 | A | covered | all roles, `plumbline-job` | [Section 6.8](06-depot.md) | M1 | FR-PLAT-011 | Standard proxy variables for the roles; `enableHttp2` passthrough |
| EE-013 | GitHub installation rate-limit monitoring | A | covered | `plumbline-controller`, `depot-http` | [Section 6.7](06-depot.md) | M2 | FR-GOV-003, FR-GOV-004, FR-GOV-005 | Snapshot and dispatch hold (EE only warns). `PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED=false` gives the EE behavior. |
| EE-014 | App Sync discovery | A | covered | `plumbline-controller` | Section 4.2 | M1 | FR-DISC-001 | P2 §4.1 |
| EE-015 | App Sync schedule | A | covered | `plumbline-controller` | Section 4.2 | M1 | FR-DISC-002 | Same default cron |
| EE-016 | Sync at start-up | A | covered | `plumbline-controller` | Section 4.2 | M1 | FR-DISC-003 | Leader only; safe with many replicas |
| EE-017 | Sync mode (GitHub) | A | covered | `plumbline-controller` | Section 4.2 | M1 | FR-DISC-004 | Batch size setting (U-41) |
| EE-018 | Repository filter | A | covered | `plumbline-controller` | [Section 4.3](04-discovery-scheduling.md) | M1 | FR-DISC-005 | Same syntax; YAML list form; CLI test vectors |
| EE-019 | Enqueue at start-up | A | covered | `plumbline-controller` | Section 4.2 | M1 | FR-DISC-003 | Leader only |
| EE-020 | Organization records | A | covered | `plumbline-pg`, `plumbline-api` | Section 4.2 | M1 | FR-DISC-001 | `org` |
| EE-021 | Repository records | A | covered | `plumbline-pg`, `plumbline-api` | Section 4.2 | M1 | FR-DISC-001 | `repo` |
| EE-022 | Fork processing control | A | covered | `plumbline-controller`, `plumbline-job` | Section 4.3 | M1 | FR-DISC-006 | One name, `forkProcessing`. An unknown value stops the start (U-37). |
| EE-023 | Suspend and unsuspend | A | covered | `plumbline-controller` | Section 4.3 | M1 | FR-DISC-007 | Rule U-11 |
| EE-024 | HOT scheduler | A | covered | `plumbline-controller` | [Section 4.4](04-discovery-scheduling.md) | M1 | FR-SCHED-001, FR-SCHED-002 | P2 §4.3 |
| EE-025 | COLD scheduler | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-001, FR-SCHED-012 | Hourly recommended for coderpunch |
| EE-026 | CAPPED scheduler | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-001 | Also selects `kernel-out-of-memory` |
| EE-027 | ALL scheduler | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-001, FR-SCHED-002 | Includes `disabled` (U-06) |
| EE-028 | Scheduler values | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-003 | `always` defined (U-05) |
| EE-029 | Cron syntax and time zone | A | partial | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-004, FR-SCHED-005 | M0 selects a Go parser with a croner conformance list. Plumbline refuses `L`, `#` and `W` if the parser does not support them. |
| EE-030 | Random order of scheduled jobs | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-006 | Plus start spread |
| EE-031 | Scheduler state | A | covered | `plumbline-controller`, `plumbline-api` | Section 4.4 | M1 | FR-SCHED-007 | `scheduler_state` |
| EE-032 | Task-based cron jobs | A | covered | `plumbline-controller` | Section 4.4 | M1 | FR-SCHED-008 | Each fire is a task |
| EE-033 | Job reasons | A | covered | `plumbline-controller` | [Section 4.6](04-discovery-scheduling.md) | M1 | FR-DISC-008, FR-SCHED-009 | All 23 values; event map P2 §4.4 |
| EE-034 | Job priorities | A | covered | `plumbline-controller` | Section 4.6 | M1 | FR-SCHED-010 | Table P2 §4.5 |
| EE-035 | Scheduler queue types | A | covered | `plumbline-api` | Section 4.6 | M1 | FR-SCHED-011 | Metric labels |
| EE-036 | Webhook listener | A | covered | `plumbline-webhook` | [Section 4.5](04-discovery-scheduling.md) | M1 | FR-HOOK-001 | Own Deployment and route |
| EE-037 | Events that add a job | A | covered | `plumbline-webhook`, `plumbline-api` (inbox mapping) | Section 4.5 | M1 | FR-HOOK-004, FR-HOOK-005, FR-HOOK-013 | Event map P2 §4.4 |
| EE-038 | Signature verification | A | covered | `plumbline-webhook` | Section 4.5 | M1 | FR-HOOK-002, FR-HOOK-003 | No default secret. The skip switch exists only in a development build. |
| EE-039 | Webhook base branches | A | covered | `plumbline-api` (inbox mapping) | Section 4.5 | M1 | FR-HOOK-006 | Plus effective base branches from the report |
| EE-040 | Webhook branch prefixes | A | covered | `plumbline-api` (inbox mapping) | Section 4.5 | M1 | FR-HOOK-007 | Plus effective prefix |
| EE-041 | Webhooks for disabled repositories | A | covered | `plumbline-api` (inbox mapping) | Section 4.5 | M1 | FR-HOOK-008 | `minimal` and `full` |
| EE-042 | Repositories without Renovate | A | covered | `plumbline-api` (inbox mapping) | Section 4.5 | M1 | FR-HOOK-009 | Rule U-42 |
| EE-043 | Webhook health | A | covered | `plumbline-api` | Section 4.5 | M1 | FR-HOOK-010 | Plus metric and alert |
| EE-044 | One queue entry for each repository | A | covered | `plumbline-pg`, `plumbline-controller` | [Section 4.7](04-discovery-scheduling.md) | M1 | FR-QUEUE-001 | Also one follow-up entry while a job runs. |
| EE-045 | Enqueue result | A | covered | `plumbline-api` | Section 4.7 | M1 | FR-QUEUE-003 | Same codes |
| EE-046 | Job record | A | covered | `plumbline-pg`, `plumbline-api` | Section 4.7 | M1 | FR-QUEUE-004 | `lastAlive`, `attempts` defined (U-14) |
| EE-047 | `checkedBranches` on enqueue | A | covered | `plumbline-controller`, `plumbline-job` | Section 4.7 | M1 | FR-QUEUE-005, FR-UI-008 | Merged; passed to `config.json` |
| EE-048 | Task queue | A | covered | `plumbline-pg`, `plumbline-controller` | [Section 4.10](04-discovery-scheduling.md) | M1 | FR-QUEUE-006 | String IDs everywhere |
| EE-049 | Purge failed jobs | A | covered | `plumbline-api` (task `purge`, executor `api`) | Section 4.7 | M3 | FR-QUEUE-007 | Scope U-17; executor corrected by ADR-037 |
| EE-050 | Worker queue definitions | A | covered | `plumbline-pg`, `plumbline-api` | [Section 4.8](04-discovery-scheduling.md) | M3 | FR-QUEUE-008 | Same rules |
| EE-051 | Queue routing precedence | A | covered | `plumbline-controller` | Section 4.8 | M1 | FR-QUEUE-010 | Resolved at dequeue |
| EE-052 | Organization assignment rules | A | covered | `plumbline-api` | Section 4.8 | M3 | FR-QUEUE-011 | Same codes |
| EE-053 | Repository assignment rules | A | covered | `plumbline-api` | Section 4.8 | M3 | FR-QUEUE-011 | Same codes |
| EE-054 | Effective queue in API objects | A | covered | `plumbline-api` | Section 4.8 | M3 | FR-QUEUE-012 | Same rules |
| EE-055 | Worker queue subscription | A | substitute | `plumbline-controller` | Section 4.8 | M1 | FR-QUEUE-014 | Pools list queues in the YAML file. `all` is the wildcard. |
| EE-056 | Dequeue filter | A | substitute | `plumbline-controller` | Section 4.8 | M1 | FR-QUEUE-014 | Internal claim by the queue list of the pool. |
| EE-057 | Queue isolation | A | covered | `plumbline-controller`, chart, Terraform | Section 4.8 | M1 | FR-QUEUE-015 | Plus alert for a queue without a pool |
| EE-058 | Server and Worker split | A | substitute | all roles | [Section 5.1](05-execution.md) | M1 | FR-EXEC-001 | Controller and one Kata Pod for each job. No Worker process. |
| EE-059 | Worker loop | A | substitute | `plumbline-controller` | Section 5.1 | M1 | FR-DISP-001, FR-DISP-002, FR-EXEC-003 | Push model with `LISTEN` and `NOTIFY`. |
| EE-060 | Worker connection to the Server | A | substitute | `plumbline-api` (job API), `plumbline-job` | Section 5.5 | M1 | FR-EXEC-006 | One job API token for each job. No shared secret in a VM. |
| EE-061 | Version check | A | substitute | `plumbline-controller` | [Section 5.3](05-execution.md) | M1 | FR-DISP-006 | Image label check before dispatch. |
| EE-062 | Job payload to the Worker (`NextJob`) | A | substitute | `plumbline-controller` (job Secret) | [Section 5.2](05-execution.md) | M1 | FR-EXEC-004 | Job Secret (I-01). |
| EE-063 | Job result from the Worker (`CompleteJob`) | A | substitute | `plumbline-controller` (Pod status), `plumbline-api` (job API, ingest) | [Section 5.9](05-execution.md) | M1 | FR-EXEC-005, FR-RPT-001 | Uploads and Pod status. |
| EE-064 | Execution timeout | A | partial | `plumbline-controller` | [Section 5.6](05-execution.md) | M1 | FR-EXEC-015 | At most 3000 s (50 min), because the installation token lives 1 hour. The default is 30 min. The EE default is 60 min (Section 9.9). |
| EE-065 | Single-job Worker | A | covered | `plumbline-controller` | Section 5.1 | M1 | FR-EXEC-001 | The normal mode |
| EE-066 | Exit after inactivity | A | not covered | — | Section 5.1 | — | FR-EXEC-003 | No idle Worker exists. Thus there is nothing to stop after inactivity. |
| EE-067 | Worker file cleanup | A | substitute | `plumbline-job` | Section 5.1 | M1 | FR-EXEC-016 | Plumbline deletes the VM and its disks after each job. |
| EE-068 | Disk usage warning | A | covered | `plumbline-job`, `plumbline-controller` | Section 5.3 | M1 | FR-EXEC-014 | Wrapper `df`; same filter and threshold settings; metric |
| EE-069 | Graceful stop | A | substitute | `plumbline-controller`, `plumbline-job` | [Section 5.10](05-execution.md) | M1 | FR-EXEC-017, FR-EXEC-018 | A controller rollout never stops a job. A node drain ends the job and requeues it (U-15). |
| EE-070 | Node.js options | A | covered | `plumbline-job` | [Section 5.4](05-execution.md) | M1 | FR-EXEC-023 | `NODE_OPTIONS`, `RENOVATE_NODE_OPTIONS`; wrapper-only variable not applicable |
| EE-071 | Worker image variants | A | partial | `plumbline-job`, chart, Terraform | Section 5.3 | M1 | FR-EXEC-010 | Slim default; full image allowed for one pool. Limit: linux/amd64 only, because Kata runs only on the amd64 nodes (ADR-033). |
| EE-072 | Process-group kill | A | covered | `plumbline-job` | Section 5.3 | M1 | FR-EXEC-010 | Set in the job image |
| EE-073 | Bundled CLI version | A | covered | `plumbline-job`, `plumbline-api` | Section 5.3 | M1 | FR-EXEC-011 | One pinned version; pool override; `renovateVersion` |
| EE-074 | Worker health and metrics endpoint | A | substitute | `plumbline-controller` | Section 5.1 | M1 | FR-EXEC-012 | The controller watches the Pod. Metrics for each job. |
| EE-075 | Heartbeat and attempts | A | covered | `plumbline-controller` | Section 5.10 | M1 | FR-EXEC-019 | Lease, `last_alive`, one retry |
| EE-076 | Active job status | A | covered | `plumbline-api` | Section 5.9 | M1 | FR-EXEC-020 | — |
| EE-077 | Job termination summary | A | covered | `plumbline-controller`, `plumbline-api` | Section 5.9 | M1 | FR-EXEC-020 | Closed map P2 §5.10; extension field `plumblineOutcome` |
| EE-078 | Job report | A | covered | `plumbline-api` | Section 5.9 | M3 | FR-EXEC-020 | Closed status values |
| EE-079 | Artifact errors | A | covered | `plumbline-api` (ingest) | Section 5.9 | M3 | FR-EXEC-020, FR-RPT-012 | Redacted |
| EE-080 | Repository status | A | covered | `plumbline-controller` | Section 5.9 | M1 | FR-EXEC-020, FR-EXEC-021 | `new` internal; `kernel-out-of-memory` shown as `resource-limit` |
| EE-081 | Status derivation | A | covered | `plumbline-controller` | Section 5.9 | M1 | FR-EXEC-020 | P2 §5.10 |
| EE-082 | State filters | A | covered | `plumbline-api` | [Section 7.3](07-api-reporting-events.md) | M3 | FR-RPT-009 | — |
| EE-083 | Post-run repository info | A | covered | `plumbline-api` | [Section 7.4](07-api-reporting-events.md) | M3 | FR-RPT-010 | `isStale` defined |
| EE-084 | Status counts per org | A | covered | `plumbline-api` | [Section 7.6](07-api-reporting-events.md) | M3 | FR-RPT-011 | `org_aggregate` |
| EE-085 | More than one Server | A | covered | `plumbline-api`, `plumbline-webhook`, `plumbline-controller` | [Section 10.1](10-operations.md) | M1 | FR-OPS-001 | Stateless replicas over PostgreSQL |
| EE-086 | Primary selection | A | covered | `plumbline-controller` | Section 10.1 | M1 | FR-OPS-002 | Lease row with fencing epoch |
| EE-087 | Primary-only cron jobs | A | covered | `plumbline-controller` | Section 10.1 | M1 | FR-OPS-003 | All periodic tasks on the leader |
| EE-088 | Status on a non-primary Server | A | covered | `plumbline-api` | Section 10.1 | M1 | FR-API-013 | Full status from any replica |
| EE-089 | Load balancer | A | covered | chart, Terraform | Section 10.1 | M1 | FR-OPS-004 | Services and Envoy Gateway |
| EE-090 | Worker scale methods | A | substitute | `plumbline-controller` | [Section 10.2](10-operations.md) | M1 | FR-DISP-004 | The dispatcher creates one Pod for each job, within the cluster and pool caps. No KEDA. |
| EE-091 | SQLite | A | not covered | — | [Section 3.1](03-data-model.md) | — | FR-OPS-008 | PostgreSQL only (Q1 default). |
| EE-092 | PostgreSQL | A | covered | `plumbline-pg` | Section 3.1 | M1 | FR-OPS-005 | `PG*` variables; SSL PEM path |
| EE-093 | Amazon RDS IAM authentication | A | partial | `plumbline-pg` | Section 3.1 | M7 | FR-OPS-005 | Password authentication on CNPG. An RDS IAM provider can follow in M7. |
| EE-094 | Schema migrations | A | covered | `plumbline-pg` | [Section 3.7](03-data-model.md) | M1 | FR-OPS-006 | Forward-only, lock, expand and contract |
| EE-095 | Stored state | A | covered | `plumbline-pg` | [Section 3.2](03-data-model.md) | M1 | FR-OPS-007 | P2 §3.2 |
| EE-096 | Task ID type depends on the database | A | covered | `plumbline-pg`, `plumbline-api` | Section 3.2 | M1 | FR-QUEUE-006 | Always a string |
| EE-097 | Job log file | A | covered | `plumbline-job`, `plumbline-api` (job API) | [Section 5.11](05-execution.md) | M1 | FR-EXEC-024 | Same key layout in UTC; `LOG_CONTEXT` |
| EE-098 | Directory log store | A | partial | `plumbline-api` (log store) | [Section 3.5](03-data-model.md) | M1 | FR-RPT-014, FR-RPT-015 | The filesystem store needs one writer or an RWX volume. |
| EE-099 | S3 log store | A | covered | `plumbline-api` (log store) | Section 3.5 | M3 | FR-RPT-014, FR-RPT-016 | S3 credentials only in `plumbline-api`, never in a VM. |
| EE-100 | Log retrieval | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-RPT-013 | JSON Lines; `LogsNotFound` |
| EE-101 | Service logs | A | partial | all roles | [Section 10.6](10-operations.md) | M1 | FR-OPS-009 | No debug mode that prints secrets (r1 §4). |
| EE-102 | Log cleanup | A | covered | `plumbline-controller` | [Section 3.6](03-data-model.md) | M1 | FR-RPT-017 | All stores, S3 included |
| EE-103 | Database history cleanup | A | covered | `plumbline-controller` | Section 3.6 | M1 | FR-RPT-017 | Same defaults |
| EE-104 | API group switches | A | covered | `plumbline-api` | [Section 7.1](07-api-reporting-events.md) | M1 | FR-API-003 | Same switch set |
| EE-105 | Page size and pagination | A | covered | `plumbline-api` | [Section 7.2](07-api-reporting-events.md) | M1 | FR-API-005 | — |
| EE-106 | Error responses | A | covered | `plumbline-api` | Section 7.2 | M1 | FR-API-006 | — |
| EE-107 | Timestamps | A | covered | `plumbline-api` | Section 7.2 | M1 | FR-API-007 | — |
| EE-108 | `orgRepo` path parameter | A | covered | `plumbline-api` | Section 7.2 | M1 | FR-API-008 | Router splits at `/-/` |
| EE-109 | API compatibility policy | A | covered | `plumbline-api` | Section 7.2 | M3 | FR-API-009 | SemVer |
| EE-110 | Server version header | A | covered | `plumbline-api` | Section 7.2 | M1 | FR-API-010 | `Plumbline-Version`; EE header name only in `ee` compat mode. |
| EE-111 | Health endpoint | A | covered | all roles | [Section 7.10](07-api-reporting-events.md) | M1 | FR-API-023 | `/health` on the public listeners of `plumbline-api` and `plumbline-webhook`; `/livez` and `/readyz` on each role (ADR-033) |
| EE-112 | Internal Worker API | A | substitute | `plumbline-api` (job API) | [Section 7.5](07-api-reporting-events.md) | M1 | FR-EXEC-005, FR-API-021 | Plumbline job API on `plumbline-api` port 8444 (U-13). |
| EE-113 | `GET /metrics` (`getPrometheusMetrics`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-019 | Plus the separate metrics port. A scrape shows the Plumbline metric names. The rows EE-201 to EE-205 give the EE names as a substitute (Section 10.4, ADR-033). |
| EE-114 | `POST /system/v1/sync` (`requestAppSync`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-014 | — |
| EE-115 | `POST /system/v1/jobs/purge` (`purgeFailedJobs`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-014 | — |
| EE-116 | `POST /system/v1/jobs/add` (`enqueueRepoJob`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-014 | — |
| EE-117 | `POST /system/v1beta1/packages/graphql` (`systemPackagesGraphql`) | A | covered | `plumbline-api` | Section 7.3 | M5 | FR-API-001, FR-PKG-003 | — |
| EE-118 | `POST /system/v1beta1/packages/{datasource}/{packageName}/jobs` (`enqueueSystemPackageJobs`) | A | covered | `plumbline-api` (task worker) | Section 7.3 | M5 | FR-API-001, FR-PKG-007 | — |
| EE-119 | `GET /system/v1/status` (`getStatus`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-013 | `license` is `{}`; `build` added |
| EE-120 | `GET /system/v1/tasks/queue` (`getTaskQueue`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-014 | — |
| EE-121 | `GET /system/v1/jobs/queue` (`getJobQueue`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-014 | Optional cursor |
| EE-122 | `GET /system/v1/jobs/logs/{jobId}` (`downloadJobLogs`) | A | covered | `plumbline-api` | Section 7.3 | M1 | FR-API-001, FR-API-004, FR-API-014 | U-43 rule |
| EE-123 | `GET /system/v1/queues` (`listWorkerQueues`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | Lists `main` |
| EE-124 | `POST /system/v1/queues` (`createWorkerQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-125 | `PATCH /system/v1/queues/{queueName}` (`updateWorkerQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-126 | `DELETE /system/v1/queues/{queueName}` (`deleteWorkerQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-QUEUE-009, FR-API-001, FR-API-015 | `409` also when in use |
| EE-127 | `PATCH /system/v1/orgs/{org}/queue` (`assignOrgQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-128 | `DELETE /system/v1/orgs/{org}/queue` (`clearOrgQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-129 | `PATCH /system/v1/repos/{orgRepo}/queue` (`assignRepoQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-130 | `DELETE /system/v1/repos/{orgRepo}/queue` (`clearRepoQueue`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-015 | — |
| EE-131 | `POST /api/v1/repos/{orgRepo}/-/jobs/run` (`enqueueRepoJobPublic`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-016 | RBAC in M3; secret works in M1 |
| EE-132 | `GET /api/v1/repos/{orgRepo}/-/jobs/{jobId}` (`downloadJobLogsPublic`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-016 | — |
| EE-133 | `GET /api/v1/repos/{orgRepo}/-/jobs` (`getRepoJobs`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-016 | — |
| EE-134 | `GET /api/v1/orgs/-/libyears` (`systemLibYears`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017, FR-AUTH-011 | Filtered (U-53) |
| EE-135 | `POST /api/v1beta1/orgs/{org}/-/packages/graphql` (`orgPackagesGraphql`) | A | covered | `plumbline-api` | Section 7.3 | M5 | FR-API-001, FR-PKG-003 | — |
| EE-136 | `POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql` (`repoPackagesGraphql`) | A | covered | `plumbline-api` | Section 7.3 | M5 | FR-API-001, FR-PKG-003 | `repo:write` as EE |
| EE-137 | `POST /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs` (`enqueueOrgPackageJobs`) | A | covered | `plumbline-api` (task worker) | Section 7.3 | M5 | FR-API-001, FR-PKG-007 | — |
| EE-138 | `GET /api/v1/orgs/{org}/-/libyears` (`orgLibYears`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017 | — |
| EE-139 | `GET /api/v1/orgs/-/rate-limit` (`getOrgRateLimitSnapshots`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017, FR-RPT-008 | — |
| EE-140 | `GET /api/v1/orgs/{org}/-/rate-limit` (`getOrgRateLimitSnapshot`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017, FR-RPT-008 | `isStale` (U-51) |
| EE-141 | `GET /api/v1/repos/{orgRepo}/-/libyears` (`repoLibYears`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017 | — |
| EE-142 | `GET /api/v1/orgs` (`getOrgs`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017, FR-AUTH-011 | Filtered list (U-34) |
| EE-143 | `GET /api/v1/orgs/{org}/-/repos` (`getOrgRepos`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017 | — |
| EE-144 | `GET /api/v1/orgs/{org}` (`getOrgStats`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017 | — |
| EE-145 | `GET /api/v1/repos/{orgRepo}/-/pulls` (`getPullRequests`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-011, FR-API-017, FR-RPT-006 | `404` for an unknown repository. `[]` only in `ee` compat mode. |
| EE-146 | `GET /api/v1/repos/{orgRepo}` (`getRepositoryStats`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017, FR-API-018 | `limit` ignored (U-46) |
| EE-147 | `GET /api/v1/repos/{orgRepo}/-/dashboard` (`getRepositoryDashboard`) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-API-001, FR-API-017 | — |
| EE-148 | Report data collection | A | covered | `plumbline-api` (ingest) | Section 7.6 | M3 | FR-RPT-001 | From the CLI report and the repository cache |
| EE-149 | LibYears model | A | covered | `plumbline-api` (ingest) | Section 7.6 | M3 | FR-RPT-002 | Sums (U-28) |
| EE-150 | LibYears refresh | A | covered | `plumbline-api` (ingest), `plumbline-controller` (repair task) | Section 7.6 | M3 | FR-RPT-003 | At job completion; cron does a repair |
| EE-151 | Org report (Enterprise fields) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-RPT-004 | `ignored` defined (U-29) |
| EE-152 | Repository stats (Enterprise fields) | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-RPT-005 | — |
| EE-153 | Pull request report | A | covered | `plumbline-api` (ingest, inbox mapping) | Section 7.6 | M3 | FR-RPT-006 | Report plus webhooks |
| EE-154 | Repository dashboard model | A | covered | `plumbline-api` (ingest) | Section 7.6 | M3 | FR-RPT-007 | From branch `result` and `prBlockedBy`; tested against the issue |
| EE-155 | Rate-limit report | A | covered | `plumbline-api` | Section 7.3 | M3 | FR-GOV-005, FR-RPT-008 | — |
| EE-156 | Package index | A | covered | `plumbline-api` (ingest) | [Section 7.7](07-api-reporting-events.md) | M5 | FR-PKG-001, FR-PKG-002 | Pool switch replaces the Worker switch; no backfill by default |
| EE-157 | Scope of the endpoints | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-003 | — |
| EE-158 | `Query.searchPackages` | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-004 | — |
| EE-159 | `Query.searchUsages` | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-004 | — |
| EE-160 | `RepositoryQuery.searchUsages` | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-004 | — |
| EE-161 | Filter semantics | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-005 | — |
| EE-162 | Result types | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-005 | — |
| EE-163 | Pagination | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-005 | — |
| EE-164 | GraphQL transport | A | covered | `plumbline-api` | Section 7.7 | M5 | FR-PKG-006 | Plus depth and cost limits |
| EE-165 | Package job trigger | A | covered | `plumbline-api` (task worker) | Section 7.7 | M5 | FR-PKG-007 | Reason `package-api-request` |
| EE-166 | Beta version policy | A | covered | `plumbline-api` | Section 7.2 | M5 | FR-PKG-008 | — |
| EE-167 | Server API secret | A | covered | `plumbline-api` | [Section 8.2](08-auth-rbac-ui.md) | M1 | FR-AUTH-001, FR-AUTH-002 | No default; length check |
| EE-168 | System API allowlist | A | covered | `plumbline-api` | Section 8.2 | M3 | FR-AUTH-003, FR-UI-006 | Plus OIDC group map |
| EE-169 | RBAC bypass users | A | covered | `plumbline-api` | Section 8.2 | M3 | FR-AUTH-004 | U-32 rule |
| EE-170 | RBAC switch and platforms | A | covered | `plumbline-api` | Section 8.2 | M3, M7 | FR-AUTH-005 | GitHub in M3; Bitbucket DC in M7 |
| EE-171 | RBAC scopes and rule | A | covered | `plumbline-api` | [Section 8.4](08-auth-rbac-ui.md) | M3 | FR-AUTH-006 | — |
| EE-172 | GitHub permission map | A | covered | `plumbline-api` | Section 8.4 | M3 | FR-AUTH-007 | `triage` setting (U-33) |
| EE-173 | Bitbucket DC permission map | A | covered | `plumbline-api` | Section 8.4 | M7 | FR-AUTH-008 | — |
| EE-174 | Token types | A | covered | `plumbline-api` | Section 8.2 | M3 | FR-AUTH-009 | — |
| EE-175 | RBAC caches | A | covered | `plumbline-api` | Section 8.4 | M3 | FR-AUTH-010 | Token-hash key; shorter revocation path |
| EE-176 | Chart gap for RBAC variables | A | covered | chart, Terraform | Section 8.4 | M3 | FR-AUTH-012 | First-class values |
| EE-177 | API exposure warning | A | covered | chart, Terraform | [Section 11.2](11-security.md) | M1 | FR-OPS-004 | Public route for `/webhook` only |
| EE-178 | Web UI component | A | covered | `plumbline-api` | [Section 8.6](08-auth-rbac-ui.md) | M4 | FR-UI-001 | Embedded in `plumbline-api`. No separate UI Deployment in version 1 (ADR-034). |
| EE-179 | Backend connection | A | substitute | `plumbline-api` | Section 8.6 | M4 | FR-UI-002 | User identity. No admin secret in the UI. |
| EE-180 | Native GitHub sign-in | A | covered | `plumbline-api` | [Section 8.5](08-auth-rbac-ui.md) | M4 | FR-UI-003 | Plus OIDC |
| EE-181 | `noauth` mode | A | substitute | `plumbline-api` | Section 8.5 | M4 | FR-UI-005 | OIDC through Keycloak and gateway mode. No unauthenticated admin mode. |
| EE-182 | Sign-in page | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007 | — |
| EE-183 | Organization list | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007 | — |
| EE-184 | Repository list | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007 | — |
| EE-185 | Job history | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007 | — |
| EE-186 | Run job action | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007, FR-UI-008 | Reason `web-ui`. `ui.enableRunJob` controls only `Run job` (ADR-038). |
| EE-187 | Job log viewer | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007, FR-UI-009 | Plus live view, with the live log stream of the extension API (contract 1.3.0, ADR-038) |
| EE-188 | Dependency Dashboard tab | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-007, FR-UI-008 | `checkedBranches` |
| EE-189 | Dark and light mode | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-010 | — |
| EE-190 | CLI documentation | A | partial | `plumbline-api` | Section 8.6 | M4 | FR-UI-011 | Link to the CLI documentation of the pinned version. Plumbline does not embed it. |
| EE-191 | Access by RBAC | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-012 | — |
| EE-192 | Web UI settings | A | covered | `plumbline-api` | Section 8.6 | M4 | FR-UI-013 | `PLUMBLINE_UI_*` names |
| EE-193 | Web UI probes and Service | A | covered | `plumbline-api`, chart, Terraform | Section 8.6 | M4 | FR-UI-014 | `/readyz`, `/livez` |
| EE-194 | Enable events | A | partial | `plumbline-api` (event publisher) | [Section 7.9](07-api-reporting-events.md) | M5 | FR-EVT-002, FR-EVT-003, FR-EVT-009 | franz-go. Plumbline accepts only the mapped librdkafka keys. `ssl.key.password` decrypts a client key in the legacy PEM form or in PKCS#8 (ADR-039). |
| EE-195 | Topic | A | covered | `plumbline-api` (event publisher) | Section 7.9 | M5 | FR-EVT-003, FR-EVT-004 | Default `plumbline-events`. A topic that does not exist does not stop jobs. |
| EE-196 | Record content and key | A | covered | `plumbline-api` (event publisher), `plumbline-controller` (log stream) | Section 7.9 | M5 | FR-EVT-005 | Same JSON log line value, with the field `org` as in EE (ADR-033); key candidates |
| EE-197 | `file://` and `base64://` values | A | partial | `plumbline-api` (event publisher) | Section 7.9 | M5 | FR-EVT-006 | The `ssl.*.location` keys take a plain absolute path, and a whole map as one string with a JSON object is not accepted (ADR-039). The owner confirms this reduction in the record of M5. |
| EE-198 | Metrics switch | A | covered | all roles | [Section 10.4](10-operations.md) | M1 | FR-OPS-010 | Plus ServiceMonitor |
| EE-199 | Server Node.js runtime metrics | A | substitute | all roles | Section 10.4 | M1 | FR-OPS-010 | Go runtime metrics. |
| EE-200 | Worker Node.js runtime metrics | A | substitute | `plumbline-controller` | Section 10.4 | M1 | FR-EXEC-012, FR-OPS-012 | Resource metrics for each job. CPU and memory come from the kubelet series of the Pod sandbox through recording rules (ADR-031). `job_history.peak_memory_bytes` stays `NULL` in v1. Test T8 confirms the series for Kata Pods. FR-EXEC-012 is in M1. FR-OPS-012 with these rules is in M2. |
| EE-201 | `mend_renovate_queue_size` | A | substitute | `plumbline-api` | Section 10.4 | M1 | FR-OPS-011 | `plumbline_queue_size`. Plumbline does not export the EE name. A recording rule of the chart gives it (ADR-033). |
| EE-202 | `mend_renovate_queue_max_wait` | A | substitute | `plumbline-api` | Section 10.4 | M1 | FR-OPS-011 | `plumbline_queue_max_wait`. Plumbline does not export the EE name. A recording rule of the chart gives it (ADR-033). |
| EE-203 | `mend_renovate_worker_queue_size` | A | substitute | `plumbline-api` | Section 10.4 | M1 | FR-OPS-011 | `plumbline_worker_queue_size`. Plumbline does not export the EE name. A recording rule of the chart gives it (ADR-033). |
| EE-204 | `mend_renovate_worker_queue_max_wait` | A | substitute | `plumbline-api` | Section 10.4 | M1 | FR-OPS-011 | `plumbline_worker_queue_max_wait`. Plumbline does not export the EE name. A recording rule of the chart gives it (ADR-033). |
| EE-205 | `mend_renovate_job_wait_time` | A | substitute | `plumbline-controller` | Section 10.4 | M1 | FR-OPS-011 | Summary and histogram under the Plumbline name; a recording rule gives the EE name (ADR-033). Section 10.4 puts the metric in the controller, because the leader makes each claim. |
| EE-206 | Server HTTPS listener | A | partial | all roles | [Section 11.8](11-security.md) | M4 | FR-OPS-013 | Go TLS subset of `ServerHttpsConfig`. Plumbline refuses the options that only Node.js knows. |
| EE-207 | Plain HTTP off | A | covered | all roles | Section 11.8 | M4 | FR-OPS-014 | — |
| EE-208 | Client HTTPS options | A | partial | all roles | Section 11.8 | M4 | FR-JOBCFG-008, FR-OPS-015 | CAs added; `replaceSystemCAs` gives EE behavior. Limit: `rejectUnauthorized` can only be `true`; `passphrase` and `pfx` are refused (Section 11.8, ADR-033). |
| EE-209 | Worker to Server TLS | A | substitute | `plumbline-api` (job API TLS), `plumbline-job` | Section 11.8 | M1 | FR-EXEC-006, FR-OPS-016 | Job API over TLS. Each job gets the internal CA at run time through its Secret (ADR-027). |
| EE-210 | Web UI TLS | A | covered | `plumbline-api` | Section 11.8 | M4 | FR-OPS-017 | — |
| EE-211 | TLS example | A | covered | documentation | Section 11.8 | M6 | FR-OPS-018 | cert-manager example |
| EE-212 | Read-only root file system | A | covered | all roles, `plumbline-job` | Section 5.2 | M1 | FR-EXEC-022 | Default on for every role |
| EE-213 | Pod security defaults | A | covered | chart, Terraform | [Section 11.4](11-security.md) | M1 | FR-OPS-019 | Stricter; VAP for job Pods |
| EE-214 | Vulnerability fix pull requests | B | substitute | `plumbline-api` (`remediate-scan` task), `plumbline-controller` (enqueue) | [Section 4.11](04-discovery-scheduling.md) | M5 | FR-SUB-001, FR-SUB-002, FR-SUB-007 | OSV scan and the CLI option `osvVulnerabilityAlerts` (Q5: on, minimum severity `HIGH`). Section 4.11 lists the limits against Mend Remediate (ADR-033). |
| EE-215 | Supported managers and transitive fixes | B | substitute | `plumbline-job` | Section 4.11 | M5 | FR-SUB-001 | CLI coverage. Transitive coverage: not measured. |
| EE-216 | Configuration levels | B | substitute | `plumbline-controller` (job configuration overlay) | Section 4.11 | M5 | FR-SUB-003 | Security preset as the top layer for `remediate` jobs. |
| EE-217 | Workflow rules | B | substitute | `plumbline-api` (`remediate-scan` task) | Section 4.11 | M5 | FR-SUB-004 | Organization policy and `packageRules`. No `.whitesource` file. No rule on a CVSS score, only the four severity names (Section 4.11). |
| EE-218 | Remediate settings | B | substitute | `plumbline-controller` | Section 4.11 | M5 | FR-SUB-005 | No Mend controller. OSV scheduler settings. |
| EE-219 | Mend SCA prioritization | B | substitute | `plumbline-controller` (priority boost) | Section 4.11 | M5 | FR-SUB-006 | Priority boost from OSV and the package index. |
| EE-220 | `remediate` job reason | A | covered | `plumbline-controller` | Section 4.11 | M5 | FR-SUB-002 | Priority 85 (ADR-021). |
| EE-221 | Changes from Classic Remediate | C | not applicable | — | Section A.4 | — | — | Mend product history. Not applicable. |
| EE-222 | HeroDevs replacement preset | A | covered | `plumbline-job` | Section 5.4 | M1 | FR-JOBCFG-007 | Normal preset resolution |
| EE-223 | Merge Confidence Workflows | B | pass-through | `plumbline-controller` (job configuration), `depot-http` (Merge Confidence proxy) | [Section 7.8](07-api-reporting-events.md) | M5 | FR-SUB-008, FR-SUB-010 | OD-4: pass-through to the Mend Merge Confidence API with the Mend key of the owner, which stays in `depot-http`. |
| EE-224 | Merge Confidence API contract (CLI side) | B | pass-through | `depot-http` (Merge Confidence proxy) | Section 7.8 | M5 | FR-SUB-008, FR-SUB-009, FR-SUB-010, FR-SUB-012 | OD-4: the proxy forwards only the two CLI paths; jobs get a non-secret placeholder token. |
| EE-225 | `matchConfidence` and the confidence status check | B | pass-through | `plumbline-job` | Section 7.8 | M5 | FR-SUB-014 | Works through the proxy without a CLI change. |
| EE-226 | Merge Confidence badges | B | pass-through | — | Section 7.8 | — | FR-SUB-015 | The public badge preset links direct to Mend; no Plumbline part and no key. |
| EE-227 | Supported datasources | B | pass-through | `plumbline-controller` (job configuration) | Section 7.8 | M5 | FR-SUB-016 | The job gives `mergeConfidenceDatasources` to the CLI; the CLI `allowedValues` limit the list. |
| EE-228 | Global `config.js` | A | substitute | `plumbline-controller` | Section 5.4 | M1 | FR-JOBCFG-002 | JSON or YAML admin configuration for each pool, tenant and rule, merged into `config.json`. No `config.js`. |
| EE-229 | `RENOVATE_*` environment | A | covered | `plumbline-controller`, `plumbline-job` | Section 5.4 | M1 | FR-JOBCFG-001, FR-JOBCFG-004 | Options in `config.json`; `RENOVATE_X_*` through the `env` file |
| EE-230 | `.npmrc` | A | covered | `plumbline-job` | Section 5.4 | M1 | FR-JOBCFG-005 | `npmrc` option from a Secret |
| EE-231 | `PIP_INDEX_URL` | A | covered | `plumbline-job` | Section 5.4 | M1 | FR-JOBCFG-004 | `env` file |
| EE-232 | CLI options that the Server sets | A | covered | `plumbline-controller` | Section 5.4 | M1 | FR-JOBCFG-001 | Fixed keys of `config.json` |
| EE-233 | Repository cache | A | covered | `plumbline-api` (job API), `plumbline-pg` (`depot-state`) | [Section 6.2](06-depot.md) | M2 | FR-DEPOT-004 | Always on; brokered `local` type |
| EE-234 | Shared package cache (Redis) | A | covered | `depot-kv`, `plumbline-controller` (ACL users) | Section 6.2 | M2 | FR-DEPOT-001 | Extended into the depot |
| EE-235 | TLS verification switches | A | not covered | — | Section 11.8 | — | FR-JOBCFG-008 | Plumbline refuses these switches (r1 §4), and also the known switches of the package managers and the five run-time CA names (Section 11.8.3, ADR-038). A CA bundle covers internal hosts. |
| EE-236 | Global-only options | A | covered | `plumbline-controller` | Section 5.4 | M1 | FR-JOBCFG-003 | Global configuration for each pool and organization. |
| EE-237 | Encrypted secrets key | A | covered | `plumbline-job` | [Section 11.3](11-security.md) | M1 | FR-JOBCFG-006 | `privateKey` in `config.json` |
| EE-238 | Images | A | partial | chart, Terraform | [Section 10.9](10-operations.md) | M1 | FR-OPS-020 | Own attested images. Limit: the job image is linux/amd64 only (Section 10.9, ADR-033). |
| EE-239 | Image runtime facts | A | substitute | `plumbline-job` | Section 10.9 | M1 | FR-OPS-020 | Own images. The job image keeps user 12021. |
| EE-240 | Helm chart structure | A | covered | chart, Terraform | Section 10.9 | M1 | FR-OPS-021 | No shared PVC |
| EE-241 | Worker pools in the chart | A | partial | chart, Terraform | Section 10.9 | M1 | FR-CFG-008, FR-OPS-021 | Pools in values. Limit: a closed set of pool keys. A job Pod has no free `nodeSelector`, `tolerations`, `affinity`, extra volumes or init containers (Section 9.2, ADR-033). |
| EE-242 | Chart Secrets | A | covered | chart, Terraform | Section 10.9 | M1 | FR-OPS-021 | Own names; Sealed Secrets |
| EE-243 | Chart value pitfalls | A | covered | chart, Terraform | Section 10.9 | M1 | FR-CFG-002 | `values.schema.json` |
| EE-244 | Chart availability gaps | A | covered | chart, Terraform | [Section 12.4](12-h3xinfra-deployment.md) | M1 | FR-OPS-021, FR-OPS-022 | Rolling updates (the controller with `maxSurge: 0`, Section 10.9, ADR-027), network policies and a ServiceMonitor; no PodDisruptionBudget (h3xinfra rule). |
| EE-245 | Chart distribution | A | covered | chart, Terraform | Section 10.9 | M1 | FR-OPS-023 | OCI chart on GHCR. The chart version equals the application version. |
| EE-246 | Docker Compose examples | A | not covered | — | Section 10.9 | — | FR-OPS-008 | Kubernetes only (Q1 default). |
| EE-247 | Release and version policy | A | covered | chart, Terraform | Section 10.9 | M1 | FR-OPS-024 | SemVer |
| EE-248 | License key | C | not applicable | — | Section A.4 | — | — | Plumbline has no license key. |
| EE-249 | Terms of Service consent | C | not applicable | — | Section A.4 | — | — | Plumbline shows its own license and the AGPL notice of the CLI. |
| EE-250 | License object in status | C | not applicable | — | Section A.4 | — | — | `license` is `{}`, and a `build` object gives the version facts (EE-119). |
| EE-251 | Remediate activation key | C | not applicable | — | Section A.4 | — | — | A normal setting turns the OSV `remediate` scheduler on (EE-218). |
| EE-252 | Mend helpdesk and SLAs | C | not applicable | — | Section A.4 | — | — | Not applicable. |
| EE-253 | Purchase and price | C | not applicable | — | Section A.4 | — | — | Not applicable. |
| EE-254 | Retired Mend product names | C | not applicable | — | Section A.4 | — | — | Plumbline never reads `RENOVATE_TOKEN` or `RENOVATE_PLATFORM` from its own environment. |

Sources: r1 §1; design.md Part D.2; OD-4; [Section 1.3](01-requirements.md); ADR-037, ADR-038, ADR-039.

## A.3 Rules for the undocumented EE behaviors

r1 §3 lists 54 EE behaviors that the sources do not document (gap) or document in two different ways (conflict). Plumbline has one rule for each. Each rule is a design decision (design.md Part D.3).

| U | Type | Rule | Owner | FR |
| --- | --- | --- | --- | --- |
| U-01 | conflict | The EE excerpt numbers win; `api-request` and `web-ui` are the highest (ADR-021). | [Section 4.6](04-discovery-scheduling.md) | FR-SCHED-010 |
| U-02 | gap | The numbers of ADR-021 apply, with three changes against P2: `package-api-request` 25, `remediate` 85 and `repositories-added-sync` 60. | Section 4.6 | FR-SCHED-010 |
| U-03 | gap | GitHub event map of P2 §4.4 with the P3 §4.3 refinements (ADR-021); GitLab and Bitbucket maps in M7. | [Section 4.5](04-discovery-scheduling.md) | FR-HOOK-004 |
| U-04 | gap | One time zone setting, default `UTC`. | [Section 4.4](04-discovery-scheduling.md) | FR-SCHED-005 |
| U-05 | gap | `always` = enqueue again when the job ends, at least 5 min after the last start. | Section 4.4 | FR-SCHED-003 |
| U-06 | conflict | ALL includes `disabled` repositories. | Section 4.4 | FR-SCHED-002 |
| U-07 | gap | `new` = no finished job; internal; the EE API shows `unknown`; HOT selects it. | Section 4.4 | FR-SCHED-001, FR-SCHED-002, FR-EXEC-021 |
| U-08 | gap | Status map of ADR-022. | [Section 5.9](05-execution.md) | FR-EXEC-020 |
| U-09 | gap | A closed `outcome` enum and its map to `TerminationSummary`; Plumbline never sets `error-fetching-new-job`. | Section 5.9 | FR-EXEC-020 |
| U-10 | gap | `isStale` = the last finished job is older than two intervals of the scheduler that selects the repository. | [Section 7.4](07-api-reporting-events.md) | FR-RPT-010 |
| U-11 | gap | Suspend deletes the `pending` jobs and skips schedules; unsuspend enqueues one `unsuspend` job for each enabled repository. | [Section 4.3](04-discovery-scheduling.md) | FR-DISC-007 |
| U-12 | gap | `installed` for a new installation, `repositories-added` for the `installation_repositories` webhook, `repositories-added-sync` for a new repository that App Sync finds. | [Section 4.2](04-discovery-scheduling.md) | FR-DISC-008 |
| U-13 | gap | Plumbline job protocol: the job Secret (I-01) and the job API (I-02). | [Section 5.2](05-execution.md) | FR-EXEC-004, FR-EXEC-005, FR-API-021, FR-API-022 |
| U-14 | gap | Changed: the controller leader owns all active jobs, `last_alive` is the newest stdout chunk time, `attempts` counts claims, and infrastructure failures get one retry. | [Section 5.10](05-execution.md) | FR-QUEUE-004, FR-EXEC-002, FR-EXEC-019 |
| U-15 | gap | The wrapper handles `SIGTERM` (partial log upload, exit 143); controller updates never stop jobs; a drain requeues the job. | Section 5.10 | FR-EXEC-017, FR-EXEC-018 |
| U-16 | gap | Not offered (no idle Worker). | [Section 5.1](05-execution.md) | FR-EXEC-003 |
| U-17 | gap | A purge deletes `pending` entries of removed, disabled or suspended repositories and writes `purged` history rows; old history stays. Adoption handles an active entry without a Pod (Section 5.10). A suspend or a removal stops active jobs with the outcome `cancelled` (ADR-026). | [Section 4.7](04-discovery-scheduling.md) | FR-QUEUE-007 |
| U-18 | gap | Lease row with an epoch; TTL 15 s; renewal each 5 s (ADR-005). | [Section 3.4](03-data-model.md) | FR-OPS-002 |
| U-19 | gap | All periodic tasks run on the controller leader; the event publisher uses the API lease `events`. | [Section 10.1](10-operations.md) | FR-OPS-003 |
| U-20 | gap | Any replica returns the full status. | [Section 7.3](07-api-reporting-events.md) | FR-API-013 |
| U-21 | gap | A delete fails with `409` while the queue is locked, assigned, used by `pending` jobs or declared in the YAML file. | [Section 4.8](04-discovery-scheduling.md) | FR-QUEUE-009, FR-API-015 |
| U-22 | gap | `locked` is delete protection only; the list includes `main`. | Section 4.8 | FR-QUEUE-008 |
| U-23 | gap | One claim order over all queues of a pool: priority, then tenant round robin, then organization round robin, then age. | [Section 4.9](04-discovery-scheduling.md) | FR-DISP-003 |
| U-24 | gap | Plumbline resolves the queue at dequeue time. | Section 4.8 | FR-QUEUE-010 |
| U-25 | gap | Typed events with a schema version, delivery one or more times and a backlog of at most 7 days (ADR-015). | [Section 7.9](07-api-reporting-events.md) | FR-EVT-001, FR-EVT-002, FR-EVT-007 |
| U-26 | gap | EE key layout for S3 and filesystem stores; one TTL cleanup for every store. | [Section 3.5](03-data-model.md) | FR-RPT-014, FR-RPT-017 |
| U-27 | gap | UTC names; `404` with the message `log expired`. | Section 3.5 | FR-EXEC-024, FR-RPT-013 |
| U-28 | gap | Organization and system LibYears are sums of repository values. | [Section 7.6](07-api-reporting-events.md) | FR-RPT-002 |
| U-29 | gap | Counters from the report and the webhooks change after each job; `ignored` counts closed bot pull requests without merge that Renovate keeps ignored. | Section 7.6 | FR-RPT-004 |
| U-30 | gap | The ingest replaces the index rows of a repository at each indexed job and deletes them with the repository. | [Section 7.7](07-api-reporting-events.md) | FR-PKG-001, FR-PKG-002 |
| U-31 | gap | Changed: reason `package-api-request`, priority 25, normal queue routing. | Section 7.7 | FR-PKG-007 |
| U-32 | conflict | OA rule: other tokens fall through to RBAC. | [Section 8.2](08-auth-rbac-ui.md) | FR-AUTH-004 |
| U-33 | conflict | `triage` = `repo:read`; a setting gives the OA rule. | [Section 8.4](08-auth-rbac-ui.md) | FR-AUTH-007 |
| U-34 | gap | Lists filter to accessible items. | Section 8.4 | FR-AUTH-011 |
| U-35 | gap | Sessions in PostgreSQL; default lifetime 12 h; the UI uses the API with the user identity. | [Section 8.5](08-auth-rbac-ui.md) | FR-UI-002, FR-UI-004 |
| U-36 | gap | Changed by OD-4: Plumbline offers no `auto` token; the Mend key stays in `depot-http`, and jobs get a non-secret placeholder token. | [Section 7.8](07-api-reporting-events.md) | FR-SUB-010 |
| U-37 | conflict | One name, `forkProcessing` (`PLUMBLINE_FORK_PROCESSING`); unknown values stop the start. | Section 4.3 | FR-DISC-006 |
| U-38 | gap | Refuse dispatch to an image with an unsupported CLI version label. | [Section 5.3](05-execution.md) | FR-DISP-006 |
| U-39 | gap | The controller applies forward-only, expand-and-contract migrations at start under an advisory lock for the migration only; a binary refuses an older schema. | [Section 3.7](03-data-model.md) | FR-OPS-006 |
| U-40 | gap | OSV `remediate` scheduler; no Mend controller. | [Section 4.11](04-discovery-scheduling.md) | FR-SUB-001, FR-SUB-005 |
| U-41 | gap | Batch size setting; default one installation for each task. | Section 4.2 | FR-DISC-004 |
| U-42 | gap | A repository "has Renovate" when it is in the database and enabled. | Section 4.5 | FR-HOOK-009 |
| U-43 | gap | The System switch gates the operation; `latest` without a repository gives `400`. | Section 7.3 | FR-API-004 |
| U-44 | gap | `/livez` = process alive; `/readyz` = database reachable and schema current; `/health` = `/readyz`. | [Section 7.10](07-api-reporting-events.md) | FR-API-023 |
| U-45 | gap | Product defaults: plain HTTP on, RBAC off, alternative avatars off, pagination rewrite off. The coderpunch values turn RBAC on. | [Section 9.9](09-configuration.md) | FR-AUTH-005, FR-CFG-007 |
| U-46 | gap | `Sha` has no use; `GET /api/v1/repos/{orgRepo}` accepts `limit` and ignores it. | Section 7.3 | FR-API-018 |
| U-47 | conflict | No cleanup directory list (one VM for each job). | Section 5.1 | FR-EXEC-016 |
| U-48 | conflict | Not needed, because the job API brokers a `local` repository cache. | [Section 6.13](06-depot.md) | FR-DEPOT-004 |
| U-49 | conflict | Aggregates update at job completion; a repair task runs on the API and OA default cron `20 * * * *`. | Section 7.6 | FR-RPT-003 |
| U-50 | conflict | Merge Confidence is off until the owner configures a Mend key (OD-4). | Section 7.8 | FR-SUB-013 |
| U-51 | gap | Stale = older than the stale-after setting (default 10 min). | Section 7.3 | FR-GOV-003, FR-RPT-008 |
| U-52 | conflict | Disk warning threshold `0` turns the warning off. | Section 5.3 | FR-EXEC-014 |
| U-53 | gap | System LibYears cover only the organizations where the caller has `org:write`. | Section 8.4 | FR-AUTH-011 |
| U-54 | gap | RBAC cache key = SHA-256 of the token; identity TTL 1 h; each scope refresh checks the token. | Section 8.4 | FR-AUTH-010 |

Sources: r1 §3; design.md Part D.3; OD-4; [Section 1.3](01-requirements.md).

## A.4 Class C rows

These 8 rows are about Mend as a vendor. They do not apply to a product that is not from Mend (r1 §0.1).

| ID | Feature | What Plumbline does |
| --- | --- | --- |
| EE-221 | Changes from Classic Remediate | Mend product history. Not applicable. |
| EE-248 | License key | Plumbline has no license key. |
| EE-249 | Terms of Service consent | Plumbline shows its own license and the AGPL notice of the CLI. |
| EE-250 | License object in status | `license` is `{}`, and a `build` object gives the version facts (EE-119). |
| EE-251 | Remediate activation key | A normal setting turns the OSV `remediate` scheduler on (EE-218). |
| EE-252 | Mend helpdesk and SLAs | Not applicable. |
| EE-253 | Purchase and price | Not applicable. |
| EE-254 | Retired Mend product names | Plumbline never reads `RENOVATE_TOKEN` or `RENOVATE_PLATFORM` from its own environment. |

Sources: r1 §1.22, §1.27; design.md Part D.2.

## A.5 Features beyond parity

Plumbline also has these features. EE does not document them.

| Feature | FR | Source |
| --- | --- | --- |
| One Kata microVM for each run, with no state that survives into the next run | FR-EXEC-001, FR-EXEC-016 | ADR-006 |
| Depot L1: a shared package cache for each trust domain, with one Valkey ACL user for each job | FR-DEPOT-001, FR-DEPOT-002, FR-DEPOT-003 | ADR-009 |
| Depot L2: `depot-http`, a mirror cache with single flight for tool files and the OSV database | FR-DEPOT-006 to FR-DEPOT-013 | ADR-009 |
| Depot L3: a brokered repository cache, which keeps the ETags for `304` answers from GitHub | FR-DEPOT-004, FR-DEPOT-005 | ADR-009; r2 §0 |
| Fleet rate governance: computed host rules, a dispatch hold from `GET /rate_limit`, the cold-L1 rule and a content-creation counter | FR-GOV-001 to FR-GOV-007 | ADR-009 |
| One follow-up run when a trigger arrives during a run | FR-QUEUE-002 | ADR-004 |
| A webhook debounce: a burst of events gives one run | FR-HOOK-011 | ADR-004 |
| Webhook deliveries again after an intake outage | FR-HOOK-012 | P1 §4.1 |
| A token for one repository in each job, revoked at the job end | FR-EXEC-007, FR-EXEC-008, FR-EXEC-009 | ADR-008 |
| Job cancel and a live log view | FR-EXEC-026, FR-UI-009 | ADR-014, ADR-022 |
| Typed events with a schema version and an outbox | FR-EVT-001, FR-EVT-007 | ADR-015 |
| OIDC sign-in through Keycloak, gateway mode and Plumbline API keys | FR-UI-003, FR-UI-005, FR-AUTH-013 | ADR-012 |
| Declared queues in Git that the API cannot change | FR-QUEUE-013 | ADR-016 |
| An alert for a queue without a pool and for repeated infrastructure failures | FR-QUEUE-015, FR-EXEC-019 | ADR-022 |

Sources: design.md Part A (ADR-004, ADR-008, ADR-009, ADR-012, ADR-014, ADR-015, ADR-016, ADR-022), Part E.1; r2 §0; P1 §4.1; [Section 1.3](01-requirements.md).
