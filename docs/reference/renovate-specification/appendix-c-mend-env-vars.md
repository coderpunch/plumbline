# Appendix C. Mend server and worker environment variables

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Appendix B](appendix-b-modules.md)

This appendix lists the environment variables of the Mend Renovate self-hosted products, CE and EE, at version `15.12.0`.
The catalogue has 149 variables in 14 tables (C.1 to C.14). A separate table (C.15) lists 12 retired names.
The sources are the Mend documentation, the example environment files, the two Helm charts and the CE image configuration.
For the use of each variable in CE, see Section 6. For EE, see Section 7. For the Renovate CLI variables (`RENOVATE_*`), see Section 3 and Appendix A.

**Legend for the columns:**

| Column | Values |
| --- | --- |
| Component | `server`: the CE container or the EE server. `worker`: the worker function, that is the CE container or the EE worker. `server+worker`: both. `web UI`: the EE web UI container. `image`: the image sets the value. |
| Edition | `CE+EE`, `EE`, `CE`. A note "(CE chart)" tells that the guide lists the variable for the EE worker, but the CE chart also sets it. "(charts)" tells that only the charts name the variable. "(chart)" tells that only the EE chart names it. "(image)" and "(full image)" tell that only the CE image sets it. "(from v7.0.0)" copies the mark of the guide. |
| Default | The documented default. "—" means that no default applies. "Not documented" means that the sources do not give it. |
| Required | `yes`, `no`, or a condition. |
| Source | A short reference. The table at the end of this appendix gives the full file names. |

## C.1 Licensing and Merge Confidence

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_ACCEPT_TOS` | server+worker, web UI | CE+EE | — | yes | Set `y` to accept the Mend Terms of Service. The example file comment writes `Y`. | CO:L43, CO:L524, WUI:L47, ENV/mend-renovate.env:L9 |
| `MEND_RNV_LICENSE_KEY` | server+worker, web UI | CE+EE | — | yes | The license key. An unregistered CE key allows "up to 10 repositories". A free registered CE key allows "an unrestricted number of repositories". The web UI needs an Enterprise key. | CO:L45-L55, CO:L525, WUI:L41 |
| `MEND_RNV_MC_TOKEN` | server | EE | `off` (CO). The example file says `auto` (default). | for Merge Confidence workflows | Token for Merge Confidence workflows: `auto` or an API token. | CO:L57, ENV/renovate-server-config.env:L46 |
| `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` | server | EE | `https://developer.mend.io/` | no | Merge Confidence API endpoint. The server passes it to the workers. It overrides `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`. | CO:L443-L447 |

Sources: renovate-ce-ee/docs/configuration-options.md:L41-L57, renovate-ce-ee/docs/configuration-options.md:L443-L447, renovate-ce-ee/docs/configuration-options.md:L520-L525, renovate-ce-ee/docs/web-ui.md:L39-L49, renovate-ce-ee/examples/env/renovate-server-config.env:L45-L46, renovate-ce-ee/examples/env/mend-renovate.env:L9.

## C.2 Mend Remediate (beta)

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_ACTIVATION_KEY` | server | EE | — | for Remediate | The Mend Remediate activation key. | CO:L66, RM:L55 |
| `MEND_RNV_REMEDIATE_SERVER_SECRET` | server | EE | — | no | The server secret that Remediate uses. | CO:L68, RM:L56 |
| `MEND_RNV_REMEDIATE_CONTROLLER_URL` | server | EE | — | for Remediate | URL of the Mend App-controller. | CO:L70, RM:L24 |
| `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT` | server | EE | `false` (chart comment) | no | If `true`, Remediate skips datasource redirects. Only the EE chart names it. | EEV:L161-L163, EES:L108 |

Sources: renovate-ce-ee/docs/configuration-options.md:L59-L70, renovate-ce-ee/docs/remediate.md:L20-L57, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L159-L163, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L88-L110.

## C.3 Platform connection

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_PLATFORM` | server, web UI | CE+EE | — | yes | `github`, `gitlab` or `bitbucket-server`. The web UI accepts `github` or `noauth`. | CO:L77, WUI:L29 |
| `MEND_RNV_ENDPOINT` | server, web UI | CE+EE | GitHub.com API | for all platforms except GitHub.com | Platform API endpoint. It must end with `/`. In the web UI: the platform web URL for links. | CO:L79, WUI:L80 |
| `MEND_RNV_GITHUB_APP_ID` | server | CE+EE | — | GitHub | The GitHub App ID. | CO:L83 |
| `MEND_RNV_GITHUB_APP_KEY` | server | CE+EE | — | GitHub, or set `MEND_RNV_GITHUB_PEM_FILE_PATH` | The private key of the GitHub App on one line with `\n`, or `base64://<data>`. | CO:L85-L109 |
| `MEND_RNV_GITHUB_PEM_FILE_PATH` | server | CE+EE | `/usr/src/app/renovate.private-key.pem` | no | Path of the App key file. | CO:L111 |
| `MEND_RNV_GITHUB_BOT_USER_ID` | server | CE+EE | The server gets it at start | no | Bot user ID for `gitAuthor`. Set it to stop the call to `api.github.com/users/{appName}[bot]` at start. | CO:L113-L114 |
| `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS` | server | CE+EE | Not documented | no | GitHub Enterprise Server. Changes the host of `rel="next"` links to the `MEND_RNV_ENDPOINT` host. Also sets `RENOVATE_X_REBASE_PAGINATION_LINKS=true` for the CLI. | GH:L104-L110 |
| `MEND_RNV_GITLAB_PAT` | server | CE+EE | — | GitLab | PAT of the GitLab bot account. Scopes `api`, `read_user`, `write_repository`. `base64://` is possible. | CO:L118-L129, GL:L40-L45 |
| `MEND_RNV_BITBUCKET_USER` | server | CE+EE | — | Bitbucket DC | Bot user with only "Bitbucket User" access. | CO:L133 |
| `MEND_RNV_BITBUCKET_PAT` | server | CE+EE | — | Bitbucket DC | HTTP access token of the bot user. `base64://` is possible. | CO:L135-L146 |
| `GITHUB_COM_TOKEN` | server; EE chart also sets it on the worker | CE+EE | — | no | Read-only github.com PAT for changelogs and release notes. Not necessary if the platform is GitHub.com. | CO:L150-L152, EEW:L160 |

Sources: renovate-ce-ee/docs/configuration-options.md:L72-L152, renovate-ce-ee/docs/setup-for-github.md:L92-L118, renovate-ce-ee/docs/setup-for-gitlab.md:L36-L45, renovate-ce-ee/docs/web-ui.md:L25-L31, renovate-ce-ee/docs/web-ui.md:L77-L80, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L160-L167.

## C.4 Webhooks

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_WEBHOOK_SECRET` | server | CE+EE | `renovate` | no | Shared secret of the platform webhooks. | CO:L156, GH:L116 |
| `MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | server | CE+EE | `false` | no | If `true`, the server does not verify webhook signatures. Attackers can then send false events. | CO:L154 |
| `MEND_RNV_WEBHOOK_URL` | server | CE+EE | — | no | GitLab and Bitbucket DC. If set, the server adds webhooks with this URL (`<server>/webhook`). | CO:L158-L161 |
| `MEND_RNV_ADMIN_TOKEN` | server | CE+EE | The bot PAT (GitLab) | Bitbucket DC: with `MEND_RNV_WEBHOOK_URL` | Token to search, add and remove webhooks. It needs `Maintainer` access on GitLab. | CO:L189-L191, BB:L344 |
| `MEND_RNV_WEBHOOK_BASE_BRANCHES` | server | CE+EE | `['master', 'main', 'develop']` | no | Adds base branches for webhook events. | CO:L163 |
| `MEND_RNV_WEBHOOK_BRANCH_PREFIXES` | server | CE+EE | `['renovate/']` | no | Adds Renovate branch prefixes for webhook events. | CO:L165 |
| `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` | server | CE+EE | `minimal` | no | `minimal` or `full`. Controls webhook jobs for repositories with the last result `disabled`. | CO:L167-L178 |

Sources: renovate-ce-ee/docs/configuration-options.md:L154-L191, renovate-ce-ee/docs/setup-for-github.md:L116, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L340-L344.

## C.5 API, RBAC and request logs

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_API_ENABLED` | server | CE+EE | `false` | for any API | Enables the API. API:L21-L31 says that each group also needs its own variable. CO:L193 says that this variable enables the System, Jobs and Reporting APIs. Old name: `MEND_RNV_ADMIN_API_ENABLED`. | CO:L193, API:L21-L31 |
| `MEND_RNV_API_SERVER_SECRET` | server | CE+EE | — | if APIs are enabled; always on the EE server | Static API secret. Workers and the web UI use the same value. Old name: `MEND_RNV_SERVER_API_SECRET`. | CO:L195 |
| `MEND_RNV_SERVER_API_SECRET` | server+worker | CE+EE | — | EE worker: yes | Old name of `MEND_RNV_API_SERVER_SECRET`. The worker guide and both charts still use this name. | CO:L523, CEC:L262, EEW:L108 |
| `MEND_RNV_ADMIN_API_ENABLED` | server | CE+EE | `false` | no | Old name. It also enables the System, Jobs and Reporting groups. | CO:L193-L211, GH:L112 |
| `MEND_RNV_API_ENABLE_SYSTEM` | server | CE+EE | `false` | for System APIs | Enables the System APIs. | CO:L199, API:L26 |
| `MEND_RNV_API_ENABLE_JOBS` | server | CE+EE | `false` | for Jobs APIs | Enables the Jobs APIs. | CO:L209, API:L27 |
| `MEND_RNV_API_ENABLE_REPORTING` | server | CE+EE | `false` | for Reporting APIs | Enables the Reporting APIs. | CO:L211, API:L28 |
| `MEND_RNV_REPORTING_ENABLED` | server | EE (from v7.0.0) | `false` | no | Older switch for the Reporting APIs. The CE Compose example also sets it. The CE OpenAPI file has Reporting operations, so the edition is a conflict (Section 6.9). | CO:L229, Compose:L34 |
| `MEND_RNV_API_BETA_PACKAGES_ENABLED` | server | EE | `false` | for Package APIs | Enables the beta Package APIs. Needs `MEND_RNV_API_ENABLED` and `MEND_RNV_API_ENABLE_REPORTING`. | CO:L213, PKG:L42 |
| `MEND_RNV_API_SYSTEM_ALLOWED_USERS` | server | CE+EE | empty | no | Comma-separated platform user names with System API access. Case-sensitive. GitHub and Bitbucket DC only. | CO:L201-L207 |
| `MEND_RNV_API_RBAC_BYPASS_USERS` | server | CE+EE | empty | no | User names that skip RBAC scope checks. Needs RBAC. They get `repo:write` and `org:write` everywhere. | CO:L215-L223 |
| `MEND_RNV_SERVER_RBAC_ENABLED` | server | CE+EE | Not documented | no | If `true`, the API accepts platform tokens (GitHub, Bitbucket DC). | RB:L11-L18 |
| `MEND_RNV_CACHE_TTL_OVERRIDES_MAP` | server | CE+EE | `rbac` 5m, `rbac-identity` 8h | no | Changes cache lifetimes, for example `rbac=15m`. | RB:L20-L30, OA:L867 |
| `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` | server+worker | CE+EE | `false` | no | Enables `/metrics`. EE workers expose only Node.js runtime metrics. Old name: `MEND_RNV_PROMETHEUS_METRICS_ENABLED`. | CO:L197, CO:L540 |
| `MEND_RNV_PROMETHEUS_METRICS_ENABLED` | server | CE+EE | `false` | no | Old name of `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS`. The CE chart sets this name. | CO:L197, CEC:L258 |
| `MEND_RNV_REQUEST_LOGGER_ENABLED` | server | CE+EE | `false` | no | Writes each inbound API request to the DEBUG log. | CO:L225 |
| `MEND_RNV_SERVER_PORT` | server | CE+EE | `8080` | no | HTTP port for webhooks and API requests. Old On-Premises name: `PORT` (C.15). The CE image declares only `ExposedPorts` `3000/tcp` (Section 6.3). | CO:L231, MIG:L21, GH:L38-L39 |
| `MEND_RNV_CRON_LIBYEARS_MV_REFRESH` | server | CE+EE | `20 * * * *` | no | Schedule of the update of organization LibYears data. | API:L44, OA:L33 |

Sources: renovate-ce-ee/docs/configuration-options.md:L193-L231, renovate-ce-ee/docs/configuration-options.md:L523, renovate-ce-ee/docs/configuration-options.md:L540, renovate-ce-ee/docs/api.md:L17-L44, renovate-ce-ee/docs/rbac.md:L9-L30, renovate-ce-ee/docs/openapi-community.yaml:L9-L41, renovate-ce-ee/docs/openapi-community.yaml:L854-L897, renovate-ce-ee/docs/package-api.md:L40-L46, renovate-ce-ee/docs/setup-for-github.md:L38-L39, renovate-ce-ee/docs/setup-for-github.md:L112-L114, renovate-ce-ee/docs/migrating-to-renovate-ce.md:L21, image configuration of `ghcr.io/mend/renovate-ce:15.12.0` (`ExposedPorts`, accessed 2026-11-28), renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L257-L284, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L108, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L34.

## C.6 TLS and Node.js

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_SERVER_HTTPS_PORT` | server | CE+EE | `8443` | for HTTPS | HTTPS listener port. | CO:L237, TLS:L23 |
| `MEND_RNV_HTTP_SERVER_DISABLED` | server | CE+EE | Not documented | no | If `true`, the server rejects non-secure requests. | CO:L239, TLS:L24 |
| `MEND_RNV_SERVER_HTTPS_CONFIG` | server | CE+EE | — | for HTTPS: this or the path variable | JSON `ServerHttpsConfig` (`SNIConfig`, `baseConfig`). It has precedence over the path variable. | CO:L241, TLS:L71-L78 |
| `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` | server | CE+EE | — | for HTTPS: this or the JSON variable | Path to a JSON file with `ServerHttpsConfig`. | CO:L243, TLS:L73 |
| `MEND_RNV_CLIENT_HTTPS_CONFIG` | server+worker | CE+EE | — | no | JSON `ClientHttpsOptions` for outbound HTTPS. It has precedence over the path variable. | CO:L245, CO:L537 |
| `MEND_RNV_CLIENT_HTTPS_CONFIG_PATH` | server+worker | CE+EE | — | no | Path to a JSON file with `ClientHttpsOptions`. | CO:L247, CO:L538 |
| `MEND_RNV_SERVER_HOSTNAME` | worker | EE | — | yes (EE worker) | URL of the EE server, for example `http://renovate-ee-server:8080`. Use `https` and the HTTPS port for TLS. | CO:L522, TLS:L52 |
| `MEND_RNV_NODE_OPTIONS` | worker | CE+EE | — | no | `NODE_OPTIONS` for the CE wrapper or the EE worker wrapper only. | CO:L539, TLS:L296 |
| `NODE_OPTIONS` | server+worker | CE+EE | — | no | `NODE_OPTIONS` for the wrapper and the Renovate CLI. | TLS:L293 |
| `RENOVATE_NODE_OPTIONS` | worker | CE+EE | — | no | `NODE_OPTIONS` for the Renovate CLI only. | TLS:L298, ENV/renovate-core.env:L6 |
| `RENOVATE_NODE_ARGS` | worker | CE+EE (charts) | — | no | Node.js arguments that the charts set from `mendRnvWorkerNodeArgs`, for example `--security-revert=CVE-2023-46809`. | CEV:L182-L183, CEC:L330, EEW:L147 |
| `MEND_RNV_DISABLE_GLOBAL_AGENT` | server+worker | CE+EE | `false` | no | Disables `GlobalProxyAgent`. | CO:L449, CO:L535 |
| `MEND_RNV_ENABLE_HTTP2` | server+worker | CE+EE | `false` | no | Enables HTTP/2 support in `got`. | CO:L451, CO:L536 |
| `NODE_TLS_REJECT_UNAUTHORIZED` | server+worker | CE+EE (charts) | — | no | The charts set `0` if `noNodeTlsVerify` is `true`. Do not use it in production. | CEV:L239-L240, CEC:L233-L236, EEW:L200 |
| `GIT_SSL_NO_VERIFY` | worker | CE+EE (charts) | — | no | The charts set `true` if `noGitTlsVerify` is `true`. Do not use it in production. | CEV:L242-L243, CEC:L237-L240, EEW:L204 |

Sources: renovate-ce-ee/docs/configuration-options.md:L233-L247, renovate-ce-ee/docs/configuration-options.md:L449-L451, renovate-ce-ee/docs/configuration-options.md:L520-L540, renovate-ce-ee/docs/tls.md:L16-L100, renovate-ce-ee/docs/tls.md:L288-L298, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L182-L243, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L233-L240, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L329-L340, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L147-L207.

## C.7 Database

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_SQLITE_FILE_PATH` | server | CE+EE | `/tmp/database.sqlite`. Chart defaults: `/tmp/renovate/renovate-ce.sqlite` (CE), `/tmp/renovate/renovate-ee.sqlite` (EE). | no | Path of the SQLite file. Put it on a volume to keep the state. | CO:L251, CEV:L60, EEV:L135 |
| `MEND_RNV_DATA_HANDLER_TYPE` | server | CE+EE | SQLite if not set (chart comment) | for PostgreSQL | Set `postgresql` to use PostgreSQL. | CO:L507, CEV:L256 |
| `MEND_RNV_POSTGRES_SSL_PEM_PATH` | server | CE+EE | — | with IAM authentication | Path of the `.pem` file for the TLS connection to PostgreSQL. | CO:L508, IAM:L11 |
| `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED` | server | CE+EE | `false` | no | If `true`, the server uses an Amazon RDS IAM token instead of `PGPASSWORD`. | CO:L509, IAM:L10 |
| `PGDATABASE` | server | CE+EE | — | for PostgreSQL | Database name. | CO:L510 |
| `PGUSER` | server | CE+EE | — | for PostgreSQL | Database user. It must have the Create Schema permission. | CO:L511 |
| `PGPASSWORD` | server | CE+EE | — | for PostgreSQL without IAM | Database password. Do not set it with IAM authentication. | CO:L512 |
| `PGHOST` | server | CE+EE | — | for PostgreSQL | Database host. With IAM, the real RDS endpoint. | CO:L513, IAM:L20 |
| `PGPORT` | server | CE+EE | `5432` (IAM guide) | for PostgreSQL | Database port. | CO:L514, IAM:L15 |
| `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` | server | CE+EE | `120` | no | Retention in days of `job_queue_history` and `task_queue_history`. A positive integer. | CO:L392-L393 |
| `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` | server | CE+EE | `0 0 * * *` | no | Schedule of the history cleanup. | CO:L395 |

Sources: renovate-ce-ee/docs/configuration-options.md:L249-L258, renovate-ce-ee/docs/configuration-options.md:L392-L395, renovate-ce-ee/docs/configuration-options.md:L501-L514, renovate-ce-ee/docs/configure-postgres-db-aws-iam-auth.md:L5-L20, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L58-L60, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L255-L268, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L134-L135.

## C.8 Repository sync and job scheduling

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_SYNC_ON_STARTUP` | server | CE+EE | `true` | no | Runs App Sync at start. Set `false` with many EE servers. | CO:L286-L288 |
| `MEND_RNV_SYNC_MODE` | server | CE+EE | `bulk` | no | GitHub only. `bulk` or `batch`. | CO:L181-L185 |
| `MEND_RNV_CRON_APP_SYNC` | server | CE+EE | `0 0,4,8,12,16,20 * * *` | no | Schedule of App Sync. | CO:L296 |
| `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` | server | CE+EE | `discovered` | no | `enabled`, `discovered` or `disabled`. Set `disabled` with many EE servers. | CO:L298-L303 |
| `MEND_RNV_AUTODISCOVER_FILTER` | server | CE+EE | — | no | Comma-separated globs or RE2 expressions. Same format as the CLI `autodiscoverFilter`. | CO:L305-L311 |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | server | CE+EE | CE: `0 * * * *`. EE: `30 0 1 * *`. | no | Jobs for all enabled repositories. Values `off`, `always` or a cron expression. For CE, the sources do not agree on `disabled` repositories: CO:L176 and CO:L325-L326 include them, CO:L349-L351 excludes them (Section 6.7). | CO:L176, CO:L325-L326, CO:L349-L354, ENV/renovate-server-config.env:L27 |
| `MEND_RNV_CRON_JOB_SCHEDULER_HOT` | server | EE | `0 * * * *` | no | Jobs for repositories in state `new` or `activated`. | CO:L336-L341 |
| `MEND_RNV_CRON_JOB_SCHEDULER_COLD` | server | EE | `10 0 * * *` | no | Jobs for `onboarded`, `onboarding` and `failed` repositories. | CO:L343-L344 |
| `MEND_RNV_CRON_JOB_SCHEDULER_CAPPED` | server | EE | `20 0 * * 0` | no | Jobs for `resource-limit` and `timeout` repositories. | CO:L346-L347 |
| `MEND_RNV_CRON_JOB_SCHEDULER` | server | CE+EE | — | no | Deprecated from v7.3.0. CE: use `_ALL`. EE: use `_HOT`. | CO:L330-L334 |
| `MEND_RNV_FORK_PROCESSING` | server | CE+EE | not set (CLI default `auto`) | no | `disabled`, `enabled` or `managed`. Sets `forkProcessing` for all jobs. | CO:L432-L441 |
| `MEND_RENOVATE_FORKS_PROCESSING` | server | CE+EE (charts) | — | no | The name that both charts set from `mendRnvForksProcessing`. CO:L432 names `MEND_RNV_FORK_PROCESSING`. The sources do not tell which name the service reads (Section 6.13). | CEC:L306, EES:L293 |

Sources: renovate-ce-ee/docs/configuration-options.md:L173-L185, renovate-ce-ee/docs/configuration-options.md:L275-L354, renovate-ce-ee/docs/configuration-options.md:L432-L441, renovate-ce-ee/examples/env/renovate-server-config.env:L19-L27, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L305-L308, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L293.

## C.9 Logs and job log storage

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `LOG_LEVEL` | server+worker, web UI | CE+EE | `info`. Web UI: `INFO`. | no | Log level. The CE chart lists `fatal`, `error`, `warn`, `info`, `debug`, `trace`. | CEV:L249-L250, WUI:L138 |
| `LOG_FORMAT` | server+worker | CE+EE | `pretty`. The CE chart sets `json`. | no | Set `json` for log tools. | Compose:L30, CEV:L252-L253 |
| `MEND_RNV_DEBUG_MODE` | server+worker | CE+EE | `false` | no | Writes the full configuration to the DEBUG log, with secrets in plain text. | CO:L227, CO:L529 |
| `MEND_RNV_LOG_HISTORY_DIR` | server+worker | CE+EE | `/tmp/renovate` | no | Directory of the job log files, `<org>/<repo>/<timestamp>_<logContext>.log`. | CO:L358-L378 |
| `MEND_RNV_LOG_HISTORY_S3` | server+worker | CE+EE | — | no | `s3://bucket/dir1/dir2` for job logs. Set it with the S3 connection on the server and the worker. | CO:L380-L381, ENV/renovate-worker-config.env:L10-L12 |
| `MEND_RNV_S3_FORCE_PATH_STYLE` | server+worker | CE+EE | `false` | no | Path-style S3 requests, for example for MinIO. | CO:L383 |
| `MEND_RNV_LOG_HISTORY_TTL_DAYS` | server | CE+EE | `30` | no | Age limit of the job log files. | CO:L385 |
| `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` | server | CE+EE | `0 0 * * *` | no | Schedule of the log cleanup. `off` disables it since `15.7.0`. | CO:L387, REL 15.7.0 |
| `AWS_REGION` | server+worker | CE+EE | — | for S3 or RDS IAM | AWS region. MinIO also needs a value. | ENV/minio.env:L5, IAM:L16 |
| `AWS_ENDPOINT_URL_S3` | server+worker | CE+EE | — | for MinIO | S3 endpoint URL. | ENV/minio.env:L6 |
| `AWS_ACCESS_KEY_ID` | server+worker | CE+EE | — | for S3 | S3 access key. | ENV/minio.env:L8 |
| `AWS_SECRET_ACCESS_KEY` | server+worker | CE+EE | — | for S3 | S3 secret key. | ENV/minio.env:L9 |

Sources: renovate-ce-ee/docs/configuration-options.md:L225-L227, renovate-ce-ee/docs/configuration-options.md:L356-L390, renovate-ce-ee/docs/configuration-options.md:L529, renovate-ce-ee/examples/env/minio.env:L1-L13, renovate-ce-ee/examples/env/renovate-worker-config.env:L10-L13, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L29-L30, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L249-L253, renovate-ce-ee/docs/web-ui.md:L138, `gh release view 15.7.0 -R mend/renovate-ce-ee`.

## C.10 Worker behavior, cleanup and GitHub rate limits

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_WORKER_EXECUTION_TIMEOUT` | worker | EE (CE chart) | `60` (minutes) | no | Maximum run time of one Renovate CLI scan. | CO:L530, CEC:L310 |
| `MEND_RNV_WORKER_CLEANUP` | worker | CE+EE | `off` | no | `off`, `always` or a cron expression. An invalid cron value stops the service. | CO:L399-L405 |
| `MEND_RNV_WORKER_CLEANUP_DIRS` | worker | CE+EE | Guide: `/opt/containerbase`, `/tmp/renovate/cache`, `/tmp/renovate/repos`, `/home/ubuntu`. CE image: the same without `/opt/containerbase`. | no | Directories to clean. A value replaces the full default list. | CO:L407-L417, IMG |
| `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` | worker | EE (CE chart) | `70` | no | Disk use percentage for a warning after each job. The CE chart says that `0` disables it. | CO:L532, CEV:L175-L177 |
| `MEND_RNV_DISK_USAGE_FILTER` | worker | EE (CE chart) | `/dev/**` | no | Globs or regular expressions for the devices to check. | CO:L533 |
| `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED` | worker | EE | `false` | no | If `true`, the worker does not index packages for the Package APIs. | CO:L531, PKG:L46 |
| `MEND_RNV_SINGLE_JOB_WORKER` | worker | EE | `false` | no | If `true`, the worker tries one job and then stops. For KEDA jobs. | CO:L534 |
| `MEND_RNV_EXIT_INACTIVE_COUNT` | worker | EE (chart) | `0` (off) (chart comment) | no | Only the EE chart names it. The documentation does not describe its function. | EEV:L492-L493, EEW:L143 |
| `MEND_RNV_WORKER_QUEUES` | worker | EE | `main` | no | Comma-separated queues that the worker consumes. `all` means every queue. | WQ:L94-L120 |
| `MEND_RNV_VERSION_CHECK_INTERVAL` | server | EE | `60` (minutes) | no | Interval for the log escalation if server and worker versions differ. | CO:L419-L430 |
| `MEND_RNV_USER_AGENT` | server | CE+EE (charts) | `mend-renovate` (chart comment) | no | User agent of the service. The CE comment says "registries". The EE comment says "platform api". | CEV:L62-L63, EEV:L137-L138 |
| `RENOVATE_USER_AGENT` | worker | CE+EE (charts) | `https://github.com/renovatebot/renovate` (chart comment) | no | User agent of the Renovate CLI for registries. | CEV:L245-L247, EEW:L208 |
| `PIP_INDEX_URL` | worker | CE+EE (charts) | — | no | pip index URL. The charts read it from the Secret. | CEV:L104-L105, EEW:L168 |
| `MEND_RNV_GITHUB_RATE_LIMIT_MONITORING_ENABLED` | server | CE+EE | `false` | no | Collects and logs GitHub installation rate limits. Enables the rate-limit APIs. | CO:L456-L472 |
| `MEND_RNV_GITHUB_RATE_LIMIT_LOW_PERCENT` | server | CE+EE | `10` | no | Warning limit in percent, `0` to `100`, with or without `%`. | CO:L474 |
| `MEND_RNV_GITHUB_RATE_LIMIT_STALE_AFTER` | server | CE+EE | `10m` | no | Age after which the server gets a new snapshot. | CO:L476 |

Sources: renovate-ce-ee/docs/configuration-options.md:L397-L476, renovate-ce-ee/docs/configuration-options.md:L527-L534, renovate-ce-ee/docs/worker-queues.md:L92-L120, renovate-ce-ee/docs/package-api.md:L46, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L62-L63, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L104-L105, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L165-L183, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L245-L247, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L137-L138, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L492-L500, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L127-L210, image configuration of `ghcr.io/mend/renovate-ce:15.12.0`.

## C.11 Renovate CLI variables that the Mend products reference

These variables belong to the Renovate CLI. The Mend documentation names them for the Mend products.

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `RENOVATE_REPOSITORY_CACHE` | worker | CE+EE | Not documented in Mend sources | for the pull request Reporting API | Set `enabled` for the `Repo pull requests` API data. | API:L41 |
| `RENOVATE_REPOSITORY_CACHE_TYPE` | worker | CE+EE | `local` | no | Repository cache type, for example S3. | API:L42 |
| `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` | worker | CE+EE | Not documented in Mend sources. CLI option default `false`. | with an S3 repository cache and Reporting | Keeps a local copy of the repository cache. The value conflicts: API:L43 writes `enabled`, OA:L31 writes `true`. The CLI option is a boolean. Before `14.0.0`: `RENOVATE_X_REPO_CACHE_FORCE_LOCAL=true`. | API:L43, OA:L31, renovate/lib/config/options/index.ts:L634-L641 |
| `RENOVATE_X_REBASE_PAGINATION_LINKS` | worker | CE+EE | — | no | The server sets it if `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS=true`. | GH:L104 |
| `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL` | worker | EE | — | no | Deprecated. `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` overrides it. | CO:L447 |
| `RENOVATE_PRIVATE_KEY` | worker | EE | — | no | Replaces the Remediate variable `WS_HOST_RULES_PRIVATE_KEY`. | RM:L28 |
| `HTTP_PROXY` | server+worker | EE | — | no | Proxy for Remediate after the migration from `prop.json`. | RM:L23 |
| `HTTPS_PROXY` | server+worker | EE | — | no | Proxy for Remediate after the migration from `prop.json`. | RM:L23 |
| `NO_PROXY` | server+worker | EE | — | no | Proxy exceptions for Remediate. | RM:L23 |

Sources: renovate-ce-ee/docs/api.md:L33-L44, renovate-ce-ee/docs/openapi-community.yaml:L27-L33, renovate/lib/config/options/index.ts:L634-L641, renovate-ce-ee/docs/setup-for-github.md:L104-L106, renovate-ce-ee/docs/configuration-options.md:L447, renovate-ce-ee/docs/remediate.md:L20-L28.

## C.12 Kafka event notifications (EE worker)

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_KAFKA_TOPIC_NAME` | worker | EE | `mend-renovate-ee` | no | Kafka topic. The topic must exist. If not, the worker stops at start. | EV:L28-L31 |
| `MEND_RNV_KAFKA_TOPIC_CONFIG` | worker | EE | — | no | JSON producer topic configuration of `node-rdkafka`. `file://` and `base64://` are possible. | EV:L33-L34 |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG` | worker | EE | — | this or the path variable, to enable events | JSON `librdkafka` global configuration. It has precedence over the path variable. | EV:L22-L23, EV:L36-L37 |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH` | worker | EE | — | this or the JSON variable, to enable events | Path to the JSON global configuration. | EV:L51-L52 |
| `MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES` | worker | EE | not set: `null` key | no | Comma-separated message keys. The first key that exists gives the Kafka key. | EV:L54-L58 |

Sources: renovate-ce-ee/docs/events.md:L1-L82, renovate-ce-ee/examples/env/event-notifications.env:L1-L8.

## C.13 Web UI (EE)

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `MEND_RNV_BACKEND_ADDR` | web UI | EE | — | yes | URL of the server deployment. The web UI backend connects to it. | WUI:L50-L53 |
| `MEND_RNV_BACKEND_SECRET` | web UI | EE | — | yes | The value of `MEND_RNV_API_SERVER_SECRET` of the server. | WUI:L54-L55 |
| `MEND_RNV_GITHUB_CLIENT_ID` | web UI | EE | — | with `MEND_RNV_PLATFORM=github` | GitHub App Client ID (not the App ID). | WUI:L66-L68, GH:L52-L53 |
| `MEND_RNV_GITHUB_CLIENT_SECRET` | web UI | EE | — | with `MEND_RNV_PLATFORM=github` | GitHub App client secret. | WUI:L69-L71, GH:L54 |
| `MEND_RNV_GITHUB_REDIRECT_URI` | web UI | EE | — | if the App has many callback URLs | OAuth callback URL, path `/oauth/github/callback`. | WUI:L72-L76, GH:L55-L57 |
| `MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS` | web UI | EE | Not documented | no | `true` or `false`. Alternative avatars if GitHub does not allow anonymous access. | WUI:L81-L84 |
| `MEND_RNV_HTTPS_ENABLED` | web UI | EE | `false` | no | Enables HTTPS. | WUI:L124 |
| `MEND_RNV_CERT_FILE` | web UI | EE | — | if HTTPS is enabled | TLS certificate file path. | WUI:L125 |
| `MEND_RNV_KEY_FILE` | web UI | EE | — | if HTTPS is enabled | TLS private key file path. | WUI:L126 |
| `MEND_RNV_LISTEN_ADDR` | web UI | EE | `:8080` | no | Listen address and port. | WUI:L130 |
| `MEND_RNV_CLIENT_CA_CERT` | web UI | EE | — | no | PEM CA bundle for the connection to the backend. | WUI:L131 |
| `MEND_RNV_SESSION_AGE_OVERRIDE` | web UI | EE | `0` (disabled) | no | Session lifetime, for example `15m` or `2h`. | WUI:L132 |
| `MEND_RNV_PAGE_SIZE` | web UI | EE | `20` | no | Items on each list page. | WUI:L133 |
| `MEND_RNV_UI_ENABLE_RUN_JOB` | web UI | EE | `true` | no | Shows or hides the Run Job action. | WUI:L114, WUI:L134 |
| `MEND_RNV_CSP_FORM_ACTION` | web UI | EE | empty (`'self'`) | no | CSP `form-action` value. | WUI:L135 |
| `MEND_RNV_CSP_CONNECT_SRC` | web UI | EE | empty (`'self'`) | no | CSP `connect-src` value. | WUI:L136 |
| `MEND_RNV_CSP_IMG_SRC` | web UI | EE | empty (`'self' data: https:`) | no | CSP `img-src` value. | WUI:L137 |

Sources: renovate-ce-ee/docs/web-ui.md:L36-L138, renovate-ce-ee/docs/setup-for-github.md:L48-L57, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/web-deployment.yaml:L83-L187.

## C.14 Variables that the CE image sets

The CE image `15.12.0` sets these values. Do not change them unless Mend tells you to.

| Name | Component | Edition | Default | Required | Purpose | Source |
| --- | --- | --- | --- | --- | --- | --- |
| `RELEASE_VERSION` | image | CE (image) | `15.12.0` | — | Version of the Mend product. | IMG |
| `MEND_RNV_RENOVATE_VERSION` | image | CE (image) | `44.249.1` | — | Version of the bundled Renovate CLI. | IMG |
| `MEND_RNV_SQLITE_EXTENSIONS_PATHS` | image | CE (image) | `/usr/src/mend/resources/sqlite/uuid.so` | — | SQLite extension for UUID values. | IMG |
| `MEND_RNV_SQLITE_MIGRATIONS_DIR` | image | CE (image) | `/usr/src/mend/core/lib/model/sqlite/drizzle-sqlite/migrations` | — | SQLite schema migrations. | IMG |
| `MEND_RNV_POSTGRES_MIGRATIONS_DIR` | image | CE (image) | `/usr/src/mend/core/lib/model/postgres/drizzle-postgres/migrations` | — | PostgreSQL schema migrations. | IMG |
| `RENOVATE_X_EXEC_GPID_HANDLE` | image | CE (image) | `true` | — | The CLI stops the full process group of a child process that it stops. | IMG, renovate/docs/usage/self-hosted-experimental.md:L56-L58 |
| `RENOVATE_BINARY_SOURCE` | image | CE (full image) | `global` | — | The CLI uses the preinstalled tools. | IMG |
| `DOCKERFILE_NODE_DEFAULT_PATH` | image | CE (image) | `/usr/bin/node_default` | — | Path of the Node.js binary for the Mend process. (Inference from the name and from the image `Cmd`, which gives `node_default` to `node_opts_exec.sh`.) | IMG |

The image also sets `MEND_RNV_WORKER_CLEANUP_DIRS` (see C.10) and the general variables `PATH`, `BASH_ENV`, `ENV`, `LANG` and `LC_ALL`. It sets no `TZ` variable.

The table rows count only the CE image. The EE images `15.12.0` (linux/amd64) set these values:

- The Server image sets `RELEASE_VERSION`, `MEND_RNV_RENOVATE_VERSION`, `MEND_RNV_SQLITE_EXTENSIONS_PATHS`, `MEND_RNV_SQLITE_MIGRATIONS_DIR` and `MEND_RNV_POSTGRES_MIGRATIONS_DIR` with the CE values. It also sets `NODE_VERSION=24.22.3` and `YARN_VERSION=1.22.22`.
- The Worker image sets `RELEASE_VERSION`, `MEND_RNV_WORKER_CLEANUP_DIRS`, `DOCKERFILE_NODE_DEFAULT_PATH` and `RENOVATE_X_EXEC_GPID_HANDLE` with the CE values. It does not set `MEND_RNV_RENOVATE_VERSION`. The Full Worker image also sets `RENOVATE_BINARY_SOURCE=global`.
- The Web UI image sets only `PATH` and `SSL_CERT_FILE`.
- No EE image sets `TZ`. Section 7.1 gives the other image facts.

Sources: GHCR registry API, configuration blobs of `ghcr.io/mend/renovate-ce:15.12.0` and `15.12.0-full` for linux/amd64 (accessed 2026-11-28), configuration blobs of `ghcr.io/mend/renovate-ee-server:15.12.0`, `renovate-ee-worker:15.12.0`, `renovate-ee-worker:15.12.0-full` and `renovate-web-server:15.12.0` for linux/amd64 (read 2026-11-28, spec/data/07-ee/images/server-config.json, worker-config.json, worker-full-config.json, web-config.json), renovate/docs/usage/self-hosted-experimental.md:L56-L58.

## C.15 Retired names

The services do not use these names. The CE and EE names replace them:

| Retired name | Product | Replacement | Source |
| --- | --- | --- | --- |
| `ACCEPT_WHITESOURCE_TOS` | On-Premises | `MEND_RNV_ACCEPT_TOS` | MIG:L19 |
| `LICENSE_KEY` | On-Premises | `MEND_RNV_LICENSE_KEY` | MIG:L20 |
| `PORT` | On-Premises | `MEND_RNV_SERVER_PORT` | MIG:L21 |
| `RENOVATE_PLATFORM` | On-Premises | `MEND_RNV_PLATFORM` | MIG:L22 |
| `RENOVATE_ENDPOINT` | On-Premises | `MEND_RNV_ENDPOINT` | MIG:L23 |
| `SCHEDULER_CRON` | On-Premises | `MEND_RNV_CRON_JOB_SCHEDULER` | MIG:L24 |
| `WEBHOOK_SECRET` | On-Premises | `MEND_RNV_WEBHOOK_SECRET` | MIG:L25 |
| `GITHUB_APP_ID` | On-Premises | `MEND_RNV_GITHUB_APP_ID` | MIG:L35 |
| `GITHUB_APP_KEY` | On-Premises | `MEND_RNV_GITHUB_APP_KEY` | MIG:L36 |
| `RENOVATE_TOKEN` | On-Premises (GitLab) | `MEND_RNV_GITLAB_PAT` | MIG:L42 |
| `MC_API_SECRET_STATIC` | Classic Remediate | None. Mend removed it. | RM:L35 |
| `WS_HOST_RULES_PRIVATE_KEY` | Classic Remediate | `RENOVATE_PRIVATE_KEY` | RM:L28 |

`docs/setup-for-github.md` says that the listener uses `process.env.PORT` if the variable exists. This text is older than the rename to `MEND_RNV_SERVER_PORT`. (Inference.)

Sources: renovate-ce-ee/docs/migrating-to-renovate-ce.md:L13-L42, renovate-ce-ee/docs/remediate.md:L26-L35, renovate-ce-ee/docs/setup-for-github.md:L38.

## C.16 Counts and source key

**Counts.** The catalogue in C.1 to C.14 has 149 rows. Each row is one variable name. No name occurs two times:

| Table | Rows |
| --- | --- |
| C.1 Licensing and Merge Confidence | 4 |
| C.2 Mend Remediate | 4 |
| C.3 Platform connection | 11 |
| C.4 Webhooks | 7 |
| C.5 API, RBAC and request logs | 18 |
| C.6 TLS and Node.js | 15 |
| C.7 Database | 11 |
| C.8 Repository sync and job scheduling | 12 |
| C.9 Logs and job log storage | 12 |
| C.10 Worker behavior, cleanup and GitHub rate limits | 16 |
| C.11 Renovate CLI variables | 9 |
| C.12 Kafka event notifications | 5 |
| C.13 Web UI | 17 |
| C.14 Variables that the CE image sets | 8 |
| Total | 149 |

Of these rows, 116 names start with `MEND_RNV_`. One name (`MEND_RENOVATE_FORKS_PROCESSING`) starts with `MEND_RENOVATE_`. C.15 has 12 retired names more.

**Source key:**

| Key | File or source |
| --- | --- |
| CO | `renovate-ce-ee/docs/configuration-options.md` |
| GH | `renovate-ce-ee/docs/setup-for-github.md` |
| GL | `renovate-ce-ee/docs/setup-for-gitlab.md` |
| BB | `renovate-ce-ee/docs/setup-for-bitbucket-data-center.md` |
| API | `renovate-ce-ee/docs/api.md` |
| OA | `renovate-ce-ee/docs/openapi-community.yaml` |
| RB | `renovate-ce-ee/docs/rbac.md` |
| TLS | `renovate-ce-ee/docs/tls.md` |
| IAM | `renovate-ce-ee/docs/configure-postgres-db-aws-iam-auth.md` |
| EV | `renovate-ce-ee/docs/events.md` |
| WUI | `renovate-ce-ee/docs/web-ui.md` |
| WQ | `renovate-ce-ee/docs/worker-queues.md` |
| RM | `renovate-ce-ee/docs/remediate.md` |
| PKG | `renovate-ce-ee/docs/package-api.md` |
| MIG | `renovate-ce-ee/docs/migrating-to-renovate-ce.md` |
| ENV/… | `renovate-ce-ee/examples/env/…` |
| Compose | `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml` |
| CEV | `renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml` |
| CEC | `renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml` |
| EEV | `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml` |
| EES | `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml` |
| EEW | `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl` |
| IMG | Configuration blob of `ghcr.io/mend/renovate-ce:15.12.0` (linux/amd64), GHCR registry API, accessed 2026-11-28 |
| REL | `gh release view <tag> -R mend/renovate-ce-ee` |

Sources: this appendix, counted with `spec/tools/verify-06-ce/count_c.py` over the tables (2026-11-28). The same script found 113 `MEND_*` names in the text files of `renovate-ce-ee`. The catalogue covers all of them. The 4 other `MEND_RNV_*` names come from the image configuration only.

---

[Contents](README.md) | Previous: [Appendix B](appendix-b-modules.md)
