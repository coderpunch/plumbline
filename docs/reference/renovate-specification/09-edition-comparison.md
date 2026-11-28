# 9. Edition comparison, licensing and releases

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 8](08-mend-renovate-cloud.md) | Next: [Section 10](10-coderpunch-environment.md)

This section compares the five Renovate products. It contains these parts:

- A capability matrix and a list of conflicts in the sources.
- An API diff, a Helm values diff and a Docker Compose diff.
- The edition split of the environment variables.
- The license terms and the release facts.
- A decision guide that uses only the matrix.

## 9.1 Scope, method and edition names

The comparison uses these source snapshots:

- Renovate OSS at commit `317eb0752dd7` (2026-11-28).
- The Mend repository `mend/renovate-ce-ee` at commit `e0b0aba1cf7c` (2026-11-19). It holds documentation, examples, charts and OpenAPI files. It does not hold the server software.
- GitHub release lists of both repositories, read on 2026-11-28.
- Mend web pages and Renovate web pages, read on 2026-11-28.

Mechanical comparisons use scripts in `spec/tools/09-compare/`. The scripts read the files as text or YAML. They do not run code from the clones. The outputs are in `spec/data/09-compare/`.

| Script | Input | Output |
| --- | --- | --- |
| `openapi_diff.py`, `openapi_md.py`, `schema_detail.py` | `docs/openapi-community.yaml`, `docs/openapi-enterprise.yaml` | Path and method sets, schema diffs, operation table |
| `values_tree.py`, `values_map.py` | `helm show values` of both charts | Key trees, key map, default diffs |
| `envvar_class.py` | `docs/configuration-options.md` | Edition class of each environment variable |
| `cadence.py`, `cli_map.py` | `gh release list` and `gh release view` JSON | Release counts, gaps, server to CLI map |
| `html2text.py` | Downloaded Mend documentation pages | Plain text |

A verification step counted the operations, schemas, chart keys, variables and releases again with separate scripts in `spec/tools/verify-09-compare/`. Its corrections are in this section.

The sources use many names for the same product. This section uses the column names in the first column:

| Column name | Names in the sources | Who runs it | Artifacts |
| --- | --- | --- | --- |
| OSS CLI | Renovate CLI, "Mend Renovate CLI" | You | npm package `renovate`; images `renovate/renovate` and `ghcr.io/renovatebot/renovate`; GitHub Action `renovatebot/github-action`; GitLab "Renovate Runner" |
| CE | Mend Renovate Community Edition, Renovate CE, Mend Renovate Community Self-Hosted. Earlier name: "Mend Renovate On-Premises". | You | Image `ghcr.io/mend/renovate-ce` |
| EE | Mend Renovate Enterprise Edition, Renovate EE, Mend Renovate Enterprise Self-hosted | You | Images `ghcr.io/mend/renovate-ee-server`, `ghcr.io/mend/renovate-ee-worker`, `ghcr.io/mend/renovate-web-server` |
| Cloud free | Mend Renovate Community Cloud (Free). Variant: Mend Renovate Community (OSS) Cloud. | Mend | Developer Portal `https://developer.mend.io/` and the platform integrations of Mend |
| Cloud paid | Mend Renovate Enterprise Cloud (Paid) | Mend | Same Developer Portal |

Two other Mend products appear in the sources. This section names them only where they touch the five products:

- Mend Remediate is part of the Mend Classic Repository Integrations. Since EE 14.8.0, EE contains a Mend Remediate integration (beta).
- "Forking Renovate" is a sister GitHub App of the Mend-hosted service. It works on public repositories only and cannot automerge.

Sources: renovate-ce-ee/docs/README.md:L5, renovate-ce-ee/docs/overview.md:L64-L75, renovate/docs/usage/getting-started/running.md:L26-L47, renovate/docs/usage/getting-started/running.md:L89-L135, renovate/docs/usage/mend-hosted/overview.md:L1-L6, renovate-ce-ee/docs/remediate.md:L8, https://docs.mend.io/renovate/latest/mend-renovate-cloud (accessed 2026-11-28), https://www.mend.io/renovate/ (WebFetch summary, accessed 2026-11-28).

## 9.2 Capability matrix

The matrix has 42 rows in five groups. Each row has a "Src" cell. The keys in that cell point to the source table in 9.2.6. A cell that no source supports says "Not documented." Some cells follow from the sources, but the sources do not state them directly. These cells have the mark "(Inference.)".

The "Cloud free" column gives the Community Cloud value first. It gives the Community (OSS) Cloud value after "OSS plan:" when the value is different.

### 9.2.1 Product, cost and platforms

| # | Capability | OSS CLI | CE | EE | Cloud free | Cloud paid | Src |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Product type | Open-source CLI in TypeScript | Closed-source stateful application | Closed-source stateful application with separate server, worker and web parts | Mend-hosted service | Mend-hosted service | O2, O5, M2, H1 |
| 2 | Who runs it | You | You | You | Mend | Mend | O2, W3, H1 |
| 3 | Cost | Free | Free | Paid. Price: see 9.3, item 14. | Free | Paid. Contact `sales@mend.io`. Price: see 9.3, item 14. | W4, W8, M3, H1 |
| 4 | Software license | `AGPL-3.0-only` | Proprietary. The Mend Terms of Service (EULA) govern use. | Same as CE | Not documented. | Not documented. | O11, O2, M18 |
| 5 | License key | None | `MEND_RNV_LICENSE_KEY`. A public unregistered key allows "up to 10 repositories". A free registered key allows "an unrestricted number of repositories". | Enterprise key from Mend | No key. Sign-in with the OAuth credentials of the Git platform. | Not documented. | M3, H1 |
| 6 | Supported platforms | Azure DevOps, AWS CodeCommit, Bitbucket Cloud, Bitbucket Server, Forgejo, Gerrit (experimental), Gitea, GitHub, GitLab. The code also has `scm-manager` and `local`. The code marks `codecommit`, `gerrit`, `local` and `scm-manager` as experimental. | GitHub.com, GitHub Enterprise Server, GitLab Cloud, GitLab Enterprise Edition, Bitbucket Data Center | Same as CE | GitHub, GitLab, Bitbucket Cloud, Azure DevOps. The sources do not agree, see 9.3. | Same as Cloud free | O3, M1, H1, W1, W4 |
| 7 | CPU architectures of images | `linux/amd64`, `linux/arm64` | amd64 and arm64 in the image index of 15.12.0 | amd64 and arm64 in the image index of 15.12.0 | Not documented. | Not documented. | O1, R1 |
| 8 | Deployment unit | One process. It works through its repositories and then exits. | One container that is server and worker | One or more server containers, one or more worker containers, optional web container | Not applicable | Not applicable | O1, M3, M6 |
| 9 | Image variants | Default image (tools at run time) and `-full` image | Slim tag `X.Y.Z` and `X.Y.Z-full` | Worker: slim and `-full`. Server and web: no `-full` tag. The registry returned 404 for `15.12.0-full` of both images. | Not applicable. `node.md:L37` names the Mend Renovate app as a case of `binarySource=install`. | Same as Cloud free | O1, O13, M20, M19, R1 |

### 9.2.2 Operation, scale and data

| # | Capability | OSS CLI | CE | EE | Cloud free | Cloud paid | Src |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 10 | Schedule model | No built-in scheduler. An external scheduler, for example cron or CI, starts each run. (Inference.) | One cron: `MEND_RNV_CRON_JOB_SCHEDULER_ALL`, default `0 * * * *` (hourly). The sources do not agree if it includes `disabled` repositories, see 9.3. | Four crons: HOT `0 * * * *`, COLD `10 0 * * *`, CAPPED `20 0 * * 0`, ALL `30 0 1 * *` | Active: 4-hourly (`job-scheduling.md:L12`). The status table (L28, L31) says "Hourly". `known-limitations.md:L26` says "roughly every three hours". See 9.3, item 4. Inactive: daily. Blocked: weekly. All: monthly. | Active: hourly on GitHub and Azure DevOps (L17), every 4 hours on Bitbucket. GitLab: Not documented. Others as Cloud free. | O1, O4, O14, M3, H1, H2 |
| 11 | Repository discovery | `autodiscover` and `autodiscoverFilter` | "App Sync" cron, default `0 0,4,8,12,16,20 * * *`. Filter: `MEND_RNV_AUTODISCOVER_FILTER`. The CLI `autodiscover` is disabled. | Same as CE | Install through the Developer Portal: "All repositories" or selected repositories | Same as Cloud free | O6, M3, W1, H3 |
| 12 | Webhooks | Not documented. (Inference: the CLI exits after a run, thus it has no listener.) | Listener on `/webhook`. Default secret `renovate`. | Same as CE. All servers accept webhooks. | Yes | Yes | O1, M2, M3, M5, H1 |
| 13 | Job queue and priority | Not documented. | Priority queue. An excerpt lists 14 job types: `api-request` (130) is highest, `hourly` (10) is lowest. See 9.3, item 17. | Same as CE | Job queue. Priority: Not documented. | Same as Cloud free | M4, H2 |
| 14 | Jobs in parallel | Not documented. | 1. The worker and the queue have a 1:1 relation. | One job for each worker container. Worker count is free. (Inference.) | 1 for each organization. OSS plan: 2. | 16 for each organization | M4, M5, H1 |
| 15 | Horizontal scale-out | Not documented. | No | Worker replicas, worker pools, worker queues, `MEND_RNV_SINGLE_JOB_WORKER` for KEDA | Mend-managed. Not documented. | "Enhanced scalability" | M4, M13, M16, H1 |
| 16 | Server high availability | Not applicable | No. "Server Limit: 1 server". | Many servers on one PostgreSQL database behind a load balancer. One primary server runs the crons. Primary check every 30 seconds. | Not documented. | Not documented. | M5, W3 |
| 17 | State database | None. Caches only: `redisUrl`, `repositoryCache`. | SQLite (default) or PostgreSQL | SQLite for one server. PostgreSQL for more than one server. | Mend-managed. Not documented. | Mend-managed. Not documented. | O6, M3, M5, M16, M21 |
| 18 | Limits for each job | `executionTimeout`: child process limit, default 15 minutes | `MEND_RNV_WORKER_EXECUTION_TIMEOUT`, default 60 minutes. Chart `resources: {}`. | Same timeout. Chart default for each pod: limit `4096Mi` and `2000m`, request `512Mi` and `10m`. | 1 vCPU, 3GB memory (W1: 2GB, see 9.3), 15GB disk, 30 minutes. OSS plan: 1 vCPU, 6GB, 25GB, 60 minutes. | 2 vCPU, 8GB memory, 40GB disk, 60 minutes | O6, M3, M16, H1 |
| 19 | Read-only root file system | Not documented. | Since 9.0.0 | Since 9.0.0 | Not applicable | Not applicable | M15 |
| 20 | TLS on own endpoints | Not applicable | Server HTTPS port `8443`, `MEND_RNV_SERVER_HTTPS_CONFIG` | Same as CE. Also worker client TLS and web `MEND_RNV_HTTPS_ENABLED`. | Mend-managed | Mend-managed | M3, M6, M15 |

### 9.2.3 Interfaces, reports and observability

| # | Capability | OSS CLI | CE | EE | Cloud free | Cloud paid | Src |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 21 | Web UI | None | None. The web UI is for Enterprise users only. | Separate web container. GA since 14.8.0. Needs an Enterprise license key to start. | Developer Portal: install, run jobs, read logs, settings | Same as Cloud free | M6, H1, W4 |
| 22 | Web UI sign-in | Not applicable | Not applicable | GitHub native sign-in, or `noauth` mode for all platforms | Git platform OAuth | Git platform OAuth | M6, H1 |
| 23 | Role-based access control (RBAC) for APIs | Not applicable | GitHub (since CE 11.0.0) and Bitbucket Data Center (since CE 12.0.0). Not GitLab. | GitHub (since EE 5.0.0) and Bitbucket Data Center (since EE 6.0.0). Not GitLab. See the note below the table. | Only organization or repository administrators manage secrets. Other roles: Not documented. | Same as Cloud free | M7, H6 |
| 24 | HTTP APIs | None | 17 operations in `openapi-community.yaml` | 35 operations in `openapi-enterprise.yaml` | Developer Platform API for organization and repository secrets (GitHub only) | Same as Cloud free | M9, H6 |
| 25 | Run a job on demand | Start a new CLI run. (Inference.) | `POST /system/v1/jobs/add`, `POST /api/v1/repos/{orgRepo}/-/jobs/run` | Same as CE. Also the web UI `Run job` button. | Developer Portal | Developer Portal | M9, M6, H1 |
| 26 | Reports | `reportType`: `logging`, `file` or `s3` | 6 operations with the `Reporting` tag: organization and repository statistics, GitHub rate limit | 16 operations with the `Reporting` tag: the 6 of CE, 3 LibYears, dashboard, pull requests and 5 package operations | Not documented. | Not documented. | O6, M9, W4 |
| 27 | Package API | None | None | Beta (`v1beta1`): 5 operations with GraphQL. Incompatible changes can occur in minor versions. | Not documented. | Not documented. | M10, M9 |
| 28 | Metrics | OpenTelemetry traces and some metrics (experimental) | Prometheus `/metrics` on the server, with `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS=true` | Server: Node.js runtime and custom queue metrics. Worker: Node.js runtime metrics only. | Not documented. | Not documented. | O7, M11 |
| 29 | Logs and log storage | `stdout`. `LOG_LEVEL`, `LOG_FORMAT`, `LOG_FILE`. | One file for each job in `MEND_RNV_LOG_HISTORY_DIR` (default `/tmp/renovate`) or in S3. TTL default 30 days. | Same as CE. Workers write the logs. | The Developer Portal shows the job logs of the most recent 2 weeks for each repository (Section 8.4). | Same as Cloud free | O8, M3, H1, H3 |
| 30 | Event notifications | Not documented. | None | Kafka from the workers. CLI log messages at `INFO` level and higher. | Not documented. | Not documented. | M12 |

NOTE: `rbac.md:L17-L18` gives "Enterprise Edition 5.0.0" and "Enterprise Edition 6.0.0". The EE chart `mend-renovate-enterprise-edition` 5.0.0 came on 2025-07-30 with server 11.0.0. EE chart 6.0.0 came on 2025-11-03 with server 12.0.0 (R3). (Inference: the EE numbers in `rbac.md` are chart versions, and the server versions are 11.0.0 and 12.0.0 for both editions.)

### 9.2.4 Update features, configuration and security

| # | Capability | OSS CLI | CE | EE | Cloud free | Cloud paid | Src |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 31 | Update engine | The CLI itself | Bundled CLI. 15.12.0 contains 44.249.1. | Same as CE | CLI. Maintainers update it by hand, at least one time each week. | Same as Cloud free | M19, R1, H3 |
| 32 | Repository configuration | All repository options | All repository options. (Inference: the worker is a wrapper on the CLI.) | Same as CE | All repository options. Environment variables can also set them. | Same as Cloud free | M2, H4 |
| 33 | Global (self-hosted) options | All. The option table has 113 entries with `globalOnly: true`. | `RENOVATE_*` environment variables or `config.js` at `/usr/src/app/config.js`. `autodiscover` is disabled. The documentation names `MEND_RNV_FORK_PROCESSING` for `forkProcessing`. The charts set `MEND_RENOVATE_FORKS_PROCESSING`, see 9.3. | Same as CE. Set them on the worker. | Only repository options. The page lists global variables only for Mend customers who pay. | 14 variables, for example `RENOVATE_ALLOWED_COMMANDS` and `RENOVATE_INHERIT_CONFIG` | O12, M3, H4 |
| 34 | Arbitrary `postUpgradeTasks` commands | The administrator sets `allowedCommands` | Not documented. (Inference: `RENOVATE_ALLOWED_COMMANDS` on the container.) | Not documented. (Inference: same on the worker.) | Not allowed. OSS plan: by request, at the discretion of Mend. | `RENOVATE_ALLOWED_COMMANDS` | O6, H5 |
| 35 | Merge Confidence badges | Yes, on all distributions | Yes | Yes | Yes. The service adds `mergeConfidence:all-badges`. | Yes | O9, W4, H3 |
| 36 | Merge Confidence Workflows | Needs a Merge Confidence API token. Mend customers who pay and OSS-plan projects get access. | Not included | Included. `MEND_RNV_MC_TOKEN` and `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT`. | Not included. OSS plan: included. | Included | O9, M3, W3, H1 |
| 37 | Security fix pull requests | `vulnerabilityAlerts` (GitHub alerts) and `osvVulnerabilityAlerts` (OSV) | CLI options. (Inference.) | CLI options. Also the Mend Remediate integration (beta, since 14.8.0, `MEND_RNV_ACTIVATION_KEY`). | CLI options. (Inference.) | CLI options. (Inference.) | O10, M14 |
| 38 | Secrets | `secrets`, `encrypted` with `privateKey`, environment variables | Environment variables, optional `base64://` prefix, chart `existingSecret` | Same as CE. One Secret for each component. | Secrets in the Developer Portal for each organization or repository. The service does not read `encrypted` values from repositories. | Same as Cloud free | O10, O6, M3, M16, H6 |
| 39 | Use without internet access | Not documented as a mode. The `-full` image and `OSV_OFFLINE_DISABLE_DOWNLOAD=true` exist. | Not documented. On GitHub, the server calls the GitHub users API at start. `MEND_RNV_GITHUB_BOT_USER_ID` stops this call. | Not documented. The Merge Confidence endpoint default is `https://developer.mend.io/`. | Not possible. (Inference: a Mend-hosted service.) | Not possible. (Inference.) | O1, O10, M3 |

### 9.2.5 Support and life cycle

| # | Capability | OSS CLI | CE | EE | Cloud free | Cloud paid | Src |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 40 | Support | GitHub Discussions of `renovatebot/renovate` | Mend.io Helpdesk: not included | Mend.io Helpdesk: included. "Defined SLAs": figures not documented. | Helpdesk not included. OSS plan: not included. | Helpdesk included | O4, W3, W5, H1 |
| 41 | Version cadence | One version for each commit. 1915 GitHub releases in 2026 up to 2026-11-27. | 27 server GitHub releases in 2026. Median gap 12 days. | Same as CE (one shared version line) | Not fixed. Lag behind OSS: a few hours to a week. Majors wait. | Same as Cloud free | O2, R2, R3, H3 |
| 42 | API compatibility promise | Not applicable | Incompatible changes only in major versions, except items with `x-no-backwards-compatibility-guarantees` | Same as CE. Package API beta has no promise. | Not documented. | Not documented. | M8, M10 |

### 9.2.6 Source keys for the matrix

| Key | Source |
| --- | --- |
| O1 | renovate/docs/usage/getting-started/running.md:L26-L69 |
| O2 | renovate/docs/usage/getting-started/running.md:L89-L107 |
| O3 | renovate/docs/usage/index.md:L67-L79, renovate/lib/modules/platform/codecommit/index.ts:L48, renovate/lib/modules/platform/gerrit/index.ts:L59, renovate/lib/modules/platform/local/index.ts:L11, renovate/lib/modules/platform/scm-manager/index.ts:L49 |
| O4 | renovate/readme.md:L36-L58, renovate/readme.md:L112-L117 |
| O5 | renovate/docs/usage/bot-comparison.md:L20-L22 |
| O6 | renovate/docs/usage/self-hosted-configuration.md: `allowedCommands` L68, `autodiscover` L191, `executionTimeout` L726-L729, `redisUrl` L1509, `reportType` L1540-L1547, `repositoryCache` L1569, `secrets` L1636 |
| O7 | renovate/docs/usage/opentelemetry.md:L8-L22 |
| O8 | renovate/docs/usage/troubleshooting.md:L23, L30-L36, renovate/docs/usage/config-overview.md:L143-L145 |
| O9 | renovate/docs/usage/merge-confidence.md:L24, L91-L93; renovate/docs/usage/self-hosted-configuration.md:L1177-L1193; renovate/lib/util/merge-confidence/index.ts:L252-L254 |
| O10 | renovate/docs/usage/configuration-options.md: `encrypted` L1779, `osvVulnerabilityAlerts` L3197-L3225, `vulnerabilityAlerts` L5492; renovate/docs/usage/self-hosted-configuration.md: `privateKey` L1340 |
| O11 | renovate/license, renovate/package.json:L140 |
| O12 | renovate/lib/config/options/index.ts (count of `globalOnly: true`) |
| O13 | renovate/docs/usage/node.md:L37 |
| O14 | renovate/docs/usage/known-limitations.md:L26 |
| M1 | renovate-ce-ee/docs/README.md:L5-L15 |
| M2 | renovate-ce-ee/docs/overview.md:L7-L13, L47-L61 |
| M3 | renovate-ce-ee/docs/configuration-options.md:L3-L4, L43-L57, L83-L126, L156, L193-L231, L237-L251, L279-L352, L358-L395, L419, L432-L447, L503-L544 |
| M4 | renovate-ce-ee/docs/advanced.md:L31-L32, L42-L61, L71-L74 |
| M5 | renovate-ce-ee/docs/high-server-availability.md:L9-L33 |
| M6 | renovate-ce-ee/docs/web-ui.md:L3-L8, L27-L41, L103-L138 |
| M7 | renovate-ce-ee/docs/rbac.md:L11-L38; EE chart release dates in R3 |
| M8 | renovate-ce-ee/docs/api.md:L23-L31, L50-L54 |
| M9 | renovate-ce-ee/docs/openapi-community.yaml, renovate-ce-ee/docs/openapi-enterprise.yaml (see 9.4) |
| M10 | renovate-ce-ee/docs/package-api.md:L12-L19 |
| M11 | renovate-ce-ee/docs/prometheus-metrics.md:L3-L9 |
| M12 | renovate-ce-ee/docs/events.md:L3, L28-L31 |
| M13 | renovate-ce-ee/docs/worker-queues.md:L11, L36-L42 |
| M14 | renovate-ce-ee/docs/remediate.md:L6-L8, renovate-ce-ee/docs/configuration-options.md:L59-L70 |
| M15 | renovate-ce-ee/docs/read-only-fs.md:L3, renovate-ce-ee/docs/tls.md, renovate-ce-ee/docs/configuration-options.md:L237-L247 |
| M16 | renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml (see 9.5) |
| M18 | renovate-ce-ee/README.md:L15-L20, renovate-ce-ee/LICENSE:L1 |
| M19 | `gh release list -R mend/renovate-ce-ee` and release notes 15.12.0 (see 9.9) |
| M20 | renovate-ce-ee/docs/installation-helm.md:L5-L12 |
| M21 | renovate-ce-ee/docs/configure-postgres-db.md:L3-L15, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L136-L146 |
| H1 | renovate/docs/usage/mend-hosted/overview.md:L5-L74, https://docs.renovatebot.com/mend-hosted/overview/ (accessed 2026-11-28) |
| H2 | renovate/docs/usage/mend-hosted/job-scheduling.md:L3-L38 |
| H3 | renovate/docs/usage/mend-hosted/hosted-apps-config.md:L13-L23, L55, L101-L104 |
| H4 | renovate/docs/usage/mend-hosted/environment-variables.md:L5-L34 |
| H5 | renovate/docs/usage/mend-hosted/faq.md:L28-L45 |
| H6 | renovate/docs/usage/mend-hosted/credentials.md:L11-L23, L102-L106 |
| R1 | Image index and configuration JSON of `ghcr.io/mend/renovate-ce:15.12.0`, `ghcr.io/mend/renovate-ee-server:15.12.0`, `ghcr.io/mend/renovate-ee-worker:15.12.0`, `ghcr.io/mend/renovate-web-server:15.12.0`; manifest requests for the `15.12.0-full` tags (registry API, read 2026-11-28) |
| R2 | `gh release list -R renovatebot/renovate --limit 2500` (read 2026-11-28) |
| R3 | `gh release list -R mend/renovate-ce-ee --limit 200` (read 2026-11-28) |
| W1 | https://docs.mend.io/renovate/latest/mend-renovate-cloud (accessed 2026-11-28) |
| W2 | https://docs.mend.io/renovate/latest/mend-renovate-cloud-resource-tiers (accessed 2026-11-28) |
| W3 | https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28) |
| W4 | https://www.mend.io/renovate/ (WebFetch summary, accessed 2026-11-28) |
| W5 | https://www.mend.io/renovate-enterprise/ (WebFetch summary, accessed 2026-11-28) |
| W6 | https://www.mend.io/mend-renovate-community/ (WebFetch summary, accessed 2026-11-28) |
| W7 | https://www.mend.io/terms-of-service/ (WebFetch summary, accessed 2026-11-28) |
| W8 | https://www.mend.io/pricing/ (page HTML fetched with curl and saved at spec/data/07-ee/web-verify/pricing.html, accessed 2026-11-28) |

NOTE: W4 to W8 are on `www.mend.io`. For W4 to W7, only WebFetch could read them. WebFetch returns a summary from a small model, not the page text. Thus, the facts from W4 to W7 are WebFetch summaries (not verified verbatim). For W8, a curl fetch saved the page HTML on 2026-11-28. The price text of W8 is in that HTML verbatim.

NOTE: W4 shows check and cross marks as images. A text fetch gave the marks in order, and five deployment columns: CLI self-hosted, Community Cloud, Community self-hosted, Enterprise Cloud, Enterprise self-hosted. The column map of W4 in rows 3, 6, 26, 35 and 40 is thus an inference from that order.

Sources: see the key table above. Also renovate/docs/usage/mend-hosted/faq.md:L64, renovate-ce-ee/docs/setup-for-github.md:L104, renovate-ce-ee/examples/env/renovate-server-config.env:L39-L54.

## 9.3 Conflicts and gaps in the sources

The sources do not agree on these points. The matrix uses the first value and records the conflict here.

1. **Community Cloud memory.** `renovate/docs/usage/mend-hosted/overview.md:L68` and the Mend tiers page W2 give 3GB and 1 vCPU. The docs.mend.io page `mend-renovate-cloud` (W1) gives 2GB and "1 CPU".
2. **Cloud platforms.** `mend-hosted/overview.md:L10-L13` and W1 list GitHub, GitLab (W1: GitLab.com), Bitbucket Cloud and Azure DevOps. `renovate/readme.md:L43` lists only GitHub.com and Bitbucket Cloud for "Mend Renovate Community (Cloud-Hosted)". `mend-hosted/credentials.md:L5-L7` names the Mend applications on GitHub, Bitbucket and Azure DevOps, but not GitLab. A WebFetch summary of W4 (not verified verbatim) gives GitHub.com, Bitbucket.org and Azure DevOps for Community Cloud and Enterprise Cloud, without GitLab. Section 8.2 gives the details.
3. **Bitbucket schedule note.** `mend-hosted/overview.md:L74` says that Bitbucket repositories run every 4 hours "to avoid hitting rate limits on GitHub APIs". The text names GitHub APIs for a Bitbucket rule.
4. **Cloud schedule of active repositories.** The scheduler table at `mend-hosted/job-scheduling.md:L12-L17` gives these frequencies:
   - Active jobs (`new`, `activated`): 4-hourly.
   - Inactive jobs (`onboarded`, `onboarding`, `silent`, `failed`): daily.
   - Blocked: weekly. All repositories: monthly.
   - Footnote 1 (L17): Renovate Enterprise jobs run every hour on GitHub and Azure DevOps.

   The status table at L28-L38 says "Hourly" for a new repository (L28) and for `activated` (L31). The two tables do not agree. `known-limitations.md:L26` gives a third value for each active repository: "roughly every three hours". In the `coderpunch` organization, the owner observed a run about every 4 hours for `activated` repositories. The owner also observed one run each day, at about 02:30 to 03:30 UTC, for `onboarded` repositories. Section 8.6 gives all sources. Section 10.3 maps these observations.
5. **`MEND_RNV_MC_TOKEN` default.** `configuration-options.md:L57` says "defaults to `off`". `examples/env/renovate-server-config.env:L46` says `auto` "(default)".
6. **LibYears refresh cron.** `api.md:L44` gives `20 * * * *` for `MEND_RNV_CRON_LIBYEARS_MV_REFRESH`. The EE chart comment at `values.yaml:L268` gives `50 * * * *`.
7. **Worker cleanup directories.** `configuration-options.md:L410-L415` lists four directories with `/opt/containerbase`. The image environment of 15.12.0 and both chart comments list three: `/tmp/renovate/cache, /tmp/renovate/repos, /home/ubuntu`.
8. **SQLite path default.** `configuration-options.md:L251` gives `/tmp/database.sqlite`. The charts set `/tmp/renovate/renovate-ce.sqlite` (CE) and `/tmp/renovate/renovate-ee.sqlite` (EE).
9. **Edition of the reports.** `configuration-options.md:L229` marks `MEND_RNV_REPORTING_ENABLED` "[Enterprise Only. From v7.0.0]". W4 shows "Reporting APIs" for Enterprise self-hosted only. But `openapi-community.yaml` has 6 `Reporting` operations. The CE chart sets `MEND_RNV_API_ENABLE_REPORTING`, and the CE Compose example sets `MEND_RNV_REPORTING_ENABLED: true`.
10. **API secret name.** `configuration-options.md:L195` names `MEND_RNV_API_SERVER_SECRET` and calls `MEND_RNV_SERVER_API_SECRET` the old name. The worker section (L523) and both chart templates use `MEND_RNV_SERVER_API_SECRET`.
11. **Self-hosted release cadence.** `running.md:L98` says "released every 2 weeks". The 2026 GitHub releases show a median gap of 12 days and a range of 2 to 35 days (9.9).
12. **Chart version numbers.** The CE chart `mend-renovate-ce` is 15.12.0, the same as the server. The EE chart `mend-renovate-enterprise-edition` is 10.12.0. Do not read the EE chart version as a server version.
13. **Stale example list.** `examples/README.md` names `renovate-ce-github.yml`, `renovate-ce-postgres.yml`, `renovate-ee-simple.yml` and `renovate-ee-server-ha-postgres.yml`. These files do not exist in the clone.
14. **Mend web prices.** The repositories and the docs.mend.io pages give no price for CE, EE or Enterprise Cloud. They tell you to contact `sales@mend.io` or Mend. The Mend page https://www.mend.io/pricing/ (W8) shows "Mend Renovate Enterprise" with the price "Up to $250 per dev/ per year". The saved page HTML of 2026-11-28 contains this text verbatim. The price unit is the "Contributing Developer". The page does not tell if the price is for Enterprise Cloud or for self-hosted EE.
15. **`forkProcessing` variable name.** `configuration-options.md:L432` names `MEND_RNV_FORK_PROCESSING`. The CE chart (`templates/deployment.yaml:L306`) and the EE chart (`templates/server-deployment.yaml:L293`) set `MEND_RENOVATE_FORKS_PROCESSING` from the key `mendRnvForksProcessing`. The sources do not tell which name the service reads.
16. **CE `ALL` scheduler and `disabled` repositories.** `configuration-options.md:L176` says that `MEND_RNV_CRON_JOB_SCHEDULER_ALL` adds jobs for all repositories "including `disabled` ones". L325-L326 say that the CE scheduler runs "against all repos, regardless of their repo state". L349-L351 say that this scheduler "Does not run on repos that are `disabled`". The documentation does not tell which statement is correct.
17. **Highest job priority.** The priority excerpt in `advanced.md:L44-L60` gives the highest value to `api-request` (130). The text at L65 gives the highest priority to a configuration change in the pull request of an `onboarding` repository (`onboarding-update`, 100).

Sources: renovate/docs/usage/mend-hosted/overview.md:L10-L13, L68, L74; renovate/docs/usage/mend-hosted/job-scheduling.md:L12-L17, L28-L38; renovate/docs/usage/known-limitations.md:L26; renovate/docs/usage/mend-hosted/credentials.md:L5-L7; renovate/readme.md:L43; renovate-ce-ee/docs/configuration-options.md:L57, L176, L195, L229, L251, L325-L326, L349-L351, L410-L415, L432, L523; renovate-ce-ee/examples/env/renovate-server-config.env:L46; renovate-ce-ee/docs/api.md:L44; renovate-ce-ee/docs/advanced.md:L44-L65; renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L268; renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L2-L4; renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L2-L4; renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L306; renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L293; renovate-ce-ee/examples/README.md:L15-L25; renovate/docs/usage/getting-started/running.md:L98; W1; W2; W4; W8; observations of the owner (Section 10.3).

## 9.4 API comparison: CE and EE OpenAPI files

The scripts `openapi_diff.py` and `openapi_md.py` load both OpenAPI files with YAML. They compare each path and method. For each shared operation, they resolve `$ref` values and compare `parameters`, `requestBody`, `responses`, `security` and `tags`. They ignore `description`, `summary` and examples. The verification scripts `oapi.py` and `oapi2.py` gave the same operation counts.

Both files have `info.version` `1.0.0`. The EE file says that it is "a superset" of the CE file. Section 6.9 lists the 17 CE operations. Section 7.10 lists the 18 EE-only operations. This subsection gives only the difference.

| Measure | CE file | EE file |
| --- | --- | --- |
| Operations (path and method) | 17 | 35 |
| Operations in both files | 17 | 17 |
| Operations in one file only | 0 | 18 |
| Component schemas | 78 | 92 |
| Schemas in one file only | 0 | 14 |
| Shared schemas with a different body (descriptions ignored) | 3 | 3 |
| Security schemes | 5 | 5 (identical) |
| Tags | `API`, `System`, `Reporting`, `Jobs`, `GitHub-Only` | Same, also `Packages API (Beta)`, `Worker-Queues`, `Enterprise-Only` |
| Occurrences of `x-no-backwards-compatibility-guarantees` | 7 (CE L1021-L2205) | 7 (EE L1821-L3352) |

The 7 marks are on the same items in both files (Section 6.9). The items are the three `cursor` parameters, three `Notes` properties and the `AnyObject` schema.

The 5 security schemes are `serverApiSecret`, `systemApiAllowedUser`, `rbacBypassUser`, `githubRoleBasedAccessControl` and `bitbucketRoleBasedAccessControl`. The security requirement of each shared operation is the same in both files. `GET /metrics` has `security: []`. Section 6.9 specifies the schemes.

The 18 EE-only operations are in three groups. All of them have the tag `Enterprise-Only`:

| Group | Operations | Count | EE version that added them |
| --- | --- | --- | --- |
| Worker queues (`System`, `Worker-Queues`) | `GET`, `POST` `/system/v1/queues`; `PATCH`, `DELETE` `/system/v1/queues/{queueName}`; `PATCH`, `DELETE` `/system/v1/orgs/{org}/queue`; `PATCH`, `DELETE` `/system/v1/repos/{orgRepo}/queue` | 8 | Not documented. |
| LibYears, dashboard and pull requests (`Reporting`) | `GET` `/api/v1/orgs/-/libyears`, `/api/v1/orgs/{org}/-/libyears`, `/api/v1/repos/{orgRepo}/-/libyears`, `/api/v1/repos/{orgRepo}/-/dashboard`, `/api/v1/repos/{orgRepo}/-/pulls` (also `GitHub-Only`) | 5 | Not documented. |
| Package API, beta (`Reporting`, `Packages API (Beta)`) | `POST` `/system/v1beta1/packages/graphql`, `/system/v1beta1/packages/{datasource}/{packageName}/jobs`, `/api/v1beta1/orgs/{org}/-/packages/graphql`, `/api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs`, `/api/v1beta1/repos/{orgRepo}/-/packages/graphql` | 5 | 15.12.0 (release notes) |

15 of the 17 shared operations are identical after `$ref` resolution. Two shared operations return a different schema:

| Operation | Schema | Properties only in the EE file | Mark in the EE file |
| --- | --- | --- | --- |
| `GET /api/v1/orgs/{org}` | `OrgReport` | `pullRequests`, `renovateStatuses` | `x-enterprise-only: true` |
| `GET /api/v1/repos/{orgRepo}` | `RepositoryStats` | `pullRequestStats`, `status` | `x-enterprise-only: true` |

The third shared schema with a different body is `RenovateDashboard`. In the CE file, `deps`, `notes` and `updates` have `type` and `additionalProperties`. The EE file does not have these two keys. No CE operation refers to `RenovateDashboard`. Only the EE-only `GET /api/v1/repos/{orgRepo}/-/dashboard` uses it.

The 14 EE-only schemas are `AssignOrgQueueRequest`, `AssignRepoQueueRequest`, `AssignableQueueName`, `CreateWorkerQueueName`, `CreateWorkerQueueRequest`, `EnqueuePackageJobsResponse`, `GraphqlError`, `GraphqlRequest`, `GraphqlResponse`, `MainQueueLiteral`, `ManagedWorkerQueueName`, `UpdateWorkerQueueRequest`, `WorkerQueue` and `WorkerQueueJobCounts`.

Both editions use the same API switches (Section 6.9). The EE-only Package APIs also need `MEND_RNV_API_BETA_PACKAGES_ENABLED=true` (Section 7.10). The paths `/health` and `/webhook` are not in the OpenAPI files (Section 6.9). The EE web container has the probe paths `/readyz` and `/livez` in the chart (9.5.4).

Sources: renovate-ce-ee/docs/openapi-community.yaml, renovate-ce-ee/docs/openapi-enterprise.yaml (paths at EE L59-L1518, `components.schemas`, `components.securitySchemes`), renovate-ce-ee/docs/api.md:L19-L31, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L819-L832, release notes of 15.12.0 (`gh release view 15.12.0 -R mend/renovate-ce-ee`), spec/data/09-compare/openapi-diff.json, spec/tools/verify-09-compare/oapi.py, spec/tools/verify-09-compare/oapi2.py.

## 9.5 Helm chart comparison

### 9.5.1 Chart metadata

| Field | CE chart | EE chart |
| --- | --- | --- |
| Directory | `helm-charts/mend-renovate-ce` | `helm-charts/mend-renovate-ee` |
| `name` | `mend-renovate-ce` | `mend-renovate-enterprise-edition` |
| `version` | `15.12.0` | `10.12.0` |
| `appVersion` | `15.12.0` | `15.12.0` |
| `apiVersion` | `v1` | `v1` |
| Helm repository | `https://mend.github.io/renovate-ce-ee` | Same |
| Leaf keys in `values.yaml` | 122 | 280 |
| Top-level keys | 29 | 14 |

A leaf key is a scalar, a list or an empty map. The script `values_tree.py` counts them in the output of `helm show values`. That output is the same as `values.yaml`, apart from one newline at the end.

### 9.5.2 Key tree structure

The CE chart has one block `renovate.*` for the application settings. It keeps the pod settings at the top level. The EE chart puts all settings under one block for each component.

| Area | CE chart keys | EE chart keys |
| --- | --- | --- |
| License | `renovate.mendRnvLicenseKey`, `renovate.mendRnvAcceptTos` | `license.mendRnvLicenseKey`, `license.mendRnvAcceptTos`, `license.existingSecret` |
| Server settings | `renovate.*` | `renovateServer.*` |
| Worker settings | `renovate.*` | `renovateWorker.*` |
| Web UI | none | `renovateWeb.*` |
| Image | `image.repository`, `image.tag`, `image.useFull`, `image.pullPolicy` | `renovateServer.image.*`, `renovateWorker.image.*`, `renovateWeb.image.*`, each with `repository`, `version`, `pullPolicy` |
| Pod settings | top level: `resources`, `podSecurityContext`, `containerSecurityContext`, `livenessProbe`, `readinessProbe`, `nodeSelector`, `tolerations`, `affinity`, `extraVolumes` and others | One copy under each of `renovateServer`, `renovateWorker`, `renovateWeb` |
| Persistent volume | `cachePersistence.*`, `cacheInMemory.enabled`, `disableCacheVolume` | `dataPersistence.*`, `dataInMemory.enabled`, `renovateWorker.disableCacheVolume` |
| Services | `service.*` | `service.*` (server), `serviceWeb.*` (web) |
| Extra objects | `extraConfigMaps` | `extraConfigMaps`, `extraDeploy` |
| Database | `postgresql.*` | `postgresql.*` (same keys) |

`values_map.py` maps each CE key to the EE key with the same relative path. These CE `renovate.*` keys go to more than one EE component:

| CE key | EE keys |
| --- | --- |
| `renovate.existingSecret` | `license.existingSecret`, `renovateServer.existingSecret`, `renovateWorker.existingSecret`, `renovateWeb.existingSecret` |
| `renovate.extraEnvVars` | `renovateServer.extraEnvVars`, `renovateWorker.extraEnvVars`, `renovateWeb.extraEnvVars` |
| `renovate.logLevel` | `renovateServer.logLevel`, `renovateWorker.logLevel`, `renovateWeb.logLevel` |
| `renovate.logFormat` | `renovateServer.logFormat`, `renovateWorker.logFormat` |
| `renovate.mendRnvPlatform`, `renovate.mendRnvEndpoint` | `renovateServer.*`, `renovateWeb.*` |
| `renovate.mendRnvDisableGlobalAgent`, `renovate.mendRnvEnableHttp2`, `renovate.mendRnvPrometheusMetricsEnabled` | `renovateServer.*`, `renovateWorker.*` |

These CE keys go to `renovateWorker.*` only:

- `config`, `githubComToken`, `pipIndexUrl`, `npmrcExistingSecret`, `noNodeTlsVerify`, `noGitTlsVerify`, `renovateUserAgent`.
- `mendRnvWorkerExecutionTimeout`, `mendRnvWorkerCleanup`, `mendRnvWorkerCleanupDirs`, `mendRnvWorkerNodeArgs`, `mendRnvDiskUsageWarnThreshold`, `mendRnvDiskUsageFilter`.

The other `renovate.mendRnv*` keys of CE go to `renovateServer.*` only. Examples are the platform credentials, the webhook keys, the API switches, the crons, the log history keys, the TLS server keys and `mendRnvServerRbacEnabled`.

### 9.5.3 Keys only in the EE chart

| Component | Keys | Purpose |
| --- | --- | --- |
| Root | `extraDeploy` | Extra manifests, for example KEDA `ScaledJob` or `ScaledObject` |
| Root | `serviceWeb.type`, `serviceWeb.ports.http`, `serviceWeb.ports.https`, `serviceWeb.annotations`, `serviceWeb.labels` | Service of the web UI |
| `renovateServer` | `replicas` | Server count. Default 1. The comment says "for SQLite only 1 replica is allowed". |
| `renovateServer` | `mendRnvCronJobSchedulerHot`, `mendRnvCronJobSchedulerCold`, `mendRnvCronJobSchedulerCapped` | EE schedulers |
| `renovateServer` | `mendRnvMergeConfidenceEndpoint`, `mendRnvMergeConfidenceToken` | Merge Confidence Workflows |
| `renovateServer` | `mendRnvLibYearsMVRefreshCron` | LibYears report refresh |
| `renovateServer` | `mendRnvActivationKey`, `mendRnvRemediateMode`, `mendRnvRemediateServerSecret`, `mendRnvRemediateControllerUrl`, `mendRnvRemediateSkipDatasourceRedirect` | Mend Remediate integration |
| `renovateWorker` | `replicas`, `pools`, `restartPolicy` | Worker count, worker pools |
| `renovateWorker` | `mendRnvWorkerQueues`, `mendRnvSingleJobWorker`, `mendRnvExitInactiveCount` | Queue routing and KEDA patterns |
| `renovateWorker` | `mendRnvClientHttpsConfig`, `mendRnvClientHttpsConfigPath` | TLS client of the worker |
| `renovateWeb` | `enabled`, `replicas` and 16 `mendRnv*` keys. `mendRnvPlatform` and `mendRnvEndpoint` also exist in CE. | Web UI, see Appendix C |

With the same relative path, 8 CE leaf keys have no EE key:

- `image.tag` and `image.useFull`. The EE chart uses `image.version` for each component.
- The 5 `cachePersistence.*` keys and `cacheInMemory.enabled`. The EE chart has the same keys under the names `dataPersistence.*` and `dataInMemory.enabled`.

### 9.5.4 Defaults that differ

| Setting | CE default | EE default |
| --- | --- | --- |
| `nameOverride`, `fullnameOverride` | `""` | `"mend-renovate"` |
| Image reference | `ghcr.io/mend/renovate-ce` with `tag: 15.12.0` and `useFull: true`. The template renders `15.12.0-full`. | Server `15.12.0@sha256:37dad2ce…`, worker `15.12.0-full@sha256:a9fb0d10…`, web `15.12.0@sha256:356e6fb9…` |
| `pullPolicy` | `IfNotPresent` | `Always` |
| `mendRnvSqliteFilePath` | `/tmp/renovate/renovate-ce.sqlite` | `/tmp/renovate/renovate-ee.sqlite` |
| `mendRnvServerApiSecret` | empty | `abc123` |
| `resources` | `{}` | Limits `4096Mi` and `2000m`. Requests `512Mi` and `10m`. Same for server, worker and web. |
| `podSecurityContext` | `{}` | `runAsNonRoot: true`, `seccompProfile.type: RuntimeDefault` |
| `containerSecurityContext` | `{}` | `allowPrivilegeEscalation: false`, `runAsNonRoot: true`, `runAsUser: 12021`, `readOnlyRootFilesystem: false`, drop `ALL` |
| `automountServiceAccountToken` | No key. The template does not set the field. | `false` for each component |
| `livenessProbe.initialDelaySeconds` | `2` | `60` |
| `readinessProbe.initialDelaySeconds` | No key | `20` |
| `readinessProbe.periodSeconds` | `10` | `20` |
| Probe port | `http` | `ee-server`, `ee-worker`, `ee-web` |
| Web probe paths | Not applicable | `/readyz`, `/livez` |
| Deployment replicas | Fixed to `1` in the template | `renovateServer.replicas`, `renovateWorker.replicas`, `renovateWeb.replicas` |

WARNING: The EE chart default `renovateServer.mendRnvServerApiSecret: abc123` is a public value. Set your own secret before you deploy the EE chart.

### 9.5.5 Rendered objects

`helm template` with the release name `rnv` gives these objects:

| Values | Objects |
| --- | --- |
| CE defaults | Secret `mend-renovate-ce`; ConfigMap `rnv-mend-renovate-ce-config-js`; Service `rnv-mend-renovate-ce`; Deployment `rnv-mend-renovate-ce` (1 replica) |
| EE defaults | Secrets `mend-renovate-license`, `mend-renovate-server`, `mend-renovate-worker`; ConfigMap `mend-renovate-config-js`; Service `mend-renovate-svc-server`; Deployments `mend-renovate-server`, `mend-renovate-worker` |
| EE with `renovateWeb.enabled=true`, `renovateWeb.mendRnvPlatform=github`, `postgresql.enabled=true`, `renovateServer.replicas=2` | The EE default objects; also Service `mend-renovate-svc-web` and Deployment `mend-renovate-web`; server Deployment with 2 replicas |

These facts come from the rendered output and the templates:

- All Deployments of both charts use the `Recreate` strategy.
- The EE chart renders `renovateServer.replicas: 2` also when `postgresql.enabled` is `false`. Only a comment in `values.yaml` limits SQLite to one server.
- The CE template sets the old variable names `MEND_RNV_PROMETHEUS_METRICS_ENABLED` and `MEND_RNV_SERVER_API_SECRET`. The EE server template sets `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` and `MEND_RNV_SERVER_API_SECRET`.
- The EE chart digests are the digests of the `amd64` image manifests, not of the multi-architecture image index. For example, the server pin is `sha256:37dad2ce…`, and the server index digest is `sha256:64ae7ac9…`. The CE chart pins no digest. Section 7.1 has the full digest table.

(Inference.) On an `arm64` Kubernetes node, the default EE chart pulls an `amd64` image. For `arm64` nodes, set `image.version` to a tag or to the index digest.

Sources: renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L1-L9, renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L1-L9, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L1-L5, L60, L66, L225-L268, L276-L298, L334-L385, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L1-L17, L48, L86-L93, L141-L163, L211-L237, L268-L269, L320-L354, L364-L382, L428-L542, L688-L837, L888-L929, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L15, L20-L21, L49, L258, L262, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L15, L21-L22, L39, L317, L321, renovate-ce-ee/docs/installation-helm.md:L16-L20, spec/data/09-compare/values-map.txt, spec/tools/verify-09-compare/vals.py, spec/tools/verify-09-compare/vmap.py, `helm template` output in spec/data/09-compare/verify/, registry API of `ghcr.io` (read 2026-11-28).

## 9.6 Docker Compose example comparison

Section 6.18 specifies the CE example `docker-compose-renovate-community.yml`. Section 7.18 specifies the EE example `docker-compose-renovate-enterprise.yml`. The two files differ in these points:

| Aspect | CE file | EE file |
| --- | --- | --- |
| Services | `renovate-ce`, no `deploy.replicas` | `rnv-ee-server` (`deploy.replicas: 1`) and `rnv-ee-worker` (`deploy.replicas: 2`) |
| Image pins | `ghcr.io/mend/renovate-ce:15.12.0@sha256:e772a23e…` (image index) | Server `ghcr.io/mend/renovate-ee-server:15.12.0@sha256:64ae7ac9…`, worker `ghcr.io/mend/renovate-ee-worker:15.12.0@sha256:4a8af388…`. Both are image index digests. The worker uses the slim tag. |
| Ports | `80:8080` | Server `80:8080`. The worker has no port. |
| Worker settings | None. The one container does the worker actions. | Worker: `MEND_RNV_SERVER_HOSTNAME=http://rnv-ee-server:8080` and `RENOVATE_REPOSITORY_CACHE=enabled` |
| SQLite file | `/db/renovate-db.sqlite` | `/db/renovate-ee.sqlite` |
| Bitbucket env file (commented) | `../env/bitbucket.env`. This file is not in `examples/env/`. | `../env/bitbucket-server.env` |
| Scale note | None | `--scale rnv-ee-server=3 --scale rnv-ee-worker=4`. More servers need PostgreSQL and a load balancer. |

Both files set `MEND_RNV_ADMIN_API_ENABLED`, the old name of `MEND_RNV_API_ENABLED`. Both files also set `MEND_RNV_REPORTING_ENABLED`, which the documentation marks "[Enterprise Only]" (9.3, item 9). Both read `examples/env/mend-renovate.env`. That file sets the public 10-repository license key and `MEND_RNV_SERVER_API_SECRET=abc123`.

The other example files add services for these editions:

| File | Content | Edition use in the examples |
| --- | --- | --- |
| `docker-compose-nginx.yml` | NGINX on port `4000` in front of `rnv-ee-server` | EE server high availability |
| `docker-compose-postgresql.yml` | PostgreSQL `16.1` and pgAdmin | CE or EE |
| `docker-compose-kafka.yml` | `apache/kafka-native` | EE event notifications |
| `docker-compose-minio-s3.yml` | MinIO for S3 job logs | CE or EE |
| `docker-compose-ngrok.yml` | Public URL for webhooks | CE or EE |

Sources: renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L1-L45, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml:L1-L91, renovate-ce-ee/examples/docker-compose/docker-compose-nginx.yml:L1-L11, renovate-ce-ee/examples/docker-compose/docker-compose-postgresql.yml:L1-L12, renovate-ce-ee/examples/docker-compose/docker-compose-kafka.yml:L1-L3, renovate-ce-ee/examples/docker-compose/docker-compose-minio-s3.yml:L1-L10, renovate-ce-ee/examples/docker-compose/docker-compose-ngrok.yml:L1-L10, renovate-ce-ee/examples/env/mend-renovate.env:L8-L13, registry API of `ghcr.io` (read 2026-11-28).

## 9.7 Environment variables by edition

The script `envvar_class.py` reads the definitions in `docs/configuration-options.md`. It records the document section and the "[Enterprise only]" marks. The verification script `envclass.py` gave the same split. Appendix C has the full catalogue with defaults and an edition column. This subsection gives only the edition split.

| Group in `configuration-options.md` | Count | Edition |
| --- | --- | --- |
| Unique defined names in the file | 85 | 79 `MEND_RNV_*` names, `GITHUB_COM_TOKEN` and the 5 `PG*` PostgreSQL names |
| Only in the section "Community Edition and Enterprise Server", no Enterprise mark | 58 | CE and EE server. 52 of them are `MEND_RNV_*` names. |
| In that section, with an "[Enterprise only]" mark | 8 | EE server |
| In that section, under "Mend Remediate Config" | 3 | EE server (L64) |
| In both sections (server and worker) | 8 | CE, EE server and EE worker |
| Only in the section "Enterprise Worker" | 8 | EE worker, as the documentation says. The CE chart also sets 3 of them. |

The 8 marked EE server variables are `MEND_RNV_MC_TOKEN`, `MEND_RNV_API_BETA_PACKAGES_ENABLED`, `MEND_RNV_REPORTING_ENABLED`, `MEND_RNV_CRON_JOB_SCHEDULER_HOT`, `MEND_RNV_CRON_JOB_SCHEDULER_COLD`, `MEND_RNV_CRON_JOB_SCHEDULER_CAPPED`, `MEND_RNV_VERSION_CHECK_INTERVAL` and `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT`.

The 3 Remediate variables are `MEND_RNV_ACTIVATION_KEY`, `MEND_RNV_REMEDIATE_SERVER_SECRET` and `MEND_RNV_REMEDIATE_CONTROLLER_URL`.

The 8 worker-only variables are `MEND_RNV_SERVER_HOSTNAME`, `MEND_RNV_SERVER_API_SECRET`, `MEND_RNV_WORKER_EXECUTION_TIMEOUT`, `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED`, `MEND_RNV_DISK_USAGE_WARN_THRESHOLD`, `MEND_RNV_DISK_USAGE_FILTER`, `MEND_RNV_SINGLE_JOB_WORKER` and `MEND_RNV_NODE_OPTIONS`. The CE chart sets `MEND_RNV_WORKER_EXECUTION_TIMEOUT`, `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` and `MEND_RNV_DISK_USAGE_FILTER`. CE also uses `MEND_RNV_SERVER_API_SECRET` as the old name of `MEND_RNV_API_SERVER_SECRET`.

Other documents define 28 more `MEND_RNV_*` names. 26 of these names do not occur in `configuration-options.md`. `MEND_RNV_SERVER_RBAC_ENABLED` and `MEND_RNV_ADMIN_API_ENABLED` occur there, but without a definition.

| Document | Names | Edition | Appendix C |
| --- | --- | --- | --- |
| `web-ui.md` | 17 | EE web UI | C.13 |
| `events.md` | 5 (Kafka) | EE worker | C.12 |
| `worker-queues.md` | 1 (`MEND_RNV_WORKER_QUEUES`) | EE worker | C.10 |
| `api.md` | 1 (`MEND_RNV_CRON_LIBYEARS_MV_REFRESH`) | Not marked. Only the EE chart sets it. | C.5 |
| `rbac.md` | 2 (`MEND_RNV_SERVER_RBAC_ENABLED`, `MEND_RNV_CACHE_TTL_OVERRIDES_MAP`) | CE and EE | C.5 |
| `setup-for-github.md` | 1 (`MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS`) | Not marked. | C.3 |
| `setup-for-*.md` | 1 (`MEND_RNV_ADMIN_API_ENABLED`, old name) | CE and EE | C.5 |

The charts set 4 names that no document in the clone defines: `MEND_RNV_EXIT_INACTIVE_COUNT`, `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT`, `MEND_RNV_USER_AGENT` and the old name `MEND_RNV_PROMETHEUS_METRICS_ENABLED`. The charts set `MEND_RENOVATE_FORKS_PROCESSING`, not the documented `MEND_RNV_FORK_PROCESSING` (9.3, item 15).

These variables have a different default in each edition:

| Variable | CE default | EE default |
| --- | --- | --- |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | `0 * * * *` (hourly). The sources do not agree if it includes `disabled` repositories (9.3, item 16). | `30 0 1 * *` (monthly). Enabled repositories only (L349-L352). |
| `MEND_RNV_CRON_JOB_SCHEDULER` (deprecated since 7.3.0) | Replaced by `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | Replaced by `MEND_RNV_CRON_JOB_SCHEDULER_HOT` |

Sources: renovate-ce-ee/docs/configuration-options.md:L36-L540 (definitions), L59-L70, L316-L354, L432, renovate-ce-ee/docs/web-ui.md:L43-L138, renovate-ce-ee/docs/events.md:L10-L16, renovate-ce-ee/docs/worker-queues.md:L65-L69, renovate-ce-ee/docs/api.md:L44, renovate-ce-ee/docs/rbac.md:L11, L24, renovate-ce-ee/docs/setup-for-github.md:L104, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl, spec/data/09-compare/envvars-class.md, spec/tools/verify-09-compare/envclass.py.

## 9.8 Licensing

This subsection reports what the license texts and pages say. It is not legal advice.

### 9.8.1 Renovate OSS

| Fact | Value | Source |
| --- | --- | --- |
| SPDX identifier | `AGPL-3.0-only` | `package.json:L140`, `readme.md:L3` |
| License text | GNU Affero General Public License, Version 3, 19 November 2007 | `license:L1-L2` |
| Hosted use | The project says: "Neither license is relevant to the end user though if consuming through an App/SaaS." | `bot-comparison.md:L119` |

The AGPL text states these rules:

- Section 2 "explicitly affirms your unlimited permission to run the unmodified Program". You can make, run and propagate covered works that you do not convey.
- Section 13 applies "if you modify the Program". If users interact with that version remotely through a computer network, it must offer them the Corresponding Source. The offer must be at no charge, from a network server.
- Section 13 also allows a combination with a work under GPL version 3.
- Sections 15 and 16 give no warranty and limit liability.

### 9.8.2 Mend Renovate CE and EE

| Fact | Value | Source |
| --- | --- | --- |
| Software license | "Mend Renovate is proprietary software" | `LICENSE:L1` |
| Documentation and examples | MIT license, "Copyright 2020 Mend Ltd" | `LICENSE:L1-L3`, `README.md:L20` |
| Terms of use | "Use of Mend Renovate CE/EE is bound by Mend's Terms of Service" | `README.md:L17` |
| EULA | "licensed using an end-user license agreement (EULA) and not the Affero General Public License" | `running.md:L99` |
| Consent switch | `MEND_RNV_ACCEPT_TOS=y` on the server, the worker and the web UI | `configuration-options.md:L43`, `L524`; `web-ui.md:L47` |
| License key | `MEND_RNV_LICENSE_KEY` on the server, the worker and the web UI | `configuration-options.md:L45`, `L525`; `web-ui.md:L49` |
| CE public key | A published unregistered key allows "up to 10 repositories". Its first part decodes to `{"limit":"10"}`. | `configuration-options.md:L49-L51` |
| CE registered key | Free, for an unrestricted number of repositories. Register on `https://www.mend.io/mend-renovate-community/`. | `configuration-options.md:L53` |
| EE key | Contact Mend | `configuration-options.md:L55` |
| Web UI | Needs an Enterprise license key to start | `web-ui.md:L39-L41` |
| Image labels | "This Docker image contains proprietary software from Mend.io." Vendor "Mend.io (White Source Ltd.)". | R1 |
| Mend Remediate | Needs a Mend Remediate activation key (`MEND_RNV_ACTIVATION_KEY`) | `remediate.md:L55` |

Two WebFetch summaries of https://www.mend.io/terms-of-service/ (W7) reported these clauses (not verified verbatim):

- The page shows "Last Updated: March 2025".
- Section 4 ("License to Use our Platform; Restrictions on Use") gives a "non-exclusive, non-sublicensable, non-assignable, non-transferable, revocable right to use the Platform". The first summary added "solely for your internal business operations".
- Section 4 does not allow you to "reverse engineer" the Platform.
- Section 4 does not allow you to "perform or disclose any performance tests or benchmark on the Platform".
- Section 17 says: "THE FREE SERVICES ARE PROVIDED "AS-IS"".

The repository does not say if these clauses apply to the self-hosted images in the same way as to the hosted platform. Ask Mend for the binding terms.

### 9.8.3 Mend-hosted service

| Fact | Value | Source |
| --- | --- | --- |
| Plans | Community Cloud (Free), Community (OSS) Cloud (free, on request), Enterprise Cloud (Paid) | H1 |
| OSS plan rule | Projects with an OSI-approved license can request it. "Acceptance is at the discretion of Mend." | `mend-hosted/overview.md:L46-L51` |
| Paid plan | "Contact Mend at sales@mend.io for purchase details." | `mend-hosted/overview.md:L57` |
| Price | Not in the repositories or on docs.mend.io. The Mend page https://www.mend.io/pricing/ shows "Up to $250 per dev/ per year" for "Mend Renovate Enterprise". The page does not tell if the price is for Enterprise Cloud or for self-hosted EE. See 9.3, item 14. | W4, W5, W8 |
| Terms that apply | Not documented in the sources. | - |

Sources: renovate/license:L1-L2, L142-L166, L540-L560, L587-L608, renovate/package.json:L140, renovate/readme.md:L3, renovate/docs/usage/bot-comparison.md:L119, renovate/docs/usage/getting-started/running.md:L99, renovate-ce-ee/LICENSE:L1-L3, renovate-ce-ee/README.md:L15-L20, renovate-ce-ee/docs/configuration-options.md:L43-L55, L524-L525, renovate-ce-ee/docs/web-ui.md:L39-L49, renovate-ce-ee/docs/remediate.md:L55, renovate/docs/usage/mend-hosted/overview.md:L36-L57, https://www.mend.io/terms-of-service/ (WebFetch summary, accessed 2026-11-28), https://www.mend.io/pricing/ (page HTML saved at spec/data/07-ee/web-verify/pricing.html, accessed 2026-11-28), https://www.mend.io/mend-renovate-community/ (WebFetch summary, accessed 2026-11-28), image labels of R1.

## 9.9 Releases and versioning

### 9.9.1 Version rules of the self-hosted server

The overview of `mend/renovate-ce-ee` gives these rules:

- The server has its own SemVer version line. It is independent of the CLI version.
- Major: only incompatible changes.
- Minor: new features and bug fixes that can be unstable.
- Patch: only bug fixes that make the product more stable.
- New CLI features (CLI minor versions) go only into server minor versions. One server version usually contains many CLI versions.
- The release cadence has no fixed interval. Mend usually tests new CLI features on the hosted GitHub App first.
- Incompatible API changes come only in major versions, except items with `x-no-backwards-compatibility-guarantees`.

CE and EE share one version number and one server GitHub release. The 13.0.0 notes list one Renovate pull request ("update mend renovate docker images to v13") for the images in the repository.

### 9.9.2 Artifacts and tags

| Artifact | Tag or version scheme | Example for 15.12.0 |
| --- | --- | --- |
| GitHub release of the server | `X.Y.Z` | `15.12.0`, 2026-11-18 |
| GitHub release of the CE chart | `mend-renovate-ce-X.Y.Z` | `mend-renovate-ce-15.12.0` |
| GitHub release of the EE chart | `mend-renovate-enterprise-edition-A.B.C` | `mend-renovate-enterprise-edition-10.12.0` |
| CE image | `X.Y.Z` (slim), `X.Y.Z-full` | `ghcr.io/mend/renovate-ce:15.12.0-full` |
| EE server image | `X.Y.Z` | `ghcr.io/mend/renovate-ee-server:15.12.0` |
| EE worker image | `X.Y.Z` (slim), `X.Y.Z-full` | `ghcr.io/mend/renovate-ee-worker:15.12.0-full` |
| EE web image | `X.Y.Z` | `ghcr.io/mend/renovate-web-server:15.12.0` |
| Bundled CLI version | Image environment variable `MEND_RNV_RENOVATE_VERSION` (CE and EE server images) | `44.249.1` |
| Server version in API responses | EE response header `Renovate-EE-Version` | Not applicable |
| Helm repository of the charts | `https://mend.github.io/renovate-ce-ee`, chart names `mend-renovate-ce` and `mend-renovate-enterprise-edition` | `mend-renovate-ce-ee/mend-renovate-ce` version `15.12.0` |
| OCI copy of the charts | `oci://ghcr.io/mend/charts/<chart name>`, tag = chart version | `oci://ghcr.io/mend/charts/mend-renovate-enterprise-edition` tag `10.12.0` |

The workflow `.github/workflows/main.yml` of `mend/renovate-ce-ee` runs on each push to `main`. It runs `helm/chart-releaser-action` on the directory `helm-charts`. Then it pushes each packaged chart with `helm push` to `oci://ghcr.io/${GITHUB_REPOSITORY_OWNER}/charts`. The installation guides name only the Helm repository URL. A read-only registry read on 2026-11-28 found these OCI repositories:

- `ghcr.io/mend/charts/mend-renovate-ce`: 16 tags, from `14.6.1` to `15.12.0`. The tag `15.3.0` is not in the list.
- `ghcr.io/mend/charts/mend-renovate-enterprise-edition`: 15 tags, from `9.4.1` to `10.12.0`. The tag `10.3.0` is not in the list.
- The manifests of `15.12.0` and `10.12.0` have the Helm media types `application/vnd.cncf.helm.config.v1+json` and `application/vnd.cncf.helm.chart.content.v1.tar+gzip`. Their annotation `org.opencontainers.image.created` is 2026-11-18T13:23:45Z.

The sources do not tell why the two tags are not in the OCI lists. (Not documented.)

The CE chart version follows the server version. Chart-only patch versions also occur. CE chart 14.2.1 came on 2026-04-08 with `appVersion` 14.2.0. CE charts 14.6.1 and 14.6.2 came on 2026-06-02 with `appVersion` 14.6.0. The EE chart has its own version line:

| Server line | EE chart versions in 2026 | Example |
| --- | --- | --- |
| 13.x | 7.x | 7.3.0 for 13.3.0 |
| 14.0.0 to 14.2.0 | 8.0.0 to 8.2.0, then chart-only 9.0.0 (2026-03-25) and 9.0.1 (2026-04-08) with `appVersion` 14.2.0 | 8.0.0 for 14.0.0 |
| 14.3.0 to 14.8.0 | 9.1.0 to 9.6.0. There is no 9.4.0. The first EE chart for 14.6.0 is 9.4.1 (2026-06-02). | 9.6.0 for 14.8.0 |
| 15.x | 10.x, same minor number | 10.12.0 for 15.12.0 |

The `appVersion` values come from `Chart.yaml` at the chart tags (`gh api`, read 2026-11-28). The verifier read the tags of the EE charts 7.3.0, 9.0.0, 9.0.1, 9.4.1 and 9.6.0 and of the CE charts 14.2.1, 14.6.1 and 14.6.2.

The chart GitHub releases of 15.12.0 have only the chart description as their body.

### 9.9.3 Cadence of the self-hosted server

`cadence.py` gives these values for the server GitHub releases from 2026-01-01 to 2026-11-28:

| Measure | Value |
| --- | --- |
| Server GitHub releases | 27 (13.3.0 on 2026-01-12 to 15.12.0 on 2026-11-18) |
| Release days | 25 |
| Gap between release days | Median 12 days, minimum 2, maximum 35 |
| Major versions | 14.0.0 (2026-02-23), 15.0.0 (2026-07-13) |
| Prereleases | 15.9.0 (2026-10-23) |
| Out-of-band security versions | 15.9.0 and 15.10.0, both 2026-10-23 |
| Next planned version | 16.0.0, a major version with CLI v45 (notes of 15.12.0) |

In 2026, each server GitHub release had a CE chart GitHub release with the same version on the same day. Each one also had an EE chart GitHub release on the same day, except 14.6.0. Its EE chart 9.4.1 came on 2026-06-02. The causes of the major versions were:

- 14.0.0: CLI major update from 42.99.0 to 43.26.5. The RBAC cache default changed from 60 minutes to 5 minutes.
- 15.0.0: API timestamps changed to RFC 3339.
- 13.0.0 (2025-12-01): CLI major update from 41.171.4 to 42.19.9.

15.2.0 was a minor version, but it updated the CLI from 43.280.0 to 44.11.4. The notes say that CLI 44.0.0 "was incorrectly flagged as a major bump".

15.9.0 had known problems. Its notes recommend to skip it and to use 15.10.0.

### 9.9.4 Map from server version to CLI version

`cli_map.py` reads the line "Renovate CLI: Update from X to Y" in each release note. The 2026 values are:

| Date | Server | CLI before | CLI after |
| --- | --- | --- | --- |
| 2026-01-12 | 13.3.0 | 42.59.0 | 42.74.5 |
| 2026-01-26 | 13.4.0 | 42.74.5 | 42.92.1 |
| 2026-02-10 | 13.5.0 | No CLI update in the notes | - |
| 2026-02-12 | 13.6.0 | 42.92.1 | 42.99.0 |
| 2026-02-23 | 14.0.0 | 42.99.0 | 43.26.5 |
| 2026-03-11 | 14.1.0 | 43.26.5 | 43.55.4 |
| 2026-03-11 | 14.1.1 | 43.55.4 | 43.59.0 |
| 2026-03-23 | 14.2.0 | 43.59.0 | 43.64.4 |
| 2026-04-09 | 14.3.0 | 43.64.4 | 43.102.11 |
| 2026-04-20 | 14.4.0 | 43.102.11 | 43.123.8 |
| 2026-04-27 | 14.5.0 | 43.123.8 | 43.141.3 |
| 2026-06-01 | 14.6.0 | 43.141.3 | 43.202.1 |
| 2026-06-17 | 14.7.0 | 43.202.1 | 43.219.0 |
| 2026-06-29 | 14.8.0 | 43.219.0 | 43.243.0 |
| 2026-07-13 | 15.0.0 | 43.243.0 | 43.259.2 |
| 2026-07-29 | 15.1.0 | 43.259.2 | 43.280.0 |
| 2026-08-10 | 15.2.0 | 43.280.0 | 44.11.4 |
| 2026-08-18 | 15.3.0 | No CLI update in the notes | - |
| 2026-08-27 | 15.4.0 | 44.11.4 | 44.39.0 |
| 2026-09-07 | 15.5.0 | 44.39.0 | 44.61.3 |
| 2026-09-25 | 15.6.0 | 44.61.3 | 44.103.0 |
| 2026-10-06 | 15.7.0 | 44.103.0 | 44.134.1 |
| 2026-10-20 | 15.8.0 | 44.134.1 | 44.164.1 |
| 2026-10-23 | 15.9.0 | 44.164.1 | 44.176.3 |
| 2026-10-23 | 15.10.0 | 44.176.3 | 44.180.0 |
| 2026-11-02 | 15.11.0 | 44.180.0 | 44.188.2 |
| 2026-11-18 | 15.12.0 | 44.188.2 | 44.249.1 |

The image environment of 15.12.0 confirms the last row: `MEND_RNV_RENOVATE_VERSION=44.249.1`.

The verification script `rel.py` compared the dates for all 25 server versions of 2026 with a CLI update. The server release came 0 to 11 days after the GitHub release of its bundled CLI version. The median is 4 days. Examples: 44.249.1 on 2026-11-17 in 15.12.0 on 2026-11-18; 43.64.4 on 2026-03-12 in 14.2.0 on 2026-03-23.

The release notes also list the tool versions of the slim and full images. For example, the slim images of 15.12.0 contain git `2.56.1` and jq `1.8.2`. The full images of 15.12.0 list 36 tools, for example node `24.22.3` and python `3.14.10`.

### 9.9.5 Cadence of the OSS CLI

Section 5.15 specifies the OSS release process. This table gives the 2026 values for the comparison with the server.

| Measure | Value |
| --- | --- |
| Release rule | One version for each commit (`running.md:L98`) |
| GitHub releases in 2026 | 1915, from 42.69.2 (2026-01-01) to 45.3.2 (2026-11-27) |
| Latest version on 2026-11-28 | 45.3.2, published 2026-11-27, `isLatest` true |
| Major versions in 2026 | 43.0.0 (2026-01-29), 44.0.0 (2026-07-29), 45.0.0 (2026-11-26) |
| Prereleases in 2026 | 8, for example `45.0.0-next.1` (2026-11-10) and `46.0.0-next.1` (2026-11-27) |
| Last 100 GitHub releases | From 2026-11-13 to 2026-11-27 |
| Version of the clone | `package.json` has `0.0.0-semantic-release`. Semantic release sets the version at publish time. (Inference.) |

On 2026-11-28, the newest self-hosted server (15.12.0) contains CLI 44.249.1. The newest OSS CLI is 45.3.2.

### 9.9.6 Version of the Mend-hosted service

The maintainers of the Mend-hosted service update the CLI by hand, with no fixed schedule. The service can lag a few hours to a week behind OSS, and major versions wait. Section 8.4 specifies this policy and the `renovateVersion` log field.

Sources: renovate-ce-ee/docs/overview.md:L77-L101, renovate-ce-ee/docs/api.md:L50-L54, renovate-ce-ee/docs/configuration-options.md:L430, renovate-ce-ee/docs/web-ui.md:L8, renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L3-L4, renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L3-L4, release notes 13.0.0, 14.0.0, 15.0.0, 15.2.0, 15.9.0, 15.10.0, 15.12.0 (`gh release view <tag> -R mend/renovate-ce-ee`), `gh release list -R mend/renovate-ce-ee --limit 200`, `gh release list -R renovatebot/renovate --limit 2500`, renovate/package.json:L4, renovate/docs/usage/getting-started/running.md:L98, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L17-L46, registry API of `ghcr.io` (read 2026-11-28), `gh api repos/mend/renovate-ce-ee/contents/helm-charts/<chart>/Chart.yaml?ref=<chart tag>` (read 2026-11-28), spec/data/09-compare/server-cli-map.md, spec/tools/verify-09-compare/rel.py, renovate-ce-ee/.github/workflows/main.yml:L1-L54, renovate-ce-ee/docs/installation-helm.md:L16-L27, registry API `https://ghcr.io/v2/mend/charts/<chart>/tags/list` and `/manifests/<tag>` with an anonymous pull token (read 2026-11-28; spec/data/final-critic/oci-tags-*.json, spec/data/final-critic/oci-manifest-*.json).

## 9.10 Decision guide

This guide uses only the rows of the matrix in 9.2. The row numbers are in the last column.

| If you need this | The editions that fit | Matrix rows |
| --- | --- | --- |
| No vendor license, no Mend account, and an open-source license | OSS CLI | 3, 4, 5 |
| A platform that CE and EE do not support, on your own infrastructure: Azure DevOps, Bitbucket Cloud, AWS CodeCommit, Forgejo, Gitea, Gerrit or SCM-Manager | OSS CLI | 6 |
| Full control of all global options | OSS CLI | 33 |
| Self-hosted, free, with a scheduler, webhooks and a priority queue | CE | 3, 10, 12, 13 |
| More than one job at a time on your own infrastructure | EE, or the OSS CLI with your own job orchestration (Inference.) | 14, 15 |
| A server that continues after one server stops | EE with PostgreSQL and a load balancer | 16, 17 |
| A web UI for your own deployment | EE | 21, 22 |
| Worker queues, Kafka events, LibYears reports or the Package API | EE | 24, 26, 27, 30 |
| Merge Confidence Workflows | EE, Cloud paid, or Cloud free with the OSS plan | 36 |
| Vendor support | EE or Cloud paid | 40 |
| No infrastructure to operate, for a cloud Git platform | Cloud free or Cloud paid | 2, 6 |
| Hourly schedule (GitHub, Azure DevOps) and up to 16 parallel jobs without own infrastructure | Cloud paid | 10, 14 |
| Arbitrary `postUpgradeTasks` commands | OSS CLI, CE or EE (Inference for CE and EE), or Cloud paid | 34 |
| A network without internet access | OSS CLI, CE or EE. Check each outbound call. Cloud is not possible. | 39 |
| The newest CLI version on the day of its GitHub release | OSS CLI | 31, 41 |
| A slower, curated version line with notes for each version | CE or EE | 41, 42 |

Sources: Section 9.2 of this document.

---

[Contents](README.md) | Previous: [Section 8](08-mend-renovate-cloud.md) | Next: [Section 10](10-coderpunch-environment.md)
