# 9. Configuration reference

This part is the full reference of the Plumbline configuration. It gives each key of the YAML file with its type, default, environment variable and rules. It also gives the secret files, the schema of the Renovate configuration layers of the jobs, and the worker queues and pools in the file.

Section 9.4 maps each variable of the Mend products (Renovate spec Appendix C) to a Plumbline key, or marks it "not applicable". This part owns one undocumented item, U-45 (Section 9.9). The other parts own the behavior behind each key. Each table names that part.

## 9.1 Layers and precedence

Plumbline has no custom resources. The configuration has three layers (ADR-016):

| Layer | Content | Writer | Read | Change |
| --- | --- | --- | --- | --- |
| 1. Environment | `PLUMBLINE_ROLE`, `PLUMBLINE_CONFIG_FILE`, secret file paths, scalar overrides, libpq `PG*` names | Chart (Deployment `env`) | At process start | Rolling restart |
| 2. YAML file | All sections of Section 9.2 | Helm values `config`, rendered into the ConfigMap `plumbline-config`, key `config.yaml` | At process start | Rolling restart through a checksum annotation |
| 3. Database objects | Worker queues, queue assignments and API keys that the API manages | EE System API, Plumbline API, UI | At each use | Immediate |

Rules:

- For a scalar key, the environment variable wins over the YAML file. The YAML file wins over the built-in default.
- Lists of objects, maps and Renovate configuration objects have no environment form, except the names in Section 9.3 that take JSON. Only the YAML file sets them.
- Queues and assignments that the YAML file declares win over the database. The API cannot change them (Section 9.6).
- Plumbline has no hot reload. A changed ConfigMap changes the checksum annotation of each Deployment, and Kubernetes then restarts the Pods (ADR-016).
- All roles read the same file. Each role uses only the sections in the table below. Each role gets only its own secret files (ADR-013).
- Plumbline never reads a `MEND_RNV_*` variable. At start, it logs one warning for each such variable in its environment, with the Plumbline name from Section 9.4 (ADR-011).

| Section | `plumbline-webhook` | `plumbline-api` | `plumbline-controller` | `depot-http` |
| --- | --- | --- | --- | --- |
| `schemaVersion`, `platform`, `timeZone`, `server`, `database` | yes | yes | yes | `schemaVersion`, `server` |
| `github`, `gitlab`, `bitbucket` | — | identity calls only | yes | — |
| `sync`, `schedulers`, `tenants`, `pools`, `repositoryRules`, `limits`, `rateLimits` | — | read-only views | yes | — |
| `webhook` | yes | event map | — | — |
| `queues`, `assignments` | — | yes | yes (reconcile at each lease take) | — |
| `depot` | — | `depot.http` administration part | `depot.kv`, `depot.state`, URLs, `depot.http.replicaService`, `depot.http.replicas` | `depot.http`, `depot.mergeConfidence` |
| `api`, `rbac`, `ui`, `events` | — | yes | — | — |
| `logStore`, `retention` | — | yes | yes | — |

### Code reuse from the owner's prototype (OD-1)

The owner decided on 2026-11-28 to reuse the code of the prototype `h3xcat/renovate-orchestrator` (OD-1). For the package `internal/config`, Plumbline does this:

| Part of the prototype | Plumbline |
| --- | --- |
| A list of all problems, reported in one error at the end (prototype:internal/config/config.go:L233-L235, L422-L424) | Reuse. Section 9.8 uses the same pattern (ADR-016). |
| Strict integers: a bad number is an error, not a fallback (prototype:internal/config/config.go:L394-L408) | Reuse for all numbers and durations. |
| PEM parse of PKCS#1 and PKCS#8 RSA keys (prototype:internal/config/config.go:L174-L193) | Reuse for `github.appKeyFile`. |
| `DeriveGitHost` for github.com, GHE.com and GHES (prototype:internal/config/config.go:L152-L172) | Reuse for `platform.webUrl`. |
| Branch prefixes that extend the default `renovate/` (prototype:internal/config/config.go:L341-L366) | Reuse for `webhook.branchPrefixes`. Plumbline does not offer the literal `none` ([Section 4.5](04-discovery-scheduling.md)). |
| `PUSH_TRIGGER`, `PUSH_TRIGGER_EXTRA_PATTERNS`, `CHECK_TRIGGER` (prototype:internal/config/config.go:L312-L382) | Reuse as `webhook.pushTrigger`, `webhook.pushExtraPatterns` and `webhook.checkTrigger` (Section 4.5). |
| `parseBool` with `1`, `yes` and `on` (prototype:internal/config/config.go:L221-L231) | Change: only `true` and `false` (Section 9.8). |
| Configuration only from the environment | Change: YAML file plus environment overrides. |
| `ACR_*` and `AZURE_*` (Azure workload identity) | Drop from v1. OD-1 allows an optional registry credential provider later. |
| `REGISTRY_<N>_*` and `RENOVATE_HOST_RULES` (prototype:internal/config/config.go:L44-L97, L384-L392) | Drop: tenant host-rule files (`tenants[].hostRulesFile`). |
| `TRIGGER_TOKEN` | Drop: the server API secret and API keys ([Section 8.2](08-auth-rbac-ui.md)). |
| `SCHEDULE_EVERY_MINUTES`, `RUN_FULL_ON_STARTUP`, `WORKER_CONCURRENCY`, `JOB_TIMEOUT_MINUTES` | Drop: `schedulers`, `sync.enqueueOnStartup`, `limits`. |

Sources: ADR-011; ADR-013; ADR-016; ADR-027; OD-1; P2 Appendix B.1; prototype:internal/config/config.go:L1-L471; design.md Part C.5.

## 9.2 YAML file schema

### Notation

| Type | Format |
| --- | --- |
| `string` | A YAML string |
| `int` | A decimal integer |
| `number` | A decimal number, for example `0.5` |
| `bool` | `true` or `false` only |
| `duration` | A Go duration, for example `90s`, `10m`, `12h` |
| `days` | An integer number of days, as the EE `*_TTL_DAYS` names |
| `quantity` | A Kubernetes quantity, for example `4Gi`, `500m` |
| `cron` | A cron expression with five fields ([Section 4.4](04-discovery-scheduling.md) gives the syntax) |
| `scheduler` | `off`, `always` or a `cron` value |
| `path` | An absolute file path |
| `url` | An absolute URL |
| `list<T>` | A YAML sequence of `T`. The environment form is a comma-separated list. |
| `map<K,V>` | A YAML mapping |
| `object` | Renovate configuration data (Section 9.5). The only free-form type. |
| `enum(a, b)` | One of the listed values |

In the tables, "—" in the environment column means: no environment form. "required" in the default column means: the start fails without a value. "M7" marks a key that only milestone M7 uses (ADR-017). The rule column names the part that owns the behavior of a key.

### Top level

```yaml
schemaVersion: 1
platform: {}
github: {}
gitlab: {}          # M7
bitbucket: {}       # M7
timeZone: UTC
server: {}
database: {}
sync: {}
schedulers: {}
webhook: {}
tenants: []
pools: []
queues: []
assignments: {}
repositoryRules: []
depot: {}
rateLimits: {}
limits: {}
api: {}
rbac: {}
ui: {}
events: {}
logStore: {}
retention: {}
```

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `schemaVersion` | `int` | required | — | Must be `1`. A later release that changes the file format increments it. |
| `timeZone` | `string` (IANA zone) | `UTC` | `PLUMBLINE_TIME_ZONE` | Time zone of all cron keys (U-04, Section 4.4) |

### `platform`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `platform.type` | `enum(github, gitlab, bitbucket-server)` | `github` | `PLUMBLINE_PLATFORM` | EE values (EE-002). Before M7, only `github` starts (OD-2). |
| `platform.endpoint` | `url` | `https://api.github.com/` | `PLUMBLINE_ENDPOINT` | Must end with `/` (EE-002). GHES: `https://<host>/api/v3/` (M7). |
| `platform.webUrl` | `url` | Derived from `platform.endpoint` | — | Base of the platform links in the UI. The prototype rule `DeriveGitHost` derives it. |
| `platform.jobCredential` | `enum(project-token, bot-token)` | `project-token` | `PLUMBLINE_PLATFORM_JOB_CREDENTIAL` | M7. Only for `gitlab` and `bitbucket-server`; GitHub ignores it. `project-token`: for each job, the controller makes a short-lived token for the one project and revokes it at the job end. If the platform or the role of the bot cannot make the token, the job ends with `access-token-error`. Plumbline does not fall back by itself. `bot-token`: the job gets the token of the bot user, as in EE ([Section 5.5](05-execution.md), ADR-032). |

### `github`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `github.appId` | `int` | required for `github` | `PLUMBLINE_GITHUB_APP_ID` | EE-003 |
| `github.appKeyFile` | `path` | `/etc/plumbline/secrets/github-app/private-key.pem` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | PKCS#1 or PKCS#8 RSA key. Only the controller mounts it (EE-003, ADR-013). |
| `github.botUserId` | `int` | `0` | `PLUMBLINE_GITHUB_BOT_USER_ID` | `0`: the controller reads it through the authenticated App API at start (EE-005). |
| `github.rebasePaginationLinks` | `bool` | `false` | `PLUMBLINE_GITHUB_REBASE_PAGINATION_LINKS` | M7, GHES. `true` adds `RENOVATE_X_REBASE_PAGINATION_LINKS=true` to the job `env` file (EE-006, U-45). |
| `github.githubComTokenFile` | `path` | `""` | `PLUMBLINE_GITHUB_COM_TOKEN_FILE` | M7. A read-only github.com token for changelogs if the platform is not github.com. It goes into a job host rule (EE-007, Section 4.1). |

### `gitlab` and `bitbucket` (M7)

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `gitlab.patFile` | `path` | `""` | `PLUMBLINE_GITLAB_PAT_FILE` | GitLab bot token (EE-008). With `platform.jobCredential: project-token`, only the controller uses it, to make and revoke the token of each job. With `bot-token`, each job gets it (ADR-032). |
| `bitbucket.user` | `string` | `""` | `PLUMBLINE_BITBUCKET_USER` | Bitbucket Data Center bot user (EE-009) |
| `bitbucket.patFile` | `path` | `""` | `PLUMBLINE_BITBUCKET_PAT_FILE` | HTTP token of the bot user (EE-009). The rule of `gitlab.patFile` for `platform.jobCredential` applies (ADR-032). |

### `server`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `server.httpPort` | `int` | `8080` | `PLUMBLINE_SERVER_PORT` | Plain HTTP listener of `plumbline-webhook` and `plumbline-api` (EE-036, EE-192) |
| `server.httpsPort` | `int` | `8443` | `PLUMBLINE_SERVER_HTTPS_PORT` | Only with an HTTPS configuration ([Section 11.8](11-security.md), EE-206) |
| `server.httpDisabled` | `bool` | `false` | `PLUMBLINE_HTTP_SERVER_DISABLED` | `true` needs an HTTPS configuration (EE-207, U-45) |
| `server.httpsConfigFile` | `path` | `""` | `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` | JSON subset of the EE `ServerHttpsConfig` (Section 11.8). `PLUMBLINE_SERVER_HTTPS_CONFIG` wins over it (Section 9.3). |
| `server.clientHttpsConfigFile` | `path` | `""` | `PLUMBLINE_CLIENT_HTTPS_CONFIG_PATH` | JSON subset of `ClientHttpsOptions`. It adds CAs to the system list (EE-208). `PLUMBLINE_CLIENT_HTTPS_CONFIG` wins over it. |
| `server.internalCaFile` | `path` | `/etc/plumbline/ca/ca.crt` | `PLUMBLINE_SERVER_INTERNAL_CA_FILE` | The internal CA of `depot-kv`, `depot-http` and the job API (Q14). The file can hold more than one certificate, for a CA change. The controller writes its PEM text into each job Secret as the key `ca.crt` (ADR-027, [Section 5.2](05-execution.md)). |
| `server.metricsPort` | `int` | `9090` | `PLUMBLINE_SERVER_METRICS_PORT` | Each role ([Section 10.4](10-operations.md)) |
| `server.jobApiPort` | `int` | `8444` | `PLUMBLINE_SERVER_JOB_API_PORT` | `plumbline-api`, TLS only ([Section 7.5](07-api-reporting-events.md)) |
| `server.jobApiCertFile` | `path` | `/etc/plumbline/tls/job-api/tls.crt` | `PLUMBLINE_SERVER_JOB_API_CERT_FILE` | Certificate of the job API |
| `server.jobApiKeyFile` | `path` | `/etc/plumbline/tls/job-api/tls.key` | `PLUMBLINE_SERVER_JOB_API_KEY_FILE` | Key of the job API |
| `server.jobApiUrl` | `url` | `https://plumbline-api.plumbline.svc:8444` | `PLUMBLINE_SERVER_JOB_API_URL` | The value of `job-api` in each job Secret (I-01), without a trailing `/`. The URL has no path, query or fragment: the wrapper adds the paths `/job/v1/...` of Section 7.5. |
| `server.requestLogger` | `bool` | `false` | `PLUMBLINE_REQUEST_LOGGER_ENABLED` | Each inbound API request at level `debug`, without credentials (EE-101) |
| `server.leaderLease.ttl` | `duration` | `15s` (initial) | `PLUMBLINE_SERVER_LEADER_LEASE_TTL` | ADR-005, U-18 |
| `server.leaderLease.renewEvery` | `duration` | `5s` (initial) | `PLUMBLINE_SERVER_LEADER_LEASE_RENEW_EVERY` | Must be less than half of `ttl` |
| `server.shutdownGrace` | `duration` | `20s` (initial) | `PLUMBLINE_SERVER_SHUTDOWN_GRACE` | Time to finish open HTTP requests after `SIGTERM`. It includes the drain delay of Section 10.1.4. Job Pods do not depend on it (U-15). |

### `database`

The connection uses the libpq names `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSFILE`, `PGSSLMODE` and `PGSSLROOTCERT`. The driver `pgx` reads them (EE-092; the prototype uses the same names, prototype:internal/config/config.go:L99-L102). Each role has its own database role ([Section 3.2](03-data-model.md)).

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `database.maxConnections` | `int` | Initial: controller 8, api 16, webhook 4 | `PLUMBLINE_DB_MAX_CONNS` | Pool size of each process (Section 3.1) |
| `database.iamAuth` | `bool` | `false` | `PLUMBLINE_POSTGRES_IAM_AUTH_ENABLED` | M7 only (EE-093, partial). `true` stops the start before M7. |

`PGSSLMODE` must be `verify-full` or `verify-ca`. Other values stop the start, except with `PLUMBLINE_DEV_MODE=true`.

### `sync`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `sync.cron` | `cron` | `0 0,4,8,12,16,20 * * *` | `PLUMBLINE_CRON_APP_SYNC` | App Sync (EE-015, [Section 4.2](04-discovery-scheduling.md)) |
| `sync.onStartup` | `bool` | `true` | `PLUMBLINE_SYNC_ON_STARTUP` | Leader only (EE-016) |
| `sync.enqueueOnStartup` | `enum(enabled, discovered, disabled)` | `discovered` | `PLUMBLINE_ENQUEUE_JOBS_ON_STARTUP` | Leader only (EE-019) |
| `sync.mode` | `enum(bulk, batch)` | `bulk` | `PLUMBLINE_SYNC_MODE` | GitHub only (EE-017) |
| `sync.batchSize` | `int` (1 or more) | `1` | `PLUMBLINE_SYNC_BATCH_SIZE` | Installations in each App Sync task (U-41) |
| `sync.autodiscoverFilter` | `list<string>` | `[]` (all repositories) | `PLUMBLINE_AUTODISCOVER_FILTER` | The CLI `autodiscoverFilter` format: globs or `/RE2/` (EE-018). Use the YAML form for a pattern with a comma. |
| `sync.forkProcessing` | `enum(enabled, disabled, managed)` or `""` | `""` | `PLUMBLINE_FORK_PROCESSING` | One name only. An unknown value stops the start (EE-022, U-37, Section 4.3). |
| `sync.redeliverFailed` | `bool` | `true` | `PLUMBLINE_SYNC_REDELIVER_FAILED` | Redelivery of failed GitHub deliveries at each sync (Section 4.2) |

### `schedulers`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `schedulers.hot` | `scheduler` | `0 * * * *` | `PLUMBLINE_CRON_JOB_SCHEDULER_HOT` | EE-024 |
| `schedulers.cold` | `scheduler` | `10 0 * * *` | `PLUMBLINE_CRON_JOB_SCHEDULER_COLD` | EE-025 |
| `schedulers.capped` | `scheduler` | `20 0 * * 0` | `PLUMBLINE_CRON_JOB_SCHEDULER_CAPPED` | EE-026 |
| `schedulers.all` | `scheduler` | `30 0 1 * *` | `PLUMBLINE_CRON_JOB_SCHEDULER_ALL` | EE-027 (EE value, not the CE value) |
| `schedulers.spread` | `duration` | `10m` (initial) | `PLUMBLINE_SCHEDULER_SPREAD` | Random delay of each scheduled job. `0` turns it off (ADR-004). |
| `schedulers.alwaysMinInterval` | `duration` | `5m` | `PLUMBLINE_SCHEDULER_ALWAYS_MIN_INTERVAL` | Minimum time between two starts for `always` (U-05) |
| `schedulers.libyearsRepair` | `scheduler` (`off` or `cron`) | `20 * * * *` | `PLUMBLINE_CRON_LIBYEARS_MV_REFRESH` | LibYears repair task (EE-150, U-49) |
| `schedulers.remediate.enabled` | `bool` | `false` | `PLUMBLINE_REMEDIATE_ENABLED` | OSV scheduler for `remediate` jobs (EE-214 to EE-219, class B substitute; [Section 4.11](04-discovery-scheduling.md)) |
| `schedulers.remediate.minSeverity` | `enum(LOW, MODERATE, HIGH, CRITICAL)` | `HIGH` | `PLUMBLINE_REMEDIATE_MIN_SEVERITY` | Default of Q5 (EE-217). The values of the GitHub advisories, as Renovate reads them (renovate/lib/workers/repository/process/vulnerabilities.ts:L764-L796). The CVSS level `MEDIUM` counts as `MODERATE` ([Section 4.11](04-discovery-scheduling.md)). |
| `schedulers.remediate.cron` | `cron` | `15 * * * *` (initial) | `PLUMBLINE_CRON_REMEDIATE_SCAN` | Time of the OSV scan |
| `schedulers.remediate.spread` | `duration` | `10m` (initial) | `PLUMBLINE_REMEDIATE_SPREAD` | As `schedulers.spread` |
| `schedulers.remediate.preset` | `object` | Section 4.11 | — | Overlay of the jobs with the reason `remediate` (EE-216) |
| `schedulers.remediate.orgs` | `map<string,object>` | `{}` | — | `minSeverity` and `preset` for one organization. They win over the tenant and the global values (EE-216, EE-217). A key must be an organization of some `tenants[].orgs`, compared without case; two keys that are equal without case are refused (ADR-039). |

### `webhook`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `webhook.secretFile` | `path` | `/etc/plumbline/secrets/webhook/secret` | `PLUMBLINE_WEBHOOK_SECRET_FILE` | Required for the webhook role. 32 bytes or more. No default value; `renovate` stops the start (EE-038). |
| `webhook.skipSignatureVerification` | `bool` | `false` | `PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | Only with `PLUMBLINE_DEV_MODE=true` (EE-038) |
| `webhook.baseBranches` | `list<string>` | `[]` | `PLUMBLINE_WEBHOOK_BASE_BRANCHES` | Added to `master`, `main`, `develop` (EE-039) |
| `webhook.branchPrefixes` | `list<string>` | `[]` | `PLUMBLINE_WEBHOOK_BRANCH_PREFIXES` | Added to `renovate/` (EE-040) |
| `webhook.pushTrigger` | `enum(config, package-files, any)` | `package-files` | `PLUMBLINE_WEBHOOK_PUSH_TRIGGER` | Which base-branch pushes start a job (Section 4.5) |
| `webhook.pushExtraPatterns` | `list<string>` | `[]` | `PLUMBLINE_WEBHOOK_PUSH_EXTRA_PATTERNS` | More path globs for `pushTrigger` (Section 4.5) |
| `webhook.checkTrigger` | `enum(renovate-branches, off)` | `renovate-branches` | `PLUMBLINE_WEBHOOK_CHECK_TRIGGER` | Check and status events on bot branches (Section 4.5) |
| `webhook.disabledReposHandling` | `enum(minimal, full)` | `minimal` | `PLUMBLINE_WEBHOOK_DISABLED_REPOS_HANDLING` | EE-041 |
| `webhook.debounce` | `duration` | `10s` (initial) | `PLUMBLINE_WEBHOOK_DEBOUNCE` | `not_before` delay of webhook jobs (ADR-004) |
| `webhook.url` | `url` | `""` | `PLUMBLINE_WEBHOOK_URL` | M7. GitLab and Bitbucket Data Center hook URL (EE-010) |
| `webhook.adminTokenFile` | `path` | `""` | `PLUMBLINE_ADMIN_TOKEN_FILE` | M7. Token that adds and repairs the hooks (EE-010) |

### `tenants`

A tenant is one trust domain: one set of organizations with the same credentials and trust tier ([Section 6.3](06-depot.md)). Each entry:

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `id` | `string` (`^[a-z][a-z0-9-]{0,31}$`) | required | Unique. The depot-kv prefix is `plb:<id>:` (ADR-009). A value that matches this pattern also meets the tenant ID rule of Section 6.3 and the `CHECK` of `tenant.id` ([Section 3.2](03-data-model.md)). |
| `orgs` | `list<string>` | required | Exact organization names. An organization is in one tenant only. |
| `trustTier` | `enum(trusted, untrusted)` | `trusted` | `untrusted`: depot-kv read-only for all jobs of the tenant (ADR-009, Q6). The controller applies it as the rule `trust: untrusted` of Section 6.3 for each repository of the tenant. |
| `maxConcurrentJobs` | `int` | `2` | Cap of active jobs of the tenant (Q16, [Section 4.9](04-discovery-scheduling.md)) |
| `hostRulesFile` | `path` | `""` | JSON array of Renovate host rules with credentials, for example the read-only GHCR token (ADR-008, Q8; Renovate spec Section 10.4 R5) |
| `renovateSecretsFile` | `path` | `""` | JSON object for the Renovate option `secrets` (Renovate spec Section 10.4) |
| `presetRepositories` | `list<string>` | `[]` | At most 5 values of the form `<owner>/<repo>`. Each `<owner>` must be an organization in `orgs` of the tenant. The controller mints the preset token with read access for these repositories ([Section 5.5.8](05-execution.md), ADR-008). If test T13 fails, the configuration load refuses the key at start. |
| `privateKeyFile` | `path` | `""` | `privateKey` for `encrypted` values (EE-237) |
| `npmrcFile` | `path` | `""` | `npmrc` (EE-230) |
| `jobEnvFile` | `path` | `""` | `KEY=VALUE` lines with secret values. Only the names `PIP_INDEX_URL` and `RENOVATE_X_*` (EE-231). |
| `renovateConfig` | `object` | `{}` | Tenant layer of the Renovate configuration (Section 9.5) |
| `remediate` | `object` | not set | The keys `enabled`, `minSeverity`, `spread` and `preset` of `schedulers.remediate`. They win for the tenant (EE-217, Section 4.11). `cron` and `orgs` are refused (ADR-039). |
| `mergeConfidence` | `bool` | `false` | Tenant switch of the Merge Confidence pass-through (ADR-024) |

The controller mounts all tenant files from Secrets of Terraform (ADR-020). No other role gets them.

### `pools`

A pool runs jobs in Kata microVMs. It replaces the EE Worker subscription (EE-055, ADR-004). Each entry:

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `name` | `string` (`^[a-z0-9-]{1,32}$`) | required | Unique. Pod label `plumbline.h3x.cat/pool`. |
| `queues` | `list<string>` | `[main]` | Queue names, or `all` for every queue (EE-055). A name that is not `main`, `all` or a declared queue gives a warning, because the API can make it later. An exec pool (Section 9.5) can list only queues of the `queues` section of this file, not `main` and not `all` (TM-23, [Section 11.5](11-security.md)). |
| `class` | `enum(s, m, l)` | `limits.defaultClass` | Size class ([Section 5.6](05-execution.md)) |
| `image` | `string` | required | `ghcr.io/coderpunch/plumbline-job:<version>@sha256:<64 hex>`. Must match the admission pattern ([Section 5.8](05-execution.md)). The controller refuses an image with an unsupported CLI version label (EE-061, U-38). Version 1 needs an image that the controller and the kubelet can read without credentials, as the public `ghcr.io/coderpunch/plumbline-job`. No key holds a registry token (design decision, ADR-035). A later version can add registry credentials with their own design. |
| `imageVariant` | `enum(slim, full)` | `slim` | `full` needs the second admission pattern and gives `binarySource: global` (EE-071, ADR-007, Section 5.4) |
| `maxConcurrentJobs` | `int` | `limits.clusterMaxJobs` | Cap of active jobs of the pool |
| `packageIndex` | `bool` | `true` | Index the packages of each job of the pool (EE-156) |
| `jobTimeoutMinutes` | `int` (1 to 50) | `limits.jobTimeoutMinutes` | EE-064, Section 5.6 |
| `renovateConfig` | `object` | `{}` | Pool layer. The only layer that can hold the exec options (Section 9.5). |
| `env` | `map<string,string>` | `{}` | Non-secret values for the job `env` file. Names: `RENOVATE_X_*`, `NODE_OPTIONS`, `RENOVATE_NODE_OPTIONS`, `RENOVATE_NODE_ARGS`, `PIP_INDEX_URL` (I-01, EE-070, ADR-033) |
| `depot.kv` | `enum(rw, ro, off)` | `rw` | Access to `depot-kv`. A pool with exec options must set `ro` or `off` (ADR-009, Q6, [Section 6.8](06-depot.md)). |
| `depot.http` | `bool` | `true` | `URL_REPLACE_*` and OSV through `depot-http` (Section 6.8) |
| `depot.state` | `bool` | `true` | Restore and upload of the repository cache (Section 6.8) |
| `depot.mergeConfidence` | `bool` | `false` | Pool switch of the Merge Confidence pass-through (ADR-024) |
| `outboundProxy` | `object` | not set | `httpProxy`, `httpsProxy`, `noProxy` for the job (EE-012, Section 6.8) |
| `egress` | `enum(public443, allowlist)` | `public443` | Network profile ([Section 5.7](05-execution.md), ADR-010). `allowlist` needs test T6. |
| `dryRun` | `enum(full)` | not set | `full`: the controller writes the fixed key `dryRun: full` into `config.json` of each job of the pool ([Section 5.4.1](05-execution.md)). Only for the measurement pools of the dry-run stage before a cut-over ([Section 12.9.3](12-h3xinfra-deployment.md)). No `renovateConfig` layer can set `dryRun`. A dry-run job writes no repository cache, so the wrapper skips the upload ([Section 6.2](06-depot.md)). |

Plumbline refuses the names `RENOVATE_X_EXEC_GPID_HANDLE` and `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL` in `env`. The job image sets the first one (ADR-007). The controller sets the Merge Confidence endpoint (ADR-024).

The wrapper sets five names for the internal CA at run time: `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE` and `NODE_EXTRA_CA_CERTS` (ADR-027, [Section 5.3](05-execution.md)). They are fixed names of the wrapper. They are not on the allowlist, so `env` and `tenants[].jobEnvFile` cannot set them.

Plumbline also refuses, in `env` and in `tenants[].jobEnvFile`, each `RENOVATE_X_*` name that the pinned CLI converts to a configuration option. In the current CLI, these names are `RENOVATE_X_AUTODISCOVER_REPO_SORT`, `RENOVATE_X_AUTODISCOVER_REPO_ORDER`, `RENOVATE_X_DOCKER_MAX_PAGES`, `RENOVATE_X_DELETE_CONFIG_FILE`, `RENOVATE_X_S3_ENDPOINT`, `RENOVATE_X_S3_PATH_STYLE`, `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`, `RENOVATE_X_MERGE_CONFIDENCE_SUPPORTED_DATASOURCES` and `RENOVATE_X_REPO_CACHE_FORCE_LOCAL` (renovate/lib/workers/global/config/parse/env.ts:L159-L189). The reason: the CLI merges the environment configuration over the file configuration (renovate/lib/workers/global/config/parse/index.ts:L109-L123). Thus, such a name can change a key of `config.json` that Section 5.4 fixes. Set such an option in `pools[].renovateConfig` instead, if Section 9.5 allows it. `tools/renovate-schema` reads these names from `dist/workers/global/config/parse/env.js` of the pinned CLI image into `internal/config/renovate/cli-names-extract.json`. CI makes the file again and fails on a difference, and a test fails when the refused list does not match it.

### `queues`

Declared worker queues (EE-050). Section 9.6 gives the rules. Each entry:

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `name` | `string` (`^[a-z0-9_-]{1,64}$`) | required | Not `main`, `all` or `null` (renovate-ce-ee/docs/openapi-enterprise.yaml:L2344-L2363). `main` always exists. |
| `description` | `string` | `""` | EE-050 |
| `locked` | `bool` | `true` | Delete guard. A new EE queue is also locked (r1 EE-124). |

### `assignments`

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `assignments.orgs` | `map<string,string>` | `{}` | Organization to queue. The queue must be a named queue, not `main`, `all` or `null` (EE-052; renovate-ce-ee/docs/openapi-enterprise.yaml:L2372-L2381). |
| `assignments.repos` | `map<string,string>` | `{}` | `<org>/<repo>` to queue. A named queue or `main` (EE-053; renovate-ce-ee/docs/openapi-enterprise.yaml:L2382-L2390). |

### `repositoryRules`

Rules change settings for a set of repositories (ADR-016). For each field, the rule that wins among the rules that match and set the field gives the value. The order is: exact rules win over glob rules; within the same kind, higher `precedence` wins, then the later rule in the file. Each entry:

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `name` | `string` (`^[a-z][a-z-]{0,30}$`) | required with `schedule` | Names the rule schedulers, for example `cold-<name>` (Section 4.4) |
| `match` | `list<string>` | required | `<org>/<repo>` names, or globs in the `autodiscoverFilter` format. A rule with only exact names is an exact rule. |
| `precedence` | `int` | `0` | A higher value wins |
| `enabled` | `bool` | not set | `false`: no jobs for the repository (Section 4.3) |
| `class` | `enum(s, m, l)` | not set | Size class override |
| `jobTimeoutMinutes` | `int` (1 to 50) | not set | Section 5.6 |
| `trust` | `enum(untrusted)` | not set | `untrusted`: depot-kv read-only for the repositories of the rule (rule 3 of the read-only rules of [Section 6.3](06-depot.md)). A rule can lower the trust tier, never raise it. |
| `schedule.hot`, `.cold`, `.capped`, `.all` | `scheduler` | not set | Scheduler value for the repositories (Section 4.4) |
| `priorityOffset` | `int` (-50 to 50) | `0` | Added to the job priority (Section 4.6) |
| `renovateConfig` | `object` | `{}` | Rule layer (Section 9.5) |
| `hostRulesFiles` | `list<path>` | `[]` | More host-rule files with credentials. The set of files of one rule makes one more trust domain, `<tenant id>.<credentialSetId>` (r2 §8.2 I4, [Section 6.3](06-depot.md)). |

### `depot`

[Section 6.8](06-depot.md) gives the default block of these keys.

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `depot.kv.enabled` | `bool` | `true` | `PLUMBLINE_DEPOT_KV_ENABLED` | L1 package cache (ADR-009) |
| `depot.kv.address` | `string` | `depot-kv.plumbline.svc:6379` | `PLUMBLINE_DEPOT_KV_ADDRESS` | `host:port` without a scheme, port 1 to 65535 (CHK-22). The connection always uses TLS (`rediss://`). (Design decision, ADR-036.) |
| `depot.kv.adminUser` | `string` | `plumbline-admin` | `PLUMBLINE_DEPOT_KV_ADMIN_USER` | Valkey user of the controller (Section 6.2) |
| `depot.kv.adminPasswordFile` | `path` | `/etc/plumbline/secrets/depot-kv/admin-password` | `PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE` | Controller only |
| `depot.kv.jobCommands` | `list<string>` | The list of the release (test V1) | — | Commands of the job ACL user (Section 6.3). The read-only user gets the list without `set` and `del`. CHK-22 checks the list and refuses `client`. |
| `depot.kv.infoInterval` | `duration` | `30s` (initial) | `PLUMBLINE_DEPOT_KV_INFO_INTERVAL` | `INFO` read and ACL reconcile |
| `depot.kv.downTenantCapFactor` | `number` | `0.5` (initial) | `PLUMBLINE_DEPOT_KV_DOWN_TENANT_CAP_FACTOR` | Tenant cap factor while `depot-kv` is down (Section 6.9) |
| `depot.kv.coldStart.enabled` | `bool` | `true` | `PLUMBLINE_DEPOT_KV_COLD_START_ENABLED` | Cold-L1 rule (ADR-009) |
| `depot.kv.coldStart.maxWait` | `duration` | `15m` (initial) | `PLUMBLINE_DEPOT_KV_COLD_START_MAX_WAIT` | Section 6.7 |
| `depot.http.enabled` | `bool` | `true` | `PLUMBLINE_DEPOT_HTTP_ENABLED` | L2 mirror cache |
| `depot.http.url` | `url` | `https://depot-http.plumbline.svc:8443` | `PLUMBLINE_DEPOT_HTTP_URL` | Mirror base URL for `URL_REPLACE_*` (Section 6.8) |
| `depot.http.adminUrl` | `url` | `https://depot-http.plumbline.svc:8445` | `PLUMBLINE_DEPOT_HTTP_ADMIN_URL` | I-04. The load-balanced URL, for a call that one replica can answer. |
| `depot.http.replicaService` | `string` | `depot-http-headless` | `PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE` | Name of the headless Service of `depot-http`, in the namespace of `depot.http.adminUrl`. `plumbline-api` and the controller find each replica through its DNS records (ADR-027, Section 6.6). The chart refuses another value (ADR-036). |
| `depot.http.replicas` | `int` (1 to 9) | `2` | `PLUMBLINE_DEPOT_HTTP_REPLICAS` | Number of `depot-http` replicas that `plumbline-api` and the controller expect: the ordinals 0 to N-1 of the StatefulSet. The chart sets it from the chart value `depotHttp.replicas` (ADR-027, Section 6.6). |
| `depot.http.adminTokenFile` | `path` | `/etc/plumbline/secrets/depot-http/admin-token` | `PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE` | `plumbline-api` and `depot-http` |
| `depot.http.mirrorPort` | `int` | `8443` | `PLUMBLINE_DEPOT_HTTP_MIRROR_PORT` | `depot-http` role ([Section 6.6](06-depot.md)) |
| `depot.http.adminPort` | `int` | `8445` | `PLUMBLINE_DEPOT_HTTP_ADMIN_PORT` | `depot-http` role |
| `depot.http.tlsCertFile` | `path` | `/etc/plumbline/tls/depot-http/tls.crt` | `PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE` | Q14 |
| `depot.http.tlsKeyFile` | `path` | `/etc/plumbline/tls/depot-http/tls.key` | `PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE` | Q14 |
| `depot.http.cacheDir` | `path` | `/var/cache/depot-http` | `PLUMBLINE_DEPOT_HTTP_CACHE_DIR` | Longhorn volume of each replica |
| `depot.http.cacheMaxBytes` | `quantity` | `16Gi` (initial) | `PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES` | Store limit; LRU by bytes |
| `depot.http.maxObjectBytes` | `quantity` | `1Gi` (initial) | `PLUMBLINE_DEPOT_HTTP_MAX_OBJECT_BYTES` | `depot-http` does not store a larger body |
| `depot.http.maxQueueWait` | `duration` | `30s` (initial) | `PLUMBLINE_DEPOT_HTTP_MAX_QUEUE_WAIT` | Maximum wait over the budget before a `429` |
| `depot.http.redirectMaxHops` | `int` | `5` (initial) | `PLUMBLINE_DEPOT_HTTP_REDIRECT_MAX_HOPS` | Section 6.6 |
| `depot.http.upstreamConnectTimeout` | `duration` | `10s` (initial) | `PLUMBLINE_DEPOT_HTTP_UPSTREAM_CONNECT_TIMEOUT` | Section 6.6 |
| `depot.http.upstreamHeaderTimeout` | `duration` | `30s` (initial) | `PLUMBLINE_DEPOT_HTTP_UPSTREAM_HEADER_TIMEOUT` | Section 6.6 |
| `depot.http.upstreamIdleTimeout` | `duration` | `60s` (initial) | `PLUMBLINE_DEPOT_HTTP_UPSTREAM_IDLE_TIMEOUT` | Longest time without body bytes during a download, and idle time of a kept upstream connection (Section 6.6) |
| `depot.http.defaultBudget` | `object` | `{concurrency: 16}` | — | Per-host budget if a host entry has none |
| `depot.http.hosts` | `list<object>` | The list of the release: `github.com`, `containerbase.github.io`, `nodejs.org` and `osv-vulnerabilities.storage.googleapis.com` | — | Allowlist entries `{host, replace, rules, otherPaths, redirectTargets, budget}` (Section 6.6) |
| `depot.http.forwardProxy.enabled` | `bool` | `false` | — | Phase 2 only ([Section 6.11](06-depot.md)). The value `true` stops the start in version 1 (CHK-23). |
| `depot.state.enabled` | `bool` | `true` | `PLUMBLINE_DEPOT_STATE_ENABLED` | L3 repository cache |
| `depot.state.maxBytes` | `quantity` (1 byte or more) | `32Mi` (initial) | `PLUMBLINE_DEPOT_STATE_MAX_BYTES` | Body cap of `PUT /job/v1/repo-cache` (Section 7.5) |
| `depot.state.restoreTimeout` | `duration` | `30s` (initial) | `PLUMBLINE_DEPOT_STATE_RESTORE_TIMEOUT` | Section 6.2. The job gets it as `PLUMBLINE_CACHE_RESTORE_TIMEOUT` ([Section 5.3](05-execution.md)). |
| `depot.state.uploadAttempts` | `int` | `3` (initial) | `PLUMBLINE_DEPOT_STATE_UPLOAD_ATTEMPTS` | Section 6.2. The job gets it as `PLUMBLINE_CACHE_UPLOAD_ATTEMPTS` ([Section 5.3](05-execution.md)). |
| `depot.mergeConfidence.enabled` | `bool` | `false` | `PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED` | Global switch of the pass-through to Mend (OD-4, ADR-024). Off unless set (U-50). |
| `depot.mergeConfidence.upstream` | `url` | `https://developer.mend.io/` | `PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT` | The CLI default endpoint (renovate/lib/config/options/index.ts:L163-L170) |
| `depot.mergeConfidence.keyFile` | `path` | `/etc/plumbline/mc/key` | `PLUMBLINE_MC_KEY_FILE` | The Mend key of the owner. Only `depot-http` mounts it. It never enters a job VM (OD-4). |
| `depot.mergeConfidence.placeholderToken` | `string` | `plumbline-mc-placeholder` | — | Non-secret token of the host type `merge-confidence` in `config.json`. The CLI needs a token to turn the feature on (renovate/lib/util/merge-confidence/index.ts:L37-L51, L111-L113). |
| `depot.mergeConfidence.datasources` | `list<string>` | `[go, maven, npm, nuget, packagist, pypi, rubygems]` | — | The list of the pinned CLI (renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11, ADR-024) |
| `depot.mergeConfidence.upstreamTimeout` | `duration` | `30s` (initial) | — | ADR-024. Above 0 and below 60 s, the request timeout of the CLI (ADR-039) |
| `depot.mergeConfidence.maxQueueWait` | `duration` | `30s` (initial) | — | ADR-024. 0 or more (ADR-039) |
| `depot.mergeConfidence.budget` | `object` | `{concurrency: 4}` (initial) | — | Not measured |
| `depot.mergeConfidence.responseCacheTTL` | `duration` | `0s` | — | No store, because nobody checked the Mend terms for a cache (OD-4). 0 to 60 min; a higher value is a load problem (ADR-039) |

The keys `depot.kv.enabled`, `depot.http.enabled` and `depot.state.enabled` are global switches. The value `false` turns that depot part off for all pools. The controller then uses `depot.kv: off`, `depot.http: false` or `depot.state: false` for each pool, also if the pool sets another value. The M1 file of h3xinfra uses these switches ([Section 12.10](12-h3xinfra-deployment.md)). (Design decision.)

The controller writes the Merge Confidence keys into `config.json` only if three switches are on: `depot.mergeConfidence.enabled`, `tenants[].mergeConfidence` and `pools[].depot.mergeConfidence` (ADR-024). [Section 7.8](07-api-reporting-events.md) gives the EE rows. Section 6.12 gives the pass-through contract.

### `rateLimits`

[Section 6.7](06-depot.md) gives the formulas.

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `rateLimits.github.monitoringEnabled` | `bool` | `true` | `PLUMBLINE_GITHUB_RATE_LIMIT_MONITORING_ENABLED` | Snapshots and the rate-limit API data (EE-013). The EE default is `false` (Section 9.9). `false` also turns off the low hold. The secondary hold stays ([Section 6.7](06-depot.md), ADR-036). |
| `rateLimits.github.holdEnabled` | `bool` | `true` | `PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED` | Dispatch hold at or below `lowPercent`. `false` gives the EE behavior (EE-013): no low hold and no secondary hold. At the start of each leader term with `false`, the controller removes the stored holds of all organizations ([Section 6.7](06-depot.md)). The low hold needs `monitoringEnabled: true` (ADR-036). |
| `rateLimits.github.lowPercent` | `int` (0 to 100) | `10` | `PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT` | The environment form accepts a final `%` (EE-013) |
| `rateLimits.github.staleAfter` | `duration` | `10m` | `PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER` | EE-013, U-51 |
| `rateLimits.github.secondaryHold` | `duration` | `5m` (initial) | `PLUMBLINE_RATE_LIMITS_GITHUB_SECONDARY_HOLD` | Hold after a secondary limit. `0s` turns off only the secondary hold (ADR-036). |
| `rateLimits.github.measurePerJob` | `bool` | `false` | `PLUMBLINE_RATE_LIMITS_GITHUB_MEASURE_PER_JOB` | `true` only for the measurement plan ([Section 6.10](06-depot.md)) and the move window of test MT-13 ([Section 12.9.4](12-h3xinfra-deployment.md)) |
| `rateLimits.github.contentCreation.perMinute` | `int` | `80` | — | Secondary limit of GitHub: "no more than 80 content-generating requests per minute" (r2 §4; GitHub REST documentation, accessed 2026-11-28) |
| `rateLimits.github.contentCreation.perHour` | `int` | `500` | — | Secondary limit of GitHub: "no more than 500 content-generating requests per hour" (same sources) |
| `rateLimits.github.contentCreation.slowDownAt` | `number` | `0.8` (initial) | — | Share of the limit that delays starts |
| `rateLimits.hostBudgets` | `list<object>` | `api.github.com` 50 concurrent requests for each installation; `rubygems.org` 8 and `https://crates.io/api/` 1 requests per second (initial). The crates.io entry names the API path, because a host name also matches its subdomains, for example the sparse index `index.crates.io` ([Section 6.7](06-depot.md)). | — | Entries `{matchHost, option, budget, scope}`. The controller divides each budget by the active jobs (ADR-009, r2 §4). CHK-24 checks the entries. |

### `limits`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `limits.clusterMaxJobs` | `int` | `6` | `PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS` | Q16. The cap is the minimum of this value and ready Kata nodes x `perNodeMaxJobs` (ADR-006, Section 4.9). |
| `limits.perNodeMaxJobs` | `int` | `2` | `PLUMBLINE_LIMITS_PER_NODE_MAX_JOBS` | Q16 |
| `limits.tenantStartsPerMinute` | `int` | `2` | `PLUMBLINE_LIMITS_TENANT_STARTS_PER_MINUTE` | Q16 |
| `limits.jobPriorities` | `map<string,int>` | `{}` | `PLUMBLINE_JOB_PRIORITY_OVERRIDES` (JSON) | Job reason to priority. An unknown reason stops the start (ADR-021, Section 4.6). Each value 0 to 1000000 (CHK-18). |
| `limits.maxPending` | `duration` | `300s` (initial) | `PLUMBLINE_LIMITS_MAX_PENDING` | Time limit for a job Pod to start (ADR-006, [Section 5.1](05-execution.md)) |
| `limits.jobTimeoutMinutes` | `int` (1 to 50) | `30` | `PLUMBLINE_JOB_EXECUTION_TIMEOUT` | `activeDeadlineSeconds` = minutes x 60. A value above 50 stops the start, and the error names the token lifetime (EE-064, ADR-008, Q9, Section 5.6). |
| `limits.jobTerminationGrace` | `duration` | `30s` (initial) | `PLUMBLINE_LIMITS_JOB_TERMINATION_GRACE` | `terminationGracePeriodSeconds` of the job Pod. The admission maximum is `60s` (Section 5.8). |
| `limits.jobTokenGrace` | `duration` | `60s` (initial) | `PLUMBLINE_LIMITS_JOB_TOKEN_GRACE` | Grace of the job API token. At dispatch, `job_token.expires_at` is `maxPending` + `activeDeadlineSeconds` + this value. At the Pod end, it is the time of the Pod end + this value, the ingest wait of ADR-013 ([Section 3.3](03-data-model.md), [Section 7.5](07-api-reporting-events.md)). |
| `limits.ingestTimeout` | `duration` | `60s` (initial) | `PLUMBLINE_LIMITS_INGEST_TIMEOUT` | After this time, the controller ends the status from Kubernetes data only (ADR-013) |
| `limits.defaultClass` | `enum(s, m, l)` | `m` | `PLUMBLINE_LIMITS_DEFAULT_CLASS` | r3 §5.5 |
| `limits.classes` | `map<class,object>` | Table below | — | Size classes (Section 5.6) |
| `limits.uploads.logMaxBytes` | `quantity` (1 byte or more) | `128Mi` (initial) | — | Body cap of `PUT /job/v1/log`. The job gets it as `PLUMBLINE_LOG_MAX_BYTES` (Section 5.3, Section 7.5). It is also the limit of the stored stdout of one attempt (Section 5.11.1). |
| `limits.uploads.reportMaxBytes` | `quantity` (1 byte or more) | `16Mi` (initial) | — | Body cap of `PUT /job/v1/report`, as `PLUMBLINE_REPORT_MAX_BYTES` |
| `limits.diskUsage.warnThresholdPercent` | `int` (0 to 100) | `70` | `PLUMBLINE_DISK_USAGE_WARN_THRESHOLD` | `0` turns the warning off (EE-068, U-52). The job gets it as `PLUMBLINE_DISK_WARN_THRESHOLD` (Section 5.3). |
| `limits.diskUsage.filter` | `list<string>` | `["/dev/**"]` | `PLUMBLINE_DISK_USAGE_FILTER` | EE-068. The job gets it as `PLUMBLINE_DISK_FILTERS`, with the entries separated by spaces. An entry that starts with `^` is a regular expression, else a glob (Section 5.3). |

Section 7.5 owns the job API and its limits. The cap of `PUT /job/v1/repo-cache` is `depot.state.maxBytes` (32 MiB, initial). The job gets it as `PLUMBLINE_CACHE_MAX_BYTES=33554432`. The cap of `PUT /job/v1/stats` is a fixed 64 KiB. Test T10 measures the real sizes. The owner sets the final values after T10. A cap of 0 bytes stops the start (Section 9.8). The API and the job always use the configured cap. (Design decision.)

`limits.classes` has the keys `s`, `m` and `l`. Each class is an object with these keys. The default values are the initial values of the table in [Section 5.6](05-execution.md) (r3 §5.5). This part does not copy the values, so that the two parts cannot disagree.

| Key of a class | Type | Column of the Section 5.6 table |
| --- | --- | --- |
| `cpuRequest`, `cpuLimit` | `quantity` | CPU request / limit |
| `memory` | `quantity` | Memory request = limit |
| `tmp` | `quantity` | `tmp` sizeLimit |
| `containerbase` | `quantity` | `containerbase` sizeLimit |
| `ephemeralRequest`, `ephemeralLimit` | `quantity` | Ephemeral request / limit |
| `nodeMaxMemoryMiB` | `int` | `toolSettings.nodeMaxMemory` (MiB). It must be less than `memory`. |

The admission policy caps each Pod at the `l` values. A larger class needs a change of the policy in Terraform (Section 5.6).

### `api`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `api.enabled` | `bool` | `false` | `PLUMBLINE_API_ENABLED` | API group switch (EE-104, [Section 7.1](07-api-reporting-events.md)) |
| `api.enableSystem` | `bool` | `false` | `PLUMBLINE_API_ENABLE_SYSTEM` | EE-104 |
| `api.enableJobs` | `bool` | `false` | `PLUMBLINE_API_ENABLE_JOBS` | EE-104 |
| `api.enableReporting` | `bool` | `false` | `PLUMBLINE_API_ENABLE_REPORTING` | EE-104 |
| `api.betaPackagesEnabled` | `bool` | `false` | `PLUMBLINE_API_BETA_PACKAGES_ENABLED` | EE-104, EE-156 |
| `api.enablePrometheusMetrics` | `bool` | `false` | `PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS` | EE path `GET /metrics` on port 8080. Port 9090 always serves metrics (EE-113, EE-198). |
| `api.enableExtension` | `bool` | `false` | `PLUMBLINE_API_ENABLE_EXTENSION` | `/plumbline/v1` (Section 7.4). The UI does not need it. |
| `api.compatMode` | `enum(strict, ee)` | `strict` | `PLUMBLINE_API_COMPAT_MODE` | ADR-011, OD-3 |
| `api.serverSecretFile` | `path` | `/etc/plumbline/secrets/api/server-secret` | `PLUMBLINE_API_SERVER_SECRET_FILE` | [Section 8.2](08-auth-rbac-ui.md). An absent file turns the scheme off. |
| `api.keys.defaultLifetime` | `duration` | `2160h` (initial) | — | Section 8.3 |
| `api.keys.maxLifetime` | `duration` | `8760h` (initial) | — | Section 8.3 |
| `api.graphql.maxDepth` | `int` | `10` (initial) | — | GraphQL depth limit ([Section 7.7](07-api-reporting-events.md)) |
| `api.graphql.maxCost` | `int` | `10000` (initial) | — | GraphQL cost limit in `gqlgen` complexity units (Section 7.7). The owner can raise it for larger pages (ADR-039). A value above 10000 also raises the memory budget of each GraphQL request: raise the memory limit of the container with it ([Section 10.2.3](10-operations.md)). |

### `rbac`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `rbac.enabled` | `bool` | `false` | `PLUMBLINE_SERVER_RBAC_ENABLED` | Platform tokens on the REST API (EE-170, U-45) |
| `rbac.systemAllowedUsers` | `list<string>` | `[]` | `PLUMBLINE_API_SYSTEM_ALLOWED_USERS` | EE-168 |
| `rbac.bypassUsers` | `list<string>` | `[]` | `PLUMBLINE_API_RBAC_BYPASS_USERS` | EE-169, U-32 |
| `rbac.githubTriageScope` | `enum(repo:read, repo:write)` | `repo:read` | `PLUMBLINE_RBAC_GITHUB_TRIAGE_SCOPE` | U-33 |
| `rbac.cacheTtl.rbac` | `duration` (maximum `1h`) | `5m` | `PLUMBLINE_CACHE_TTL_OVERRIDES_MAP` | EE-175. One variable for both lifetimes: `rbac=<d>,rbac-identity=<d>` |
| `rbac.cacheTtl.rbacIdentity` | `duration` (maximum `8h`) | `1h` | `PLUMBLINE_CACHE_TTL_OVERRIDES_MAP` | U-54 |
| `rbac.cacheMaxEntries` | `int` | `10000` (initial) | `PLUMBLINE_RBAC_CACHE_MAX_ENTRIES` | Section 8.4 |
| `rbac.oidcGroups` | `map<string,enum(admin, operator, viewer)>` | `{}` | — | OIDC group to UI role ([Section 8.5](08-auth-rbac-ui.md)) |

### `ui`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `ui.signInModes` | `list<enum(oidc, github, gateway)>` | `[]` | `PLUMBLINE_UI_SIGN_IN_MODES` | `[]` turns the UI off. `gateway` must be alone (Section 8.5). |
| `ui.publicUrl` | `url` | `""`; required with a mode | `PLUMBLINE_UI_PUBLIC_URL` | Must start with `https://`, except in dev mode (Section 8.7) |
| `ui.sessionAge` | `duration` (`15m` to `24h`) | `12h` | `PLUMBLINE_UI_SESSION_AGE_OVERRIDE` | EE-192, U-35 |
| `ui.sessionKeyFile` | `path` | `/etc/plumbline/secrets/ui/session-key` | `PLUMBLINE_SESSION_KEY_FILE` | 64 hexadecimal characters |
| `ui.encryptionKeyFile` | `path` | `/etc/plumbline/secrets/ui/encryption-key` | `PLUMBLINE_ENCRYPTION_KEY_FILE` | One or two lines of 64 hexadecimal characters. Line 1 encrypts, both lines decrypt ([Section 8.5](08-auth-rbac-ui.md), ADR-034). |
| `ui.pageSize` | `int` (1 to 100) | `20` | `PLUMBLINE_UI_PAGE_SIZE` | EE-185, EE-192 |
| `ui.enableRunJob` | `bool` | `true` | `PLUMBLINE_UI_ENABLE_RUN_JOB` | EE-186, EE-192 |
| `ui.enableAlternativeAvatars` | `bool` | `false` | `PLUMBLINE_UI_ENABLE_ALTERNATIVE_AVATARS` | EE-192, U-45 |
| `ui.csp.formAction` | `string` | `'self'` | `PLUMBLINE_UI_CSP_FORM_ACTION` | EE-192 |
| `ui.csp.connectSrc` | `string` | `'self'` | `PLUMBLINE_UI_CSP_CONNECT_SRC` | EE-192 |
| `ui.csp.imgSrc` | `string` | `'self' data: https:` | `PLUMBLINE_UI_CSP_IMG_SRC` | EE-192 |
| `ui.cliDocsUrlTemplate` | `string` | `https://github.com/renovatebot/renovate/tree/{version}/docs/usage` | — | EE-190 |
| `ui.oidc.issuerUrl` | `url` | `""` | `PLUMBLINE_UI_OIDC_ISSUER_URL` | Mode `oidc` |
| `ui.oidc.clientId` | `string` | `""` | `PLUMBLINE_UI_OIDC_CLIENT_ID` | Mode `oidc` |
| `ui.oidc.clientSecretFile` | `path` | `/etc/plumbline/secrets/oidc/client-secret` | `PLUMBLINE_OIDC_CLIENT_SECRET_FILE` | Mode `oidc` |
| `ui.oidc.scopes` | `list<string>` | `[openid, email, profile]` | — | Must contain `openid` |
| `ui.oidc.groupsClaim` | `string` | `groups` | — | Section 8.5 |
| `ui.gateway.idTokenHeader` | `string` | `X-Oidc-Id-Token` | `PLUMBLINE_UI_GATEWAY_ID_TOKEN_HEADER` | Mode `gateway` |
| `ui.gateway.issuerUrl` | `url` | `""` | `PLUMBLINE_UI_GATEWAY_ISSUER_URL` | Mode `gateway` |
| `ui.gateway.audience` | `string` | `""` | `PLUMBLINE_UI_GATEWAY_AUDIENCE` | Client ID of the Gateway OIDC filter |
| `ui.gateway.groupsClaim` | `string` | `groups` | — | Section 8.5 |
| `ui.gateway.signingAlgorithms` | `list<string>` | `[RS256]` (initial) | — | Section 8.5 |
| `ui.gateway.clockSkew` | `duration` | `60s` (initial) | — | Section 8.5 |
| `ui.gateway.signOutPath` | `string` | `/oauth2/sign_out` | — | Envoy logout path |
| `ui.github.clientId` | `string` | `""` | `PLUMBLINE_UI_GITHUB_CLIENT_ID` | Mode `github` and the account link (EE-180) |
| `ui.github.clientSecretFile` | `path` | `/etc/plumbline/secrets/github-oauth/client-secret` | `PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE` | EE-180 |
| `ui.github.redirectUri` | `url` | `<ui.publicUrl>/oauth/github/callback` | `PLUMBLINE_UI_GITHUB_REDIRECT_URI` | EE-180 |

### `events`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `events.sinks` | `list<enum(log, http, kafka)>` | `[]` | `PLUMBLINE_EVENTS_SINKS` | `[]` is the sink `none` (ADR-015, Q17). The value `none` is refused; an empty environment value is `[]` (ADR-039). |
| `events.rawStream` | `bool` | `true` | — | The EE stream: each CLI line at `info` or higher, for the `kafka` sink (EE-196) |
| `events.typed` | `bool` | `true` | — | Typed events with a schema version (U-25) |
| `events.http.url` | `url` | `""` | `PLUMBLINE_EVENTS_HTTP_URL` | HTTPS only |
| `events.http.hmacSecretFile` | `path` | `/etc/plumbline/secrets/events/http-hmac` | `PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE` | Signature key of the HTTP sink |
| `events.http.batchMaxEvents` | `int` | `100` (initial) | — | Events in one `POST` |
| `events.http.timeout` | `duration` | `10s` (initial) | — | One `POST` |
| `events.kafka.producerGlobalConfig` | `map<string,string>` | `{}` | — | Mapped librdkafka keys only (list below). A value can be `file://<path>` or `base64://<data>` (EE-197), except a `ssl.*.location` value, which is a plain absolute path. The map is not accepted as one string with a JSON object (ADR-039). |
| `events.kafka.topic` | `string` | `plumbline-events` | `PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME` | EE-195 |
| `events.kafka.topicConfig` | `map<string,string>` | `{}` | — | Mapped keys only (EE-195). Values as in `producerGlobalConfig` |
| `events.kafka.partitionKeyCandidates` | `list<string>` | `[]` | `PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES` | `[]`: a `null` key (EE-196) |

The two Kafka maps accept only these `librdkafka` keys. An alias is the same key with a second name. [Section 7.9](07-api-reporting-events.md) owns the accepted values and the effect of each key.

| Map | Key | Alias |
| --- | --- | --- |
| `producerGlobalConfig` | `metadata.broker.list` | `bootstrap.servers` |
| `producerGlobalConfig` | `client.id` | — |
| `producerGlobalConfig` | `security.protocol` | — |
| `producerGlobalConfig` | `sasl.mechanisms` | `sasl.mechanism` |
| `producerGlobalConfig` | `sasl.username`, `sasl.password` | — |
| `producerGlobalConfig` | `ssl.ca.location`, `ssl.certificate.location`, `ssl.key.location`, `ssl.key.password` | — |
| `producerGlobalConfig` | `compression.codec` | `compression.type` |
| `producerGlobalConfig` | `enable.idempotence` | — |
| `producerGlobalConfig` | `queue.buffering.max.ms` | `linger.ms` |
| `topicConfig` | `request.required.acks` | `acks` |
| `topicConfig` | `message.timeout.ms` | `delivery.timeout.ms` |
| `topicConfig` | `compression.codec` | `compression.type` |

The key names and the aliases are those of the `librdkafka` configuration list (commit `6d8ce88`, accessed 2026-11-28). The minimal EE example uses `metadata.broker.list` (renovate-ce-ee/docs/events.md:L39-L43). Another key stops the start (EE-194, partial). `sasl.password` and `ssl.key.password` must be `file://` values, because the ConfigMap is not secret.

### `logStore`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `logStore.type` | `enum(postgres, s3, filesystem)` | `postgres` | `PLUMBLINE_LOG_STORE` | ADR-023, [Section 3.5](03-data-model.md) |
| `logStore.s3.url` | `string` (`s3://<bucket>/<prefix>`) | `""` | `PLUMBLINE_LOG_HISTORY_S3` | EE-099 |
| `logStore.s3.forcePathStyle` | `bool` | `false` | `PLUMBLINE_S3_FORCE_PATH_STYLE` | EE-099 |
| `logStore.s3.region` | `string` | `""` | `AWS_REGION` | EE-099 (AWS name kept) |
| `logStore.s3.endpoint` | `url` | `""` | `AWS_ENDPOINT_URL_S3` | EE-099 (AWS name kept) |
| `logStore.s3.accessKeyIdFile` | `path` | `/etc/plumbline/secrets/s3/access-key-id` | `PLUMBLINE_S3_ACCESS_KEY_ID_FILE` | `plumbline-api` only. Never in a VM (EE-099). |
| `logStore.s3.secretAccessKeyFile` | `path` | `/etc/plumbline/secrets/s3/secret-access-key` | `PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE` | `plumbline-api` only |
| `logStore.filesystem.dir` | `path` | `/var/lib/plumbline/logs` | `PLUMBLINE_LOG_HISTORY_DIR` | One writer or a ReadWriteMany volume (EE-098, partial) |
| `logStore.sharedVolume` | `bool` | `false` | `PLUMBLINE_LOG_STORE_SHARED_VOLUME` | `true` states that `logStore.filesystem.dir` is a ReadWriteMany volume. Without it, the chart render fails for the type `filesystem` with more than one `plumbline-api` replica ([Section 3.5](03-data-model.md), ADR-037). |

### `retention`

| Key | Type | Default | Environment | Rule |
| --- | --- | --- | --- | --- |
| `retention.jobLogDays` | `days` | `30` | `PLUMBLINE_LOG_HISTORY_TTL_DAYS` | All log stores (EE-102, U-26) |
| `retention.logCleanupCron` | `scheduler` (`off` or `cron`) | `0 0 * * *` | `PLUMBLINE_LOG_HISTORY_CLEANUP_CRON` | EE-102 |
| `retention.historyDays` | `days` | `120` | `PLUMBLINE_DATABASE_HISTORY_TTL_DAYS` | EE-103 |
| `retention.historyCleanupCron` | `cron` | `0 0 * * *` | `PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON` | EE-103 |
| `retention.webhookInboxDays` | `days` | `7` | — | P2 §3.5 |
| `retention.eventOutboxDays` | `days` | `7` | — | The backlog limit of the events (ADR-015) |
| `retention.auditDays` | `days` | `365` | — | P2 §3.5 |
| `retention.liveLogChunkDays` | `days` | `2` | — | `job_log_chunk` after the job end, if the debug log arrived. Else the chunks stay for `retention.jobLogDays` (P2 §3.5). A chunk with `raw_pending` stays until the 7-day bound of the raw stream, also when the debug log arrived ([Section 7.9](07-api-reporting-events.md)). |
| `retention.removedRepoCacheDays` | `days` | `30` | — | `repo_cache` of a removed repository (P2 §3.5) |

[Section 3.6](03-data-model.md) gives the cleanup of each table.

Sources: ADR-004 to ADR-011; ADR-013; ADR-015; ADR-016; ADR-017; ADR-021; ADR-023; ADR-024; ADR-027; ADR-032; ADR-033; ADR-034; ADR-036; ADR-037; ADR-039; OD-1; OD-2; OD-4; Q5; Q6; Q8; Q9; Q14; Q16; Q17; TM-23; P2 §3.5, Appendix B; r2 §4, §8.2; r3 §5.5; Renovate spec Appendix C; renovate/lib/config/options/index.ts:L163-L182; renovate/lib/util/merge-confidence/index.ts:L37-L51; renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11; renovate/lib/workers/repository/process/vulnerabilities.ts:L764-L796; renovate/lib/workers/global/config/parse/env.ts:L159-L189; renovate/lib/workers/global/config/parse/index.ts:L109-L123; renovate-ce-ee/docs/events.md:L20-L58; https://raw.githubusercontent.com/confluentinc/librdkafka/6d8ce88c6a2d02881e6c93f405c4518dcec9570a/CONFIGURATION.md (accessed 2026-11-28); https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api (accessed 2026-11-28); Section 3.2; Section 3.3; Section 3.5; Section 5.3; Section 5.6; Section 6.3; Section 7.5; Section 7.9.

## 9.3 Environment variables and secret files

### Name rule

Each scalar key of Section 9.2 has at most one environment name. A key whose row shows "—" has no environment name. Only the YAML file sets such a key (ADR-034). The tables of Section 9.2 are normative. These rules give the names of the other keys:

1. If an EE variable has the same concept, the name is `PLUMBLINE_<EE suffix>`. For example, `MEND_RNV_CRON_APP_SYNC` gives `PLUMBLINE_CRON_APP_SYNC` (ADR-016). A secret adds `_FILE`, for example `PLUMBLINE_API_SERVER_SECRET_FILE`.
2. For an EE Web UI variable (Renovate spec Appendix C.13), the name is `PLUMBLINE_UI_<EE suffix>`. A suffix that starts with `UI_` keeps one `UI_` only, for example `PLUMBLINE_UI_ENABLE_RUN_JOB`.
3. The design baseline or the part that owns the behavior fixes some names. The table below lists them.
4. Else, the name is `PLUMBLINE_` plus the key path in upper case. A dot and a change from lower to upper case become `_`. For example, `limits.clusterMaxJobs` gives `PLUMBLINE_LIMITS_CLUSTER_MAX_JOBS`.
5. A list has the comma-separated form. Plumbline removes the spaces around each item. An empty value is an empty list.
6. Standard names stay as they are: libpq `PG*`, `AWS_REGION`, `AWS_ENDPOINT_URL_S3`, `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`.

Names of rule 3:

| Name | Key | Fixed by |
| --- | --- | --- |
| `PLUMBLINE_JOB_EXECUTION_TIMEOUT` | `limits.jobTimeoutMinutes` | design.md Part C.5; [Section 5.6](05-execution.md) |
| `PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED` | `rateLimits.github.holdEnabled` | design.md row EE-013 |
| `PLUMBLINE_SESSION_KEY_FILE`, `PLUMBLINE_ENCRYPTION_KEY_FILE` | `ui.sessionKeyFile`, `ui.encryptionKeyFile` | design.md Part C.5 (session key) |
| `PLUMBLINE_OIDC_CLIENT_SECRET_FILE` | `ui.oidc.clientSecretFile` | design.md Part C.5 |
| `PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE` | `depot.kv.adminPasswordFile` | design.md Part C.5 |
| `PLUMBLINE_DB_MAX_CONNS` | `database.maxConnections` | [Section 3.1](03-data-model.md) |
| `PLUMBLINE_LOG_STORE`, `PLUMBLINE_S3_ACCESS_KEY_ID_FILE`, `PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE` | `logStore.*` | Section 3.5 |
| `PLUMBLINE_SCHEDULER_SPREAD`, `PLUMBLINE_SCHEDULER_ALWAYS_MIN_INTERVAL` | `schedulers.spread`, `schedulers.alwaysMinInterval` | [Section 4.4](04-discovery-scheduling.md) |
| `PLUMBLINE_JOB_PRIORITY_OVERRIDES` | `limits.jobPriorities` | Section 4.6 |
| `PLUMBLINE_REMEDIATE_ENABLED`, `PLUMBLINE_REMEDIATE_MIN_SEVERITY`, `PLUMBLINE_REMEDIATE_SPREAD`, `PLUMBLINE_CRON_REMEDIATE_SCAN` | `schedulers.remediate.*` | Section 4.11 |
| `PLUMBLINE_MC_KEY_FILE` | `depot.mergeConfidence.keyFile` | ADR-024 |
| `PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME`, `PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES` | `events.kafka.*` | [Section 7.9](07-api-reporting-events.md) |

A name that is not in the tables of this part and starts with `PLUMBLINE_` stops the start. This catches a wrong name. It also refuses a name that rule 4 gives for a key with "—" in its row. Names that start with `PLUMBLINE_TEST_` are for tests only, and the roles ignore them ([Section 3.7](03-data-model.md)). The job names below exist only in the job VM, and the roles never read them.

Test-only variables:

| Name | Reader | Rule |
| --- | --- | --- |
| `PLUMBLINE_TEST_DATABASE_URL` | The Go test helper (port of `prototype:internal/dbtest`) | URL of the PostgreSQL test server. In CI, the tests fail if it is absent. Local runs skip the tests ([Section 3.7](03-data-model.md), [Section 13.1](13-testing-milestones.md)). |
| `PLUMBLINE_TEST_VALKEY_IMAGE` | The Valkey test helper | Replaces the pinned Valkey image of the `depot-kv` tests (Section 13.1.2, ADR-036). |
| `PLUMBLINE_TEST_S3_IMAGE` | The S3 test helper | Replaces the pinned `versitygw` image of the `s3` log store tests (Section 13.1.2, ADR-037). |
| `PLUMBLINE_TEST_KAFKA_IMAGE` | The Kafka test helper | Replaces the pinned `apache/kafka` image of the `kafka` sink tests (Section 13.1.2, ADR-039). |

Job names. The controller writes them into the job Pod or into the `env` file of the job Secret. The wrapper reads them. They are not settings of the Plumbline roles. `PLUMBLINE_RELEASE` is a build argument of the job image. It is not a runtime variable of a role or of a job. The table of job-internal `PLUMBLINE_*` names in [Section 5.2.5](05-execution.md) owns them and their values. This copy is for the search only.

| Name | Where | Source of the value |
| --- | --- | --- |
| `PLUMBLINE_JOB_DIR` | Pod `env`, the only entry of a job Pod | Fixed path of the Secret volume |
| `PLUMBLINE_MODE` | Pod `env` of a configuration check Pod, not a line of the `env` file | `validate` selects the check mode of the wrapper ([Section 5.16](05-execution.md), ADR-025). A job Pod does not have the name, and the wrapper then uses the mode `job`. |
| `PLUMBLINE_JOB_ID` | `env` file | The job ID |
| `PLUMBLINE_RELEASE` | Build argument and label of the job image, not an `env` line | The Plumbline release |
| `PLUMBLINE_REPORT_FILE` | `env` file | Fixed path of the CLI report |
| `PLUMBLINE_REPO_CACHE_FILE` | `env` file | The `local` path of the repository cache; not set with `pools[].depot.state: false` |
| `PLUMBLINE_LOG_MAX_BYTES` | `env` file | `limits.uploads.logMaxBytes` |
| `PLUMBLINE_REPORT_MAX_BYTES` | `env` file | `limits.uploads.reportMaxBytes` |
| `PLUMBLINE_CACHE_MAX_BYTES` | `env` file | `depot.state.maxBytes` (`33554432` for `32Mi`) |
| `PLUMBLINE_CACHE_RESTORE_TIMEOUT` | `env` file | `depot.state.restoreTimeout` in seconds; not set with `pools[].depot.state: false` |
| `PLUMBLINE_CACHE_UPLOAD_ATTEMPTS` | `env` file | `depot.state.uploadAttempts`; not set with `pools[].depot.state: false` |
| `PLUMBLINE_DISK_WARN_THRESHOLD` | `env` file | `limits.diskUsage.warnThresholdPercent` |
| `PLUMBLINE_DISK_FILTERS` | `env` file | `limits.diskUsage.filter`, separated by spaces |

The kubelet adds `{SVCNAME}_SERVICE_HOST`, `{SVCNAME}_SERVICE_PORT` and more variables for each active Service (Kubernetes documentation, accessed 2026-11-28). Thus, the Service `plumbline-api` gives names such as `PLUMBLINE_API_SERVICE_HOST`. The chart must set `enableServiceLinks: false` on each Plumbline Pod. The prototype chart does the same (prototype:charts/renovate-orchestrator/values.yaml:L386-L393).

### Variables without a YAML key

| Name | Default | Roles | Rule |
| --- | --- | --- | --- |
| `PLUMBLINE_ROLE` | required | all | `webhook`, `api`, `controller` or `depot-http` (design.md Part C.5) |
| `PLUMBLINE_CONFIG_FILE` | `/etc/plumbline/config.yaml` | all | Path of the YAML file |
| `PLUMBLINE_DISPATCH_ENABLED` | `true` | controller | `false` stops new dispatch. Active jobs continue. The owner uses it for restore and incident steps ([Section 10.8](10-operations.md), [Section 11.3](11-security.md)). |
| `PLUMBLINE_SERVER_HTTPS_CONFIG` | not set | webhook, api | JSON `ServerHttpsConfig`. It wins over `server.httpsConfigFile`. The `key` value must be a `file://` value (Section 11.8). |
| `PLUMBLINE_CLIENT_HTTPS_CONFIG` | not set | all | JSON `ClientHttpsOptions`. It wins over `server.clientHttpsConfigFile` (Section 11.8). The `key` value must be a `file://` value (ADR-038). |
| `PLUMBLINE_DEV_MODE` | `false` | all | `true` allows `http://` URLs, `webhook.skipSignatureVerification` and a `PGSSLMODE` without verification. The process logs one warning each minute. The chart must not set it. |
| `PLUMBLINE_LOG_LEVEL` | `info` | all | `debug`, `info`, `warn` or `error`. Component logs only ([Section 10.6](10-operations.md)). |
| `PLUMBLINE_LOG_FORMAT` | `json` | all | `json` or `text` (Renovate spec Section 10.4 R10) |
| `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSFILE`, `PGSSLMODE`, `PGSSLROOTCERT` | Chart | all with a database | libpq names (EE-092). `PGPASSWORD` stops the start, because it holds a secret. Use `PGPASSFILE`. |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` | not set | all | Outbound proxy of the Plumbline roles (EE-012). The jobs use `pools[].outboundProxy` instead ([Section 6.8](06-depot.md)). |

### Secret files

All secrets come from files. No environment variable and no YAML key holds a secret value. Plumbline reads each file one time at start, removes one final line break, and refuses an empty file. It never logs the content. Two exceptions apply. The controller reads the tenant files again at each dispatch, so a rotated host-rule token reaches the next job without a restart ([Section 5.5.1](05-execution.md)). The roles read the TLS files again when they change ([Section 11.8.5](11-security.md)).

| Secret | YAML key | Environment | Roles | Content | Delivered by (ADR-020) |
| --- | --- | --- | --- | --- | --- |
| GitHub App key | `github.appKeyFile` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | controller | PEM RSA key | Terraform |
| Webhook secret | `webhook.secretFile` | `PLUMBLINE_WEBHOOK_SECRET_FILE` | webhook | 32 bytes or more | SealedSecret |
| Server API secret | `api.serverSecretFile` | `PLUMBLINE_API_SERVER_SECRET_FILE` | api | One or two lines of 32 bytes or more | SealedSecret |
| Session key | `ui.sessionKeyFile` | `PLUMBLINE_SESSION_KEY_FILE` | api | 64 hexadecimal characters | SealedSecret |
| Encryption key | `ui.encryptionKeyFile` | `PLUMBLINE_ENCRYPTION_KEY_FILE` | api | One or two lines of 64 hexadecimal characters | SealedSecret |
| OIDC client secret | `ui.oidc.clientSecretFile` | `PLUMBLINE_OIDC_CLIENT_SECRET_FILE` | api | String | SealedSecret |
| GitHub OAuth client secret | `ui.github.clientSecretFile` | `PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE` | api | String | SealedSecret |
| Valkey admin password | `depot.kv.adminPasswordFile` | `PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE` | controller | String | Terraform |
| depot-http admin token | `depot.http.adminTokenFile` | `PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE` | api, depot-http | One or two lines of 32 bytes or more. `plumbline-api` sends line 1. `depot-http` accepts each line (ADR-034). | SealedSecret |
| Mend Merge Confidence key | `depot.mergeConfidence.keyFile` | `PLUMBLINE_MC_KEY_FILE` | depot-http | String | SealedSecret, after the owner adds a key (OD-4) |
| Tenant files | `tenants[].hostRulesFile`, `renovateSecretsFile`, `privateKeyFile`, `npmrcFile`, `jobEnvFile`; `repositoryRules[].hostRulesFiles` | — | controller | JSON or text | Terraform |
| S3 keys | `logStore.s3.accessKeyIdFile`, `secretAccessKeyFile` | `PLUMBLINE_S3_ACCESS_KEY_ID_FILE`, `PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE` | api | String | SealedSecret |
| HTTP event sink key | `events.http.hmacSecretFile` | `PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE` | api | 32 bytes or more | SealedSecret |
| Kafka files | `file://` values in `events.kafka.*` | — | api | As the key needs | SealedSecret |
| M7 platform tokens | `github.githubComTokenFile`, `gitlab.patFile`, `bitbucket.patFile`, `webhook.adminTokenFile` | Section 9.2 | controller | String | Terraform |
| Database password | `PGPASSFILE` | `PGPASSFILE` | each role, own role | libpq password file | Terraform (CNPG roles) |

The TLS files `server.jobApiCertFile`, `server.jobApiKeyFile`, `depot.http.tlsCertFile` and `depot.http.tlsKeyFile` come from cert-manager certificates of the internal CA (Q14). The CA file `server.internalCaFile` is not secret.

Make a key for `ui.sessionKeyFile` or `ui.encryptionKeyFile` with `openssl rand -hex 32`. A new session key ends all UI sessions ([Section 8.5](08-auth-rbac-ui.md)). The encryption key file can hold the new key in line 1 and the old key in line 2 for a change without a sign-out (Section 8.5, ADR-034).

Sources: ADR-011; ADR-012; ADR-013; ADR-016; ADR-020; ADR-024; ADR-025; ADR-027; ADR-034; ADR-037, ADR-038; ADR-039; OD-4; Q14; design.md Part B, C.5; P2 Appendix B.1; r1 EE-012, EE-092, EE-178; Renovate spec Section 10.4; https://kubernetes.io/docs/concepts/services-networking/service/ (accessed 2026-11-28); prototype:charts/renovate-orchestrator/values.yaml:L386-L393; Section 3.7; Section 5.2; Section 5.3; Section 13.1.

## 9.4 Map of the Mend variables to Plumbline names

This table is a reference for migration only. Plumbline does not read the Mend names (ADR-011, Section 9.1). It covers the 149 variables of Renovate spec Appendix C.1 to C.14 and the 12 retired names of C.15. "Not applicable" gives the reason. "Fixed" means that Plumbline sets the value and no setting changes it.

### C.1 Licensing and Merge Confidence

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_ACCEPT_TOS` | EE-249 | Not applicable | — | Class C. Plumbline has its own license and the AGPL notice of the CLI (ADR-018). |
| `MEND_RNV_LICENSE_KEY` | EE-248 | Not applicable | — | Class C |
| `MEND_RNV_MC_TOKEN` | EE-223 | `depot.mergeConfidence.enabled`, `depot.mergeConfidence.keyFile` | `PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED`, `PLUMBLINE_MC_KEY_FILE` | Pass-through (OD-4, ADR-024). Also the tenant and pool switches. No `auto` value (U-36). Off unless set (U-50). |
| `MEND_RNV_MERGE_CONFIDENCE_ENDPOINT` | EE-223 | `depot.mergeConfidence.upstream` | `PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT` | The upstream of the pass-through. The jobs get the pass-through URL (ADR-024). |

### C.2 Mend Remediate

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_ACTIVATION_KEY` | EE-251 | Not applicable | — | Class C. `schedulers.remediate.enabled` turns on the OSV scheduler. |
| `MEND_RNV_REMEDIATE_SERVER_SECRET` | EE-218 | Not applicable | — | No Mend controller (U-40) |
| `MEND_RNV_REMEDIATE_CONTROLLER_URL` | EE-218 | Not applicable | — | No Mend controller (U-40). See `schedulers.remediate`. |
| `MEND_RNV_REMEDIATE_SKIP_DATASOURCE_REDIRECT` | EE-218 | Not applicable | — | Mend Remediate internals |

### C.3 Platform connection

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_PLATFORM` | EE-002 | `platform.type` | `PLUMBLINE_PLATFORM` | The Web UI value `noauth` is not applicable: `ui.signInModes: [gateway]` (EE-181) |
| `MEND_RNV_ENDPOINT` | EE-002 | `platform.endpoint` | `PLUMBLINE_ENDPOINT` | The Web UI use (links) is `platform.webUrl` |
| `MEND_RNV_GITHUB_APP_ID` | EE-003 | `github.appId` | `PLUMBLINE_GITHUB_APP_ID` | — |
| `MEND_RNV_GITHUB_APP_KEY` | EE-003 | `github.appKeyFile` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | File only. No one-line or `base64://` form. |
| `MEND_RNV_GITHUB_PEM_FILE_PATH` | EE-003 | `github.appKeyFile` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | One name for the two EE forms |
| `MEND_RNV_GITHUB_BOT_USER_ID` | EE-005 | `github.botUserId` | `PLUMBLINE_GITHUB_BOT_USER_ID` | — |
| `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS` | EE-006 | `github.rebasePaginationLinks` | `PLUMBLINE_GITHUB_REBASE_PAGINATION_LINKS` | M7 |
| `MEND_RNV_GITLAB_PAT` | EE-008 | `gitlab.patFile` | `PLUMBLINE_GITLAB_PAT_FILE` | M7 |
| `MEND_RNV_BITBUCKET_USER` | EE-009 | `bitbucket.user` | `PLUMBLINE_BITBUCKET_USER` | M7 |
| `MEND_RNV_BITBUCKET_PAT` | EE-009 | `bitbucket.patFile` | `PLUMBLINE_BITBUCKET_PAT_FILE` | M7 |
| `GITHUB_COM_TOKEN` | EE-007 | `github.githubComTokenFile` | `PLUMBLINE_GITHUB_COM_TOKEN_FILE` | M7. A job host rule, not a variable of the job. |

### C.4 Webhooks

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_WEBHOOK_SECRET` | EE-038 | `webhook.secretFile` | `PLUMBLINE_WEBHOOK_SECRET_FILE` | No default. The EE default `renovate` stops the start. |
| `MEND_RNV_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | EE-038 | `webhook.skipSignatureVerification` | `PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION` | Dev mode only |
| `MEND_RNV_WEBHOOK_URL` | EE-010 | `webhook.url` | `PLUMBLINE_WEBHOOK_URL` | M7 |
| `MEND_RNV_ADMIN_TOKEN` | EE-010 | `webhook.adminTokenFile` | `PLUMBLINE_ADMIN_TOKEN_FILE` | M7 |
| `MEND_RNV_WEBHOOK_BASE_BRANCHES` | EE-039 | `webhook.baseBranches` | `PLUMBLINE_WEBHOOK_BASE_BRANCHES` | — |
| `MEND_RNV_WEBHOOK_BRANCH_PREFIXES` | EE-040 | `webhook.branchPrefixes` | `PLUMBLINE_WEBHOOK_BRANCH_PREFIXES` | — |
| `MEND_RNV_WEBHOOK_DISABLED_REPOS_HANDLING` | EE-041 | `webhook.disabledReposHandling` | `PLUMBLINE_WEBHOOK_DISABLED_REPOS_HANDLING` | — |

### C.5 API, RBAC and request logs

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_API_ENABLED` | EE-104 | `api.enabled` | `PLUMBLINE_API_ENABLED` | [Section 7.1](07-api-reporting-events.md) gives the effect |
| `MEND_RNV_API_SERVER_SECRET` | EE-167 | `api.serverSecretFile` | `PLUMBLINE_API_SERVER_SECRET_FILE` | File only |
| `MEND_RNV_SERVER_API_SECRET` | EE-167 | `api.serverSecretFile` | `PLUMBLINE_API_SERVER_SECRET_FILE` | One name. No job gets the secret (EE-060). |
| `MEND_RNV_ADMIN_API_ENABLED` | EE-104 | Not applicable | — | Retired EE name. Use the group switches. |
| `MEND_RNV_API_ENABLE_SYSTEM` | EE-104 | `api.enableSystem` | `PLUMBLINE_API_ENABLE_SYSTEM` | — |
| `MEND_RNV_API_ENABLE_JOBS` | EE-104 | `api.enableJobs` | `PLUMBLINE_API_ENABLE_JOBS` | — |
| `MEND_RNV_API_ENABLE_REPORTING` | EE-104 | `api.enableReporting` | `PLUMBLINE_API_ENABLE_REPORTING` | — |
| `MEND_RNV_REPORTING_ENABLED` | EE-104 | Not applicable | — | Retired EE name. Use `api.enableReporting`. |
| `MEND_RNV_API_BETA_PACKAGES_ENABLED` | EE-104 | `api.betaPackagesEnabled` | `PLUMBLINE_API_BETA_PACKAGES_ENABLED` | — |
| `MEND_RNV_API_SYSTEM_ALLOWED_USERS` | EE-168 | `rbac.systemAllowedUsers` | `PLUMBLINE_API_SYSTEM_ALLOWED_USERS` | — |
| `MEND_RNV_API_RBAC_BYPASS_USERS` | EE-169 | `rbac.bypassUsers` | `PLUMBLINE_API_RBAC_BYPASS_USERS` | — |
| `MEND_RNV_SERVER_RBAC_ENABLED` | EE-170 | `rbac.enabled` | `PLUMBLINE_SERVER_RBAC_ENABLED` | Product default `false` (U-45) |
| `MEND_RNV_CACHE_TTL_OVERRIDES_MAP` | EE-175 | `rbac.cacheTtl` | `PLUMBLINE_CACHE_TTL_OVERRIDES_MAP` | — |
| `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` | EE-198 | `api.enablePrometheusMetrics` | `PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS` | The EE path only. Port 9090 always serves metrics. |
| `MEND_RNV_PROMETHEUS_METRICS_ENABLED` | EE-198 | Not applicable | — | Retired EE name |
| `MEND_RNV_REQUEST_LOGGER_ENABLED` | EE-101 | `server.requestLogger` | `PLUMBLINE_REQUEST_LOGGER_ENABLED` | — |
| `MEND_RNV_SERVER_PORT` | EE-036 | `server.httpPort` | `PLUMBLINE_SERVER_PORT` | — |
| `MEND_RNV_CRON_LIBYEARS_MV_REFRESH` | EE-150 | `schedulers.libyearsRepair` | `PLUMBLINE_CRON_LIBYEARS_MV_REFRESH` | A repair task (U-49) |

### C.6 TLS and Node.js

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_SERVER_HTTPS_PORT` | EE-206 | `server.httpsPort` | `PLUMBLINE_SERVER_HTTPS_PORT` | — |
| `MEND_RNV_HTTP_SERVER_DISABLED` | EE-207 | `server.httpDisabled` | `PLUMBLINE_HTTP_SERVER_DISABLED` | Product default `false` (U-45) |
| `MEND_RNV_SERVER_HTTPS_CONFIG` | EE-206 | — | `PLUMBLINE_SERVER_HTTPS_CONFIG` | JSON; it wins over the path. `key` must be a `file://` value ([Section 11.8](11-security.md)). |
| `MEND_RNV_SERVER_HTTPS_CONFIG_PATH` | EE-206 | `server.httpsConfigFile` | `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` | Go TLS subset (partial) |
| `MEND_RNV_CLIENT_HTTPS_CONFIG` | EE-208 | — | `PLUMBLINE_CLIENT_HTTPS_CONFIG` | JSON; it wins over the path |
| `MEND_RNV_CLIENT_HTTPS_CONFIG_PATH` | EE-208 | `server.clientHttpsConfigFile` | `PLUMBLINE_CLIENT_HTTPS_CONFIG_PATH` | CAs added, not replaced |
| `MEND_RNV_SERVER_HOSTNAME` | EE-209 | Not applicable | — | No Worker. The jobs get `server.jobApiUrl`. |
| `MEND_RNV_NODE_OPTIONS` | EE-070 | Not applicable | — | No Node.js wrapper |
| `NODE_OPTIONS` | EE-070 | `pools[].env.NODE_OPTIONS` | — | Job `env` file |
| `RENOVATE_NODE_OPTIONS` | EE-070 | `pools[].env.RENOVATE_NODE_OPTIONS` | — | Job `env` file |
| `RENOVATE_NODE_ARGS` | EE-070 | `pools[].env.RENOVATE_NODE_ARGS` | — | Job `env` file. The wrapper exports it to the launcher ([Section 5.3](05-execution.md), ADR-033). |
| `MEND_RNV_DISABLE_GLOBAL_AGENT` | EE-012 | Not applicable | — | Node.js agent of the Mend services. The Go roles use the standard proxy names. |
| `MEND_RNV_ENABLE_HTTP2` | EE-012 | `hostRules[].enableHttp2` in a `renovateConfig` | — | A host-rule option of the CLI (renovate/lib/config/options/index.ts:L3362-L3369) |
| `NODE_TLS_REJECT_UNAUTHORIZED` | EE-235 | Not applicable | — | Refused: not in the `env` allowlist (EE-235) |
| `GIT_SSL_NO_VERIFY` | EE-235 | Not applicable | — | Refused: not in the `env` allowlist (EE-235) |

### C.7 Database

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_SQLITE_FILE_PATH` | EE-091 | Not applicable | — | PostgreSQL only (Q1) |
| `MEND_RNV_DATA_HANDLER_TYPE` | EE-092 | Not applicable | — | PostgreSQL only |
| `MEND_RNV_POSTGRES_SSL_PEM_PATH` | EE-092 | libpq | `PGSSLROOTCERT` | Standard name |
| `MEND_RNV_POSTGRES_IAM_AUTH_ENABLED` | EE-093 | `database.iamAuth` | `PLUMBLINE_POSTGRES_IAM_AUTH_ENABLED` | M7 (partial) |
| `PGDATABASE` | EE-092 | libpq | `PGDATABASE` | — |
| `PGUSER` | EE-092 | libpq | `PGUSER` | One role for each component |
| `PGPASSWORD` | EE-092 | libpq | `PGPASSFILE` | `PGPASSWORD` stops the start (Section 9.3) |
| `PGHOST` | EE-092 | libpq | `PGHOST` | — |
| `PGPORT` | EE-092 | libpq | `PGPORT` | — |
| `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` | EE-103 | `retention.historyDays` | `PLUMBLINE_DATABASE_HISTORY_TTL_DAYS` | — |
| `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` | EE-103 | `retention.historyCleanupCron` | `PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON` | — |

### C.8 Repository sync and job scheduling

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_SYNC_ON_STARTUP` | EE-016 | `sync.onStartup` | `PLUMBLINE_SYNC_ON_STARTUP` | Leader only |
| `MEND_RNV_SYNC_MODE` | EE-017 | `sync.mode` | `PLUMBLINE_SYNC_MODE` | Plus `sync.batchSize` (U-41) |
| `MEND_RNV_CRON_APP_SYNC` | EE-015 | `sync.cron` | `PLUMBLINE_CRON_APP_SYNC` | — |
| `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` | EE-019 | `sync.enqueueOnStartup` | `PLUMBLINE_ENQUEUE_JOBS_ON_STARTUP` | Leader only |
| `MEND_RNV_AUTODISCOVER_FILTER` | EE-018 | `sync.autodiscoverFilter` | `PLUMBLINE_AUTODISCOVER_FILTER` | — |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | EE-027 | `schedulers.all` | `PLUMBLINE_CRON_JOB_SCHEDULER_ALL` | EE default |
| `MEND_RNV_CRON_JOB_SCHEDULER_HOT` | EE-024 | `schedulers.hot` | `PLUMBLINE_CRON_JOB_SCHEDULER_HOT` | — |
| `MEND_RNV_CRON_JOB_SCHEDULER_COLD` | EE-025 | `schedulers.cold` | `PLUMBLINE_CRON_JOB_SCHEDULER_COLD` | — |
| `MEND_RNV_CRON_JOB_SCHEDULER_CAPPED` | EE-026 | `schedulers.capped` | `PLUMBLINE_CRON_JOB_SCHEDULER_CAPPED` | — |
| `MEND_RNV_CRON_JOB_SCHEDULER` | EE-024 | Not applicable | — | Deprecated in EE since 7.3.0. Use `schedulers.hot`. |
| `MEND_RNV_FORK_PROCESSING` | EE-022 | `sync.forkProcessing` | `PLUMBLINE_FORK_PROCESSING` | One name (U-37) |
| `MEND_RENOVATE_FORKS_PROCESSING` | EE-022 | Not applicable | — | Second EE name. Use `sync.forkProcessing` (U-37). |

### C.9 Logs and job log storage

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `LOG_LEVEL` | EE-101 | — | `PLUMBLINE_LOG_LEVEL` | Component logs. The job stdout level is always `info` (ADR-023). |
| `LOG_FORMAT` | EE-101 | — | `PLUMBLINE_LOG_FORMAT` | Default `json` |
| `MEND_RNV_DEBUG_MODE` | EE-101 | Not applicable | — | Refused: it prints secrets (r1 §4) |
| `MEND_RNV_LOG_HISTORY_DIR` | EE-098 | `logStore.filesystem.dir` | `PLUMBLINE_LOG_HISTORY_DIR` | With `logStore.type: filesystem` |
| `MEND_RNV_LOG_HISTORY_S3` | EE-099 | `logStore.s3.url` | `PLUMBLINE_LOG_HISTORY_S3` | With `logStore.type: s3` |
| `MEND_RNV_S3_FORCE_PATH_STYLE` | EE-099 | `logStore.s3.forcePathStyle` | `PLUMBLINE_S3_FORCE_PATH_STYLE` | — |
| `MEND_RNV_LOG_HISTORY_TTL_DAYS` | EE-102 | `retention.jobLogDays` | `PLUMBLINE_LOG_HISTORY_TTL_DAYS` | All stores (U-26) |
| `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` | EE-102 | `retention.logCleanupCron` | `PLUMBLINE_LOG_HISTORY_CLEANUP_CRON` | `off` allowed |
| `AWS_REGION` | EE-099 | `logStore.s3.region` | `AWS_REGION` | — |
| `AWS_ENDPOINT_URL_S3` | EE-099 | `logStore.s3.endpoint` | `AWS_ENDPOINT_URL_S3` | — |
| `AWS_ACCESS_KEY_ID` | EE-099 | `logStore.s3.accessKeyIdFile` | `PLUMBLINE_S3_ACCESS_KEY_ID_FILE` | File only |
| `AWS_SECRET_ACCESS_KEY` | EE-099 | `logStore.s3.secretAccessKeyFile` | `PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE` | File only |

### C.10 Worker behavior, cleanup and GitHub rate limits

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_WORKER_EXECUTION_TIMEOUT` | EE-064 | `limits.jobTimeoutMinutes` | `PLUMBLINE_JOB_EXECUTION_TIMEOUT` | Maximum 50, not 60 (partial) |
| `MEND_RNV_WORKER_CLEANUP` | EE-067 | Not applicable | — | Kubernetes deletes the VM and its disks after each job |
| `MEND_RNV_WORKER_CLEANUP_DIRS` | EE-067 | Not applicable | — | No cleanup list (U-47) |
| `MEND_RNV_DISK_USAGE_WARN_THRESHOLD` | EE-068 | `limits.diskUsage.warnThresholdPercent` | `PLUMBLINE_DISK_USAGE_WARN_THRESHOLD` | `0` turns it off (U-52) |
| `MEND_RNV_DISK_USAGE_FILTER` | EE-068 | `limits.diskUsage.filter` | `PLUMBLINE_DISK_USAGE_FILTER` | — |
| `MEND_RNV_WORKER_PACKAGE_INDEX_DISABLED` | EE-156 | `pools[].packageIndex` | — | Inverse value |
| `MEND_RNV_SINGLE_JOB_WORKER` | EE-065 | Fixed | — | Each VM runs one job |
| `MEND_RNV_EXIT_INACTIVE_COUNT` | EE-066 | Not applicable | — | No idle Worker (U-16) |
| `MEND_RNV_WORKER_QUEUES` | EE-055 | `pools[].queues` | — | YAML list; `all` is the wildcard |
| `MEND_RNV_VERSION_CHECK_INTERVAL` | EE-061 | Not applicable | — | The controller checks the image label before each dispatch (U-38) |
| `MEND_RNV_USER_AGENT` | EE-011 | Fixed | — | `plumbline/<version>` (ADR-019) |
| `RENOVATE_USER_AGENT` | EE-011 | `userAgent` in a `renovateConfig` | — | A global-only CLI option. Its CLI default is `Renovate/{{renovateVersion}} (https://github.com/renovatebot/renovate)` (renovate/lib/config/options/index.ts:L203-L211). Plumbline does not change it. |
| `PIP_INDEX_URL` | EE-231 | `pools[].env.PIP_INDEX_URL` or `tenants[].jobEnvFile` | — | Use the file for a URL with credentials |
| `MEND_RNV_GITHUB_RATE_LIMIT_MONITORING_ENABLED` | EE-013 | `rateLimits.github.monitoringEnabled` | `PLUMBLINE_GITHUB_RATE_LIMIT_MONITORING_ENABLED` | Plumbline default `true`, EE default `false` (Section 9.9) |
| `MEND_RNV_GITHUB_RATE_LIMIT_LOW_PERCENT` | EE-013 | `rateLimits.github.lowPercent` | `PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT` | Also the hold limit |
| `MEND_RNV_GITHUB_RATE_LIMIT_STALE_AFTER` | EE-013 | `rateLimits.github.staleAfter` | `PLUMBLINE_GITHUB_RATE_LIMIT_STALE_AFTER` | — |

### C.11 Renovate CLI variables

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `RENOVATE_REPOSITORY_CACHE` | EE-233 | Fixed | — | `repositoryCache: enabled` in `config.json` ([Section 5.4](05-execution.md)) |
| `RENOVATE_REPOSITORY_CACHE_TYPE` | EE-233 | Fixed | — | `local`, brokered through the job API |
| `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` | EE-233 | Not applicable | — | Not needed with `local` (U-48) |
| `RENOVATE_X_REBASE_PAGINATION_LINKS` | EE-006 | `github.rebasePaginationLinks` | — | The controller writes it to the job `env` file |
| `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL` | EE-223 | Not applicable | — | The controller sets `mergeConfidenceEndpoint` (OD-4). Refused in `pools[].env`. |
| `RENOVATE_PRIVATE_KEY` | EE-237 | `tenants[].privateKeyFile` | — | `privateKey` in `config.json` |
| `HTTP_PROXY` | EE-012 | `pools[].outboundProxy.httpProxy` for jobs | `HTTP_PROXY` for the roles | [Section 6.8](06-depot.md) |
| `HTTPS_PROXY` | EE-012 | `pools[].outboundProxy.httpsProxy` for jobs | `HTTPS_PROXY` for the roles | Section 6.8 |
| `NO_PROXY` | EE-012 | `pools[].outboundProxy.noProxy` for jobs | `NO_PROXY` for the roles | Section 6.8 |

### C.12 Kafka event notifications

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_KAFKA_TOPIC_NAME` | EE-195 | `events.kafka.topic` | `PLUMBLINE_EVENTS_KAFKA_TOPIC_NAME` | Default `plumbline-events`. A topic that does not exist never stops jobs. |
| `MEND_RNV_KAFKA_TOPIC_CONFIG` | EE-195 | `events.kafka.topicConfig` | — | YAML map; no JSON string form (ADR-039) |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG` | EE-194 | `events.kafka.producerGlobalConfig` | — | YAML map of the mapped keys. The EE form of one string with a JSON object (also as a `file://` or `base64://` value) is not accepted (ADR-039). |
| `MEND_RNV_KAFKA_PRODUCER_GLOBAL_CONFIG_PATH` | EE-194 | Not applicable | — | The YAML file holds the map. Secret values use `file://`. |
| `MEND_RNV_KAFKA_PARTITION_KEY_CANDIDATES` | EE-196 | `events.kafka.partitionKeyCandidates` | `PLUMBLINE_EVENTS_KAFKA_PARTITION_KEY_CANDIDATES` | — |

### C.13 Web UI

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `MEND_RNV_BACKEND_ADDR` | EE-179 | Not applicable | — | In-process calls |
| `MEND_RNV_BACKEND_SECRET` | EE-179 | Not applicable | — | The UI holds no server API secret |
| `MEND_RNV_GITHUB_CLIENT_ID` | EE-180 | `ui.github.clientId` | `PLUMBLINE_UI_GITHUB_CLIENT_ID` | — |
| `MEND_RNV_GITHUB_CLIENT_SECRET` | EE-180 | `ui.github.clientSecretFile` | `PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE` | File only |
| `MEND_RNV_GITHUB_REDIRECT_URI` | EE-180 | `ui.github.redirectUri` | `PLUMBLINE_UI_GITHUB_REDIRECT_URI` | — |
| `MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS` | EE-192 | `ui.enableAlternativeAvatars` | `PLUMBLINE_UI_ENABLE_ALTERNATIVE_AVATARS` | Default `false` (U-45) |
| `MEND_RNV_HTTPS_ENABLED` | EE-210 | `server.httpsConfigFile` | `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` | The UI uses the listener of `plumbline-api` |
| `MEND_RNV_CERT_FILE` | EE-210 | `server.httpsConfigFile` | `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` | `cert` in the file |
| `MEND_RNV_KEY_FILE` | EE-210 | `server.httpsConfigFile` | `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` | `key` in the file |
| `MEND_RNV_LISTEN_ADDR` | EE-192 | `server.httpPort` | `PLUMBLINE_SERVER_PORT` | All addresses |
| `MEND_RNV_CLIENT_CA_CERT` | EE-210 | Not applicable | — | No backend connection |
| `MEND_RNV_SESSION_AGE_OVERRIDE` | EE-192 | `ui.sessionAge` | `PLUMBLINE_UI_SESSION_AGE_OVERRIDE` | Default `12h` (U-35) |
| `MEND_RNV_PAGE_SIZE` | EE-185 | `ui.pageSize` | `PLUMBLINE_UI_PAGE_SIZE` | — |
| `MEND_RNV_UI_ENABLE_RUN_JOB` | EE-186 | `ui.enableRunJob` | `PLUMBLINE_UI_ENABLE_RUN_JOB` | — |
| `MEND_RNV_CSP_FORM_ACTION` | EE-192 | `ui.csp.formAction` | `PLUMBLINE_UI_CSP_FORM_ACTION` | — |
| `MEND_RNV_CSP_CONNECT_SRC` | EE-192 | `ui.csp.connectSrc` | `PLUMBLINE_UI_CSP_CONNECT_SRC` | — |
| `MEND_RNV_CSP_IMG_SRC` | EE-192 | `ui.csp.imgSrc` | `PLUMBLINE_UI_CSP_IMG_SRC` | — |

### C.14 Variables that the Mend images set

| Mend variable | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `RELEASE_VERSION` | EE-239 | Not applicable | — | OCI labels and `build` in `GET /system/v1/status` |
| `MEND_RNV_RENOVATE_VERSION` | EE-239 | Not applicable | — | Version label of the job image; `renovateVersion` in the status |
| `MEND_RNV_SQLITE_EXTENSIONS_PATHS` | EE-239 | Not applicable | — | No SQLite |
| `MEND_RNV_SQLITE_MIGRATIONS_DIR` | EE-239 | Not applicable | — | No SQLite |
| `MEND_RNV_POSTGRES_MIGRATIONS_DIR` | EE-094 | Not applicable | — | The binary embeds the migrations ([Section 3.7](03-data-model.md)) |
| `RENOVATE_X_EXEC_GPID_HANDLE` | EE-072 | Fixed | — | The job image sets `true` (ADR-007) |
| `RENOVATE_BINARY_SOURCE` | EE-071 | Fixed | — | `install`, or `global` for a pool with the full image ([Section 5.4](05-execution.md)) |
| `DOCKERFILE_NODE_DEFAULT_PATH` | EE-239 | Not applicable | — | Mend image internals |

### C.15 Retired names

| Retired name | EE row | Plumbline key | Plumbline environment | Note |
| --- | --- | --- | --- | --- |
| `ACCEPT_WHITESOURCE_TOS` | EE-254 | Not applicable | — | Class C |
| `LICENSE_KEY` | EE-254 | Not applicable | — | Class C |
| `PORT` | EE-254 | `server.httpPort` | `PLUMBLINE_SERVER_PORT` | Plumbline does not read `PORT` |
| `RENOVATE_PLATFORM` | EE-254 | `platform.type` | `PLUMBLINE_PLATFORM` | Plumbline never reads it from its own environment |
| `RENOVATE_ENDPOINT` | EE-254 | `platform.endpoint` | `PLUMBLINE_ENDPOINT` | — |
| `SCHEDULER_CRON` | EE-254 | `schedulers.hot` | `PLUMBLINE_CRON_JOB_SCHEDULER_HOT` | — |
| `WEBHOOK_SECRET` | EE-254 | `webhook.secretFile` | `PLUMBLINE_WEBHOOK_SECRET_FILE` | — |
| `GITHUB_APP_ID` | EE-254 | `github.appId` | `PLUMBLINE_GITHUB_APP_ID` | The prototype used this name |
| `GITHUB_APP_KEY` | EE-254 | `github.appKeyFile` | `PLUMBLINE_GITHUB_APP_KEY_FILE` | — |
| `RENOVATE_TOKEN` | EE-254 | Not applicable | — | The controller mints a token for each job (ADR-008) |
| `MC_API_SECRET_STATIC` | EE-254 | Not applicable | — | Removed by Mend |
| `WS_HOST_RULES_PRIVATE_KEY` | EE-254 | `tenants[].privateKeyFile` | — | — |

Sources: Renovate spec Appendix C.1 to C.16; r1 §1 rows named in the table; ADR-007; ADR-008; ADR-011; ADR-016; ADR-018; ADR-019; ADR-023; ADR-033; ADR-039; OD-4; design.md Part C.6, D.3; renovate/lib/config/options/index.ts:L203-L211, L3362-L3369.

## 9.5 Renovate configuration layers of the jobs

[Section 5.4](05-execution.md) owns the job configuration: the fixed keys, the merge order and the policy for the exec options. This section gives the schema of each layer in the YAML file and the checks at start.

### Layers

| Order (a higher order wins) | Layer | YAML key | Holds |
| --- | --- | --- | --- |
| 1 | Release defaults of Plumbline | — | For example `allowScripts: false`, `allowedCommands: []` |
| 2 | Pool | `pools[].renovateConfig` | Global options of the CLI, also the exec options |
| 3 | Tenant | `tenants[].renovateConfig` | Global options without the exec options |
| 4 | Repository rules that match, in the reverse of the rule order of Section 9.2. Thus the rule that wins merges last. | `repositoryRules[].renovateConfig` | Same as the tenant layer |
| 5 | Overlay for jobs with the reason `remediate` | `schedulers.remediate.preset`, `tenants[].remediate.preset`, `schedulers.remediate.orgs.<org>.preset` | Same as the tenant layer (EE-216, [Section 4.11](04-discovery-scheduling.md)) |
| 6 | Computed keys | — (controller) | Host rules of the fleet budgets ([Section 6.7](06-depot.md)) and the Merge Confidence keys (ADR-024) |
| 7 | Fixed keys and fixed host rules | — (controller) | Section 5.4. The credentials of the tenant files enter here as host rules. |

The configuration in the repository (for example `renovate.json`) applies after this, inside the CLI. The CLI decides which repository options it allows.

### Merge rule (Section 5.4)

- An object merges key by key, at all depths.
- An array replaces the array of a lower layer. `hostRules` and `packageRules` append, in layer order.
- A layer that sets a fixed key stops the start. The fixed keys are in Section 5.4.

### Options that a layer must not hold

| Option | Rule | Source |
| --- | --- | --- |
| A fixed key of Section 5.4 | Refused in every layer | design.md Part C.6 |
| `redisUrl`, `autodiscoverFilter`, `containerbaseDir`, `dryRun`, `writeDiscoveredRepos`, `dockerSidecarImage` | Refused in every layer | Section 5.4 |
| `globalExtends` | Refused in every layer. The CLI reads its presets as global configuration, so the content of the preset repository could set exec options and internal-host grants past the pool-only rule (Section 11.2.1, TM-23). | Design decision |
| `inheritConfigTrusted` | Refused in every layer. The host rules of the inherited configuration repository could then grant internal hosts against the fixed key `internalHostAccess: block` (Section 5.4.4, ADR-010). | Design decision |
| `allowedCommands`, `allowShellExecutorForPostUpgradeCommands`, `allowScripts`, `allowPlugins`, `allowedUnsafeExecutions`, `exposeAllEnv`, `allowedEnv`, `customEnvVariables`, `detectHostRulesFromEnv`, `allowCustomCrateGitRegistries`, `allowCustomJuliaRegistries` | Pool layer only (exec options) | ADR-016; Section 5.4 |
| `token`, `password`, `username` or `httpsPrivateKey` in a `hostRules` entry | Refused in every layer. Credentials come from the files of Section 9.3. | Section 5.4 |
| `secrets`, `privateKey`, `privateKeyOld`, `npmToken`, `npmrc`, `gitPrivateKey`, `gitPrivateKeyPassphrase` | Refused in every layer. Use the tenant files. | Design decision: the ConfigMap is not secret. |
| `binarySource` | Fixed by the pool image: `install`, or `global` for `imageVariant: full` | Section 5.4 |

No tenant file holds `gitPrivateKey` in version 1, so commit signing is not available in version 1. A later version can add a tenant file for it with its own design. (Design decision.)

A pool with `allowedCommands` or `allowedUnsafeExecutions` that is not empty, or with `allowScripts: true` or `allowPlugins: true`, is an exec pool. It must set `depot.kv` to `ro` or `off` (ADR-009, Q6, Section 5.4).

A CI test of the Plumbline repository compares the list of exec options with the global-only options of each new CLI version. A new option that can run a command stops the update until the owner classifies it (ADR-016).

### Checks

1. **Structure.** Plumbline checks each `renovateConfig` against `renovate-global-schema.json` of the CLI version of the release. Renovate generates this file (renovate/tools/generate-schema.ts:L24-L27). Plumbline uses it as data (ADR-018). The check covers the top-level options, their types and their enums, and the keys inside `force`. It refuses an unknown option, because the root of the schema has no `additionalProperties: false`. The server embeds only a derived extract of the file. The extract has the JSON types and the enum of each top-level option. It also marks each option whose value is a whole configuration (`force`). A script in `tools/` makes the extract from the pinned job base image, and CI fails on a difference ([Section 5.3.6](05-execution.md)). The same script also writes `cli-names-extract.json`, which holds the datasource names (keys of `dist/modules/datasource/api.js`) and the converted `RENOVATE_X_*` names. (Design decision.)
2. **Policy.** Plumbline applies the table above.
3. **Meaning.** The configuration check job of [Section 5.16](05-execution.md) runs `renovate-config-validator` for each pool (ADR-025, ADR-002). Section 5.16 owns the check configuration, the pool checksum, the states and the retries. This part does not copy them. The gate `config-check` holds a pool until the check of its current checksum has the state `passed`. The states `failed` and `error` raise the alert `PlumblineConfigCheckFailed` ([Section 10.5](10-operations.md)).

### Example

```yaml
pools:
  - name: default
    renovateConfig:
      onboarding: true
      onboardingConfig:
        extends: ["config:recommended"]
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    hostRulesFile: /etc/plumbline/secrets/tenants/coderpunch/host-rules.json
    renovateConfig:
      packageRules:
        - matchManagers: ["github-actions"]
          minimumReleaseAge: "3 days"
```

Take a job of `coderpunch/h3xinfra-apps` as an example. `onboarding` comes from the pool, and the `packageRules` entry comes from the tenant. The GHCR host rule comes from the file, and `token` comes from the controller.

Sources: ADR-002; ADR-009; ADR-016; ADR-018; ADR-024; ADR-025; Q6; design.md Part C.6; P1 §9.4; P2 §5.5; renovate/lib/config/options/index.ts:L136-L1305, L3788; renovate/lib/config/utils.ts:L7-L47; renovate/tools/generate-schema.ts:L24-L27.

## 9.6 Declared and API-managed objects

| Object | Declared in the YAML file | Managed through the API | Rule |
| --- | --- | --- | --- |
| Pool | yes (`pools`) | no | Pools exist only in the file (EE-055 substitute) |
| Worker queue | yes (`queues`) | yes (EE-123 to EE-126) | `worker_queue.declared = true` ([Section 3.2](03-data-model.md)) |
| Organization assignment | yes (`assignments.orgs`) | yes (EE-127, EE-128) | `queue_assignment.declared = true` |
| Repository assignment | yes (`assignments.repos`) | yes (EE-129, EE-130) | `queue_assignment.declared = true` |
| Queue `main` | implicit | listed only | Always exists; never deleted (U-22) |
| API key | no | yes ([Section 8.3](08-auth-rbac-ui.md)) | — |

### Reconcile at start

The controller leader does these steps at each lease take (ADR-025). The migrations ran before, at the start of the process. A step that finds no difference writes nothing:

1. Upsert each declared queue with its `description` and `locked`, and set `declared = true`. A queue with the same name that the API made becomes declared. The file wins.
2. Upsert each declared assignment, and set `declared = true`.
3. For a queue that has `declared = true` but is not in the file: delete it if the EE delete rules allow it (U-21). Else set `declared = false`, keep it, and log a warning. Plumbline never deletes `main`.
4. Delete each assignment that has `declared = true` but is not in the file.
5. Write one audit row for each change ([Section 8.3](08-auth-rbac-ui.md), "Audit catalogue").

### API rules

- A change or delete of a declared queue or assignment through the API gets `409` with `plumblineCode: declared-in-config` (ADR-016). In `strict` mode, `reason` also has the code. In `ee` mode, `reason` is `Conflict` ([Section 7.2](07-api-reporting-events.md)). The UI shows these objects without edit actions.
- The other EE rules stay (EE-124 to EE-130):
  - A new API queue is locked.
  - The delete of a locked queue gets `409`.
  - The reserved names `main`, `all` and `null` get `400`.
- Plumbline also refuses a delete with `409` while assignments or open jobs use the queue (U-21, [Section 4.8](04-discovery-scheduling.md)).
- An assignment through the API to a queue that an exec pool serves gets `409` with `plumblineCode: exec-pool-queue` (TM-23, [Section 11.5](11-security.md), [Section 4.8.2](04-discovery-scheduling.md)). Only the YAML file can assign a repository or an organization to such a queue. With the rule of `pools[].queues`, an exec pool serves only declared queues.

### Pools and queues

- A pool claims only jobs whose effective queue is in `pools[].queues`. `all` matches each queue (ADR-004).
- The effective queue is: repository assignment, then organization assignment, then `main`. The dispatcher resolves it at dequeue time (EE-051, U-24).
- A queue with open jobs and no pool raises the alert of EE-057 ([Section 10.5](10-operations.md)).
- Kata runs only on the three amd64 MS-01 nodes (context.md). Thus, each pool of the h3xinfra deployment runs on those nodes.

Sources: ADR-004; ADR-016; ADR-025; TM-23 (Section 11.5); r1 EE-050 to EE-057, EE-123 to EE-130, U-21, U-22, U-24; P1 §3.3 (rule O3 idea); P2 §4.7; renovate-ce-ee/docs/openapi-enterprise.yaml:L2344-L2390; context.md.

## 9.7 Example: the coderpunch values

These values follow design.md Part C.5 and the owner decisions of 2026-11-28. Values in angle brackets are placeholders. [Section 12.10](12-h3xinfra-deployment.md) owns the deployed values.

```yaml
schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: <App ID of coderpunch-plumbline>         # Q13 placeholder name
timeZone: UTC
schedulers:
  hot: "0 * * * *"
  cold: "5 * * * *"                               # hourly (Renovate spec Section 10.4 R7)
  capped: "20 0 * * 0"                            # EE default
  all: "30 0 1 * *"                               # EE default
  remediate:
    enabled: true                                 # Q5
    minSeverity: HIGH                             # Q5
webhook:
  debounce: 10s
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    trustTier: trusted                            # Q6
    maxConcurrentJobs: 2                          # Q16
    hostRulesFile: /etc/plumbline/secrets/tenants/coderpunch/host-rules.json   # GHCR read-only token (Q8)
    mergeConfidence: false                        # OD-4
pools:
  - name: default
    queues: [main]                                # not [all]: the canary and dry-run queues have their own pools (Section 12.10)
    class: m
    image: ghcr.io/coderpunch/plumbline-job:<CLI version>@sha256:<index digest>
    maxConcurrentJobs: 6
    jobTimeoutMinutes: 50                         # Q9: maximum; M0 and M1 measure the run times
    depot:
      kv: rw
      http: true
      state: true
      mergeConfidence: false
    egress: public443                             # Q7
rateLimits:
  github:
    monitoringEnabled: true
    holdEnabled: true
limits:
  clusterMaxJobs: 6                               # Q16
  perNodeMaxJobs: 2
  tenantStartsPerMinute: 2
depot:
  mergeConfidence:
    enabled: false                                # OD-4: off until the owner adds a Mend key
api:
  enabled: true
  enableSystem: true
  enableJobs: true
  enableReporting: true
  betaPackagesEnabled: true
  enablePrometheusMetrics: false                  # port 9090 serves the metrics (Section 7.1)
  enableExtension: true
  compatMode: strict
rbac:
  enabled: true
  oidcGroups:
    k8s-admins: admin
ui:
  signInModes: [gateway]                          # Q15
  publicUrl: https://<UI host name>
  gateway:
    issuerUrl: https://<Keycloak host>/realms/<realm>
    audience: <client ID of the Gateway OIDC filter>
events:
  sinks: []                                       # Q17: none, Loki reads stdout
logStore:
  type: postgres
```

The owner can change each default of Q1 and Q5 to Q18 (owner-decisions.md).

Sources: design.md Part C.5, F; owner-decisions.md (OD-4, Q5 to Q17); ADR-016; ADR-019; ADR-024; Section 7.1 (coderpunch switch values); Renovate spec Section 10.4 R7.

## 9.8 Checks at start

### File format

- Plumbline reads the file as YAML 1.2. A boolean is only `true` or `false`. The values `yes`, `no`, `on`, `y` and `n` are not booleans. A `bool` key with such a value stops the start. This fixes the EE value coercion problem (r1 EE-243, r1 §4).
- The Go library `gopkg.in/yaml.v3` decodes the YAML 1.1 values `yes`, `no`, `on` and `off` into a `bool` field (go-yaml/yaml@v3.0.1:README.md:L20-L22). Thus, the loader must check the raw scalar of each `bool` key, or use a library that decodes only YAML 1.2 booleans. A unit test with `enabled: yes` checks the rule.
- The scheduler value `off` is a string. Quote cron values, because they contain `*`.
- A duplicate key, an anchor or an alias stops the start.
- An unknown key stops the start, at every level (ADR-016). The free-form values are the `object` keys and these maps: `limits.jobPriorities`, `rbac.oidcGroups`, `assignments.*`, `schedulers.remediate.orgs`, `events.kafka.producerGlobalConfig` and `events.kafka.topicConfig`. These maps have their own key rules.
- The file holds one YAML document. A second document stops the start, also an empty one after `---`. (Design decision.)

### Schema

- The Plumbline repository has one JSON Schema of the file, `config.schema.json`. It sets `additionalProperties: false` on each object except the free-form values.
- The chart has a `values.schema.json`. Its `config` property is a copy of `config.schema.json`. A CI test makes sure that the two copies are equal.
- The copy adds two chart keys to `config`: `existingConfigMap` and `checksum` ([Section 10.9](10-operations.md), ADR-027). The chart removes them before it writes `config.yaml`. They are not keys of the YAML file.
- Thus, `helm template` in CI refuses a wrong value before Argo CD applies it (P1 §3.2). The binary checks the same schema at start. It does not read `config.schema.json`. It uses the Go types that `config.schema.json` comes from. A CI test keeps the two equal. (Design decision.)
- `plumbline config check --file <path>` runs all checks without the secret files. Use it in the CI of the deployment repository.

### Rules across keys

| Rule | Check |
| --- | --- |
| CHK-01 | `schemaVersion` is `1` |
| CHK-02 | `platform.type` is `github` before M7. `platform.endpoint` ends with `/`. |
| CHK-03 | The role has each secret file that it needs (Section 9.3). The file is not empty. The role `api` reads the two S3 key files whenever `logStore.s3.url` is set. They are necessary for `logStore.type: s3` and optional for the other types ([Section 3.5](03-data-model.md), ADR-037). |
| CHK-04 | `api.serverSecretFile`, if present: one or two lines; each line 32 bytes or more; not `abc123`, `renovate` or `renovate-api-secret` ([Section 8.2](08-auth-rbac-ui.md)) |
| CHK-05 | `webhook.secretFile`: 32 bytes or more; not `renovate` |
| CHK-06 | `limits.jobTimeoutMinutes`, `pools[].jobTimeoutMinutes` and `repositoryRules[].jobTimeoutMinutes` from 1 to 50 |
| CHK-07 | Each organization in one tenant only. Each tenant, pool and rule name unique. Each key of `schedulers.remediate.orgs` is an organization of some `tenants[].orgs`, compared without case, and no two keys are equal without case (ADR-039). Each `tenants[].presetRepositories` list has at most 5 values of the form `<owner>/<repo>`, and each `<owner>` is in `orgs` of the same tenant (Section 5.5.8). |
| CHK-08 | Each `pools[].image` matches the digest pattern. Each `pools[].env` name is on the allowlist and is not a refused `RENOVATE_X_*` name (Section 9.2). |
| CHK-09 | Each `renovateConfig` and each `preset` passes the checks of Section 9.5. No remediate preset (global, tenant or organization) has `force.osvVulnerabilityAlerts: false` ([Section 4.11.4](04-discovery-scheduling.md), ADR-039). |
| CHK-10 | An exec pool does not have `depot.kv: rw`. Its `queues` list has only queues of the `queues` section, not `main` and not `all` (TM-23). |
| CHK-11 | `ui.signInModes`: `gateway` alone; the keys of each mode set; `ui.publicUrl` with `https://`. With a mode, `ui.sessionKeyFile` has one line and `ui.encryptionKeyFile` has one or two lines, each of 64 hexadecimal characters. `ui.publicUrl` is an origin: no path other than `/`, no query and no fragment. With `gateway`, `ui.gateway.signOutPath` is a path that starts with one `/`, or an `https://` URL (`http://` only with `PLUMBLINE_DEV_MODE`). With `gateway`, `ui.gateway.idTokenHeader` is not `Authorization` (compared without regard to case): UI paths ignore the Authorization header (Section 8.1), and in that header Envoy sends `Bearer <token>`, not the raw token (Section 8.5). (Design decision, ADR-038.) |
| CHK-12 | `ui.csp.*` values without `*`, `'unsafe-inline'` or `'unsafe-eval'` (Section 8.7). Each `ui.csp` value is a list of CSP sources separated by single spaces: printable ASCII characters without `;` or `,`. `ui.csp.formAction` without `'none'` while `ui.signInModes` is not empty. `ui.cliDocsUrlTemplate` starts with `https://` and contains `{version}`. (Design decision, ADR-038.) |
| CHK-13 | `rbac.oidcGroups` values are `admin`, `operator` or `viewer`. The `rbac.cacheTtl` values are below the maximum. |
| CHK-14 | `server.httpDisabled: true` needs an HTTPS configuration in the `webhook` and `api` roles: `server.httpsConfigFile` or `PLUMBLINE_SERVER_HTTPS_CONFIG` (Section 9.3). The probes then use the port `https` by the Pod IP, with no SNI name and no client certificate (Section 10.1.4). So the configuration needs `baseConfig`, and `baseConfig` must not set both `requestCert` and `rejectUnauthorized`; an `SNIConfig` entry can require a client certificate. The other roles do not run the check. `plumbline config check` cannot see the environment of the roles. Without `server.httpsConfigFile`, it gives a warning. (Design decision.) |
| CHK-15 | `events.sinks` with `kafka` needs `metadata.broker.list` or its alias `bootstrap.servers`. Each key of the two Kafka maps is in the table of Section 9.2. With `http`, it needs `events.http.url` and the key file. Each bad value of the two Kafka maps gives one problem line that names the key, never the value (design decision, ADR-039): a value outside the accepted values of [Section 7.9](07-api-reporting-events.md) (the enums, the ranges, the booleans, a `host` or `host:port` list for the brokers, port 9092 by default); a key and its alias both set; a `file://` value without an absolute path; a `base64://` value that does not decode; a `file://` or `base64://` value on a `ssl.*.location` key, which takes a plain absolute path; `sasl.password` or `ssl.key.password` not as `file://`; a `sasl_*` protocol without `sasl.mechanisms`, `sasl.username` and `sasl.password`; SASL keys without a `sasl_*` protocol; `ssl.*` keys with `security.protocol: plaintext`; with the protocol `ssl` or `sasl_ssl`, `ssl.certificate.location` without `ssl.key.location` or the reverse, and `ssl.key.password` without `ssl.key.location`; `enable.idempotence: true` with acks other than `-1` (the problem names both keys). The value `none` of `events.sinks` is a problem that says that "none" is the empty list. An `http://` value of `events.http.url` needs `PLUMBLINE_DEV_MODE`. One table of keys serves this check and the sink (Section 7.9). |
| CHK-16 | `depot.mergeConfidence.enabled: true` needs the key file in the `depot-http` role. These rules apply too (design decision, ADR-039): `depot.mergeConfidence.enabled: true` needs `depot.http.enabled: true`; `datasources` is not empty, has no value twice, and has only values of the `allowedValues` of the pinned CLI (`go`, `maven`, `npm`, `nuget`, `packagist`, `pypi`, `rubygems`; a test compares the list with `options.json` of each pin); `upstream` is an `https://` URL without a query, a fragment or user information, and the loader adds a final `/`, as the CLI does; `upstreamTimeout` is above 0 and below 60 s; `maxQueueWait` and `responseCacheTTL` are 0 or more, and `responseCacheTTL` is at most 60 min; `budget.concurrency` is 1 or more; `placeholderToken` is not empty and has only printable ASCII characters; in the `depot-http` role, the key differs from `placeholderToken` (constant-time comparison). The key file follows Section 9.3: the loader removes one final line break and refuses an empty value, and also refuses a remaining CR, LF or other control character and each byte that is not visible ASCII or a space, because the key becomes an HTTP header value. The problem line names the key path, never the value. |
| CHK-17 | `PGSSLMODE` is `verify-full` or `verify-ca`. The environment has no `PGPASSWORD`. |
| CHK-18 | `limits.jobPriorities` keys are job reasons of ADR-021. Each value is from 0 to 1000000. (Design decision: `job.priority` is a PostgreSQL `integer`, and Section 4.6 adds the rule offset and the boost.) |
| CHK-19 | `assignments` use declared queues, or `main` for a repository |
| CHK-20 | A repository rule with `schedule` has a `name` that matches `^[a-z][a-z-]{0,30}$` ([Section 4.4](04-discovery-scheduling.md)) |
| CHK-21 | Controller only. Each tenant secret value for the job Secret key `redact` has 8 characters or more. The values are each host-rule `token`, `password` and `httpsPrivateKey` (`tenants[].hostRulesFile`, `repositoryRules[].hostRulesFiles`) and each value of `renovateSecretsFile` and `jobEnvFile`. The `redact` key has one line for each line of an `httpsPrivateKey`, so CHK-21 checks each of these lines. An `httpsPrivateKey` must be a string. (Design decision.) The wrapper does not redact a shorter value ([Section 5.3.4](05-execution.md), [Section 11.7](11-security.md)). |
| CHK-22 | `depot.kv.address` is `host:port`: no scheme, a host that is a DNS name or an IP address, and a port of digits only from 1 to 65535. Each `depot.kv.jobCommands` entry matches `^[a-z][a-z-]*(\|[a-z][a-z-]*)?$` and is not `all`. The list is not empty and contains `get` ([Section 6.3](06-depot.md)). It has no entry `client` and no entry that starts with `client\|`, because Valkey counts the names of a connection for no memory limit ([Section 6.2](06-depot.md), ADR-040). (Design decision, ADR-036.) |
| CHK-23 | Each `depot.http.hosts[].host` and each `redirectTargets` value is a lowercase DNS name without a port, and not an IP address. Each rule `path` compiles as a glob of Section 6.6. With `depot.http.enabled: true`, the `URL_REPLACE_*` pairs keep the order rule of Section 6.8: no `TO` value starts with the `FROM` value of a later pair. With `depot.http.enabled: true`, the allowlist allows the `github.com` path of `OSV_OFFLINE_DATABASE_URL` (Section 6.8). `depot.http.forwardProxy.enabled` is `false` ([Section 6.11](06-depot.md)). The host of `depot.http.adminUrl` has the form `<service>.<namespace>.svc` or `<service>.<namespace>.svc.cluster.local` (Section 6.6). (Design decision, ADR-036.) When the remediate scheduler is on for any tenant ([Section 4.11.2](04-discovery-scheduling.md)): `depot.http.enabled` is `true`, the allowlist allows the path `/<ECOSYSTEM>/all.zip` of the OSV export host for each ecosystem of Section 4.11.6, `api.enableReporting` and `api.betaPackagesEnabled` are `true` (the index write condition of Section 7.7), and at least one pool has `packageIndex: true`. A scan without these settings cannot read the export, or matches nothing. (Design decision, ADR-039.) |
| CHK-24 | Each `rateLimits.hostBudgets` entry has a `budget` above 0 and a `matchHost` that names a host. The pair of the host name of `matchHost` and `option` is unique. A `concurrentRequestLimit` entry has an integer `budget` and a bare host name in `matchHost`. A `maxRequestsPerSecond` entry has an integer `budget` while the release constant for fractional values is off ([Section 6.7](06-depot.md)). (Design decision, ADR-036.) |
| CHK-25 | No pool without `dryRun` serves a queue of a pool with `dryRun: full`. A pool with the queue `all` serves each queue. (Design decision, ADR-036.) |
| CHK-26 | Role `api` with `logStore.type: s3`. No S3 key file has the value `minioadmin`, the example of the S3 documentation (constant-time comparison; the problem line never shows the value). `logStore.s3.region` is set when `logStore.s3.endpoint` is empty. Each segment of the prefix of `logStore.s3.url` matches `^[A-Za-z0-9._-]+$` and is not `.` or `..`, and no segment is empty, after the removal of a final `/`. An `http://` endpoint needs `PLUMBLINE_DEV_MODE` (the `url` rule of Section 9.3). (Design decision, ADR-037.) |

CHK-21 needs the tenant files. Thus `plumbline config check` without the secret files does not run it. For the same reason, it does not run the `minioadmin` part of CHK-26. The controller reads the tenant files again at each dispatch (Section 9.3). CHK-21 thus sees a rotated value only at the next start of the controller. Use 8 characters or more for each rotated tenant secret value. (Design decision.)

The loader parses each cron with the parser of the schedulers. A step that is not less than the size of its range (for example `*/60` or `0 */24 * * *`) stops the start. Each `sync.autodiscoverFilter` and `repositoryRules[].match` pattern must compile as in Section 4.3.1. A numeric brace range of more than 1000 values stops the start.

Warnings that do not stop the start:

- `rateLimits.github.holdEnabled: true` with `monitoringEnabled: false`. The low hold has no data then. The secondary hold stays ([Section 6.7](06-depot.md)).
- A pool queue that is not `main`, `all` or a declared queue.
- A `MEND_RNV_*` variable in the environment (Section 9.1).
- `server.httpDisabled: true` without `server.httpsConfigFile` in `plumbline config check`. The `webhook` and `api` roles then need `PLUMBLINE_SERVER_HTTPS_CONFIG`.
- A pool with `packageIndex: false` while another pool has `packageIndex: true` and the remediate scheduler is on for any tenant. The scan does not see the repositories of that pool ([Section 4.11](04-discovery-scheduling.md)). (Design decision, ADR-039.)
- A configuration in which no stream reaches a configured sink, for example `events.typed: false` with only `log` or `http` ([Section 7.9](07-api-reporting-events.md)). (Design decision, ADR-039.)
- `depot.mergeConfidence.enabled: true` while no pair of a tenant and a pool has both Merge Confidence switches on. Also a tenant or pool switch that is on while `depot.mergeConfidence.enabled` is off. The controller then writes no Merge Confidence key ([Section 6.12](06-depot.md)). (Design decision, ADR-039.)
- A `rateLimits.hostBudgets` entry for `api.github.com` with the scope `installation`, where the sum of `max(1, min(16, floor(B / n)))` for `n` from 1 to the largest tenant cap is above 100. `B` is the budget. The computed limits then do not meet NFR-RATE-002 ([Section 6.7](06-depot.md)). (Design decision, ADR-036.)

The `remediate` presets enter the check configuration and the checksum of each pool when the remediate scheduler is on for any tenant ([Section 5.16.2](05-execution.md), layer 5). Thus, a preset that the check refuses stops the dispatch of each pool. (Design decision.)

### Report

Plumbline collects all problems first. It then prints one error with one line for each problem and exits with a status that is not 0. These rules hold for the lines (design decision):

- One fault gives one line. A value that cannot be decoded (for example `null`, or a number for a string) or that its type refuses (for example a relative `path`) has only that line. No later rule judges the default that such a key keeps. A rule that looks for a name in a list with such a value gives no line for the name. A name that no value of the list can match (for example the queue `null`, or a name that the pattern of the list refuses) keeps its line. An entry whose name is listed twice is not known to such a rule.
- A file that is not a YAML mapping has one line, and no line for a missing key.
- No line shows a password. The value of a URL, a host or an address that has an `@` is not in the line.

The prototype uses the same pattern (prototype:internal/config/config.go:L422-L424). The Pod then shows `CrashLoopBackOff`, and the log names each problem.

```go
package config

// Problem is one configuration error or warning, with the key path.
type Problem struct {
	Path    string // for example "pools[0].image"
	Message string
	Warning bool
}

// Load reads the YAML file and the environment, applies the defaults and runs all checks.
// A Problem with Warning == false makes the returned *Config nil.
func Load(path string, getenv func(string) string, role Role) (*Config, []Problem)
```

Sources: ADR-002; ADR-008; ADR-016; ADR-021; ADR-027; ADR-036; ADR-037, ADR-038; ADR-039; TM-23; r1 §4, EE-243; P1 §3.2; prototype:internal/config/config.go:L221-L235, L394-L424; https://raw.githubusercontent.com/go-yaml/yaml/v3.0.1/README.md (accessed 2026-11-28); Section 4.4; Section 7.9; Section 4.11, Section 13.4.7.

## 9.9 Product defaults for undocumented EE defaults (U-45)

**U-45 rule.** The EE sources give no default for four variables (r1 U-45). Plumbline uses these product defaults. Of these four, the coderpunch values change only `rbac.enabled`.

| EE variable | Plumbline key | Product default | Reason | coderpunch |
| --- | --- | --- | --- | --- |
| `MEND_RNV_HTTP_SERVER_DISABLED` | `server.httpDisabled` | `false` (plain HTTP on) | Inside the cluster, the Gateway and network policy protect the plain listener. TLS stays an option (EE-207). | `false` |
| `MEND_RNV_SERVER_RBAC_ENABLED` | `rbac.enabled` | `false` | EE turns RBAC on only on request (r1 EE-170) | `true` |
| `MEND_RNV_UI_ENABLE_ALTERNATIVE_AVATARS` | `ui.enableAlternativeAvatars` | `false` | GitHub.com avatars need no authentication (r1 EE-192 note) | `false` |
| `MEND_RNV_GITHUB_REBASE_PAGINATION_LINKS` | `github.rebasePaginationLinks` | `false` | Only GHES needs it (EE-006) | `false` |

The other defaults of Section 9.2 are the EE defaults where EE has one. This table lists the known differences (ADR-033). A new difference must get a row here.

| Plumbline key or rule | Plumbline | EE | Reason |
| --- | --- | --- | --- |
| `rateLimits.github.monitoringEnabled` | `true` | `false` (Renovate spec Appendix C.10) | The dispatch hold needs the snapshots ([Section 6.7](06-depot.md)). |
| `limits.jobTimeoutMinutes` | `30`, maximum `50` | `60` | The job token lives 1 hour (EE-064, ADR-008, Q9). |
| `ui.sessionAge` | `12h`; no `0` value | `0`, which is "disabled" | U-35 ([Section 8.5](08-auth-rbac-ui.md)) |
| `rbac.cacheTtl.rbacIdentity` | `1h` | `8h` | U-54 ([Section 8.4](08-auth-rbac-ui.md)) |
| `events.kafka.topic` | `plumbline-events` | `mend-renovate-ee` (Renovate spec Appendix C.12) | The name must not look like a Mend product (ADR-019). |
| `logStore.filesystem.dir` | `/var/lib/plumbline/logs` | `/tmp/renovate` (Renovate spec Appendix C.9) | A volume path of Plumbline, not a temporary directory (EE-098) |
| Removal of a user from `rbac.systemAllowedUsers` or `rbac.bypassUsers` | Takes effect at the rolling restart of the configuration change | Takes effect immediately | The lists are configuration, and Plumbline has no hot reload (ADR-016, Section 8.4). |

The tables mark a value without a source as "initial".

Sources: ADR-008; ADR-016; ADR-019; ADR-033; r1 U-35, U-45, U-54, EE-006, EE-013, EE-064, EE-098, EE-170, EE-175, EE-192, EE-195, EE-207; design.md Part C.5, D.3; Renovate spec Appendix C.3, C.5, C.6, C.9, C.10, C.12, C.13.

## 9.10 Requirements trace

| Requirement | Section of this part |
| --- | --- |
| FR-CFG-001 Three layers | 9.1 |
| FR-CFG-002 Unknown key or wrong type stops the start | 9.2, 9.8 |
| FR-CFG-003 Environment names and `*_FILE` secrets | 9.3 |
| FR-CFG-004 No `MEND_RNV_*` reader; name map | 9.1, 9.4 |
| FR-CFG-005 Repository rules and their order | 9.2 (`repositoryRules`), 9.5 |
| FR-CFG-006 Rolling restart, no hot reload | 9.1 |
| FR-CFG-007 Product defaults of U-45 | 9.9 |
| FR-CFG-008 Pools in the YAML file | 9.2 (`pools`), 9.6 |
| FR-AUTH-012 First-class RBAC values | 9.2 (`rbac`) |
| FR-UI-013 UI settings under `PLUMBLINE_UI_*` names | 9.2 (`ui`), 9.3 |
| NFR-GITOPS-001 Git holds the instance configuration with the declared queues | 9.6 |
| NFR-OPS-002 Plain checks instead of large validator programs | 9.8 |

[Section 1.3](01-requirements.md) and Section 1.4 give the requirements. [Section 13.3](13-testing-milestones.md) gives the acceptance tests.

Sources: Section 1.3; Section 1.4; design.md Part E.
