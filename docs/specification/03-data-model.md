# 3. Data model and storage

This file specifies where Plumbline keeps its data. It gives the stores, the effect of a loss and the full PostgreSQL schema. It gives the SQL of the queue, the leader lease and the scheduler fires. It also gives the log stores, retention, migrations, backup and the method to measure the database size.

This file owns these EE rows and U-items. [Appendix A](appendix-a-ee-parity.md) gives the status of all rows.

| ID | Item | Status | Section |
| --- | --- | --- | --- |
| EE-091 | SQLite | not covered (Q1 default) | 3.1 |
| EE-092 | PostgreSQL | covered | 3.1 |
| EE-093 | Amazon RDS IAM authentication | partial (M7) | 3.1 |
| EE-094 | Schema migrations | covered | 3.7 |
| EE-095 | Stored state | covered | 3.2 |
| EE-096 | Task ID type depends on the database | covered | 3.2 |
| EE-098 | Directory log store | partial | 3.5 |
| EE-099 | S3 log store | covered (M3) | 3.5 |
| EE-102 | Log cleanup | covered | 3.6 |
| EE-103 | Database history cleanup | covered | 3.6 |
| U-18 | Primary election details | rule | 3.4 |
| U-26 | S3 log layout and cleanup | rule | 3.5, 3.6 |
| U-27 | Log time zone and retention mismatch | rule | 3.5, 3.6 |
| U-39 | Schema migration and upgrades | rule | 3.7 |

**Owner decision OD-1 (2026-11-28).** Plumbline reuses the code of the owner's prototype `h3xcat/renovate-orchestrator` in the new repository `coderpunch/plumbline`. This file ports the queue SQL and the test helpers of `prototype:internal/store`, `prototype:internal/pgqueue` and `prototype:internal/dbtest`. The prototype has no migration files. Its schema is one idempotent DDL string that each Pod applies at start (`prototype:internal/store/store.go:L50-L77`). Section 3.3.13 and Section 3.7.7 say what Plumbline reuses, changes and removes.

## 3.1 Stores and loss impact

PostgreSQL is the only durable control store (ADR-003). Kubernetes holds only the Pod and the Secret of each active job. The other stores hold data that Plumbline can rebuild, or they are optional. There are no custom resources (ADR-016).

| Store | Content | Writers | Size driver | Loss impact | Backup |
| --- | --- | --- | --- | --- | --- |
| `plumbline-pg`: CloudNativePG (CNPG) `Cluster`, PostgreSQL 18.x, 2 instances on Longhorn, database `plumbline`, schema `plumbline` | All tables of Section 3.2 | `plumbline-controller`, `plumbline-api`, `plumbline-webhook`, each with its own role | Repositories, jobs for each repository, retention, log and cache bytes (Section 3.9) | Without a backup, Plumbline loses history, logs, reports, queue assignments, API keys and sessions. App Sync rebuilds organizations and repositories. | Daily logical backup (Section 3.8) |
| Kubernetes API (etcd) | Pod and Secret `plumbline-job-<jobId>` of each active job; Pod and Secret of a configuration check that runs ([Section 5.16](05-execution.md)) | `plumbline-controller` | Active jobs only (cluster cap) | The active jobs end. The controller finalizes them and retries one time ([Section 5.10](05-execution.md)). | None. Nothing durable is there. |
| `depot-kv` (Valkey, no persistence) | Renovate package cache keys `plb:<tenant>:...`; ACL users of active jobs | Job VMs (keys), `plumbline-controller` (ACL users) | Distinct packages of each trust domain. Not measured (r2 §9). | Cold package cache and more upstream requests. The cold-L1 rule applies ([Section 6.7](06-depot.md)). | None. Rebuildable. |
| `depot-http` disk (one Longhorn PVC for each replica) | Cached tool files and the OSV database | `depot-http` | Distinct tool versions. Not measured. | Cold mirror and more upstream downloads | None. Rebuildable. |
| S3 bucket (optional, log store `s3`) | Debug logs of jobs | `plumbline-api` | Jobs × debug log bytes × log TTL | Plumbline loses the debug logs. stdout chunks of the last 2 days stay. | Choice of the owner |
| Volume (optional, log store `filesystem`) | Debug logs of jobs | `plumbline-api` | Same as S3 | Same as S3 | Choice of the owner |
| Event sink (optional) | Events after delivery | Outside Plumbline | Not applicable | Outside Plumbline | Not applicable |
| Loki | stdout of all Pods | Cluster Alloy pipeline | Cluster retention | None for Plumbline | Not applicable |
| Prometheus | Metrics | Scrape | Not applicable | None for Plumbline | Not applicable |
| Browser local storage | Theme choice of the Web UI | UI | Not applicable | The UI uses the default theme | Not applicable |

Merge Confidence has no table. The pass-through proxy in `depot-http` keeps no response cache by default (OD-4).

### 3.1.1 Database connection (EE-092)

Each role reads the libpq environment variables, as EE does (EE-092). With an empty connection string, the driver reads the standard `PG*` variables (`prototype:internal/config/config.go:L99-L102`). Plumbline has no `DATABASE_URL` variable.

| Variable | Value | Note |
| --- | --- | --- |
| `PGHOST` | `plumbline-pg-rw.plumbline-system.svc` | The CNPG read-write Service `<cluster>-rw`. It always points to the current primary (h3xinfra:playbooks/10-keycloak/README.md:L54-L57). The name has the namespace, because `plumbline-api` and `plumbline-webhook` run in the namespace `plumbline` ([Section 12.2](12-h3xinfra-deployment.md)). The `pgpass` lines use the same host. |
| `PGPORT` | `5432` | - |
| `PGDATABASE` | `plumbline` | - |
| `PGUSER` | `plumbline_controller`, `plumbline_api`, `plumbline_webhook` or `plumbline_migrate` | One role for each component (Section 3.2.2). |
| `PGPASSFILE` or `PGPASSWORD` | A file or a value from the Secret of the role. Use `PGPASSFILE` ([Section 9.3](09-configuration.md)). | Terraform writes the Secret ([Section 12.2](12-h3xinfra-deployment.md)). |
| `PGSSLMODE` | `verify-full` or `verify-ca` | Other values stop the start, except in the development mode of Section 9.3. |
| `PGSSLROOTCERT` | Path of the CA file of the CNPG server certificate | Replaces `MEND_RNV_POSTGRES_SSL_PEM_PATH` (EE-092). |
| `PGAPPNAME` | `plumbline-<role>` | Shows the role in `pg_stat_activity`. |
| `PLUMBLINE_DB_MAX_CONNS` | Initial: controller 8, api 16, webhook 4 | [Section 9.3](09-configuration.md) defines the variable. The prototype uses the job concurrency plus 4 (`prototype:internal/app/app.go:L245`), with a minimum of 4 (`prototype:internal/store/store.go:L91-L93`). |

Pool rules:

- The pool closes a connection after 30 minutes of life and after 5 minutes without use. It checks idle connections each 30 seconds. Thus, after a CNPG failover, no connection stays on a demoted primary (ported from `prototype:internal/store/store.go:L95-L99`).
- Each connection has socket buffers of 128 KiB in each direction (initial). The kernel uses up to two times this value and counts it for the memory limit of the container ([Section 10.2.5](10-operations.md)). Without a value, a buffer grows to about 6 MiB while a large row waits. (Design decision, ADR-040.)
- At start, a process retries the first connection for 45 seconds. After that, the process exits, and Kubernetes restarts it (ported from `prototype:internal/app/app.go:L238-L255`).
- Each process has one connection outside the pool for `LISTEN`. It opens this connection again after an error and after 30 minutes. After each new `LISTEN`, the process polls one time, because it can miss a notification during the gap. (Design decision. The prototype has no `LISTEN`, Section 3.3.13.)
- The driver keeps the last parameters and the last rows of a connection in memory, also while the connection is idle. A value can have more than 25 MiB. Thus, the pool counts the memory that the protocol messages above 8 KiB of a connection can keep, for the life of the connection and for both directions together. A row counts with the size of its read buffer, which has up to two times the size of the row. A byte of a statement counts 6 times (initial): the driver puts all parameters of a statement into one array, which grows in steps, and it keeps the old array of each parameter. Above 2 MiB together (initial), the pool closes the connection when it comes back. Thus, an idle connection keeps at most about 2 MiB. One statement of more than 341 KiB, or a row of more than 2 MiB, closes its connection. The next statement then waits for a new connection, about 6 ms without TLS. A connection that a process holds, for `LISTEN` or for an advisory lock, stays open. (Design decision, ADR-040.)
- One Plumbline instance uses one database. Two instances on one database claim the jobs of each other (`prototype:docs/components/queue-and-persistence.md`, "Operational constraints").

### 3.1.2 Database options that Plumbline does not use by default

- **EE-091 SQLite: not covered.** This is the default of Q1, and the owner can change it. Plumbline runs only on Kubernetes with PostgreSQL. A developer uses a throwaway PostgreSQL through the test helper of Section 3.7.8.
- **EE-093 Amazon RDS IAM authentication: partial.** On CNPG, the roles use passwords. M7 adds a password provider hook. An RDS IAM provider comes only if a user needs it. If the environment has `PGPASSWORD` and a provider, the process does not start. EE has the same rule ([Renovate spec Section 7.7](../reference/renovate-specification/07-mend-renovate-ee.md)).

```go
// PasswordProvider gives the password for one new connection.
// The pool calls it before each new connection (EE-093, M7).
type PasswordProvider interface {
	Password(ctx context.Context, host string, port uint16, user string) (string, error)
}
```

Sources: ADR-003, ADR-016, ADR-040, OD-1, OD-4, Q1; P2 §3.1; P1 §3.1; P3 §3.1; r1 EE-091 to EE-093; Renovate spec Section 6.4, Section 7.7; renovate-ce-ee/docs/configuration-options.md:L501-L514; prototype:internal/config/config.go:L99-L102; prototype:internal/store/store.go:L84-L110; prototype:internal/app/app.go:L230-L270; h3xinfra:playbooks/10-keycloak/README.md:L54-L57; docs/runbook-network-policy-rollout.md:L66; r2 §9.

## 3.2 PostgreSQL schema

### 3.2.1 Conventions

- One database `plumbline` and one schema `plumbline`. The role `plumbline_migrate` owns the schema and all objects in it.
- Runtime SQL uses names with the schema, for example `plumbline.job`. The migration files set `search_path` to `plumbline`.
- All times are `timestamptz`. The database clock (`now()`) sets each lease time, queue time and retention time. Thus, the clocks of the replicas do not matter.
- Job IDs are `uuid`, because the EE schema `JobId` is a string with the format `uuid` (OA:L3612-L3614).
- Task IDs are `text` on every back end. This fixes the EE defect of EE-096, where `TaskMeta.id` is an integer on SQLite and a string on PostgreSQL (OA:L2770-L2777).
- Organization and repository IDs are `bigint` identity values. The API shows them as decimal strings, because `OrgMeta.id` and `RepositoryStats.id` are strings (OA:L2976-L2990, OA:L3249-L3260).
- A closed set of values is `text` with a `CHECK` list. Plumbline does not use enum types. A migration can remove a value from a `CHECK` list in a contract step, but PostgreSQL cannot remove a value from an enum type. (Design decision.)
- JSON that comes from a job is `jsonb`. `plumbline-api` checks it before it writes it ([Section 7.6](07-api-reporting-events.md)).
- Table names are singular and in `snake_case`. Section 3.2.13 maps the documented EE table names.
- Platform names keep their case. A generated lower-case column serves lookups, because GitHub resolves names without regard to case (`prototype:docs/components/queue-and-persistence.md`, "The JobQueue interface").

### 3.2.2 Roles

Terraform layer `35-plumbline` creates the four login roles in the CNPG `Cluster` ([Section 12.2](12-h3xinfra-deployment.md)). `plumbline_migrate` owns the database `plumbline`. Migration `0001` grants the table rights (Section 3.2.12). The grants put the trust boundaries of ADR-013 into the database.
| Role | Used by | Rights |
| --- | --- | --- |
| `plumbline_migrate` | The migration step of `plumbline-controller`, and `plumbline migrate` | Owner of the schema and all objects. DDL only. No runtime query uses it. |
| `plumbline_controller` | `plumbline-controller` | Writes the inventory, the active job states, history, leases, fire records, stdout chunks, the configuration check results, system cancel requests and retention. It cannot read webhook payloads, report data, uploaded logs, repository caches, sessions or API keys. In `webhook_inbox`, it reads only the column `delivery_id`, for the redelivery step of [Section 4.2](04-discovery-scheduling.md). |
| `plumbline_api` | `plumbline-api` | Reads all tables. It writes only `pending` job rows (row-level security, Section 3.2.12). It also writes uploads, reports, the package index, queues, assignments, sessions, API keys, events and the `events` lease row. Its inbox worker also deletes old `webhook_inbox` rows (Section 3.6.2). |
| `plumbline_webhook` | `plumbline-webhook` | `INSERT` of four columns of `webhook_inbox`, and `SELECT` of `delivery_id`. `ON CONFLICT` needs `SELECT` on the columns of the conflict target (PostgreSQL INSERT documentation). |

### 3.2.3 Table catalogue

Writers and readers: C = `plumbline_controller`, A = `plumbline_api`, W = `plumbline_webhook`. "Excluded" in the backup column means that the daily backup keeps the table definition but not its rows (Section 3.8).

| Table | Content | Writers | Readers | EE schema | Retention (Section 3.6) | Backup |
| --- | --- | --- | --- | --- | --- | --- |
| `schema_migrations` | Applied migrations | migrate | C, A, W | (EE `migrations`) | Never deleted | Yes |
| `platform` | The one SCM platform of the instance | C; A (`last_valid_webhook_at`) | C, A | `Status.platform`, `endpoint`, `webhooks` | Not time-limited | Yes |
| `tenant` | Trust domains and fairness units | C | C, A | None | Not time-limited | Yes |
| `org` | Organizations | C | C, A | `OrgMeta`, `Organization` | History TTL after removal | Yes |
| `repo` | Repositories | C; A (report columns) | C, A | `RepositoryInfo`, `RepositoryStats` | History TTL after removal | Yes |
| `worker_queue` | Worker queues | A; C (declared rows) | C, A | `WorkerQueue` | Not time-limited | Yes |
| `queue_assignment` | Organization and repository queue assignments | A; C (declared rows) | C, A | `AssignOrgQueueRequest`, `AssignRepoQueueRequest` | Not time-limited | Yes |
| `job` | Active queue entries (`pending` and active states) | C; A (`pending` rows only) | C, A | `Job`, `JobInfo` | Until the entry ends | Yes |
| `job_attempt` | One row for each claim of a job | C | C, A | `JobInfo.queueName` of an attempt | History TTL | Yes |
| `job_history` | Finished jobs | C; A (cancel and `purge` of `pending` rows) | C, A | `FinishedJob`, `JobReport` | History TTL | Yes |
| `job_cancel` | Cancel requests for active jobs | A; C (system stops) | C, A | None | Until the job ends | Yes |
| `job_token` | Hashes of job API tokens | C | C, A | None | 1 day after expiry | Yes |
| `job_result` | Checked results of a job attempt | A | C (scalar columns), A | `JobSummaryExtended.artifactErrors` | History TTL | Yes |
| `task` | Open and active tasks | C, A | C, A | `Task`, `TaskMeta` | Until the task ends | Yes |
| `task_history` | Finished tasks | C, A | C, A | `Task` | History TTL | Yes |
| `webhook_inbox` | Verified webhook deliveries | W (insert); A (processed state, retention delete) | A; C and W (`delivery_id` only) | None | 7 days | Yes |
| `leader_lease` | Leases `controller` and `events` | C (`controller`), A (`events`) | C, A | None | Not time-limited | Yes |
| `scheduler_state` | Cron settings and last fire of each scheduler | C | C, A | `Scheduler`, `CronMeta` | Not time-limited | Yes |
| `scheduler_fire` | One row for each cron fire | C | C, A | None | 7 days; newest row of each scheduler kept | Yes |
| `rate_limit_snapshot` | Last GitHub rate-limit snapshot of each organization | C | C, A | `OrgRateLimitSnapshot` | With the organization | Yes |
| `pool_check` | Results of the configuration check of each pool ([Section 5.16](05-execution.md)) | C | C, A | None | Newest 10 rows of each pool | Yes |
| `pool_state` | Current checksum, image and image state of each pool (migration 0002, Section 3.2.14) | C | C, A | `Pools` of the extension API | Row deleted when the pool leaves the configuration | Yes |
| `job_log_chunk` | stdout of jobs, zstd chunks | C; A (`raw_pending`) | A | Feeds the log API | 2 days or log TTL | Excluded |
| `job_artifact` | Metadata of debug logs and reports | A; C (delete of deleted rows) | A | `JobReport.logLocation`, `LogsNotFound` | Data: log TTL. Row: history TTL. | Yes |
| `job_artifact_part` | Data of `postgres` artifacts, 256 KiB parts | A | A | Feeds the log API | Log TTL | Excluded |
| `repo_cache` | depot-state: repository cache files, two generations | A; C (delete) | A | None | Two generations; 30 days after removal | Excluded |
| `repo_report` | Last report data of each repository | A | A | `RenovateDashboard`, `LibYearsWithContext`, `PostRunRepositoryInfo` | With the repository | Yes |
| `org_aggregate` | Totals of each organization | A (ingest); C (finalize, `rollup-repair`) | A | `OrgReport`, `RenovateRepositoryStatuses` | With the organization | Yes |
| `pull_request` | Pull requests of the bot | A | A | `PullRequestStats` | With the repository | Yes |
| `package_usage` | Package index: dependency occurrences | A; C (delete at removal) | A | GraphQL `Usage` | Replaced at each indexed job | Yes |
| `package_update_target` | Package index: update targets | A | A | GraphQL `UpdateTarget`, `UpdateState` | With the usage | Yes |
| `remediate_state` | Removed by migration 0003 (Section 3.2.15). No release wrote it. | — | — | None | Not applicable | Not applicable |
| `remediate_ecosystem` | Watermark of the OSV scan for each ecosystem (migration 0003) | A | A | None | Not time-limited | Yes |
| `remediate_advisory_seen` | Advisories that the OSV scan handled inside the lookback window (migration 0003) | A | A | None | Lookback plus 1 day | Yes |
| `api_key` | Plumbline API keys (hashes) | A | A | None | 90 days after the revoke or the expiry | Yes |
| `ui_session` | Web UI sessions | A | A | None | Until `expires_at` | Yes |
| `audit_log` | Admin actions | A, C | A | None | 365 days | Yes |
| `event_outbox` | Typed events for the sinks | A, C | A | None | 7 days | Yes |

```mermaid
erDiagram
    tenant ||--o{ org : "groups"
    org ||--o{ repo : "contains"
    repo ||--o{ job : "queue entries"
    repo ||--o{ job_history : "finished jobs"
    job_history ||--o{ job_attempt : "attempts"
    repo ||--o{ repo_cache : "cache generations"
    repo ||--o| repo_report : "last report"
    repo ||--o{ pull_request : "bot pull requests"
    repo ||--o{ package_usage : "index rows"
    package_usage ||--o{ package_update_target : "targets"
    worker_queue ||--o{ queue_assignment : "assigned to"
```

The diagram shows logical links. `job_attempt` has no foreign key, because its job moves from `job` to `job_history`.

### 3.2.4 DDL: inventory

The migration runner creates the schema and the version table before the first file (Section 3.7.2, step 3). This is its bootstrap DDL:

```sql
CREATE SCHEMA IF NOT EXISTS plumbline AUTHORIZATION plumbline_migrate;

CREATE TABLE IF NOT EXISTS plumbline.schema_migrations (
    version            integer     PRIMARY KEY,
    name               text        NOT NULL,
    checksum           bytea       NOT NULL,             -- SHA-256 of the file
    min_binary_schema  integer     NOT NULL,             -- oldest binary schema that works with this one
    applied_at         timestamptz NOT NULL DEFAULT now(),
    applied_by         text        NOT NULL              -- Plumbline version of the runner
);
```

The blocks of Section 3.2.4 to Section 3.2.12, after this one, are the migration file `0001_init.sql` in this order. Section 3.2.14 gives the migration file `0002_m3.sql` of M3, and Section 3.2.15 gives the migration file `0003_m5.sql` of M5.

```sql
SET search_path TO plumbline;

CREATE TABLE platform (
    id                    smallint    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    type                  text        NOT NULL CHECK (type IN ('github', 'gitlab', 'bitbucket-server')),
    endpoint              text        NOT NULL CHECK (endpoint ~ '^https?://\S+/$'),
    app_id                bigint,
    app_slug              text,
    bot_user_id           bigint,
    bot_login             text,
    last_valid_webhook_at timestamptz,
    redelivery_after      timestamptz,                    -- delivered_at of the last examined delivery
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenant (
    id               text        PRIMARY KEY CHECK (id ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    last_dispatch_at timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE org (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id            text        NOT NULL REFERENCES tenant (id),
    platform_key         text        NOT NULL UNIQUE,    -- account, namespace or project ID as text
    name                 text        NOT NULL CHECK (name ~ '^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$'),
    name_lower           text        GENERATED ALWAYS AS (lower(name)) STORED,
    installation_id      bigint      UNIQUE,
    repository_selection text        CHECK (repository_selection IN ('all', 'selected')),
    enabled              boolean     NOT NULL DEFAULT true,
    suspended            boolean     NOT NULL DEFAULT false,
    installed_at         timestamptz,
    repos_listed_at      timestamptz,                    -- end of the last complete repository list (Section 4.2.4)
    removed_at           timestamptz,
    rate_hold_until      timestamptz,
    last_dispatch_at     timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX org_name_lower ON org (name_lower);
CREATE INDEX org_tenant     ON org (tenant_id);

CREATE TABLE repo (
    id                      bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id                  bigint      NOT NULL REFERENCES org (id),
    platform_key            text        NOT NULL UNIQUE, -- GitHub repository ID as text
    full_name               text        NOT NULL
        CHECK (full_name ~ '^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$'
               AND full_name !~ '(^|/)\.{1,2}(/|$)'),
    full_name_lower         text        GENERATED ALWAYS AS (lower(full_name)) STORED,
    name                    text        NOT NULL,        -- last path segment
    state                   text        NOT NULL DEFAULT 'installed'
        CHECK (state IN ('installed', 'removed')),
    enabled                 boolean     NOT NULL DEFAULT true,
    disabled_reason         text        CHECK (disabled_reason IN ('filter', 'archived', 'platform-disabled', 'rule')),
    status                  text        NOT NULL DEFAULT 'new'
        CHECK (status IN ('new', 'activated', 'disabled', 'onboarded', 'onboarding', 'unknown',
                          'failed', 'resource-limit', 'timeout', 'kernel-out-of-memory')),
    is_fork                 boolean     NOT NULL DEFAULT false,
    archived                boolean     NOT NULL DEFAULT false,
    private                 boolean     NOT NULL DEFAULT true,
    default_branch          text,
    effective_base_branches text[]      NOT NULL DEFAULT '{}',
    effective_branch_prefix text,
    config_file_name        text,
    dashboard_issue         integer     CHECK (dashboard_issue > 0),
    package_files           text[]      NOT NULL DEFAULT '{}',
    vulnerable_at           timestamptz,
    last_job_id             uuid,
    last_completed_at       timestamptz,
    installed_at            timestamptz,
    removed_at              timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    CHECK (enabled OR disabled_reason IS NOT NULL),
    CHECK ((state = 'removed') = (removed_at IS NOT NULL))
);
CREATE INDEX repo_org             ON repo (org_id);
CREATE INDEX repo_full_name_lower ON repo (full_name_lower);
CREATE INDEX repo_status          ON repo (status) WHERE state = 'installed';
CREATE INDEX repo_removed         ON repo (removed_at) WHERE state = 'removed';
```

Column rules:

| Table and column | Rule |
| --- | --- |
| `repo.full_name` | The pattern makes each segment a safe path segment for the log key (Section 3.5.3). App Sync logs and skips a repository whose name does not match. The CHECK is the minimum rule. The event map applies the stricter rule of [Section 4.5.2](04-discovery-scheduling.md) before a name reaches the table. |
| `repo.state` | EE `RepositoryState` has also `org-suspended` (OA:L3152-L3157). The API derives it: `installed` and `org.suspended` give `org-suspended`. |
| `repo.status` | `new` means "no finished job" (U-07). `kernel-out-of-memory` is internal. The API shows `new` as `unknown` and `kernel-out-of-memory` as `resource-limit` ([Section 5.9](05-execution.md)). |
| `repo.enabled`, `disabled_reason` | App Sync sets them from the repository filter, the GitHub flags `archived` and `disabled`, and `repositoryRules` ([Section 4.3](04-discovery-scheduling.md)). App Sync does not filter forks. The CLI decides about a fork from the fixed key `forkProcessing` (Section 4.3.3). Thus, no fork value exists in `disabled_reason`. |
| `repo.is_fork`, `repo.archived` | App Sync copies the GitHub flags. `is_fork` is for information only: no queue or scheduler rule reads it. The EE OpenAPI file has no fork field. |
| `repo.private` | App Sync copies the GitHub field `private`. The RBAC rules of [Section 8.4](08-auth-rbac-ui.md) read it (ADR-034). The default `true` is the safe value for a row that App Sync did not fill yet. |
| `repo.effective_*`, `config_file_name`, `dashboard_issue`, `package_files` | `plumbline-api` writes them from the last report. The webhook rules use them ([Section 4.5](04-discovery-scheduling.md)). |
| `repo.vulnerable_at` | The `remediate-scan` task sets it. While the value is there, the scheduler adds the priority boost of ADR-021, and the scan enqueues the repository again until a `remediate` job covers the mark (step 8 of [Section 4.11](04-discovery-scheduling.md)). |
| `repo.last_job_id` | No foreign key, because history rows expire. |
| `org.platform_key` | The GitHub account ID, the GitLab namespace ID or the Bitbucket Data Center project ID, as text ([Section 4.2](04-discovery-scheduling.md), ADR-032). |
| `org.installation_id` | The GitHub App installation ID. `NULL` on GitLab and Bitbucket Data Center. |
| `org.rate_hold_until` | The controller sets it from the `GET /rate_limit` hold ([Section 6.7](06-depot.md)). |
| `org.last_dispatch_at`, `tenant.last_dispatch_at` | The round-robin keys of the claim order (U-23). |
| `platform.endpoint` | Must end with `/`. The start check of EE-002 and this constraint agree. |
| `platform.redelivery_after` | The `delivered_at` time of the last delivery GUID that the redelivery step of App Sync examined. The next sync lists only the deliveries newer than this time ([Section 4.2](04-discovery-scheduling.md), ADR-026). `NULL` before the first run of the step. |

### 3.2.5 DDL: worker queues and assignments

```sql
CREATE TABLE worker_queue (
    name        text        PRIMARY KEY
        CHECK (name ~ '^[a-z0-9_-]{1,64}$' AND name NOT IN ('all', 'null')),
    description text        NOT NULL DEFAULT '',
    locked      boolean     NOT NULL DEFAULT true,
    declared    boolean     NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO worker_queue (name, description, locked, declared)
VALUES ('main', 'Default queue', true, true);

CREATE TABLE queue_assignment (
    scope      text        NOT NULL CHECK (scope IN ('org', 'repo')),
    target     text        NOT NULL CHECK (target = lower(target)),  -- org name or full repository name
    queue_name text        NOT NULL REFERENCES worker_queue (name),
    declared   boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, target),
    CHECK (scope = 'repo' OR queue_name <> 'main')
);
CREATE INDEX queue_assignment_queue ON queue_assignment (queue_name);

CREATE VIEW repo_effective_queue WITH (security_invoker = true) AS
SELECT r.id                                         AS repo_id,
       coalesce(ra.queue_name, oa.queue_name, 'main') AS queue_name,
       ra.queue_name IS NOT NULL                    AS repo_assigned,
       oa.queue_name IS NOT NULL                    AS org_assigned
  FROM repo r
  JOIN org o ON o.id = r.org_id
  LEFT JOIN queue_assignment ra ON ra.scope = 'repo' AND ra.target = r.full_name_lower
  LEFT JOIN queue_assignment oa ON oa.scope = 'org'  AND oa.target = o.name_lower;
```

- The queue name pattern and the reserved names come from OA `QueueName` and `ManagedWorkerQueueName` (OA:L2344-L2363). The row `main` exists, so the queue list shows it (U-22). The API refuses a change of `main`.
- A new queue has `locked: true`, and `locked` only blocks a delete (P2 §4.7, U-22).
- A repository can have the explicit assignment `main` (OA `MainQueueLiteral`, OA:L2382-L2390). An organization cannot (OA `AssignableQueueName`, OA:L2372-L2381). The last `CHECK` gives this rule.
- Assignments use names, not IDs, because the EE API addresses them by name and a declared assignment can exist before App Sync finds the organization.
- `declared` marks rows from the YAML file. The API refuses a change of them with `409` and `reason: declared-in-config` (ADR-016).
- The foreign key blocks the delete of a queue with assignments. [Section 4.8](04-discovery-scheduling.md) gives the other `409` cases (U-21).
- The effective queue is "repository assignment, then organization assignment, then `main`" (EE-051). The claim and the API resolve it at read time (U-24).

### 3.2.6 DDL: jobs

```sql
CREATE TABLE job (
    id               uuid        PRIMARY KEY,
    repo_id          bigint      NOT NULL REFERENCES repo (id),
    reason           text        NOT NULL CHECK (reason IN (
        'automerge', 'manual-pr-merge', 'rebase-request', 'dependency-dashboard',
        'onboarding-update', 'main-commit', 'renovate-config-commit', 'pr-update',
        'manual-pr-close', 'closed-pr-rename', 'hourly', 'schedule-all', 'schedule-capped',
        'schedule-cold', 'schedule-hot', 'installed', 'unsuspend', 'repositories-added',
        'repositories-added-sync', 'remediate', 'api-request', 'web-ui', 'package-api-request')),
    priority         integer     NOT NULL CHECK (priority >= 0),
    state            text        NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'claimed', 'starting', 'running', 'finishing')),
    added_at         timestamptz NOT NULL DEFAULT now(),
    order_at         timestamptz NOT NULL DEFAULT now(),   -- claim order key; addedAt stays true
    not_before       timestamptz NOT NULL DEFAULT now(),
    checked_branches text[]      NOT NULL DEFAULT '{}',
    requested_by     text,                                 -- actor of api-request and web-ui
    trigger_ref      text,                                 -- webhook delivery ID or scheduler fire
    attempts         integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    claimed_at       timestamptz,
    claimed_epoch    bigint,
    pool             text,
    queue_at_dequeue text,
    size_class       text        CHECK (size_class IN ('s', 'm', 'l')),
    log_key          text,
    pod_name         text,
    node_name        text,
    image_digest     text,
    renovate_version text,
    valkey_user      text,
    token_expires_at timestamptz,
    started_at       timestamptz,
    last_alive       timestamptz,
    finishing_at     timestamptz,
    pod_exit_code    integer,
    pod_reason       text,
    CHECK ((state = 'pending') = (claimed_at IS NULL)),
    CHECK (state = 'pending'
           OR (claimed_epoch IS NOT NULL AND pool IS NOT NULL AND queue_at_dequeue IS NOT NULL))
);
CREATE UNIQUE INDEX job_one_pending ON job (repo_id) WHERE state = 'pending';
CREATE UNIQUE INDEX job_one_active  ON job (repo_id) WHERE state <> 'pending';
CREATE INDEX job_dispatch ON job (priority DESC, order_at, id) WHERE state = 'pending';
CREATE INDEX job_added    ON job (added_at);
CREATE INDEX job_claimed  ON job (claimed_at) WHERE claimed_at IS NOT NULL;

CREATE TABLE job_attempt (
    job_id        uuid        NOT NULL,
    attempt       integer     NOT NULL CHECK (attempt >= 1),
    repo_id       bigint      NOT NULL,
    claimed_at    timestamptz NOT NULL,
    claimed_epoch bigint      NOT NULL,
    pool          text        NOT NULL,
    queue_name    text        NOT NULL,
    log_key       text        NOT NULL,
    pod_name      text,
    node_name     text,
    started_at    timestamptz,
    ended_at      timestamptz,
    outcome       text        CHECK (outcome IN (
        'success', 'cli-error', 'unknown-error', 'timeout', 'kernel-out-of-memory', 'resource-limit',
        'infra-failure', 'access-token-error', 'cancelled', 'purged')),
    flags         text[]      NOT NULL DEFAULT '{}'
        CHECK (flags <@ ARRAY['child-oom', 'logged-errors', 'ingest-timeout', 'no-report']),
    exit_code     integer,
    k8s_reason    text,
    PRIMARY KEY (job_id, attempt)
);
CREATE INDEX job_attempt_ended ON job_attempt (ended_at);

CREATE TABLE job_history (
    id                uuid        PRIMARY KEY,
    repo_id           bigint      NOT NULL REFERENCES repo (id),
    reason            text        NOT NULL,
    priority          integer     NOT NULL,
    added_at          timestamptz NOT NULL,
    claimed_at        timestamptz,
    started_at        timestamptz,
    last_alive        timestamptz,
    completed_at      timestamptz NOT NULL DEFAULT now(),
    attempts          integer     NOT NULL,
    checked_branches  text[]      NOT NULL DEFAULT '{}',
    queue_at_dequeue  text,
    pool              text,
    size_class        text,
    requested_by      text,
    trigger_ref       text,
    log_key           text,
    image_digest      text,
    renovate_version  text,
    outcome           text        NOT NULL CHECK (outcome IN (
        'success', 'cli-error', 'unknown-error', 'timeout', 'kernel-out-of-memory', 'resource-limit',
        'infra-failure', 'access-token-error', 'cancelled', 'purged')),
    termination       text        NOT NULL CHECK (termination IN (
        'success', 'cli-error', 'unknown-error', 'timeout', 'worker-failure',
        'access-token-error', 'purged')),
    flags             text[]      NOT NULL DEFAULT '{}'
        CHECK (flags <@ ARRAY['child-oom', 'logged-errors', 'ingest-timeout', 'no-report']),
    error_name        text,
    error_message     text,
    repo_status_after text,
    exit_code         integer,
    k8s_reason        text,
    duration_ms       bigint      CHECK (duration_ms >= 0),
    peak_memory_bytes bigint,
    peak_disk_bytes   bigint,
    retried_into      uuid
);
CREATE INDEX job_history_repo      ON job_history (repo_id, completed_at DESC);
CREATE INDEX job_history_completed ON job_history (completed_at);
CREATE INDEX job_history_added     ON job_history (added_at);
CREATE INDEX job_history_claimed   ON job_history (claimed_at);

CREATE TABLE job_cancel (
    job_id       uuid        PRIMARY KEY,
    requested_at timestamptz NOT NULL DEFAULT now(),
    requested_by text        NOT NULL,
    reason       text        NOT NULL DEFAULT 'user' CHECK (reason IN ('user', 'suspend', 'removed'))
);

CREATE TABLE job_token (
    token_hash bytea       PRIMARY KEY CHECK (length(token_hash) = 32),  -- SHA-256 of 256 random bits
    job_id     uuid        NOT NULL,
    attempt    integer     NOT NULL,
    repo_id    bigint      NOT NULL,
    tenant_id  text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX job_token_job     ON job_token (job_id, attempt);
CREATE INDEX job_token_expires ON job_token (expires_at);

CREATE TABLE job_result (
    job_id             uuid        NOT NULL,
    attempt            integer     NOT NULL,
    repo_id            bigint      NOT NULL,
    exit_code_reported integer,
    cli_status         text        CHECK (cli_status ~ '^[a-z][a-z-]{0,39}$'),
    cli_result         text        CHECK (cli_result ~ '^[a-z][a-z-]{0,39}$'),
    duration_ms        bigint      CHECK (duration_ms >= 0),
    report_present     boolean     NOT NULL DEFAULT false,
    debug_log_present  boolean     NOT NULL DEFAULT false,
    repo_cache_stored  boolean     NOT NULL DEFAULT false,
    disk_use           jsonb,                    -- df lines of the wrapper (EE-068)
    disk_used_bytes    bigint      CHECK (disk_used_bytes >= 0),   -- largest usedBytes of disk_use
    http_requests      jsonb       NOT NULL DEFAULT '{}',  -- {"<host>": <count>}
    content_created    integer     CHECK (content_created >= 0),   -- PR, comment and issue lines
    artifact_errors    jsonb,                    -- EE ArtifactErrors, redacted
    received_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (job_id, attempt)
);
CREATE INDEX job_result_received ON job_result (received_at);
```

Column rules:

| Table and column | Rule |
| --- | --- |
| `job.state` | `pending` waits for a claim. `claimed`, `starting`, `running` and `finishing` are the active states (ADR-004). Section 3.3.1 gives the transitions. |
| `job.priority` | ADR-021 gives the numbers. A higher number runs first. |
| `job.order_at` | The claim order key. It starts equal to `added_at`. Finalize sets it to `now()` for the follow-up entry of the same repository (Section 3.3.7). |
| `job.not_before` | The earliest claim time: debounce, start spread, retry delay or the delay after a release for the quota (Section 3.3.3). |
| `job.attempts` | Counts claims (U-14). The claim adds 1. A release of the claim takes 1 off again (Section 3.3.14). |
| `job.queue_at_dequeue` | The effective queue at the claim. EE `JobInfo.queueName` of an active or finished job (OA:L2554-L2573). |
| `job.log_key` | The store-independent part of the log key of the current attempt (Section 3.5.3). |
| `job.last_alive` | The time of the newest stdout chunk (U-14). |
| `job.token_expires_at` | Expiry of the GitHub installation token. Plumbline never stores the token itself (ADR-008). |
| `job_history.outcome` | The closed Plumbline outcome. [Section 5.9](05-execution.md) defines each value and its map. The `CHECK` lists of `job_attempt` and `job_history` must have the values of Section 5.9.2. |
| `job_attempt.flags`, `job_history.flags` | The outcome flags of [Section 5.9](05-execution.md): `child-oom`, `logged-errors`, `ingest-timeout` and `no-report` (ADR-026). The finalize writes them from the classifier result (Section 3.3.7). The history row has the flags of the last attempt. |
| `job_history.termination` | EE `TerminationSummary` (OA:L2652-L2662). Plumbline never sets `error-fetching-new-job` (U-09). |
| `job_history.error_name`, `error_message` | EE `ErrorObject` (OA:L2627-L2636). The controller sets them from its status map, not from job data. |
| `job_history.retried_into` | The follow-up entry that took over a retry (Section 3.3.8). |
| `job_history.peak_disk_bytes` | The finalize copies `job_result.disk_used_bytes`. The wrapper measures the disks after the CLI ends, and the CLI deletes its clone at the end (`persistRepoData` default `false`, renovate/lib/workers/repository/index.ts:L204-L210). Thus, the value is a lower bound of the peak. |
| `job_history.peak_memory_bytes` | `NULL` in version 1. No trusted input gives the guest peak. The recording rules of [Section 10.4](10-operations.md) give the memory of each job from the kubelet series (ADR-031). Test T8 confirms these series for Kata Pods ([Section 5.6](05-execution.md)). |
| `job_cancel` | `plumbline-api` cannot change an active row (Section 3.2.12). It inserts a cancel request, and the controller acts on it. |
| `job_cancel.reason` | `user` for a request of a user. App Sync of the controller inserts rows with `suspend` or `removed` for the active jobs of a suspended or removed organization or repository. Their `requested_by` is `system:app-sync` (ADR-026, [Section 5.10](05-execution.md)). |
| `job_token` | The controller inserts the row before it creates the job Secret (Section 3.3.6). Thus, the row exists before the wrapper sends its first request. |
| `job_token.expires_at` | Set at dispatch to the deadline plus the grace. Set at the Pod end to `now()` plus `limits.jobTokenGrace` (initial 60 s, the ingest wait of ADR-013, [Section 9.2](09-configuration.md)). |
| `job_result` | `plumbline-api` writes the checked results of the job API uploads (I-08). The controller can read only the scalar columns (Section 3.2.12). |
| `job_result.http_requests` | The request count of each host from the `HTTP statistics` debug line ([Section 6.10](06-depot.md)). Only the depot measurement reads it. |
| `job_result.content_created` | The number of `PR created`, `Comment added` and `Issue created` lines in the debug log. The content-creation gate of the controller adds these numbers for each installation ([Section 6.7](06-depot.md)). |
| `job_result.disk_used_bytes` | The largest `usedBytes` of `disk_use`. `plumbline-api` writes it with the stats upload ([Section 7.5](07-api-reporting-events.md)), so the controller can read the value without the JSON. |

### 3.2.7 DDL: tasks

```sql
CREATE TABLE task (
    id           text        PRIMARY KEY DEFAULT gen_random_uuid()::text,
    executor     text        NOT NULL CHECK (executor IN ('api', 'controller')),
    type         text        NOT NULL CHECK (type IN ('internal', 'external')),
    action       text        NOT NULL CHECK (action ~ '^[a-z][a-z-]{1,39}$'),
    reason       text        NOT NULL,
    priority     integer     NOT NULL DEFAULT 0,
    org_id       bigint      REFERENCES org (id),
    repositories text[]      NOT NULL DEFAULT '{}',
    payload      jsonb       NOT NULL DEFAULT '{}',
    dedup_key    text,
    state        text        NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running')),
    added_at     timestamptz NOT NULL DEFAULT now(),
    not_before   timestamptz NOT NULL DEFAULT now(),
    attempts     integer     NOT NULL DEFAULT 0,
    claimed_by   text,
    lease_until  timestamptz,
    last_error   text,
    CHECK (state = 'pending' OR (claimed_by IS NOT NULL AND lease_until IS NOT NULL))
);
CREATE UNIQUE INDEX task_dedup ON task (dedup_key) WHERE state = 'pending' AND dedup_key IS NOT NULL;
CREATE INDEX task_claim ON task (executor, priority DESC, added_at, id) WHERE state = 'pending';
CREATE INDEX task_lease ON task (executor, lease_until) WHERE state = 'running';

CREATE TABLE task_history (
    id           text        PRIMARY KEY,
    executor     text        NOT NULL,
    type         text        NOT NULL,
    action       text        NOT NULL,
    reason       text        NOT NULL,
    priority     integer     NOT NULL,
    org_id       bigint,
    repositories text[]      NOT NULL DEFAULT '{}',
    payload      jsonb       NOT NULL DEFAULT '{}',
    added_at     timestamptz NOT NULL,
    attempts     integer     NOT NULL,
    completed_at timestamptz NOT NULL DEFAULT now(),
    result       text        NOT NULL CHECK (result IN ('success', 'failed', 'cancelled')),
    error        text
);
CREATE INDEX task_history_completed ON task_history (completed_at);
```

- `id`, `action`, `priority`, `reason`, `type`, `repositories`, `added_at` and `attempts` give the EE `Task` objects (OA:L2770-L2831). `org_id` gives the `Organization` part.
- `executor` names the role that runs the task (ADR-004). [Section 4.10](04-discovery-scheduling.md) gives the actions, their executor and their `type`.
- `dedup_key` folds equal requests, for example two App Sync requests, into one open task.

### 3.2.8 DDL: intake, leases and schedulers

```sql
CREATE TABLE webhook_inbox (
    delivery_id   text        PRIMARY KEY CHECK (length(delivery_id) BETWEEN 1 AND 128),
    platform      text        NOT NULL DEFAULT 'github',
    event         text        NOT NULL,
    action        text,                                 -- set by the inbox worker, not at the insert
    body          bytea       NOT NULL,                 -- raw request body, not parsed at the insert
    received_at   timestamptz NOT NULL DEFAULT now(),
    attempts      integer     NOT NULL DEFAULT 0,
    processed_at  timestamptz,
    result        text        CHECK (result IN ('mapped', 'ignored', 'failed')),
    jobs_enqueued integer,
    error         text,
    CHECK ((processed_at IS NULL) = (result IS NULL))
);
CREATE INDEX webhook_inbox_open     ON webhook_inbox (received_at) WHERE processed_at IS NULL;
CREATE INDEX webhook_inbox_received ON webhook_inbox (received_at);

CREATE TABLE leader_lease (
    name        text        PRIMARY KEY CHECK (name IN ('controller', 'events')),
    holder      text,
    epoch       bigint      NOT NULL DEFAULT 0,
    acquired_at timestamptz,
    renewed_at  timestamptz,
    expires_at  timestamptz NOT NULL DEFAULT '-infinity'
);
INSERT INTO leader_lease (name) VALUES ('controller'), ('events');

CREATE TABLE scheduler_state (
    name            text        PRIMARY KEY CHECK (name ~ '^[a-z][a-z-]{1,39}$'),
    cron            text        NOT NULL,                 -- 'off', 'always' or a cron expression
    time_zone       text        NOT NULL DEFAULT 'UTC',
    configured_at   timestamptz NOT NULL DEFAULT now(),   -- time of the last change of cron or time_zone
    last_scheduling timestamptz,
    next_fire_at    timestamptz,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE scheduler_fire (
    name        text        NOT NULL,
    fire_at     timestamptz NOT NULL,
    epoch       bigint      NOT NULL,
    replay      boolean     NOT NULL DEFAULT false,
    task_id     text,
    inserted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (name, fire_at)
);
CREATE INDEX scheduler_fire_inserted ON scheduler_fire (inserted_at);

CREATE TABLE rate_limit_snapshot (
    org_id          bigint      PRIMARY KEY REFERENCES org (id) ON DELETE CASCADE,
    installation_id bigint,
    snapshot        jsonb       NOT NULL,                 -- body of GET /rate_limit
    updated_at      timestamptz NOT NULL
);

CREATE TABLE pool_check (
    pool            text        NOT NULL,
    config_checksum text        NOT NULL,                 -- SHA-256, hex (Section 5.16)
    state           text        NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'running', 'passed', 'failed', 'error')),
    attempts        integer     NOT NULL DEFAULT 0,
    exit_code       integer,
    message         text        CHECK (octet_length(message) <= 4096),
    started_at      timestamptz,
    finished_at     timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (pool, config_checksum)
);
```

- `webhook_inbox.delivery_id` is the `X-GitHub-Delivery` value. A redelivery has the same ID, so the primary key removes duplicates (P1 §4.3).
- `webhook_inbox.body` is the raw request body as bytes (ADR-029). `plumbline-webhook` checks its size and its signature and does not parse it. `event` is the value of the header `X-GitHub-Event`.
- `webhook_inbox.action` is `NULL` at the insert. The inbox worker of `plumbline-api` parses the body and sets `action` from the top-level field `action` (Section 3.3.11). A body that is not a JSON object gets `result = 'ignored'` and `error = 'invalid-json'`.
- `webhook_inbox.error` also holds the rule of an ignored delivery. For an installation without a tenant, the row gets `result = 'ignored'` and `error = 'no-tenant'` ([Section 4.5](04-discovery-scheduling.md), ADR-026).
- `pool_check` has one row for each pool and each pool checksum (ADR-025). [Section 5.16](05-execution.md) defines the checksum, the states and the retries. The checksum is over the canonical JSON of RFC 8785. The dispatch gate `config-check` of a pool is open only while the row of its current checksum has the state `passed`. `message` holds the last 4096 bytes of the validator output as opaque text. The check is not a row of the table `job`.
- `pool_check.attempts` counts the check Pods that the Kubernetes API accepted for the row. A create that the quota, the API server or the admission policy refuses is not an `error`. The row stays `pending`, the controller tries again each 30 s (initial), and `attempts` does not change. Only an accepted Pod gives `error`: it ended without the exit code 0 or 1, or it was not `Running` within `maxPending` (ADR-025).
- A `failed` row stays until the checksum of the pool changes. At each controller start, an `error` row of the current checksum goes back to `pending` with `attempts = 0`. A `passed` row starts no new check.
- `platform.last_valid_webhook_at` gives `Status.webhooks.lastValidWebhookReceived` (OA:L2730-L2769). The inbox worker of `plumbline-api` updates it. Thus, the value stays after the inbox rows expire.
- `scheduler_state.name` values: `app-sync`, `schedule-hot`, `schedule-cold`, `schedule-capped`, `schedule-all`, `log-cleanup`, `history-cleanup`, `rollup-repair` and `remediate-scan`. The first five give the EE `Scheduler` object (OA:L2512-L2527). Each scheduler value of a repository rule adds one row `<scheduler>-<rule name>`, for example `cold-apps-hourly` ([Section 4.4](04-discovery-scheduling.md)).
- The `isStale` flag of a rate-limit snapshot comes from `updated_at` at read time (U-51, [Section 7.6](07-api-reporting-events.md)).

### 3.2.9 DDL: logs and artifacts

```sql
CREATE TABLE job_log_chunk (
    chunk_id    bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id      uuid        NOT NULL,
    attempt     integer     NOT NULL,
    seq         integer     NOT NULL CHECK (seq >= 0),
    data        bytea       NOT NULL,                     -- one zstd frame of whole lines
    raw_bytes   integer     NOT NULL,
    line_count  integer     NOT NULL,
    first_time  timestamptz NOT NULL,
    last_time   timestamptz NOT NULL,
    raw_pending boolean     NOT NULL DEFAULT false,       -- not yet sent to the EE raw stream
    UNIQUE (job_id, attempt, seq)
);
CREATE INDEX job_log_chunk_raw  ON job_log_chunk (chunk_id) WHERE raw_pending;
CREATE INDEX job_log_chunk_time ON job_log_chunk (last_time);

CREATE TABLE job_artifact (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id         uuid        NOT NULL,
    attempt        integer     NOT NULL,
    repo_id        bigint      NOT NULL,
    kind           text        NOT NULL CHECK (kind IN ('debug-log', 'report')),
    store          text        NOT NULL CHECK (store IN ('postgres', 's3', 'filesystem')),
    location       text        NOT NULL,                  -- key of Section 3.5.3
    encoding       text        NOT NULL CHECK (encoding IN ('identity', 'zstd')),
    size_bytes     bigint      NOT NULL DEFAULT 0,        -- stored bytes
    raw_size_bytes bigint      NOT NULL DEFAULT 0,
    sha256         bytea,                                 -- of the raw content
    truncated      boolean     NOT NULL DEFAULT false,
    state          text        NOT NULL DEFAULT 'writing' CHECK (state IN ('writing', 'stored', 'deleted')),
    created_at     timestamptz NOT NULL DEFAULT now(),
    stored_at      timestamptz,
    expires_at     timestamptz NOT NULL,
    deleted_at     timestamptz,
    UNIQUE (job_id, attempt, kind),
    CHECK (kind = 'debug-log' OR store = 'postgres'),
    CHECK (state <> 'stored' OR (stored_at IS NOT NULL AND sha256 IS NOT NULL))
);
CREATE INDEX job_artifact_expires ON job_artifact (expires_at) WHERE state <> 'deleted';
CREATE INDEX job_artifact_job     ON job_artifact (job_id);

CREATE TABLE job_artifact_part (
    artifact_id bigint  NOT NULL REFERENCES job_artifact (id) ON DELETE CASCADE,
    part_no     integer NOT NULL CHECK (part_no >= 0),
    data        bytea   NOT NULL CHECK (length(data) <= 1048576),
    PRIMARY KEY (artifact_id, part_no)
);
```

- `job_log_chunk.seq` counts across the attempts of a job: the first chunk of a retry has the next value after the last chunk of the job ([Section 5.11](05-execution.md)). The `UNIQUE` constraint stays true, and the live log `id` names one line of the job ([Section 7.4](07-api-reporting-events.md)). (Design decision, ADR-038.)
- A report always goes to the `postgres` store. Only the debug log follows the log store setting (Section 3.5.2).
- A part has 256 KiB (initial); the last part of an artifact can be smaller. The parts let `plumbline-api` stream an upload into the database, and a log out of it, without a full copy in memory. The limit of 1 MiB in the `CHECK` comes from P2 §3.2. The database client reads a row into a buffer of up to two times the size of the row, and the connection keeps this buffer. Thus with parts of 1 MiB a log download holds up to 7 MiB, and with 256 KiB at most 4 MiB (Section 3.5.5). (Design decision, ADR-040.)

### 3.2.10 DDL: depot-state

```sql
CREATE TABLE repo_cache (
    repo_id        bigint      NOT NULL REFERENCES repo (id) ON DELETE CASCADE,
    generation     bigint      NOT NULL CHECK (generation >= 1),
    data           bytea       NOT NULL,                  -- zstd of the cache JSON file
    raw_size_bytes bigint      NOT NULL CHECK (raw_size_bytes > 0),
    size_bytes     bigint      NOT NULL CHECK (size_bytes > 0),
    sha256         bytea       NOT NULL CHECK (length(sha256) = 32),
    job_id         uuid        NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, generation)
);
```

- The key is the repository. The repository belongs to one organization and one tenant, so the row gives the L3 key `<tenantId>/<platform>/<owner>/<repo>` of r2 §8.3.
- Plumbline keeps the newest two generations (r2 §8.3). The `CHECK` on the sizes blocks an empty file. Section 3.8.4 gives the write rule.
- The value `data` is zstd data already, so PostgreSQL does not compress it again: migration 0003 gives the column the storage `EXTERNAL` (Section 3.2.15). The restore ([Section 7.5](07-api-reporting-events.md)) and the ingest ([Section 7.6](07-api-reporting-events.md)) read the value in parts with `substring()`. For a value that PostgreSQL compressed itself, each `substring()` starts at the first byte again. The time of the read then grows with the square of the size, and the read holds a connection of the pool for this time. A job can choose such a value, because it writes the file. (Design decision, ADR-040.)

### 3.2.11 DDL: reporting, package index, security and events

```sql
CREATE TABLE repo_report (
    repo_id            bigint      PRIMARY KEY REFERENCES repo (id) ON DELETE CASCADE,
    job_id             uuid        NOT NULL,
    status             text,                              -- PostRunRepositoryInfo.status
    result             text,                              -- PostRunRepositoryInfo.result
    problems           jsonb       NOT NULL DEFAULT '[]',
    dashboard          jsonb,                             -- RenovateDashboard
    libyears           jsonb,                             -- LibYearsWithStatus
    pr_summary         jsonb,                             -- PostRunPullRequestSummary
    automerge_branches text[]      NOT NULL DEFAULT '{}',
    updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE org_aggregate (
    org_id        bigint      PRIMARY KEY REFERENCES org (id) ON DELETE CASCADE,
    repo_counts   jsonb       NOT NULL,                   -- OrgInstallationStatusCounts
    status_counts jsonb       NOT NULL,                   -- RenovateRepositoryStatuses
    pr_counts     jsonb       NOT NULL,                   -- PullRequestSummary
    libyears      jsonb       NOT NULL,                   -- LibYearsWithStatus (sums, U-28)
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE pull_request (
    repo_id               bigint      NOT NULL REFERENCES repo (id) ON DELETE CASCADE,
    number                integer     NOT NULL CHECK (number > 0),
    title                 text        NOT NULL,
    branch                text        NOT NULL,
    state                 text        NOT NULL CHECK (state IN ('open', 'merged', 'closed')),
    ignored               boolean     NOT NULL DEFAULT false,
    pr_created_at         timestamptz,
    created_in_db         timestamptz NOT NULL DEFAULT now(),
    updated_in_db         timestamptz NOT NULL DEFAULT now(),
    link                  text        NOT NULL,
    last_check_conclusion text,
    PRIMARY KEY (repo_id, number)
);
CREATE INDEX pull_request_state ON pull_request (repo_id, state);

CREATE TABLE package_usage (
    id                  bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id             bigint      NOT NULL REFERENCES repo (id) ON DELETE CASCADE,
    job_id              uuid        NOT NULL,
    base_branch         text        NOT NULL,
    package_file        text        NOT NULL,
    manager             text        NOT NULL,
    dep_type            text        NOT NULL DEFAULT '',
    dep_name            text,
    package_name        text        NOT NULL,             -- packageName, else depName
    package_name_lower  text        GENERATED ALWAYS AS (lower(package_name)) STORED,
    datasource          text        NOT NULL,
    registry_url        text        NOT NULL DEFAULT '__unknown__',
    current_value       text,
    current_digest      text,
    locked_version      text,
    source_url          text,
    abandoned           boolean,
    deprecated          boolean,
    deprecation_message text,
    skip_reason         text,
    replacement_name    text,
    indexed_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX package_usage_repo ON package_usage (repo_id);
CREATE INDEX package_usage_pkg  ON package_usage (datasource, package_name, registry_url, id);
CREATE INDEX package_usage_name ON package_usage (package_name_lower, id);

CREATE TABLE package_update_target (
    usage_id     bigint      NOT NULL REFERENCES package_usage (id) ON DELETE CASCADE,
    ordinal      smallint    NOT NULL CHECK (ordinal >= 0),
    update_type  text,
    to_version   text,
    to_digest    text,
    to_value     text,
    branch_name  text        NOT NULL,
    pr_number    integer,
    branch_state text        NOT NULL,                    -- UpdateState.state
    indexed_at   timestamptz NOT NULL,
    PRIMARY KEY (usage_id, ordinal)
);

CREATE TABLE remediate_state (
    id                 smallint    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    last_modified_seen timestamptz,                       -- newest OSV "modified" time read
    last_scan_at       timestamptz
);

CREATE TABLE api_key (
    id           text        PRIMARY KEY CHECK (id ~ '^[a-z0-9]{8,32}$'),
    name         text        NOT NULL,
    secret_hash  bytea       NOT NULL,
    scopes       text[]      NOT NULL CHECK (cardinality(scopes) > 0),
    created_by   text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,                -- a key without an expiry is not possible (Section 8.3)
    last_used_at timestamptz,
    revoked_at   timestamptz
);

CREATE TABLE ui_session (
    id_hash            bytea       PRIMARY KEY,
    subject            text        NOT NULL,
    display_name       text,
    groups             text[]      NOT NULL DEFAULT '{}',
    roles              text[]      NOT NULL DEFAULT '{}',
    platform_login     text,
    platform_token_enc bytea,                             -- AES-GCM; key only in plumbline-api
    mode               text        NOT NULL CHECK (mode IN ('oidc', 'github', 'gateway')),
    csrf_hash          bytea       NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    last_seen_at       timestamptz NOT NULL DEFAULT now(),
    expires_at         timestamptz NOT NULL
);
CREATE INDEX ui_session_expires ON ui_session (expires_at);

CREATE TABLE audit_log (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at         timestamptz NOT NULL DEFAULT now(),
    actor      text        NOT NULL,
    actor_kind text        NOT NULL CHECK (actor_kind IN ('server-secret', 'api-key', 'oidc', 'gateway', 'github', 'system')),
    action     text        NOT NULL,
    target     text,
    result     text        NOT NULL CHECK (result IN ('ok', 'denied', 'failed')),
    details    jsonb       NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_log_at ON audit_log (at);

CREATE TABLE event_outbox (
    id              bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    type            text        NOT NULL,
    schema_version  integer     NOT NULL CHECK (schema_version >= 1),
    event_key       text        NOT NULL,
    payload         jsonb       NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    pending_sinks   text[]      NOT NULL CHECK (pending_sinks <@ ARRAY['log', 'http', 'kafka']),
    attempts        integer     NOT NULL DEFAULT 0,
    last_attempt_at timestamptz,
    last_error      text
);
CREATE INDEX event_outbox_open    ON event_outbox (id) WHERE pending_sinks <> '{}';
CREATE INDEX event_outbox_created ON event_outbox (created_at);
```

- The package index columns follow the GraphQL types `Usage`, `UpdateTarget` and `UpdateState` (`renovate-ce-ee/docs/graphql/packages.graphql:L128-L232`). `registryUrl` is not null and uses the sentinel `__unknown__`. The ingest writes `depName` into `package_name` if Renovate gives no `packageName`. Thus, the `packageNameContains` filter, "packageName, falling back to depName", reads one column.
- `package_usage.replacement_name` `''` (an empty text) means: the dependency has an update with `updateType` `replacement`, but no valid `newName`. Renovate never reports an empty `newName`, so `''` is no real value. The filter `replacement_name IS NOT NULL` of [Section 7.7](07-api-reporting-events.md) then still matches the dependency, and the read gives `{"newName": null}`. (Design decision, ADR-039.)
- `remediate_state` stays in this DDL as history: the file `0001_init.sql` never changes. Migration 0003 replaces it (Section 3.2.15).
- `package_usage_name` serves equal and prefix searches. A substring search over `package_name_lower` scans the rows of the scope. The P2 §8.2 target is 1 million usage rows. If the M5 measurement shows a slow search, a later migration can add a trigram index. (Design decision; not measured.)
- [Section 8.3](08-auth-rbac-ui.md) defines the hash of `api_key.secret_hash` and of `ui_session.id_hash`. [Section 8.5](08-auth-rbac-ui.md) defines the session lifetime and the role names.
- `ui_session.mode` is the sign-in mode that made the session: `oidc`, `github` or `gateway` (`ui.signInModes`, [Section 8.5](08-auth-rbac-ui.md)). An API key never makes a session. Thus, the list has no API key value.
- `audit_log.actor_kind` uses the three session modes for UI users and `system` for the roles. REST callers get `server-secret` or `api-key`, the `Principal.Kind` names of [Section 8.1](08-auth-rbac-ui.md). A REST caller with a GitHub token gets `github`. The audit log thus tells the `gateway` mode from the `oidc` mode.
- The writer of a state change inserts the `event_outbox` row in the same transaction (ADR-015). If the event sink is `none`, the writers insert no rows. `pending_sinks` starts with the configured sinks. The publisher removes a sink from the list after the delivery to that sink.

### 3.2.12 Row-level security and grants

Row-level security puts two rules of ADR-013 into the database:

- `plumbline-api` can insert, change and delete only `pending` job rows. Only the controller makes or changes active rows.
- Each role can update only its own lease row.

```sql
ALTER TABLE job ENABLE ROW LEVEL SECURITY;
CREATE POLICY job_controller_all ON job TO plumbline_controller USING (true) WITH CHECK (true);
CREATE POLICY job_api_select     ON job FOR SELECT TO plumbline_api USING (true);
CREATE POLICY job_api_insert     ON job FOR INSERT TO plumbline_api WITH CHECK (state = 'pending');
CREATE POLICY job_api_update     ON job FOR UPDATE TO plumbline_api
    USING (state = 'pending') WITH CHECK (state = 'pending');
CREATE POLICY job_api_delete     ON job FOR DELETE TO plumbline_api USING (state = 'pending');

ALTER TABLE leader_lease ENABLE ROW LEVEL SECURITY;
CREATE POLICY lease_select     ON leader_lease FOR SELECT TO plumbline_controller, plumbline_api USING (true);
CREATE POLICY lease_controller ON leader_lease FOR UPDATE TO plumbline_controller
    USING (name = 'controller') WITH CHECK (name = 'controller');
CREATE POLICY lease_api        ON leader_lease FOR UPDATE TO plumbline_api
    USING (name = 'events') WITH CHECK (name = 'events');
```

The grants follow the writer and reader columns of Section 3.2.3. A column list in a grant limits the right to these columns.

```sql
GRANT USAGE ON SCHEMA plumbline TO plumbline_controller, plumbline_api, plumbline_webhook;
ALTER DEFAULT PRIVILEGES FOR ROLE plumbline_migrate IN SCHEMA plumbline
    GRANT USAGE ON SEQUENCES TO plumbline_controller, plumbline_api;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA plumbline TO plumbline_controller, plumbline_api;

GRANT SELECT ON schema_migrations TO plumbline_controller, plumbline_api, plumbline_webhook;

-- plumbline_webhook
GRANT INSERT (delivery_id, platform, event, body) ON webhook_inbox TO plumbline_webhook;
GRANT SELECT (delivery_id) ON webhook_inbox TO plumbline_webhook;

-- plumbline_controller
GRANT SELECT, INSERT, UPDATE ON platform, tenant, scheduler_state TO plumbline_controller;
GRANT SELECT, INSERT, UPDATE, DELETE ON org, repo, job, job_attempt, job_token,
      rate_limit_snapshot, worker_queue, queue_assignment TO plumbline_controller;
GRANT SELECT, INSERT, DELETE ON job_history, scheduler_fire, job_log_chunk,
      task_history TO plumbline_controller;
GRANT UPDATE (task_id) ON scheduler_fire TO plumbline_controller;
GRANT SELECT, INSERT, UPDATE, DELETE ON task, pool_check TO plumbline_controller;
GRANT SELECT, INSERT, DELETE ON job_cancel TO plumbline_controller;
GRANT SELECT, UPDATE ON leader_lease TO plumbline_controller;
GRANT SELECT (job_id, attempt, repo_id, exit_code_reported, cli_status, cli_result, duration_ms,
              report_present, debug_log_present, repo_cache_stored, disk_used_bytes,
              content_created, received_at)
      ON job_result TO plumbline_controller;
GRANT DELETE ON job_result TO plumbline_controller;
GRANT SELECT (delivery_id) ON webhook_inbox TO plumbline_controller;
GRANT SELECT (id, job_id, state, created_at), DELETE ON job_artifact TO plumbline_controller;
GRANT SELECT (repo_id, generation, created_at), DELETE ON repo_cache TO plumbline_controller;
GRANT SELECT (id, repo_id), DELETE ON package_usage TO plumbline_controller;
GRANT SELECT (id, created_at, pending_sinks), INSERT, DELETE ON event_outbox TO plumbline_controller;
GRANT SELECT (id, at), INSERT, DELETE ON audit_log TO plumbline_controller;
GRANT SELECT ON repo_effective_queue TO plumbline_controller;
GRANT SELECT (repo_id, status, libyears, pr_summary) ON repo_report TO plumbline_controller;
GRANT SELECT (repo_id, state, ignored) ON pull_request TO plumbline_controller;
GRANT SELECT, INSERT, UPDATE ON org_aggregate TO plumbline_controller;

-- plumbline_api
GRANT SELECT ON platform, tenant, org, repo, job_attempt, job_token, scheduler_state,
      scheduler_fire, rate_limit_snapshot, pool_check, job_log_chunk, repo_effective_queue TO plumbline_api;
GRANT UPDATE (last_valid_webhook_at, updated_at) ON platform TO plumbline_api;
GRANT UPDATE (default_branch, effective_base_branches, effective_branch_prefix, config_file_name,
              dashboard_issue, package_files, vulnerable_at, updated_at) ON repo TO plumbline_api;
GRANT SELECT, INSERT, UPDATE, DELETE ON job, worker_queue, queue_assignment, task,
      job_result, job_artifact, job_artifact_part, repo_cache, repo_report, org_aggregate,
      pull_request, package_usage, package_update_target, remediate_state, api_key, ui_session,
      event_outbox TO plumbline_api;
GRANT SELECT, INSERT ON job_history, task_history, audit_log, job_cancel TO plumbline_api;
GRANT SELECT, UPDATE, DELETE ON webhook_inbox TO plumbline_api;
GRANT SELECT, UPDATE ON leader_lease TO plumbline_api;
GRANT UPDATE (raw_pending) ON job_log_chunk TO plumbline_api;
```

- Migration 0003 drops `remediate_state` and grants the two tables of the OSV scan to `plumbline_api` (Section 3.2.15). The grant block above stays as the text of `0001_init.sql`.
- The PostgreSQL documentation does not say if an insert into an identity column checks a right on its sequence. The sequence grants make this question moot.
- `plumbline_controller` has no `SELECT` on `webhook_inbox.body`, `job_result.artifact_errors`, `job_artifact_part`, `repo_cache.data`, `api_key` or `ui_session`. Thus, the role that holds the GitHub App key cannot read uploaded logs, caches or webhook payloads (ADR-013).
- `plumbline_controller` and `plumbline_webhook` have `SELECT` only on `webhook_inbox.delivery_id`. A `DELETE` needs `SELECT` on the columns that its condition reads (PostgreSQL DELETE documentation). Thus, the inbox worker of `plumbline-api` runs the 7-day retention of the inbox (Section 3.6.2), not the controller.
- Each form of `ON CONFLICT` needs `SELECT` on the columns of the conflict target, and `RETURNING` needs `SELECT` on the returned columns (PostgreSQL INSERT documentation). Thus, the webhook insert of Section 3.3.11 has no `RETURNING` clause.
- `plumbline_controller` can read four columns of `repo_report` and three of `pull_request`. The `rollup-repair` task needs them. It sums them in one SQL statement, so the controller process does not decode report JSON (ADR-013, Section 3.6.4).

### 3.2.13 Map of the stored EE state (EE-095)

EE documents seven tables and names other stored state without its location (EE-095).

| EE state | Plumbline table |
| --- | --- |
| `job_queue` | `job` |
| `job_queue_history` | `job_history`, `job_attempt`, `job_result` |
| `task_queue` | `task` |
| `task_queue_history` | `task_history` |
| `org` | `org`, `org_aggregate`, `rate_limit_snapshot` |
| `repo` | `repo`, `repo_report`, `pull_request`, `repo_cache` |
| `migrations` | `schema_migrations` |
| Primary allocation | `leader_lease` |
| Worker queues and assignments | `worker_queue`, `queue_assignment` |
| Report data | `repo_report`, `org_aggregate`, `pull_request` |
| Package index | `package_usage`, `package_update_target` |
| Job logs (outside the database in EE) | `job_log_chunk`, `job_artifact`, `job_artifact_part` (Section 3.5) |

### 3.2.14 Migration 0002 (M3)

M3 adds the file `0002_m3.sql`. It is an expand step of Section 3.7.4: it adds objects only, and the binaries of schema 1 keep their work. Thus its header has `min-binary-schema 1`. The controller of M3 has the schema version 2 and needs it. The `requiredSchema` of `plumbline-api` stays 1 (Section 3.7.3). Thus an API code path that reads an object of the file checks the schema version and has a fallback: `GET /plumbline/v1/pools` answers without `pool_state` ([Section 7.4](07-api-reporting-events.md)), `getRepoJobs` works without the index, and the ingest handles `dry_run` only on schema 2 or newer. (Design decision, ADR-037.)

```sql
-- plumbline:min-binary-schema 1
-- plumbline:transaction on

ALTER TABLE plumbline.job_attempt ADD COLUMN dry_run boolean NOT NULL DEFAULT false;

CREATE INDEX job_history_repo_added ON plumbline.job_history (repo_id, added_at DESC, id DESC);

CREATE TABLE plumbline.pool_state (
    pool             text        PRIMARY KEY,
    config_checksum  text        NOT NULL,
    image            text        NOT NULL,
    renovate_version text,
    image_state      text        NOT NULL DEFAULT 'pending'
                     CHECK (image_state IN ('pending', 'usable', 'image-refused')),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON plumbline.pool_state TO plumbline_controller;
GRANT SELECT ON plumbline.pool_state TO plumbline_api;
```

- `job_attempt.dry_run` is the value of `pools[].dryRun` of the pool of the claim. The claim writes it (Section 3.3.5). The ingest of a dry-run attempt skips the pull request step ([Section 7.6](07-api-reporting-events.md)). The claim of a binary of schema 1 does not write it, so the default `false` applies.
- `job_history_repo_added` serves the keyset (`added_at`, `id`), newest first, of `getRepoJobs` ([Section 7.2](07-api-reporting-events.md)). The table `job` needs no new index, because it has few rows.
- The controller leader writes `pool_state` at each computation of the pool checksum ([Section 5.16](05-execution.md)) and at each image check ([Section 5.3.2](05-execution.md)), in a fenced transaction. It deletes the row of a pool that the configuration no longer has. `image_state` is `usable` or `image-refused` after the image check, and `pending` before it. `renovate_version` is the CLI version label of the image, or `NULL` before the image check.
- A pool whose checksum the controller cannot compute gets `config_checksum` `''`; a row that the image check writes before the first checksum also has `''`. The API then answers `configCheck.state` `pending` and `configChecksum` `""`.
- The file is forward-only. Its SHA-256 is in `schema_migrations.checksum` (Section 3.7.1). The owner reviews it before the release (IN-16).

### 3.2.15 Migration 0003 (M5)

M5 adds the file `0003_m5.sql` for the OSV scan of [Section 4.11.3](04-discovery-scheduling.md) and for the storage of the repository caches (Section 3.2.10). The scan keeps one watermark for each OSV ecosystem, and the advisories that it handled inside the lookback window, so that the overlap never enqueues twice. The file is an expand step of Section 3.7.4 with one exception: it drops `remediate_state`. No binary of schema 1 or 2 reads or writes that table, because no scan ran before M5. Thus the drop is allowed, and the header has `min-binary-schema 1`: the `api` and `webhook` binaries of the release before keep running on schema 3. The controller of M5 has the schema version 3 and needs it. The `requiredSchema` of `plumbline-api` stays 1, below the value 2 of the release before, which Section 3.7.3 allows: each API code path that reads an object of the file 0002 or 0003 checks the schema version and has a fallback (Section 3.2.14). Thus the `remediate-scan` task checks the schema version first. Below schema 3, it ends with a warning and the result `failed`: no enqueue and no watermark write ([Section 4.11.3](04-discovery-scheduling.md)). IT-01 runs the binary set of M4 against schema 3. (Design decision, ADR-039.)

```sql
-- plumbline:min-binary-schema 1
-- plumbline:transaction on

CREATE TABLE plumbline.remediate_ecosystem (
    ecosystem          text        PRIMARY KEY CHECK (octet_length(ecosystem) BETWEEN 1 AND 64),
    last_modified_seen timestamptz NOT NULL,  -- newest OSV "modified" time read for this ecosystem
    last_scan_at       timestamptz NOT NULL
);

CREATE TABLE plumbline.remediate_advisory_seen (
    ecosystem   text        NOT NULL REFERENCES plumbline.remediate_ecosystem (ecosystem) ON DELETE CASCADE,
    advisory_id text        NOT NULL CHECK (octet_length(advisory_id) BETWEEN 1 AND 256),
    modified    timestamptz NOT NULL,
    seen_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ecosystem, advisory_id)
);

DROP TABLE plumbline.remediate_state;

GRANT SELECT, INSERT, UPDATE, DELETE ON plumbline.remediate_ecosystem, plumbline.remediate_advisory_seen TO plumbline_api;

ALTER TABLE plumbline.repo_cache ALTER COLUMN data SET STORAGE EXTERNAL;
```

- `remediate_ecosystem.ecosystem` is an OSV ecosystem name of the right column of [Section 4.11.6](04-discovery-scheduling.md). The column has no list of values, so the map can grow without a migration.
- The first scan of an ecosystem inserts its row with the current time as the watermark (Section 4.11.3). Each later run writes the watermark with `GREATEST` of the stored and the new value, in the transaction of the last enqueue.
- The scan deletes the rows of `remediate_advisory_seen` that are older than the lookback plus 1 day (Section 3.6.2).
- The `remediate-scan` task runs in `plumbline-api` ([Section 4.10.2](04-discovery-scheduling.md)). Thus only `plumbline_api` gets grants on the two tables.
- `SET STORAGE EXTERNAL` stops the compression of `repo_cache.data` by PostgreSQL. The value is zstd data already. A `substring()` of a value that PostgreSQL compressed itself starts at the first byte each time, and a job can choose such a value (Section 3.2.10). The statement changes only the catalog and does not rewrite the table. Each binary reads and writes the column as before, so no code path checks the schema version for it. (Design decision, ADR-040.)
- The file is forward-only. Its SHA-256 is in `schema_migrations.checksum` (Section 3.7.1). The owner reviews it before the release (IN-16).

Sources: ADR-003, ADR-004, ADR-008, ADR-012, ADR-013, ADR-015, ADR-016, ADR-021, ADR-025, ADR-026, ADR-029, ADR-031, ADR-032, ADR-034, ADR-037, ADR-038; ADR-039, ADR-040; P2 §3.2, §4.7, §8.2; P1 §3.4; P3 §3.2; r1 EE-095, EE-096, U-07, U-09, U-14, U-21 to U-24, U-28, U-51; r2 §8.3; OA (openapi-enterprise.yaml:L2344-L2390, L2512-L2831, L2976-L3157, L3249-L3260, L3612-L3614); renovate-ce-ee/docs/graphql/packages.graphql:L1-L232; renovate-ce-ee/docs/configuration-options.md:L270-L273, L392-L393; https://www.postgresql.org/docs/18/sql-insert.html, https://www.postgresql.org/docs/18/sql-delete.html, https://www.postgresql.org/docs/18/sql-createtable.html (accessed 2026-11-28), https://www.postgresql.org/docs/18/storage-toast.html, https://www.postgresql.org/docs/18/sql-altertable.html (accessed 2026-12-26); prototype:docs/components/queue-and-persistence.md; renovate/lib/workers/repository/index.ts:L204-L210; Section 5.9, Section 5.16, Section 6.7, Section 6.10, Section 8.4, Section 8.5, Section 10.4 of this specification.

## 3.3 Queue SQL

### 3.3.1 Job states and rules

```mermaid
flowchart LR
    enq(["enqueue"]) -->|"insert or merge"| pending["pending"]
    pending -->|"claim by the leader"| claimed["claimed"]
    claimed -->|"Secret and Pod created"| starting["starting"]
    starting -->|"container started"| running["running"]
    starting -->|"Pod ended or lost"| finishing["finishing"]
    running -->|"Pod ended or lost"| finishing
    finishing -->|"finalize"| history[("job_history")]
    claimed -->|"token mint failed, or cancel"| history
    claimed -->|"retry, or release"| pending
    finishing -->|"retry"| pending
    pending -->|"cancel or purge"| history
```

A `starting` or `running` row whose Pod is lost gets the state `finishing` first. Thus, a retry starts only from `finishing` or from `claimed` (Section 3.3.8). The release puts a `claimed` row back when the Kubernetes API refuses the Pod for the quota or does not answer (Section 3.3.14).

The queue keeps these rules:

| No. | Rule | Mechanism |
| --- | --- | --- |
| 1 | A repository has at most one `pending` row (EE-044). | Unique index `job_one_pending` |
| 2 | A repository has at most one active row. | Unique index `job_one_active` |
| 3 | A `pending` row of a repository with an active row waits. It is the follow-up entry. | `NOT EXISTS` in the claim (Section 3.3.5) |
| 4 | Only the leader with the current epoch moves a row out of `pending`. | Fence (Section 3.4.3) and row-level security (Section 3.2.12) |
| 5 | A row that leaves `job` goes into `job_history` in the same transaction. | Finalize, cancel and `purge` SQL |
| 6 | The controller revokes the GitHub token before a retry (ADR-008). | Order of the controller steps ([Section 5.10](05-execution.md)) |

### 3.3.2 Enqueue

All callers use one upsert statement: the inbox worker, the API, the UI, the scheduler tasks, App Sync and the package fan-out. PostgreSQL 18 can return the old and the new row of an `ON CONFLICT DO UPDATE` (PostgreSQL INSERT documentation). Thus, one statement gives the EE result. The prototype needed two statements and a second query for this (`prototype:internal/store/store.go:L147-L185`).

```sql
INSERT INTO plumbline.job AS j
       (id, repo_id, reason, priority, checked_branches, not_before, requested_by, trigger_ref)
VALUES ($1, $2, $3, $4, $5::text[], now() + make_interval(secs => $6), $7, $8)
ON CONFLICT (repo_id) WHERE state = 'pending' DO UPDATE
   SET priority         = GREATEST(j.priority, EXCLUDED.priority),
       reason           = CASE WHEN EXCLUDED.priority > j.priority
                               THEN EXCLUDED.reason ELSE j.reason END,
       checked_branches = ARRAY(SELECT DISTINCT b
                                  FROM unnest(j.checked_branches || EXCLUDED.checked_branches) AS b
                                 ORDER BY b LIMIT 100),
       not_before       = LEAST(j.not_before, EXCLUDED.not_before)
RETURNING new.id,
          old.id IS NULL AS inserted,
          (old.priority         IS DISTINCT FROM new.priority
           OR old.not_before    IS DISTINCT FROM new.not_before
           OR old.checked_branches IS DISTINCT FROM new.checked_branches) AS changed;

SELECT pg_notify('plumbline_jobs', 'enqueue');
```

| Parameter | Content |
| --- | --- |
| `$1` | A new random UUID. It becomes the job ID only if the statement inserts a row. |
| `$2` | Repository ID. The caller checks first that the repository is `installed` and `enabled` ([Section 4.7](04-discovery-scheduling.md)). |
| `$3`, `$4` | Reason and priority (ADR-021). |
| `$5` | `checkedBranches` (EE-047); empty array if none. The caller gives at most 100 items, each in the bounds of [Section 7.3.2](07-api-reporting-events.md). |
| `$6` | Delay in seconds from the database clock (Section 3.3.3). |
| `$7`, `$8` | Actor and trigger reference, for audit. |

Merge rules (ADR-004, EE-045, EE-047):

- The higher priority wins. The reason of the higher priority wins. With equal priorities, the old reason stays.
- The earlier `not_before` wins.
- The `checkedBranches` lists merge into one sorted list without duplicates. The stored list has the bound of the API input ([Section 7.3.2](07-api-reporting-events.md)): at most 100 items. If the merged list has more than 100 items, the statement keeps the first 100 items in the sorted order (`ORDER BY b LIMIT 100`) and drops the rest. Thus, the result is the same for each order of the requests. (Design decision.)

| Result of the statement | EE `change` | HTTP status (EE-045) | EE `status` |
| --- | --- | --- | --- |
| `inserted = true` | `inserted` | `201` | `pending` |
| `inserted = false`, `changed = true` | `updated` | `200` | `pending` |
| `inserted = false`, `changed = false` | `unchanged` | `200` | `pending` |

- The notification goes out at commit. PostgreSQL delivers one notification for equal payloads in one transaction (PostgreSQL NOTIFY documentation). Thus, a task that enqueues many repositories sends one wake-up.
- The inbox worker runs the enqueue and the update of the inbox row in one transaction (Section 3.3.11). Thus, a webhook gives its jobs exactly one time.
- Two enqueues for one repository at the same time give one row. The second insert waits for the first and then takes the update path. This is the normal `ON CONFLICT` behavior that the prototype tests (`TestEnqueueClassification`, `prototype:internal/store/store_test.go:L90`).

### 3.3.3 Debounce, start spread and delays

The caller computes the delay `$6`. The database clock adds it to `now()`.

| Source of the entry | `not_before` | Basis |
| --- | --- | --- |
| Webhook (inbox worker) | `now()` + debounce, initial 10 s | ADR-004; P1 §4.3 |
| Scheduler fire (HOT, COLD, CAPPED, ALL) | `fire_at` + random(0, spread), initial spread 10 min | ADR-004; P2 §4.3 |
| Scheduler `always` ([Section 4.4.2](04-discovery-scheduling.md)) | The later of `now()` and `started_at` + `schedulers.alwaysMinInterval`, initial 5 min | U-05 |
| `api-request`, `web-ui`, `package-api-request` | `now()` | Design decision |
| `remediate` (task `remediate-scan`) | `now()` + random(0, spread), with the `spread` of the tenant of the repository, else `schedulers.remediate.spread` | [Section 4.7.2](04-discovery-scheduling.md), [Section 4.11.2](04-discovery-scheduling.md) (ADR-039) |
| App Sync and start-up (`installed`, `repositories-added`, `repositories-added-sync`, `unsuspend`) | `now()` + random(0, spread) | Design decision: a new installation can add many repositories at one time. |
| Retry (Section 3.3.8) | `now()` + the delay of [Section 5.10](05-execution.md): none for `infra-failure`, initial 60 s for `access-token-error` | ADR-022 |
| Release for the quota (Section 3.3.14) | The later of the old value and `now()` + 30 s (initial). A release for the API server keeps the old value. | ADR-026 |

A burst of webhooks for one repository gives at most one run plus one follow-up (ADR-004). The first event sets `not_before`. The next events in the window merge into the same row, and `LEAST` keeps the first time. Events after the claim make one follow-up entry.

### 3.3.4 Follow-up entry

If a repository has an active row and no `pending` row, the enqueue inserts a `pending` row. This row is the follow-up. The claim skips it until the active row ends. Further requests merge into the follow-up. This keeps a trigger that arrives during a run (ADR-004).

The claim cannot see the follow-up without the active row. The reason is in the prototype: an insert into `job_one_pending` waits for a claim that changes the old `pending` row. Thus, the active row commits before the follow-up exists. Each snapshot that contains the follow-up also contains the active row (`prototype:internal/store/store.go:L192-L200`).

### 3.3.5 Claim

Only the controller leader claims (ADR-004). A claim is one transaction. It starts with the fence of Section 3.4.3.

Before each claim, the dispatcher counts the active jobs. Then it computes the gates in Go ([Section 4.9](04-discovery-scheduling.md)):

- The cluster cap, the pool cap and the tenant cap.
- The start rate of each tenant.
- The cold-L1 rule.
- The health of `depot-http`.
- The content-creation hold of each organization ([Section 6.7](06-depot.md)). The claim gets the list of the held organizations.

Only one fenced dispatcher exists, and `plumbline-api` cannot make active rows. Thus, the counts cannot change between the count and the claim.

```sql
SELECT o.tenant_id, j.pool, count(*) AS active
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE j.state <> 'pending'
 GROUP BY GROUPING SETS ((o.tenant_id), (j.pool), ());
```

The claim, in the same transaction as the fence:

```sql
WITH candidate AS (
    SELECT j.id, o.id AS org_id, o.tenant_id, r.full_name,
           coalesce(ra.queue_name, oa.queue_name, 'main') AS queue_name
      FROM plumbline.job j
      JOIN plumbline.repo   r ON r.id = j.repo_id
      JOIN plumbline.org    o ON o.id = r.org_id
      JOIN plumbline.tenant t ON t.id = o.tenant_id
      LEFT JOIN plumbline.queue_assignment ra
             ON ra.scope = 'repo' AND ra.target = r.full_name_lower
      LEFT JOIN plumbline.queue_assignment oa
             ON oa.scope = 'org'  AND oa.target = o.name_lower
     WHERE j.state = 'pending'
       AND j.not_before <= now()
       AND r.state = 'installed' AND r.enabled
       AND o.enabled AND NOT o.suspended
       AND (o.rate_hold_until IS NULL OR o.rate_hold_until <= now())
       AND o.tenant_id = ANY ($2::text[])
       AND NOT (o.id = ANY ($6::bigint[]))
       AND ($3::boolean OR coalesce(ra.queue_name, oa.queue_name, 'main') = ANY ($4::text[]))
       AND NOT EXISTS (SELECT 1 FROM plumbline.job a
                        WHERE a.repo_id = j.repo_id AND a.state <> 'pending')
       AND NOT EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = j.id)
     ORDER BY j.priority DESC,
              t.last_dispatch_at ASC NULLS FIRST,
              o.last_dispatch_at ASC NULLS FIRST,
              j.order_at ASC, j.id ASC
     LIMIT 1
       FOR UPDATE OF j SKIP LOCKED
)
UPDATE plumbline.job j
   SET state            = 'claimed',
       claimed_at       = now(),
       claimed_epoch    = $1,
       attempts         = j.attempts + 1,
       pool             = $5,
       queue_at_dequeue = c.queue_name,
       last_alive       = NULL,
       log_key          = c.full_name || '/'
                          || to_char(now() AT TIME ZONE 'UTC', 'YYYYMMDD_HH24MISS')
                          || '_' || j.id::text || '.log'
  FROM candidate c
 WHERE j.id = c.id
RETURNING j.id, j.repo_id, c.org_id, c.tenant_id, j.reason, j.priority, j.attempts,
          j.checked_branches, j.queue_at_dequeue, j.log_key;

-- The names with "$" and a word are the values that the statement before returned.
INSERT INTO plumbline.job_attempt
       (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key, dry_run)
VALUES ($id, $attempts, $repo_id, now(), $1, $5, $queue_at_dequeue, $log_key, $dry_run);
UPDATE plumbline.tenant SET last_dispatch_at = now() WHERE id = $tenant_id;
UPDATE plumbline.org    SET last_dispatch_at = now() WHERE id = $org_id;
COMMIT;
```

| Parameter | Content |
| --- | --- |
| `$1` | Epoch of the fence |
| `$2` | Tenants that pass the tenant cap, the start rate and the cold-L1 rule |
| `$3` | `true` if the pool lists `all` (EE-055 substitute) |
| `$4` | Queue names of the pool |
| `$5` | Pool name |
| `$6` | IDs of the organizations that the content-creation gate holds (`content-limit`, [Section 4.9](04-discovery-scheduling.md)); an empty array if none (ADR-026) |
| `$dry_run` | `pools[].dryRun` of the pool `$5` at the claim. The column comes from migration 0002 (Section 3.2.14, ADR-037). |

The dispatcher chooses the size class after the claim, from the pool and the `repositoryRules` of the claimed repository. The next step writes it (Section 3.3.6).

- The order is priority, then tenant round robin, then organization round robin, then age (U-23).
- The effective queue comes from the assignments at claim time (U-24).
- `SKIP LOCKED` skips a row that an API enqueue or a cancel holds at this moment. The claim does not wait for it.
- No row means that no job can start now. The dispatcher waits for `NOTIFY plumbline_jobs`, a local wake-up or the 5 s poll (ADR-004).

### 3.3.6 Active states

Each statement runs in a fenced transaction of the leader.

```sql
-- Job API token made, before the Secret create (step 3 of Section 5.1.5).
INSERT INTO plumbline.job_token (token_hash, job_id, attempt, repo_id, tenant_id, expires_at)
VALUES ($7, $1, $8, $9, $10, now() + make_interval(secs => $11));

-- Secret and Pod created (token minted, Valkey user created).
UPDATE plumbline.job
   SET state = 'starting', pod_name = $2, image_digest = $3, renovate_version = $4,
       valkey_user = $5, token_expires_at = $6, size_class = $12
 WHERE id = $1 AND state = 'claimed';
UPDATE plumbline.job_attempt SET pod_name = $2 WHERE job_id = $1 AND attempt = $8;

-- Container started (from the Pod watch).
UPDATE plumbline.job SET state = 'running', started_at = $2, node_name = $3
 WHERE id = $1 AND state = 'starting';
UPDATE plumbline.job_attempt SET started_at = $2, node_name = $3 WHERE job_id = $1 AND attempt = $4;

-- stdout chunks stored (Section 5.11): fenced transactions of at most 1 MiB of data for each flush of a job.
-- A transaction can insert more than one chunk row. $8 of the UPDATE is the last_time of its newest row.
INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);
UPDATE plumbline.job SET last_alive = $8
 WHERE id = $1 AND state IN ('starting', 'running', 'finishing');

-- Pod ended (any phase after start).
UPDATE plumbline.job
   SET state = 'finishing', finishing_at = now(), pod_exit_code = $2, pod_reason = $3
 WHERE id = $1 AND state IN ('starting', 'running');
UPDATE plumbline.job_token SET expires_at = now() + make_interval(secs => $4)
 WHERE job_id = $1 AND revoked_at IS NULL;
```

- An `UPDATE` that changes no row means that another step changed the job first. The controller reads the row again and does not repeat the step.
- Adoption also runs the `starting` write for a `claimed` row whose Pod exists ([Section 5.10](05-execution.md), ADR-026). The old leader stopped after the Pod create and before this write.
- The "Pod ended" write applies also to a `starting` or `running` row whose Pod is lost. Its exit code is then `NULL`.
- The `job_token` row commits before the Secret exists. Thus, the row is there for the first request of the wrapper. If a later step of the start fails, the controller sets `revoked_at` on the row.
- `$11` is `maxPending` plus `activeDeadlineSeconds` plus the grace ([Section 5.6](05-execution.md)). `$12` is the size class.
- The controller flushes the stdout of one job each second, or when 1 MiB of text waits (initial, [Section 5.11.1](05-execution.md)). One flush stores all chunks that wait, in transactions of at most 1 MiB of compressed bytes and at least one chunk. After an error, the first chunks of a flush can be stored. The retry starts after them. At most 2 jobs store their chunks at the same time (Section 3.4.3). (Design decision, ADR-040.)
- `$4` of the last block is `limits.jobTokenGrace`, the grace after the Pod end (initial 60 s, the ingest wait of ADR-013).

### 3.3.7 Finalize

The controller finalizes a job after the ingest result is there, or 60 s after the Pod end (ADR-013). It revokes the GitHub token and deletes the Valkey user, the Pod and the Secret first ([Section 5.10](05-execution.md)). Then it runs one fenced transaction:

```sql
WITH done AS (
    DELETE FROM plumbline.job WHERE id = $1 AND state <> 'pending' RETURNING *
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, claimed_at, started_at, last_alive, completed_at,
        attempts, checked_branches, queue_at_dequeue, pool, size_class, requested_by, trigger_ref,
        log_key, image_digest, renovate_version, outcome, termination, error_name, error_message,
        repo_status_after, exit_code, k8s_reason, duration_ms, peak_memory_bytes, peak_disk_bytes,
        flags, retried_into)
SELECT id, repo_id, reason, priority, added_at, claimed_at, started_at, last_alive, now(),
       attempts, checked_branches, queue_at_dequeue, pool, size_class, requested_by, trigger_ref,
       log_key, image_digest, renovate_version, $2::text, $3::text, $4::text, $5::text,
       $6::text, $7::integer, $8::text, $9::bigint, $10::bigint, $11::bigint,
       $12::text[], $13::uuid
  FROM done
RETURNING repo_id, attempts;

-- $attempts and $repo_id: the values that the statement before returned.
UPDATE plumbline.job_attempt
   SET ended_at = now(), outcome = $2, exit_code = $7, k8s_reason = $8, flags = $12::text[]
 WHERE job_id = $1 AND attempt = $attempts;
UPDATE plumbline.repo
   SET status = coalesce($6, status), last_job_id = $1, last_completed_at = now(), updated_at = now()
 WHERE id = $repo_id
RETURNING old.status, new.status;
UPDATE plumbline.job SET order_at = now() WHERE repo_id = $repo_id AND state = 'pending';
UPDATE plumbline.job_token SET revoked_at = now() WHERE job_id = $1 AND revoked_at IS NULL;
DELETE FROM plumbline.job_cancel WHERE job_id = $1;
-- The recompute of org_aggregate for the organization of $repo_id (Section 7.6).
-- If a sink is configured: INSERT INTO plumbline.event_outbox (...) VALUES (... 'job.finished' ...);
-- and, when the EE values of old.status and new.status differ, 'repo.status_changed'.
COMMIT;
```

- `$2` to `$9` come from the status map of [Section 5.9](05-execution.md). Its input is the Pod status and the scalar columns of `job_result`. `$10` is `NULL` in version 1. `$11` is `job_result.disk_used_bytes` (Section 3.2.6).
- `$6` is `NULL` for an outcome that does not change the repository status, for example `cancelled`.
- The update of `repo` ends with `RETURNING old.status, new.status` (PostgreSQL 18). The finalize transaction writes `job.finished` and, when the EE values of the two differ, `repo.status_changed` ([Section 7.9](07-api-reporting-events.md)). (Design decision, ADR-039.)
- `$12` is the list of the outcome flags of [Section 5.9](05-execution.md), or an empty array (ADR-026). `$13` is `NULL`, except in case B of a retry (Section 3.3.8).
- The finalize runs the recompute query of `org_aggregate` of [Section 7.6](07-api-reporting-events.md) for the organization of the repository, after the update of `repo.status`. The ingest computes the aggregate before the finalize writes the status. Thus the status counts would else lag one job (U-49). (Design decision, ADR-037.)
- The update of `order_at` puts the follow-up entry behind the other entries of the same priority. The prototype does the same with its `enqueued_at` (`prototype:internal/store/store.go:L248-L277`). Plumbline uses a separate column, so EE `addedAt` stays the real time of the enqueue.
- A failed finalize retries 5 times with a back-off that starts at 1 s and doubles. The adoption step of Section 3.4.6 repairs a row if all attempts fail (`prototype:internal/pgqueue/pgqueue.go:L233-L258`).
- After the commit, the dispatcher wakes up in the same process. The follow-up entry can now start.

### 3.3.8 Retry

ADR-022 allows one retry for `infra-failure` and `access-token-error`. [Section 5.10](05-execution.md) owns the steps before the retry (ADR-008, ADR-026):

- Before a row goes back to `pending`, the controller revokes the old tokens. Then it deletes the old Pod and the old Secret and waits until both are gone. The next attempt uses the same names.
- The row has the state `finishing` during the wait. A `starting` or `running` row whose Pod is lost gets `finishing` first (Section 3.3.6).
- The wait limit is 60 s (initial). After the limit, the row stays `finishing` in the hold `cleanup`. The controller repeats the delete each 30 s (initial) and logs a warning.
- The retry transaction runs only when both objects are gone.
- A `claimed` row normally has no Pod. Thus, it has no wait and no hold. A `claimed` row with a Pod (an old leader stopped after the create, or a create got `409`) uses the same delete and wait and stays `claimed` during it ([Section 5.10](05-execution.md)).

Then the controller runs one of two fenced transactions. The row is in the state `finishing` or `claimed`.

Case A: the repository has no follow-up entry. The job goes back to `pending` with its ID, its priority and its attempt count.

```sql
UPDATE plumbline.job
   SET state = 'pending', claimed_at = NULL, claimed_epoch = NULL, pool = NULL,
       queue_at_dequeue = NULL, size_class = NULL, log_key = NULL, pod_name = NULL,
       node_name = NULL, image_digest = NULL, renovate_version = NULL, valkey_user = NULL,
       token_expires_at = NULL, started_at = NULL, last_alive = NULL, finishing_at = NULL,
       pod_exit_code = NULL, pod_reason = NULL,
       not_before = now() + make_interval(secs => $2)
 WHERE id = $1 AND state <> 'pending'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job p
                    WHERE p.repo_id = $3 AND p.state = 'pending');
UPDATE plumbline.job_attempt
   SET ended_at = now(), outcome = $4, exit_code = $5, k8s_reason = $6, flags = $8::text[]
 WHERE job_id = $1 AND attempt = $7;
UPDATE plumbline.job_token SET revoked_at = now()
 WHERE job_id = $1 AND attempt = $7 AND revoked_at IS NULL;
```

Case B: a follow-up entry exists. The first `UPDATE` of case A then changes no row, or it fails with a unique violation of `job_one_pending`. In the second case, the controller rolls back the transaction of case A. Then it runs case B in a new fenced transaction. First, it merges the job into the follow-up with the statement below. Then, in the same transaction, it finalizes the job with the statements of Section 3.3.7. The parameter `$13` (`retried_into`) is the follow-up ID that the merge returned.

```sql
UPDATE plumbline.job p
   SET priority         = GREATEST(p.priority, $2),
       reason           = CASE WHEN $2 > p.priority THEN $3 ELSE p.reason END,
       checked_branches = ARRAY(SELECT DISTINCT b
                                  FROM unnest(p.checked_branches || $4::text[]) AS b
                                 ORDER BY b LIMIT 100)
 WHERE p.repo_id = $1 AND p.state = 'pending'
RETURNING p.id;
```

The merge keeps the higher priority, as the prototype does for a job that a shutdown stopped (`TestRequeueEscalatesParkedBatchRow`, `prototype:internal/store/store_test.go:L404`). The `checkedBranches` lists merge with the bound of Section 3.3.2: the first 100 items of the sorted union stay. (Design decision.)

### 3.3.9 Cancel and purge

A cancel of a `pending` job deletes the row and writes the history row in one statement. Both roles can run it.

```sql
WITH c AS (
    DELETE FROM plumbline.job WHERE id = $1 AND state = 'pending' RETURNING *
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $2::text, trigger_ref, 'cancelled', 'purged', 'cancelled'
  FROM c;
```

A cancel of an active job is a request. `plumbline-api` inserts it, and the controller acts on it ([Section 5.10](05-execution.md)):

```sql
INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, $2) ON CONFLICT DO NOTHING;
SELECT pg_notify('plumbline_jobs', 'cancel');
```

A release (Section 3.3.14) and a retry (Section 3.3.8) do not put a row with a `job_cancel` row back to `pending`. The job ends with `cancelled`. At each cancel scan, the controller ends each `pending` row that has a `job_cancel` row. It uses the cancel of a `pending` job above, with `requested_by` as the actor. Then it deletes the request. (Design decision.)

The system stops an active job in the same way (ADR-026). When App Sync finds a suspended or removed organization or repository, the controller inserts one request for each active job of it. This is one fenced transaction. `$2` is `suspend` or `removed`, and `$3` selects the organization or the repository:

```sql
INSERT INTO plumbline.job_cancel (job_id, requested_by, reason)
SELECT j.id, 'system:app-sync', $2::text
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
 WHERE j.state <> 'pending'
   AND (($3 = 'org' AND r.org_id = $1) OR ($3 = 'repo' AND r.id = $1))
ON CONFLICT DO NOTHING;
```

The cancel path of Section 5.10 then stops each job. The outcome is `cancelled`, and the job gets no retry. The claim does not take the `pending` rows of such an organization or repository (Section 3.3.5). The `purge` statement below removes them.

The `purge` task (`POST /system/v1/jobs/purge`, EE-049, U-17) moves the `pending` rows of removed, disabled or suspended repositories into history:

```sql
WITH p AS (
    DELETE FROM plumbline.job j
     USING plumbline.repo r, plumbline.org o
     WHERE j.repo_id = r.id AND r.org_id = o.id AND j.state = 'pending'
       AND (r.state = 'removed' OR NOT r.enabled OR NOT o.enabled OR o.suspended)
    RETURNING j.*
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $1::text, trigger_ref, 'purged', 'purged', 'purged'
  FROM p;
```

The `purge` task changes only `pending` rows. It never stops an active job. Active rows whose Pod is gone belong to the adoption step of Section 3.4.6. It maps them to `infra-failure` with the retry rule, at each lease take and at each resync of the Pod watch. The `purge` task keeps all history rows (U-17).

### 3.3.10 Tasks

Task workers claim with `SKIP LOCKED` (ADR-004, EE-048). A worker of `plumbline-controller` claims only on the leader and inside the fence. A worker of `plumbline-api` needs no leader.

```sql
-- Claim one task of this executor. $3 is the task lease (initial 60 s).
-- $4 has the actions that this process does not claim now (Section 4.10.3).
UPDATE plumbline.task t
   SET state = 'running', claimed_by = $2, attempts = t.attempts + 1,
       lease_until = now() + make_interval(secs => $3)
 WHERE t.id = (
       SELECT id FROM plumbline.task
        WHERE executor = $1 AND not_before <= now() AND action <> ALL ($4::text[])
          AND (state = 'pending' OR (state = 'running' AND lease_until < now()))
        ORDER BY priority DESC, added_at, id
        LIMIT 1
          FOR UPDATE SKIP LOCKED)
RETURNING t.*;

-- Renew the lease of a long task (each 20 s, initial). No row: another worker took it.
UPDATE plumbline.task SET lease_until = now() + make_interval(secs => $3)
 WHERE id = $1 AND claimed_by = $2 AND state = 'running';

-- Failure that is not final (attempts below the maximum, initial 3): back to pending with a delay.
-- The delay is 30 s x 2^(attempts - 1), at most 15 minutes (initial, Section 4.10.3).
UPDATE plumbline.task
   SET state = 'pending', claimed_by = NULL, lease_until = NULL, last_error = $3,
       not_before = now() + LEAST(interval '30 seconds' * power(2, attempts - 1),
                                  interval '15 minutes')
 WHERE id = $1 AND claimed_by = $2 AND state = 'running';

-- Complete (result 'success', 'failed' or 'cancelled').
WITH done AS (
    DELETE FROM plumbline.task WHERE id = $1 AND claimed_by = $2 RETURNING *
)
INSERT INTO plumbline.task_history
       (id, executor, type, action, reason, priority, org_id, repositories, payload,
        added_at, attempts, result, error)
SELECT id, executor, type, action, reason, priority, org_id, repositories, payload,
       added_at, attempts, $3::text, $4::text
  FROM done;
```

- After a failure, the worker compares `attempts` with the maximum (initial 3). Below the maximum, it runs the failure statement, so the same task row waits for `not_before` ([Section 4.10](04-discovery-scheduling.md)). At the maximum, it completes the task with `failed`. Its last error stays in `error`.
- An insert of a task with a `dedup_key` uses `ON CONFLICT (dedup_key) WHERE state = 'pending' AND dedup_key IS NOT NULL DO NOTHING`.
- A new task with the same `dedup_key` can wait while the first one runs. Then the failure statement fails with a unique violation of `task_dedup`. The worker then completes its task with `failed`, and the `pending` task does the work. (Design decision.)
- An insert of a task sends `NOTIFY plumbline_tasks` with the executor as payload (I-06).
- The `claimed_by` check on renew and complete comes from the guarded heartbeat and finish of the prototype (`prototype:internal/store/store.go:L224-L292`).

### 3.3.11 Webhook inbox

`plumbline-webhook` inserts a verified delivery. `$4` is the raw request body as bytes. The role does not parse it and does not set `action` (ADR-029):

```sql
INSERT INTO plumbline.webhook_inbox (delivery_id, platform, event, body)
VALUES ($1, $2, $3, $4)
ON CONFLICT (delivery_id) DO NOTHING;
SELECT pg_notify('plumbline_inbox', '');
```

A command tag `INSERT 0 0` means a duplicate delivery. The webhook answers `202` in both cases ([Section 4.5](04-discovery-scheduling.md)).

The role sends the `INSERT` through the protocol level of the driver, with the values in the binary format. The usual call of the driver keeps the last parameters of a statement in the idle connection: a body of up to 25 MiB for each connection of the pool. The protocol level keeps nothing. (Design decision, ADR-040.)

The inbox worker of `plumbline-api` maps one delivery at a time. It claims the row, counts the attempt in a transaction of its own, and maps the row in a second transaction. All statements use one connection. The parameters of each statement start at `$1`:

```sql
-- The claim: the oldest open row that no other worker has.
SELECT delivery_id, event, received_at
  FROM (SELECT delivery_id, event, received_at
          FROM plumbline.webhook_inbox
         WHERE processed_at IS NULL
         ORDER BY received_at
         LIMIT 16) oldest
 WHERE pg_try_advisory_lock(1886153058, hashtext(delivery_id))
 LIMIT 1;
-- The attempt. $2 is the maximum (initial 3), $3 is the error of a row that has no attempt left.
UPDATE plumbline.webhook_inbox
   SET attempts     = LEAST(attempts + 1, $2),
       error        = CASE WHEN attempts < $2 THEN error ELSE $3 END,
       result       = CASE WHEN attempts < $2 THEN NULL ELSE 'failed' END,
       processed_at = CASE WHEN attempts < $2 THEN NULL ELSE now() END
 WHERE delivery_id = $1 AND processed_at IS NULL
RETURNING attempts, result IS NOT NULL;
-- The map.
BEGIN;
SELECT body FROM plumbline.webhook_inbox
 WHERE delivery_id = $1 AND processed_at IS NULL
   FOR UPDATE;
-- Parse the body. Map the event (Section 4.5). Run the enqueue of Section 3.3.2 for each job.
UPDATE plumbline.webhook_inbox
   SET processed_at = now(), action = $5, result = $2, jobs_enqueued = $3, error = $4,
       attempts = attempts - 1
 WHERE delivery_id = $1;
UPDATE plumbline.platform
   SET last_valid_webhook_at = GREATEST(coalesce(last_valid_webhook_at, '-infinity'), $1)
 WHERE id = 1;
COMMIT;
-- In place of the COMMIT after an error: the end of the attempt with the number $4. $3 is the maximum, 1 for a parse error.
ROLLBACK;
UPDATE plumbline.webhook_inbox
   SET error        = $2,
       result       = CASE WHEN attempts >= $3 THEN 'failed' END,
       processed_at = CASE WHEN attempts >= $3 THEN now() END
 WHERE delivery_id = $1 AND processed_at IS NULL AND attempts <= $4;
SELECT pg_advisory_unlock_all();
```

- The advisory lock belongs to the session. It holds the row from the claim to the end of the map, also between the two transactions, and it ends when the process ends. Thus, another replica never takes a row in its last attempt for a row that has no attempt left. The first key is the ASCII text `plib`. The second key is a hash of the delivery ID. 16 rows are more than there are replicas. (Design decision, ADR-040.)
- The count of an attempt commits before the worker reads the body. Thus, a row that stops the process does not come back after each start for ever. After its last attempt it gets `result = 'failed'` and the error `the last attempt gave no result: the process or its database connection stopped`, and the worker takes the next row. This text does not blame the delivery: a database that stops in the middle of the map three times has the same effect. (Design decision, ADR-040.)
- Another worker can finish a row between the read and the lock of the claim. The attempt then changes no row, and the worker claims the next one.
- `attempts` counts only the attempts that gave no result. A row with a result gives its attempt back. A stop of the worker is no attempt: the worker gives the attempt back in a new transaction ([Section 4.5.2](04-discovery-scheduling.md)). If the database does not take this transaction, the attempt counts, and the log has a warning.
- `action` is the top-level field `action` of the body, cut at 256 bytes, or `NULL` if the event has none. `error` is `NULL` for a mapped event.
- A body that is not JSON, or that has no object at the top, is not a failure of the mapper. The worker sets `result = 'ignored'`, `error = 'invalid-json'` and `jobs_enqueued = 0`, and it does not try the row again (ADR-029).
- If the mapper fails, the worker rolls back. Then it stores the error in a new transaction, cut at 1024 characters (initial). After the last attempt, this transaction also sets `result = 'failed'` and `processed_at = now()`. A parse error is final, so its first attempt is the last one ([Section 4.5.2](04-discovery-scheduling.md)).
- The end of an attempt changes only an open row: a commit can be done although the worker saw no answer, and then the row keeps its result. It also does not change a row with a later attempt. If the database connection of a worker breaks, another worker can take the row before the first one stores its error. (Design decision, ADR-040.)

### 3.3.12 Go interfaces

The package `internal/store` keeps all SQL, as in the prototype (`prototype:docs/components/queue-and-persistence.md`, "Store operations").

```go
package store

// Fence identifies the current leader. Each leader write checks it (Section 3.4.3).
type Fence struct {
	Lease  string // "controller" or "events"
	Holder string // "<pod name>/<16 hex characters>"
	Epoch  int64
}

type EnqueueRequest struct {
	RepoID          int64
	Reason          string
	Priority        int
	CheckedBranches []string
	Delay           time.Duration
	RequestedBy     string
	TriggerRef      string
}

type EnqueueResult struct {
	JobID  uuid.UUID
	Change string // "inserted", "updated" or "unchanged"
}

type ClaimFilter struct {
	Pool      string
	Queues    []string
	AllQueues bool
	Tenants   []string
	HeldOrgs  []int64 // organizations that the content-creation gate holds ($6)
}

type Claimed struct {
	JobID           uuid.UUID
	RepoID, OrgID   int64
	TenantID        string
	Reason          string
	Priority        int
	Attempt         int
	CheckedBranches []string
	Queue           string
	LogKey          string
}

// Queue is the job queue. The roles in brackets may call each method.
type Queue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, r EnqueueRequest) (EnqueueResult, error) // [api, controller]
	ActiveCounts(ctx context.Context, tx pgx.Tx) (Counts, error)                    // [controller]
	Claim(ctx context.Context, f Fence, c ClaimFilter) (*Claimed, error)            // [controller]
	// Release puts a claimed job back to pending (Section 3.3.14). followUp is set if case B ran.
	Release(ctx context.Context, f Fence, id uuid.UUID, quota bool) (followUp *uuid.UUID, err error) // [controller]
	MarkStarting(ctx context.Context, f Fence, s Starting) error                    // [controller]
	MarkRunning(ctx context.Context, f Fence, id uuid.UUID, attempt int, at time.Time, node string) error
	StoreChunk(ctx context.Context, f Fence, c Chunk) error                         // [controller]
	MarkFinishing(ctx context.Context, f Fence, id uuid.UUID, exit *int, reason string, grace time.Duration) error
	Finalize(ctx context.Context, f Fence, r Final) error                           // [controller]
	Retry(ctx context.Context, f Fence, r RetryRequest) (followUp *uuid.UUID, err error)
	CancelPending(ctx context.Context, id uuid.UUID, actor string) (bool, error)    // [api, controller]
	RequestCancel(ctx context.Context, id uuid.UUID, actor string) error            // [api], reason "user"
	// RequestSystemCancel asks for the stop of each active job of one organization or repository.
	// scope is "org" or "repo". reason is "suspend" or "removed" (Section 3.3.9).
	RequestSystemCancel(ctx context.Context, f Fence, scope string, id int64, reason string) (int, error) // [controller]
	PurgePending(ctx context.Context, actor string) (int, error)                    // [api]
}

// Tasks is the task queue (EE-048).
type Tasks interface {
	Add(ctx context.Context, tx pgx.Tx, t NewTask) (id string, added bool, err error)
	Claim(ctx context.Context, executor, holder string, lease time.Duration, except ...string) (*Task, error)
	Renew(ctx context.Context, id, holder string, lease time.Duration) (bool, error)
	// Fail runs the failure statement below maxAttempts, else Complete with "failed".
	Fail(ctx context.Context, id, holder, errText string, maxAttempts int) (final bool, err error)
	Complete(ctx context.Context, id, holder, result, errText string) error
}

// WithFence runs fn in one transaction that starts with the fence of Section 3.4.3.
// It returns ErrNotLeader if the fence fails. The caller then stops all leader work.
func WithFence(ctx context.Context, pool *pgxpool.Pool, f Fence, fn func(pgx.Tx) error) error
```

The prototype has a timeout for each call (`prototype:docs/components/queue-and-persistence.md`, "Database call timeouts"). Plumbline keeps its values as initial values:

| Call | Timeout |
| --- | --- |
| Enqueue | 10 s |
| Claim | 15 s |
| Finalize | 10 s for each attempt |
| Other writes | 10 s |
| Retention batch | 60 s |

### 3.3.13 Port from the prototype

| Prototype part | Plumbline | Change |
| --- | --- | --- |
| One `jobs` table for queue and history (`prototype:internal/store/store.go:L53-L77`) | `job`, `job_attempt`, `job_history` | Active and finished rows are in separate tables. UUID IDs. A foreign key to `repo`. More active states. |
| Partial unique index `jobs_pending_key` | `job_one_pending` | Kept. The key is the repository ID, not a lower-case name string. |
| Index `jobs_running_key` | `job_one_active` (unique) | Now unique. The prototype allowed two `running` rows after a stale recovery. |
| `Enqueue`: insert with `DO NOTHING`, then `UPDATE ... GREATEST`; results `queued`, `coalesced`, `rerun-scheduled` | Section 3.3.2 | One statement with `DO UPDATE` and `RETURNING old/new`. EE results `inserted`, `updated`, `unchanged`. Also `checkedBranches` union and the earlier `not_before`. |
| `Claim`: `UPDATE ... WHERE id = (SELECT ... NOT EXISTS running ... FOR UPDATE SKIP LOCKED)` | Section 3.3.5 | Plumbline keeps the core. New: the fence, the gates, the queue routing, the round-robin order and the attempt row. |
| `claimed_by` guard on finish and heartbeat | The epoch fence (Section 3.4.3) | The fence covers all leader writes. The task queue keeps the `claimed_by` guard. |
| `Heartbeat` and `RecoverStale` (stale after 5 minutes) | Removed | The leader watches the Pods. A new leader adopts them by label (Section 3.4.6). `last_alive` comes from stdout (U-14). |
| Move of the parked rerun to the back (`enqueued_at = now()`) | `order_at = now()` (Section 3.3.7) | A separate column keeps EE `addedAt`. |
| Requeue of a run that a shutdown stopped | Removed | A controller update does not stop jobs (U-15). Only the retry rule of Section 3.3.8 requeues. |
| `Prune`: history after 30 days; `pending` rows after 7 days | Section 3.6 | History TTL 120 days (EE-103). No delete of old `pending` rows. An alert reports a queue without a pool ([Section 10.5](10-operations.md)). |
| Claim loop: poll each 2 s, local wake-up, no `LISTEN` | `LISTEN plumbline_jobs`, 5 s poll, local wake-up | ADR-004. The poll covers a `LISTEN` connection on a demoted primary, the prototype concern. |
| `finishWithRetry`: 5 attempts with back-off | Finalize (Section 3.3.7) | Kept. |
| In-flight claim counter for `Stop` and `OnIdle` | Dispatcher stop before the lease release | Kept as an idea. The leader stops claims, waits for a claim in flight and then releases the lease. |
| Worker slots | Caps of Section 4.9 | Removed. A Kata Pod needs no slot directory. |
| In-memory queue (`prototype:internal/queue`) | Removed | PostgreSQL is necessary (EE-091 not covered). |
| `QueueSnapshot`, `ListJobs`, `GetJob`, `RepoStatuses` | EE API queries ([Section 7.3](07-api-reporting-events.md)) | Replaced by the EE shapes. |

### 3.3.14 Release a claim

A release puts a `claimed` job back to `pending` without a history row (ADR-026). The controller uses it in two cases of the Pod or Secret create:

- The Kubernetes API refuses the object for the ResourceQuota. The gate `quota` then closes ([Section 4.9](04-discovery-scheduling.md)).
- The Kubernetes API does not answer: a timeout, a connection error, `429` or `5xx`. The gate `kube-api` closes after 3 failed calls in a row.

An admission denial or an invalid object is not a release. It gives `infra-failure`.

Before the release, the controller revokes the GitHub token and deletes the Valkey user and the Secret. Then it runs one fenced transaction. `$2` is the repository ID. `$3` is `true` for a release that the quota caused:

```sql
UPDATE plumbline.job
   SET state = 'pending', attempts = attempts - 1, claimed_at = NULL, claimed_epoch = NULL,
       pool = NULL, queue_at_dequeue = NULL, size_class = NULL, log_key = NULL, last_alive = NULL,
       not_before = CASE WHEN $3 THEN GREATEST(not_before, now() + interval '30 seconds')
                         ELSE not_before END
 WHERE id = $1 AND state = 'claimed'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job p
                    WHERE p.repo_id = $2 AND p.state = 'pending')
RETURNING attempts + 1 AS released_attempt;

-- $released_attempt: the value that the statement before returned.
DELETE FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = $released_attempt;
UPDATE plumbline.job_token SET revoked_at = now()
 WHERE job_id = $1 AND attempt = $released_attempt AND revoked_at IS NULL;
COMMIT;
```

- The row keeps its ID, its priority and its `order_at`. Thus, it keeps its place in the queue. The closed gate holds it until the gate opens.
- A release for the quota moves `not_before` 30 s ahead (initial). An entry with a size class larger than the class of its pool can get a refusal while the gate is open. The delay stops a loop of claim and release for that entry. A release for the API server keeps `not_before`.
- `attempts` goes down by one, so the release does not use the retry of Section 3.3.8. The statement deletes the `job_attempt` row, because the next claim uses the same attempt number.
- A `claimed` row has no values yet in the columns that the step "Secret and Pod created" writes (Section 3.3.6). Thus, the statement resets only the columns of the claim.
- If a follow-up entry exists, the `UPDATE` changes no row, or it fails with a unique violation of `job_one_pending`. The controller then rolls back and runs case B of Section 3.3.8 with the outcome `infra-failure`. The follow-up entry takes over, and its `attempts` value is 0. This is the only release that writes a history row. (Design decision.)

Sources: ADR-004, ADR-008, ADR-013, ADR-015, ADR-021, ADR-022, ADR-026, ADR-029, ADR-037, OD-1; ADR-039, ADR-040; P2 §3.3, §4.6, §4.8, §4.9; P1 §4.3, §4.5; P3 §4.4; r1 EE-044 to EE-049, EE-055, U-14, U-15, U-17, U-23, U-24; J §3.4; prototype:internal/store/store.go:L1-L360; prototype:internal/pgqueue/pgqueue.go:L1-L331; prototype:internal/store/store_test.go:L61-L404; prototype:docs/components/queue-and-persistence.md; https://www.postgresql.org/docs/18/sql-insert.html, https://www.postgresql.org/docs/18/sql-notify.html (accessed 2026-11-28).

## 3.4 Leader lease and fire records SQL

EE says only that each Server checks for a primary every 30 seconds (U-18). Plumbline uses a lease row in PostgreSQL with an epoch (ADR-005). Thus, a leader exists exactly when the queue store can take writes. A session advisory lock has no epoch, and a Kubernetes `Lease` lives in the etcd of the Raspberry Pi control plane (ADR-005).

### 3.4.1 Lease rows and timings

| Item | Value | Basis |
| --- | --- | --- |
| Lease rows | `controller`: dispatcher, schedulers, App Sync, retention and controller tasks. `events`: event publisher in `plumbline-api`. Migrations run before the lease (Section 3.7.2). | ADR-005, ADR-015 |
| Holder | `<pod name>/<16 random hex characters made at process start>` | Design decision: a restarted process is a new holder. |
| TTL | 15 s, initial | ADR-005 |
| Renewal interval | 5 s, initial | ADR-005 |
| Take attempt of a follower | Each 5 s, initial | Design decision |
| Local step-down | 10 s after the start of the last renewal that passed (TTL minus one interval) | Design decision |
| `lock_timeout` of a fenced transaction | 2 s, initial | Design decision |
| Failover time | TTL plus one take interval: 20 s. Target below 30 s. Not measured; M6 test. | ADR-005 |

```mermaid
flowchart TD
    start(["process start"]) --> mig["run migrations under the advisory lock"]
    mig --> follower["follower: try to take the lease each 5 s"]
    follower -->|"take passes, epoch plus 1"| leader["leader: renew each 5 s"]
    leader -->|"renew fails, or 10 s without a renewal"| down["stop all leader work"]
    down --> follower
    leader -->|"SIGTERM"| release["stop claims, release the lease, exit"]
```

### 3.4.2 Take, renew and release

```sql
-- Take: only if the lease expired. The epoch goes up by one.
UPDATE plumbline.leader_lease
   SET holder = $2, epoch = epoch + 1, acquired_at = now(), renewed_at = now(),
       expires_at = now() + make_interval(secs => $3)
 WHERE name = $1 AND expires_at <= now()
RETURNING new.epoch, old.expires_at AS previous_expiry;

-- Renew: same holder and epoch, and not expired.
UPDATE plumbline.leader_lease
   SET renewed_at = now(), expires_at = now() + make_interval(secs => $4)
 WHERE name = $1 AND holder = $2 AND epoch = $3 AND expires_at > now()
RETURNING expires_at;

-- Release at a graceful stop: the standby can take the lease at once.
UPDATE plumbline.leader_lease
   SET expires_at = now()
 WHERE name = $1 AND holder = $2 AND epoch = $3;
```

- A take that returns no row means that another replica holds the lease. The replica stays a follower.
- The take also returns the old `expires_at` as `previous_expiry` (PostgreSQL 18 `RETURNING old`, as in Section 3.3.2). It tells when the lease before ended. The start-up rule of Section 3.4.6 uses it.
- A renewal that returns no row means that the replica lost the lease. It stops all leader work immediately. It does not wait for the local step-down time.
- The replica measures the local step-down time with a monotonic clock from the send time of the renewal. Thus, a slow renewal answer makes the step-down earlier, not later.
- At a graceful stop, the leader stops new claims, waits for a claim in flight, and then releases the lease. A start in flight keeps its context for 5 s after the stop. After the lease check of Section 5.10.5 fails, it creates no object and releases the claim.

### 3.4.3 The fence

Each leader transaction starts with this statement:

```sql
BEGIN;
SET LOCAL lock_timeout = '2s';
SELECT 1
  FROM plumbline.leader_lease
 WHERE name = $1 AND holder = $2 AND epoch = $3 AND expires_at > now()
   FOR SHARE;
-- No row, or a lock timeout: ROLLBACK, then stop all leader work (ErrNotLeader).
```

- `FOR SHARE` blocks an `UPDATE` of the lease row until the commit (PostgreSQL row-level lock table). A take is such an `UPDATE`. Thus, a new leader cannot take the lease while an old leader commits a fenced write. The old write commits under the old epoch before the take, or the fence fails.
- A renewal also waits for the fenced transactions of its own leader. Thus, a fenced transaction must be short. The `lock_timeout` and the call timeouts of Section 3.3.12 limit it.
- The claim (Section 3.3.5) locks the job row, then the tenant row, then the org row. A fenced transaction that changes an org row and then purges pending jobs of that organization (App Sync, Section 4.3) locks those pending job rows first, in the order of their IDs. Thus, the claim and App Sync do not wait for each other. If PostgreSQL still ends an App Sync transaction with a deadlock (SQLSTATE `40P01`), App Sync runs the transaction one more time. (Design decision.)
- A new `FOR SHARE` lock does not wait behind a renewal that waits. (Inference from the PostgreSQL row-level lock rules.) Thus, a long chain of fenced transactions that overlap can delay a renewal. A job that prints fast can store many chunks in one second (Section 3.3.6). To limit the chain, at most 2 jobs store their chunks at the same time (initial). With 50 jobs that print random text without a pause, the slowest renewal took 0.4 s. Without this limit, it took 4.4 s (measured with PostgreSQL 18 on a machine with 4 CPUs and other load). (Design decision, ADR-040.) RISK-24 records this risk ([Section 13.6](13-testing-milestones.md)). The measurement MT-07 records the renewal time at 6 and at 50 active jobs ([Section 13.2](13-testing-milestones.md)). Not measured.
- If the lease row changed during the wait, PostgreSQL checks the `WHERE` condition again on the new version of the row (PostgreSQL Read Committed rules). Thus, a take, a renewal or a fence that waited cannot pass on an old view of the row.
- The fence covers each write of the leader: claim, state changes, stdout chunks, finalize, retry, fire records, App Sync, retention and controller tasks.

### 3.4.4 Scheduler fire records

The leader checks each scheduler each second (initial). For each scheduler with a cron value, it computes `p`. `p` is the newest fire time that is not after `now()`, in the time zone of the scheduler (U-04). If `p` is newer than the last fire that this process recorded, it runs one fenced transaction:

```sql
INSERT INTO plumbline.scheduler_fire (name, fire_at, epoch, replay)
VALUES ($1, $2, $3, $4)
ON CONFLICT (name, fire_at) DO NOTHING
RETURNING fire_at;
-- No row: another leader recorded this fire. Commit and do nothing more.
INSERT INTO plumbline.task (executor, type, action, reason, priority, payload, dedup_key)
VALUES ('controller', 'internal', 'schedule-fire', $1::text, 0,
        jsonb_build_object('scheduler', $1::text, 'fireAt', $2::timestamptz),
        $1::text || '@' || $2::timestamptz::text)
ON CONFLICT (dedup_key) WHERE state = 'pending' AND dedup_key IS NOT NULL DO NOTHING
RETURNING id;
-- No row: an open task with the same dedup_key waits and does the work. $5 is then NULL.
-- $5: the task ID that the statement before returned. $6: the next fire time (computed in Go).
UPDATE plumbline.scheduler_fire SET task_id = $5 WHERE name = $1 AND fire_at = $2;
UPDATE plumbline.scheduler_state
   SET next_fire_at = $6, updated_at = now()
 WHERE name = $1;
COMMIT;
-- The task of the fire sets last_scheduling = fire_at when it ends (Section 4.4.5 step 4, Section 4.4.8).
```

- Only the transaction that inserts the fire row enqueues work. Thus, a fire runs at most one time, also during a leader change (ADR-005).
- The `schedule-fire` task selects the repositories and enqueues them with the start spread ([Section 4.4](04-discovery-scheduling.md)). Each fire is thus a task (EE-032).
- `$4` (`replay`) is `true` if `now() - p` is longer than one renewal interval (initial 5 s). It marks a fire that a leader recorded late, for example after a leader change. This is the only rule for `replay`.
- A cleanup or repair task has a fixed `dedup_key` ([Section 4.10](04-discovery-scheduling.md)). If an open task with that key waits, the task insert adds no row, and `task_id` of the fire stays `NULL`.
- The cleanup and repair schedulers (`log-cleanup`, `history-cleanup`, `rollup-repair`, `remediate-scan`) use the same records. For them, the task insert uses the action and the executor of Section 3.6.4 and [Section 4.10](04-discovery-scheduling.md), not `schedule-fire`.

### 3.4.5 Missed fires

A new leader has no record of fires in its memory. Its first check of each scheduler thus tries the newest fire time `p`. These rules apply:

- If a row for `p` exists, the fire happened. The leader does nothing.
- If no row exists and `p` is after `scheduler_state.configured_at`, the leader records the fire. The rule of Section 3.4.4 sets `replay`: a fire that the leader records more than one renewal interval late has `replay = true`. This is the one replay of ADR-005: `p` is always younger than one interval of its cron.
- If `p` is before `configured_at`, the leader skips it. Thus, a new installation or a changed cron value gives no immediate run.
- The leader never replays a fire older than `p`. It logs older misses: they are the fires between `last_scheduling` and `p`.
- The retention keeps the newest row of each scheduler (Section 3.6.3). Without this row, a monthly ALL fire could run again after a leader change.

The controller writes `scheduler_state` from the configuration at each lease take. If `cron` or `time_zone` changed, it sets `configured_at = now()`.

```sql
INSERT INTO plumbline.scheduler_state (name, cron, time_zone)
VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE
   SET cron = EXCLUDED.cron, time_zone = EXCLUDED.time_zone,
       configured_at = CASE WHEN (scheduler_state.cron, scheduler_state.time_zone)
                                 IS DISTINCT FROM (EXCLUDED.cron, EXCLUDED.time_zone)
                            THEN now() ELSE scheduler_state.configured_at END,
       updated_at = now();
```

### 3.4.6 Start-up tasks and adoption

- "Start-up" means the first lease take of a process after its process start. This is a flag in process memory. The start-up tasks run only if no other holder's lease ended less than one TTL before the take ([Section 4.2](04-discovery-scheduling.md)). This is true if `previous_expiry` of the take (Section 3.4.2) is older than `now()` minus the TTL. Thus, the start-up tasks of `sync.onStartup` and `sync.enqueueOnStartup` run at most one time for each process (EE-016, EE-019). A leader change in a fleet that runs does not start them.
- At each lease take, the new leader also writes the declared queues and assignments of the YAML file (ADR-016) and the tenant rows. This write does not depend on the configuration checksum.
- At each lease take, the leader adopts the active rows. It lists the Pods in `plumbline-jobs` by label and compares them with the active rows ([Section 5.10](05-execution.md)). A row without a Pod goes through the retry rule (Section 3.3.8). A `claimed` row whose Pod exists gets the `starting` write (Section 3.3.6). The controller deletes a job Pod without a row.
- The job adoption ignores the Pods of a configuration check (label `plumbline.h3x.cat/kind: validate`). The controller compares them with the `pool_check` rows in the state `running` ([Section 5.16](05-execution.md)). It watches a Pod with such a row again, and it deletes a Pod without one (ADR-025).

### 3.4.7 The `events` lease

The event publisher of `plumbline-api` uses the row `events` with the same SQL. Its writes to `event_outbox.pending_sinks` and `job_log_chunk.raw_pending` run behind the fence with the lease name `events` (ADR-015). All other work of `plumbline-api` needs no lease (ADR-005, U-19): its tasks use `SKIP LOCKED`, and the inbox worker claims a delivery with an advisory lock (Section 3.3.11, ADR-040).

With `events.sinks: []`, a replica of `plumbline-api` takes the lease `events` once at start, runs the cleanup of the sinks that the configuration no longer has ([Section 7.9](07-api-reporting-events.md)), and releases the lease. Its `plumbline_leader{lease="events"}` value is then 0. The cleanup of each take changes only the rows and chunks that existed when the replica started. Thus a replica that still runs the old configuration during a rollout does not remove a new sink from the items of the writers of the new configuration, which start later. An item that a writer of the old configuration writes after the start of each new replica waits for a sink that no role serves. The retention deletes it after 7 days and does not count it as lost ([Section 3.6](03-data-model.md)). (Design decision, ADR-039.)

Sources: ADR-005, ADR-015, ADR-016, ADR-025, ADR-026, ADR-039, ADR-040; P2 §3.4, §4.2, §4.3; P1 §8.1; J §3.4; r1 EE-016, EE-019, EE-032, EE-086, EE-087, U-04, U-18, U-19; Section 13.2 (MT-07), Section 13.6 (RISK-24); https://www.postgresql.org/docs/18/explicit-locking.html, https://www.postgresql.org/docs/18/transaction-iso.html (accessed 2026-11-28).

## 3.5 Log stores and key layout

### 3.5.1 Log data of a job

| Data | Source | Writer | Store | Use |
| --- | --- | --- | --- | --- |
| stdout chunks | Container log at `info`, JSON, followed by the controller (ADR-023) | `plumbline-controller` | Always `job_log_chunk` in PostgreSQL | UI live view, EE raw event stream, log of a job without a debug log |
| Debug log | `LOG_FILE` of the CLI. `LOG_FILE_LEVEL` defaults to `debug` (`renovate/lib/logger/bunyan.ts:L56`). The wrapper uploads it ([Section 5.11](05-execution.md)). | `plumbline-api` (job API) | The log store of Section 3.5.2 | Log of record (EE-097) |
| Report | `reportType: file` of the CLI, uploaded by the wrapper | `plumbline-api` (job API) | Always `postgres` | Ingest ([Section 7.6](07-api-reporting-events.md)); kept for checks |

The controller removes the exact bytes of the credentials of the job from a chunk before it stores the chunk (ADR-023). The CLI redacts the secrets that it knows in the debug log (Renovate spec Section 5.10). Before the upload, the wrapper also replaces the exact secret values of the job in the debug log and in the report ([Section 5.3](05-execution.md)). Only the VM has these values. `plumbline-api` holds no tenant secret values. It redacts only by pattern ([Section 7.6](07-api-reporting-events.md)).

### 3.5.2 Store types (EE-098, EE-099)

The setting `logStore.type` (environment `PLUMBLINE_LOG_STORE`) selects the store of debug logs. Only `plumbline-api` writes, reads and deletes debug logs. No job VM gets store credentials (EE-099 note).

| Type | Settings | Writer rule | EE row |
| --- | --- | --- | --- |
| `postgres` (default) | None | zstd stream in parts of 256 KiB (initial) in `job_artifact_part` | Not in EE. Default because the cluster has no S3 store (ADR-003). |
| `s3` | `PLUMBLINE_LOG_HISTORY_S3` = `s3://<bucket>/<prefix>` (EE format); `PLUMBLINE_S3_FORCE_PATH_STYLE` (default `false`); `AWS_REGION`, `AWS_ENDPOINT_URL_S3`; the key files `PLUMBLINE_S3_ACCESS_KEY_ID_FILE` and `PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE`, only in `plumbline-api` | Plain text object at the key of Section 3.5.3. The bucket must exist. | EE-099: covered (M3) |
| `filesystem` | `PLUMBLINE_LOG_HISTORY_DIR` (default `/var/lib/plumbline/logs`) | Plain text file at the key of Section 3.5.3, under the directory | EE-098: partial |

- The variable names follow the rule "`MEND_RNV_<SUFFIX>` becomes `PLUMBLINE_<SUFFIX>`" (ADR-016). [Section 9.3](09-configuration.md) gives the full list.
- EE-098 is partial, because `plumbline-api` has two replicas (ADR-020). The `filesystem` type thus needs one replica or a ReadWriteMany volume. The binary cannot see the replica count. Thus the chart enforces the one-writer rule: its render fails for this type with more than one replica, unless `logStore.sharedVolume: true` states a ReadWriteMany volume ([Section 10.9](10-operations.md)). (Design decision, ADR-037.) With the type `filesystem`, `plumbline-api` checks at start that it can write a file in `logStore.filesystem.dir`. Else the start stops with a clear error. Two writers on one directory stay safe, because each write goes to a temporary name first (Section 3.5.4).
- The type applies to new uploads. A change of the type does not move old logs. `job_artifact.store` records the store of each log. The read path uses that store, while its settings stay.
- Only `plumbline-api` holds a store and the S3 keys. It builds the `s3` store and reads the two key files whenever `logStore.s3.url` is set: for the type `s3` they are necessary, for the other types they are optional. Thus the API can still read and delete the old `s3` logs after a change of the type. `Open` and `Delete` find the object from the full address in `job_artifact.location`: its bucket and its prefix, with the same credentials. Thus the task `log-expire` also deletes the logs in an old bucket. (Design decision, ADR-037.)

These rules apply to the type `s3` (design decision, ADR-037):

- `logStore.s3.region` is necessary when `logStore.s3.endpoint` is empty. With an endpoint and without a region, the store signs with `us-east-1`. The store never asks S3 for the location of the bucket. Without an endpoint, the store sends its requests to `s3.<region>.amazonaws.com`. If the S3 client would send the requests of the region to another host (a China or ISO region, or a region that the client does not know), or the requests of an Amazon endpoint to a host other than that endpoint, the start stops with an error that names `logStore.s3.endpoint`. The operator then sets the endpoint of the region. (Design decision, ADR-037.) A request has one try; the wrapper retries a failed upload.
- The store uses the path style when `logStore.s3.forcePathStyle` is `true` or when the bucket name has a dot.
- Each segment of the prefix of `logStore.s3.url` matches `^[A-Za-z0-9._-]+$` and is not `.` or `..`. No segment is empty. A final `/` is removed. CHK-26 checks these rules and refuses the example key `minioadmin` ([Section 9.8](09-configuration.md)).
- The store uses only the two key files as static credentials. It never reads the AWS environment chain or an instance metadata service.
- At start, `plumbline-api` puts and deletes the object `<prefix>/.plumbline-probe`. Thus it tests the rights that the store uses. A refused right or a missing bucket stops the start with an error that names the bucket and never the keys. A network error, or an S3 answer with an HTTP status of 500 or more (for example `503 SlowDown`, or a `502` of a load balancer), is an S3 outage. If it stays after 3 tries in 30 s, it gives a warning, and the start continues, because an S3 outage must not stop the EE API. Any other answer stops the start. [Section 7.10](07-api-reporting-events.md) has no readiness check of the log store.
- An S3 error in a log line or an answer has only the S3 error code. It never has the message, the body or the keys of the request.

### 3.5.3 Key layout (EE-097, U-26, U-27)

The key has the EE layout `<org>/<repo>/<YYYYMMDD_HHmmss>_<logContext>.log` (EE-097, `renovate-ce-ee/docs/configuration-options.md:L356-L378`). Plumbline sets these parts:

| Part | Value | Rule |
| --- | --- | --- |
| `<org>/<repo>` | `repo.full_name`; for a nested GitLab group, all segments | Each segment matches `^[A-Za-z0-9._-]+$` and is not `.` or `..` (`CHECK` of `repo.full_name`). |
| `<YYYYMMDD_HHmmss>` | The claim time of the attempt, in UTC | EE uses local time. Plumbline uses UTC (U-27). |
| `<logContext>` | The job ID (UUID) | The wrapper sets `LOG_CONTEXT` to the job ID. The CLI uses this value as its log context (`renovate/lib/logger/index.ts:L22-L25`). EE uses a random string of 10 characters (`renovate-ce-ee/docs/configuration-options.md:L364-L365`). The job ID connects the log with the job row. (Design decision.) |

Full keys for each store:

| Store | `job_artifact.location` and address |
| --- | --- |
| `postgres` | `coderpunch/h3xinfra/20261128_103000_6f1c2e8a-6d3b-4c55-9a4e-1d2b3c4d5e6f.log` (a logical name) |
| `s3` | `s3://<bucket>/<prefix>/coderpunch/h3xinfra/20261128_103000_6f1c2e8a-6d3b-4c55-9a4e-1d2b3c4d5e6f.log` |
| `filesystem` | `<dir>/coderpunch/h3xinfra/20261128_103000_6f1c2e8a-6d3b-4c55-9a4e-1d2b3c4d5e6f.log` |

- The claim writes the store-independent part to `job.log_key` (Section 3.3.5). Thus, Plumbline knows the key before the Pod starts.
- A retry has a new claim time and thus a new key. All attempts of a job keep their own log.
- EE `JobReport.logLocation` and `LogsNotFound.logLocation` show the full address of the last attempt (OA:L2846-L2885).
- The same layout applies to the `s3` and `filesystem` stores, as U-26 asks. Thus, tools for the EE directory layout can read the files.

### 3.5.4 Write rules

All stores:

1. The job API checks the job token and the size cap of the upload ([Section 7.5](07-api-reporting-events.md)). The caps come from the T10 measurement.
2. `plumbline-api` inserts the `job_artifact` row with `state = 'writing'` and `expires_at` = now plus the log TTL.
3. It writes the data, and it computes the SHA-256 of the raw bytes and the sizes.
4. In one transaction, it sets `state = 'stored'`, `stored_at`, `sha256` and the sizes, and it sets `job_result.debug_log_present = true`.
5. If the upload is larger than the cap, it stores the first part, and it sets `truncated = true`. An upload that breaks at or before the cap is a failed upload.

Rules for each store:

| Store | Rule |
| --- | --- |
| `postgres` | Insert the parts and the final row state in one transaction. A failed upload leaves no parts. |
| `s3` | One `PutObject` for each log, with `Content-Length` and `Content-Type: text/plain; charset=utf-8`, without a multipart upload. The store reads the upload body two times: pass 1 computes the length, the cut at the cap and the SHA-256, and pass 2 sends the object. The spool of the job API gives the second pass. (Design decision, ADR-037.) The object becomes visible only after a complete upload. If the final database transaction fails, the object stays, and the cleanup of `writing` rows deletes it (Section 3.6.3). The send buffer of a connection to S3 has 256 KiB (initial), and the kernel uses up to two times this size ([Section 7.1](07-api-reporting-events.md)). Without a fixed size, an S3 endpoint that stops reading makes the buffer grow to about 4 MiB. (Design decision, ADR-040.) |
| `filesystem` | Write to `<key>.tmp-<random>`. Call `fsync`. Then rename the file to the key. Directories get mode `0750`, files `0640`. |

Each zstd stream that `plumbline-api` stores has a window of 1 MiB (initial): a debug log, a report and a repository cache (Section 3.2.10). The encoder, and later each reader, holds one window until the transfer ends, and a client can make a transfer slow. (Design decision, ADR-040.)

### 3.5.5 Read rules and expired logs

The log endpoints ([Section 7.3](07-api-reporting-events.md)) select the log of the last attempt in this order:

1. The `debug-log` artifact with `state = 'stored'`.
2. Else the stdout chunks of the attempt, in `seq` order, if chunks exist.
3. Else `404` with the EE schema `LogsNotFound` (`message`, `jobId`, `logLocation`; OA:L2846-L2856).

| Condition for `404` | `message` |
| --- | --- |
| `job_history.completed_at` is older than the log TTL, or the artifact has `state = 'deleted'` | `log expired` (U-27) |
| The job exists, but no log arrived and no chunks exist | `log not found` |

A download of a log holds at most 4 MiB (initial) in `plumbline-api`, for a log of each size and also when the client is slow (design decision, ADR-040):

- The reader of the stores `postgres` and of the stdout chunks holds one part of at most 256 KiB (initial) and one zstd window. It reads each part with its own statement, so a slow client holds no database connection. It reads a larger chunk in more than one part. Each chunk has its own zstd decoder: a decoder that comes to a chunk with a larger window holds two windows for a moment.
- The reader accepts a zstd window of up to 8 MiB (initial). A stream with a larger window is an error. Plumbline stores no log with a window above 1 MiB (Section 3.5.4).
- The `s3` client limits the bytes of an object that wait for the client of the download. Over HTTP/2, the receive window of a stream has 1 MiB (initial). Over HTTP/1.1, the protocol of AWS S3, the bytes wait in the receive buffer of the connection. This buffer has 1 MiB (initial), and the kernel uses up to two times this size ([Section 7.1](07-api-reporting-events.md)). Without a fixed size, the buffer grows while the client reads fast, up to a limit of the node, for example 32 MiB.

A lost connection to the database or to S3 is never the end of a log: the reader returns an error. Thus the ingest does not use the first part of a log as the full log ([Section 7.6](07-api-reporting-events.md)). (Design decision.)

Job rows live 120 days and logs live 30 days by default (EE-102, EE-103). Thus, a job list can show jobs without a log. The message `log expired` tells the user why (U-27).

### 3.5.6 Go interface

```go
package logstore

// Store keeps debug logs. Only plumbline-api uses it.
type Store interface {
	// Type returns "postgres", "s3" or "filesystem".
	Type() string
	// Location returns the full address of a key (Section 3.5.3).
	Location(key string) string
	// Put writes r at key. It returns the raw size, the stored size and the SHA-256.
	Put(ctx context.Context, artifactID int64, key string, r io.Reader, max int64) (PutResult, error)
	// Open returns the raw log. It returns ErrNotFound if the object does not exist.
	Open(ctx context.Context, artifactID int64, key string) (io.ReadCloser, error)
	// Delete deletes the object. A missing object is not an error.
	Delete(ctx context.Context, artifactID int64, key string) error
}
```

Sources: ADR-003, ADR-016, ADR-020, ADR-023, ADR-037, ADR-040; P2 §5.12; P1 §3.1; P3 §3.2; r1 EE-097 to EE-100, U-26, U-27; r3 §5.12, T10; Renovate spec Section 5.10, Section 6.14, Section 7.7; renovate-ce-ee/docs/configuration-options.md:L356-L395; OA (openapi-enterprise.yaml:L2846-L2885); renovate/lib/logger/index.ts:L22-L25; renovate/lib/logger/bunyan.ts:L56-L61.

## 3.6 Retention and cleanup

### 3.6.1 Settings

The names follow the EE suffix rule (ADR-016). The defaults are the EE defaults (EE-102, EE-103).

| Setting | Default | Values | EE source |
| --- | --- | --- | --- |
| `PLUMBLINE_DATABASE_HISTORY_TTL_DAYS` | `120` | Positive integer | `MEND_RNV_DATABASE_HISTORY_TTL_DAYS` (`renovate-ce-ee/docs/configuration-options.md:L392-L393`) |
| `PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON` | `0 0 * * *` | Cron expression | `MEND_RNV_DATABASE_HISTORY_CLEANUP_CRON` (L395) |
| `PLUMBLINE_LOG_HISTORY_TTL_DAYS` | `30` | Positive integer | `MEND_RNV_LOG_HISTORY_TTL_DAYS` (L385) |
| `PLUMBLINE_LOG_HISTORY_CLEANUP_CRON` | `0 0 * * *` | Cron expression or `off` | `MEND_RNV_LOG_HISTORY_CLEANUP_CRON` (L387; `off` since 15.7.0, Renovate spec Section 6.14) |

- Both crons use the time zone setting of the schedulers (U-04).
- EE documents `off` only for the log cleanup. Plumbline does the same.
- The YAML file has the same settings in the section `retention`: `jobLogDays`, `logCleanupCron`, `historyDays` and `historyCleanupCron` ([Section 9.2](09-configuration.md)).

### 3.6.2 Rules for each table and store

| Data | Rule | Default | Runner |
| --- | --- | --- | --- |
| `job_history`, `job_attempt`, `job_result`, `task_history` | Delete rows older than the history TTL (`completed_at`, `ended_at`, `received_at`) | 120 days (EE-103) | `history-cleanup`, controller |
| Debug logs (all stores) and report artifacts | Delete the data after the log TTL. Keep the `job_artifact` row with `state = 'deleted'` until the history TTL. | 30 days (EE-102); one TTL for all stores (U-26) | `log-cleanup`, task `log-expire`, `plumbline-api` |
| `job_artifact` rows with `state = 'writing'` | Delete the object and the row 1 hour after `created_at` (initial) | 1 hour | `log-expire`, `plumbline-api` |
| `job_artifact` rows with `state = 'deleted'` | Delete with the history TTL | 120 days | `history-cleanup`, controller |
| `job_log_chunk` | 2 days after the job end if the debug log arrived; else after the log TTL. A chunk with `raw_pending` stays until the 7-day bound of the raw stream ([Section 7.9](07-api-reporting-events.md)), also when the debug log arrived. | 2 days (P2 §3.5) or 30 days; 7 days with `raw_pending` | `history-cleanup`, controller |
| `job_token` | 1 day after `expires_at` (initial) | 1 day | `history-cleanup`, controller |
| `job_cancel` | Deleted at finalize; rows without a job after 1 day | 1 day | Finalize; `history-cleanup` |
| `webhook_inbox` | Delete rows with `received_at` older than 7 days | 7 days (P2 §3.5) | Inbox worker, `plumbline-api`, each hour (initial). The controller can read only `delivery_id` (Section 3.2.12). |
| `scheduler_fire` | Delete rows older than 7 days. Keep the newest row of each scheduler. | 7 days | `history-cleanup`, controller |
| `pool_check` | Keep the newest 10 rows of each pool. Never delete a row in the state `pending` or `running`, or the row of a checksum that a pool uses now. The configuration check runner deletes the rows of old checksums and of removed pools before this cleanup ([Section 5.16](05-execution.md)). | 10 rows (ADR-025) | `history-cleanup`, controller |
| `event_outbox` | Delete rows older than 7 days. Add each entry of `pending_sinks` that names a sink of the typed stream of the configuration to the counter of lost events of that sink. An entry of a sink that the configuration no longer has is an item that a writer of the old configuration wrote after the start of each replica of `plumbline-api` ([Section 7.9](07-api-reporting-events.md)); it is not counted. (Design decision, ADR-039.) | 7 days (ADR-015) | `history-cleanup`, controller |
| `job_log_chunk.raw_pending` | The publisher skips rows older than 7 days. In a fenced transaction, it sets `raw_pending` to `false` and adds them to the counter of lost events, `plumbline_events_dropped_total{stream="raw",sink="kafka"}` ([Section 10.4](10-operations.md)). A chunk that the publisher never reached, and that the cleanup deletes with `raw_pending`, counts in the counter of the controller with the same labels while the raw stream of the configuration is on. Thus each lost chunk counts once. (Design decision, ADR-039.) | 7 days | Event publisher, `plumbline-api` |
| `audit_log` | Delete rows older than 365 days | 365 days (P2 §3.5; owner choice) | `history-cleanup`, controller |
| `ui_session` | Not valid after `expires_at`. Delete daily. | Session lifetime 12 h (U-35) | Task `session-expire`, `plumbline-api` |
| `api_key` | A key that is not revoked and not expired stays. The revoke of the extension API keeps the row and sets `revoked_at`. The cleanup deletes a revoked or expired row 90 days after `revoked_at` or `expires_at`, the earlier of the two. | 90 days (initial, fixed in version 1) | Task `session-expire`, `plumbline-api` |
| `repo_cache` | Keep two generations. Delete all 30 days after the repository removal. | 2 generations; 30 days (P2 §3.5) | Upload (generations), `history-cleanup` (removal) |
| `package_usage`, `package_update_target` | Replaced at each indexed job. At the removal of a repository (U-30), App Sync deletes the rows (and, by cascade, the `package_update_target` rows) in batches of 1000 usages, each batch in its own short fenced transaction, right after the removal commits, until a batch deletes no row. Each App Sync run also deletes the remaining rows of repositories with `state = 'removed'`, in at most 100 batches of 1000 usages, so a failed run is repaired by a later one. A failed delete does not fail the App Sync run. Until then, the reads skip these rows, because they join only repositories that are not removed ([Section 7.7](07-api-reporting-events.md)). (Design decision, ADR-039.) | Not time-limited | Ingest; App Sync |
| `repo_report`, `pull_request` | Kept while the `repo` row exists | Not time-limited | Cascade |
| `repo` rows with `state = 'removed'`, and `org` rows with `removed_at` | Delete after the history TTL from `removed_at`. A row stays while a history row, a job row or a repository row of an organization refers to it. | 120 days (P1 §3.5) | `history-cleanup`, controller |
| `rate_limit_snapshot`, `org_aggregate` | Kept while the organization exists | Not time-limited | Cascade |
| `remediate_advisory_seen` | The scan deletes rows with `seen_at` older than the lookback plus 1 day (Section 3.2.15) | 48 hours (the lookback of 24 h, a release constant, plus 1 day) | Task `remediate-scan`, `plumbline-api` |
| `platform`, `tenant`, `worker_queue`, `queue_assignment`, `leader_lease`, `scheduler_state`, `remediate_ecosystem`, `schema_migrations` | Not time-limited | Not applicable | Not applicable |
| `depot-kv` keys | Renovate TTLs and `allkeys-lru` (ADR-009) | Not applicable | Valkey |
| `depot-http` disk | TTL classes of [Section 6.5](06-depot.md) | Not applicable | `depot-http` |
| Job Pod and Secret | Deleted at the job end ([Section 5.10](05-execution.md)) | Not applicable | Controller |

NOTE: `plumbline_controller` cannot read `ui_session` or `api_key`. The `history-cleanup` task thus inserts an `api` task `session-expire` for the session delete and the API key delete. A session is never valid after `expires_at`, also before the delete. The same applies to a revoked or expired API key. The audit log keeps the record of a deleted key for its 365 days.

### 3.6.3 Cleanup SQL

The runner deletes in batches of 1000 rows (initial). Each batch is one fenced transaction for the controller. It repeats a statement until a batch deletes no row.

```sql
-- History (one statement for each table; job_attempt uses ended_at, job_result received_at).
DELETE FROM plumbline.job_history
 WHERE id IN (SELECT id FROM plumbline.job_history
               WHERE completed_at < now() - make_interval(days => $1)
               ORDER BY completed_at LIMIT 1000);

-- stdout chunks: 2 days after the end if a debug log exists, else after the log TTL.
-- A chunk with raw_pending stays until the 7-day bound of the raw stream (Section 7.9).
-- deleted is the number of rows of the batch: the runner repeats the statement until it is 0.
-- lost adds to plumbline_events_dropped_total{stream="raw",sink="kafka"} while the raw stream
-- of the configuration is on (Section 3.6.2, ADR-039).
WITH gone AS (
    DELETE FROM plumbline.job_log_chunk
     WHERE chunk_id IN (
           SELECT k.chunk_id
             FROM plumbline.job_log_chunk k
             LEFT JOIN plumbline.job_result r ON r.job_id = k.job_id AND r.attempt = k.attempt
            WHERE k.last_time < now() - CASE WHEN coalesce(r.debug_log_present, false)
                                             THEN interval '2 days'
                                             ELSE make_interval(days => $2) END
              AND (NOT k.raw_pending OR k.last_time < now() - interval '7 days')
              AND NOT EXISTS (SELECT 1 FROM plumbline.job j WHERE j.id = k.job_id)
            LIMIT 1000)
    RETURNING raw_pending
)
SELECT count(*) AS deleted, count(*) FILTER (WHERE raw_pending) AS lost FROM gone;

-- Fire records: keep the newest row of each scheduler.
DELETE FROM plumbline.scheduler_fire f
 WHERE f.inserted_at < now() - interval '7 days'
   AND f.fire_at < (SELECT max(g.fire_at) FROM plumbline.scheduler_fire g WHERE g.name = f.name);

-- Configuration checks: keep the newest 10 rows of each pool (Section 5.16).
-- $3: the checksums that the pools use now. Their rows stay.
DELETE FROM plumbline.pool_check c
 WHERE c.state NOT IN ('pending', 'running')
   AND NOT (c.config_checksum = ANY ($3::text[]))
   AND (c.pool, c.config_checksum) IN (
       SELECT x.pool, x.config_checksum
         FROM (SELECT pool, config_checksum,
                      row_number() OVER (PARTITION BY pool
                                         ORDER BY created_at DESC, config_checksum) AS n
                 FROM plumbline.pool_check) x
        WHERE x.n > 10);

-- Outbox: delete, and return the pending_sinks of each deleted row (lost events, Section 3.6.2).
-- Each result row is one deleted row, also a delivered row with pending_sinks '{}'. Thus the
-- runner sees the number of the deleted rows. For each entry that names a sink of the typed stream
-- of the configuration, it adds 1 to plumbline_events_dropped_total{stream="typed",sink="<entry>"}.
-- It does not count an entry of a sink that the configuration no longer has (ADR-039).
WITH gone AS (
    DELETE FROM plumbline.event_outbox
     WHERE id IN (SELECT id FROM plumbline.event_outbox
                   WHERE created_at < now() - interval '7 days' ORDER BY id LIMIT 1000)
    RETURNING pending_sinks
)
SELECT pending_sinks FROM gone;

-- Removed repositories: history first, then caches, then the repository rows.
-- repo_cache: $1 = retention.removedRepoCacheDays (initial 30).
DELETE FROM plumbline.repo_cache
 WHERE repo_id IN (SELECT id FROM plumbline.repo
                    WHERE state = 'removed' AND removed_at < now() - make_interval(days => $1));
DELETE FROM plumbline.repo r
 WHERE r.state = 'removed' AND r.removed_at < now() - make_interval(days => $1)
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_history h WHERE h.repo_id = r.id)
   AND NOT EXISTS (SELECT 1 FROM plumbline.job j WHERE j.repo_id = r.id);
DELETE FROM plumbline.org o
 WHERE o.removed_at < now() - make_interval(days => $1)
   AND NOT EXISTS (SELECT 1 FROM plumbline.repo r WHERE r.org_id = o.id)
   AND NOT EXISTS (SELECT 1 FROM plumbline.task t WHERE t.org_id = o.id);
```

The cleanup of `pool_check` never deletes the row of a checksum that a pool uses now. Thus, the gate `config-check` does not lose its row. (Design decision.)

The inbox worker of `plumbline-api` deletes old inbox rows in batches of 1000 (initial), each hour:

```sql
DELETE FROM plumbline.webhook_inbox
 WHERE delivery_id IN (SELECT delivery_id FROM plumbline.webhook_inbox
                        WHERE received_at < now() - interval '7 days'
                        ORDER BY received_at LIMIT 1000);
```

The `session-expire` task of `plumbline-api` deletes the expired sessions and the old API key rows. `LEAST` ignores a `NULL` value of `revoked_at`:

```sql
DELETE FROM plumbline.ui_session WHERE expires_at < now();
DELETE FROM plumbline.api_key
 WHERE LEAST(revoked_at, expires_at) < now() - interval '90 days';
```

The `log-expire` task of `plumbline-api`:

```sql
SELECT id, store, location
  FROM plumbline.job_artifact
 WHERE (state = 'stored'  AND expires_at < now())
    OR (state = 'writing' AND created_at < now() - interval '1 hour')
 ORDER BY id
 LIMIT 100
   FOR UPDATE SKIP LOCKED;
-- For each row: Store.Delete (S3 DeleteObject or file delete; a missing object is not an error).
DELETE FROM plumbline.job_artifact_part WHERE artifact_id = $1;
UPDATE plumbline.job_artifact SET state = 'deleted', deleted_at = now() WHERE id = $1;
COMMIT;
```

The task deletes each object through the `job_artifact` row. Thus, it needs no list of the bucket, and the S3 cleanup works also without a bucket lifecycle rule (U-26). The owner can add a lifecycle rule as a second guard. It must be longer than the log TTL.

### 3.6.4 Runners and order

| Scheduler | Fires | Executor | Tasks |
| --- | --- | --- | --- |
| `history-cleanup` | `PLUMBLINE_DATABASE_HISTORY_CLEANUP_CRON` | Controller (leader) | Task `retention` (I-07): all controller rows of Section 3.6.2, in the order of Section 3.6.3. Then it adds the `api` task `session-expire`, which deletes the expired sessions and the old API key rows. |
| None | Each hour (initial) | Inbox worker of `plumbline-api` | The inbox delete of Section 3.6.3. It has no task row, as the `inbox-map` work ([Section 4.10](04-discovery-scheduling.md)). |
| `log-cleanup` | `PLUMBLINE_LOG_HISTORY_CLEANUP_CRON` | Controller records the fire; `plumbline-api` runs the work | Task `log-expire` (executor `api`) |
| `rollup-repair` | `20 * * * *` (U-49) | Controller (leader) | Task `rollup-repair` (I-07). One SQL statement for each organization recomputes `org_aggregate` from `repo`, `repo_report` and `pull_request` ([Section 7.6](07-api-reporting-events.md)). Each organization has its own fenced transaction. The task covers each `org` row, also a removed organization until the retention deletes its row (ADR-037). The controller process does not decode the JSON. |

The leader runs all schedulers (U-19). The cleanup never uses `TRUNCATE` and never deletes a `pending` or active job row.

Sources: ADR-005, ADR-009, ADR-013, ADR-015, ADR-016, ADR-023, ADR-025, ADR-037; ADR-039; P2 §3.5; P1 §3.5; P3 §3.4; r1 EE-102, EE-103, U-19, U-26, U-27, U-30, U-35, U-49; Renovate spec Section 6.4, Section 6.14, Section 7.7; renovate-ce-ee/docs/configuration-options.md:L385-L395; prototype:internal/store/store.go:L341-L360.

## 3.7 Migrations, versions and upgrade order

The EE Server image contains Drizzle migration directories, but the sources do not document the method (EE-094, U-39). Plumbline defines the method here.

### 3.7.1 Files and the version table

- Migrations are SQL files in `internal/migrations/`, embedded in the binary. The name is `NNNN_<name>.sql`, with a 4-digit version, for example `0001_init.sql`.
- Migrations are forward-only. There are no down files.
- Each file starts with a header of two comment lines:

```sql
-- plumbline:min-binary-schema 1
-- plumbline:transaction on
```

- `min-binary-schema` is the oldest binary schema version that still works after this migration. The runner copies it into `schema_migrations.min_binary_schema`.
- `transaction off` marks a file with one statement that cannot run in a transaction block, for example `CREATE INDEX CONCURRENTLY`.
- The runner stores the SHA-256 of each file in `schema_migrations.checksum`.

### 3.7.2 Runner steps

Each `plumbline-controller` replica runs these steps at start, before it competes for the lease. The command `plumbline migrate` runs the same steps by hand. It applies the connection rules of CHK-17 first: `PGPASSWORD` stops it, and `PGSSLMODE` must be `verify-full` or `verify-ca`, except with `PLUMBLINE_DEV_MODE=true`.

1. Open one connection as `plumbline_migrate`, outside the pool.
2. Run `SELECT pg_advisory_lock(8100978942395902311)`. The key is the ASCII text `plumbmig`. The other replica waits here.
3. Create the schema `plumbline` and the table `schema_migrations` if they do not exist.
4. Read the applied versions. Compare the checksum of each applied file with the embedded file. A difference stops the start.
5. If the database has a version that the binary does not know, apply nothing. Go to step 7.
6. Apply each new file in version order. A file with `transaction on` runs as `BEGIN`, the file, the `INSERT` into `schema_migrations`, `COMMIT`. A file with `transaction off` runs alone, then the `INSERT`.
7. Release the lock with `SELECT pg_advisory_unlock(8100978942395902311)`.
8. Close the connection. The end of the session also releases the lock.
9. Do the compatibility check of Section 3.7.3.

- The lock lives only for the migration step (U-39). It is a session lock, because one migration step can have more than one transaction. The PostgreSQL documentation states that a session lock "is held until explicitly released or the session ends".
- The second replica finds no new file after it gets the lock.
- `plumbline-api` and `plumbline-webhook` never migrate. They wait, with `/readyz` false, until the schema is new enough.

### 3.7.3 Schema compatibility

Each binary has two constants: `schemaVersion`, the newest file that it embeds, and `requiredSchema`.

| Role | `requiredSchema` |
| --- | --- |
| `plumbline-controller` | Its `schemaVersion`. It applies the files itself. |
| `plumbline-api`, `plumbline-webhook` | At most the `schemaVersion` of the release before, and at least 1. A feature that needs a newer table stays off until the database has it. The role checks the version at start and each 60 s (initial). |

A binary starts only if both conditions are true:

- `max(version)` of `schema_migrations` is equal to or larger than `requiredSchema`. Thus, a binary refuses an older schema (U-39).
- `max(min_binary_schema)` of `schema_migrations` is equal to or smaller than the `schemaVersion` of the binary. Thus, an old binary starts on a newer schema only if all newer migrations allow it.

`/readyz` is true only while both conditions are true (U-44).

### 3.7.4 Expand and contract rules

Each migration must work with the binaries of the release before (`min-binary-schema` is at most the version before). A destructive step waits for a later release.

| Change | Release N (expand) | Release N+1 or later (contract) |
| --- | --- | --- |
| New table or index | Create it. Use a `transaction off` file with `CREATE INDEX CONCURRENTLY` for a large table. | None |
| New column | Nullable, or with a constant default. The old binary does not write it. | Set `NOT NULL` after a backfill, if necessary. |
| Remove a column | Stop all reads and writes in the code. | Remove the column (`DROP COLUMN`) one release later. |
| Rename a column | Add the new column. The code writes both and reads the new one. Backfill. | Remove the old column (`DROP COLUMN`). |
| New value in a `CHECK` list | Add it. Old binaries never write it. | None |
| Remove a value from a `CHECK` list | Stop all writes of the value. Change the old rows. | Remove the value. |
| Change of a unique index | Create the new index next to the old one. | Remove the old index (`DROP INDEX`). |

A migration must not contain these statements:

- `TRUNCATE`.
- A `DELETE` of user data.
- A `DROP` of a table or a column that a supported binary reads.
- A rewrite of a large table under an `ACCESS EXCLUSIVE` lock, unless the release notes give a warning.

### 3.7.5 Upgrade order

ADR-020 sets this order on h3xinfra:

1. Make sure that the last daily backup completed ([Section 10.8](10-operations.md)).
2. Deploy Terraform layer `35-plumbline`. The new controller applies the migrations at start.
3. Wait until the new controller is ready.
4. Deploy the Argo CD application `apps/plumbline`: `plumbline-api`, `plumbline-webhook` and `depot-http`.

- If step 4 comes first by mistake, the new API runs on the old schema, because its `requiredSchema` is at most one release back.
- If the old controller is still the leader during step 2, it works on the new schema because of the expand rule.
- A Plumbline update that skips a release must deploy each release in turn, unless the release notes allow the skip.
- Between step 2 and step 4, the new controller can create a task of an action that the old `plumbline-api` does not know, for example `remediate-scan` (cron or `security_advisory` webhook, Section 4.11) on the update to the M5 release. An old API replica claims it, has no handler, and fails it as a retryable error. After 3 attempts the task moves to `task_history` with the result `failed` (Section 4.10.3), and `plumbline_tasks_total{result="failed"}` counts it. This is harmless. The task wrote no watermark, so the next scan reads the advisories that the lost run would have read (Section 4.11.3). `PlumblineRemediateScanFailed` does not fire, because the old API does not count `plumbline_remediate_scans_total`.

### 3.7.6 Downgrade

There is no down migration. To go back:

1. Stop all Plumbline roles.
2. Restore the backup from before the upgrade (Section 3.8.3 and [Section 10.8](10-operations.md)).
3. Deploy the old release.

The restore loses the changes after the backup. A binary of the old release can also run on the new schema if `min_binary_schema` allows it. Then a restore is not necessary.

### 3.7.7 Change from the prototype

| Prototype | Plumbline |
| --- | --- |
| `EnsureSchema` applies `IF NOT EXISTS` DDL at each start of each Pod (`prototype:internal/store/store.go:L115-L138`) | Versioned, forward-only files with checksums |
| `pg_advisory_xact_lock(0x72656e6f76617465)` ("renovate") in one transaction | `pg_advisory_lock` with the key `plumbmig` on one session. Each file has its own transaction. The new key removes the brand word. |
| A schema change recreates the database. The prototype declares the database disposable (`prototype:docs/components/queue-and-persistence.md`, "The jobs table"). | Not allowed. History, logs and assignments are data (Section 3.8.4). |
| Each replica of each role applies the schema | Only the controller applies it |

### 3.7.8 Test helper

Plumbline ports `prototype:internal/dbtest/dbtest.go` with these changes:

| Prototype | Plumbline |
| --- | --- |
| `New(t)` creates `renovate_test_<12 hex>` and drops it with `DROP DATABASE ... WITH (FORCE)` at cleanup | Name `plumbline_test_<12 hex>`. `New(t)` makes one new database for each test in one disposable PostgreSQL instance, and it runs all migrations. The four roles have their real names, without a suffix, because migration `0001` names them in its grants. The helper creates them one time for the instance, if they do not exist. |
| Variable `TEST_DATABASE_URL`. The tests skip if the variable is absent (`prototype:internal/dbtest/dbtest.go:L25-L27`). | Variable `PLUMBLINE_TEST_DATABASE_URL`, a test setting only. [Section 9.3](09-configuration.md) defines it, and the Plumbline roles ignore it. In CI, the tests fail if the variable is absent. Local runs skip. |
| `Conn(t, url)` for fixtures | Kept. Also `ConnAs(t, url, role)` to test the grants and the row-level security. |

The prototype tests are the start of the queue test set. [Section 13.1](13-testing-milestones.md) gives the test IDs (Section 13.1.4):

| Prototype test | Plumbline test | ID |
| --- | --- | --- |
| `TestEnsureSchemaIsIdempotentAndConcurrent` | Two runners at the same time; checksum mismatch stops the start | IT-01 |
| `TestEnqueueClassification` | `inserted`, `updated`, `unchanged`; `checkedBranches` union; earlier `not_before` | IT-04 |
| `TestClaimParkingAndOrder`, `TestCrossReplicaExclusivityAndRerun` | Follow-up waits; claim order of U-23 | IT-04 |
| `TestFinishIsGuarded` | A write with an old epoch fails | IT-05 |
| `TestParkedRerunGoesToBackOfQueue` | `order_at` of the follow-up | IT-04 |
| `TestPriorityClaimOrderAndEscalation`, `TestRequeueEscalatesParkedBatchRow` | Merge rules and retry case B | IT-04 |
| `TestPrune` | Retention of Section 3.6 | IT-18 |
| `TestRecoverStaleRequeuesManagedJobs`, `TestHeartbeatCountsOwnedRows` | Removed (no heartbeat). New: adoption at the lease take. | IT-05, KT-01 |
| `TestStopWaitsForInFlightClaim` | The leader releases the lease only after a claim in flight | IT-05 |

Sources: ADR-005, ADR-013, ADR-020, OD-1; ADR-039; Section 4.10.3, Section 4.11.3; P2 §3.6; P1 §3.4, §10.5; P3 §3.2; r1 EE-094, U-39, U-44; Renovate spec Section 6.4, Section 7.7; prototype:internal/store/store.go:L47-L138; prototype:internal/dbtest/dbtest.go:L1-L83; prototype:internal/store/store_test.go:L61-L404; prototype:internal/pgqueue/pgqueue_test.go:L70-L327; https://www.postgresql.org/docs/18/explicit-locking.html (accessed 2026-11-28).

## 3.8 Backup, restore test and data-safety rules

### 3.8.1 Backup

- `plumbline-pg` has two instances (ADR-003). Replication gives availability, not a backup.
- The daily logical backup of layer `30-postgres-backup` runs at 01:30 UTC (schedule `30 1 * * *`, `terraform/layers/30-postgres-backup/backup.json:L8`). It uses `pg_dump --format=custom` (`terraform/layers/30-postgres-backup/files/backup.py:L321-L322`). It is not a point-in-time backup. The README of the layer states that a restore can lose almost one day of changes (`terraform/layers/30-postgres-backup/README.md:L49-L50`).
- The dump runs as the user `postgres` (backup.py:L321), a superuser. Superusers are not subject to row-level security. Thus, the policies of Section 3.2.12 do not hide rows from the dump.
- Today the job accepts exactly two databases, Keycloak and OpenWebUI (`terraform/layers/30-postgres-backup/files/backup.py:L367-L368`). It also requires the Pod list `<cluster>-1`, `<cluster>-2` and `<cluster>-3` for each target, thus three CNPG instances (backup.py:L372). `plumbline-pg` has two instances. Thus, layer 30 must change both checks to add `plumbline` ([Section 12.7](12-h3xinfra-deployment.md)).
- The dump of `plumbline` uses `--exclude-table-data` for `plumbline.job_log_chunk`, `plumbline.job_artifact_part` and `plumbline.repo_cache` (P1 §10.5). The option keeps the table definitions but not their rows (PostgreSQL pg_dump documentation). These tables hold large data that Plumbline can lose: logs and caches.
- The owner can include these tables. Then the backup is larger. No source gives the size (not measured, Section 3.9).

### 3.8.2 Loss without a backup

| Data | Effect of a loss | Recovery |
| --- | --- | --- |
| Organizations and repositories | Lost | App Sync rebuilds them. `status` starts as `new`, so HOT selects all repositories (U-07). |
| Queue entries | Lost | The next scheduler fires enqueue all repositories again. |
| Active jobs | The Pods run on. Plumbline loses the rows. | The new leader deletes Pods without a row (Section 3.4.6). |
| Job history, task history, attempts | Lost | None |
| Debug logs of the `postgres` store, stdout chunks | Lost | None. Debug logs of the `s3` or `filesystem` store stay. |
| Reports, aggregates, pull requests, package index | Lost | The next run of each repository writes them again. |
| Repository caches | Lost | The next run starts cold. It costs more GitHub requests one time (r2 §6.e). |
| API-managed worker queues and assignments | Lost | Declared ones come back from the YAML file. Others: none. |
| API keys, sessions, audit log | Lost | Admins make new keys. Users sign in again. |
| Results of the configuration checks | Lost | The controller runs the check of each pool again at its start ([Section 5.16](05-execution.md)). |

### 3.8.3 Restore procedure and restore test

[Section 10.8](10-operations.md) gives the one restore procedure. It starts with this step:

1. Set `PLUMBLINE_DISPATCH_ENABLED=false`, and scale `plumbline-controller` to 0. This variable has no YAML key ([Section 9.3](09-configuration.md)).

For the steps after it, obey Section 10.8. They make the new database with its login roles. They restore the dump with `pg_restore` as `plumbline_migrate`. Then they connect the roles and the backup target and start the controller. This section adds only the data rules of a restore:

- After the `pg_restore` and before the controller starts, mark the logs that the dump did not contain as deleted. Run this statement as `plumbline_migrate`. Section 10.8 has the same statement in its restore order:

```sql
UPDATE plumbline.job_artifact a
   SET state = 'deleted', deleted_at = now()
 WHERE a.store = 'postgres' AND a.state = 'stored'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_artifact_part p WHERE p.artifact_id = a.id);
```

- The controller starts with dispatch off. It checks the schema, adopts or deletes Pods and runs App Sync.
- Before dispatch goes on, check the row counts of `repo`, `job`, `job_history` and `worker_queue` against the source.

The active rows of the restored dump have no Pods. The adoption step sends them through the retry rule (Section 3.3.8).

Run the restore test in M6. After M6, run it each quarter (target). The test runs the `pg_restore`, the statement of this section, a controller start with dispatch off and the count check. It uses a scratch database in a test namespace. The test passes if the controller starts, the schema check passes, and the counts agree. [Section 13.2](13-testing-milestones.md) gives the test IDs: ET-16 for this test on h3xinfra, and IT-27 for the restore drill in CI. The layer 30 README states that a scheduled run does not prove a restore (README.md:L74-L78). Thus, this test is necessary.

### 3.8.4 Data-safety rules

These rules follow the owner preference "data safety first" (context.md):

1. Plumbline never replaces a stored repository cache with an empty, failed or partial upload (r2 §7.6). The wrapper uploads the cache only after exit code 0 or a `Repository finished` line (ADR-006, [Section 5.3](05-execution.md)). The job API stores an upload only if all these conditions are true:
   - The body is not empty, and its JSON parse passes.
   - The SHA-256 of the body matches the value that the wrapper sent.
   - The token belongs to the active attempt of the repository.

   Then one transaction inserts generation N+1 and keeps only the newest two rows:

   ```sql
   WITH next AS (
       SELECT coalesce(max(generation), 0) + 1 AS g
         FROM plumbline.repo_cache WHERE repo_id = $1
   )
   INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
   SELECT $1::bigint, g, $2::bytea, $3::bigint, $4::bigint, $5::bytea, $6::uuid FROM next;
   DELETE FROM plumbline.repo_cache
    WHERE repo_id = $1
      AND generation NOT IN (SELECT generation FROM plumbline.repo_cache
                              WHERE repo_id = $1
                              ORDER BY generation DESC LIMIT 2);
   ```

   A roll back and a delete of the extension API ([Section 7.4](07-api-reporting-events.md)) first lock the `repo` row with `SELECT ... FOR UPDATE`. The insert of an upload takes a `FOR KEY SHARE` lock on the same row through the foreign key. Thus a roll back or a delete and an upload of the same repository run one after the other. The upload rule "keep the newest two rows" stays correct after a roll back that removed the newest generation. (Design decision, ADR-036.)

2. Only the active job of a repository can write its cache. The job token names one job, one attempt and one repository. Rule 2 of Section 3.3.1 allows one active job for each repository.
3. No migration deletes user data (Section 3.7.4). There is no "recreate the database" path, also not for a schema change.
4. Retention deletes in small batches and never touches `pending` or active job rows (Section 3.6.4).
5. A failed upload of a debug log keeps the stdout chunks for the full log TTL (Section 3.6.2).
6. The keys of two jobs or of two attempts are different, because the key contains the job ID and the claim time of the attempt. Thus the S3 and filesystem stores never overwrite the log of another job or another attempt. A second debug-log upload of the same attempt replaces the first one. (Design decision, ADR-037.)
7. Each table that holds secrets keeps only hashes or encrypted values: `job_token`, `api_key`, `ui_session`. The GitHub installation token is never in PostgreSQL (ADR-008).
8. One Plumbline instance uses one database (Section 3.1.1).

Sources: ADR-003, ADR-008, ADR-020, ADR-025, ADR-036, ADR-037; P1 §10.5; P2 §3.7; r2 §6.e, §7.6, §8.3; r1 U-07; Section 10.8; context.md (owner preferences); terraform/layers/30-postgres-backup/README.md:L49-L50, L74-L78; terraform/layers/30-postgres-backup/backup.json:L8; terraform/layers/30-postgres-backup/files/backup.py:L321-L322, L367-L368, L372; https://www.postgresql.org/docs/18/app-pgdump.html (accessed 2026-11-28).

## 3.9 Size: not measured; the measurement method

No source gives the database size for each repository (EE-092; Renovate spec Section 7.7). No source gives the sizes of one debug log, one report and one repository cache file (not measured, r3 T10). This section gives the size drivers and the method. It gives no size numbers.

### 3.9.1 Size drivers

| Symbol | Meaning | Source of the value |
| --- | --- | --- |
| R | Installed repositories | `count(*)` of `repo` |
| J | Finished jobs for each repository and day | `job_history` after 30 days |
| H, L | History TTL and log TTL in days | Settings (120 and 30 by default) |
| B_hist | Bytes of one history row with its attempt and result rows | Query of Section 3.9.2 |
| B_dbg | Stored bytes of one debug log (zstd in `postgres`) | T10; `job_artifact.size_bytes` |
| B_out | Stored bytes of the stdout chunks of one job | T10; `job_log_chunk` |
| B_cache | Stored bytes of one repository cache generation | `repo_cache.size_bytes` |
| U | Package usage rows for each repository | `package_usage` |

The main terms of the size are:

- History: R × J × H × B_hist.
- Debug logs of the `postgres` store: R × J × L × B_dbg.
- stdout chunks: R × J × 2 × B_out, plus the jobs without a debug log for L days.
- Repository caches: R × 2 × B_cache.
- Package index: R × U × the bytes of one usage row with its targets.

The design ceiling of P2 §8.2 is a target, not a measurement: 10,000 repositories and 1 million `package_usage` rows.

### 3.9.2 Measurement queries

Size of each table, with its indexes and TOAST data:

```sql
SELECT c.relname                              AS table_name,
       pg_total_relation_size(c.oid)          AS total_bytes,
       pg_relation_size(c.oid)                AS heap_bytes,
       pg_indexes_size(c.oid)                 AS index_bytes,
       c.reltuples::bigint                    AS rows_estimate
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'plumbline' AND c.relkind = 'r'
 ORDER BY total_bytes DESC;
```

Bytes for each job and each repository (inputs B_dbg, B_out, B_cache):

```sql
SELECT kind,
       percentile_cont(0.5)  WITHIN GROUP (ORDER BY size_bytes)     AS p50_stored,
       percentile_cont(0.95) WITHIN GROUP (ORDER BY size_bytes)     AS p95_stored,
       percentile_cont(0.5)  WITHIN GROUP (ORDER BY raw_size_bytes) AS p50_raw
  FROM plumbline.job_artifact WHERE state = 'stored' GROUP BY kind;

SELECT percentile_cont(0.5)  WITHIN GROUP (ORDER BY b) AS p50,
       percentile_cont(0.95) WITHIN GROUP (ORDER BY b) AS p95
  FROM (SELECT job_id, attempt, sum(length(data)) AS b
          FROM plumbline.job_log_chunk GROUP BY job_id, attempt) s;

SELECT percentile_cont(0.5)  WITHIN GROUP (ORDER BY size_bytes) AS p50,
       max(size_bytes)                                         AS max
  FROM plumbline.repo_cache;
```

The controller exports the total bytes of each table as a gauge each 10 minutes (initial). [Section 10.4](10-operations.md) names the metric.

### 3.9.3 When to measure

| Time | Measurement | Use |
| --- | --- | --- |
| M0 | T10 with the real CLI on one repository: bytes of stdout, of the debug log and of the report ([Section 13.2](13-testing-milestones.md)) | The upload caps of the job API ([Section 7.5](07-api-reporting-events.md)) |
| M1 pilot | The queries of Section 3.9.2 after one week on one repository | The first PVC size of `plumbline-pg` ([Section 12.2](12-h3xinfra-deployment.md)) |
| 30 days after the cut-over | All queries, with the eight coderpunch repositories (EE-092 note) | The PVC size, the backup size, and the choice between the `postgres` and `s3` log stores |
| M5 | `searchUsages` time with the real index and a seeded index at the P2 target | The decision about a trigram index (Section 3.2.11) |

A measurement can show that the row deletes of the history tables are too slow. Then a later migration can partition `job_history`, `job_log_chunk` and `job_artifact_part` by month. P2 §8.2 proposes this. Version 1 has no partitions, because they add one more scheduled DDL step. (Design decision.)

Sources: P2 §3.8, §8.2; r1 EE-092; r3 T10; r2 §9; Renovate spec Section 7.7; https://www.postgresql.org/docs/18/functions-admin.html (accessed 2026-11-28).
