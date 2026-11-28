# 6. Mend Renovate Community Edition

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 5](05-self-hosted-operation.md) | Next: [Section 7](07-mend-renovate-ee.md)

This section specifies Mend Renovate Community Edition (CE) at version `15.12.0`.
CE is the free, self-hosted, single-container product of Mend.
The software is proprietary. Thus, this section uses only the public documentation, the examples, the Helm chart, the OpenAPI file and the image metadata.
For the Renovate CLI that CE runs, see Section 2 to Section 5.
For the Enterprise Edition (EE), see Section 7. For the full list of environment variables, see Appendix C.

## 6.1 Identity, licensing and terms

**Purpose.** CE is a stateful service around the Renovate CLI. It adds a job queue, a scheduler, a webhook listener and administration APIs.

**Identity:**

| Item | Value |
| --- | --- |
| Product name | Mend Renovate Community Edition (Renovate CE). The docs.mend.io start page also writes "Mend Renovate Community Self-Hosted". The OSS documentation writes "Mend Renovate Self-Hosted Community Edition". |
| Earlier name | Mend Renovate On-Premises. |
| Documentation repository | `github.com/mend/renovate-ce-ee`. Mend keeps CE and EE documentation in one repository. |
| Image | `ghcr.io/mend/renovate-ce` (GitHub Container Registry, namespace `mend`). |
| Version in this section | `15.12.0`, published 2026-11-18T13:38:47Z. It is the latest release on 2026-11-28. |
| Bundled Renovate CLI | `44.249.1` (image environment variable `MEND_RNV_RENOVATE_VERSION`). |
| Source code | Closed source. The image label says: "This Docker image contains proprietary software from Mend.io." |

**License model:**

| Topic | Rule |
| --- | --- |
| Terms of use | Mend's Terms of Service control the use of CE and of the images. |
| Consent | Set `MEND_RNV_ACCEPT_TOS=y`. The comment in `examples/env/mend-renovate.env:L9` writes `Y`. The documentation does not say if the value is case-sensitive. |
| License key | Set `MEND_RNV_LICENSE_KEY`. The key is necessary for CE and EE. |
| Free key for 10 repositories | The documentation publishes an unregistered key for "up to 10 repositories". |
| Free key without a repository limit | Mend gives a free key for "an unrestricted number of repositories" after you send a registration form. The Mend web page says the same: "For a free license key to install an unrestricted number of repositories, fill out this form." |
| Enterprise key | You must contact Mend. |
| License type | The Renovate OSS documentation says that CE and EE use an "end-user license agreement (EULA)", not AGPL-3.0-only. |
| Documentation and examples | MIT license. |
| Support | The Mend edition table gives "Mend.io Helpdesk Support: Not included" for CE. |

The unregistered key has two parts with a "." between them. The first part is Base64 for `{"limit":"10"}`. The second part is hexadecimal text that starts with `3044`. (Inference: the key carries the repository limit, and the second part is a DER-encoded signature.)

**Failure modes:**

- If `renovate.mendRnvAcceptTos` is empty, the CE chart output (`NOTES.txt`) shows this error: "You must accept the Mend Terms of Service in order to run Mend Renovate."
- The documentation does not describe the behavior of the service without a valid key or without consent. (Not documented.)

Sources: renovate-ce-ee/README.md:L5, renovate-ce-ee/README.md:L13, renovate-ce-ee/README.md:L17-L20, renovate-ce-ee/docs/README.md:L5, renovate-ce-ee/docs/configuration-options.md:L43-L55, renovate-ce-ee/examples/env/mend-renovate.env:L4-L9, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/NOTES.txt:L1-L6, renovate/docs/usage/getting-started/running.md:L89-L99, image configuration of `ghcr.io/mend/renovate-ce:15.12.0` (label `org.opencontainers.image.description`, env `MEND_RNV_RENOVATE_VERSION`), `gh release view 15.12.0 -R mend/renovate-ce-ee`, https://docs.mend.io/renovate/latest (accessed 2026-11-28), https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28), https://www.mend.io/mend-renovate-community/ (raw HTML, accessed 2026-11-28).

## 6.2 Architecture

**Components.** The documentation gives four logical components. All four run in one shared container:

| Component | Function |
| --- | --- |
| Database and state | Keeps the job queue and the list of known installations and repositories. |
| Scheduler | Runs on a `cron` schedule. It gets the list of installed repositories and adds jobs to the queue. |
| Webhook handler | Listens on the path `/webhook`. It adds high-priority jobs when an event meets the conditions. |
| Worker | A wrapper around the Renovate CLI. It runs without a stop and takes the job with the highest priority, one job at a time. |

```mermaid
flowchart LR
  SCM["GitHub / GitLab / Bitbucket DC"] -->|"webhook POST /webhook"| WH
  subgraph CE["renovate-ce container (one replica)"]
    WH["Webhook handler"] --> Q[("Job queue in SQLite or PostgreSQL")]
    SCH["Schedulers: App Sync, job scheduler, cleanups"] --> Q
    API["REST API /api, /system, /metrics"] --> Q
    Q --> W["Worker loop"]
    W -->|"child process"| CLI["Renovate CLI 44.249.1"]
  end
  CLI -->|"git and REST"| SCM
  CLI -->|"lookups"| REG["Package registries"]
  ADM["Administrator"] --> API
```

**Behavior of the worker:**

1. The worker asks the database for the next job, in priority order.
2. If the queue is empty, the worker waits one second. Then it asks again.
3. The worker runs the Renovate CLI for the repository of the job.
4. On SIGINT, the worker tries to complete the current job. Then the process stops.

The documentation does not describe the behavior on SIGTERM. Kubernetes sends SIGTERM to stop a pod. (Not documented.)

The documentation recommends a container stop timeout of 60 seconds or more. The CE chart sets `terminationGracePeriodSeconds: 60`.

**Concurrency.** The CE architecture is monolithic. There is a 1:1 relation between the worker and the job queue. Thus, CE processes only one job at a time. Horizontal scale is an EE feature.

**Queue rules:**

- The database keeps each repository in the queue a maximum of one time.
- If a job for a repository waits and a reason with a higher priority occurs, the server increases the priority of that job. It does not add a second job.
- The `/system/v1/jobs/add` API returns `change` = `inserted`, `updated` or `unchanged`. This shows the same rule.

**Bundled CLI.** The worker runs the Renovate CLI as a separate process. The status API reports the CLI version in the field `renovateVersion`. For the CLI configuration, see Section 6.13.

**Database.** CE uses SQLite by default and PostgreSQL as an option. See Section 6.4. The overview also says that CE can use an external Redis server for the cache, as the CLI can.

**Process identity.** The process runs with `uid=12021` (user `ubuntu`) and `gid=12021`. Versions before `v9` used `uid=1000` (`node`). The image sets `User` to `12021`.

**Contradiction in the documentation.** `docs/advanced.md` calls the database "in-memory" and says that a restart clears it. `docs/configuration-options.md` gives a SQLite file with a default path and a method to persist it. (Inference: `advanced.md` describes older versions. The current product keeps its state in a file. A restart deletes the state only if the file is not on a volume.)

Sources: renovate-ce-ee/docs/overview.md:L45-L62, renovate-ce-ee/docs/advanced.md:L5-L8, renovate-ce-ee/docs/advanced.md:L29-L40, renovate-ce-ee/docs/advanced.md:L71-L74, renovate-ce-ee/docs/configuration-options.md:L3-L4, renovate-ce-ee/docs/configuration-options.md:L251-L258, renovate-ce-ee/docs/openapi-community.yaml:L1334-L1353, renovate-ce-ee/docs/openapi-community.yaml:L1595-L1633, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L366, image configuration of `ghcr.io/mend/renovate-ce:15.12.0`.

## 6.3 Image

**Variants.** CE has two image variants for each version:

| Variant | Tag | Tools | Renovate `binarySource` |
| --- | --- | --- | --- |
| Default ("Slim") | `15.12.0` | Only `git` `2.56.1` and `jq` `1.8.2` | `install`: the CLI installs tools at run time. |
| Full | `15.12.0-full` | 36 preinstalled tools, for example `node` `24.22.3`, `python` `3.14.10`, `golang` `1.27.4`, `java` `25.0.5+8.0.LTS`, `helm` `4.3.2` | `global`: the image sets `RENOVATE_BINARY_SOURCE=global`. |

Renovate On-Premises (v5 and earlier) had only a full image. Mend suggests the full image after an update from that product.

**Image metadata of version `15.12.0` (linux/amd64):**

| Field | Default variant | Full variant |
| --- | --- | --- |
| Index digest | `sha256:e772a23e959743e5cb5023874b468b68cea7767d60a7b080543877d74a6c01b3` | `sha256:c2c1b0bb4f8cd9318b4ac9c92cb1911b5ea5008dd3f9ff74271a0565ec4726be` |
| Platforms | `linux/amd64`, `linux/arm64` | `linux/amd64`, `linux/arm64` |
| Compressed layers (amd64) | 28 layers, 741971635 bytes | 62 layers, 3029006554 bytes |
| Created | 2026-11-18T12:34:30Z | 2026-11-18T12:35:46Z |
| Title label | `Renovate Community Edition - Slim` | `Renovate Community Edition - Full` |
| `User` | `12021` | `12021` |
| `WorkingDir` | `/usr/src/app` | `/usr/src/app` |
| `Entrypoint` | `/usr/local/sbin/renovate-entrypoint.sh` | same |
| `Cmd` | `/usr/src/mend/node_opts_exec.sh node_default /usr/src/mend/src/community.js` | same |
| `ExposedPorts` | `3000/tcp` | `3000/tcp` |

**Preset environment variables in the image.** The default variant sets 8 product variables. The full variant also sets `RENOVATE_BINARY_SOURCE=global`. Appendix C.14 lists all of them with their values, and Appendix C.10 gives `MEND_RNV_WORKER_CLEANUP_DIRS`. These values affect the behavior:

- `MEND_RNV_RENOVATE_VERSION=44.249.1` gives the bundled CLI version.
- `RENOVATE_X_EXEC_GPID_HANDLE=true` makes the CLI stop the full process group of a child process that it stops.
- `MEND_RNV_WORKER_CLEANUP_DIRS=/tmp/renovate/cache, /tmp/renovate/repos, /home/ubuntu` sets the cleanup directories.

The image also sets `PATH`, `BASH_ENV`, `ENV`, `LANG=C.UTF-8` and `LC_ALL=C.UTF-8`. It sets no `TZ` variable.

**Base layers.** The image history shows this chain: Ubuntu `24.04`, containerbase `14.67.1`, `renovate/base-image` `13.172.0`, and the Renovate OSS image `44.249.1` (label `org.opencontainers.image.licenses=AGPL-3.0-only`). Mend then adds its own layers, for example `community.js`.

**Contradictions:**

- Port. The image configuration of both variants declares only `ExposedPorts` `3000/tcp`. The image history has the step `EXPOSE [3000/tcp]`. The image `Env` sets no `PORT` and no `MEND_RNV_SERVER_PORT`. The documentation gives 8080:
  - `setup-for-github.md:L38` says that the webhook listener binds to port 8080 by default, or to `process.env.PORT` if that variable has a value.
  - `setup-for-github.md:L39` says that the image exposes port 8080. The image configuration does not show this.
  - `setup-for-gitlab.md:L122` says that the listener binds to port 8080 in the container.
  - `configuration-options.md:L231` gives `MEND_RNV_SERVER_PORT` with the default 8080.
  - The chart and the Compose example also use 8080 (Section 6.17 and Section 6.18).
- No source tells what port `3000/tcp` is for. (Not documented.) (Inference: a tool that reads only `ExposedPorts` does not find port 8080. Thus, map port 8080 explicitly.)
- `docs/configuration-options.md` gives four default cleanup directories with `/opt/containerbase`. The image environment and the chart comment give three directories without `/opt/containerbase`.

Sources: renovate-ce-ee/docs/installation-helm.md:L5-L12, renovate-ce-ee/docs/setup-for-github.md:L38-L40, renovate-ce-ee/docs/setup-for-gitlab.md:L122, renovate-ce-ee/docs/configuration-options.md:L231, renovate-ce-ee/docs/configuration-options.md:L407-L417, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L171-L173, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L10, renovate/docs/usage/self-hosted-experimental.md:L56-L58, `gh release view 15.12.0 -R mend/renovate-ce-ee` (tables "Default tool versions"), GHCR registry API `GET /v2/mend/renovate-ce/manifests/15.12.0` and `/manifests/15.12.0-full` with the configuration blobs (accessed 2026-11-28).

## 6.4 Database and volumes

**Database options:**

| Option | Selection | Notes |
| --- | --- | --- |
| SQLite (default) | `MEND_RNV_DATA_HANDLER_TYPE` not set | File path `MEND_RNV_SQLITE_FILE_PATH`. The documented default is `/tmp/database.sqlite`. The CE chart default is `/tmp/renovate/renovate-ce.sqlite`. |
| PostgreSQL | `MEND_RNV_DATA_HANDLER_TYPE=postgresql` | Connection from `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`. TLS CA file from `MEND_RNV_POSTGRES_SSL_PEM_PATH`. |
| PostgreSQL on Amazon RDS with IAM | Also `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED=true` | Since `15.5.0`. Do not set `PGPASSWORD`. `MEND_RNV_POSTGRES_SSL_PEM_PATH` is necessary. `PGHOST` must be the real RDS endpoint, not a DNS alias. |

**SQLite rules:**

- The process must have `rwx` permission on the parent directory of the SQLite file.
- The image contains the `sqlite3` CLI. You can open the file in read-only mode for checks.
- The documented tables are `job_queue`, `migrations`, `org`, `repo` and `task_queue`. The history tables are `job_queue_history` and `task_queue_history`.
- The image contains Drizzle migration directories for SQLite and PostgreSQL. (Inference: the service applies schema migrations at start.)

**PostgreSQL rules:**

- `PGUSER` must have the Create Schema permission.
- The database size depends on the number of installed repositories.
- With IAM authentication, the server fails to start if a password also reaches the container.
- High availability with PostgreSQL is an EE feature. CE has a limit of one server.

**History retention.** The server deletes rows of `job_queue_history` and `task_queue_history` with `completed_at` older than `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` (default `120`). The job runs on `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` (default `0 0 * * *`). This feature came in `15.6.0`.

**Paths in the container:**

| Path | Function | Source of the default |
| --- | --- | --- |
| `/usr/src/app/config.js` | Renovate CLI global configuration file. | Chart ConfigMap mount; platform guides. |
| `/home/ubuntu/.npmrc` | npm registry configuration for the CLI. | Chart Secret mount; configuration options. |
| `/usr/src/app/renovate.private-key.pem` | Default GitHub App key file (`MEND_RNV_GITHUB_PEM_FILE_PATH`). | Configuration options. |
| `/tmp/renovate` | Default job log directory (`MEND_RNV_LOG_HISTORY_DIR`). Also the CLI cache and repository clones. The chart mounts a volume here. | Configuration options; chart. |
| `/tmp/renovate/cache`, `/tmp/renovate/repos`, `/home/ubuntu` | Cleanup directories of the worker. | Image environment. |
| `/opt/containerbase` | Tool installation directory. A read-only root file system needs a writable volume here (EE worker). | Read-only file system guide. |
| `/db`, `/logs` | Example volume paths of the Docker Compose example, for the SQLite file and the job logs. | Compose example. |

Sources: renovate-ce-ee/docs/configuration-options.md:L249-L273, renovate-ce-ee/docs/configuration-options.md:L358-L395, renovate-ce-ee/docs/configuration-options.md:L501-L514, renovate-ce-ee/docs/configure-postgres-db.md:L5-L19, renovate-ce-ee/docs/configure-postgres-db-aws-iam-auth.md:L1-L20, renovate-ce-ee/docs/high-server-availability.md:L9-L10, renovate-ce-ee/docs/read-only-fs.md:L17-L19, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L36-L43, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L58-L60, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L374-L387, `gh release view 15.5.0` and `15.6.0 -R mend/renovate-ce-ee`, https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28).

## 6.5 Supported platforms and platform configuration

**Platforms:**

| Platform | `MEND_RNV_PLATFORM` | `MEND_RNV_ENDPOINT` | Bot identity |
| --- | --- | --- | --- |
| GitHub.com | `github` | Not necessary | GitHub App |
| GitHub Enterprise Server | `github` | API endpoint that ends with `/` | GitHub App |
| GitLab.com ("GitLab Cloud") | `gitlab` | For example `https://gitlab.com/api/v4/` | Bot user account with a PAT |
| GitLab self-managed ("GitLab Enterprise Edition") | `gitlab` | For example `https://gitlab.company.com/api/v4/` | Bot user account with a PAT |
| Bitbucket Data Center | `bitbucket-server` | API endpoint that ends with `/` | Bot user account with an HTTP access token |

The documentation lists only these platforms. The OSS documentation gives the same five platforms. (Inference: CE does not support the other platforms of the CLI, for example Azure DevOps or Bitbucket Cloud.) The Mend web page says: "Mend Renovate Community (self-hosted) currently supports Bitbucket Data Center, GitHub.com, GitHub Enterprise Server and GitLab repositories."

### GitHub App

Create a GitHub App for CE. On github.com, the name "Renovate" is not free, because the hosted Mend application uses it. The App must have these permissions:

| Scope | Permission | Access |
| --- | --- | --- |
| Repository | `Administration` | Read-only |
| Repository | `Checks` | Read & write |
| Repository | `Commit statuses` | Read & write |
| Repository | `Contents` | Read & write |
| Repository | `Dependabot alerts` | Read-only (optional) |
| Repository | `Issues` | Read & write |
| Repository | `Metadata` | Read-only |
| Repository | `Pull Requests` | Read & write |
| Repository | `Workflows` | Read & write |
| Organization | `Members` | Read-only |

The App must subscribe to these webhook events: `Security Advisory`, `Check run`, `Check suite`, `Issues`, `Pull request`, `Push`, `Repository`, `Status`.

Configure the App webhook URL to `http://<host>[:port]/webhook`. Give a webhook secret. If you do not give `MEND_RNV_WEBHOOK_SECRET`, the server uses `renovate`.

**GitHub variables:**

| Variable | Rule |
| --- | --- |
| `MEND_RNV_GITHUB_APP_ID` | The App ID. |
| `MEND_RNV_GITHUB_APP_KEY` | The private key on one line, with `\n` for each newline. Since `15.0.0`, a `base64://` prefix and a Base64 value is also possible. |
| `MEND_RNV_GITHUB_PEM_FILE_PATH` | A PEM file as an alternative. Default `/usr/src/app/renovate.private-key.pem`. |
| `MEND_RNV_GITHUB_BOT_USER_ID` | Optional. The ID for `gitAuthor`. If absent, the server calls `https://api.github.com/users/{appName}[bot]` one time at start. This endpoint needs no authentication. |
| `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS` | For GitHub Enterprise Server only. If `true`, the server and the jobs change the host of `rel="next"` links to the host of `MEND_RNV_ENDPOINT`. It also sets `RENOVATE_X_REBASE_PAGINATION_LINKS=true` for the CLI. If it is not `true`, the server and the jobs ignore cross-origin `rel="next"` links. Since `15.3.0`. |
| `GITHUB_COM_TOKEN` | For GitHub Enterprise Server. A read-only github.com PAT for changelogs and release notes. |

### GitLab bot account

1. Create a dedicated GitLab user for the bot.
2. Create a PAT for that user with the scopes `api`, `read_user` and `write_repository`.
3. Set the PAT in `MEND_RNV_GITLAB_PAT`. A `base64://` value is also possible.
4. Add webhooks manually or let the server add them.

Manual webhooks:

- Use a group webhook or a project webhook. Do not use a GitLab server hook, because it does not send `Issues events`.
- URL: `<server URL>/webhook`. Secret token: the value of `MEND_RNV_WEBHOOK_SECRET`.
- Triggers: `Push events` (all branches), `Issues events`, `Merge request events`.
- The server ignores webhooks from repositories that do not have Renovate.

Automatic webhooks:

- Set `MEND_RNV_WEBHOOK_URL` to `<server URL>/webhook`. Then the server adds a webhook to each new repository that has Renovate. It tries to remove the webhook after an uninstall.
- `MEND_RNV_ADMIN_TOKEN` is optional. If absent, the server uses the bot PAT. The token owner must have `Maintainer` access to the repositories.
- The feature needs GitLab v17.1 or later. Earlier versions can get duplicate webhooks.
- The server does not add webhooks to repositories that are already in its database ([issue #762](https://github.com/mend/renovate-ce-ee/issues/762)).

### Bitbucket Data Center bot account

1. A Bitbucket administrator creates a user, for example `renovate-bot`. Give it only the global "Bitbucket User" access.
2. As the bot user, create an HTTP access token with `Project read` and `Repository write`.
3. Set `MEND_RNV_BITBUCKET_USER` and `MEND_RNV_BITBUCKET_PAT`. A `base64://` value is also possible for the token.
4. To install Renovate on a repository, give the bot user `Repository Write` on that repository. Access on a project installs Renovate on all repositories of the project.
5. Add webhooks manually, through the Bitbucket REST API, or let the server add them.

WARNING: Do not give the bot user the Admin or System admin permission. Then Renovate runs on all repositories, and you cannot control the scope.

Webhook events for Bitbucket Data Center:

| Webhook level | UI events | API event keys |
| --- | --- | --- |
| Repository | Repository: Push and Modified. Pull request: Modified. | `repo:refs_changed`, `repo:modified`, `pr:modified` |
| Project | Project: Modified, and optional repository and pull request events | `project:modified`, optional `pr:modified`, `repo:refs_changed`, `repo:modified` |

For automatic repository webhooks, set `MEND_RNV_WEBHOOK_URL` and `MEND_RNV_ADMIN_TOKEN`. The Bitbucket guide calls the admin token necessary in this case. It recommends a token that is not the bot token.

**Failure modes:**

- A GitHub key with real newlines in the environment variable does not work. The variable must not contain newlines.
- Without webhooks, jobs run only on the schedule or after an API call.
- The Bitbucket webhook payload does not contain the list of changed files. This affects jobs for disabled repositories (see Section 6.8).

Sources: renovate-ce-ee/docs/README.md:L7-L14, renovate-ce-ee/docs/configuration-options.md:L77-L146, renovate-ce-ee/docs/configuration-options.md:L150-L152, renovate-ce-ee/docs/setup-for-github.md:L7-L44, renovate-ce-ee/docs/setup-for-github.md:L104-L110, renovate-ce-ee/docs/setup-for-gitlab.md:L18-L137, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L18-L115, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L184-L200, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L240-L292, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L344, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L24-L29, renovate/docs/usage/getting-started/running.md:L107, `gh release view 15.0.0` and `15.3.0 -R mend/renovate-ce-ee`, https://www.mend.io/mend-renovate-community/ (raw HTML, accessed 2026-11-28).

## 6.6 Repository discovery (App Sync) and start-up

**Purpose.** "App Sync" gets the list of repositories from the platform and writes it to the database. Renovate autodiscovery in the CLI is disabled. Only the server filter selects repositories.

**Discovery per platform:**

| Platform | Repositories that the server finds |
| --- | --- |
| GitHub | All repositories of all App installations of organizations and accounts. |
| GitLab | Repositories where the bot account has Developer access or more. |
| Bitbucket Data Center | Repositories where the bot user has write access. |

**Configuration surface:**

| Variable | Default | Values and effect |
| --- | --- | --- |
| `MEND_RNV_CRON_APP_SYNC` | `0 0,4,8,12,16,20 * * *` | A 5-part cron schedule. The sync runs every 4 hours on the hour. |
| `MEND_RNV_SYNC_ON_STARTUP` | `true` | If `true`, the server runs App Sync at start. |
| `MEND_RNV_SYNC_MODE` | `bulk` | GitHub only. `bulk` processes all repositories in one operation. `batch` processes smaller batches, for organizations with very many repositories. |
| `MEND_RNV_AUTODISCOVER_FILTER` | Not set | Comma-separated minimatch globs or RE2 regular expressions. It uses the input format of the CLI option `autodiscoverFilter`. A comma inside one filter is not possible. |
| `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` | `discovered` | `enabled`: a job for all available repositories. `discovered`: a job only for new repositories. `disabled`: no jobs. |

**Start-up order.** The documentation does not give the full order. (Inference from the variables above: these steps occur at start.)

1. The server opens the database.
2. If `MEND_RNV_SYNC_ON_STARTUP=true`, the server runs App Sync.
3. The server adds start-up jobs as `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` specifies.
4. The server starts the cron schedulers.

The effect of `discovered` depends on the persistence of the database. (Inference: a new, empty database makes all repositories "new".)

The Bitbucket guide gives the App Sync default as `0 */4* * * *`. This text is not a valid cron expression: the second field is `*/4*`. The configuration guide gives the 5-part value in the table above.

**Manual sync.** `POST /system/v1/sync` adds a sync task to the task queue and returns immediately. The Bitbucket guide also shows an older path `POST /api/sync`. The CE OpenAPI file does not contain `/api/sync`.

**Fixes in recent versions:**

- `14.7.0`: the server no longer adds jobs for repositories that `MEND_RNV_AUTODISCOVER_FILTER` excludes.
- `15.8.0`: all cron schedulers are task based.

Sources: renovate-ce-ee/docs/advanced.md:L12-L23, renovate-ce-ee/docs/configuration-options.md:L275-L311, renovate-ce-ee/docs/migrating-to-renovate-ce.md:L27-L30, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L103-L152, renovate-ce-ee/docs/openapi-community.yaml:L69-L98, renovate-ce-ee/examples/env/renovate-server-config.env:L19-L26, `gh release view 14.7.0` and `15.8.0 -R mend/renovate-ce-ee`.

## 6.7 Job scheduling and priorities

**Schedulers in CE.** CE has one job scheduler. HOT, COLD and CAPPED schedulers are for EE only.

| Variable | CE default | Effect |
| --- | --- | --- |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | `0 * * * *` (hourly) | Adds a job for each repository. The example file gives the values `off`, `always` or a cron expression. |
| `MEND_RNV_CRON_JOB_SCHEDULER` | — | Deprecated from v7.3.0. In CE, `MEND_RNV_CRON_JOB_SCHEDULER_ALL` overrides it. |
| `MEND_RNV_CRON_JOB_SCHEDULER_HOT`, `_COLD`, `_CAPPED` | — | EE only. See Section 7. |

The sources do not agree on whether `MEND_RNV_CRON_JOB_SCHEDULER_ALL` includes `disabled` repositories:

- `configuration-options.md:L176` says that it adds jobs for all repositories "including `disabled` ones".
- L325-L326 say that the CE scheduler runs "against all repos, regardless of their repo state".
- L349-L351 say that it "Does not run on repos that are `disabled`".

The documentation does not tell which statement is correct for CE `15.12.0`. (Not documented.)

**Time zone.** The documentation does not give the time zone of the CE cron schedules. The CE image sets no `TZ` variable. (Inference: the server uses the image default zone, UTC unless `TZ` or `/etc/localtime` sets another zone.) For the time zone of the repository `schedule` option, see Section 2.18.

**Cron syntax.** Since `12.0.0`, the server uses the library `croner` for its cron schedules. Earlier versions used `node-cron`. The release notes give these differences:

- Months are `1-12` (January to December), not `0-11`.
- Days of the week are `0-7`. Both `0` and `7` are Sunday.
- The extended `croner` syntax is valid. The notes give wildcards as an example.

The same rules apply to the EE schedulers (Section 7.4). (Inference: EE and CE share one server release.)

**Other cron jobs of the CE server:**

| Variable | Default | Job |
| --- | --- | --- |
| `MEND_RNV_CRON_APP_SYNC` | `0 0,4,8,12,16,20 * * *` | Repository sync (Section 6.6). |
| `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` | `0 0 * * *` | Deletes job log files older than `MEND_RNV_LOG_HISTORY_TTL_DAYS`. Since `15.7.0`, `off` disables it. |
| `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` | `0 0 * * *` | Deletes old history rows (Section 6.4). |
| `MEND_RNV_WORKER_CLEANUP` | `off` | `always` cleans after each job. A cron expression cleans on a schedule. An invalid cron value stops the service. |
| `MEND_RNV_CRON_LIBYEARS_MV_REFRESH` | `20 * * * *` | Updates organization LibYears data for the Reporting APIs. The LibYears endpoints are only in the EE OpenAPI file. |

**Repository status values.** The API uses these values: `activated`, `disabled`, `onboarded`, `onboarding`, `unknown`, `failed`, `resource-limit`, `timeout`. Renovate onboarded an `activated` repository, and the repository accepted one or more Renovate pull requests.

**Priorities.** The documentation gives this excerpt of relative priorities (the text says "except"). A higher number runs first:

| Job reason | Priority |
| --- | --- |
| `hourly` | 10 |
| `manual-pr-close` | 20 |
| `automerge` | 30 |
| `main-commit` | 40 |
| `renovate-config-commit` | 40 |
| `installed` | 50 |
| `repositories-added` | 60 |
| `manual-pr-merge` | 70 |
| `closed-pr-rename` | 80 |
| `pr-update` | 90 |
| `onboarding-update` | 100 |
| `dependency-dashboard` | 110 |
| `rebase-request` | 120 |
| `api-request` | 130 |

The rule "a higher number runs first" is an inference from `advanced.md:L65`: the scheduler jobs (`hourly`, 10) have the lowest priority. The same line gives the highest priority to `onboarding-update`. But three reasons have a higher number than `onboarding-update` (100). The documentation does not explain this.

The OpenAPI `JobReason` enumeration has 23 values. The values that are not in the priority table are `schedule-all`, `schedule-capped`, `schedule-cold`, `schedule-hot`, `unsuspend`, `repositories-added-sync`, `remediate`, `web-ui` and `package-api-request`. The documentation does not give their priorities. (Not documented.)

Sources: renovate-ce-ee/docs/overview.md:L18-L19, renovate-ce-ee/docs/overview.md:L36-L43, renovate-ce-ee/docs/advanced.md:L42-L67, renovate-ce-ee/docs/configuration-options.md:L173-L178, renovate-ce-ee/docs/configuration-options.md:L313-L354, renovate-ce-ee/docs/configuration-options.md:L385-L417, renovate-ce-ee/docs/api.md:L44, renovate-ce-ee/docs/openapi-community.yaml:L1393-L1418, renovate-ce-ee/docs/openapi-community.yaml:L2006-L2016, renovate-ce-ee/examples/env/renovate-server-config.env:L24-L27, `gh release view 15.7.0 -R mend/renovate-ce-ee`, `gh release view 12.0.0 -R mend/renovate-ce-ee` ("migrate from `node-cron` to `croner`", saved in spec/data/09-compare/notes/12.0.0.json), image configuration of `ghcr.io/mend/renovate-ce:15.12.0` (`Env`, no `TZ`).

## 6.8 Webhook-triggered jobs

**Interface.** The server receives webhooks on `POST /webhook` on `MEND_RNV_SERVER_PORT` (default 8080). The path is not in the OpenAPI file.

**Events that add a job:**

- The App or bot account gets access to a new project.
- A commit to the base branch changes an "important" file: a Renovate configuration file or a package file that matches `managerFilePatterns` of a manager.
- A commit to a Renovate branch.
- A Renovate pull request closes or merges.
- A checkbox change in the Dependency Dashboard or in a pull request (GitLab guide).

Jobs from webhooks go before scheduled jobs in the queue (Section 6.7).

**Configuration surface:**

| Variable | Default | Effect |
| --- | --- | --- |
| `MEND_RNV_WEBHOOK_SECRET` | `renovate` | The shared secret. It must be the same as the secret in the platform webhook. |
| `MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | `false` | If `true`, the server does not verify signatures. |
| `MEND_RNV_WEBHOOK_BASE_BRANCHES` | `['master', 'main', 'develop']` | Adds branches to the default list of base branches for webhook events. |
| `MEND_RNV_WEBHOOK_BRANCH_PREFIXES` | `['renovate/']` | Adds prefixes to the default list of Renovate branch prefixes. |
| `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` | `minimal` | `minimal`: for a repository with the last result `disabled`, only a push to a base branch that changes a Renovate configuration file adds a job. `full`: all important events add a job. |
| `MEND_RNV_WEBHOOK_URL` | Not set | GitLab and Bitbucket Data Center. The server adds webhooks with this URL. |
| `MEND_RNV_ADMIN_TOKEN` | Bot token (GitLab) | Token to search, add and remove webhooks. |

WARNING: If you disable the signature verification, attackers can send false webhook events. These events can start jobs or other actions.

**Failure modes:**

- Bitbucket webhooks do not contain the changed files. Thus, with `minimal`, a push to a disabled Bitbucket repository cannot add a job. (Inference from the two notes in the documentation.)
- For a disabled repository without webhooks, use `POST /system/v1/jobs/add` or `POST /api/v1/repos/{orgRepo}/-/jobs/run`. `configuration-options.md:L176` also tells you to wait for `MEND_RNV_CRON_JOB_SCHEDULER_ALL`, but `L349-L351` says that this scheduler skips `disabled` repositories (see Section 6.7).
- `15.12.0` fixed the signature check: the server keeps the raw request body for the verification.
- `/system/v1/status` returns `webhooks.lastValidWebhookReceived`. Use it to find a webhook problem.

Sources: renovate-ce-ee/docs/overview.md:L21-L34, renovate-ce-ee/docs/overview.md:L55-L57, renovate-ce-ee/docs/configuration-options.md:L154-L178, renovate-ce-ee/docs/configuration-options.md:L189-L191, renovate-ce-ee/docs/configuration-options.md:L349-L351, renovate-ce-ee/docs/setup-for-gitlab.md:L49-L51, renovate-ce-ee/docs/setup-for-github.md:L42-L44, renovate-ce-ee/docs/openapi-community.yaml:L1609-L1613, `gh release view 15.12.0 -R mend/renovate-ce-ee`.

## 6.9 REST API

**Purpose.** The API shows the state of the service and adds jobs. The CE OpenAPI file (`openapi-community.yaml`, OpenAPI `3.1.0`, info version `1.0.0`) contains only the CE subset.

**Enable the API groups.** The server does not enable any API by default. One variable for all groups does not exist, for security reasons:

| API group | OpenAPI tag | Necessary variables |
| --- | --- | --- |
| Public APIs | `API` | `MEND_RNV_API_ENABLED=true` |
| System APIs | `System` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_SYSTEM=true` |
| Jobs APIs | `Jobs` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_JOBS=true` |
| `Reporting` APIs | `Reporting` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_REPORTING=true` |
| Prometheus metrics | — | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS=true` |

The sources do not agree on `MEND_RNV_API_ENABLED`. `configuration-options.md:L193` says that it enables the "System, Jobs, and Reporting APIs". `api.md:L21-L31` says that each group also needs its own variable, as the table shows.

`MEND_RNV_API_SERVER_SECRET` is necessary if the APIs are enabled. The documentation gives backward compatibility for the old name `MEND_RNV_ADMIN_API_ENABLED`. It enables the System, Jobs and Reporting groups. The old name `MEND_RNV_SERVER_API_SECRET` is still in the worker guide and in the charts. (Inference: the service accepts both secret names.)

**Authentication schemes:**

| Scheme | Type | Rule |
| --- | --- | --- |
| `serverApiSecret` | HTTP bearer | The static secret `MEND_RNV_API_SERVER_SECRET`. The server accepts `Authorization: Bearer <secret>` and also `Authorization: <secret>`. |
| `systemApiAllowedUser` | HTTP bearer | A platform token of a user in `MEND_RNV_API_SYSTEM_ALLOWED_USERS`. Case-sensitive. Full System API access. GitHub and Bitbucket Data Center only. |
| `rbacBypassUser` | HTTP bearer | A platform token of a user in `MEND_RNV_API_RBAC_BYPASS_USERS`. Needs `MEND_RNV_SERVER_RBAC_ENABLED=true`. Gives `repo:write` and `org:write` everywhere. No System API access. |
| `githubRoleBasedAccessControl` | OAuth2 scopes | A GitHub PAT. Needs `MEND_RNV_SERVER_RBAC_ENABLED=true`. The server maps the GitHub role to `repo:read`, `repo:write`, `org:read` or `org:write`. |
| `bitbucketRoleBasedAccessControl` | OAuth2 scopes | A Bitbucket Data Center HTTP token. Needs `MEND_RNV_SERVER_RBAC_ENABLED=true`. For many repositories, the lowest permission applies. |

RBAC is available in CE since `11.0.0` for GitHub and since `12.0.0` for Bitbucket Data Center. GitLab has no RBAC. GitLab must use `serverApiSecret`. The server keeps RBAC scopes in a cache for 5 minutes. It keeps resolved user names (`rbac-identity`) for 8 hours. `MEND_RNV_CACHE_TTL_OVERRIDES_MAP` changes these times, for example `rbac=15m`. If an operation lists two scopes, one of the two is sufficient.

**Endpoints of the CE API (17 operations):**

| Method | Path | Tag | Authentication | Purpose |
| --- | --- | --- | --- | --- |
| `GET` | `/metrics` | — | None | Prometheus metrics. Returns 404 if the metrics are not enabled. |
| `POST` | `/system/v1/sync` | `System` | Secret or allowed user | Adds an App Sync task and returns immediately. |
| `POST` | `/system/v1/jobs/purge` | `System` | Secret or allowed user | Adds a task that purges failed jobs. |
| `POST` | `/system/v1/jobs/add` | `System` | Secret or allowed user | Adds a job for a repository. Body: `repository` (necessary) and `checkedBranches` (optional). |
| `GET` | `/system/v1/status` | `System` | Secret or allowed user | Status since boot: queue, schedulers, webhooks, CLI version, license. |
| `GET` | `/system/v1/tasks/queue` | `System` | Secret or allowed user | Up to 100 internal tasks, for example sync tasks. |
| `GET` | `/system/v1/jobs/queue` | `System` | Secret or allowed user | Up to 100 jobs from the queue, as `running` and `pending` lists. |
| `GET` | `/system/v1/jobs/logs/{jobId}` | `System`, `Jobs` | Secret or allowed user | Logs of a job as JSON Lines. `jobId` can be `latest`. |
| `POST` | `/api/v1/repos/{orgRepo}/-/jobs/run` | `API`, `Jobs` | Secret, bypass user, RBAC `repo:write` or `org:write` | Adds a job for the repository in the path. |
| `GET` | `/api/v1/repos/{orgRepo}/-/jobs/{jobId}` | `API`, `Jobs` | Secret, bypass user, RBAC `repo:read` or `org:write` | Logs of one job of the repository. |
| `GET` | `/api/v1/repos/{orgRepo}/-/jobs` | `API`, `Jobs` | Secret, bypass user, RBAC `repo:read` or `org:write` | Jobs of the repository, newest first. `limit` default 20. |
| `GET` | `/api/v1/orgs/-/rate-limit` | `Reporting`, `GitHub-Only` | Secret, bypass user, RBAC `org:read` | Stored GitHub rate-limit snapshots of organizations. |
| `GET` | `/api/v1/orgs/{org}/-/rate-limit` | `Reporting`, `GitHub-Only` | Secret, bypass user, RBAC `org:read` | Rate-limit snapshot of one organization. Can return 204. |
| `GET` | `/api/v1/orgs` | `Reporting` | Secret, bypass user, RBAC `org:write` | Organizations and their metadata. Filters `q` and `state`. |
| `GET` | `/api/v1/orgs/{org}/-/repos` | `Reporting` | Secret, bypass user, RBAC `repo:read` or `org:write` | Repositories of an organization. Filters `state`, `status` and `q`. |
| `GET` | `/api/v1/orgs/{org}` | `Reporting` | Secret, bypass user, RBAC `org:write` | Statistics of an organization. |
| `GET` | `/api/v1/repos/{orgRepo}` | `Reporting` | Secret, bypass user, RBAC `repo:read` or `org:write` | Renovate statistics of a repository. |

**Parameters and limits:**

- `orgRepo` is the raw organization and repository path, not URL-encoded. An example is `infrastructure/renovate/runner`.
- `limit`: minimum 1, maximum 10000. The default is 100, but 20 for `/api/v1/repos/{orgRepo}/-/jobs`. A value above the maximum becomes the maximum.
- Pagination uses an RFC 8288 `Link` header with `rel="next"`. The `cursor` value is opaque. An invalid cursor returns HTTP 400.
- `state` for organizations: `installed` (default), `active`, `suspended`, `uninstalled`, `all`.
- `state` for repositories: `installed` (default), `uninstalled`, `all`.
- Since `15.0.0`, all timestamps in API responses use RFC 3339.

**Paths outside the OpenAPI file.** `/health` is the health check (used by the chart probes). `/webhook` receives webhooks.

**API versions policy.** Mend makes incompatible API changes only in a major version. Fields and endpoints with `x-no-backwards-compatibility-guarantees` have no guarantee. The CE file has 7 occurrences of this mark, on these 7 items:

- The three `cursor` parameters `OrgsCursor` (L1021), `OrgReposCursor` (L1083) and `RepoJobsCursor` (L1105).
- The three `Notes` properties `repoProblems` (L2143), `warningMessages` (L2161) and `warningAffectedFiles` (L2183).
- The `AnyObject` schema (L2205).

The EE file has the same 7 marks on the same 7 items (L1821, L1933, L1955, L3290, L3308, L3330 and L3352). No operation has the mark.

**Edition difference.** The EE OpenAPI file has 35 operations. 18 of them are not in the CE file: worker queues, LibYears, the repository dashboard and pulls, and the beta package APIs. No operation is only in the CE file. For the lists, see Section 9.4 and Section 7.10.

**`Reporting` APIs in CE.** The sources do not agree. `configuration-options.md:L229` marks `MEND_RNV_REPORTING_ENABLED` "[Enterprise Only. From v7.0.0]". But the CE OpenAPI file has six `Reporting` operations, and the CE chart has `mendRnvReportingApiEnabled`. (Inference: the Reporting group through `MEND_RNV_API_ENABLE_REPORTING` is available in CE.) See also Section 9.3.

CAUTION: Do not expose the API to the internet. The responses can show the names of private repositories.

Sources: renovate-ce-ee/docs/api.md:L10, renovate-ce-ee/docs/api.md:L19-L31, renovate-ce-ee/docs/api.md:L50-L54, renovate-ce-ee/docs/openapi-community.yaml:L1-L41, renovate-ce-ee/docs/openapi-community.yaml:L43-L837 (all paths), renovate-ce-ee/docs/openapi-community.yaml:L839-L988 (security schemes), renovate-ce-ee/docs/openapi-community.yaml:L989-L1160 (parameters), renovate-ce-ee/docs/openapi-community.yaml:L1274-L1314, renovate-ce-ee/docs/openapi-community.yaml:L2138-L2205 (`Notes`, `AnyObject`), renovate-ce-ee/docs/openapi-enterprise.yaml (operation list; marks at L1821-L3352), `grep -n x-no-backwards-compatibility-guarantees` on both files (7 lines each), renovate-ce-ee/docs/rbac.md:L11-L38, renovate-ce-ee/docs/configuration-options.md:L193-L223, renovate-ce-ee/docs/configuration-options.md:L229, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L82-L88, renovate-ce-ee/docs/overview.md:L116-L124, renovate-ce-ee/docs/migrating-to-renovate-ce.md:L5-L7, `gh release view 15.0.0` and `15.1.0 -R mend/renovate-ce-ee`.

## 6.10 Web UI

CE has no web UI. The web UI is a separate container for EE users only. It needs an Enterprise license key to start. The Mend web page lists "Web UI Dashboard" in the "Cloud-hosted" column of its table, not in the "Self-hosted" column. The "Self-hosted" column lists "APIs for actions and basic information".

For CE, use the REST API (Section 6.9) and the job log files (Section 6.14). Also use the Renovate Dependency Dashboard issue on the platform.

Sources: renovate-ce-ee/docs/web-ui.md:L1-L3, renovate-ce-ee/docs/web-ui.md:L36-L41, renovate-ce-ee/docs/README.md:L26, https://www.mend.io/mend-renovate-community/ (raw HTML, table "Choose your hosting option to get started", accessed 2026-11-28).

## 6.11 Prometheus metrics

**Enable.** Set `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS=true`. The old name `MEND_RNV_PROMETHEUS_METRICS_ENABLED` still works. The CE chart value `renovate.mendRnvPrometheusMetricsEnabled` sets the old name.

**Interface.** `GET /metrics` on the server port. It needs no authentication. It returns `text/plain`. It returns HTTP 404 if the metrics are disabled.

**Content.** The server exposes the default Node.js runtime metrics of the server process. These metrics do not include the Node.js metrics of the Renovate CLI process. The server also exposes these custom metrics:

| Metric | Type | Description | Labels or series |
| --- | --- | --- | --- |
| `mend_renovate_queue_size` | gauge | Current size of each queue type. | `schedule-all`, `schedule-hot`, `schedule-cold`, `schedule-capped`, `requested` |
| `mend_renovate_queue_max_wait` | gauge | Age in seconds of the oldest entry in each queue type. | Same queue types |
| `mend_renovate_worker_queue_size` | gauge | Jobs by worker queue, schedule and status. | `queue`, `schedule`, `status` (`pending` or `running`) |
| `mend_renovate_worker_queue_max_wait` | gauge | Age in seconds of the oldest job that waits, by worker queue and schedule. | `queue`, `schedule` |
| `mend_renovate_job_wait_time` | summary | Time from the enqueue of a job to its run. | — |

The documentation does not say which custom metrics have data in CE. The queue types `schedule-hot`, `schedule-cold` and `schedule-capped` belong to EE schedulers. Worker queues are an EE feature. (Not documented.)

Sources: renovate-ce-ee/docs/prometheus-metrics.md:L1-L154, renovate-ce-ee/docs/openapi-community.yaml:L43-L68, renovate-ce-ee/docs/configuration-options.md:L197, renovate-ce-ee/docs/worker-queues.md:L11, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L257-L260.

## 6.12 TLS

**Server side.** The CE service can start an HTTPS listener next to the HTTP listener:

| Variable | Default | Rule |
| --- | --- | --- |
| `MEND_RNV_SERVER_HTTPS_PORT` | `8443` | HTTPS port. |
| `MEND_RNV_HTTP_SERVER_DISABLED` | Not documented | If `true`, the server rejects non-secure requests. |
| `MEND_RNV_SERVER_HTTPS_CONFIG` | Not set | JSON of type `ServerHttpsConfig`. It has precedence over the path variable. |
| `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` | Not set | Path to a JSON file of the same type. |

HTTPS starts only if you set one of the two configuration variables. `ServerHttpsConfig` has two optional keys. At least one of the two keys is necessary:

- `SNIConfig`: a map from a server name to Node.js TLS options. The server rejects a request with a name that is not in the map.
- `baseConfig`: the TLS options for clients without SNI, or if `SNIConfig` is absent.

The options come from the Node.js functions `tls.createServer()`, `tls.createSecureContext()` and `http.createServer()`. A value `file://<absolute path>` loads a file. A value `base64://<data>` decodes Base64.

**Client side.** `MEND_RNV_CLIENT_HTTPS_CONFIG` or `MEND_RNV_CLIENT_HTTPS_CONFIG_PATH` configures the outbound HTTPS client. The JSON variable has precedence. The keys are `rejectUnauthorized` (default `true`), `ca`, `cert`, `key`, `passphrase` and `pfx`. Client `key` and `cert` (or `pfx`) are necessary only for mutual TLS.

CAUTION: A `ca` value replaces the Mozilla CA list of Node.js. Public TLS connections can then fail.

**Node.js options:**

| Variable | Scope |
| --- | --- |
| `NODE_OPTIONS` | The CE wrapper and the Renovate CLI. |
| `MEND_RNV_NODE_OPTIONS` | The CE wrapper only. |
| `RENOVATE_NODE_OPTIONS` | The Renovate CLI only. |

**Chart.** The CE chart value `renovate.mendRnvServerHttpsConfig` takes YAML and writes JSON to `MEND_RNV_SERVER_HTTPS_CONFIG`. The container declares port `8443` as `https`. The Service maps port `443` to it. The chart has no values for the client TLS variables. Use `renovate.extraEnvVars` for them.

Sources: renovate-ce-ee/docs/tls.md:L16-L32, renovate-ce-ee/docs/tls.md:L58-L141, renovate-ce-ee/docs/tls.md:L218-L298, renovate-ce-ee/docs/configuration-options.md:L233-L247, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L194-L213, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L341-L363, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/service.yaml:L20-L28.

## 6.13 Renovate CLI configuration inside CE

The worker runs the bundled Renovate CLI. You configure the CLI in two ways:

- Environment variables of the CLI (`RENOVATE_*`), set on the container.
- A `config.js` file at `/usr/src/app/config.js`. The CE chart writes `renovate.config` to a ConfigMap and mounts it at this path.

**Rules and limits:**

- The CLI option `autodiscover` is disabled. Use `MEND_RNV_AUTODISCOVER_FILTER` (Section 6.6).
- The server sets some CLI options. `MEND_RNV_FORK_PROCESSING` sets `forkProcessing` for all jobs (`disabled`, `enabled` or `managed`). If the variable is absent, the CLI default (`auto`) applies.
- The name of the fork variable is a conflict between the sources. `configuration-options.md:L432` names `MEND_RNV_FORK_PROCESSING`. Both charts set `MEND_RENOVATE_FORKS_PROCESSING` from `mendRnvForksProcessing` (CE `templates/deployment.yaml:L306`, EE `templates/server-deployment.yaml:L293`, see Section 6.17). The sources do not tell which name the service reads.
- With `managed` on GitHub, an installation with "Selected repositories" gets `forkProcessing=enabled`. An installation with "All repositories" gets `forkProcessing=disabled`. Other platforms get `disabled`.
- For a private npm registry, mount an `.npmrc` file at `/home/ubuntu/.npmrc`.
- For the Reporting API data about pull requests, set `RENOVATE_REPOSITORY_CACHE=enabled`. The pulls endpoint is only in the EE OpenAPI file (Section 9.4).
- With an S3 repository cache, also set `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL`. Before `14.0.0`, the name was `RENOVATE_X_REPO_CACHE_FORCE_LOCAL=true`. The value is a conflict between the sources. `api.md:L43` writes `enabled`. `openapi-community.yaml:L31` writes `true`, and the CLI option `repositoryCacheForceLocal` is a boolean.
- `MEND_RNV_WORKER_EXECUTION_TIMEOUT` limits the run time of one CLI scan. The default is 60 minutes. The configuration guide lists it for the EE worker. The CE chart also sets it.

For all CLI options, see Section 3 and Appendix A.

Sources: renovate-ce-ee/docs/configuration-options.md:L305-L308, renovate-ce-ee/docs/configuration-options.md:L432-L441, renovate-ce-ee/docs/configuration-options.md:L530, renovate-ce-ee/docs/configuration-options.md:L542-L546, renovate-ce-ee/docs/api.md:L33-L44, renovate-ce-ee/docs/openapi-community.yaml:L27-L33, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L165-L166, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L224-L237, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/configmap.yaml:L11-L12, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L305-L308, renovate/lib/config/options/index.ts:L634-L641.

## 6.14 Logging, job logs and housekeeping

**Service logs:**

| Variable | Default | Values |
| --- | --- | --- |
| `LOG_LEVEL` | `info` | The chart allows `fatal`, `error`, `warn`, `info`, `debug`, `trace`. |
| `LOG_FORMAT` | `pretty` (Compose comment) | `json` for log tools, for example Splunk. The CE chart sets `json` by default. |
| `MEND_RNV_REQUEST_LOGGER_ENABLED` | `false` | If `true`, the server writes each inbound API request to the DEBUG log. |
| `MEND_RNV_DEBUG_MODE` | `false` | If `true`, the server writes the full configuration to the DEBUG log. |

WARNING: `MEND_RNV_DEBUG_MODE=true` writes secrets as plain text to the log.

**Job logs.** The Renovate CLI writes one log file for each job:

| Variable | Default | Rule |
| --- | --- | --- |
| `MEND_RNV_LOG_HISTORY_DIR` | `/tmp/renovate` | File path `<dir>/<org>/<repo>/<YYYYMMDD_HHmmss>_<logContext>.log`, in local time. `logContext` has 10 random alphanumeric characters. |
| `MEND_RNV_LOG_HISTORY_S3` | Not set | `s3://bucket/dir1/dir2`. The service uses the standard AWS variables, for example `AWS_REGION`, `AWS_ENDPOINT_URL_S3`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`. |
| `MEND_RNV_S3_FORCE_PATH_STYLE` | `false` | Set `true` for MinIO and other endpoints that need path-style requests. |
| `MEND_RNV_LOG_HISTORY_TTL_DAYS` | `30` | Age limit of log files. |
| `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` | `0 0 * * *` | Cleanup schedule. `off` disables it (since `15.7.0`). |

The log directory must exist in the container, because the CLI writes the files. The Compose example recommends that you create the host directories before the start.

**Disk and file cleanup:**

| Variable | Default | Rule |
| --- | --- | --- |
| `MEND_RNV_WORKER_CLEANUP` | `off` | `off`, `always`, or a cron expression. |
| `MEND_RNV_WORKER_CLEANUP_DIRS` | See Section 6.3 | Comma-separated list. A value replaces the full default list. The cleanup deletes files that are newer than the start of the container. |
| `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` | `70` | Percentage. After each job, the service runs `df --output=source,pcent` and writes a warning for each device above the limit. The CE chart says that `0` disables the check. |
| `MEND_RNV_DISK_USAGE_FILTER` | `/dev/**` | Comma-separated globs or regular expressions for device paths. |

The configuration guide lists the two disk variables for the EE worker. The CE chart also passes them. (Inference: CE uses them, because CE also does the worker actions.)

**GitHub rate-limit monitoring.** Since `15.1.0`, `MEND_RNV_GITHUB_RATE_LIMIT_MONITORING_ENABLED=true` (default `false`) enables these steps:

1. At job dispatch, the server gets the GitHub `/rate_limit` response with the installation token. It does this only if the snapshot of the organization is absent or older than `MEND_RNV_GITHUB_RATE_LIMIT_STALE_AFTER` (default `10m`).
2. The server stores the snapshot for each organization.
3. If the core limit that remains is at or below `MEND_RNV_GITHUB_RATE_LIMIT_LOW_PERCENT` (default `10`), the server writes a warning.
4. A failed rate-limit request does not stop the dispatch.

Sources: renovate-ce-ee/docs/configuration-options.md:L225-L227, renovate-ce-ee/docs/configuration-options.md:L356-L395, renovate-ce-ee/docs/configuration-options.md:L399-L417, renovate-ce-ee/docs/configuration-options.md:L454-L499, renovate-ce-ee/docs/configuration-options.md:L532-L533, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L29-L31, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L41, renovate-ce-ee/examples/env/minio.env:L3-L13, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L175-L180, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L249-L253, `gh release view 15.1.0` and `15.7.0 -R mend/renovate-ce-ee`.

## 6.15 Read-only root file system

Since version `9.0.0`, the images support a read-only root file system, for example `readOnlyRootFilesystem` in Kubernetes. The guide gives the writable volumes for EE only:

- EE server: `/tmp`.
- EE worker: `/tmp` and `/opt/containerbase`.

The guide does not give the volumes for CE. (Inference: CE does the server and the worker actions. Thus, CE needs writable `/tmp` and `/opt/containerbase`.)

Package managers can write files to other paths. The guide suggests two fixes: a change in the CLI that sends the files to `/tmp/renovate`, or a selective volume, for example `/home/ubuntu/.some-manager`.

The CE chart mounts a volume only at `/tmp/renovate`. (Inference: for `readOnlyRootFilesystem: true`, add `extraVolumes` and `extraVolumeMounts` for `/tmp` and `/opt/containerbase`.)

Known problem: release `15.9.0` contained a custom Git build that broke read-only file systems. Release `15.10.0` removed that build.

Sources: renovate-ce-ee/docs/read-only-fs.md:L1-L30, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L353-L358, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L383-L387, `gh release view 15.9.0` and `15.10.0 -R mend/renovate-ce-ee`.

## 6.16 Resource needs and limits

| Item | Value |
| --- | --- |
| CPU and memory | Not documented. The CE chart sets `resources: {}`. |
| Disk | Not documented. The chart PVC default is `1Gi` if `cachePersistence.enabled=true`. |
| Image download | 741971635 bytes (default) or 3029006554 bytes (full), compressed, linux/amd64. |
| Parallel jobs | 1. |
| Server instances | 1 ("Server Limit: 1 server"). The chart sets `replicas: 1` and the `Recreate` strategy. |
| Repositories | "up to 10 repositories" with the unregistered key. "an unrestricted number of repositories" with a free registered key (Section 6.1). |
| Job run time | `MEND_RNV_WORKER_EXECUTION_TIMEOUT`, default 60 minutes. |
| Queue views | `/system/v1/jobs/queue` and `/system/v1/tasks/queue` return up to 100 entries. |
| Stop time | 60 seconds or more, so that the current job can complete. |

(Inference: the throughput of CE is the number of repositories that one sequential worker can process in the scheduler interval. Many repositories or long jobs make the queue grow. `mend_renovate_queue_size` and `mend_renovate_job_wait_time` show this.)

Sources: renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L276-L290, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L334, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L15-L21, renovate-ce-ee/docs/advanced.md:L39-L40, renovate-ce-ee/docs/advanced.md:L71-L72, renovate-ce-ee/docs/configuration-options.md:L49-L53, renovate-ce-ee/docs/configuration-options.md:L530, renovate-ce-ee/docs/openapi-community.yaml:L259, renovate-ce-ee/docs/openapi-community.yaml:L274, https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28).

## 6.17 Helm chart `mend-renovate-ce`

**Chart identity:**

| Field | Value |
| --- | --- |
| Name | `mend-renovate-ce` |
| `version` | `15.12.0` |
| `appVersion` | `15.12.0` |
| `apiVersion` | `v1` |
| Helm repository | `https://mend.github.io/renovate-ce-ee` (repository name in the guide: `mend-renovate-ce-ee`) |
| GitHub release tag | `mend-renovate-ce-15.12.0`, 2026-11-18T13:23:46Z |

NOTE: The CE chart version and the CE application version are the same number. The EE chart (`mend-renovate-enterprise-edition`) has its own number, `10.12.0`, for application version `15.12.0`.

**Rendered resources.** A local `helm template` (Helm `v4.3.1`) gave these objects:

| Object | Name (release `rnv`) | Condition |
| --- | --- | --- |
| `Secret` | `mend-renovate-ce` | If `renovate.existingSecret` is empty. Always with defaults. |
| `ConfigMap` | `rnv-mend-renovate-ce-config-js` | Always. Holds `config.js`. |
| `Service` | `rnv-mend-renovate-ce` | Always. Ports `80` (`http`) and `443` (`https`). |
| `Deployment` | `rnv-mend-renovate-ce` | Always. One replica, `Recreate`. |
| `Secret` | `mend-renovate-ce-npmrc` | If `renovate.npmrc` has a value and `renovate.npmrcExistingSecret` is empty. |
| `PersistentVolumeClaim` | `rnv-mend-renovate-ce-cache` | If `cachePersistence.enabled=true` and `cachePersistence.existingClaim` is empty. |
| `Ingress` | `rnv-mend-renovate-ce` | If `ingress.enabled=true`. |
| `ServiceAccount` | `mend-renovate-ce-sa` | If `serviceAccount.create=true`. |
| Extra objects | From `extraConfigMaps` | One document for each list entry. |

With default values, the Deployment sets only `MEND_RNV_SQLITE_FILE_PATH`, `LOG_LEVEL` and `LOG_FORMAT`. The image tag is `15.12.0-full`, because `image.useFull` is `true`. The pod gets the `config.js` mount and an `emptyDir` at `/tmp/renovate`. Probes use `GET /health` on the `http` port.

**Top-level values:**

| Key | Default | Function |
| --- | --- | --- |
| `image.repository` | `ghcr.io/mend/renovate-ce` | Image name. |
| `image.tag` | `15.12.0` | Image tag. |
| `image.useFull` | `true` | Adds `-full` to the tag. |
| `image.pullPolicy` | `IfNotPresent` | Pull policy. |
| `nameOverride`, `fullnameOverride` | `""` | Object names. |
| `renovate.*` | See the next table | Service configuration. |
| `postgresql.enabled` | `false` | If `false`, the service uses SQLite. |
| `postgresql.host`, `.port`, `.database`, `.user`, `.password` | empty | Set `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, and the Secret key `pgPassword`. |
| `postgresql.iamAuthEnabled` | `false` | Sets `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED=true` and removes `PGPASSWORD`. |
| `disableCacheVolume` | `false` | If `true`, no volume at `/tmp/renovate`. |
| `cachePersistence.enabled` | `false` | PVC for `/tmp/renovate`. It has precedence over `cacheInMemory`. |
| `cachePersistence.storageClass` | `""` | `-` gives `storageClassName: ""`. |
| `cachePersistence.accessModes` | `[ReadWriteOnce]` | PVC access modes. |
| `cachePersistence.size` | `1Gi` | PVC size. |
| `cachePersistence.existingClaim` | `""` | Use this PVC. |
| `cacheInMemory.enabled` | `false` | `emptyDir` with `medium: Memory`. |
| `service.type` | `ClusterIP` | Service type. |
| `service.ports.http`, `.https` | `80`, `443` | Service ports. |
| `service.annotations`, `service.labels` | `{}` | Service metadata. |
| `ingress.enabled` | `false` | Ingress object. |
| `ingress.ingressClassName`, `.annotations`, `.hosts`, `.tls` | not set, `{}`, `{}`, `[]` | `hosts` is a map from host to `paths`. A path without `port` uses the `http` port. |
| `serviceAccount.create`, `.existingName`, `.annotations` | `false`, empty, `{}` | ServiceAccount. A string value is also possible. |
| `resources` | `{}` | Container resources. |
| `annotations` | `{}` | Pod annotations. |
| `labels.deployment`, `labels.pods` | `{}` | Extra labels. |
| `nodeSelector`, `tolerations`, `affinity` | `{}`, `[]`, `{}` | Scheduling. |
| `podSecurityContext`, `containerSecurityContext` | `{}` | Security contexts. The comments show `runAsNonRoot`, `readOnlyRootFilesystem` and `drop: ALL`. |
| `initContainers` | `[]` | Init containers. |
| `imagePullSecrets` | `""` | One Secret name (a string, not a list). |
| `terminationGracePeriodSeconds` | `60` | Time for the current job to complete. |
| `livenessProbe` | `/health`, delay 2 s, period 10 s, timeout 1 s, 3 failures | Liveness probe. |
| `readinessProbe` | `/health`, period 10 s, timeout 1 s, 3 failures | Readiness probe. |
| `extraConfigMaps` | `[]` | Full ConfigMap documents. |
| `extraEnvFromConfigMaps`, `extraEnvFromSecrets` | `[]` | `envFrom` sources. |
| `extraVolumes`, `extraVolumeMounts` | `[]` | Extra volumes. |

**Values under `renovate`.** The table gives the environment variable that each key sets. "Secret" means that the chart writes the value to the chart Secret and reads it through `secretKeyRef`:

| Key | Default | Environment variable |
| --- | --- | --- |
| `extraEnvVars` | `[]` | Any list of `env` entries, first in the list. |
| `mendRnvAcceptTos` | empty | `MEND_RNV_ACCEPT_TOS` |
| `mendRnvLicenseKey` | empty | `MEND_RNV_LICENSE_KEY` (Secret, not optional) |
| `mendRnvPlatform` | empty | `MEND_RNV_PLATFORM` |
| `mendRnvEndpoint` | empty | `MEND_RNV_ENDPOINT` |
| `mendRnvGitlabPat` | empty | `MEND_RNV_GITLAB_PAT` (Secret) |
| `mendRnvGithubAppId` | empty | `MEND_RNV_GITHUB_APP_ID` (Secret) |
| `mendRnvGithubBotUserId` | empty | `MEND_RNV_GITHUB_BOT_USER_ID` |
| `mendRnvGithubAppKey` | empty | `MEND_RNV_GITHUB_APP_KEY` (Secret) |
| `mendRnvBitbucketUser` | empty | `MEND_RNV_BITBUCKET_USER` |
| `mendRnvBitbucketPat` | empty | `MEND_RNV_BITBUCKET_PAT` (Secret) |
| `mendRnvWebhookURL` | empty | `MEND_RNV_WEBHOOK_URL` |
| `mendRnvAdminToken` | empty | `MEND_RNV_ADMIN_TOKEN` (Secret) |
| `mendRnvSqliteFilePath` | `/tmp/renovate/renovate-ce.sqlite` | `MEND_RNV_SQLITE_FILE_PATH` |
| `mendRnvUserAgent` | empty | `MEND_RNV_USER_AGENT` (comment: default `mend-renovate`) |
| `mendRnvServerApiSecret` | empty | `MEND_RNV_SERVER_API_SECRET` (Secret, old variable name) |
| `mendRnvAdminApiEnabled` | empty | Deprecated. Fallback for `MEND_RNV_API_ENABLED`, `MEND_RNV_API_ENABLE_SYSTEM`, `MEND_RNV_API_ENABLE_JOBS`. |
| `mendRnvApiEnabled` | empty | `MEND_RNV_API_ENABLED` |
| `mendRnvSystemApiEnabled` | empty | `MEND_RNV_API_ENABLE_SYSTEM` |
| `mendRnvJobsApiEnabled` | empty | `MEND_RNV_API_ENABLE_JOBS` |
| `mendRnvReportingEnabled` | empty | Deprecated. Fallback for `MEND_RNV_API_ENABLE_REPORTING`. |
| `mendRnvReportingApiEnabled` | empty | `MEND_RNV_API_ENABLE_REPORTING` |
| `mendRnvWebhookSecret` | empty | `MEND_RNV_WEBHOOK_SECRET` (Secret) |
| `mendRnvWebhookSkipDisabledRepoJobs` | empty | `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` |
| `githubComToken` | empty | `GITHUB_COM_TOKEN` (Secret) |
| `pipIndexUrl` | empty | `PIP_INDEX_URL` (Secret) |
| `existingSecret` | empty | Use this Secret instead of the chart Secret. |
| `mendRnvCronJobSchedulerAll` | empty | `MEND_RNV_CRON_JOB_SCHEDULER_ALL` |
| `mendRnvCronAppSync` | empty | `MEND_RNV_CRON_APP_SYNC` |
| `mendRnvSyncOnStartup` | empty | `MEND_RNV_SYNC_ON_STARTUP` |
| `mendRnvSyncMode` | empty | `MEND_RNV_SYNC_MODE` |
| `mendRnvLogHistoryS3` | empty | `MEND_RNV_LOG_HISTORY_S3` |
| `mendRnvAutoDiscoverFilter` | empty | `MEND_RNV_AUTODISCOVER_FILTER` |
| `mendRnvEnqueueJobsOnStartup` | empty | `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` |
| `mendRnvLogHistoryDir` | empty | `MEND_RNV_LOG_HISTORY_DIR` (value not quoted) |
| `mendRnvLogHistoryTTLDays` | empty | `MEND_RNV_LOG_HISTORY_TTL_DAYS` |
| `mendRnvLogHistoryCleanupCron` | empty | `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` |
| `mendRnvDatabaseHistoryTTLDays` | empty | `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` |
| `mendRnvDatabaseHistoryCleanupCron` | empty | `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` |
| `mendRnvForksProcessing` | empty | `MEND_RENOVATE_FORKS_PROCESSING` (value not quoted) |
| `mendRnvWorkerExecutionTimeout` | empty | `MEND_RNV_WORKER_EXECUTION_TIMEOUT` |
| `mendRnvWorkerCleanup` | `off` | `MEND_RNV_WORKER_CLEANUP` |
| `mendRnvWorkerCleanupDirs` | empty | `MEND_RNV_WORKER_CLEANUP_DIRS` |
| `mendRnvDiskUsageWarnThreshold` | empty | `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` |
| `mendRnvDiskUsageFilter` | empty | `MEND_RNV_DISK_USAGE_FILTER` |
| `mendRnvWorkerNodeArgs` | empty | `RENOVATE_NODE_ARGS`, for example `--security-revert=CVE-2023-46809` |
| `mendRnvPrometheusMetricsEnabled` | empty | `MEND_RNV_PROMETHEUS_METRICS_ENABLED` (old variable name) |
| `mendRnvDisableGlobalAgent` | empty | `MEND_RNV_DISABLE_GLOBAL_AGENT` |
| `mendRnvEnableHttp2` | empty | `MEND_RNV_ENABLE_HTTP2` |
| `mendRnvHttpServerDisabled` | empty | `MEND_RNV_HTTP_SERVER_DISABLED` |
| `mendRnvServerHttpsConfig` | empty | `MEND_RNV_SERVER_HTTPS_CONFIG` (YAML to JSON) |
| `mendRnvServerHttpsConfigPath` | empty | `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` |
| `mendRnvServerRbacEnabled` | empty | `MEND_RNV_SERVER_RBAC_ENABLED` |
| `config` | `module.exports = { }` with comments | ConfigMap key `config.js`, mounted at `/usr/src/app/config.js`. |
| `npmrc` | not set | Secret key `.npmrc`, mounted at `/home/ubuntu/.npmrc`. |
| `npmrcExistingSecret` | empty | Use this Secret for `.npmrc`. See the chart behaviors below. |
| `noNodeTlsVerify` | `false` | If `true`: `NODE_TLS_REJECT_UNAUTHORIZED=0`. |
| `noGitTlsVerify` | `false` | If `true`: `GIT_SSL_NO_VERIFY=true`. |
| `renovateUserAgent` | empty | `RENOVATE_USER_AGENT` |
| `logLevel` | `info` | `LOG_LEVEL` |
| `logFormat` | `json` | `LOG_FORMAT` |

**Chart behaviors to know:**

- YAML 1.1 rules apply to values files. An unquoted `y` becomes the boolean `true`. The chart then renders `MEND_RNV_ACCEPT_TOS="true"`. The documented value is `y`. Write `mendRnvAcceptTos: "y"`, or use `--set renovate.mendRnvAcceptTos=y`.
- The default `mendRnvWorkerCleanup: off` is the boolean `false` in YAML. Thus, the chart does not render `MEND_RNV_WORKER_CLEANUP`. The service default (`off`) applies.
- `mendRnvForksProcessing` sets `MEND_RENOVATE_FORKS_PROCESSING` (`deployment.yaml:L306`). `configuration-options.md:L432` names the variable `MEND_RNV_FORK_PROCESSING`. The sources do not tell which name the service reads.
- The values comment for `existingSecret` lists 8 keys. The templates also read `mendRnvBitbucketPat`, `mendRnvAdminToken` and `pgPassword`. All keys except `mendRnvLicenseKey` use `optional: true`.
- The chart Secret has the name of the chart (`mend-renovate-ce`), not the release name. (Inference: two CE releases in one namespace conflict on this Secret.) The chart Secret also has no `metadata.namespace`.
- With `existingSecret` set, the chart adds `PGPASSWORD` from the key `pgPassword` (`optional: true`), also with SQLite. Only `postgresql.iamAuthEnabled=true` removes it.
- With only `renovate.npmrcExistingSecret` set, the chart adds the npmrc volume, but no volume mount. The mount at `/home/ubuntu/.npmrc` needs `renovate.npmrc` (`deployment.yaml:L378` against `L403`). A local `helm template` confirmed this. (Inference: the Secret in `npmrcExistingSecret` then has no effect.) To use it, add a mount of the volume `<release>-npmrc-volume` through `extraVolumeMounts`.
- The chart has no values for the service variables in this list. Use `renovate.extraEnvVars` or `extraEnvFromSecrets` for them:
  - `MEND_RNV_SERVER_PORT`, `MEND_RNV_SERVER_HTTPS_PORT`, `MEND_RNV_CLIENT_HTTPS_CONFIG`.
  - `MEND_RNV_GITHUB_PEM_FILE_PATH`, `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS`, the `MEND_RNV_GITHUB_RATE_LIMIT_*` variables.
  - `MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION`, `MEND_RNV_WEBHOOK_BASE_BRANCHES`, `MEND_RNV_WEBHOOK_BRANCH_PREFIXES`.
  - `MEND_RNV_API_SYSTEM_ALLOWED_USERS`, `MEND_RNV_API_RBAC_BYPASS_USERS`, `MEND_RNV_CACHE_TTL_OVERRIDES_MAP`.
  - `MEND_RNV_POSTGRES_SSL_PEM_PATH`, `MEND_RNV_S3_FORCE_PATH_STYLE`, `MEND_RNV_CRON_LIBYEARS_MV_REFRESH`.
  - `MEND_RNV_REQUEST_LOGGER_ENABLED`, `MEND_RNV_DEBUG_MODE`, `MEND_RNV_NODE_OPTIONS`.
- Ports. The template declares `containerPort` 8080 with the name `http` and 8443 with the name `https` (`deployment.yaml:L357-L363`). The Service maps port 80 to `http` and port 443 to `https` (`service.yaml:L20-L28`, `values.yaml:L300-L304`). The probes use `GET /health` on `http`. The chart sets no `MEND_RNV_SERVER_PORT` and no `PORT`. The image configuration declares only `3000/tcp` (Section 6.3). No chart file refers to port 3000.
- If `MEND_RNV_SERVER_PORT` changes, the container port `8080` and the probes do not change. You must change them through other values or a post-render step. (Inference from the fixed `containerPort: 8080` in the template.)
- `NOTES.txt` shows `helm upgrade ... renovate/mend-renovate`. This chart reference is not the repository name in the installation guide.

**Install.** The guide gives these steps:

1. Run `helm repo add mend-renovate-ce-ee https://mend.github.io/renovate-ce-ee`.
2. Run `helm repo update`.
3. Install the chart `mend-renovate-ce-ee/mend-renovate-ce` with your values.

The guide example sets `renovate.config` to a JSON token value. A real deployment also needs the ToS, the license key and the platform values.

The release workflow of the repository also pushes each chart version to the OCI registry, for example `oci://ghcr.io/mend/charts/mend-renovate-ce` with the tag `15.12.0`. The installation guide does not name this registry. Section 9.9.2 gives the details.

Sources: renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L1-L9, renovate-ce-ee/helm-charts/mend-renovate-ce/README.md:L5-L14, renovate-ce-ee/.github/workflows/main.yml:L30-L54, registry API `https://ghcr.io/v2/mend/charts/mend-renovate-ce/tags/list` (read 2026-11-28, spec/data/final-critic/oci-tags-mend-renovate-ce.json), renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L1-L424, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L1-L430, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/secret.yaml:L1-L62, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/_helpers.tpl:L37-L66, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/service.yaml:L1-L31, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/ingress.yaml:L1-L52, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/pvc.yaml:L1-L31, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/NOTES.txt:L1-L6, renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L2-L4, renovate-ce-ee/docs/installation-helm.md:L14-L29, `gh release list -R mend/renovate-ce-ee`, local `helm template` renders in spec/data/06-ce/ (2026-11-28).

## 6.18 Docker Compose deployment

The example file `docker-compose-renovate-community.yml` starts one CE container:

| Item | Value in the example |
| --- | --- |
| Image | `ghcr.io/mend/renovate-ce:15.12.0@sha256:e772a23e…` (pinned to the index digest) |
| Port | `80:8080`. The host port 80 receives API calls and webhooks. |
| Environment files | `mend-renovate.env` (license, ToS, API secret) and one platform file, for example `github.env`. Optional: server, core, PostgreSQL and MinIO files. |
| Environment | `LOG_LEVEL=debug`, `MEND_RNV_REQUEST_LOGGER_ENABLED=true`, `MEND_RNV_ADMIN_API_ENABLED=true`, `MEND_RNV_REPORTING_ENABLED=true`, `MEND_RNV_LOG_HISTORY_DIR=/logs`, `MEND_RNV_SQLITE_FILE_PATH=/db/renovate-db.sqlite`, `RENOVATE_REPOSITORY_CACHE` (empty) |
| Volumes | `/tmp/renovate/job-logs:/logs` and `/tmp/renovate/db:/db` |

CAUTION: `mend-renovate.env` contains the example API secret `abc123`. Change it before you expose the port.

**Documentation defects.** The example files and the documentation do not agree in these points:

- `examples/README.md:L17-L18` lists two CE Compose files, `docker-compose/renovate-ce-github.yml` and `docker-compose/renovate-ce-postgres.yml`. Neither file exists in the clone. The CE file in `examples/docker-compose/` is `docker-compose-renovate-community.yml`. The same table lists two EE files that do not exist (Section 7.20).
- The CE Compose file references `../env/bitbucket.env` (L20, as a comment). The repository contains `bitbucket-server.env`.
- `setup-for-github.md:L40` links the Docker Compose examples at `https://github.com/mend/renovate-cc-ee/tree/main/examples/`. The repository name in that link is `renovate-cc-ee`, not `renovate-ce-ee`.

Sources: renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L1-L45, renovate-ce-ee/examples/env/mend-renovate.env:L11-L13, renovate-ce-ee/examples/README.md:L13-L25, renovate-ce-ee/docs/setup-for-github.md:L40, file list of renovate-ce-ee/examples/ (`find examples -type f`, 2026-11-28).

## 6.19 Migration and updates

**From Mend Renovate On-Premises.** You can keep the same bot or App. Change the health check to `/health`. Rename the environment variables:

| On-Premises name | CE name |
| --- | --- |
| `ACCEPT_WHITESOURCE_TOS` | `MEND_RNV_ACCEPT_TOS` |
| `LICENSE_KEY` | `MEND_RNV_LICENSE_KEY` |
| `PORT` | `MEND_RNV_SERVER_PORT` |
| `RENOVATE_PLATFORM` | `MEND_RNV_PLATFORM` |
| `RENOVATE_ENDPOINT` | `MEND_RNV_ENDPOINT` |
| `SCHEDULER_CRON` | `MEND_RNV_CRON_JOB_SCHEDULER` (later `MEND_RNV_CRON_JOB_SCHEDULER_ALL`) |
| `WEBHOOK_SECRET` | `MEND_RNV_WEBHOOK_SECRET` |
| `GITHUB_APP_ID` | `MEND_RNV_GITHUB_APP_ID` |
| `GITHUB_APP_KEY` | `MEND_RNV_GITHUB_APP_KEY` |
| `RENOVATE_TOKEN` (GitLab) | `MEND_RNV_GITLAB_PAT` |

**From the Renovate OSS CLI.** Mend gives no migration guide from the CLI to CE. (Not documented.) The documented differences that a migration must handle are:

- CE replaces the external `cron` job with its scheduler.
- CE ignores the CLI option `autodiscover`. Move the CLI `autodiscoverFilter` value to `MEND_RNV_AUTODISCOVER_FILTER`.
- On GitHub, CE needs a GitHub App, not a PAT.
- Global CLI options go to `/usr/src/app/config.js` or to `RENOVATE_*` variables.
- The platform credentials go to `MEND_RNV_*` variables. (Inference from the On-Premises table: `RENOVATE_TOKEN` and `RENOVATE_PLATFORM` are not the CE inputs.)

**Renamed CE variables.** The documentation gives backward compatibility for `MEND_RNV_ADMIN_API_ENABLED` and `MEND_RNV_PROMETHEUS_METRICS_ENABLED`. Both charts still set `MEND_RNV_SERVER_API_SECRET`. The CE chart still sets `MEND_RNV_PROMETHEUS_METRICS_ENABLED`. The EE chart sets the new name `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS`:

| Old name | New name |
| --- | --- |
| `MEND_RNV_ADMIN_API_ENABLED` | `MEND_RNV_API_ENABLED` (plus the group variables) |
| `MEND_RNV_SERVER_API_SECRET` | `MEND_RNV_API_SERVER_SECRET` |
| `MEND_RNV_PROMETHEUS_METRICS_ENABLED` | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` |
| `MEND_RNV_CRON_JOB_SCHEDULER` | `MEND_RNV_CRON_JOB_SCHEDULER_ALL` (deprecated from v7.3.0) |
| `RENOVATE_X_REPO_CACHE_FORCE_LOCAL` | `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` (since `14.0.0`) |

**Version policy and releases.** CE uses SemVer and its own release schedule. New CLI minor versions come only in a CE minor version. One CE release usually contains many CLI releases. For the version rules, see Section 9.9.1. For the cadence, see Section 9.9.3. For the map from CE version to bundled CLI version, see Section 9.9.4.

The sources do not agree on the cadence. `docs/overview.md:L99` says: "The release cadence of Mend Renovate is not fixed". The OSS documentation says "every 2 weeks" (`running.md:L98`). The `15.3.0` notes give no CLI version. (Inference: `15.3.0` kept `44.11.4`, because `15.4.0` updates "from `44.11.4`".) Mend recommends that you skip `15.9.0` and use `15.10.0`.

The `15.12.0` notes announce `16.0.0` as the next planned release, a major version. The notes link it to the Renovate CLI v45 pre-announcement.

**Update procedure.** Mend recommends that you use Renovate to update the CE image version in your Compose file. (Inference: the chart has `strategy: Recreate`. Thus, an update stops the old pod before the new pod starts. The current job gets `terminationGracePeriodSeconds` to complete.)

Sources: renovate-ce-ee/docs/migrating-to-renovate-ce.md:L1-L42, renovate-ce-ee/docs/configuration-options.md:L193-L199, renovate-ce-ee/docs/configuration-options.md:L305-L308, renovate-ce-ee/docs/configuration-options.md:L330-L334, renovate-ce-ee/docs/configuration-options.md:L542-L544, renovate-ce-ee/docs/api.md:L43, renovate-ce-ee/docs/overview.md:L77-L103, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L257-L268, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L317-L321, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L108, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L188, renovate/docs/usage/getting-started/running.md:L98, `gh release view <tag> -R mend/renovate-ce-ee` for tags `15.3.0`, `15.4.0`, `15.9.0` and `15.12.0` (accessed 2026-11-28).

## 6.20 Limits of CE compared with EE

Section 9.2 gives the full capability matrix, and Section 7 gives the EE details. The sources give these main limits of CE:

- One container does the server and the worker actions. CE has a limit of one server and runs one job at a time (Section 6.2).
- CE has only the `MEND_RNV_CRON_JOB_SCHEDULER_ALL` scheduler, hourly by default (Section 6.7).
- CE does not include Merge Confidence Workflows (`MEND_RNV_MC_TOKEN`) or the Mend.io helpdesk support.
- CE has no web UI, no worker queues, no Kafka events, no package APIs and no Mend Remediate integration.
- The CE OpenAPI file has no LibYears, dashboard or pulls endpoints (Section 6.9).
- CE has no server and worker version check (`MEND_RNV_VERSION_CHECK_INTERVAL` is EE only).
- The OSS documentation lists Smart Merge Control as an EE premium feature. It does not list it for CE.

CE has RBAC on the API: GitHub since `11.0.0`, Bitbucket Data Center since `12.0.0`. For the conflict about the Reporting APIs in CE, see Section 6.9.

Sources: renovate-ce-ee/docs/configuration-options.md:L3-L4, renovate-ce-ee/docs/configuration-options.md:L57-L70, renovate-ce-ee/docs/configuration-options.md:L213, renovate-ce-ee/docs/configuration-options.md:L315-L352, renovate-ce-ee/docs/configuration-options.md:L419, renovate-ce-ee/docs/overview.md:L72-L75, renovate-ce-ee/docs/advanced.md:L71-L74, renovate-ce-ee/docs/high-server-availability.md:L9-L10, renovate-ce-ee/docs/web-ui.md:L36-L41, renovate-ce-ee/docs/worker-queues.md:L11, renovate-ce-ee/docs/events.md:L3, renovate-ce-ee/docs/events.md:L26, renovate-ce-ee/docs/package-api.md:L13, renovate-ce-ee/docs/remediate.md:L8, renovate-ce-ee/docs/rbac.md:L13-L18, renovate-ce-ee/docs/openapi-community.yaml, renovate-ce-ee/docs/openapi-enterprise.yaml, renovate/docs/usage/getting-started/running.md:L101-L105, https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28).

## 6.21 Security controls and defaults

This subsection collects the security controls of CE and of the server that CE and EE share. Each row gives the default and the subsection that specifies the control. Sections 7.3, 7.8 and 7.9 give the EE additions. Section 5.14 gives the threat model of the Renovate CLI.

| Control | Default or rule in the sources | Action | Section |
| --- | --- | --- | --- |
| API groups | The server enables no API by default. Each API group needs its own variable. | Enable only the groups that you use. | 6.9 |
| API secret | `MEND_RNV_API_SERVER_SECRET` is necessary if an API is enabled. The CE chart value `mendRnvServerApiSecret` is empty. The EE chart value is `abc123`. The example file `mend-renovate.env` sets `MEND_RNV_SERVER_API_SECRET=abc123`, with the old variable name. | Set a long random secret. Do not use `abc123`. | 6.9, 6.18, 7.3 |
| API exposure | The documentation recommends that you do not expose the API endpoint to the internet. The API can show the names of private repositories. | Keep `/api` and `/system` inside your network. (Inference: the platform must reach only `/webhook`.) | 6.9 |
| Metrics | `GET /metrics` needs no authentication. It returns HTTP 404 if the metrics are disabled. | Keep `/metrics` inside your network. (Inference.) | 6.11 |
| Webhook secret | `MEND_RNV_WEBHOOK_SECRET` defaults to `renovate`. | Set your own secret on the server and in the platform webhook. | 6.5, 6.8 |
| Webhook signatures | `MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` defaults to `false`. With `true`, attackers can send false webhook events. Release `15.12.0` fixed the signature check. | Keep the default `false`. | 6.8 |
| Access control for users | RBAC needs `MEND_RNV_SERVER_RBAC_ENABLED=true`. It works on GitHub and Bitbucket Data Center. GitLab must use the server API secret. | (Inference.) Give users their platform tokens, not the server API secret. | 6.9, 7.8 |
| TLS | HTTPS starts only if `MEND_RNV_SERVER_HTTPS_CONFIG` or `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` has a value. The HTTPS port default is `8443`. `MEND_RNV_HTTP_SERVER_DISABLED=true` rejects non-secure requests. | — | 6.12 |
| Debug log | `MEND_RNV_DEBUG_MODE` defaults to `false`. With `true`, the server writes secrets as plain text to the log. | Keep the default `false`. | 6.14 |
| Request log | `MEND_RNV_REQUEST_LOGGER_ENABLED` defaults to `false`. The Compose example sets `true` and `LOG_LEVEL=debug`. | — | 6.14, 6.18 |
| Process user | The image runs as uid `12021`. | — | 6.2 |
| Pod security in the CE chart | `podSecurityContext` and `containerSecurityContext` are `{}`. The template does not set `automountServiceAccountToken`. The EE chart sets `runAsNonRoot`, the `RuntimeDefault` seccomp profile, drop `ALL` and `automountServiceAccountToken: false`. | Set the two security contexts in the CE values. | 6.17, 9.5.4 |
| Read-only root file system | The images support it since `9.0.0`. The only writable volume of the CE chart is at `/tmp/renovate`. The chart also mounts the file `config.js` from a ConfigMap. | Add writable volumes for `/tmp` and `/opt/containerbase`. | 6.15 |
| Credentials in the chart | Without `renovate.existingSecret`, the chart writes the license key, the platform credentials, the webhook secret, the API secret and `pgPassword` to the Secret `mend-renovate-ce`. | Use `renovate.existingSecret` for your own Secret. | 6.17 |
| Outbound call at start | On GitHub, the server calls `https://api.github.com/users/{appName}[bot]` one time at start. This endpoint needs no authentication. | Set `MEND_RNV_GITHUB_BOT_USER_ID` to stop the call. | 6.5 |
| Bot permissions | The GitHub App needs the permissions in Section 6.5. A Bitbucket Data Center bot with Admin or System admin access runs on all repositories. | Give the bot only the documented permissions. | 6.5 |
| Repository content | (Inference.) The worker runs the Renovate CLI for each job. Thus, the threat model of the CLI also applies to CE and EE, for example to `allowedCommands`. | Apply the controls of Section 5.14. | 5.14, 6.13 |

The repository `mend/renovate-ce-ee` has no `SECURITY.md` file. The sources do not document a hardening guide, a vulnerability disclosure process or a CVE policy for the Mend images. (Not documented.) Releases `15.9.0` and `15.10.0` were out-of-band security releases (Section 9.9.3).

Sources: renovate-ce-ee/docs/api.md:L17-L28, renovate-ce-ee/docs/overview.md:L124, renovate-ce-ee/docs/configuration-options.md:L113-L114, renovate-ce-ee/docs/configuration-options.md:L154-L156, renovate-ce-ee/docs/configuration-options.md:L195, renovate-ce-ee/docs/configuration-options.md:L225-L227, renovate-ce-ee/docs/configuration-options.md:L237-L243, renovate-ce-ee/docs/tls.md:L75-L78, renovate-ce-ee/docs/rbac.md:L11-L18, renovate-ce-ee/docs/openapi-community.yaml:L43-L68, renovate-ce-ee/docs/read-only-fs.md:L3-L9, renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L42, renovate-ce-ee/examples/env/mend-renovate.env:L13, renovate-ce-ee/examples/docker-compose/docker-compose-renovate-community.yml:L29-L31, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L66, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L348-L353, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/secret.yaml:L18-L62, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L37-L52, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L374-L387, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L141, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L340-L354, `gh release view 15.12.0 -R mend/renovate-ce-ee` ("preserve raw request bodies for signature verification"), `gh release view 15.9.0` and `15.10.0 -R mend/renovate-ce-ee` (titles "Out-of-band security release"), file list of renovate-ce-ee at `e0b0aba1cf7c` (`find . -type f`, 2026-11-28), image configuration of `ghcr.io/mend/renovate-ce:15.12.0` (`User` `12021`).

---

[Contents](README.md) | Previous: [Section 5](05-self-hosted-operation.md) | Next: [Section 7](07-mend-renovate-ee.md)
