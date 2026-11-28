# 7. Mend Renovate Enterprise Edition

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 6](06-mend-renovate-ce.md) | Next: [Section 8](08-mend-renovate-cloud.md)

This section specifies Mend Renovate Self-hosted Enterprise Edition (Renovate EE). Renovate EE is the commercial, self-hosted edition of Renovate from Mend.io. The Server, Worker and Web UI software is proprietary. The public repository `mend/renovate-ce-ee` does not contain it.

Thus, this section uses only public sources. These are the documentation, the two OpenAPI files, the GraphQL schemas, the Helm chart, the examples, the release notes and the image metadata. The text marks each statement that the sources do not support directly with "(Inference.)". Section 6 specifies Community Edition (CE). Section 9 compares all editions. Appendix C lists all Server and Worker environment variables.

In this section, "Server", "Worker" and "Web UI" are the names of the three Renovate EE components. A "Kubernetes node" is a computer in a cluster.

## 7.1 Identity, versions and artifacts

The table gives the identity of the version that this section specifies.

| Item | Value |
| --- | --- |
| Product name | Mend Renovate Self-hosted Enterprise Edition (Renovate EE) |
| Application version | `15.12.0`, published 2026-11-18T13:38:47Z |
| Bundled Renovate CLI | `44.249.1` (release notes; `MEND_RNV_RENOVATE_VERSION` in the Server image) |
| Helm chart name | `mend-renovate-enterprise-edition` |
| Helm chart version | `10.12.0`, with `appVersion` `15.12.0` |
| Helm chart release tag | `mend-renovate-enterprise-edition-10.12.0`, published 2026-11-18T13:23:48Z |
| Helm repository | `https://mend.github.io/renovate-ce-ee` |
| Server image | `ghcr.io/mend/renovate-ee-server` |
| Worker image | `ghcr.io/mend/renovate-ee-worker`, tags `15.12.0` ("Slim") and `15.12.0-full` ("Full") |
| Web UI image | `ghcr.io/mend/renovate-web-server` |
| Supported platforms | GitHub.com, GitHub Enterprise Server, GitLab Cloud, GitLab Enterprise Edition, Bitbucket Data Center |
| Next planned version | `16.0.0` (major), as given in the 15.12.0 release notes |

NOTE: The EE chart version (`10.12.0`) is not the same as the application version (`15.12.0`). The CE chart `mend-renovate-ce` has version `15.12.0`.

Mend Renovate Self-hosted uses SemVer. A major version is only for changes that are not backward compatible. A minor version has features and fixes that can be unstable. A patch version has only fixes that make the product more stable. A Renovate CLI minor version comes only in a Mend minor version. Mend has no fixed release cadence.

The image metadata below comes from the registry API (manifest and configuration JSON only, no layers). The "amd64 digest" and "arm64 digest" columns are the platform manifests in the image index. Each index also has two attestation manifests.

| Image and tag | Index digest | amd64 digest | arm64 digest |
| --- | --- | --- | --- |
| `renovate-ee-server:15.12.0` | `sha256:64ae7ac98d4dfbea86a0fb81fa531b26068e55a6e815e6870a3a166faaa4e3dc` | `sha256:37dad2ceb5ef00c00d5fbbc883571525394b5e8031fb32f02d2c9662447f61fc` | `sha256:9dca6b2ea34b219fd90711713cfcf7a7c442c3cad48c9b3889958b15cb9f1c04` |
| `renovate-ee-worker:15.12.0` | `sha256:4a8af388554115b01cc92ceac7f4ad6af0a3c8ba7b15e6918b18fe8642418db6` | `sha256:c8df4ec92909ccc086e104fd68fe28b41e45949d74b8f7aa5a36dbb51035e7f4` | `sha256:ea3e0aee858e5d76415b82e40506396c9a3001fb3d57550f2cb4ced04eaa9713` |
| `renovate-ee-worker:15.12.0-full` | `sha256:759d68317123aebd98db4407f0a7be3f26df2b85a762cadf67d2cacbda3cf08c` | `sha256:a9fb0d10913e63086ebc97cbf0c9b02f956362aea4add02a57cdb899016dc89a` | `sha256:9d391e9a3e829f0061b6cdfd671f4086cde3aceafa37092f5516dda5cfaa5719` |
| `renovate-web-server:15.12.0` | `sha256:258196d47d248dffe6d4c0b2129669b91d774ac95b837dd0a40d2607015b2f33` | `sha256:356e6fb9ee86c00ac9e9e2dc88df4fc029fab8b4ac2ddb3e55efc8b6f8ce11a7` | `sha256:c5f3accef784f2b1074c67377b9f07e7ce21f8203017865768984a5a84170d16` |

The configuration JSON of the amd64 manifests gives these runtime facts:

| Image | `User` | `Entrypoint` and `Cmd` | `WorkingDir` | Layers (compressed) | Notable environment |
| --- | --- | --- | --- | --- | --- |
| Server | `12021` | `docker-entrypoint.sh` `./node_opts_exec.sh node src/enterprise-server.js` | `/usr/src/mend` | 14 layers, 370.3 MB | `NODE_VERSION=24.22.3`, `MEND_RNV_RENOVATE_VERSION=44.249.1`, `MEND_RNV_POSTGRES_MIGRATIONS_DIR`, `MEND_RNV_SQLITE_MIGRATIONS_DIR` |
| Worker Slim | `12021` | `/usr/local/sbin/renovate-entrypoint.sh` `/usr/src/mend/node_opts_exec.sh node_default /usr/src/mend/src/enterprise-worker.js` | `/usr/src/app` | 24 layers, 741.2 MB | `MEND_RNV_WORKER_CLEANUP_DIRS=/tmp/renovate/cache, /tmp/renovate/repos, /home/ubuntu`, `RENOVATE_X_EXEC_GPID_HANDLE=true` |
| Worker Full | `12021` | Same as Worker Slim | `/usr/src/app` | 58 layers, 3028.2 MB | Same as Slim, and `RENOVATE_BINARY_SOURCE=global` |
| Web UI | `1000` | `/usr/local/bin/websrv` | `/home/nonroot` | 14 layers, 20.3 MB | `SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt` |

The label `org.opencontainers.image.description` of all four images is "This Docker image contains proprietary software from Mend.io.". The Server and Worker configurations declare `ExposedPorts` `3000/tcp`. The Server listens on port `8080` by default (`MEND_RNV_SERVER_PORT`). The Web UI configuration declares `8080/tcp`.

The Slim Worker image has `git` `2.56.1` and `jq` `1.8.2`. It installs other tools at run time (`binarySource=install`). The Full Worker image has 36 preinstalled tools, for example `node` `24.22.3`, `python` `3.14.10`, `golang` `1.27.4` and `helm` `4.3.2`. Section 4.10 specifies tool installation.

CAUTION: The chart default `image.version` values pin the amd64 platform digest, not the index digest. The Docker Compose example pins the index digests. A Worker pool on arm64 Kubernetes nodes with the chart default image gets the amd64 image and cannot start it. (Inference.) Set `image.version` to a tag, or to the tag and the index digest, for arm64 pools.

Sources: `renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L2-L4`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L89`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L431`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L693`, `renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L3`, `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml:L18`, `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml:L60`, `renovate-ce-ee/docs/README.md`, `renovate-ce-ee/docs/overview.md:L66-L95`, `renovate-ce-ee/helm-charts/mend-renovate-ee/README.md`; GitHub release `15.12.0` of `mend/renovate-ce-ee` (`gh release view`, accessed 2026-11-28); registry API manifests and configuration blobs at `https://ghcr.io/v2/mend/renovate-ee-server/`, `https://ghcr.io/v2/mend/renovate-ee-worker/` and `https://ghcr.io/v2/mend/renovate-web-server/` (accessed 2026-11-28).

## 7.2 Architecture and components

**Purpose.** Renovate EE replaces a `cron` job that runs the Renovate CLI. It adds a stateful priority job queue, an embedded job scheduler, a webhook listener and administration APIs. Renovate EE separates the Server role and the Worker role into different containers. Each role scales separately. CE runs both roles in one container.

```mermaid
flowchart LR
  SCM["SCM platform<br/>GitHub, GitLab, Bitbucket DC"]
  LB["Load balancer<br/>Service, Ingress or nginx"]
  subgraph SRV["Server pool: renovate-ee-server"]
    P["Primary Server<br/>webhooks, APIs, cron jobs"]
    S2["Other Servers<br/>webhooks, APIs"]
  end
  DB[("PostgreSQL<br/>SQLite allows 1 Server")]
  subgraph WRK["Worker pools: renovate-ee-worker"]
    W1["Pool for queue main"]
    W2["Pool for queue arm64"]
  end
  WEB["Web UI<br/>renovate-web-server"]
  LOGS[("Job logs<br/>directory or S3")]
  K[["Kafka topic"]]
  SCM -- webhooks --> LB
  LB --> P
  LB --> S2
  P --- DB
  S2 --- DB
  W1 -- "jobs, shared secret" --> LB
  W2 -- "jobs, shared secret" --> LB
  W1 -- "Renovate CLI" --> SCM
  W1 --> LOGS
  W1 -.-> K
  WEB -- "backend secret" --> LB
```

The components have these roles:

| Component | Role | Inputs | Outputs |
| --- | --- | --- | --- |
| Server | Receives webhooks on `/webhook`. Serves the APIs. Keeps the job queue and the lists of organizations and repositories. The primary Server runs the cron jobs. | SCM webhooks, API calls, Worker calls, the database | Jobs for Workers, API responses, Prometheus metrics |
| Worker | A wrapper around the Renovate CLI. It gets the job with the highest priority and runs the Renovate CLI for that repository. | Jobs from the Server, `RENOVATE_*` variables, `/usr/src/app/config.js` | Branches and pull requests on the SCM, job logs, Kafka messages, package index data |
| Web UI | A separate web application for users. It calls the Server APIs. | Browser requests, the Server API | HTML pages |
| Database | PostgreSQL for more than one Server. SQLite for one Server. | Server writes | Server reads |
| Job log store | A directory (`MEND_RNV_LOG_HISTORY_DIR`) or an S3 location (`MEND_RNV_LOG_HISTORY_S3`) | Renovate CLI logs | Logs for the job log APIs and the Web UI |
| Kafka | Optional event sink | Worker messages | Topic records |

The Worker and the Renovate CLI are different processes. The documentation tells you to configure `NODE_OPTIONS` for "the wrapper" and "the wrapped Renovate CLI" separately. Worker metrics do not include the runtime metrics of the Renovate CLI process.

You configure the Renovate CLI on the Worker. Use `RENOVATE_*` environment variables or a `config.js` file at `/usr/src/app/config.js`. The Renovate CLI option `autodiscover` is disabled at the client level. The Server filters repositories with `MEND_RNV_AUTODISCOVER_FILTER`.

**State.** These parts of Renovate EE keep state:

| Part | State | Lifetime |
| --- | --- | --- |
| Database | Job queue, task queue, organizations, repositories, history tables, primary Server allocation, worker queue definitions and assignments, report data, package index | SQLite: the data does not survive a restart if `MEND_RNV_SQLITE_FILE_PATH` is not on a persistent volume. PostgreSQL: persistent. |
| Job log store | One log file for each job | `MEND_RNV_LOG_HISTORY_TTL_DAYS` (default `30`) |
| Worker file system | Renovate cache and clones under `/tmp/renovate`, tools under `/opt/containerbase`, files under `/home/ubuntu` | Until `MEND_RNV_WORKER_CLEANUP` deletes them, or until the container stops |
| Web UI | Sessions; the theme choice in the browser Local Storage | Session lifetime: `MEND_RNV_SESSION_AGE_OVERRIDE` (default `0`, disabled). The sources do not document the session store. |

The SQLite example in the documentation shows the tables `job_queue`, `migrations`, `org`, `repo` and `task_queue`. The documentation also names the tables `job_queue_history` and `task_queue_history`. The sources do not give the database location of the other state in the table. (Inference.)

For a read-only root file system (since version 9.0.0), the Server needs a writable `/tmp`. The Worker needs writable `/tmp` and `/opt/containerbase`.

Sources: `renovate-ce-ee/docs/overview.md:L7-L62`, `renovate-ce-ee/docs/advanced.md:L1-L76`, `renovate-ce-ee/docs/configuration-options.md:L1-L7`, `renovate-ce-ee/docs/configuration-options.md:L249-L273`, `renovate-ce-ee/docs/configuration-options.md:L305-L311`, `renovate-ce-ee/docs/configuration-options.md:L392-L393`, `renovate-ce-ee/docs/configuration-options.md:L542-L546`, `renovate-ce-ee/docs/tls.md:L288-L298`, `renovate-ce-ee/docs/prometheus-metrics.md:L3-L9`, `renovate-ce-ee/docs/web-ui.md:L36`, `renovate-ce-ee/docs/web-ui.md:L132`, `renovate-ce-ee/docs/web-ui.md:L191`, `renovate-ce-ee/docs/read-only-fs.md`, `renovate-ce-ee/docs/high-server-availability.md:L24-L29`.

## 7.3 Server and Worker communication

**Behavior.** The sources give this order of events for one Worker:

1. The Worker reads `MEND_RNV_SERVER_HOSTNAME`, for example `http://rnv-ee-server:8080`.
2. The Worker sends its requests to that URL with the shared secret.
3. The Server compares the version of the Worker with its own version. If the versions are different, the Server writes `Mismatching versions of Server XXX and Worker YYY`.
4. The Server sends the header `Renovate-EE-Version` in each API response.
5. The Worker asks for the next job. The Server gives the job with the highest priority from the queues that the Worker can consume (see Section 7.5).
6. The Worker runs the Renovate CLI for the repository. `MEND_RNV_WORKER_EXECUTION_TIMEOUT` limits the run (default `60` minutes).
7. After each job, the Worker runs `df --output=source,pcent`. It logs a warning for each device that matches `MEND_RNV_DISK_USAGE_FILTER` (default `/dev/**`) and is above `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` (default `70`).
8. If `MEND_RNV_WORKER_CLEANUP=always`, the Worker deletes new files in the cleanup directories after the job.
9. If the job queue is empty, the worker loop waits for one second and tries again.
10. If `MEND_RNV_SINGLE_JOB_WORKER=true`, the Worker makes exactly one attempt to get and run a job. Then it shuts down.

The sources do not document the internal API between the Worker and the Server. The Enterprise OpenAPI file defines a query parameter `DequeueQueues` (`queue`, repeated, "If omitted, dequeue considers all queues."). No public path uses it. (Inference: the Worker sends its queue list with this parameter.)

The chart also renders `MEND_RNV_EXIT_INACTIVE_COUNT` from `renovateWorker.mendRnvExitInactiveCount`. The chart comment gives the default "0" (off). The sources do not document the behavior.

**Shared secret.** The Server and all Workers must use the same secret:

| Container | Variable | Rule |
| --- | --- | --- |
| Server | `MEND_RNV_API_SERVER_SECRET` | Necessary on the EE Server. The old name is `MEND_RNV_SERVER_API_SECRET`. |
| Worker | `MEND_RNV_SERVER_API_SECRET` | "Set to same as Server". Mandatory. |
| Web UI | `MEND_RNV_BACKEND_SECRET` | The Server API secret. |
| Helm chart | `MEND_RNV_SERVER_API_SECRET` on the Server and the Worker | From Secret key `mendRnvServerApiSecret`. |

The Server accepts the secret as `Authorization: Bearer <secret>` or as `Authorization: <secret>`.

The other mandatory Worker variables are `MEND_RNV_ACCEPT_TOS` and `MEND_RNV_LICENSE_KEY`. They must have the same values as on the Server.

WARNING: The chart default for `renovateServer.mendRnvServerApiSecret` is `abc123`. The example file `mend-renovate.env` also uses `abc123`. This secret gives full access to the System APIs. Always replace it.

**TLS between Worker and Server.** The Server HTTPS listener is the same as in CE. Section 6.12 specifies `MEND_RNV_SERVER_HTTPS_PORT` (default `8443`), `MEND_RNV_HTTP_SERVER_DISABLED`, `ServerHttpsConfig` and all keys of `ClientHttpsOptions`. On EE, the Worker is the HTTPS client of the Server. Configure the Worker with these variables:

| Variable | Rule |
| --- | --- |
| `MEND_RNV_SERVER_HOSTNAME` | Use `https` and the HTTPS port, for example `https://rnv-ee-server:8443`. |
| `MEND_RNV_CLIENT_HTTPS_CONFIG` | JSON `ClientHttpsOptions`. It has precedence over the `_PATH` variable. |
| `MEND_RNV_CLIENT_HTTPS_CONFIG_PATH` | Path of a JSON file with `ClientHttpsOptions`. |

The Worker needs `ca` if the Server uses a self-signed certificate. For mutual TLS, the Server sets `requestCert=true` and `rejectUnauthorized=true`. Then the Worker needs `key` and `cert`, or `pfx`.

CAUTION: A `ca` value replaces the default Mozilla CA list of Node.js. The Worker can then fail to connect to public servers.

The example `examples/tls/` contains `tls_server_config.json` (`baseConfig` with `key`, `cert`, `minVersion` `TLSv1.2`, `maxVersion` `TLSv1.3`) and `tls_worker_config.json` (`ca` only). Its `README.md` gives a script (`cert_create.sh`). The script makes a local CA with a 4096-bit key, a 2048-bit server key and certificates for 1000 days.

On EE, `MEND_RNV_NODE_OPTIONS` applies only to the Worker wrapper. `NODE_OPTIONS` applies to the wrapper and the Renovate CLI. `RENOVATE_NODE_OPTIONS` applies only to the Renovate CLI.

**Chart behavior.** The chart sets `MEND_RNV_SERVER_HOSTNAME` on each Worker to `http://<fullname>-svc-server`. If the Worker has `mendRnvClientHttpsConfig` or `mendRnvClientHttpsConfigPath`, the value is `https://<fullname>-svc-server:<service.ports.https>` (default `443`). The Service maps port `443` to container port `8443`. The chart does not compare this choice with the Server HTTPS settings. The Web UI uses the Server HTTPS settings to select its scheme.

**Failure modes.**

- A wrong secret on a Worker: the Server rejects the calls (HTTP `401` or `403`). (Inference.)
- A Server and Workers at different versions: the Server logs INFO, then WARN, then ERROR. The escalation period is `MEND_RNV_VERSION_CHECK_INTERVAL` (default `60` minutes). The escalation resets if no mismatch occurs in one interval.
- A `MEND_RNV_WORKER_CLEANUP` value that is not `off`, `always` or a valid cron: the service shuts down.

Sources: `renovate-ce-ee/docs/configuration-options.md:L195`, `renovate-ce-ee/docs/configuration-options.md:L399-L430`, `renovate-ce-ee/docs/configuration-options.md:L516-L540`, `renovate-ce-ee/docs/advanced.md:L34-L40`, `renovate-ce-ee/docs/tls.md:L16-L300`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L1902-L1918`, `renovate-ce-ee/examples/tls/README.md`, `renovate-ce-ee/examples/tls/tls_server_config.json`, `renovate-ce-ee/examples/tls/tls_worker_config.json`, `renovate-ce-ee/examples/env/mend-renovate.env:L13`, `renovate-ce-ee/examples/env/renovate-worker-config.env`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L141`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L492-L493`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L99-L113`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L142-L145`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-svc.yaml`.

## 7.4 Job scheduling and job priorities

**Schedulers.** Renovate EE has four job schedulers. They select repositories by their Renovate status. CE has only `MEND_RNV_CRON_JOB_SCHEDULER_ALL`, with an hourly default.

| Variable | EE default | Repositories that it enqueues | Job reason and metric queue type |
| --- | --- | --- | --- |
| `MEND_RNV_CRON_JOB_SCHEDULER_HOT` | `0 * * * *` (hourly) | Status `new` or `activated` | `schedule-hot` |
| `MEND_RNV_CRON_JOB_SCHEDULER_COLD` | `10 0 * * *` (daily) | Status `onboarded`, `onboarding` or `failed` | `schedule-cold` |
| `MEND_RNV_CRON_JOB_SCHEDULER_CAPPED` | `20 0 * * 0` (weekly) | Status `resource-limit` or `timeout` | `schedule-capped` |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | `30 0 1 * *` (monthly) | All enabled repositories, not `disabled` (see the NOTE) | `schedule-all` |

The `JobReason` enum and the metrics page use the four names in the last column. The sources do not map them to the schedulers. (Inference from the names.)

An `activated` repository onboarded and accepted one or more Renovate pull requests. The example file gives the values `off`, `always` and a cron expression for the schedulers. The variable `MEND_RNV_CRON_JOB_SCHEDULER` is deprecated from v7.3.0. For EE, the documentation tells you to use `MEND_RNV_CRON_JOB_SCHEDULER_HOT`, and HOT overrides the deprecated variable. The metric queue type `requested` contains the jobs from webhooks and API calls. (Inference.)

NOTE: The sources do not agree about `disabled` repositories and `MEND_RNV_CRON_JOB_SCHEDULER_ALL`. `configuration-options.md` L323 and L349-L351 say that it does not run on `disabled` repositories. The webhook note at L176 of the same file says that it adds jobs for all repositories "including `disabled` ones". The documentation does not tell which statement is correct. Section 6.7 gives the same conflict for the CE scheduler.

The `RepositoryStatus` enum in the OpenAPI file has the values `activated`, `disabled`, `onboarded`, `onboarding`, `unknown`, `failed`, `resource-limit` and `timeout`. The value `new` is not in this enum.

**Other cron jobs of the Server.** The repository sync ("App Sync", `MEND_RNV_CRON_APP_SYNC`, default `0 0,4,8,12,16,20 * * *`), the log cleanup and the database history cleanup are the same as in CE. Section 6.7 specifies them. On EE, only the primary Server runs the repository sync, the job schedule and the log cleanup (see Section 7.6). The LibYears refresh (`MEND_RNV_CRON_LIBYEARS_MV_REFRESH`) is for EE-only endpoints. Its default is `20 * * * *` in `api.md` and in the OpenAPI file, but `50 * * * *` in the EE chart comment.

**Time zone.** The documentation does not give the time zone of the EE cron schedules. The `Env` of the Server image `15.12.0` sets no `TZ` variable. (Inference: as in CE, the Server uses the image default zone, UTC unless `TZ` or `/etc/localtime` sets another zone.) Section 6.7 gives the same gap for CE. For the time zone of the repository `schedule` option, see Section 2.18.

**Priorities.** Each job has a reason. A higher number has a higher priority. (Inference, see Section 6.7.) Section 6.7 gives the priority excerpt of `advanced.md` (`hourly` 10 to `api-request` 130). (Inference: the same values apply to EE, because `advanced.md` names no edition.)

NOTE: The text next to this excerpt (`advanced.md` L65) says that `onboarding-update` (100) has the highest priority. In the excerpt, `dependency-dashboard` (110), `rebase-request` (120) and `api-request` (130) have higher numbers.

**Queue rules.** The database allows one queue entry for each repository at a time. If a job with a higher priority reason arrives for a queued repository, the Server raises the priority of the queue entry.

**Startup behavior.**

| Variable | Default | Values | Rule for more than one Server |
| --- | --- | --- | --- |
| `MEND_RNV_SYNC_ON_STARTUP` | `true` | `true`, `false` | Set `false`. |
| `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` | `discovered` | `enabled`, `discovered`, `disabled` | Set `disabled`. |

**Webhooks.** Section 6.8 specifies the webhook handler. The EE Server uses the same rules. `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` (default `minimal`) limits webhook jobs for `disabled` repositories.

Sources: `renovate-ce-ee/docs/configuration-options.md:L168-L178`, `renovate-ce-ee/docs/configuration-options.md:L275-L354`, `renovate-ce-ee/docs/configuration-options.md:L385-L395`, `renovate-ce-ee/docs/advanced.md:L25-L67`, `renovate-ce-ee/docs/api.md:L44`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L33`, `renovate-ce-ee/docs/high-server-availability.md:L22`, `renovate-ce-ee/docs/prometheus-metrics.md:L25-L52`, `renovate-ce-ee/docs/openapi-enterprise.yaml` (schemas `RepositoryStatus` and `JobReason`), `renovate-ce-ee/examples/env/renovate-server-config.env:L50-L54`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L211-L269`, configuration JSON of `ghcr.io/mend/renovate-ee-server:15.12.0` (linux/amd64, `Env` without `TZ`, registry API read 2026-11-28, `spec/data/07-ee/images/server-config.json`).

## 7.5 Worker queues

**Purpose.** Worker queues send the jobs of selected organizations or repositories to dedicated Worker pools. Examples are pools for arm64 Kubernetes nodes or for large repositories. Worker queues are an Enterprise-only feature. They came in version 14.1.0, with the related metrics.

**Routing.** The Server selects the queue of a job in this order:

1. The repository queue assignment.
2. The organization queue assignment.
3. The default queue `main`.

```mermaid
flowchart TD
  J["Job for a repository"] --> R{"Repository queue<br/>assignment?"}
  R -- yes --> QR["Repository queue<br/>(can be main)"]
  R -- no --> O{"Organization queue<br/>assignment?"}
  O -- yes --> QO["Organization queue"]
  O -- no --> QM["main"]
  QR --> W{"A Worker lists the queue<br/>or all?"}
  QO --> W
  QM --> W
  W -- yes --> RUN["A Worker takes the job"]
  W -- no --> WAIT["The job waits"]
```

Queue isolation needs both sides. The Server assignment selects the queue of a job. The Worker variable `MEND_RNV_WORKER_QUEUES` selects the queues that a Worker can consume.

**Queue names.**

| Rule | Value |
| --- | --- |
| Pattern | `^[a-z0-9_-]{1,64}$` |
| Reserved names | `main`, `all`, `null`. The API rejects them for create, update and delete. |
| Repository assignment | Accepts a named queue or `main`. `main` is an explicit assignment, not a clear operation. It rejects `all` and `null`. |
| Organization assignment | Accepts only a named queue. It rejects `main`, `all` and `null`. |
| New queue | `locked=true` by default. |
| Delete | Only if `locked=false`. Otherwise HTTP `409`. |

**API.** The worker queue API is part of the System API. The Server needs `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_SYSTEM=true` and `MEND_RNV_API_SERVER_SECRET`. All endpoints accept the Server API secret or a token of a user in `MEND_RNV_API_SYSTEM_ALLOWED_USERS`.

| Method and path | Request | Success | Errors |
| --- | --- | --- | --- |
| `POST /system/v1/queues` | `{"name", "description"}`; `name` required | `201`, header `Location: /system/v1/queues/<name>` | `400`, `401`, `403`, `409`, `500` |
| `GET /system/v1/queues` | Optional repeated `name` query filter | `200`, array of `WorkerQueue` | `400`, `401`, `403`, `500` |
| `PATCH /system/v1/queues/{queueName}` | `{"description", "locked"}`, one or more keys | `204` | `400`, `401`, `403`, `404`, `500` |
| `DELETE /system/v1/queues/{queueName}` | none | `204` | `400`, `401`, `403`, `404`, `409`, `500` |
| `PATCH /system/v1/orgs/{org}/queue` | `{"queue": "<name>"}` | `204` | `400`, `401`, `403`, `404`, `500` |
| `DELETE /system/v1/orgs/{org}/queue` | none | `204`, also if no assignment existed | `400`, `401`, `403`, `404`, `500` |
| `PATCH /system/v1/repos/{orgRepo}/queue` | `{"queue": "<name>"}` or `{"queue": "main"}` | `204` | `400`, `401`, `403`, `404`, `500` |
| `DELETE /system/v1/repos/{orgRepo}/queue` | none | `204`, also if no assignment existed | `400`, `401`, `403`, `404`, `500` |

`WorkerQueue` has the fields `name`, `description`, `locked` and `jobs` (`pending` and `running` counts). An empty `description` in a `PATCH` request clears the description.

These Reporting and Jobs objects show the effective queue:

| Schema | Field | Rule |
| --- | --- | --- |
| `OrgMeta` | `queueName` | Organization assignment, then `main`. |
| `RepositoryInfo`, `RepositoryStats` | `queueName` | Repository assignment, then organization assignment, then `main`. |
| `JobReport` | `queueName` | For a `pending` job: the effective queue. For a `running` or completed job: the queue at dequeue time. |

**Worker configuration.** `MEND_RNV_WORKER_QUEUES` has the default `main`. It accepts one name or a comma-separated list, for example `main,arm,x86`. The value `all` is a wildcard for all queues. If `all` is in the list, the Worker consumes all queues.

**Helm pools.** Each entry in `renovateWorker.pools` renders one Worker Deployment. Each pool sets `mendRnvWorkerQueues`. Section 7.17 gives the merge rules.

**Metrics.** If `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS=true` on the Server, `/metrics` has these gauges:

| Metric | Labels | Meaning |
| --- | --- | --- |
| `mend_renovate_worker_queue_size` | `queue`, `schedule`, `status` (`pending` or `running`) | Number of jobs |
| `mend_renovate_worker_queue_max_wait` | `queue`, `schedule` | Age in seconds of the oldest job with status `pending` |

`GET /metrics` has `security: []` in the OpenAPI file. It needs no authentication. Section 6.11 gives the other metrics of the Server.

The chart `values.yaml` has two KEDA examples in comments. A `ScaledObject` scales the Deployment `<fullname>-worker-arm64` from 0 to 5 replicas. Its query is `sum(mend_renovate_worker_queue_size{queue="arm64",status="pending"})` with threshold `10`. A `ScaledJob` runs single-job Workers for the queue `scaled`.

**Failure modes.**

- No Worker consumes a queue: jobs in that queue wait. `mend_renovate_worker_queue_max_wait` grows. (Inference.)
- A request with a reserved name or a name that does not match the pattern: HTTP `400`.
- A delete of a locked queue: HTTP `409`.
- The sources do not document the result for jobs in a deleted queue.

Sources: `renovate-ce-ee/docs/worker-queues.md`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L407-L721`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L2344-L2463` (queue schemas), `renovate-ce-ee/docs/prometheus-metrics.md:L89-L139`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L59-L84`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L45-L84`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L498-L500`; GitHub release `14.1.0` of `mend/renovate-ce-ee` (accessed 2026-11-28).

## 7.6 Scaling and high availability

**Server high availability.** More than one Server is an Enterprise-only feature. All Servers process webhooks and API calls. One Server is the primary Server. Only the primary Server runs the system cron jobs: repository sync, job scheduling and log cleanup.

The Servers share one network database. The only network database is PostgreSQL. SQLite allows only one Server replica.

**Primary selection.** The documentation gives these steps:

1. At startup, each Server checks the database for a primary Server.
2. If there is no primary Server, the Server makes itself the primary Server. It writes this to the database.
3. Each Server repeats the primary check every 30 seconds. This gives a faster failover.
4. The container log shows which Server has the primary role.

The sources do not document the lease, the lock or the timeout of the primary role. A non-primary Server can omit some fields in `GET /system/v1/status`.

**Load balancer.** A GitHub App sends webhooks to one URL. Thus, more than one Server needs a load balancer. In Kubernetes, the Service `<fullname>-svc-server` spreads the traffic. The Docker Compose example uses nginx on port `4000` with `proxy_pass http://rnv-ee-server:8080`. With more than one Server, point the Workers and the webhooks to the load balancer.

CAUTION: If more than one Server runs the repository sync or enqueues jobs at startup, the behavior is unpredictable. Set `MEND_RNV_SYNC_ON_STARTUP=false` and `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP=disabled` for more than one Server.

**Worker scale.** Workers scale separately from the Servers. These methods are available:

| Method | Configuration | Notes |
| --- | --- | --- |
| Fixed replicas | `renovateWorker.replicas` or `renovateWorker.pools[].replicas` | Each Worker runs one job at a time. (Inference from the worker loop.) |
| Docker Compose | `docker-compose ... up --scale rnv-ee-server=3 --scale rnv-ee-worker=4 -d --no-recreate` | Specify both counts. An unspecified service goes back to its original count. |
| KEDA `ScaledObject` | `extraDeploy`, target a pool Deployment | Scale on `mend_renovate_worker_queue_size`. |
| KEDA `ScaledJob` | `extraDeploy`, pool with `createDeployment: false` and `mendRnvSingleJobWorker: true` | One job for each Kubernetes Job. `restartPolicy` `Never`. |

`MEND_RNV_SINGLE_JOB_WORKER` is for KEDA. It is not for standard Docker pods.

**Graceful stop.** The documentation gives this rule for the Mend Renovate server: if it gets SIGINT, the worker tries to finish its current job before it stops. The documentation recommends a stop timeout of 60 seconds or more. The chart sets `terminationGracePeriodSeconds: 60` for the Server and the Worker. The sources do not document the Worker behavior on SIGTERM. A job can run up to `MEND_RNV_WORKER_EXECUTION_TIMEOUT` (60 minutes). Thus, a pod stop can end a long job. (Inference.)

**Chart limits for availability.** The chart has these properties:

- All Deployments (Server, Worker, Web UI) use `strategy: Recreate`. Kubernetes stops all old pods before it starts new pods. Each chart update thus stops the service for a short time. (Inference.)
- The chart has no PodDisruptionBudget, HorizontalPodAutoscaler, NetworkPolicy, ServiceMonitor or StatefulSet.
- The chart sets no default affinity or topology spread for Server replicas.
- With `dataPersistence.enabled=true`, the Server and all Workers mount the same PVC `<fullname>-data` at `/tmp/renovate`. The default access mode is `ReadWriteOnce`. Pods on different Kubernetes nodes cannot share such a volume. (Inference.)
- With the default `emptyDir`, each pod has its own `/tmp/renovate`. Kubernetes deletes the SQLite file `/tmp/renovate/renovate-ee.sqlite` together with the pod.

**Edition difference.** CE is monolithic. One CE container has one worker. Thus, it processes one job at a time.

Sources: `renovate-ce-ee/docs/high-server-availability.md`, `renovate-ce-ee/docs/configuration-options.md:L275-L303`, `renovate-ce-ee/docs/configuration-options.md:L534`, `renovate-ce-ee/docs/advanced.md:L34-L76`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L289-L314`, `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml:L4-L11`, `renovate-ce-ee/examples/docker-compose/docker-compose-nginx.yml`, `renovate-ce-ee/examples/conf/nginx.conf`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L92-L93`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L21-L22`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L372-L396`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/worker-deployment.yaml:L60-L61`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L269-L279`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/pvc.yaml`.

## 7.7 Data stores

**PostgreSQL.** Only the Server connects to the database. The Worker does not need database variables. The variables (`MEND_RNV_DATA_HANDLER_TYPE=postgresql`, `MEND_RNV_POSTGRES_SSL_PEM_PATH` and `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`) are the same as in CE. Section 6.4 specifies them. On EE, more than one Server needs PostgreSQL (see Section 7.6).

The size of the database depends on the number of installed repositories. The Server image contains migration directories for PostgreSQL and SQLite (`MEND_RNV_POSTGRES_MIGRATIONS_DIR`, `MEND_RNV_SQLITE_MIGRATIONS_DIR`). The sources do not document the migration method.

**Amazon RDS IAM authentication.** This feature came in version 15.5.0. It applies to the CE container and to the EE Server. Both charts have the value `postgresql.iamAuthEnabled`. The Server gets a short-lived token for each new connection. Thus, you store and rotate no database password. These rules apply:

1. Enable IAM database authentication on the RDS instance.
2. Create the database user. Grant it the `rds_iam` role and the Server privileges.
3. Attach an `rds-db:connect` policy to the IAM role of the Server workload. The resource is `arn:aws:rds-db:<region>:<account-id>:dbuser:<db-resource-id>/<database-user>`. Use the DB resource ID (`db-XXXXXXXXXXXX`), not the instance identifier.
4. Mount the public RDS CA bundle from `https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem`. Set `MEND_RNV_POSTGRES_SSL_PEM_PATH` to it.
5. Set `PGHOST` to the real RDS endpoint. A Route 53 record or another DNS alias does not work, because the endpoint is part of the signed token.
6. Set `AWS_REGION` if the environment does not give the region.

The AWS SDK gets credentials from its default credential provider chain. Examples are an EKS IAM role for service accounts (IRSA), an ECS task role and an EC2 instance profile.

| Condition | Result |
| --- | --- |
| `PGPASSWORD` has a value and `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED=true` | The Server does not start. |
| Chart `postgresql.iamAuthEnabled: true` | The chart renders `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED=true` and no `PGPASSWORD`, also if `postgresql.password` has a value. |
| `PGPASSWORD` comes through `extraEnvVars` or `extraEnvFromSecrets`, with IAM authentication enabled | The Server does not start. |

The chart has no value for `MEND_RNV_POSTGRES_SSL_PEM_PATH`. The EE chart example of the IAM page sets it with `renovateServer.extraEnvVars` to `/certs/rds-ca.pem`. It mounts the CA bundle from a ConfigMap at `/certs`. It sets `renovateServer.serviceAccount.annotations` `eks.amazonaws.com/role-arn`.

**Job log store.** The variables, the file path format and the retention are the same as in CE. Section 6.14 specifies them. These rules are specific to EE:

- The Renovate CLI on the Worker writes the job logs. Thus, the log directory (`MEND_RNV_LOG_HISTORY_DIR`, default `/tmp/renovate`) must exist in the Worker container.
- The documentation recommends an external volume for the log history of all Workers.
- For the S3 store (`MEND_RNV_LOG_HISTORY_S3`), configure the S3 and AWS variables on the Server and on the Worker. The bucket must exist.
- The sources do not document a cleanup of old S3 log objects. `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` cleans only the directory.

**History tables.** `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` (default `120`) controls `job_queue_history` and `task_queue_history`. Section 6.4 specifies the cleanup.

Sources: `renovate-ce-ee/docs/configure-postgres-db.md`, `renovate-ce-ee/docs/configure-postgres-db-aws-iam-auth.md`, `renovate-ce-ee/docs/configuration-options.md:L356-L395`, `renovate-ce-ee/docs/configuration-options.md:L501-L514`, `renovate-ce-ee/examples/env/minio.env`, `renovate-ce-ee/examples/env/postgres-db.env`, `renovate-ce-ee/examples/docker-compose/docker-compose-minio-s3.yml`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L162-L186`; GitHub release `15.5.0` of `mend/renovate-ce-ee` (accessed 2026-11-28); Server image configuration `ghcr.io/mend/renovate-ee-server@sha256:37dad2ceb5ef00c00d5fbbc883571525394b5e8031fb32f02d2c9662447f61fc` (accessed 2026-11-28).

## 7.8 API authentication and role-based access control

**Purpose.** Role-based access control (RBAC) lets each user call the APIs with a platform token, not with the shared Server API secret. The Server checks the access of the user on the platform. It then allows or rejects the request. RBAC is available in CE and in EE.

**Configuration.** Set `MEND_RNV_SERVER_RBAC_ENABLED=true` on the Server. The chart value is `renovateServer.mendRnvServerRbacEnabled`.

| Platform | `MEND_RNV_PLATFORM` | RBAC since |
| --- | --- | --- |
| GitHub (Cloud or Enterprise Server) | `github` | CE 11.0.0, EE 5.0.0 |
| Bitbucket Data Center | `bitbucket-server` | CE 12.0.0, EE 6.0.0 |
| GitLab | `gitlab` | Not supported |

The table copies the version numbers of `rbac.md`. EE chart 5.0.0 and server 11.0.0 came out on 2025-07-30. EE chart 6.0.0 and server 12.0.0 came out on 2025-11-03. (Inference: the EE numbers in `rbac.md` are chart versions. The server version is 11.0.0 or 12.0.0 for both editions.) Section 9.2 gives the same note.

**Security schemes.** The Enterprise OpenAPI file defines five schemes:

| Scheme | Token | Scope |
| --- | --- | --- |
| `serverApiSecret` | The Server API secret | All APIs |
| `systemApiAllowedUser` | A platform token of a user in `MEND_RNV_API_SYSTEM_ALLOWED_USERS` | All System APIs, as with the secret |
| `rbacBypassUser` | A platform token of a user in `MEND_RNV_API_RBAC_BYPASS_USERS` | `repo:write` and `org:write` on all organizations and repositories |
| `githubRoleBasedAccessControl` | GitHub PAT, fine-grained or classic | RBAC scopes |
| `bitbucketRoleBasedAccessControl` | Bitbucket Data Center HTTP token | RBAC scopes |

RBAC tokens work only on the `API` and `Reporting` APIs, and on the `Jobs` API under the `/api` prefix. RBAC scopes never give access to the System APIs.

**Scope mapping.** The Server takes the highest permission that the user has on the repository and on the organization. If an endpoint lists more than one scope, one of them is sufficient.

| Platform | SCM access | RBAC scope |
| --- | --- | --- |
| GitHub repository | no access | `none` |
| GitHub repository | `pull`, `triage` | `repo:read` |
| GitHub repository | `push`, `maintain`, `admin` | `repo:write` |
| GitHub organization | not a member, or outside collaborator | `none` |
| GitHub organization | `member`, `billing_manager` | `org:read` |
| GitHub organization | `admin` (organization owner) | `org:write` |
| Bitbucket repository | none | `none` |
| Bitbucket repository | `REPO_READ` | `repo:read` |
| Bitbucket repository | `REPO_WRITE`, `REPO_ADMIN` | `repo:write` |
| Bitbucket project | not a member | `none` |
| Bitbucket project | `PROJECT_READ` | `org:read` |
| Bitbucket project | `PROJECT_WRITE`, `PROJECT_ADMIN` | `org:write` |

The table follows `rbac.md`. The OpenAPI scope text puts `Triage` under `repo:write`. Section 7.20 lists this conflict.

GitHub public repositories and internal repositories of the same enterprise also give `repo:read`. For a request about more than one Bitbucket repository, Bitbucket returns the lowest permission of all repositories.

The Server uses these platform APIs: the GitHub "Get repository permissions for a user" API, the GitHub "List organization memberships for the authenticated user" API, and the Bitbucket "Search for repositories" and "Search for projects" APIs.

**Tokens.**

| Token | Permissions |
| --- | --- |
| GitHub fine-grained PAT (recommended) | Organization `Members`: `Read-only`. Repository `Metadata`: `Read-only`. One resource owner for each token. |
| GitHub classic PAT | Scopes `repo` and `read:org`. This token has implied write access. |
| Bitbucket Data Center HTTP token | `Project read` and `Repository Write`. The token itself must have write access for `repo:write` APIs. |

A GitHub outside collaborator cannot create a fine-grained PAT for the repository. Use a classic PAT in this case. Mend does not test other token types, for example OAuth App tokens. Thus, Mend does not support them.

**Allowlists.** Both lists are comma-separated user names. The match is exact and case-sensitive. The Server resolves the user name from the platform token. GitLab cannot resolve a user name from a token. Thus, GitLab deployments must use the Server API secret.

| Variable | Needs RBAC | Effect | Empty list (default) |
| --- | --- | --- | --- |
| `MEND_RNV_API_SYSTEM_ALLOWED_USERS` | No | Full access to all System APIs | Only the secret works on System APIs. |
| `MEND_RNV_API_RBAC_BYPASS_USERS` | Yes | `repo:write` and `org:write` everywhere, also in the Web UI. No System API access. | See the NOTE. |

NOTE: The sources do not agree about an empty bypass list. `configuration-options.md` L220 says that only the Server API secret can then access these routes. The OpenAPI scheme `rbacBypassUser` says that a token of a user who is not in the list goes to the normal RBAC resolution.

The bypass list came in version 15.1.0. With RBAC disabled, a bypass token gets HTTP `403`.

**Cache.**

| Cache namespace | Default | Content |
| --- | --- | --- |
| `rbac` | 5 minutes | Scopes of a user |
| `rbac-identity` | 8 hours | User name of a token |

Change a cache time with `MEND_RNV_CACHE_TTL_OVERRIDES_MAP`, for example `rbac=15m`. A removal from an allowlist has an immediate effect. But the Server resolves a known token again only after the `rbac-identity` entry expires.

**Chart gap.** The chart has no values for `MEND_RNV_API_SYSTEM_ALLOWED_USERS`, `MEND_RNV_API_RBAC_BYPASS_USERS` or `MEND_RNV_CACHE_TTL_OVERRIDES_MAP`. Use `renovateServer.extraEnvVars`.

CAUTION: Do not expose the API endpoint to the internet. It can show the names of private repositories.

Sources: `renovate-ce-ee/docs/rbac.md`, `renovate-ce-ee/docs/configuration-options.md:L193-L223`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L10-L20` (tag `System`), `renovate-ce-ee/docs/openapi-enterprise.yaml:L1554-L1703` (security schemes), `renovate-ce-ee/docs/overview.md:L124`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L306-L313`; GitHub release `15.1.0` of `mend/renovate-ce-ee` (accessed 2026-11-28); `gh release list -R mend/renovate-ce-ee --limit 200` (EE chart 5.0.0 and server 11.0.0 on 2025-07-30, EE chart 6.0.0 and server 12.0.0 on 2025-11-03; `spec/data/07-ee/releases.jsonl`).

## 7.9 Web UI

**Purpose.** The Web UI is an Enterprise-only web application for the deployment. It shows the organizations, repositories, jobs and job logs that a user can access on the platform. It came in version 13.6.0. It is generally available since Self-Hosted 14.8.0 (Enterprise charts 9.6.0).

**Functions.**

| Function | Notes |
| --- | --- |
| Sign-in | "Sign in with GitHub" in GitHub mode |
| Organization list | On GitLab, an organization is the full group path of a repository, for example `infrastructure/renovate`. The list shows all organizations. |
| Repository list | Shows the "installed at" date and a link to the platform. |
| Job history | Job ID, status, reason, time added and time completed. A `Run job` button creates a job. |
| Job log | Highlighted JSON context, download, `Collapse all`, a minimum log level. |
| `Dependency Dashboard` tab | A user selects entries and clicks `Create/Rebase`. Since 14.7.0. Available on all supported platforms. |
| Dark and light mode | The browser Local Storage keeps the choice. |
| Renovate CLI documentation | The Web UI shows the documentation of the installed Renovate version (14.8.0 release notes). |

**Authentication modes.**

| Platform | Native platform mode | `noauth` mode |
| --- | --- | --- |
| GitHub | Yes, `MEND_RNV_PLATFORM=github` | Yes, `MEND_RNV_PLATFORM=noauth` |
| GitLab | No | Yes |
| Bitbucket Data Center | No | Yes |

In native mode, the Web UI uses a GitHub OAuth sign-in. Then it shows only what the user can access, as RBAC calculates it. The Web UI depends on the RBAC function. The documentation does not say that the Server needs `MEND_RNV_SERVER_RBAC_ENABLED=true` for the Web UI. (Inference: enable RBAC on the Server for native mode.)

In `noauth` mode, the Web UI has no authentication. All users have the access of the Server API secret. There are no authorization checks.

WARNING: In `noauth` mode, anyone who can reach the Web UI sees all organizations, repositories and job logs. Limit access with an IP allowlist, a VPN or an authentication proxy, for example oauth2-proxy. Set `MEND_RNV_UI_ENABLE_RUN_JOB=false` to remove the `Run job` action.

**Configuration.** These variables are necessary:

| Variable | Value |
| --- | --- |
| `MEND_RNV_ACCEPT_TOS` | `y` |
| `MEND_RNV_LICENSE_KEY` | An Enterprise license key. The Web UI does not start without it. |
| `MEND_RNV_BACKEND_ADDR` | Server URL. The Web UI backend calls it. CORS is not necessary. |
| `MEND_RNV_BACKEND_SECRET` | The Server API secret |
| `MEND_RNV_PLATFORM` | `github` or `noauth`. Do not set `noauth` on the Server or the Worker. |

For `MEND_RNV_PLATFORM=github`:

| Variable | Rule |
| --- | --- |
| `MEND_RNV_GITHUB_CLIENT_ID` | The Client ID of the GitHub App, not the App ID. |
| `MEND_RNV_GITHUB_CLIENT_SECRET` | A client secret of the GitHub App. It is not the App private key. |
| `MEND_RNV_GITHUB_REDIRECT_URI` | Necessary if the GitHub App has more than one callback URL. The path is `/oauth/github/callback`. The Web UI uses only one redirect URI. |
| `MEND_RNV_ENDPOINT` | Optional. Set it for GitHub Enterprise Server. Format `scheme://host[:port][/path]`. |
| `MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS` | Optional, `true` or `false`. For a GitHub instance that does not allow unauthenticated avatar access. Since 15.0.0. |

For `MEND_RNV_PLATFORM=noauth`, `MEND_RNV_ENDPOINT` is optional. It is the SCM web URL for links.

Appendix C lists the optional variables of the Web UI with their defaults. These are the most important:

- `MEND_RNV_HTTPS_ENABLED` (default `false`). With `true`, `MEND_RNV_CERT_FILE` and `MEND_RNV_KEY_FILE` are necessary.
- `MEND_RNV_LISTEN_ADDR` (default `:8080`) and `MEND_RNV_CLIENT_CA_CERT` (a PEM CA file for the backend connection).
- `MEND_RNV_SESSION_AGE_OVERRIDE` (default `0`, disabled), `MEND_RNV_PAGE_SIZE` (default `20`) and `MEND_RNV_UI_ENABLE_RUN_JOB` (default `true`).
- `MEND_RNV_CSP_FORM_ACTION`, `MEND_RNV_CSP_CONNECT_SRC` and `MEND_RNV_CSP_IMG_SRC`. The effective defaults are `'self'`, `'self'` and `'self' data: https:`.
- `LOG_LEVEL` (default `INFO`; `DEBUG`, `INFO`, `WARN` or `ERROR`).

**Chart.** `renovateWeb.enabled: true` renders the Deployment `<fullname>-web` and the Service `<fullname>-svc-web` (ports `80` and `443`). The probes are `/readyz` and `/livez` on the port `ee-web` (`8080`). If `renovateWeb.mendRnvBackendAddr` is empty, the chart uses `http://<fullname>-svc-server`. With Server HTTPS settings, it uses `https://<fullname>-svc-server:443`. If `renovateWeb.mendRnvBackendSecret` is empty, the chart uses the Server API secret.

**Failure modes.**

- The chart Ingress routes only to `<fullname>-svc-server`. The chart has no Ingress for the Web UI. Create your own route.
- If `renovateWeb.mendRnvPlatform` is empty, the chart copies `renovateServer.mendRnvPlatform`. For GitLab, it renders `gitlab`. For Bitbucket Data Center, it renders `bitbucket-server`. The Web UI does not support these values. Set `renovateWeb.mendRnvPlatform: noauth` explicitly for GitLab and Bitbucket Data Center.
- With Remediate (`mendRnvActivationKey` or `mendRnvRemediateMode`), the template fails if `renovateWeb.mendRnvPlatform` is empty.
- With `mendRnvHttpsEnabled: true`, the template fails if `mendRnvCertFile` or `mendRnvKeyFile` is empty.

Sources: `renovate-ce-ee/docs/web-ui.md`, `renovate-ce-ee/docs/setup-for-github.md:L48-L57`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L688-L880`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/web-deployment.yaml:L82-L172`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/web-svc.yaml`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/ingress.yaml:L41-L43`; GitHub releases `13.6.0`, `14.7.0`, `14.8.0` and `15.0.0` of `mend/renovate-ce-ee` (accessed 2026-11-28).

## 7.10 API surface and Enterprise-only endpoints

**API switches.** The Server enables no API by default. Each API type needs its own variables. No single variable enables all APIs.

| API type | OpenAPI tag | Server variables |
| --- | --- | --- |
| Public APIs | `API` | `MEND_RNV_API_ENABLED=true` |
| System APIs | `System` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_SYSTEM=true` |
| Jobs APIs | `Jobs` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_JOBS=true` |
| `Reporting` APIs | `Reporting` | `MEND_RNV_API_ENABLED=true`, `MEND_RNV_API_ENABLE_REPORTING=true` |
| Package APIs (beta) | `Packages API (Beta)` | The Reporting variables and `MEND_RNV_API_BETA_PACKAGES_ENABLED=true`. System endpoints also need `MEND_RNV_API_ENABLE_SYSTEM=true`. |
| Prometheus metrics | none | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS=true` |

**Method.** Two scripts compared the paths and methods of `openapi-enterprise.yaml` and `openapi-community.yaml`. Both scripts read the files as YAML text and gave the same counts. The Enterprise file has 35 operations. The Community file has 17 operations. All 17 Community operations are also in the Enterprise file. Thus, 18 operations are Enterprise-only. The Enterprise file also marks each of them with the tag `Enterprise-Only`. Section 6.9 specifies the 17 shared operations, their authentication and `GET /metrics`. Section 9 gives the edition comparison.

The table lists the 18 Enterprise-only operations. In the table, "secret" is `serverApiSecret`, "System allowlist" is `systemApiAllowedUser` and "bypass user" is `rbacBypassUser`. The "Tags" column gives all tags of the operation in the order of the file. All 18 operations have the tag `Enterprise-Only`. No operation that is in both files has this tag. "Line" is the line of the path in `openapi-enterprise.yaml`.

| Method | Path | Tags | Authentication | Operation | Line |
| --- | --- | --- | --- | --- | --- |
| `POST` | `/system/v1beta1/packages/graphql` | `System`, `Reporting`, `Enterprise-Only`, `Packages API (Beta)` | secret, System allowlist | `systemPackagesGraphql` | L228 |
| `POST` | `/system/v1beta1/packages/{datasource}/{packageName}/jobs` | `System`, `Reporting`, `Enterprise-Only`, `Packages API (Beta)` | secret, System allowlist | `enqueueSystemPackageJobs` | L256 |
| `GET` | `/system/v1/queues` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `listWorkerQueues` | L407 |
| `POST` | `/system/v1/queues` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `createWorkerQueue` | L407 |
| `PATCH` | `/system/v1/queues/{queueName}` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `updateWorkerQueue` | L484 |
| `DELETE` | `/system/v1/queues/{queueName}` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `deleteWorkerQueue` | L484 |
| `PATCH` | `/system/v1/orgs/{org}/queue` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `assignOrgQueue` | L551 |
| `DELETE` | `/system/v1/orgs/{org}/queue` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `clearOrgQueue` | L551 |
| `PATCH` | `/system/v1/repos/{orgRepo}/queue` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `assignRepoQueue` | L634 |
| `DELETE` | `/system/v1/repos/{orgRepo}/queue` | `System`, `Worker-Queues`, `Enterprise-Only` | secret, System allowlist | `clearRepoQueue` | L634 |
| `GET` | `/api/v1/orgs/-/libyears` | `Reporting`, `Enterprise-Only` | secret, bypass user, RBAC `org:write` | `systemLibYears` | L932 |
| `POST` | `/api/v1beta1/orgs/{org}/-/packages/graphql` | `Reporting`, `Enterprise-Only`, `Packages API (Beta)` | secret, bypass user, RBAC `org:write` | `orgPackagesGraphql` | L977 |
| `POST` | `/api/v1beta1/repos/{orgRepo}/-/packages/graphql` | `Reporting`, `Enterprise-Only`, `Packages API (Beta)` | secret, bypass user, RBAC `repo:write` | `repoPackagesGraphql` | L1012 |
| `POST` | `/api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs` | `Reporting`, `Enterprise-Only`, `Packages API (Beta)` | secret, bypass user, RBAC `org:write` | `enqueueOrgPackageJobs` | L1045 |
| `GET` | `/api/v1/orgs/{org}/-/libyears` | `Reporting`, `Enterprise-Only` | secret, bypass user, RBAC `org:write` | `orgLibYears` | L1082 |
| `GET` | `/api/v1/repos/{orgRepo}/-/libyears` | `Reporting`, `Enterprise-Only` | secret, bypass user, RBAC `repo:read` or `org:write` | `repoLibYears` | L1224 |
| `GET` | `/api/v1/repos/{orgRepo}/-/pulls` | `Reporting`, `Enterprise-Only`, `GitHub-Only` | secret, bypass user, RBAC `repo:read` or `org:write` | `getPullRequests` | L1419 |
| `GET` | `/api/v1/repos/{orgRepo}/-/dashboard` | `Reporting`, `Enterprise-Only` | secret, bypass user, RBAC `repo:read` or `org:write` | `getRepositoryDashboard` | L1518 |

The RBAC schemes apply only if `MEND_RNV_SERVER_RBAC_ENABLED=true`.

**Enterprise-only fields in shared endpoints.** These fields have `x-enterprise-only: true`:

| Schema | Fields | Endpoint |
| --- | --- | --- |
| `RepositoryStats` | `status`, `pullRequestStats` | `GET /api/v1/repos/{orgRepo}` |
| `OrgReport` | `renovateStatuses`, `pullRequests` | `GET /api/v1/orgs/{org}` |

**Common contract.** Page size (`limit`), pagination (`Link` header and `x-next-cursor`), cursors, `jobId=latest` and the API versions policy are the same as in CE. Section 6.9 specifies them. The Enterprise-only list endpoints use the same `limit` rules (default `100`, minimum `1`, maximum `10000`).

Sources: `renovate-ce-ee/docs/api.md`, `renovate-ce-ee/docs/openapi-enterprise.yaml`, `renovate-ce-ee/docs/openapi-community.yaml`; comparison scripts `spec/tools/07-ee/oapi.py` and `spec/tools/verify-07-ee/oa.py`.

## 7.11 Reporting API: Enterprise parts

**Data collection.** If the Reporting APIs are enabled, the Server collects data after each Renovate job. It stores the data in its database. These Worker variables are also necessary:

| Container | Variable | Rule |
| --- | --- | --- |
| Worker | `RENOVATE_REPOSITORY_CACHE` | `enabled`. Necessary for the pull request API. |
| Worker | `RENOVATE_REPOSITORY_CACHE_TYPE` | `local` by default. Section 5 specifies the S3 repository cache. |
| Worker | `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` | Necessary with the S3 repository cache. `api.md` gives the value `enabled`. The OpenAPI file gives `true`. Before 14.0.0, the name was `RENOVATE_X_REPO_CACHE_FORCE_LOCAL`. |
| Server | `MEND_RNV_CRON_LIBYEARS_MV_REFRESH` | Refresh of organization LibYears data. Default `20 * * * *`. |

The old Enterprise variable `MEND_RNV_REPORTING_ENABLED` (from 7.0.0) also enables the Reporting APIs. The chart maps `mendRnvReportingEnabled` and `mendRnvReportingApiEnabled` to `MEND_RNV_API_ENABLE_REPORTING`.

**Enterprise-only Reporting endpoints.**

| Endpoint | Content | Parameters |
| --- | --- | --- |
| `GET /api/v1/orgs/-/libyears` | LibYears for all organizations, by state (`LibYearsWithContext`) | `state`, `details`, `limit` (default `100`) |
| `GET /api/v1/orgs/{org}/-/libyears` | LibYears for one organization. With `details`, it lists repositories from the highest total LibYears to the lowest. | `details`, `limit` |
| `GET /api/v1/repos/{orgRepo}/-/libyears` | LibYears for one repository | none |
| `GET /api/v1/repos/{orgRepo}/-/pulls` | Renovate pull requests (`PullRequestStats`: `repoId`, `prNumber`, `prTitle`, `branchName`, `prCreatedAt`, `createdInDb`, `updatedInDb`, `state`, `link`) | `limit`, state filter |
| `GET /api/v1/repos/{orgRepo}/-/dashboard` | `RenovateDashboard`: `notes`, `deps`, `updates` | none |

The pull request endpoint is GitHub-only. It returns `[]` for a repository that does not exist, not HTTP `404`. The `notes` object has `repoProblems`, `warningMessages` and `warningAffectedFiles`. These three fields have no backward compatibility guarantee.

`LibYearsWithContext` has `suspended` and `installed`. `suspended` has a meaning only on GitHub. On GitLab and Bitbucket Data Center, it is always `false`.

The rate-limit endpoints are in CE and EE. Section 6.9 and Section 6.14 specify them.

Sources: `renovate-ce-ee/docs/api.md:L33-L44`, `renovate-ce-ee/docs/configuration-options.md:L229`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L21-L33`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L932-L976`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L1082-L1128`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L1224-L1258`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L1419-L1553`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L331-L334`.

## 7.12 Package API (beta) and GraphQL schema

**Purpose.** The Package APIs find dependencies across repositories. They show the updates that Renovate found. They can also trigger jobs for repositories that use a package. The Package APIs are an opt-in beta of Renovate EE since version 15.12.0.

CAUTION: The Package APIs can have incompatible changes in minor versions. An incompatible change increments the beta version, for example from `v1beta1` to `v1beta2`. A new beta version replaces the old one. Update your clients when you update the Server.

**Configuration.**

| Container | Variable | Value |
| --- | --- | --- |
| Server | `MEND_RNV_API_ENABLED` | `true` |
| Server | `MEND_RNV_API_ENABLE_REPORTING` | `true` |
| Server | `MEND_RNV_API_BETA_PACKAGES_ENABLED` | `true` (default `false`) |
| Server | `MEND_RNV_API_ENABLE_SYSTEM` | `true`, for system-wide queries and triggers |
| Worker | `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED` | `false` (default). `true` stops the package index. Other reports continue. |

The chart has no value for `MEND_RNV_API_BETA_PACKAGES_ENABLED` or `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED`. Use `extraEnvVars`.

**Index behavior.**

1. A Renovate job completes successfully.
2. If `MEND_RNV_API_ENABLE_REPORTING` and `MEND_RNV_API_BETA_PACKAGES_ENABLED` are both enabled, the package data of the job goes into the index.
3. The API answers from the last indexed scan. It does not query registries.

There is no backfill of earlier scans. The index contains only enabled repositories in enabled organizations.

**Endpoints.**

| Endpoint | Scope | Authentication | GraphQL root |
| --- | --- | --- | --- |
| `POST /system/v1beta1/packages/graphql` | All organizations | secret, System allowlist | `Query` |
| `POST /api/v1beta1/orgs/{org}/-/packages/graphql` | One organization (the path sets it; arguments cannot change it) | secret, bypass user, RBAC `org:write` | `Query` |
| `POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql` | One repository | secret, bypass user, RBAC `repo:write` | `RepositoryQuery` |
| `POST /system/v1beta1/packages/{datasource}/{packageName}/jobs` | All organizations | secret, System allowlist | none |
| `POST /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs` | One organization | secret, bypass user, RBAC `org:write` | none |

**GraphQL request.** The body is `GraphqlRequest`: `query` (necessary, query operations only), `variables`, `operationName` (necessary if the document has more than one operation) and `extensions`. The response media types are `application/graphql-response+json` and `application/json`. HTTP `200` means that the operation ran. The response can still contain `errors`. With `application/json`, parse and validation errors can also come with HTTP `200`. HTTP `400` means that no operation ran. The endpoints support introspection.

**Queries.**

| Root | Field | Arguments |
| --- | --- | --- |
| `Query` | `searchPackages` | `packageNameContains`, `registryUrl`, `abandoned`, `deprecated`, `replacementAvailable`, `first` (default `50`), `after` |
| `Query` | `searchUsages` | `datasource`, `packageName`, `packageNameContains`, `registryUrl`, `currentValue`, `currentDigest`, `lockedVersion`, `abandoned`, `deprecated`, `replacementAvailable`, `first` (default `50`), `after` |
| `RepositoryQuery` | `searchUsages` | Same arguments as `Query.searchUsages` |

`searchPackages` returns distinct package and registry pairs (`PackageConnection`). `searchUsages` returns dependency occurrences (`UsageConnection`).

**Filter semantics.**

| Argument | Match |
| --- | --- |
| All filters | Combined with AND. For `searchPackages`, all filters must match the same usage. |
| `datasource` | Exact |
| `packageName` | Exact, case-sensitive |
| `packageNameContains` | Substring, case-insensitive. It uses `depName` if `packageName` is absent. |
| `registryUrl` | Exact. The sentinel `__unknown__` matches usages without a registry URL. |
| `currentValue` | Exact string. The Server does not evaluate ranges. `^4.0.0` does not match `4.0.0`. |
| `currentDigest` | Exact |
| `lockedVersion` | Exact. No fallback to `fixedVersion` or `currentVersion`. |
| `abandoned` | Needs an effective `abandonmentThreshold` and release timestamps |
| `deprecated`, `replacementAvailable` | `true` matches a reported value. `false` matches nothing. |
| `first` | 1 to 10000. The Server caps a larger value. |
| `after` | The `endCursor` of the last page, with the same filters |

**Types.**

| Type | Fields |
| --- | --- |
| `PackageSummary` | `datasource`, `packageName`, `registryUrl` |
| `PageInfo` | `hasNextPage`, `endCursor` (null for an empty page) |
| `Usage` | `repository { fullName }`, `packageName`, `registryUrl`, `baseBranch`, `packageFilePath`, `manager`, `depType`, `depName`, `currentValue`, `currentDigest`, `lockedVersion`, `sourceUrl`, `datasource`, `abandoned`, `deprecated`, `deprecationMessage`, `skipReason`, `replacement { newName }`, `indexedAt`, `updateTargets` |
| `UpdateTarget` | `updateType`, `toVersion`, `toDigest`, `toValue`, `updateState` |
| `UpdateState` | `branchName`, `prNumber`, `state`, `indexedAt` |

`indexedAt` is an RFC3339 UTC time of the index write. It is not the time of the registry query. `updateTargets` contains only the updates for the configuration of the repository. `UpdateState.state` is the scan result, for example `needs-approval` or `pr-edited`. It is not the live status of the branch or the pull request. The branch in `branchName` can be absent on the platform.

Pages are not a snapshot. A scan between two requests can change the next page.

**Job trigger.** The job endpoints match current usages against all filters. The query filters are `registryUrl`, `currentValue`, `currentDigest` and `lockedVersion`.

1. URI-encode `packageName` one time as one path segment, for example `%40angular%2Fcore` for `@angular/core`.
2. Send the `POST` request.
3. The Server returns HTTP `202` with `{"matchedRepositories": <n>}`. Each repository counts one time.
4. The Server enqueues the repository jobs asynchronously.

Each job uses the Renovate configuration of its repository. Thus, a trigger does not guarantee an update or a pull request for the package. Mend plans package-targeted updates.

Sources: `renovate-ce-ee/docs/package-api.md`, `renovate-ce-ee/docs/graphql/packages.graphql`, `renovate-ce-ee/docs/graphql/repository-packages.graphql`, `renovate-ce-ee/docs/api.md:L14-L29`, `renovate-ce-ee/docs/configuration-options.md:L213`, `renovate-ce-ee/docs/configuration-options.md:L531`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L228-L288`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L977-L1081`, `renovate-ce-ee/docs/openapi-enterprise.yaml:L1705-L1790` (package parameters); GitHub release `15.12.0` of `mend/renovate-ce-ee` (accessed 2026-11-28).

## 7.13 Event notifications to Kafka

**Purpose.** Renovate EE Workers can send events to Kafka. An event is a Renovate CLI log message with level `INFO` or higher. Kafka is the only documented sink.

**Inputs and outputs.** The Worker sends the log messages of the Renovate CLI run to the Kafka topic. The record value is the JSON log line. (Inference from the example in `events.md`.) The documentation example has the fields `level` (`30`), `name`, `hostname`, `pid`, `repository`, `logContext`, `renovateVersion`, `time`, `v`, `msg` and `org`.

**Configuration.** Set all variables on the Worker. The producer uses the `node-rdkafka` library. This library wraps `librdkafka`.

| Variable | Default | Rule |
| --- | --- | --- |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG` | not set | JSON of the `librdkafka` global properties, for example `{"metadata.broker.list": "kafka:9093"}` |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH` | not set | Path of a JSON file with the same content |
| `MEND_RNV_KAFKA_TOPIC_NAME` | `mend-renovate-ee` | Topic name |
| `MEND_RNV_KAFKA_TOPIC_CONFIG` | not set | JSON of the `node-rdkafka` producer topic configuration |
| `MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES` | not set (`null` key) | Comma-separated list of message keys |

**Behavior.**

1. If you set `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG` or `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH`, the Worker enables event notifications. If you set both, the first one has precedence.
2. At startup, the Worker checks the topic. If the topic does not exist, the Worker stops. The Worker does not create topics.
3. For each message, the Worker reads the keys in `MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES` in order. The value of the first key in the message becomes the Kafka key.
4. If no key matches, or if you do not set the list, the Kafka key is `null`.

For example, `no_such_key, repository` gives the Kafka key `org_name/repo` for a message with `"repository": "org_name/repo"`.

`MEND_RNV_KAFKA_TOPIC_CONFIG` and `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG` accept `file://<ABSOLUTE_PATH>` and `base64://<DATA>` values.

The Docker Compose example `docker-compose-kafka.yml` starts `apache/kafka-native` in KRaft mode. It has the listener `DOCKER://kafka:9093` and `KAFKA_AUTO_CREATE_TOPICS_ENABLE: "false"`. It also starts `kafka-ui` on port `8081`.

**Gaps.** The sources do not document a catalogue of event types. The `msg` text of the log line is the only event name, for example `Repository started`. The sources do not document the delivery guarantee, the retry behavior or the record schema. The chart has no Kafka values. Use `renovateWorker.extraEnvVars`.

Sources: `renovate-ce-ee/docs/events.md`, `renovate-ce-ee/examples/env/event-notifications.env`, `renovate-ce-ee/examples/docker-compose/docker-compose-kafka.yml`, `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml:L77-L78`.

## 7.14 Mend Remediate integration

**Purpose.** Mend Remediate opens fix pull requests for vulnerable open-source components. It updates each component to the lowest version without the vulnerability. Remediate is part of the Mend Classic Repository Integrations. Since Renovate EE 14.8.0, Renovate EE contains Mend Remediate. This integration is a beta. Renovate EE can replace the Remediate containers.

**Remediate functions.** The Mend documentation gives these functions:

- Real-time monitoring of new fixes.
- Fix pull requests on demand or through workflow rules.
- Workflow rules that use the vulnerability severity or the CVSS score.
- Changelogs and commit histories in the pull request.
- Discovery of all dependency files.
- Lock file updates in the same commit.

Remediate makes a fix pull request only for vulnerabilities on the base branches. It also fixes transitive dependencies in Maven, Gradle, npm and pip. The Mend page gives these supported package managers:

- Java: Maven, Gradle.
- Go: Go Modules.
- JavaScript: npm and Yarn.
- .NET: NuGet (SDK-style `.csproj` only).
- Python: pip, pipenv, poetry, setuptools.
- PHP: Composer.

**Configuration levels.** Since Remediate 24.10.1, a Remediate job accepts all Renovate CLI options. Each level overrides the level before it:

1. Renovate default configuration.
2. Renovate global configuration: environment variables, `config.js` and CLI arguments.
3. Renovate inherited configuration: organization and group.
4. Remediate and repository integration configuration.

Remediate sends level 4 to the Renovate CLI in `RENOVATE_CONFIG`. This value overrides a user value of `RENOVATE_CONFIG`.

**Minimum fix rule.** If a dependency needs a vulnerability fix, Remediate reads the fixed versions. It selects the minimum version that fixes all known CVEs. A package rule then limits the update to that version. Remediate can close an open pull request to the latest version and replace it with the minimum fix.

**Workflow rules.** You configure the rules in the Mend web application (Integrate, Developer Integrations, Manage Workflow Rules). You can also configure them in `remediateSettings` of the `.whitesource` file. `remediateSettings.enableRenovate: true` also enables normal Renovate updates.

**Changes for Renovate EE.** The Renovate EE integration has these differences from Classic Remediate:

| Area | Rule in Renovate EE |
| --- | --- |
| `prop.json` | Not supported. |
| Activation key | `MEND_RNV_ACTIVATION_KEY` |
| Proxy | `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` |
| Controller URL | `MEND_RNV_REMEDIATE_CONTROLLER_URL`, the URL of the Mend App-controller |
| Server secret | `MEND_RNV_REMEDIATE_SERVER_SECRET` (optional) |
| Host rules key | `WS_HOST_RULES_PRIVATE_KEY` becomes `RENOVATE_PRIVATE_KEY` |
| Single-container mode | Not supported. Use a Server and Workers. |
| Job scheduling | Only the Renovate EE schedulers. The controller does not schedule jobs. |
| `checkRedisConnection` | Removed. |
| `MC_API_SECRET_STATIC` | Removed. |
| `/status` API | Follows the Renovate EE specification. |
| Distribution | Images only, on GHCR or Docker Hub, as an initial phase. Mend plans to add the images to the `.tar.gz` and `.zip` files of the Classic Repository Integration. |

**Chart values.**

| Value | Effect |
| --- | --- |
| `renovateServer.mendRnvActivationKey` | Renders `MEND_RNV_ACTIVATION_KEY` from the Server Secret. A value enables Remediate. |
| `renovateServer.mendRnvRemediateMode` | Template switch (default `false`). Set `true` if the activation key comes from `renovateServer.existingSecret`. |
| `renovateServer.mendRnvRemediateServerSecret` | Renders `MEND_RNV_REMEDIATE_SERVER_SECRET`. For calls from the controller to the Server Remediate endpoints. |
| `renovateServer.mendRnvRemediateControllerUrl` | Renders `MEND_RNV_REMEDIATE_CONTROLLER_URL`. Empty means the built-in controller URL. |
| `renovateServer.mendRnvRemediateSkipDatasourceRedirect` | Renders `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT` (default `false`). |

The sources do not document the built-in controller URL, the Remediate endpoints of the Server or the format of the activation key. GitHub rate-limit monitoring also applies to Remediate. Version 15.12.0 fixed a case-insensitive package name match for NuGet and Packagist.

**Mend SCA.** The product page says this: "Paired with Mend SCA, vulnerability-driven updates are prioritized over routine ones". The sources do not document the data flow between Mend SCA and Renovate EE. They name only the controller URL and the activation key.

Sources: `renovate-ce-ee/docs/remediate.md`, `renovate-ce-ee/docs/configuration-options.md:L59-L70`, `renovate-ce-ee/docs/configuration-options.md:L460`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L143-L163`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L87-L110`; https://docs.mend.io/integrations/latest/mend-remediate-and-renovate (accessed 2026-11-28); https://docs.mend.io/wsk/standalone-renovate-vs-renovate-via-remediate (accessed 2026-11-28); https://www.mend.io/renovate-enterprise/ (redirects to https://www.mend.io/mend-renovate/; page text fetched with curl, accessed 2026-11-28); GitHub releases `14.8.0` and `15.12.0` of `mend/renovate-ce-ee` (accessed 2026-11-28).

## 7.15 HeroDevs integration

**Purpose.** HeroDevs gives extended support, security updates and bug fixes for library versions at end of life. The Mend page names customers of the Mend Repository Integrations who also have a HeroDevs subscription. These customers can replace a vulnerable package at end of life with the HeroDevs commercial package. Renovate opens a replacement pull request for this.

**Mechanism.** The Mend page says that the Renovate CLI has a list of HeroDevs presets. The page links to the repository `mend/herodevs-replacements`. Its `README.md` gives the preset `github>mend/herodevs-replacements:all`. Add the preset to `extends`.

The file `all.json` (default branch `main`, last push 2025-04-24) has these properties:

| Property | Value |
| --- | --- |
| Top-level key | `packageRules` only |
| Number of rules | 724 |
| Distinct source packages | 100 |
| Datasources | `npm` only |
| Rule keys | `matchDatasources`, `matchPackageNames`, `matchCurrentVersion`, `replacementName`, `replacementVersion`, `replacementApproach` |
| `replacementApproach` | `alias` in all 724 rules |
| Replacement names | `@neverendingsupport/*`, for example `@neverendingsupport/angular` and `@neverendingsupport/vue2` |

The Renovate option `replacementApproach` has the values `replace` and `alias`. Its default is `replace`. It supports only the `npm` manager.

**Gaps.** A search of `renovate/lib/` at commit `317eb0752dd7` found no HeroDevs preset. Thus, the preset is external to the Renovate CLI. The only HeroDevs text in the OSS clone is discussion #43787 ("HeroDevs EOL dataset integration") in `docs/development/bucket-definitions.md`. These sources do not document the registry access to `@neverendingsupport` packages. The Mend page names only the Mend Repository Integrations. It does not name Renovate CE, Renovate EE or Mend-hosted Renovate.

Sources: `renovate/lib/config/options/index.ts:L2035-L2044`, `renovate/docs/development/bucket-definitions.md:L351`; https://docs.mend.io/renovate/latest/mend-renovate-and-herodevs (accessed 2026-11-28); `https://github.com/mend/herodevs-replacements` (`README.md` and `all.json` through `gh api`, accessed 2026-11-28).

## 7.16 Merge Confidence Workflows

**Purpose.** Merge Confidence Workflows let Renovate act on the confidence level of an update. Examples are "only raise a PR once the update is in High confidence" and "automerge Very High confidence updates". The Mend knowledge base says that the feature is part of all paid Mend Renovate products. The OSS documentation says that Open Source projects on Mend Renovate Community (OSS) Cloud also have access (see Section 8). The Mend edition table lists the feature as "Included" for EE and "Not included" for CE.

**Configuration.** Set these variables on the Server:

| Variable | Default | Rule |
| --- | --- | --- |
| `MEND_RNV_MC_TOKEN` | `off` (configuration options); the example file says `auto` | Enterprise only. `auto`, or a Merge Confidence API token. |
| `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` | `https://developer.mend.io/` | Enterprise only. The Server sends the value to the Worker. It overrides the deprecated `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`. |

The chart maps `renovateServer.mendRnvMergeConfidenceToken` to `MEND_RNV_MC_TOKEN` and `renovateServer.mendRnvMergeConfidenceEndpoint` to `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT`. The Renovate CLI also uses `https://developer.mend.io/` as its default base URL. Section 3 and Appendix A specify the related option `matchConfidence`.

Sources: `renovate-ce-ee/docs/configuration-options.md:L57`, `renovate-ce-ee/docs/configuration-options.md:L443-L447`, `renovate-ce-ee/examples/env/renovate-server-config.env:L45-L46`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L244-L251`, `renovate/lib/util/merge-confidence/index.ts:L252-L254`, `renovate/docs/usage/merge-confidence.md:L89-L93`; https://docs.mend.io/wsk/smart-merge-control (accessed 2026-11-28); https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28).

## 7.17 Helm chart `mend-renovate-enterprise-edition`

**Identity.** The chart has `apiVersion: v1`, version `10.12.0` and `appVersion` `15.12.0`. It has no dependencies. Add the repository with `helm repo add mend-renovate-ce-ee https://mend.github.io/renovate-ce-ee`. The README installs `mend-renovate-ce-ee/mend-renovate-enterprise-edition`. The release workflow also pushes the chart to `oci://ghcr.io/mend/charts/mend-renovate-enterprise-edition` (tag `10.12.0`). The README does not name this OCI registry. Section 9.9.2 gives the details.

**Names.** `nameOverride` and `fullnameOverride` are both `mend-renovate` by default. Thus, the object names do not contain the release name. Two releases with the default values in one namespace have the same object names. (Inference.)

**Rendered resources.** `helm template` (Helm `v4.3.1`) gave these results:

| Values | Resources |
| --- | --- |
| Minimal: ToS, license, `github` platform, App ID and key | Secret `mend-renovate-license`, Secret `mend-renovate-server`, Secret `mend-renovate-worker`, ConfigMap `mend-renovate-config-js`, Service `mend-renovate-svc-server`, Deployment `mend-renovate-server`, Deployment `mend-renovate-worker` |
| Full: PostgreSQL, 2 Servers, HTTPS, RBAC, 3 pools (`main`, `arm64`, `scaled-jobs` with `createDeployment: false`), Web UI, Ingress, persistence | ServiceAccount `mend-renovate-server-sa`, Secrets `mend-renovate-license`, `-server`, `-web`, `-worker-main`, `-worker-arm64`, `-worker-scaled-jobs`, ConfigMaps `mend-renovate-config-js-main`, `-arm64`, `-scaled-jobs`, PVC `mend-renovate-data`, Services `mend-renovate-svc-server`, `mend-renovate-svc-web`, Deployments `mend-renovate-server`, `mend-renovate-web`, `mend-renovate-worker-main`, `mend-renovate-worker-arm64`, Ingress `mend-renovate` |
| Pools and `extraDeploy` with the KEDA `ScaledJob` example | The minimal set with pool names, and `ScaledJob` `mend-renovate-worker-scaled-jobs` with `restartPolicy: Never`, `MEND_RNV_WORKER_QUEUES=scaled` and `MEND_RNV_SINGLE_JOB_WORKER=true` |

The chart renders no PodDisruptionBudget, HorizontalPodAutoscaler, NetworkPolicy, ServiceMonitor or StatefulSet.

**Templates.**

| Template | Object | Rule |
| --- | --- | --- |
| `server-deployment.yaml` | Deployment `<fullname>-server` | `strategy: Recreate`. Ports `ee-server` `8080` and `ee-server-https` `8443`. Volume `<release>-database-volume` at `/tmp/renovate`. |
| `worker-deployment.yaml` | One Deployment for each pool, or `<fullname>-worker` without pools | `strategy: Recreate`. Label `renovate-worker-pool` with pools. Annotations with checksums of `config.js` and the extra ConfigMaps. |
| `_worker-pod.tpl` | Helpers `mend-renovate.worker-for-pool` and `mend-renovate.worker-pod-spec` | Port `ee-worker` `8080`. `config.js` at `/usr/src/app/config.js`. `.npmrc` at `/home/ubuntu/.npmrc`. Cache volume at `/tmp/renovate`. |
| `web-deployment.yaml` | Deployment `<fullname>-web` | Only if `renovateWeb.enabled`. `strategy: Recreate`. Ports `ee-web` `8080`, `ee-web-https` `8443`. |
| `server-svc.yaml`, `web-svc.yaml` | Services `<fullname>-svc-server`, `<fullname>-svc-web` | Port `http` (`80`) and port `https` (`443`). |
| `ingress.yaml` | Ingress `<fullname>` | `networking.k8s.io/v1`. All paths go to `<fullname>-svc-server`, port `http` unless the path sets `port`. |
| `pvc.yaml` | PVC `<fullname>-data` | Only if `dataPersistence.enabled` and no `existingClaim`. |
| `secret.yaml` | Secrets | See the table below. |
| `configmap.yaml` | ConfigMap `<fullname>-config-js[-<pool>]` | Key `config.js` |
| `extra-deploy.yaml` | Each `extraDeploy` entry | Rendered with `tpl` |
| `*-serviceaccount.yaml` | ServiceAccounts `mend-renovate-server-sa`, `-worker-sa`, `-web-sa` | Only if `serviceAccount.create` |
| `NOTES.txt` | Install notes | Prints an error text if `license.mendRnvAcceptTos` is empty. |

**Secrets.** The chart makes these Secrets unless an `existingSecret` value names your own Secret. An `existingSecret` must have the same keys. The Secret names start with `nameOverride` (helpers in `_helpers.tpl`), not with the full name. The chart makes `mend-renovate-web` only if the Web UI is enabled and a client secret or a backend secret has a value.

| Secret | Keys |
| --- | --- |
| `mend-renovate-license` | `mendRnvLicenseKey` |
| `mend-renovate-server` | `mendRnvGitlabPat`, `mendRnvGithubAppId`, `mendRnvGithubAppKey`, `mendRnvBitbucketPat`, `mendRnvAdminToken`, `mendRnvWebhookSecret`, `mendRnvServerApiSecret`, `mendRnvActivationKey`, `mendRnvRemediateServerSecret`, `pgPassword` |
| `mend-renovate-web` | `mendRnvBackendSecret`, `mendRnvGithubClientSecret` |
| `mend-renovate-worker[-<pool>]` | `githubComToken`, `pipIndexUrl` |
| `mend-renovate-npmrc` | `.npmrc` |

**Worker pools.** These rules apply to `renovateWorker.pools`:

1. If the list is empty, the chart renders one Worker Deployment from the root `renovateWorker` values.
2. Each pool must have a unique, non-empty `name`. A duplicate name fails the template.
3. The chart merges each pool over the root values with `mustMergeOverwrite`. A scalar in the pool replaces the root value. A dictionary merges recursively. A list replaces the root list.
4. A pool must not set `serviceAccount`, `npmrc`, `npmrcExistingSecret` or `extraDeploy`. Each of these fails the template.
5. `createDeployment: false` skips the Deployment of the pool. The chart still renders its Secret and ConfigMap.
6. Each pool gets its own ConfigMap and Secret, unless the pool sets `existingSecret`.
7. A pool can have `extraConfigMaps`. A duplicate ConfigMap name in the root list and the pool lists fails the template.

**Value pitfalls.** The templates render most variables only if the value is not empty, not `false` and not zero. `helm template` showed these results:

| Value | Result |
| --- | --- |
| `mendRnvSyncOnStartup: false` (boolean) | The chart renders no variable. The Server keeps the default `true`. Use the string `"false"`. |
| `mendRnvDiskUsageWarnThreshold: 0` (integer) | The chart renders no variable. The default `70` stays. The chart comment says that `0` turns the warning off. Use the string `"0"`. |
| `mendRnvAcceptTos: y` (unquoted) | YAML reads `y` as a boolean. The chart renders `"true"`, not `"y"`. Use `"y"`. |
| `mendRnvWorkerCleanup: off` (default, unquoted) | YAML reads `off` as `false`. The chart renders no variable. The effective value is the default `off`. |

**Values reference: global and PostgreSQL.**

| Key | Default | Effect |
| --- | --- | --- |
| `nameOverride`, `fullnameOverride` | `mend-renovate` | Object names |
| `license.mendRnvLicenseKey` | empty | Secret key `mendRnvLicenseKey`; `MEND_RNV_LICENSE_KEY` on Server, Worker and Web UI |
| `license.mendRnvAcceptTos` | empty | `MEND_RNV_ACCEPT_TOS` on all three |
| `license.existingSecret` | empty | Your license Secret |
| `postgresql.enabled` | `false` | `MEND_RNV_DATA_HANDLER_TYPE=postgresql`, `PGDATABASE`, `PGUSER`, `PGPORT`, `PGHOST`. `false` means SQLite. |
| `postgresql.host`, `port`, `database`, `user` | empty | `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER` |
| `postgresql.password` | empty | Secret key `pgPassword`; `PGPASSWORD` |
| `postgresql.iamAuthEnabled` | `false` | `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED=true`, no `PGPASSWORD` |
| `extraConfigMaps` | `[]` | Full ConfigMap manifests |
| `extraDeploy` | `[]` | Extra manifests with `tpl`, for example KEDA objects |
| `dataPersistence.enabled` | `false` | One PVC for the Server and all Workers |
| `dataPersistence.storageClass` | `""` | `-` gives `storageClassName: ""` |
| `dataPersistence.accessModes` | `[ReadWriteOnce]` | PVC access modes |
| `dataPersistence.size` | `1Gi` | PVC size |
| `dataPersistence.existingClaim` | `""` | Your PVC |
| `dataInMemory.enabled` | `false` | `emptyDir` with `medium: Memory` |
| `service.type`, `serviceWeb.type` | `ClusterIP` | Service type |
| `service.ports.http`, `.https` | `80`, `443` | Service ports to `8080` and `8443` |
| `service.annotations`, `service.labels` (and `serviceWeb.*`) | `{}` | Service metadata |
| `ingress.enabled` | `false` | Ingress to the Server Service |
| `ingress.ingressClassName` | not set | Ingress class |
| `ingress.annotations`, `ingress.hosts`, `ingress.tls` | `{}`, `{}`, `[]` | Hosts map to `paths` with `path`, `pathType` and optional `port` |

**Values reference: `renovateServer`.**

| Key | Default | Variable |
| --- | --- | --- |
| `image.repository`, `image.version`, `image.pullPolicy` | `ghcr.io/mend/renovate-ee-server`, `15.12.0@sha256:37dad2ce...`, `Always` | Image |
| `replicas` | `1` | Server count. SQLite allows only `1`. The template does not enforce this limit. It renders the value also without PostgreSQL (Section 9.5.5). |
| `mendRnvPlatform` | empty | `MEND_RNV_PLATFORM` (`github`, `gitlab`, `bitbucket-server`) |
| `mendRnvEndpoint` | empty | `MEND_RNV_ENDPOINT` |
| `mendRnvGitlabPat` | empty | `MEND_RNV_GITLAB_PAT` (Secret) |
| `mendRnvGithubAppId` | empty | `MEND_RNV_GITHUB_APP_ID` (Secret) |
| `mendRnvGithubBotUserId` | empty | `MEND_RNV_GITHUB_BOT_USER_ID` |
| `mendRnvGithubAppKey` | empty | `MEND_RNV_GITHUB_APP_KEY` (Secret) |
| `mendRnvBitbucketUser` | empty | `MEND_RNV_BITBUCKET_USER` |
| `mendRnvBitbucketPat` | empty | `MEND_RNV_BITBUCKET_PAT` (Secret) |
| `mendRnvWebhookURL` | empty | `MEND_RNV_WEBHOOK_URL` |
| `mendRnvAdminToken` | empty | `MEND_RNV_ADMIN_TOKEN` (Secret) |
| `mendRnvSqliteFilePath` | `/tmp/renovate/renovate-ee.sqlite` | `MEND_RNV_SQLITE_FILE_PATH` (also rendered with PostgreSQL) |
| `mendRnvUserAgent` | empty | `MEND_RNV_USER_AGENT` (not in the configuration options page) |
| `mendRnvServerApiSecret` | `abc123` | `MEND_RNV_SERVER_API_SECRET` (Secret) |
| `mendRnvActivationKey` | empty | `MEND_RNV_ACTIVATION_KEY` (Secret) |
| `mendRnvRemediateMode` | `false` | Template switch only |
| `mendRnvRemediateServerSecret` | empty | `MEND_RNV_REMEDIATE_SERVER_SECRET` (Secret) |
| `mendRnvRemediateControllerUrl` | empty | `MEND_RNV_REMEDIATE_CONTROLLER_URL` |
| `mendRnvRemediateSkipDatasourceRedirect` | empty | `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT` |
| `mendRnvApiEnabled` (old: `mendRnvAdminApiEnabled`) | empty | `MEND_RNV_API_ENABLED`. The old key also renders `MEND_RNV_API_ENABLE_SYSTEM` and `MEND_RNV_API_ENABLE_JOBS`. |
| `mendRnvSystemApiEnabled` | empty | `MEND_RNV_API_ENABLE_SYSTEM` |
| `mendRnvJobsApiEnabled` | empty | `MEND_RNV_API_ENABLE_JOBS` |
| `mendRnvReportingApiEnabled` (old: `mendRnvReportingEnabled`) | empty | `MEND_RNV_API_ENABLE_REPORTING` |
| `mendRnvWebhookSecret` | empty (Server default `renovate`) | `MEND_RNV_WEBHOOK_SECRET` (Secret) |
| `mendRnvWebhookSkipDisabledRepoJobs` | empty | `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` (`full`, `minimal`) |
| `existingSecret` | empty | Your Server Secret |
| `mendRnvCronJobSchedulerHot`, `Cold`, `Capped`, `All` | empty | `MEND_RNV_CRON_JOB_SCHEDULER_HOT`, `_COLD`, `_CAPPED`, `_ALL` |
| `mendRnvCronAppSync` | empty | `MEND_RNV_CRON_APP_SYNC` |
| `mendRnvSyncOnStartup` | empty | `MEND_RNV_SYNC_ON_STARTUP` |
| `mendRnvSyncMode` | empty | `MEND_RNV_SYNC_MODE` (`bulk`, `batch`) |
| `mendRnvMergeConfidenceEndpoint` | empty | `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` |
| `mendRnvMergeConfidenceToken` | empty | `MEND_RNV_MC_TOKEN` |
| `mendRnvLogHistoryS3` | empty | `MEND_RNV_LOG_HISTORY_S3` |
| `mendRnvAutoDiscoverFilter` | empty | `MEND_RNV_AUTODISCOVER_FILTER` |
| `mendRnvEnqueueJobsOnStartup` | empty | `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` |
| `mendRnvLogHistoryDir` | empty | `MEND_RNV_LOG_HISTORY_DIR` |
| `mendRnvLogHistoryTTLDays` | empty | `MEND_RNV_LOG_HISTORY_TTL_DAYS` |
| `mendRnvLogHistoryCleanupCron` | empty | `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` |
| `mendRnvDatabaseHistoryTTLDays` | empty | `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` |
| `mendRnvDatabaseHistoryCleanupCron` | empty | `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` |
| `mendRnvLibYearsMVRefreshCron` | empty | `MEND_RNV_CRON_LIBYEARS_MV_REFRESH` |
| `mendRnvForksProcessing` | empty | `MEND_RENOVATE_FORKS_PROCESSING` (`server-deployment.yaml:L293`). `configuration-options.md:L432` names `MEND_RNV_FORK_PROCESSING`. The sources do not tell which name the service reads. |
| `mendRnvPrometheusMetricsEnabled` | empty | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` |
| `mendRnvDisableGlobalAgent` | empty | `MEND_RNV_DISABLE_GLOBAL_AGENT` |
| `mendRnvEnableHttp2` | empty | `MEND_RNV_ENABLE_HTTP2` |
| `mendRnvHttpServerDisabled` | empty | `MEND_RNV_HTTP_SERVER_DISABLED` |
| `mendRnvServerHttpsConfig` | empty | `MEND_RNV_SERVER_HTTPS_CONFIG` (YAML in values, JSON in the variable) |
| `mendRnvServerHttpsConfigPath` | empty | `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` |
| `mendRnvServerRbacEnabled` | empty | `MEND_RNV_SERVER_RBAC_ENABLED` |
| `logLevel`, `logFormat` | `info`, `json` | `LOG_LEVEL`, `LOG_FORMAT` |
| `serviceAccount.create`, `.existingName`, `.annotations` | `false`, empty, `{}` | ServiceAccount `mend-renovate-server-sa` |

**Values reference: `renovateWorker`.** Each key can also be in a pool, except the keys in rule 4 above.

| Key | Default | Variable |
| --- | --- | --- |
| `image.repository`, `image.version`, `image.pullPolicy` | `ghcr.io/mend/renovate-ee-worker`, `15.12.0-full@sha256:a9fb0d10...`, `Always` | Image |
| `pools` | `[]` | Worker pools |
| `replicas` | `1` | Worker count |
| `mendRnvWorkerExecutionTimeout` | empty (default `60`) | `MEND_RNV_WORKER_EXECUTION_TIMEOUT` |
| `mendRnvWorkerCleanup` | `off` | `MEND_RNV_WORKER_CLEANUP` (`off`, `always`, cron) |
| `mendRnvWorkerCleanupDirs` | empty | `MEND_RNV_WORKER_CLEANUP_DIRS` (replaces the default list) |
| `mendRnvDiskUsageWarnThreshold` | empty (default `70`) | `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` |
| `mendRnvDiskUsageFilter` | empty (default `/dev/**`) | `MEND_RNV_DISK_USAGE_FILTER` |
| `mendRnvExitInactiveCount` | empty (comment: `0`, off) | `MEND_RNV_EXIT_INACTIVE_COUNT` |
| `mendRnvWorkerNodeArgs` | empty | `RENOVATE_NODE_ARGS`, for example `--security-revert=CVE-2023-46809` |
| `mendRnvWorkerQueues` | empty (default `main`) | `MEND_RNV_WORKER_QUEUES` |
| `mendRnvSingleJobWorker` | empty (default `false`) | `MEND_RNV_SINGLE_JOB_WORKER` |
| `mendRnvDisableGlobalAgent`, `mendRnvEnableHttp2` | empty | `MEND_RNV_DISABLE_GLOBAL_AGENT`, `MEND_RNV_ENABLE_HTTP2` |
| `mendRnvPrometheusMetricsEnabled` | empty | `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` (Node.js runtime metrics only) |
| `mendRnvClientHttpsConfig`, `mendRnvClientHttpsConfigPath` | empty | `MEND_RNV_CLIENT_HTTPS_CONFIG`, `MEND_RNV_CLIENT_HTTPS_CONFIG_PATH`; also selects `https` for `MEND_RNV_SERVER_HOSTNAME` |
| `githubComToken` | empty | `GITHUB_COM_TOKEN` (Secret) |
| `pipIndexUrl` | empty | `PIP_INDEX_URL` (Secret) |
| `existingSecret` | empty | Your Worker Secret |
| `logLevel`, `logFormat` | `info`, `json` | `LOG_LEVEL`, `LOG_FORMAT` |
| `config` | an empty `module.exports` | ConfigMap key `config.js` |
| `disableCacheVolume` | `false` | `true` removes the `/tmp/renovate` volume |
| `npmrc` (commented out), `npmrcExistingSecret` | empty | `.npmrc` Secret at `/home/ubuntu/.npmrc` |
| `noNodeTlsVerify` | `false` | `NODE_TLS_REJECT_UNAUTHORIZED=0` |
| `noGitTlsVerify` | `false` | `GIT_SSL_NO_VERIFY=true` |
| `renovateUserAgent` | empty | `RENOVATE_USER_AGENT` |
| `restartPolicy` | empty | Pod `restartPolicy` |
| `serviceAccount.create`, `.existingName`, `.annotations` | `false`, empty, `{}` | ServiceAccount `mend-renovate-worker-sa`, root level only |

**Values reference: `renovateWeb`.**

| Key | Default | Variable |
| --- | --- | --- |
| `enabled` | `false` | Renders the Web UI |
| `image.repository`, `image.version`, `image.pullPolicy` | `ghcr.io/mend/renovate-web-server`, `15.12.0@sha256:356e6fb9...`, `Always` | Image |
| `mendRnvPlatform` | empty (copies the Server value) | `MEND_RNV_PLATFORM` |
| `mendRnvEndpoint` | empty (copies the Server value) | `MEND_RNV_ENDPOINT` |
| `mendRnvBackendAddr` | empty (Server Service URL) | `MEND_RNV_BACKEND_ADDR` |
| `mendRnvBackendSecret` | empty (Server API secret) | `MEND_RNV_BACKEND_SECRET` |
| `mendRnvGithubClientId` | empty | `MEND_RNV_GITHUB_CLIENT_ID` |
| `mendRnvGithubClientSecret` | empty | `MEND_RNV_GITHUB_CLIENT_SECRET` (Secret) |
| `existingSecret` | empty | Your Web UI Secret |
| `mendRnvGithubRedirectURI` | empty | `MEND_RNV_GITHUB_REDIRECT_URI` |
| `mendRnvHttpsEnabled` | `false` | `MEND_RNV_HTTPS_ENABLED` (always rendered) |
| `mendRnvCertFile`, `mendRnvKeyFile` | empty | `MEND_RNV_CERT_FILE`, `MEND_RNV_KEY_FILE` |
| `mendRnvListenAddr` | `:8080` | `MEND_RNV_LISTEN_ADDR` (always rendered) |
| `mendRnvClientCACert` | empty | `MEND_RNV_CLIENT_CA_CERT` |
| `mendRnvSessionAgeOverride` | empty | `MEND_RNV_SESSION_AGE_OVERRIDE` |
| `mendRnvPageSize` | `20` | `MEND_RNV_PAGE_SIZE` (always rendered) |
| `mendRnvUIEnableRunJob` | `true` | `MEND_RNV_UI_ENABLE_RUN_JOB` (always rendered) |
| `mendRnvCSPFormAction`, `mendRnvCSPConnectSrc`, `mendRnvCSPImgSrc` | empty | `MEND_RNV_CSP_FORM_ACTION`, `MEND_RNV_CSP_CONNECT_SRC`, `MEND_RNV_CSP_IMG_SRC` |
| `replicas` | `1` | Web UI count |
| `logLevel` | `info` | `LOG_LEVEL` |
| `serviceAccount.create`, `.existingName`, `.annotations` | `false`, empty, `{}` | ServiceAccount `mend-renovate-web-sa` |

**Values reference: pod keys of all three components.** `renovateServer`, `renovateWorker` and `renovateWeb` have the same pod keys:

| Key | Default |
| --- | --- |
| `resources` | limits `memory: 4096Mi`, `cpu: 2000m`; requests `memory: 512Mi`, `cpu: 10m` |
| `annotations`, `labels.deployment`, `labels.pods` | `{}` |
| `nodeSelector`, `affinity` | `{}` |
| `tolerations`, `initContainers` | `[]` |
| `automountServiceAccountToken` | `false` |
| `podSecurityContext` | `runAsNonRoot: true`, `seccompProfile.type: RuntimeDefault` |
| `containerSecurityContext` | `allowPrivilegeEscalation: false`, `runAsNonRoot: true`, `runAsUser: 12021`, `readOnlyRootFilesystem: false`, `capabilities.drop: [ALL]` |
| `imagePullSecrets` | `""` (one Secret name) |
| `terminationGracePeriodSeconds` | `60` (Server and Worker only) |
| `readinessProbe` | Server and Worker: `GET /health`, delay `20`, period `20`. Web UI: `GET /readyz`. |
| `livenessProbe` | Server and Worker: `GET /health`, delay `60`, period `10`. Web UI: `GET /livez`. |
| `extraEnvVars` | `[]` |
| `extraConfigMaps`, `extraEnvFromConfigMaps`, `extraEnvFromSecrets` | `[]` |
| `extraVolumes`, `extraVolumeMounts` | `[]` |

The image user of the Web UI is `1000`. The chart sets `runAsUser: 12021` for the Web UI container.

Sources: `renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml`, `renovate-ce-ee/helm-charts/mend-renovate-ee/README.md`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml`, `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/` (all files), `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L15`, `renovate-ce-ee/.github/workflows/main.yml:L30-L54`, registry API `https://ghcr.io/v2/mend/charts/mend-renovate-enterprise-edition/tags/list` (read 2026-11-28, `spec/data/final-critic/oci-tags-mend-renovate-enterprise-edition.json`), `renovate-ce-ee/docs/worker-queues.md:L123-L146`; `helm template` renders in `spec/data/07-ee/render-min.yaml`, `render-full.yaml` and `render-keda.yaml` (Helm `v4.3.1`, run 2026-11-28).

## 7.18 Docker Compose and environment file examples

The example `docker-compose-renovate-enterprise.yml` has these properties:

| Service | Image | Properties |
| --- | --- | --- |
| `rnv-ee-server` | `ghcr.io/mend/renovate-ee-server:15.12.0@sha256:64ae7ac9...` (index digest) | 1 replica, port `80:8080`, `LOG_LEVEL: debug`, `MEND_RNV_REQUEST_LOGGER_ENABLED: true`, `MEND_RNV_ADMIN_API_ENABLED: true`, `MEND_RNV_REPORTING_ENABLED: true`, logs at `/logs`, SQLite at `/db/renovate-ee.sqlite` |
| `rnv-ee-worker` | `ghcr.io/mend/renovate-ee-worker:15.12.0@sha256:4a8af388...` (Slim, index digest) | 2 replicas, `MEND_RNV_SERVER_HOSTNAME: http://rnv-ee-server:8080`, `MEND_RNV_LOG_HISTORY_DIR: /logs`, `RENOVATE_REPOSITORY_CACHE: enabled` |

Both services read the env files `mend-renovate.env` and one platform file (`github.env`, `gitlab.env` or `bitbucket-server.env`). The other env files are optional:

| File | Container | Content |
| --- | --- | --- |
| `renovate-server-config.env` | Server | Listener, TLS, API, database, sync, schedulers, log store, Merge Confidence, version check |
| `renovate-worker-config.env` | Worker | `MEND_RNV_SERVER_HOSTNAME`, S3, TLS client, timeout, disk usage, single-job mode |
| `renovate-core.env` | Worker | Renovate CLI options, for example `RENOVATE_REPOSITORY_CACHE=enabled` |
| `postgres-db.env` | Server | PostgreSQL variables |
| `minio.env` | Server and Worker | AWS variables and the S3 log location |
| `event-notifications.env` | Worker | Kafka variables |

The examples use the old variable names `MEND_RNV_ADMIN_API_ENABLED`, `MEND_RNV_REPORTING_ENABLED` and `MEND_RNV_SERVER_API_SECRET`. For more than one Server, the example needs PostgreSQL and a load balancer. Do not give each Server an external port.

NOTE: `examples/README.md` refers to `renovate-ee-simple.yml` and `renovate-ee-server-ha-postgres.yml`. The Bitbucket Data Center guide also links `renovate-ee-simple.yml`. These files are not in the repository at commit `e0b0aba1cf7c`.

Sources: `renovate-ce-ee/examples/README.md:L20-L25`, `renovate-ce-ee/docs/setup-for-bitbucket-data-center.md:L306`, `renovate-ce-ee/examples/docker-compose/docker-compose-renovate-enterprise.yml`, `renovate-ce-ee/examples/env/` (all files), `renovate-ce-ee/examples/docker-compose/docker-compose-nginx.yml`.

## 7.19 License, purchase and support

**License key.** Renovate EE needs these variables:

| Variable | Containers | Value |
| --- | --- | --- |
| `MEND_RNV_ACCEPT_TOS` | Server, Worker, Web UI | `y`, the consent to the Mend Terms of Service |
| `MEND_RNV_LICENSE_KEY` | Server, Worker, Web UI | An Enterprise license key. The Web UI does not start without it. |
| `MEND_RNV_ACTIVATION_KEY` | Server | Only for the Remediate integration |

The documentation tells you to contact Mend at http://mend.io for an Enterprise license key. The HA page links to `https://www.mend.io/renovate-enterprise/` for the Enterprise license. The comment in the EE `values.yaml` points to the Community Edition form (`https://www.mend.io/renovate-community/`) and a delay of up to 24 hours. The documentation does not explain this difference.

The use of the images follows the Mend Terms of Service (`https://www.mend.io/terms-of-service/`). `GET /system/v1/status` returns a `license` object. The sources do not document its fields. They also do not document the license validation method, the expiry behavior or the behavior without network access.

**Purchase, price and trial.** The Mend product page has the link "Schedule a Demo". The Mend page `https://www.mend.io/pricing/` shows "Mend Renovate Enterprise" with the price "Up to $250 per dev/ per year". The page HTML that a curl fetch saved on 2026-11-28 contains this text verbatim (`spec/data/07-ee/web-verify/pricing.html`). The page does not tell if the price is for Enterprise Cloud or for self-hosted EE. The repositories and the docs.mend.io pages give no price. The price unit is the "Contributing Developer". The page defines this term as an employee or contractor who uses the Mend web UI, or who writes or changes the scanned code. Neither page describes a trial. The repository documentation does not describe a trial.

**Support and edition differences.** The Mend documentation table compares CE and EE:

| Feature | Community Edition | Enterprise Edition |
| --- | --- | --- |
| Automatic schedule of Renovate jobs | Yes | Yes |
| Response to repository activity | Yes | Yes |
| Server limit | 1 server | Unlimited servers |
| Merge Confidence Workflows | Not included | Included |
| Mend.io Helpdesk support | Not included | Included |

The Mend product page also describes "dedicated customer success and engineering support with defined SLAs". The SLA terms are not on the page. Section 9 compares all editions and their license terms.

Sources: `renovate-ce-ee/docs/configuration-options.md:L41-L57`, `renovate-ce-ee/docs/high-server-availability.md:L9-L10`, `renovate-ce-ee/docs/web-ui.md:L36-L49`, `renovate-ce-ee/docs/overview.md:L66-L68`, `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L4-L17`, `renovate-ce-ee/docs/openapi-enterprise.yaml` (schema `Status`); https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28); https://www.mend.io/renovate-enterprise/ (redirects to https://www.mend.io/mend-renovate/; page text fetched with curl, accessed 2026-11-28); https://www.mend.io/pricing/ (page HTML fetched with curl and saved at spec/data/07-ee/web-verify/pricing.html, accessed 2026-11-28).

## 7.20 Limits and documentation inconsistencies

**Limits.**

| Limit | Value |
| --- | --- |
| Server replicas with SQLite | 1 |
| Primary check interval | 30 seconds |
| Queue entries for each repository | 1 at a time |
| Worker execution timeout | 60 minutes (default) |
| Worker loop wait on an empty queue | 1 second |
| Queue name | `^[a-z0-9_-]{1,64}$`; reserved `main`, `all`, `null` |
| API page size (`limit`) | 1 to 10000 |
| GraphQL page size (`first`) | 1 to 10000, default 50 |
| Job queue and task queue APIs | 100 items |
| RBAC scope cache | 5 minutes |
| RBAC identity cache | 8 hours |
| Log retention | 30 days (default) |
| History table retention | 120 days (default) |
| Disk usage warning | 70 percent (default) |
| Version mismatch escalation | 60 minutes (default) |
| Chart grace period (Server and Worker) | 60 seconds |
| Chart resources (each container) | requests 512Mi and 10m CPU; limits 4096Mi and 2000m CPU |
| Kafka | Only messages with level `INFO` or higher; the topic must exist |
| Package index | Only after successful jobs; no backfill; only enabled repositories in enabled organizations |
| RBAC platforms | GitHub and Bitbucket Data Center only |
| Web UI native authentication | GitHub only |

**Inconsistencies in the sources.** The sources disagree on these facts. This section gives both values.

| Topic | Source A | Source B |
| --- | --- | --- |
| Variable for `forkProcessing` | `MEND_RNV_FORK_PROCESSING` (`configuration-options.md` L432) | `MEND_RENOVATE_FORKS_PROCESSING` (EE chart `server-deployment.yaml` L293, CE chart `deployment.yaml` L306) |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` and `disabled` repositories | Not run on `disabled` repositories (`configuration-options.md` L323, L349-L351) | Adds jobs for all repositories, also `disabled` ones (`configuration-options.md` L176) |
| Empty `MEND_RNV_API_RBAC_BYPASS_USERS` | Only the Server API secret can access the routes (`configuration-options.md` L220) | Other tokens go to the normal RBAC resolution (OpenAPI scheme `rbacBypassUser`) |
| Helm image key for the Server | `image.tag` (example in `high-server-availability.md` L52-L63) | `image.version` (chart `values.yaml` L89 and templates) |
| LibYears refresh default | `20 * * * *` (`api.md`, OpenAPI) | `50 * * * *` (chart comment) |
| `MEND_RNV_MC_TOKEN` default | `off` (`configuration-options.md`) | `auto` (`renovate-server-config.env`) |
| Default cleanup directories | 4 directories with `/opt/containerbase` (`configuration-options.md`) | 3 directories without it (Worker image environment, chart comment) |
| `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` value | `enabled` (`api.md`) | `true` (OpenAPI) |
| Highest job priority | `onboarding-update` (text in `advanced.md`) | `api-request` with 130 (excerpt in `advanced.md`) |
| HOT scheduler status `new` | `configuration-options.md` | Not in the `RepositoryStatus` enum |
| Example files | `renovate-ee-simple.yml`, `renovate-ee-server-ha-postgres.yml` (`examples/README.md`; `setup-for-bitbucket-data-center.md` also links `renovate-ee-simple.yml`) | Not in the repository |
| Chart image digest | amd64 platform digest (chart) | Index digest (Docker Compose example) |
| License comment | CE registration form (EE `values.yaml`) | "contact Mend" (documentation) |
| GitHub `triage` role | `repo:read` (`rbac.md` table) | `repo:write` (OpenAPI scope text: "Direct `Write`, `Triage` or `Admin` role access") |
| `MEND_RNV_WORKER_CLEANUP` placement | "Other Server Config Options" (`configuration-options.md`) | Worker variable (chart) |

**Gaps.** The sources give no procedure to move a CE installation to EE. They do not tell if EE can use a CE database. (Not documented.) Section 9.5.2 maps the CE chart keys to the EE chart keys.

Sources: all sources of Sections 7.1 to 7.19; renovate-ce-ee/docs/README.md:L34 (the only migration guide is from Renovate On-Premises to CE); renovate-ce-ee/docs/migrating-to-renovate-ce.md:L1.

---

[Contents](README.md) | Previous: [Section 6](06-mend-renovate-ce.md) | Next: [Section 8](08-mend-renovate-cloud.md)
