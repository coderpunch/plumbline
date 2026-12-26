# Plumbline specification

Plumbline is a self-hosted, scalable orchestrator for the Renovate OSS CLI. It offers all features of Mend Renovate Enterprise Edition (EE) and runs on Kubernetes. It runs each Renovate job in its own Kata Containers microVM. A dedicated shared cache of upstream packages, the depot, cuts repeated upstream requests and rate-limit hits.

The product name is "Plumbline, an orchestrator for Renovate". Plumbline must not look like "the real Renovate app" or like a Mend product (ADR-019).

## Purpose and scope

This specification tells what Plumbline must do and how its parts work. It is the input for the build of the new repository `coderpunch/plumbline` (OD-1).

The specification covers these items:

- Each EE feature of class A, and a substitute or a pass-through for each class B feature ([Appendix A](appendix-a-ee-parity.md)).
- The run of each Renovate job in one Kata microVM ([Section 5](05-execution.md)).
- The depot and the fleet rate governance ([Section 6](06-depot.md)).
- The EE REST API, the GraphQL Package API, the Web UI and the events ([Section 7](07-api-reporting-events.md), [Section 8](08-auth-rbac-ui.md)).
- The reference deployment on h3xinfra ([Section 12](12-h3xinfra-deployment.md)).
- GitHub.com first. GitHub Enterprise Server, GitLab and Bitbucket Data Center follow in milestone M7 (OD-2).

[Section 1.5](01-requirements.md) lists the items that are out of scope. The readers are the owner and the developers and reviewers of Plumbline.

Sources: ctx (request, product scope); OD-1, OD-2; ADR-019; design.md Part E.

## Status and baselines

| Item | Value | Source |
| --- | --- | --- |
| Status | Draft 0.2, 2026-11-28. Draft 0.2 has the resolutions of the specification review (ADR-025 to ADR-034). | [Section B.1](appendix-b-decisions.md) |
| Location | `docs/specification/` in the repository `coderpunch/plumbline`. Draft 0.1 came from `docs/plumbline-specification/` in the `h3xinfra-private` checkout. | ctx |
| EE parity baseline | Mend Renovate EE `15.12.0` (Server, Worker, Web UI), chart `mend-renovate-enterprise-edition` `10.12.0`, bundled Renovate CLI `44.249.1` | Renovate spec Section 7.1; renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L3-L4 |
| Mend documentation, charts and OpenAPI | Clone `renovate-ce-ee` at `e0b0aba1cf7c` (2026-11-19). The OpenAPI file has 35 operations. | r1 §0.4 |
| Renovate OSS CLI | `renovatebot/renovate`, branch `main`, commit `317eb0752dd7` (2026-11-28 02:21Z). This commit is one commit after the tag `45.3.2` (`45.3.2+1`). | Renovate spec Section 2.1 |
| Prior art | `mogenius-renovate-operator` at `b8be46c` (2026-11-26), MIT license | r4 §2; ADR-001 |
| Prototype of the owner | `h3xcat/renovate-orchestrator` at `9a1b608` (2026-07-16), Go. It is the main code source (OD-1). | OD-1; prototype:go.mod:L1 |
| Environment | `h3xinfra-private` at `b20961b`. k3s v1.37.2, Kata Containers 4.4.0 on the three MS-01 nodes, RuntimeClass `kata-ci`. | ctx |

Plumbline uses this CLI version policy (ADR-007):

- Each Plumbline version pins one Renovate CLI version in its job image `ghcr.io/coderpunch/plumbline-job:<renovate-version>`.
- This CLI version is the `RENOVATE_VERSION` that CI uses (R8). At `b20961b`, `tests/tool-versions.env:L28` has `44.258.1`.
- A pool can pin another job image digest (EE-073).
- The controller refuses a pool image whose CLI version label it does not support (U-38).
- A new job image digest runs first in a canary pool with one repository. Renovate never automerges a job image digest.
- Each CLI update needs a new check of the fixed job configuration keys and of the global-only options that allow commands (ADR-016).
- The CLI facts of this specification come from the OSS baseline `317eb0752dd7`. The EE baseline bundles `44.249.1`, but Plumbline pins its own version. Thus the bundled EE version does not apply.

Sources: Renovate spec Section 2.1, Renovate spec Section 7.1, Renovate spec Section 10.4; r1 header, §0.4; ADR-001, ADR-007, ADR-016; OD-1; ctx; renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L3-L4; tests/tool-versions.env:L28 (at `b20961b`).

## Owner decisions

On 2026-11-28, the owner answered four open questions. These decisions override design.md where they differ.

| ID | Question | Decision of the owner | Effect on the specification |
| --- | --- | --- | --- |
| OD-1 | Use of the prototype `h3xcat/renovate-orchestrator` (Q10, ADR-001) | Reuse its code in the new repository `coderpunch/plumbline`, with the split into webhook, API and controller. Port the queue SQL, the webhook mapping, the code that mints tokens, the test fakes and the other modules that fit. | [Section 2.8](02-architecture.md) tells, for each prototype package, what Plumbline reuses, changes or drops. The owner holds the copyright of the prototype. Thus the port needs no license step beyond the Plumbline license. Azure Container Registry with workload identity is not a requirement. |
| OD-2 | Platforms (Q2, ADR-017) | GitHub first, with a platform adapter interface from the start. GitHub.com in the first milestones. GitHub Enterprise Server, GitLab and Bitbucket Data Center in M7. | The prototype port gives the token code for GHE.com and GitHub Enterprise Server. Their acceptance tests are in M7. |
| OD-3 | EE API compatibility (Q3, ADR-011) | Wire compatibility with all 35 operations of the MIT OpenAPI file. A conformance test checks it. Plumbline names apply everywhere else, with an opt-in `ee` compatibility mode. | [Section 7.2](07-api-reporting-events.md), [Section 7.3](07-api-reporting-events.md) and [Section 7.11](07-api-reporting-events.md). |
| OD-4 | Merge Confidence (Q4) | Pass through to Mend. Plumbline has no substitute algorithm. | EE-223 to EE-227 use the Mend Merge Confidence API with the Mend key of the owner. The key stays in `depot-http` and never enters a job VM (ADR-024). Merge Confidence is off for coderpunch until the owner adds a key ([Section 7.8](07-api-reporting-events.md)). |

The other open questions use their recommended defaults. The owner can change each default. [Section B.3](appendix-b-decisions.md) gives the defaults of Q1, Q5 to Q9 and Q11 to Q18. [Section B.2](appendix-b-decisions.md) gives the full records of OD-1 to OD-4.

A review of Draft 0.1 found gaps and statements that did not agree. ADR-025 to ADR-034 record the resolutions. Their status is "Accepted (review default)": the owner did not confirm them yet and can change each of them ([Section B.1](appendix-b-decisions.md)).

Sources: owner-decisions.md; design.md Part F; ADR-001, ADR-011, ADR-017, ADR-024; review.

## Parts

| Section | File | Title | Content | EE rows owned | U-items owned |
| --- | --- | --- | --- | --- | --- |
| — | [README.md](README.md) | Plumbline specification | Scope, baselines, owner decisions, conventions and source keys | 0 | 0 |
| 1 | [01-requirements.md](01-requirements.md) | Requirements | Goals, actors, FR and NFR tables, out of scope, traceability | 0 (traces 246) | 0 |
| 2 | [02-architecture.md](02-architecture.md) | Architecture | Context, components, trust boundaries TB-1 to TB-8, runtime flows, interfaces, decision summary, technology, prototype port map | 0 | 0 |
| 3 | [03-data-model.md](03-data-model.md) | Data model and storage | Stores, PostgreSQL schema, queue SQL, lease SQL, log stores, retention, migrations, backup | 10 | 4 |
| 4 | [04-discovery-scheduling.md](04-discovery-scheduling.md) | Platforms, discovery, scheduling and queues | Platform adapter, App Sync, schedulers, webhooks, reasons, queues, dispatcher, task actions and task types, OSV `remediate` scheduler | 60 | 18 |
| 5 | [05-execution.md](05-execution.md) | Job execution in Kata microVMs | Lifecycle, Pod and Secret, job image, job configuration, tokens, sizes, network, admission, status map, logs, configuration check job | 35 | 9 |
| 6 | [06-depot.md](06-depot.md) | Depot: shared upstream cache and rate governance | Layers L1 to L3, trust domains, keys, TTLs, `depot-http`, rate governance, failure behavior, measurements | 4 | 1 |
| 7 | [07-api-reporting-events.md](07-api-reporting-events.md) | APIs, reporting, package index and events | EE REST API, extension API, job API, reports, GraphQL, Merge Confidence pass-through, events, health | 76 | 14 |
| 8 | [08-auth-rbac-ui.md](08-auth-rbac-ui.md) | Authentication, RBAC and Web UI | EE schemes, API keys, RBAC, OIDC sign-in, sessions, gateway mode, Web UI | 26 | 6 |
| 9 | [09-configuration.md](09-configuration.md) | Configuration reference | Layers, YAML schema, environment variables, name map, admin configuration, coderpunch values, start checks CHK-01 to CHK-26 | 0 | 1 |
| 10 | [10-operations.md](10-operations.md) | Operations: HA, scaling, observability, updates and backup | Failure table, scale, targets, metrics, alerts, logs, updates, backup, images and chart, runbooks | 24 | 1 |
| 11 | [11-security.md](11-security.md) | Security model and threat model | Assets, trust boundaries TB-1 to TB-12, secrets, roles, threats TM-01 to TM-42, Kata limits, residual risks, TLS, privacy, supply chain | 10 | 0 |
| 12 | [12-h3xinfra-deployment.md](12-h3xinfra-deployment.md) | h3xinfra reference deployment | Terraform layer `35-plumbline`, Argo CD application, routes, Kata, monitoring, GitHub App, cut-over | 1 | 0 |
| 13 | [13-testing-milestones.md](13-testing-milestones.md) | Testing, acceptance and milestones | Test levels and environments, test catalogue, acceptance criteria with the requirement matrix, milestones M0 to M7, cut-over acceptance, risk register | 0 | 0 |
| A | [appendix-a-ee-parity.md](appendix-a-ee-parity.md) | EE parity map | All 254 EE rows, all 54 U-items, class C rows, features beyond parity | 8 | 0 |
| B | [appendix-b-decisions.md](appendix-b-decisions.md) | Decision records | Decision log, owner decisions, defaults, full text of each ADR, review resolutions | 0 | 0 |

Each EE row and each U-item has exactly one owner section. The other sections refer to it. The totals are 254 EE rows and 54 U-items.

Sources: design.md Part E, Part E.1; [Appendix A](appendix-a-ee-parity.md) ([Section A.1](appendix-a-ee-parity.md)).

## Conventions

### Marks

The text uses these marks from design.md Part 0:

| Mark | Meaning |
| --- | --- |
| Design decision | A choice of the design baseline or of this specification. |
| (Inference.) | A conclusion that no source states. |
| Not measured | A number that no source gives. The text names the measurement or the test. |
| Target | A goal value. No measurement exists for it yet. |
| Initial | A start value. The owner tunes it after a test. |
| Estimate | An effort value. |

### Normative words

- "must" and "must not" give a requirement.
- "can" gives an option.
- The specification does not use "should" or "may".

### ID schemes

| ID | Meaning | Defined in |
| --- | --- | --- |
| EE-001 to EE-254 | Features of EE (r1 §1) | [Section A.2](appendix-a-ee-parity.md) |
| U-01 to U-54 | EE behaviors that the sources do not document or that they document in two ways (r1 §3) | [Section A.3](appendix-a-ee-parity.md) |
| ADR-001 to ADR-040 | Decision records. ADR-025 to ADR-034 are the review resolutions of 2026-11-28. ADR-035 has the M1 implementation decisions of 2026-11-29. ADR-036 has the M2 implementation decisions of 2026-12-04. ADR-037 has the M3 implementation decisions of 2026-12-05. ADR-038 has the M4 implementation decisions of 2026-12-08. ADR-039 has the M5 implementation decisions of 2026-12-25. ADR-040 has the memory bounds of the roles of 2026-12-26. | [Appendix B](appendix-b-decisions.md) |
| OD-1 to OD-4 | Owner decisions of 2026-11-28 | This file (Owner decisions) and [Section B.2](appendix-b-decisions.md) |
| Q1 to Q18 | Open questions of the owner and their defaults | [Section B.3](appendix-b-decisions.md) |
| FR-`<AREA>`-nnn | Functional requirements | [Section 1.3](01-requirements.md) only |
| NFR-`<AREA>`-nnn | Non-functional requirements | [Section 1.4](01-requirements.md) only |
| R1 to R10 | Requirements for all self-hosted options of coderpunch | Renovate spec Section 10.4 |
| T1 to T14 | Measurements and tests of Kata job runs (r3 §7) | [Section 13.2](13-testing-milestones.md) (Section 13.2.2) |
| V1 to V3, D1 to D4 | Tests of Valkey and `depot-http` (P3 §10.6) | Section 13.2 (Section 13.2.3) |
| SP-nn, UT-nn, IT-nn, KT-nn, CT-nn, ET-nn, MT-nn, XT-nn, ST-nn, DT-nn, IN-nn | Test families: spikes, unit, integration, end-to-end on kind, conformance, end-to-end on h3xinfra, measurements, chaos, security, deployment checks and inspection checks. Section 13.1.1 gives the level of each family and the six verification levels of the column Verification of Section 1.3. Section 13.2.15 maps the rules that other sections name to their test IDs. The spikes SP-20 and SP-21 came from the review of 2026-11-28 (ADR-031). | Section 13.2 only (Section 13.2.1) |
| CO-nn | Checks of the cut-over | [Section 13.5](13-testing-milestones.md) |
| RISK-nn | Risks. RISK-24 came from the review of 2026-11-28. | [Section 13.6](13-testing-milestones.md) |
| M0 to M7 | Milestones | [Section 13.4](13-testing-milestones.md) |
| I-01 to I-10, E-01 to E-10 | Internal and external interfaces | [Section 2.5](02-architecture.md) |
| TB-1 to TB-12 | Trust boundaries. TB-1 to TB-8 are in Section 2.3.1. TB-9 to TB-12 are in Section 11.2. | [Section 2.3](02-architecture.md), [Section 11.2](11-security.md) |
| TM-01 to TM-42 | Threats and their mitigations | [Section 11.5](11-security.md) |
| CHK-01 to CHK-26 | Checks at the start of each role. Section 13.2 gives their tests (UT-01, ST-04, ST-17; index in Section 13.2.15). | [Section 9.8](09-configuration.md) |
| TC-01 to TC-19 | Classes of upstream traffic | [Section 6.1](06-depot.md) |
| I1 to I10 | Isolation rules of the depot (from r2) | [Section 6.3](06-depot.md) |

The test ID `CO-nn` and the source key `CO:L<n>` (Section "Source keys") are different items. A source key always has `:L` after it.

Sources: ADR-036, ADR-037; design.md Part 0, Part C, Part D, Part E; owner-decisions.md; r1 §1, §3; r3 §7; P3 §10.6; Renovate spec Section 10.4; Section 2.3, Section 6.1, Section 6.3, Section 9.8, Section 11.2, Section 11.5, Section 13.2 (headings and ID tables of 2026-11-28).

## Source keys

The keys r1 to r4, P1 to P3, J, design.md, ctx, owner-decisions.md and reconcile.md refer to the design evidence. These files are in `evidence/2026-11-28-plumbline-design/` of the `h3xinfra-private` checkout. Git ignores this directory (`.gitignore:L26`). Thus only the local checkout of the owner has them.

| Key | Source |
| --- | --- |
| ADR-nnn | Decision record in [Appendix B](appendix-b-decisions.md) |
| OD-n | Owner decision (this file and [Section B.2](appendix-b-decisions.md)) |
| Qn | Open question with its default ([Section B.3](appendix-b-decisions.md)) |
| r1 §n to r4 §n | Research files `research/r1-ee-parity.md`, `r2-cache.md`, `r3-execution.md`, `r4-prior-art.md` |
| P1 §n to P3 §n | Proposals `proposals/p1-kubernetes-native.md`, `p2-service-first.md`, `p3-extend-prior-art.md` |
| J | `judging.md`, the scores and checks of P1 to P3 |
| design.md Part X | The design baseline |
| ctx | `context.md`: the request, the environment and the constraints |
| owner-decisions.md | `owner-decisions.md`: the owner decisions of 2026-11-28 (OD-1 to OD-4, and the defaults of the other questions) |
| reconcile.md | `reconcile.md`: the list of the canonical values that make the parts agree (2026-11-28) |
| review | The specification review of 2026-11-28. Its findings are in the context of ADR-025 to ADR-034 ([Appendix B](appendix-b-decisions.md)). |
| Renovate spec Section N.M | [`docs/reference/renovate-specification/`](../reference/renovate-specification/README.md) in this repository. The design evidence (r1 to r4) uses the short form "Spec N.M" for the same sections. |
| `renovate/<path>:L<n>` | Renovate OSS clone at `317eb0752dd7` |
| `renovate-ce-ee/<path>:L<n>` | Mend documentation clone at `e0b0aba1cf7c` |
| OA | `renovate-ce-ee/docs/openapi-enterprise.yaml` |
| GQL, RGQL | `renovate-ce-ee/docs/graphql/packages.graphql`, `renovate-ce-ee/docs/graphql/repository-packages.graphql` |
| PKG | `renovate-ce-ee/docs/package-api.md` |
| EV | `renovate-ce-ee/docs/events.md` |
| CO | `renovate-ce-ee/docs/configuration-options.md` |
| `mog:<path>` | mogenius-renovate-operator clone at `b8be46c` |
| `prototype:<path>` | The prototype of the owner at `9a1b608` |
| Path without a prefix | `h3xinfra-private` at `b20961b` |
| `h3xinfra/<path>` | The public h3xinfra repository, a subdirectory of the `h3xinfra-private` checkout |
| URL (accessed 2026-11-28) | A web page and the date of access |

Each `##` subsection ends with one "Sources:" line. A fact without a source is a design decision (with its ADR or OD), an inference, a target, an initial value or "not measured".

Sources: design.md Part 0; `.gitignore:L26`; ctx.

## Build inputs outside this repository

The build of Plumbline needs these inputs (ADR-028). The repository has only the Mend files. The other inputs are outside the repository.

| Input | Where it is | Needed for | Rule |
| --- | --- | --- | --- |
| Mend OpenAPI file, the two GraphQL schema files, `package-api.md` and `events.md` | In this repository since Draft 0.2: `third_party/mend/`, copied from the public repository `renovate-ce-ee` at `e0b0aba1cf7c`, MIT license | Code generation and the conformance tests CT-04 and CT-06 | The file `SOURCE` gives the commit and the SHA-256 of each file. `tools/spec_check.py` compares the operation table of [Section 7.3](07-api-reporting-events.md) with the copy. |
| Prototype `h3xcat/renovate-orchestrator` at `9a1b608` | Private repository of the owner | The port of [Section 2.8](02-architecture.md) | The owner gives the checkout for M0 (OD-1). |
| Renovate OSS CLI at `317eb0752dd7` | Public repository `renovatebot/renovate` | The CLI facts that the specification cites by file and line | The job image pins the CLI release (ADR-007). |
| `h3xinfra-private` and `h3xinfra-apps` | Private repositories of the owner | The reference deployment of [Section 12](12-h3xinfra-deployment.md) and the `h3x` tests | The owner applies each change. The product chart and its values are in [Section 10.9](10-operations.md). |
| Style guide and `ste_check.py` | Repository `coderpunch/h3xinfra`, `docs/style/` | The language check of each changed file | Section "Language". |
| Design evidence (r1 to r4, P1 to P3, J, design.md, ctx) | Local disk of the owner | The provenance of the facts | Not needed for the build. The "Sources:" lines cite it. |

Sources: ADR-001, ADR-007, ADR-028; OD-1; review; ctx.

## How to trace a requirement to its tests

Use these steps:

1. Find the EE row in [Section A.2](appendix-a-ee-parity.md), or the U-item in [Section A.3](appendix-a-ee-parity.md).
2. Read the column FR. It gives the requirement IDs.
3. Find each requirement in [Section 1.3](01-requirements.md) or [Section 1.4](01-requirements.md).
4. Read the column Owner. It gives the section with the details.
5. Read the column Verification. It gives a test ID or a test level of [Section 13.1](13-testing-milestones.md).
6. Find the requirement in the matrix of Section 13.3.4. It gives the IDs of the tests and the milestone.
7. Find the acceptance criterion of the requirement in [Section 13.3](13-testing-milestones.md) and the milestone exit in [Section 13.4](13-testing-milestones.md).

[Section 1.6](01-requirements.md) gives the counts of the traces. A requirement without an EE row traces to an ADR, an OD or other design evidence.

Sources: Section 1.3, Section 1.6; Section 13.1, Section 13.3; [Appendix A](appendix-a-ee-parity.md).

## Language

All files use ASD-STE100 Simplified Technical English. The rules are in `h3xinfra/docs/style/STYLE.md`:

- A description has 25 words or fewer. An instruction has 20 words or fewer.
- Use the active voice and the simple tenses.
- Do not use the -ing form of a verb.
- Use one word for one meaning, as the glossary gives. For example, write "repository", "organization" and "pull request".
- Names of APIs, headers, fields and products stay as they are.

Code blocks, code spans, names, headings and quoted text are frozen text. Check each file with `python3 h3xinfra/docs/style/ste_check.py <file>`. The checker is in the `h3xinfra` repository, not in this repository. A finding in a "Sources:" line or in a name can stay.

The script `tools/spec_check.py` of this repository checks the structure: section references, links, IDs, "Sources:" lines and parity counts (ADR-028).

Each reference to another part has the form "Section N.M". The first mention in a subsection links to the file of that part.

Sources: `h3xinfra/docs/style/STYLE.md`; `h3xinfra/docs/style/ste_check.py`; `tools/spec_check.py`; ADR-028; ctx (owner preferences).
