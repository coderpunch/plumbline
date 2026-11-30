-- plumbline:min-binary-schema 1
-- plumbline:transaction on
--
-- Migration 0001: the full schema of Spec 3.2 (Section 3.2.4 to Section 3.2.12),
-- copied verbatim from docs/specification/03-data-model.md in the order of the
-- specification. The migration runner creates the schema plumbline and the table
-- schema_migrations before this file (Spec 3.2.4 bootstrap DDL, Spec 3.7.2 step 3).
-- The four login roles exist before this file: Terraform layer 35-plumbline creates
-- them (Spec 3.2.2); the test helper internal/dbtest creates them for tests (Spec 3.7.8).
-- Forward-only: never edit this file after a release; its SHA-256 is stored (Spec 3.7.1).


-- ----------------------------------------------------------------------------
-- Spec 3.2.4 Inventory
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.5 Worker queues and assignments
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.6 Jobs
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.7 Tasks
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.8 Intake, leases and schedulers
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.9 Logs and artifacts
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.10 depot-state
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.11 Reporting, package index, security and events
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.12 Row-level security
-- ----------------------------------------------------------------------------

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

-- ----------------------------------------------------------------------------
-- Spec 3.2.12 Grants
-- ----------------------------------------------------------------------------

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
