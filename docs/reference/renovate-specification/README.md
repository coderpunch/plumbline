# Renovate product family: technical specification

This specification describes the four products of the Renovate product
family:

- The Renovate OSS CLI.
- Mend Renovate Community Edition (CE).
- Mend Renovate Enterprise Edition (EE).
- The Mend-hosted service (Mend Renovate Cloud).

The specification also applies to the `coderpunch` environment.

| Item | Value |
| --- | --- |
| Date | 2026-11-28 |
| Renovate OSS baseline | `renovatebot/renovate` main `317eb0752dd7` (2026-11-28), one commit after tag `45.3.2` |
| Mend public repository baseline | `mend/renovate-ce-ee` `e0b0aba1cf7c` (2026-11-19), server release `15.12.0` |
| Helm charts | `mend-renovate-ce` `15.12.0`, `mend-renovate-enterprise-edition` `10.12.0` (both appVersion `15.12.0`) |
| Status | Research document. It is not a runbook. [Section 1.2](01-overview.md) gives the evidence rules. |

Each part is in a separate file. A reference such as "Section 6.7" points
to subsection 6.7 in the file of Section 6. Start with
[Section 1](01-overview.md). It gives the key findings and a path through
the parts for each reader goal.

## Parts

| File | Part | Content |
| --- | --- | --- |
| [01-overview.md](01-overview.md) | Section 1 | Scope, sources, products, key findings, paths for each reader goal, and terms. |
| [02-core-engine.md](02-core-engine.md) | Section 2 | The run lifecycle of the OSS CLI: global worker, repository worker, onboarding, lookup, branches, pull requests, automerge and results. |
| [03-configuration-model.md](03-configuration-model.md) | Section 3 | The configuration model: sources and precedence, validation, migration, presets, `packageRules`, templates and secrets. |
| [04-modules.md](04-modules.md) | Section 4 | The module interfaces: platforms, managers, custom managers, datasources, versioning, artifact updates and tool installation. |
| [05-self-hosted-operation.md](05-self-hosted-operation.md) | Section 5 | Self-hosted operation of the OSS CLI: distributions, authentication, host rules, global-only options, caches, HTTP, logs, OpenTelemetry, Merge Confidence, threat model and releases. Subsection 5.16 gives the development, release policy and governance of the project. |
| [06-mend-renovate-ce.md](06-mend-renovate-ce.md) | Section 6 | Mend Renovate CE and the server behavior that CE and EE share. Subsection 6.21 collects the security controls of CE and of the shared server. |
| [07-mend-renovate-ee.md](07-mend-renovate-ee.md) | Section 7 | The additions of Mend Renovate EE: workers, worker queues, high availability, RBAC, Web UI, extra APIs and the EE chart. |
| [08-mend-renovate-cloud.md](08-mend-renovate-cloud.md) | Section 8 | Mend Renovate Cloud: plans, permissions, status, schedules, resources and credentials. |
| [09-edition-comparison.md](09-edition-comparison.md) | Section 9 | Comparison matrix, source conflicts, API and Helm differences, licenses, releases and a decision guide. |
| [10-coderpunch-environment.md](10-coderpunch-environment.md) | Section 10 | Application to the `coderpunch` organization: current state, four self-hosted options and the recommendation. |
| [appendix-a-options.md](appendix-a-options.md) | Appendix A | Catalogue of the 501 options (113 global-only, 266 repository, 122 manager). |
| [appendix-b-modules.md](appendix-b-modules.md) | Appendix B | Catalogue of the modules: 11 platforms, 120 managers and 2 custom managers, 85 datasources, 58 versioning schemes and 48 Containerbase tools. |
| [appendix-c-mend-env-vars.md](appendix-c-mend-env-vars.md) | Appendix C | Catalogue of the 149 Mend environment variables and 12 retired names. |

## Contents

- [1. Overview](01-overview.md)
  - [1.1 Purpose and scope](01-overview.md#11-purpose-and-scope)
  - [1.2 Source snapshots and evidence rules](01-overview.md#12-source-snapshots-and-evidence-rules)
  - [1.3 The product family](01-overview.md#13-the-product-family)
  - [1.4 Key findings](01-overview.md#14-key-findings)
  - [1.5 How to read this document](01-overview.md#15-how-to-read-this-document)
  - [1.6 Terms](01-overview.md#16-terms)
- [2. Core engine and run lifecycle](02-core-engine.md)
  - [2.1 Scope, version and design rules](02-core-engine.md#21-scope-version-and-design-rules)
  - [2.2 Process entry](02-core-engine.md#22-process-entry)
  - [2.3 Global worker](02-core-engine.md#23-global-worker)
  - [2.4 Global configuration resolution](02-core-engine.md#24-global-configuration-resolution)
  - [2.5 Global initialization](02-core-engine.md#25-global-initialization)
  - [2.6 Repository discovery](02-core-engine.md#26-repository-discovery)
  - [2.7 Repository loop, global limits and process end](02-core-engine.md#27-repository-loop-global-limits-and-process-end)
  - [2.8 Repository worker](02-core-engine.md#28-repository-worker)
  - [2.9 Repository initialization](02-core-engine.md#29-repository-initialization)
  - [2.10 Onboarding](02-core-engine.md#210-onboarding)
  - [2.11 Extraction](02-core-engine.md#211-extraction)
  - [2.12 Lookup](02-core-engine.md#212-lookup)
  - [2.13 Update types and buckets](02-core-engine.md#213-update-types-and-buckets)
  - [2.14 Internal checks and the pending state](02-core-engine.md#214-internal-checks-and-the-pending-state)
  - [2.15 Flatten, branchify, groups and branch names](02-core-engine.md#215-flatten-branchify-groups-and-branch-names)
  - [2.16 Branch worker](02-core-engine.md#216-branch-worker)
  - [2.17 Rebase, branch reuse and commits](02-core-engine.md#217-rebase-branch-reuse-and-commits)
  - [2.18 Schedules](02-core-engine.md#218-schedules)
  - [2.19 Limits](02-core-engine.md#219-limits)
  - [2.20 Pull request worker](02-core-engine.md#220-pull-request-worker)
  - [2.21 Automerge](02-core-engine.md#221-automerge)
  - [2.22 Branch and pull request states](02-core-engine.md#222-branch-and-pull-request-states)
  - [2.23 Dependency Dashboard](02-core-engine.md#223-dependency-dashboard)
  - [2.24 Finalize](02-core-engine.md#224-finalize)
  - [2.25 Repository results and errors](02-core-engine.md#225-repository-results-and-errors)
  - [2.26 Commit messages, pull request titles and semantic commits](02-core-engine.md#226-commit-messages-pull-request-titles-and-semantic-commits)
  - [2.27 Changelogs and release notes](02-core-engine.md#227-changelogs-and-release-notes)
- [3. Configuration model](03-configuration-model.md)
  - [3.1 Terms and object kinds](03-configuration-model.md#31-terms-and-object-kinds)
  - [3.2 Configuration sources and precedence](03-configuration-model.md#32-configuration-sources-and-precedence)
  - [3.3 Global configuration inputs](03-configuration-model.md#33-global-configuration-inputs)
  - [3.4 Repository configuration files](03-configuration-model.md#34-repository-configuration-files)
  - [3.5 Inherited configuration](03-configuration-model.md#35-inherited-configuration)
  - [3.6 Merge semantics and mergeability](03-configuration-model.md#36-merge-semantics-and-mergeability)
  - [3.7 Option metadata](03-configuration-model.md#37-option-metadata)
  - [3.8 Validation](03-configuration-model.md#38-validation)
  - [3.9 Configuration migration](03-configuration-model.md#39-configuration-migration)
  - [3.10 Presets](03-configuration-model.md#310-presets)
  - [3.11 `packageRules`](03-configuration-model.md#311-packagerules)
  - [3.12 Templates](03-configuration-model.md#312-templates)
  - [3.13 Secrets, variables and encrypted values](03-configuration-model.md#313-secrets-variables-and-encrypted-values)
  - [3.14 Custom managers (basics)](03-configuration-model.md#314-custom-managers-basics)
  - [3.15 Edition differences](03-configuration-model.md#315-edition-differences)
  - [3.16 Limits and failure modes](03-configuration-model.md#316-limits-and-failure-modes)
  - [3.17 Default templates of commit messages, titles and pull request bodies](03-configuration-model.md#317-default-templates-of-commit-messages-titles-and-pull-request-bodies)
  - [3.18 Documented use cases and recommended preset sets](03-configuration-model.md#318-documented-use-cases-and-recommended-preset-sets)
- [4. Modules: platforms, managers, datasources, versioning, tool install](04-modules.md)
  - [4.1 Module types and registries](04-modules.md#41-module-types-and-registries)
  - [4.2 Platform interface](04-modules.md#42-platform-interface)
  - [4.3 Platform feature matrix](04-modules.md#43-platform-feature-matrix)
  - [4.4 Manager interface](04-modules.md#44-manager-interface)
  - [4.5 Extract and update call order](04-modules.md#45-extract-and-update-call-order)
  - [4.6 Custom managers (regex and JSONata)](04-modules.md#46-custom-managers-regex-and-jsonata)
  - [4.7 Datasource interface and lookup](04-modules.md#47-datasource-interface-and-lookup)
  - [4.8 Custom datasources](04-modules.md#48-custom-datasources)
  - [4.9 Versioning interface](04-modules.md#49-versioning-interface)
  - [4.10 Artifact updates and tool installation](04-modules.md#410-artifact-updates-and-tool-installation)
  - [4.11 Contract for a new module](04-modules.md#411-contract-for-a-new-module)
  - [4.12 Edition differences for modules](04-modules.md#412-edition-differences-for-modules)
  - [4.13 Ecosystem-specific behavior](04-modules.md#413-ecosystem-specific-behavior)
  - [4.14 Language constraints and dependency pinning](04-modules.md#414-language-constraints-and-dependency-pinning)
- [5. Self-hosted operation, security, caching and observability of the OSS CLI](05-self-hosted-operation.md)
  - [5.1 Distributions and run modes](05-self-hosted-operation.md#51-distributions-and-run-modes)
  - [5.2 Global configuration sources and start-up](05-self-hosted-operation.md#52-global-configuration-sources-and-start-up)
  - [5.3 Platform authentication](05-self-hosted-operation.md#53-platform-authentication)
  - [5.4 Private registries, `hostRules` and encrypted values](05-self-hosted-operation.md#54-private-registries-hostrules-and-encrypted-values)
  - [5.5 Key global-only options](05-self-hosted-operation.md#55-key-global-only-options)
  - [5.6 Experimental environment variables](05-self-hosted-operation.md#56-experimental-environment-variables)
  - [5.7 Cache](05-self-hosted-operation.md#57-cache)
  - [5.8 HTTP layer, rate limits, proxy and internal hosts](05-self-hosted-operation.md#58-http-layer-rate-limits-proxy-and-internal-hosts)
  - [5.9 Child process environment](05-self-hosted-operation.md#59-child-process-environment)
  - [5.10 Logging and redaction](05-self-hosted-operation.md#510-logging-and-redaction)
  - [5.11 OpenTelemetry](05-self-hosted-operation.md#511-opentelemetry)
  - [5.12 Merge Confidence](05-self-hosted-operation.md#512-merge-confidence)
  - [5.13 Troubleshooting and known limitations](05-self-hosted-operation.md#513-troubleshooting-and-known-limitations)
  - [5.14 Threat model](05-self-hosted-operation.md#514-threat-model)
  - [5.15 Licensing, release process and cadence](05-self-hosted-operation.md#515-licensing-release-process-and-cadence)
  - [5.16 Project development, release policy and governance](05-self-hosted-operation.md#516-project-development-release-policy-and-governance)
- [6. Mend Renovate Community Edition](06-mend-renovate-ce.md)
  - [6.1 Identity, licensing and terms](06-mend-renovate-ce.md#61-identity-licensing-and-terms)
  - [6.2 Architecture](06-mend-renovate-ce.md#62-architecture)
  - [6.3 Image](06-mend-renovate-ce.md#63-image)
  - [6.4 Database and volumes](06-mend-renovate-ce.md#64-database-and-volumes)
  - [6.5 Supported platforms and platform configuration](06-mend-renovate-ce.md#65-supported-platforms-and-platform-configuration)
  - [6.6 Repository discovery (App Sync) and start-up](06-mend-renovate-ce.md#66-repository-discovery-app-sync-and-start-up)
  - [6.7 Job scheduling and priorities](06-mend-renovate-ce.md#67-job-scheduling-and-priorities)
  - [6.8 Webhook-triggered jobs](06-mend-renovate-ce.md#68-webhook-triggered-jobs)
  - [6.9 REST API](06-mend-renovate-ce.md#69-rest-api)
  - [6.10 Web UI](06-mend-renovate-ce.md#610-web-ui)
  - [6.11 Prometheus metrics](06-mend-renovate-ce.md#611-prometheus-metrics)
  - [6.12 TLS](06-mend-renovate-ce.md#612-tls)
  - [6.13 Renovate CLI configuration inside CE](06-mend-renovate-ce.md#613-renovate-cli-configuration-inside-ce)
  - [6.14 Logging, job logs and housekeeping](06-mend-renovate-ce.md#614-logging-job-logs-and-housekeeping)
  - [6.15 Read-only root file system](06-mend-renovate-ce.md#615-read-only-root-file-system)
  - [6.16 Resource needs and limits](06-mend-renovate-ce.md#616-resource-needs-and-limits)
  - [6.17 Helm chart `mend-renovate-ce`](06-mend-renovate-ce.md#617-helm-chart-mend-renovate-ce)
  - [6.18 Docker Compose deployment](06-mend-renovate-ce.md#618-docker-compose-deployment)
  - [6.19 Migration and updates](06-mend-renovate-ce.md#619-migration-and-updates)
  - [6.20 Limits of CE compared with EE](06-mend-renovate-ce.md#620-limits-of-ce-compared-with-ee)
  - [6.21 Security controls and defaults](06-mend-renovate-ce.md#621-security-controls-and-defaults)
- [7. Mend Renovate Enterprise Edition](07-mend-renovate-ee.md)
  - [7.1 Identity, versions and artifacts](07-mend-renovate-ee.md#71-identity-versions-and-artifacts)
  - [7.2 Architecture and components](07-mend-renovate-ee.md#72-architecture-and-components)
  - [7.3 Server and Worker communication](07-mend-renovate-ee.md#73-server-and-worker-communication)
  - [7.4 Job scheduling and job priorities](07-mend-renovate-ee.md#74-job-scheduling-and-job-priorities)
  - [7.5 Worker queues](07-mend-renovate-ee.md#75-worker-queues)
  - [7.6 Scaling and high availability](07-mend-renovate-ee.md#76-scaling-and-high-availability)
  - [7.7 Data stores](07-mend-renovate-ee.md#77-data-stores)
  - [7.8 API authentication and role-based access control](07-mend-renovate-ee.md#78-api-authentication-and-role-based-access-control)
  - [7.9 Web UI](07-mend-renovate-ee.md#79-web-ui)
  - [7.10 API surface and Enterprise-only endpoints](07-mend-renovate-ee.md#710-api-surface-and-enterprise-only-endpoints)
  - [7.11 Reporting API: Enterprise parts](07-mend-renovate-ee.md#711-reporting-api-enterprise-parts)
  - [7.12 Package API (beta) and GraphQL schema](07-mend-renovate-ee.md#712-package-api-beta-and-graphql-schema)
  - [7.13 Event notifications to Kafka](07-mend-renovate-ee.md#713-event-notifications-to-kafka)
  - [7.14 Mend Remediate integration](07-mend-renovate-ee.md#714-mend-remediate-integration)
  - [7.15 HeroDevs integration](07-mend-renovate-ee.md#715-herodevs-integration)
  - [7.16 Merge Confidence Workflows](07-mend-renovate-ee.md#716-merge-confidence-workflows)
  - [7.17 Helm chart `mend-renovate-enterprise-edition`](07-mend-renovate-ee.md#717-helm-chart-mend-renovate-enterprise-edition)
  - [7.18 Docker Compose and environment file examples](07-mend-renovate-ee.md#718-docker-compose-and-environment-file-examples)
  - [7.19 License, purchase and support](07-mend-renovate-ee.md#719-license-purchase-and-support)
  - [7.20 Limits and documentation inconsistencies](07-mend-renovate-ee.md#720-limits-and-documentation-inconsistencies)
- [8. Mend-hosted apps (Mend Renovate Cloud)](08-mend-renovate-cloud.md)
  - [8.1 Product names and architecture](08-mend-renovate-cloud.md#81-product-names-and-architecture)
  - [8.2 Platforms and installation](08-mend-renovate-cloud.md#82-platforms-and-installation)
  - [8.3 Permissions](08-mend-renovate-cloud.md#83-permissions)
  - [8.4 Developer Portal, job logs and data retention](08-mend-renovate-cloud.md#84-developer-portal-job-logs-and-data-retention)
  - [8.5 Repository status](08-mend-renovate-cloud.md#85-repository-status)
  - [8.6 Job scheduling and triggers](08-mend-renovate-cloud.md#86-job-scheduling-and-triggers)
  - [8.7 Resource tiers and plans](08-mend-renovate-cloud.md#87-resource-tiers-and-plans)
  - [8.8 Global configuration that the hosted service sets](08-mend-renovate-cloud.md#88-global-configuration-that-the-hosted-service-sets)
  - [8.9 Credentials: secrets, variables and host rules](08-mend-renovate-cloud.md#89-credentials-secrets-variables-and-host-rules)
  - [8.10 Environment variables for each plan](08-mend-renovate-cloud.md#810-environment-variables-for-each-plan)
  - [8.11 GitHub.com token for changelogs](08-mend-renovate-cloud.md#811-githubcom-token-for-changelogs)
  - [8.12 Migration of encrypted secrets](08-mend-renovate-cloud.md#812-migration-of-encrypted-secrets)
  - [8.13 Merge Confidence on Mend Renovate Cloud](08-mend-renovate-cloud.md#813-merge-confidence-on-mend-renovate-cloud)
  - [8.14 Plans, prices and support](08-mend-renovate-cloud.md#814-plans-prices-and-support)
  - [8.15 Service status and incidents](08-mend-renovate-cloud.md#815-service-status-and-incidents)
  - [8.16 Known problems and limits](08-mend-renovate-cloud.md#816-known-problems-and-limits)
  - [8.17 Differences from a self-hosted run of the same version](08-mend-renovate-cloud.md#817-differences-from-a-self-hosted-run-of-the-same-version)
- [9. Edition comparison, licensing and releases](09-edition-comparison.md)
  - [9.1 Scope, method and edition names](09-edition-comparison.md#91-scope-method-and-edition-names)
  - [9.2 Capability matrix](09-edition-comparison.md#92-capability-matrix)
  - [9.3 Conflicts and gaps in the sources](09-edition-comparison.md#93-conflicts-and-gaps-in-the-sources)
  - [9.4 API comparison: CE and EE OpenAPI files](09-edition-comparison.md#94-api-comparison-ce-and-ee-openapi-files)
  - [9.5 Helm chart comparison](09-edition-comparison.md#95-helm-chart-comparison)
  - [9.6 Docker Compose example comparison](09-edition-comparison.md#96-docker-compose-example-comparison)
  - [9.7 Environment variables by edition](09-edition-comparison.md#97-environment-variables-by-edition)
  - [9.8 Licensing](09-edition-comparison.md#98-licensing)
  - [9.9 Releases and versioning](09-edition-comparison.md#99-releases-and-versioning)
  - [9.10 Decision guide](09-edition-comparison.md#910-decision-guide)
- [10. Application to the coderpunch environment](10-coderpunch-environment.md)
  - [10.1 Environment baseline](10-coderpunch-environment.md#101-environment-baseline)
  - [10.2 Current Renovate configuration of each repository](10-coderpunch-environment.md#102-current-renovate-configuration-of-each-repository)
  - [10.3 Mend Renovate Cloud behaviors that affect this configuration](10-coderpunch-environment.md#103-mend-renovate-cloud-behaviors-that-affect-this-configuration)
  - [10.4 Requirements common to all self-hosted options](10-coderpunch-environment.md#104-requirements-common-to-all-self-hosted-options)
  - [10.5 Images and platforms](10-coderpunch-environment.md#105-images-and-platforms)
  - [10.6 Option A: OSS CLI as a scheduled workflow on the ARC runners](10-coderpunch-environment.md#106-option-a-oss-cli-as-a-scheduled-workflow-on-the-arc-runners)
  - [10.7 Option B: OSS CLI as a Kubernetes CronJob](10-coderpunch-environment.md#107-option-b-oss-cli-as-a-kubernetes-cronjob)
  - [10.8 Option C: Mend Renovate CE with its chart](10-coderpunch-environment.md#108-option-c-mend-renovate-ce-with-its-chart)
  - [10.9 Option D: Mend Renovate EE](10-coderpunch-environment.md#109-option-d-mend-renovate-ee)
  - [10.10 Decision table and recommendation](10-coderpunch-environment.md#1010-decision-table-and-recommendation)
- [Appendix A. Option catalogue](appendix-a-options.md)
  - [A.1 Scope and method](appendix-a-options.md#a1-scope-and-method)
  - [A.2 Global-only options](appendix-a-options.md#a2-global-only-options)
  - [A.3 Repository options](appendix-a-options.md#a3-repository-options)
  - [A.4 Manager options](appendix-a-options.md#a4-manager-options)
- [Appendix B. Module catalogue](appendix-b-modules.md)
  - [B.1 Counts and verification](appendix-b-modules.md#b1-counts-and-verification)
  - [B.2 Platforms](appendix-b-modules.md#b2-platforms)
  - [B.3 Managers](appendix-b-modules.md#b3-managers)
  - [B.4 Datasources](appendix-b-modules.md#b4-datasources)
  - [B.5 Versioning schemes](appendix-b-modules.md#b5-versioning-schemes)
  - [B.6 Containerbase tools with dynamic install](appendix-b-modules.md#b6-containerbase-tools-with-dynamic-install)
- [Appendix C. Mend server and worker environment variables](appendix-c-mend-env-vars.md)
  - [C.1 Licensing and Merge Confidence](appendix-c-mend-env-vars.md#c1-licensing-and-merge-confidence)
  - [C.2 Mend Remediate (beta)](appendix-c-mend-env-vars.md#c2-mend-remediate-beta)
  - [C.3 Platform connection](appendix-c-mend-env-vars.md#c3-platform-connection)
  - [C.4 Webhooks](appendix-c-mend-env-vars.md#c4-webhooks)
  - [C.5 API, RBAC and request logs](appendix-c-mend-env-vars.md#c5-api-rbac-and-request-logs)
  - [C.6 TLS and Node.js](appendix-c-mend-env-vars.md#c6-tls-and-nodejs)
  - [C.7 Database](appendix-c-mend-env-vars.md#c7-database)
  - [C.8 Repository sync and job scheduling](appendix-c-mend-env-vars.md#c8-repository-sync-and-job-scheduling)
  - [C.9 Logs and job log storage](appendix-c-mend-env-vars.md#c9-logs-and-job-log-storage)
  - [C.10 Worker behavior, cleanup and GitHub rate limits](appendix-c-mend-env-vars.md#c10-worker-behavior-cleanup-and-github-rate-limits)
  - [C.11 Renovate CLI variables that the Mend products reference](appendix-c-mend-env-vars.md#c11-renovate-cli-variables-that-the-mend-products-reference)
  - [C.12 Kafka event notifications (EE worker)](appendix-c-mend-env-vars.md#c12-kafka-event-notifications-ee-worker)
  - [C.13 Web UI (EE)](appendix-c-mend-env-vars.md#c13-web-ui-ee)
  - [C.14 Variables that the CE image sets](appendix-c-mend-env-vars.md#c14-variables-that-the-ce-image-sets)
  - [C.15 Retired names](appendix-c-mend-env-vars.md#c15-retired-names)
  - [C.16 Counts and source key](appendix-c-mend-env-vars.md#c16-counts-and-source-key)

## Evidence

The `Sources:` lines refer to files of the two source clones, to web pages
and to `spec/` paths. The `spec/` directory is in
`evidence/2026-11-28-renovate-specification/` of the `h3xinfra-private`
checkout. Git ignores `evidence/`, so the directory is only on the local
disk. It also has the scripts that made these files.
