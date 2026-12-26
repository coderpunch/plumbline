# 10. Operations: HA, scaling, observability, updates and backup

This section specifies how the owner runs Plumbline. It covers high availability (HA), scale and capacity, performance targets, metrics, alerts, logs, updates, backup and restore, images and the chart, and runbooks. It owns 24 EE parity rows and one undocumented EE behavior (U-19). Section 10.11 lists them.

All numbers in this section are one of these kinds:

- A fact with a source.
- A "target": a goal of the design. No measurement exists.
- An "initial" value: a start value to tune after a named test.
- "Not measured": no source gives the number. The text names the measurement.

The tests T1 to T14 are the tests of r3 §7. [Section 13.2](13-testing-milestones.md) gives the other test IDs.

## 10.1 High availability and the failure table

Plumbline keeps all durable control state in one PostgreSQL database, `plumbline-pg` (ADR-003). The three control-plane roles are replicas of one binary over that database (ADR-013). Only the controller leader does periodic work and dispatch (ADR-005). This design gives the EE features EE-085 to EE-089.

### 10.1.1 Replicas and the leader

| Component | Replicas | Mechanism | Effect of the loss of one replica |
| --- | --- | --- | --- |
| `plumbline-webhook` | 2 | Stateless. The Service sends each delivery to one ready replica. | None. The other replica answers. |
| `plumbline-api` | 2 | Stateless. Task workers claim rows with `FOR UPDATE SKIP LOCKED`. The inbox worker claims a delivery with an advisory lock ([Section 3.3.11](03-data-model.md)). The event publisher holds the lease row `events` (ADR-015). | None for requests. The `events` lease moves to the other replica after its TTL. |
| `plumbline-controller` | 2, one leader | Lease row `controller` with a holder, an epoch and an expiry (ADR-005). | The standby takes the lease and adopts the job Pods. |
| `depot-kv` | 1 | Valkey without persistence (ADR-009). | Fail open. See [Section 6.9](06-depot.md). |
| `depot-http` | 2 | Each replica has its own Longhorn volume (ADR-009). | None. The other replica answers. |
| `plumbline-pg` | 2 instances | CloudNativePG (CNPG) promotes the replica (ADR-003). | Writes stop until the promotion ends. |

No role has a PodDisruptionBudget, because one can block node drains and kured reboots (ADR-020, NFR-HA-005). Two replicas give the availability. [Section 12.4](12-h3xinfra-deployment.md) gives the placement.

EE elects a primary Server through the database and repeats the check every 30 seconds (EE-086). Plumbline replaces this with a lease row in PostgreSQL. [Section 3.4](03-data-model.md) gives the SQL. These rules apply (ADR-005, U-18):

1. The lease TTL is 15 s (`server.leaderLease.ttl`). The leader renews the lease each 5 s (`server.leaderLease.renewEvery`, [Section 9.2](09-configuration.md)). Both values are initial.
2. A standby tries to take the lease each 5 s.
3. A leader without a successful renewal for 10 s (initial) must stop all leader work. It then acts as a standby. Thus it stops before its lease expires.
4. Each leader write checks the holder and the epoch in the same transaction. A replica that lost the lease cannot commit leader work.
5. The holder value is the Pod name and a random value from the process start. A restarted process thus never reuses an old holder value.
6. The job Pod and the job Secret have the fixed name `plumbline-job-<jobId>` (ADR-006). A second create for one job gets `AlreadyExists` from Kubernetes. Thus two leaders cannot start two VMs for one job. (Inference from the fixed name.)
7. After a take, the new leader lists the job Pods by label and attaches to each Pod (U-14). It replays a missed cron fire one time if the fire is younger than one interval of that cron. Then it starts dispatch.
8. Start-up tasks (`sync.onStartup` and `sync.enqueueOnStartup`, the EE `MEND_RNV_SYNC_ON_STARTUP` and `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP`) run at the first lease take after a process start (EE-016, EE-019). They run only if no other replica held the lease in the last lease TTL. Thus a failover or a rolling update does not run them again. More than one replica is safe, and the EE caution for more than one Server does not apply (Renovate spec Section 7.6).

```mermaid
flowchart LR
  S["Standby"] -->|"take succeeds"| L["Leader"]
  L -->|"renew succeeds each 5 s"| L
  L -->|"no renewal for 10 s"| S
  L -->|"process stops"| X["Gone"]
  X -->|"lease expires after 15 s"| S2["Other replica takes the lease"]
```

Failover targets (no measurement exists; [Section 13](13-testing-milestones.md) gives the HA tests of milestone M6):

| Event | Target | How to measure |
| --- | --- | --- |
| The leader process stops | Dispatch starts again in less than 30 s (ADR-005) | Delete the leader Pod while jobs run. Measure the time from the delete to the next increase of `plumbline_dispatch_total`. |
| The node of the leader goes down | Dispatch starts again in less than 30 s | Stop the node in a test. Use the same metric. |
| CNPG promotes the replica | Intake and dispatch start again in less than 60 s after the promotion | No source gives the CNPG failover time. Measure the time from the CNPG switch to the first `accepted` delivery. |
| One API replica stops | No failed request except the requests in flight | Delete one API Pod under a load test. Count `5xx` in `plumbline_http_requests_total`. |
| One `depot-http` replica stops | No failed tool download except the downloads in flight | Delete one `depot-http` Pod while two jobs install tools. |
| A job Pod survives a controller restart | No job lost, no second VM | Restart both controller Pods while three jobs run. Check the job states and the Pod names. |

### 10.1.2 Failure table

| Failure | Effect | Plumbline behavior | Recovery | Alert |
| --- | --- | --- | --- | --- |
| One webhook or API replica stops | None | The Service uses the other replica. | Kubernetes restarts the Pod. | `KubePodNotReady` (chart rule) |
| Both webhook replicas stop, or the Gateway is down | GitHub deliveries fail. | No intake. Schedules continue. | App Sync lists the failed deliveries and asks GitHub to send them again (I-10, P1 §4.1). The next schedule fire covers the rest. | `PlumblineNoValidWebhook` |
| Both API replicas stop | No UI, no API, no job API. | The job wrapper retries its uploads with back-off until the upload deadline of [Section 5.3](05-execution.md) (300 s, or 20 s after SIGTERM). After 60 s without ingest, the controller maps the status from Kubernetes data and the exit code (ADR-013). | Kubernetes restarts the Pods. The stored repository cache of those jobs stays at the old copy (r2 §7.6). | `KubeDeploymentReplicasMismatch` (chart rule) |
| The controller leader stops | No dispatch and no fires for at most the lease TTL | The standby takes the lease (Section 10.1.1). | Automatic. | `PlumblineNoLeader` after 2 min |
| Both controller replicas stop | No dispatch, no fires, no token revoke | Job VMs continue until they end or reach their deadline. Their tokens expire within 1 h (ADR-008). | At start, the new leader adopts the Pods. It revokes the tokens of Pods that ended (r3 §5.13). | `PlumblineNoLeader` |
| The PostgreSQL primary fails | Writes fail until CNPG promotes the replica. | `/readyz` fails on all roles. Envoy Gateway then returns `503` to GitHub. The leader stops (rule 3). Job VMs continue. | CNPG promotes the replica. The roles connect again. | CNPG alerts of `22-monitoring` (Section 10.5) |
| Both PostgreSQL instances fail | As above, for longer | As above | Restore from the backup (Section 10.8). | CNPG alerts |
| The Kubernetes API or etcd is down | No new Pods | A Pod or Secret create that gets a timeout, a connection error, `429` or `5xx` releases the claim (ADR-026). The entry goes back to `pending` without a history row. If a follow-up entry exists, the release uses case B of the retry with the outcome `infra-failure` and writes a history row ([Section 5.1](05-execution.md)). After 3 failed calls in a row, the dispatch gate `kube-api` holds ([Section 4.9](04-discovery-scheduling.md)). The queue stays in PostgreSQL. Job Pods continue on their nodes. (Inference of r3 and P1 §8.1: a kubelet keeps its Pods while the API server is down.) | The gate opens after one good probe. The leader adopts the Pods after the recovery. | `KubeAPIServerQuorumLost` (`22-monitoring`); `PlumblineDispatchHeld` after 30 min |
| The ResourceQuota refuses a job Pod | The create gets `403` with the quota reason. | The controller releases the claim in the same way: no history row and no failure (ADR-026). The exception for a follow-up entry applies here also. The dispatch gate `quota` holds each entry whose size class does not fit the free quota (Section 4.9). A configuration check Pod that the quota or the API server refuses is not an `error`: its `pool_check` row stays `pending`, and the controller tries again every 30 s (initial), without a retry count (ADR-025). | Automatic when the quota status shows room. | `PlumblineDispatchHeld` after 30 min |
| An admission policy denies a job Pod, or the object is not valid (`422`) | The job does not start. | The controller revokes the token and deletes the Valkey user and the Secret. The outcome is `infra-failure` (ADR-026, [Section 5.1](05-execution.md)). | A denial is a Plumbline bug. Correct the Pod template or the policy. | `PlumblineJobPodCreateDenied` |
| The Pi-side switch link goes down | The controller runs on arm64 nodes ([Section 2.2](02-architecture.md)). It loses the API server and PostgreSQL. | No leader, no dispatch. Job VMs continue. | Automatic after the link comes back. | `PlumblineNoLeader` |
| A Kata node goes down | The node loses its job Pods. | Revoke, then re-queue one time with the old priority (`infra-failure`, ADR-022). The cluster cap drops by the per-node cap. | Automatic. | `PlumblineJobInfraFailuresRepeated` |
| A node drain (kured) | The job gets `SIGTERM`. kured gives each Pod 180 s (`drain_grace_period`), not the 30 s of the job Pod spec (`limits.jobTerminationGrace`). | The wrapper uploads a partial log and exits with 143. The outcome is `infra-failure`, and the job goes back to the queue with its old priority (U-15, [Section 5.10.3](05-execution.md)). A cordoned node leaves the cluster cap. | Automatic. | None |
| `depot-kv` is down or restarts | The package cache is empty or absent. | Fail open: jobs start without `RENOVATE_REDIS_URL`. The controller uses half of the tenant cap, at least 1 ([Section 6.9](06-depot.md)). After a restart, the cold-L1 rule applies (ADR-009). | The controller sees a new `run_id` and creates the ACL users of the active jobs again (Section 10.1.3). | `PlumblineDepotKvDown` |
| The memory of `depot-kv` is full | Valkey deletes old keys (`allkeys-lru`). | Lower L1 hit ratio. Jobs continue. | Raise `maxmemory` and the memory limit after a measurement. | `PlumblineDepotKvEvictions` |
| A job floods `depot-kv` with large commands or many connections | Other jobs get slower answers and fewer hits. | `depot-kv` stays up: it closes the connections with the largest buffers and refuses connections above its limit ([Section 6.2](06-depot.md), ADR-040). A job that starts without a free connection runs with the file cache. | Automatic when the job ends. Section 10.10.10. | `PlumblineDepotKvClientsClosed` |
| Both `depot-http` replicas are down | Tool and OSV downloads fail. | Fail closed. The gate `depot-http` closes only when all replicas fail 3 `/readyz` checks in a row (ADR-009, ADR-027). | Kubernetes restarts the Pods. | `PlumblineDepotHttpDown` |
| One upstream of `depot-http` fails | Tool installs or OSV downloads from that host fail. | Stale entries inside `stale-if-error`, else `502` or `504` to the client (Section 6.9). | Wait for the upstream, or remove the host from the allowlist. | `PlumblineDepotUpstreamErrors` |
| GitHub API errors | Token mint fails. | `access-token-error`, one retry after 60 s (ADR-022, [Section 5.10.2](05-execution.md)). | Automatic. | `PlumblineJobFailureRatioHigh` |
| GitHub API errors on RBAC calls | Platform-token callers get no answer. | `429` (also a rate-limit `403`), `5xx` or a timeout gives `503` `rbac-unavailable` (`strict` mode and the extension API) or `500` (`ee` mode), with `Retry-After` ([Section 8.4](08-auth-rbac-ui.md)). No identity cache entry is removed. The server API secret and the API keys continue to work. | Automatic when GitHub answers again (Section 10.10.20). | None. Signal: `plumbline_github_requests_total` with `code` `429`, `5xx`, `error` (no answer) or `403` on the RBAC endpoints. A `403` with `Retry-After` or `x-ratelimit-remaining: 0` is a rate limit (Section 8.4). The metric does not separate it from a `403` for the scope `none`. |
| The `s3` log store is down | Log uploads get `5xx`. | The job wrapper retries the upload until its deadline ([Section 5.3](05-execution.md)). Then the stdout chunks serve the log ([Section 3.5](03-data-model.md)). An ingest whose debug log the store cannot serve retries; its last attempt reads the stdout chunks ([Section 7.6](07-api-reporting-events.md)). | Automatic when the store answers again (Section 10.10.21). | None. Signal: `plumbline_ingest_total{kind="log",result="error"}` |
| The roles read different configuration files | Roles with different settings, for example during the two update steps of [Section 12.2.6](12-h3xinfra-deployment.md) | Each role exports the SHA-256 of its file (`plumbline_config_info`). | Finish the update order of Section 10.7.1. | `PlumblineConfigMismatch` |
| GitHub budget low | The `remaining` value of `core` or `graphql` is at or below 10 %. | The dispatch gate `rate-hold` holds for that organization until the reset (ADR-009, EE-013). | Automatic at the reset time. | `PlumblineRateHoldLong` |
| Keycloak is down | No UI sign-in through OIDC | The EE API secret and the Plumbline API keys continue to work. Plumbline runs the OIDC discovery at the first need and tries again with a backoff. Until it works, the sign-in and the sign-out of the mode `oidc` answer the `503` page, and a `gateway` request answers the `503` page, never `401`. The readiness and the REST API do not depend on it ([Section 8.5](08-auth-rbac-ui.md), ADR-038). | Keycloak recovers. | Keycloak alerts |
| UI sign-in fails, Keycloak is up | Each UI request gets the `401` page or the sign-in fails. | The REST API continues to work. | Section 10.10.22. | None. Signal: `plumbline_auth_requests_total{scheme="ui-session",result="invalid"}` |
| cert-manager is down | No certificate renewal | Current certificates stay valid until they expire. | cert-manager recovers. | `CertManagerCertificateNotReady` (`22-monitoring`), `PlumblineTlsCertificateExpiring` |
| The NAS is down | The logical backup and the Longhorn backups fail. | No effect on jobs. | Run the backup again after the NAS recovers. | `PostgresLogicalBackupFailed`, `LonghornBackupFailed` |
| The Mend Merge Confidence API fails (only when the owner enables it) | The CLI aborts a run on a timeout, a `403` or a `5xx` (Renovate spec Section 5.12). | The `depot-http` proxy passes the status through (OD-4, ADR-024). | The owner turns Merge Confidence off, or waits for Mend. | `PlumblineMergeConfidenceErrors` |
| An event sink is down or refuses the events | Events wait in `event_outbox` and in the raw stream. | Jobs never wait for a sink (EE-195 fix). The publisher retries each sink with a backoff, mostly in `id` order ([Section 7.9](07-api-reporting-events.md)). After 7 days, the cleanup deletes the waiting events and counts them. | Automatic when the sink comes back. Section 10.10.11. | `PlumblineEventsBacklog`, `PlumblineEventsDropped` |
| The OSV export cannot be read (`depot-http` error, an archive above the cap, schema below 3) | No `remediate` job for new advisories | The `remediate-scan` task fails and keeps the stored watermarks. The next run reads from them ([Section 4.11](04-discovery-scheduling.md)). | Section 10.10.23. | `PlumblineRemediateScanFailed` |
| Clients open more connections than a listener allows | Other clients of that listener can get a closed connection without an HTTP answer. | The role keeps its memory bound and stays up. An address without an open connection still gets one ([Section 7.1](07-api-reporting-events.md), ADR-040). | Automatic when the clients close connections. Section 10.10.24. | `PlumblineConnectionsRefused` |
| A bad Renovate CLI version | The jobs of a pool fail. | The canary pool gets each new version first (ADR-007). | Set the old digest again (Section 10.7.3). | `PlumblineJobFailureRatioHigh` |

### 10.1.3 Periodic tasks (U-19)

Rule U-19 (design decision): all periodic tasks start on the controller leader. Work that reads untrusted data runs as an `api` task. The leader only adds the task row (ADR-013, I-07). The event publisher is the only exception: it runs on the API replica that holds the lease `events` (ADR-015).

| Task | Runs on | Schedule | Default | Source |
| --- | --- | --- | --- | --- |
| App Sync, and the request for failed webhook deliveries | Controller leader | Cron | `0 0,4,8,12,16,20 * * *` | EE-015; P1 §4.1 |
| Start-up sync and start-up enqueue | Controller leader | First lease take after a process start, if no other replica held the lease in the last lease TTL | `sync.onStartup: true`; `sync.enqueueOnStartup: discovered` | EE-016, EE-019 |
| Reconcile of the declared queues and assignments ([Section 9.6](09-configuration.md)) | Controller leader | Each lease take | — | ADR-016 |
| Configuration check of each pool ([Section 5.16](05-execution.md)) | Controller leader | When a pool has a checksum without a result (Section 5.16). Retries of an `error` after 1, 5 and 15 min (initial). A Pod create that the quota or the API server refuses tries again every 30 s (initial). | One check at a time for each pool | ADR-025 |
| HOT, COLD, CAPPED, ALL | Controller leader | Cron | `0 * * * *`, `10 0 * * *`, `20 0 * * 0`, `30 0 1 * *`. The coderpunch COLD value is `5 * * * *`. | EE-024 to EE-027; ADR-021 |
| Dispatcher | Controller leader | `NOTIFY plumbline_jobs`, and a poll each 5 s | — | ADR-004 |
| Pod watch, adoption and stdout capture | Controller leader | Continuous | — | ADR-006, ADR-023 |
| Token revoke retry | Controller replica that made the first try (started by the leader) | After a failed revoke, until the token expires or the process stops. It goes on after a lease loss (Section 10.4.5). | — | ADR-008 |
| Valkey ACL reconcile | Controller leader | Each `depot.kv.infoInterval` (initial 30 s), after a good `INFO` read. Not while `depot-kv` is down. | Delete the users of ended jobs and of earlier attempts (a `starting` or `running` job whose Secret has no `RENOVATE_REDIS_URL`). Create again a missing user of a `starting` or `running` job whose Secret has `RENOVATE_REDIS_URL`. Create the users of active jobs again after a `run_id` change. | Design decision of this section; ADR-009, ADR-036 |
| Valkey `INFO` read | Controller leader | Each 30 s (initial) | Feeds the `plumbline_depot_kv_*` metrics and the cold-L1 rule. | Design decision of this section; I-03 |
| GitHub `GET /rate_limit` snapshot | Controller leader | At dispatch, for each organization with a due `pending` entry and a snapshot older than `rateLimits.github.staleAfter`. After each job. Also each 5 min while a hold is active ([Section 6.7](06-depot.md)). No other periodic refresh. | — | ADR-009, ADR-036 |
| Log cleanup (`log-cleanup`), all log stores | Leader adds the task `log-expire`, an API replica runs it | `0 0 * * *` | TTL 30 days | EE-102, U-26; [Section 3.6.4](03-data-model.md) |
| History cleanup (`history-cleanup`) | Controller leader (task `retention`). It then adds the API task `session-expire`. | `0 0 * * *` | TTL 120 days | EE-103; Section 3.6.4 |
| Other retention ([Section 3.6](03-data-model.md)) | Controller leader | With the history cleanup | — | P2 §3.5 |
| `rollup-repair` task | Controller leader | `20 * * * *` (`schedulers.libyearsRepair`) | — | U-49 |
| Table sizes for `plumbline_db_table_bytes` | Controller leader | Each 10 min (initial) | — | [Section 3.9.2](03-data-model.md) |
| `remediate-scan` task | Leader adds the task, an API replica runs it | `15 * * * *` (initial, [Section 4.11](04-discovery-scheduling.md)) | Product default off. On for coderpunch, minimum severity `HIGH` (Q5). | EE-214 to EE-220 |
| The `inbox-map` work (`webhook_inbox` rows, no task row) and the tasks `ingest`, `package-fanout`, `purge`, `log-expire`, `session-expire` and `remediate-scan` | Any API replica | When a row exists | — | I-07; [Section 4.10](04-discovery-scheduling.md) |
| `depot-kv-purge` task | Controller leader | When an administrator calls `POST /plumbline/v1/depot/kv/purge` | — | [Section 7.4](07-api-reporting-events.md); [Section 6.5](06-depot.md) |
| Event publisher | API replica with the lease `events` | Continuous | Sink `none` for coderpunch (Q17) | ADR-015 |
| `webhook-reconcile` task (M7) | Controller leader | Each App Sync | — | EE-010 |

The Valkey ACL reconcile is a design decision of this section. A Valkey restart deletes all ACL users, because `depot-kv` has no persistence (ADR-009). The controller reads the password of each active job from its job Secret. It then runs `ACL SETUSER` again with the same rules. The Renovate client can then connect again. (Inference: the client tries to connect again after a lost connection. Test V2 checks the behavior.)

The reconcile has these rules (design decision, ADR-036):

- `depot-kv` is up after one good `INFO` read. It is down after 2 failed reads in a row. While it is down, the reconcile does nothing.
- The reconcile sends `ACL USERS` first and reads the active jobs after it. Thus a job that starts between the two reads keeps its user.
- It creates no user for a `claimed` job without a Secret, and none for a `finishing` job.
- A failed `ACL DELUSER` at the end of a job gets no own retry. The next reconcile deletes the user.

### 10.1.4 Services, load balancer and probes (EE-089)

EE needs a load balancer for more than one Server (EE-089). Plumbline uses Kubernetes Services and Envoy Gateway:

| Service | Ports | Clients |
| --- | --- | --- |
| `plumbline-webhook` | 8080 | Envoy Gateway route `/webhook` only (EE-177, [Section 12.5](12-h3xinfra-deployment.md)) |
| `plumbline-api` | 8080 (API, UI), 8444 (job API, TLS) | Envoy Gateway UI route; API clients that the network policy names, or a LAN route ([Section 12.4.5](12-h3xinfra-deployment.md)); job Pods (8444 only) |
| `depot-http` | 8443 (mirror, TLS), 8445 (admin, TLS) | Job Pods (8443), `plumbline-controller` (8443, health check), `plumbline-api` (8443 for OSV, 8445) |
| `depot-http-headless` (headless, `depot.http.replicaService`) | 8443, 8445 | `plumbline-api` and `plumbline-controller`. Its DNS records give the address of each replica for the purge, the statistics and the health check of each replica (ADR-027, [Section 6.6](06-depot.md)). |
| `depot-kv` | 6379 (TLS) | Job Pods, `plumbline-controller` |
| Each role | 9090 (metrics) | Prometheus |

Probes (U-44 gives the endpoint rules; [Section 7.10](07-api-reporting-events.md) gives the contract):

| Role | Liveness | Readiness |
| --- | --- | --- |
| `plumbline-webhook`, `plumbline-api` | `/livez`: the process is alive. | `/readyz`: the database answers in 2 s and the schema is current. `plumbline-api` and `plumbline-webhook` also serve `/health` on port 8080 with the same check, for the EE probe path (EE-111, ADR-033). |
| `plumbline-controller` | `/livez` | `/readyz`: the database answers. A standby is also ready. |
| `depot-http` | `/livez` | `/readyz` on port 9090: the cache volume is mounted and writable (a full disk is writable, [Section 6.9](06-depot.md)), the index is loaded, the certificate is loaded, and the process does not stop ([Section 6.6](06-depot.md)). Upstream state does not change readiness. |
| `depot-kv` | Exec check `cmp -s /tls/tls.crt /run/depot-kv/tls.crt.loaded` each 60 s, `failureThreshold: 3`. It fails after a certificate renewal, and the kubelet restarts the container ([Section 12.4.2](12-h3xinfra-deployment.md)). | TCP check on 6379 |

A liveness probe must never read the database. A PostgreSQL failover then does not restart the Pods. The prototype has this rule and the 2 s ping (prototype:internal/httpserver/httpserver.go:L68-L86, prototype:internal/app/app.go:L193-L203). The prototype calls its liveness path `/healthz`. Plumbline reuses that code with the path `/livez` (OD-1).

Probe periods of the chart (initial; [Section 7.10](07-api-reporting-events.md) refers to them):

| Probe | Period | Timeout | Failures before the action |
| --- | --- | --- | --- |
| Liveness (`/livez`; `depot-kv` uses the exec check above with a period of 60 s) | 10 s | 2 s | 3 |
| Readiness (`/readyz`, or TCP for `depot-kv`) | 5 s | 3 s | 2 |

With `server.httpDisabled: true`, the probes of `plumbline-webhook` and `plumbline-api` use the port `https` with the scheme `HTTPS`. The kubelet connects by the Pod IP. It sends no SNI name and no client certificate, so the HTTPS configuration needs a `baseConfig` that does not require a client certificate (CHK-14, [Section 11.8.2](11-security.md)). An HTTPS configuration adds the port `https` to the container, the Service and the network policy ([Section 9.2](09-configuration.md)). (Design decision.)

The readiness timeout is longer than the 2 s database ping, so a slow database gives `503` and not a probe timeout. The HTTP server of each role starts before the migrations of the controller. Thus `/livez` answers during the migrations, and `/readyz` fails until they end. (Design decision.)

After `SIGTERM`, readiness goes off. The webhook, api and `depot-http` roles keep accepting new connections for the drain delay, min(5 s, `server.shutdownGrace`/4), so the endpoint removal reaches kube-proxy or Cilium and the gateway. Then the listeners drain the open requests until `server.shutdownGrace` after `SIGTERM`. The controller has no drain delay. (Design decision.) At the start of the drain, `plumbline-api` ends each open live log stream without the event `end`, so the browsers and clients connect again to the other replica ([Section 7.4](07-api-reporting-events.md); design decision, ADR-038).

Sources: ADR-038; ADR-003, ADR-004, ADR-005, ADR-006, ADR-008, ADR-009, ADR-013, ADR-015, ADR-016, ADR-020, ADR-021, ADR-022, ADR-023, ADR-025, ADR-026, ADR-027, ADR-033, ADR-036; OD-1; Q5; r1 EE-010, EE-015, EE-016, EE-019, EE-024 to EE-027, EE-085 to EE-089, EE-102, EE-103, EE-111, U-14, U-15, U-18, U-19, U-26, U-44, U-49; r2 §7.6; r3 §5.13; P1 §4.1, §8.1; P2 §3.4, §3.5, §8.1; P3 §8.1; Renovate spec Sections 5.12, 7.6; Sections 3.6.4, 3.9.2, 5.10, 6.9, 7.10; `renovate-ce-ee/docs/high-server-availability.md:L26-L27`; `renovate-ce-ee/docs/configuration-options.md:L286`, `:L298`; prototype:internal/httpserver/httpserver.go:L68-L86; prototype:internal/app/app.go:L193-L203; `h3xinfra/inventory/production/host_vars/k8s/kured.yml:L22`; h3xinfra@d70d0fb:playbooks/10-kured/standup.yml:L81; kured flag `--drain-grace-period` (https://kured.dev/docs/configuration/, accessed 2026-11-28); r4 §5 (LAN outages of 2026-09-09 and 2026-11-17); I-03, I-07, I-10 (Section 2.5).

## 10.2 Scaling and capacity on h3xinfra

### 10.2.1 Scale model (EE-090)

EE scales Worker replicas: fixed replicas, one Deployment for each pool, or KEDA objects on `mend_renovate_worker_queue_size` (EE-090). Plumbline has no Worker process. The controller leader reads the queue and creates one Kata Pod for each job (ADR-006). It needs no KEDA. This is the substitute for EE-090.

The number of jobs that run at one time is the smallest value of all caps in Section 10.2.2. The throughput is `concurrency x 3600 / mean job seconds` jobs each hour (r3 §4.4). No source gives the mean job time on this cluster. Test T9 measures it in the pilot.

### 10.2.2 Caps and gates

The default values are the defaults of Q16. They are initial values. Tune them after the tests T8 and T9 and the r2 §9 "safe K" test. [Section 9.2](09-configuration.md) gives the configuration keys.

| Cap or gate | Default | Configuration key (Section 9.2) | Enforced by |
| --- | --- | --- | --- |
| Jobs for each repository | 1 active and 1 `pending` | Fixed | Partial unique indexes ([Section 3.3](03-data-model.md), EE-044) |
| Jobs in the cluster | 6 | `limits.clusterMaxJobs` | Dispatcher: `min(setting, schedulable Kata nodes x per-node cap)` (ADR-006). ResourceQuota `pods` 8 of `plumbline-jobs` ([Section 12.6.3](12-h3xinfra-deployment.md), r3 §5.14). |
| Jobs on one node | 2 | `limits.perNodeMaxJobs` | Topology spread `maxSkew: 1` with `whenUnsatisfiable: DoNotSchedule`, together with the cluster cap (ADR-006). See the note after this table. |
| Jobs for each tenant | 2 | `tenants[].maxConcurrentJobs` | Claim SQL ([Section 4.9](04-discovery-scheduling.md)) |
| Jobs for each pool | Default `limits.clusterMaxJobs` | `pools[].maxConcurrentJobs` | Claim SQL |
| Job starts for each tenant | 2 each minute | `limits.tenantStartsPerMinute` | Dispatch gate `start-rate` |
| Cold L1 | After a Valkey restart, one job for each trust domain first | Fixed | Dispatch gate `depot-kv-cold` (ADR-009) |
| GitHub concurrent requests | `concurrentRequestLimit` for `api.github.com` = `max(1, min(16, floor(B / active jobs of the installation)))` | The `api.github.com` entry of `rateLimits.hostBudgets` (B = 50, scope `installation`) | Computed host rule in each job configuration (ADR-009, [Section 6.7](06-depot.md)) |
| GitHub budget hold | Hold at or below 10 % of `core` or `graphql` | `rateLimits.github.lowPercent`, `rateLimits.github.holdEnabled` | Dispatch gate `rate-hold` (EE-013, ADR-009) |
| GitHub content creation | 80 each minute, 500 each hour | `rateLimits.github.contentCreation.perMinute`, `.perHour` | Dispatch gate `content-limit` (ADR-009, r2 §4) |
| Supported job image | The pool image has a supported CLI version label (U-38) | Pool image | Dispatch gate `job-image` |
| Configuration check | The configuration check job of the pool has the state `passed` ([Section 5.16](05-execution.md), [Section 9.5](09-configuration.md), ADR-025) | Fixed | Dispatch gate `config-check` |
| Pods that wait for a node | 300 s | `limits.maxPending` | Controller: `infra-failure` after the limit (ADR-006) |

Note on the topology spread: the field `nodeTaintsPolicy` has the default `Ignore`. Then the scheduler counts a cordoned Kata node in the skew, because it ignores the `node.kubernetes.io/unschedulable` taint. That node has 0 job Pods, so the other nodes can get only 1 job Pod each. The cap of the dispatcher (2 nodes x 2) is then larger than the room that the scheduler gives, and Pods wait until `maxPending`. The job Pod template must thus set `nodeTaintsPolicy: Honor` ([Section 5.2](05-execution.md)). The admission policy of Section 5.8 checks only `maxSkew`, `topologyKey` and `whenUnsatisfiable`, so it allows the field. (Inference from the Kubernetes documentation of `nodeTaintsPolicy`, GA in 1.33. Test: cordon one Kata node and start 4 jobs. Then 2 jobs must run on each other node.)

Effective concurrency for coderpunch: the 8 repositories are in one tenant, `coderpunch`. Thus the tenant cap of 2 is the cap that applies, not the cluster cap of 6. With a mean job time of `t` seconds, coderpunch runs at most `7200 / t` jobs each hour. An hourly run of all 8 repositories needs `8 x t <= 7200`, so `t` must be 900 s or less. Test T9 gives `t`. If `t` is larger, the owner can raise the tenant cap to 3 or more. (Inference from the Q16 values.)

### 10.2.3 Other scale settings

| Setting | Default | Limit or note |
| --- | --- | --- |
| `plumbline-api` and `plumbline-webhook` replicas | 2 each | The GitOps policy allows at most 2 replicas and 10 Pods in one namespace (h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L51). The namespace `plumbline` has 7 Pods ([Section 12.3](12-h3xinfra-deployment.md)). |
| `plumbline-controller` replicas | 2 | One leader. A third replica adds no capacity in v1. |
| Task workers in each API replica | 4 (initial) | Raise it if `plumbline_task_queue_size` grows. |
| Memory of the decoded reports in each API replica | 2 times the memory limit of one report entry: 128 MiB (initial) | The ingest holds the decoded report entries in this budget. A higher `limits.uploads.reportMaxBytes` makes the budget larger. One ingest also uses at most 100 MiB outside the budget (initial; measured 71 MiB with the largest repository cache, debug log and report at the same time), and at most 2 reports are in ingest at the same time ([Section 7.6](07-api-reporting-events.md), step 2). (Design decision, ADR-037, ADR-040.) |
| Memory limit of the `plumbline-api` container | 2048 MiB (initial) | Above the sum of Section 10.2.5. The request stays at 256 MiB: the peak comes only with hostile input or with many clients at the same time. Not measured in the pilot. (Design decision, ADR-037, ADR-039, ADR-040.) |
| Requests of each Kubernetes client of the controller | 20 each second, burst 30 (release constants) | The default of `client-go` is 5 and 10. The resync of 50 jobs makes about 10 list calls each 60 s, and a job start must not wait behind them. (Design decision.) |
| Reports that one API replica ingests at the same time | 2 (initial, a release constant) | The other task workers stay free for the other tasks. A report that waits stays in the queue of the tasks ([Section 7.6](07-api-reporting-events.md)). (Design decision, ADR-040.) |
| Disk of the OSV scan in each API replica | 512 MiB (`remediateArchiveMaxBytes`, a release constant) | The `remediate-scan` task spools one OSV export (`<ecosystem>/all.zip`) to a dedicated emptyDir `remediate-spool` with `sizeLimit` 512Mi, not to `/tmp`. The task checks the cap on `Content-Length` before the copy and again during the copy, and removes the file on each path. A larger export fails the task with a log line that names the ecosystem ([Section 4.11](04-discovery-scheduling.md)). The advisory lock of the scan lets one replica spool at a time. The npm export had 225,880,772 bytes on 2026-12-25. Thus the `ephemeral-storage` limit of the `plumbline-api` container is 1Gi (initial): the spool and `/tmp` (64Mi) with room for the logs. (Design decision, ADR-039.) |
| Live log streams in each API replica | 50 (initial) | The streams of `/plumbline/v1` and of `/ui` together. A stream above the cap gets `503` with `too-many-streams` ([Section 7.4](07-api-reporting-events.md)). One reader for each job serves all streams of that job in the replica. (Design decision, ADR-038.) |
| Soft memory limit of the Go runtime | 90 % of the memory limit of the container | Each Plumbline role process (`plumbline serve`) sets it at the start from the cgroup file `memory.max` (cgroup v2) or `memory.limit_in_bytes` (cgroup v1). The variable `GOMEMLIMIT` overrides it. Thus the garbage collector works before the kernel stops the container at its memory limit. (Design decision, ADR-037.) |
| `depot-http` replicas and volume size | 2; the volume size comes after the r2 §9 measurement | One Longhorn volume for each replica |
| `depot-kv` `maxmemory` | Set after the L1 memory measurement of r2 §9 | `allkeys-lru` (ADR-009). The memory limit of the container goes up with it ([Section 6.2](06-depot.md)). |
| PostgreSQL resources | As the other CNPG clusters | Section 3.9 gives the size measurement. |
| Log store | `postgres` | `s3` moves large debug logs out of PostgreSQL (EE-099). |
| Kata nodes | 3 (`h3xsrv01` to `h3xsrv03`) | Infrastructure. Each new Kata node raises the cluster cap by the per-node cap. |

Scale path beyond v1: all controller replicas can claim jobs with a pool row lock (P2 §3.3). ADR-004 keeps this path and does not build it in v1, because one dispatcher is enough for 6 Kata slots.

Design ceiling (targets of P2 §8.2, not measured): 10,000 repositories, 50 concurrent jobs, 1 million `package_usage` rows. The 50 concurrent jobs need more Kata nodes.

### 10.2.4 Capacity plan for the MS-01 nodes

Facts:

| Item | Value | Source |
| --- | --- | --- |
| Kata nodes | `h3xsrv01`, `h3xsrv02`, `h3xsrv03`: Intel i9-13900H, 20 threads, approximately 96 GiB memory | Renovate spec Section 10.1; r3 §2.1; context.md |
| Root file system | Approximately 98 GiB, 48 to 60 GiB free. It holds the images, the emptyDir volumes of Kata Pods and the Kata releases. | context.md; r3 §2.1 |
| Alert for the root file system | `NodeRootFilesystemLow`: below 20 % free for 30 min | r3 §2.1 (`terraform/layers/22-monitoring/node-health-rules.yaml:L55-L70` at private `origin/main` `ed707d8`) |
| Kata Pod overhead | 500m CPU and 640Mi memory for each Pod. This is an estimate. | r3 §2.1; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L66 |
| ARC runners on the same nodes | At most 6. Each: request 1 CPU and 8Gi, limit 4 CPU, 8Gi and 18Gi ephemeral storage, plus the overhead. Quota limits: 27 CPU, 52992Mi memory, 108Gi ephemeral storage. | r3 §2.1; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L80-L100 |

Budget of one job for each size class (r3 §5.5 values plus the overhead; arithmetic only):

| Class | CPU request | CPU limit | Memory | Ephemeral request / limit |
| --- | --- | --- | --- | --- |
| `s` | 1 | 1.5 | 3712Mi | 2Gi / 8Gi |
| `m` (default) | 1 | 2.5 | 4736Mi | 2Gi / 12Gi |
| `l` | 1 | 2.5 | 8832Mi | 2Gi / 24Gi |

Limit sums on one node (arithmetic only; tests T4 and T9 measure the real use):

| Pods on one node | Memory limit sum | Ephemeral limit sum | Against the free root file system |
| --- | --- | --- | --- |
| 2 Plumbline jobs of class `m` | 9472Mi | 24Gi | Below 48 GiB |
| 2 jobs of class `m` and 2 ARC runners | 27136Mi | 60Gi | At the upper free value (r3 §5.10 inference) |
| 2 jobs of class `m` and 6 ARC runners | 62464Mi | 132Gi | Above. Nobody checked the ARC spread over the nodes. |
| 2 jobs of class `l` | 17664Mi | 48Gi | At the lower free value |

Capacity rules (design decision):

1. Keep the per-node cap at 2 until test T9 and the disk measurement below.
2. A repository that needs class `l` goes to a pool with `maxConcurrentJobs: 1` (initial). Thus at most one class `l` job runs at one time.
3. Memory is not the first limit. The worst case above uses approximately 61 GiB of approximately 96 GiB. No source gives the memory of the other workloads. Measure it with the query of r3 §5.10 before the pilot.
4. CPU is not the first limit: the requests of 2 jobs are 2 CPU of 20 threads. Limits can exceed the threads. The kernel then throttles the VMs. (Inference.)
5. The kubelet places Pods by their requests (2Gi ephemeral storage), not by their limits. Thus disk use is the main risk. The kubelet image garbage collection starts at 60 % use on these nodes (comment of `NodeRootFilesystemLow`).

Measurements before the pilot (the owner runs the queries in Grafana):

```promql
# Free allocatable memory of each Kata node (r3 §5.10).
max by (node) (kube_node_status_allocatable{resource="memory", node=~"h3xsrv0[1-3]"})
- sum by (node) (kube_pod_container_resource_requests{resource="memory", node=~"h3xsrv0[1-3]"})

# Lowest free root file system of each Kata node over 7 days.
min by (nodename) (
  min_over_time(node_filesystem_avail_bytes{job="node-exporter", mountpoint="/"}[7d])
  * on (instance) group_left (nodename)
    max by (instance, nodename) (node_uname_info{job="node-exporter", nodename=~"h3xsrv0[1-3]"})
)

# Work disk of Plumbline jobs by class at the end of the run (a lower bound of the peak, Section 10.4).
histogram_quantile(0.95, sum by (le, class) (rate(plumbline_job_peak_disk_bytes_bucket[7d])))
```

### 10.2.5 Memory of the roles (ADR-040)

The garbage collector frees only memory that no part of a role uses. Thus each part of a role that can hold more than about 3 MiB has a bound, and the sum of the bounds of a role stays at least 40 MiB below the soft memory limit of the Go runtime (90 % of the memory limit of its container, Section 10.2.3). The table gives the live memory of each part at its worst input, not at a normal load. The code of a job, a user with a slow client, a webhook or an upstream can choose this input. (Design decision, ADR-040.)

| Role | Part | Bound | MiB |
| --- | --- | --- | --- |
| `plumbline-api` | Uploads and restores of the jobs | The upload budget. A reservation covers all copies of the body ([Section 7.5](07-api-reporting-events.md)). | 512 |
| `plumbline-api` | Statistics of the jobs | One upload for each of 50 attempts. One alone holds up to 0.91 MiB for a short time, and 50 together hold 12.4 MiB (measured, Section 7.5). | 18 |
| `plumbline-api` | Decoded reports | The report budget ([Section 7.6](07-api-reporting-events.md), step 2) | 128 |
| `plumbline-api` | Ingest outside the report budget | 100 MiB for each of 2 reports (Section 7.6) | 200 |
| `plumbline-api` | Other tasks | 2 workers: at most 60 MiB for the OSV scan ([Section 4.11](04-discovery-scheduling.md)), one scan at a time, and 40 MiB for each other task | 100 |
| `plumbline-api` | Webhook inbox | One worker with one stored body ([Section 4.5](04-discovery-scheduling.md)) | 50 |
| `plumbline-api` | GraphQL | 4 operations with about 40 MiB each ([Section 7.7](07-api-reporting-events.md)) | 160 |
| `plumbline-api` | Large REST answers | 4 places with 20 MiB each ([Section 7.1](07-api-reporting-events.md)) | 80 |
| `plumbline-api` | Pages of the Web UI | 4 places with 30 MiB each ([Section 8.6](08-auth-rbac-ui.md)) | 120 |
| `plumbline-api` | Downloads of job logs | 8 places with 4 MiB each, for the REST API and the Web UI together ([Section 7.4](07-api-reporting-events.md)) | 32 |
| `plumbline-api` | Live log | 50 streams with 1.1 MiB each, and 4 reads of a chunk with 2.3 MiB each (Section 7.4) | 64 |
| `plumbline-api` | Request bodies | 16 places on the ports 8080 and 8443 (Section 7.1) | 20 |
| `plumbline-api` | Event publisher | One loop for the raw lines and one for the typed events ([Section 7.9](07-api-reporting-events.md)) | 49 |
| `plumbline-api` | Database connections | 16 connections with 2 MiB each ([Section 3.1](03-data-model.md)) | 32 |
| `plumbline-api` | Open connections | The connection limits of Section 7.1, each connection with a header of the largest size | 165 |
| `plumbline-api` | Small parts | The cache and the lookups of the permissions, the encoder of the uploads, and the small routes | 27 |
| `plumbline-api` | Process without load | Measured | 17 |
| `plumbline-controller` | Log captures | The rows of all captures that wait for the database, 64 MiB together, and the buffers of 50 captures ([Section 5.11](05-execution.md)) | 90 |
| `plumbline-controller` | Receive windows of the log streams | 50 jobs with 256 KiB each (Section 5.11) | 13 |
| `plumbline-controller` | Tasks | One worker: an App Sync with the redelivery list ([Section 4.6](04-discovery-scheduling.md)), or the purge of a cache namespace ([Section 6.2](06-depot.md)) | 40 |
| `plumbline-controller` | Image check | One image index at a time ([Section 5.3.2](05-execution.md)) | 16 |
| `plumbline-controller` | Secrets of the jobs | One pass over the Secrets of 50 jobs (20 MiB), 6 job starts (18 MiB), and for each of 50 jobs the values that the log capture and the logger replace, at most 0.5 MiB in each of the two (50 MiB) | 88 |
| `plumbline-controller` | Answers of the platform | 3 answers at a time with 12 MiB each | 36 |
| `plumbline-controller` | Repositories of one schedule fire | The design ceiling of Section 10.2.3 | 20 |
| `plumbline-controller` | Database connections | 8 connections with 2 MiB each (Section 3.1) | 16 |
| `plumbline-controller` | Purge of the queue | The events of the jobs that one purge moves into the history ([Section 3.3.9](03-data-model.md)), at the design ceiling | 9 |
| `plumbline-controller` | Small parts | The caches of the Kubernetes objects, the rate budgets and the probe of the depot | 12 |
| `plumbline-controller` | Open connections | The connection limits of Section 7.1 | 10 |
| `plumbline-controller` | Process without load | Measured | 15 |
| `plumbline-webhook` | Bodies with all their copies | The first 64 KiB of the bodies of 144 connections (9 MiB), the body budget (57 MiB), and one copy of a body for each of 4 database connections ([Section 4.5.1](04-discovery-scheduling.md)) | 119 |
| `plumbline-webhook` | Open connections | The connection limits of Section 7.1 | 55 |
| `plumbline-webhook` | Process without load | Measured | 12 |
| `depot-http` | Receive windows of the upstream answers | 56 slots with 1.1 MiB each ([Section 6.6](06-depot.md)) | 62 |
| `depot-http` | Headers of the upstream answers | 56 slots with a header of at most 16 KiB (Section 6.6) | 41 |
| `depot-http` | Index of the cache and the marks | The index budget of 64 MiB (Section 6.6) | 65 |
| `depot-http` | Copies from and to the disk | Section 6.6 | 24 |
| `depot-http` | Merge Confidence proxy | The stored answers, and 4 calls at a time ([Section 6.12](06-depot.md)) | 44 |
| `depot-http` | Open connections | The connection limits of Section 7.1 | 109 |
| `depot-http` | Process without load | Measured | 15 |

The sums of the table, and the socket buffers of the kernel with the values of Sections 3.1, 3.5.4, 3.5.5 and 7.1 (arithmetic, in MiB):

| Role | Sum of the parts | Soft limit | Socket buffers | Memory limit of the container |
| --- | --- | --- | --- | --- |
| `plumbline-api` | 1774 | 1843 | 126 | 2048 |
| `plumbline-controller` | 365 | 460 | 9 | 512 |
| `plumbline-webhook` | 186 | 230 | 21 | 256 |
| `depot-http` | 360 | 460 | 38 | 512 |

- The socket buffers are outside the soft limit. They must fit into the other 10 % of the container. Those of `plumbline-api` include 41 MiB for the connections to S3: 8 downloads of job logs with up to 2 MiB each, and 50 log uploads with up to 0.5 MiB each.
- `plumbline depot kv-keys` ([Section 6.10](06-depot.md)) is a second process in the container of the controller. It uses less than 40 MiB, which fits beside the soft limit and the socket buffers.
- A higher `limits.uploads.*`, `depot.state.maxBytes` or `api.graphql.maxCost`, or a release with more task workers, makes a sum larger. The operator then raises the memory limit of the container by the same amount.
- A test compares both tables with the connection limits of the code and with the memory limits of the chart. A test of each part sends hostile input and measures the live memory.

Sources: ADR-038; ADR-004, ADR-006, ADR-009, ADR-025, ADR-027; ADR-037, ADR-039, ADR-040; Q16; r1 EE-013, EE-044, EE-090, EE-099; r2 §4, §9; r3 §2.1, §4.4, §5.5, §5.10, §5.14; P2 §3.3, §8.2, §8.4; context.md; Sections 5.2, 5.8, 6.7, 9.2, 12.6.3; h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L51; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L66, L80-L100; private `origin/main` `ed707d8` `terraform/layers/22-monitoring/node-health-rules.yaml:L50-L70`; `renovate/lib/util/http/rate-limits.ts:L7-L24` (default concurrency 16); Kubernetes documentation of topology spread constraints, `nodeTaintsPolicy` (https://kubernetes.io/docs/concepts/scheduling-eviction/topology-spread-constraints/, accessed 2026-11-28).

## 10.3 Performance targets

All rows are targets without a measurement. The last column names the measurement. [Section 13.1](13-testing-milestones.md) gives the test levels.

| Target | Value | How to measure |
| --- | --- | --- |
| Webhook answer | `202` at p99 below 1 s. GitHub wants a `2XX` answer within 10 s (P1 §4.3). | `plumbline_http_request_duration_seconds{role="webhook", route="/webhook"}`; load test with recorded deliveries |
| Webhook to `pending` job | p95 below 5 s | `webhook_inbox.received_at` against `job.added_at` |
| `pending` job to Pod create, with a free slot | p95 below 5 s | `job.not_before` against the Pod `creationTimestamp` |
| Pod create to `Renovate started` | No target until test T1 | `plumbline_job_startup_seconds`; T1 |
| One dispatcher pass | Below 1 s with 10,000 `pending` entries (P1 G3) | Load test with the stub job image |
| EE list endpoints at 10,000 repositories | p95 below 500 ms | Go benchmark or k6 against a seeded database |
| `searchUsages` with `first: 50` over 1 million usages | p95 below 1 s | Same |
| Leader failover | Below 30 s | Section 10.1.1 |
| No job lost in a controller restart | 0 lost jobs | Section 10.1.1 |
| Scheduler fire delay | Below 60 s after the cron time (P3 §8.3) | `scheduler_fire.fire_at` against the enqueue time |
| Kubernetes API writes for each job | No object count that grows with the repository count (P1 G6) | `plumbline_kube_requests_total` and `apiserver_request_total` by resource and verb for 20 jobs |
| Upstream requests, warm against cold | Fewer requests for each repository in a warm run. The owner sets the ratio after the first measurement (P1 G7). | r2 §9 measurement plan |
| Throughput | `concurrency x 3600 / mean job seconds` jobs each hour | `plumbline_job_duration_seconds` in the pilot (T9) |

The stub job image sleeps for a random time, writes a fake report and exits with a chosen code ([Section 13.4](13-testing-milestones.md), M0). It tests the control plane without upstream traffic.

Sources: ADR-005; r3 §4.4, §7; P1 §4.3, §8.3; P2 §8.3; P3 §8.3; Section 13.4.

## 10.4 Metrics catalogue and EE recording rules

### 10.4.1 Endpoints and rules for all metrics

- Each role serves `GET /metrics` on port 9090. This endpoint is always on. A network policy allows only Prometheus to reach it ([Section 12.7](12-h3xinfra-deployment.md)).
- `api.enablePrometheusMetrics: true` (`PLUMBLINE_API_ENABLE_PROMETHEUS_METRICS`) also serves the same registry at `GET /metrics` on API port 8080 (EE-198, EE-113). The product default is `false`, as in EE. EE serves this path without authentication (Renovate spec Section 6.11; the EE OpenAPI file gives `security: []` for `/metrics`). Keep it inside the cluster.
- The chart can render a ServiceMonitor for the roles. The EE chart has none (EE-198). The h3xinfra deployment uses one ServiceMonitor `plumbline` of the controller release for all four roles with a metrics port ([Section 12.7.1](12-h3xinfra-deployment.md)).
- The Go runtime and process metrics of `prometheus/client_golang` (`go_*`, `process_*`) replace the Node.js runtime metrics of the EE Server (EE-199).
- Per-job resource metrics replace the Worker runtime metrics (EE-200). Job VMs serve no metrics, because they accept no ingress (ADR-010). The CPU and the memory of each job come from the kubelet series of the job Pod through recording rules (Section 10.4.9, ADR-031).
- No metric has a repository label. Only `plumbline_job_info` has a job label. It has one series for each active job (Section 10.4.5). Logs carry these values (Section 10.6). Plumbline allows the `org` label, because the number of installations is small.
- Each counter whose label values are a fixed set exists with the value 0 for each label set. A role makes these series at its start. The controller makes its leader series at each lease take. Thus `increase()` sees the first event. (Design decision.)
- A fixed set is a set that the code or the YAML file gives: for example `op` and `result`, the pool names and the configured sinks. A label such as `code` or `host` is an open set. An alert on such a counter uses the first-event form of Section 10.5.2.
- A `host` or `registry_host` label has only the hosts of the `depot-http` allowlist, `api.github.com` and `github.com`. The `host` label of `plumbline_host_rule_value` also allows the host names of `rateLimits.hostBudgets`: the host name of `matchHost`, for example `crates.io` for `https://crates.io/api/` (ADR-036). All other hosts become `other`. A `datasource` label has only the datasource names of the pinned CLI. The datasource names of the pinned CLI come from the extract `internal/config/renovate/cli-names-extract.json` ([Section 5.3.6](05-execution.md)). Thus a job cannot add label values.
- Durations are in seconds. Sizes are in bytes. The five EE metrics keep the EE base names with the `plumbline_` prefix ([Appendix A](appendix-a-ee-parity.md)).

### 10.4.2 Metrics of all roles

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `plumbline_build_info` | gauge (1) | `role`, `version`, `revision`, `go_version` | Version of the binary |
| `plumbline_config_info` | gauge (1) | `role`, `config_sha256` | SHA-256 of the configuration file that the role read at start. All roles must show the same value ([Section 12.2.6](12-h3xinfra-deployment.md)). |
| `plumbline_http_requests_total` | counter | `role`, `listener`, `route`, `method`, `code` | HTTP requests. `route` is the route template, not the path. `method` is `GET`, `HEAD`, `POST`, `PUT`, `DELETE`, `PATCH`, `OPTIONS` or `other`; a client cannot add a value (Section 10.4.1). |
| `plumbline_http_request_duration_seconds` | histogram | `role`, `listener`, `route`, `method` | HTTP request time |
| `plumbline_http_connections_refused_total` | counter | `role`, `listener`, `reason` | Connections above the connection limit of a listener ([Section 7.1](07-api-reporting-events.md)). The role closed them before it read a request. `reason` is `total` or `address`. |
| `plumbline_db_pool_connections` | gauge | `role`, `state` | Database connections (`idle`, `used`) |
| `plumbline_db_errors_total` | counter | `role`, `kind` | Database errors (`connect`, `query`, `serialization`) |
| `plumbline_schema_version` | gauge | `role` | Schema version that the role reads from `schema_migrations` |
| `plumbline_tls_certificate_expiry_timestamp_seconds` | gauge | `role`, `endpoint` | Expiry of a TLS certificate. A server role reports its own certificate. The controller reports the certificate that `depot-kv` sends. |
| `plumbline_jobs_enqueued_total` | counter | `role`, `reason`, `result` | Enqueue results (`inserted`, `updated`, `unchanged`, EE-045) |
| `plumbline_github_requests_total` | counter | `role`, `endpoint`, `code` | Calls of the control plane to the GitHub API. `endpoint` is the route template. |
| `plumbline_leader` | gauge (0 or 1) | `lease` | 1 on the replica that holds the lease (`controller` or `events`) |
| `go_*`, `process_*` | client_golang | — | Go runtime and process (EE-199) |

The `endpoint` values of `plumbline_tls_certificate_expiry_timestamp_seconds` for the depot are `depot-kv` (the certificate that `depot-kv` sends, reported by the controller), and `mirror` and `admin` (the two listeners of `depot-http`). Only the leader exports the `depot-kv` series. It sets the value after each good `INFO` read of its term and removes the series when the term ends. (Design decision, ADR-036.)

The `endpoint` values of the server HTTPS options and the client HTTPS options ([Section 11.8](11-security.md)) are these. `job-api` is the certificate of port 8444. `https` is the first certificate of the HTTPS listener, and `https-<n>` the next ones, with `n` from 1: first the certificate of `baseConfig`, then the certificates of `SNIConfig` in the byte order of the server names. `client` is the client certificate of the client HTTPS options. (Design decision, ADR-038.)

The role `depot-http` has no database. Thus it does not export `plumbline_db_pool_connections`, `plumbline_db_errors_total`, `plumbline_schema_version` and `plumbline_jobs_enqueued_total`. (Design decision, ADR-036.)

`plumbline_github_requests_total` also counts the RBAC calls of `plumbline-api` ([Section 8.4](08-auth-rbac-ui.md)). Their `endpoint` values are `/user`, `/user/memberships/orgs`, `/repos/{owner}/{repo}/collaborators/{username}/permission` and `/repos/{owner}/{repo}`. The GitHub sign-in and the account link of the Web UI count the code exchange with the `endpoint` `/login/oauth/access_token` and the user read with `/user` ([Section 8.5](08-auth-rbac-ui.md); design decision, ADR-038). No label holds a token or a user name. The `code` value of a call without an answer (a timeout or a network error) is `error`, for the RBAC calls and for the calls of the controller. In `plumbline_rbac_cache_requests_total` (Section 10.4.4), a lookup in the refused-token cache counts as `cache="identity"`. (Design decision, ADR-037.)

### 10.4.3 Metrics of `plumbline-webhook`

| Metric | Type | Labels | Meaning | EE row |
| --- | --- | --- | --- | --- |
| `plumbline_webhook_deliveries_total` | counter | `platform`, `event`, `result` | Deliveries by result: `accepted`, `duplicate`, `bad-signature`, `too-large`, `bad-request`, `unavailable` | EE-043 |

The time of the last valid delivery, `plumbline_webhook_last_valid_timestamp_seconds`, is a metric of `plumbline-api` (Section 10.4.4). The webhook role cannot read the table `platform`, and a value in its memory does not survive a restart.

### 10.4.4 Metrics of `plumbline-api`

The API replicas compute the queue gauges from the database at each scrape, with a 15 s cache (initial). Both replicas thus export the same values. The recording rules of Section 10.4.8 take the maximum.

| Metric | Type | Labels | Meaning | EE row |
| --- | --- | --- | --- | --- |
| `plumbline_queue_size` | gauge | `queue_type` | Jobs in each queue type | EE-201 |
| `plumbline_queue_max_wait` | gauge | `queue_type` | Age in seconds of the oldest entry of each queue type | EE-202 |
| `plumbline_worker_queue_size` | gauge | `queue`, `schedule`, `status` | Jobs by worker queue, queue type and status (`pending`, `running`) | EE-203 |
| `plumbline_worker_queue_max_wait` | gauge | `queue`, `schedule` | Age in seconds of the oldest `pending` job by worker queue and queue type | EE-204 |
| `plumbline_worker_queue_pools` | gauge | `queue` | Number of pools that list the queue. 0 means that no pool serves it. | EE-057 |
| `plumbline_repositories` | gauge | `status` | Repositories by status, with the internal status `new` | EE-080 |
| `plumbline_webhook_last_valid_timestamp_seconds` | gauge | `platform` | Time of the last delivery with a valid signature: `platform.last_valid_webhook_at`, read with the queue gauges ([Section 4.5](04-discovery-scheduling.md)). The series is absent while the column is `NULL`. | EE-043 |
| `plumbline_webhook_inbox_backlog` | gauge | — | Inbox rows without `processed_at` | EE-037 |
| `plumbline_webhook_inbox_oldest_seconds` | gauge | — | Age of the oldest inbox row without `processed_at` | EE-037 |
| `plumbline_task_queue_size` | gauge | `type`, `executor` | Tasks that wait | EE-048 |
| `plumbline_tasks_total` | counter | `type`, `action`, `result` | Tasks by result: `success`, `failed` and `cancelled` as in `task_history.result` ([Section 3.2](03-data-model.md)), and `retried` for a failure that is not final. `type` is `task.type` and `action` is `task.action` ([Section 4.10](04-discovery-scheduling.md)) | EE-048 |
| `plumbline_task_duration_seconds` | histogram | `type`, `action` | Task run time | — |
| `plumbline_retention_deleted_total` | counter | `target` | Rows or log objects that a cleanup of `plumbline-api` deleted. `target`: `log` (the log objects of the task `log-expire`), `ui_session` and `api_key` (the task `session-expire`), `webhook_inbox` (the inbox cleanup of [Section 3.6](03-data-model.md)). The series of each target exists with 0 from the start. | EE-102, EE-103 |
| `plumbline_retention_last_success_timestamp_seconds` | gauge | `task` | End of the last cleanup of this replica without errors. `task`: `log-expire`, `session-expire`, `inbox-cleanup` (the hourly delete of the inbox worker, which has no task row). The series of a task is absent until the first such cleanup of the replica. | EE-102, EE-103 |
| `plumbline_ingest_total` | counter | `kind`, `result` | Job uploads. `kind`: `log`, `report`, `repo-cache`, `stats`. `result`: `stored`, `kept-old`, `too-large` (`413` `upload-too-large`), `invalid` (`400` `invalid-body`, `415`, and `422` `content-sha256-mismatch`), `unauthorized` (`401`), `conflict` (`409`, for example `attempt-not-active`), `error`. [Section 7.5](07-api-reporting-events.md) gives the codes. | EE-063 |
| `plumbline_ingest_bytes_total` | counter | `kind` | Bytes of the accepted uploads | — |
| `plumbline_repo_cache_requests_total` | counter | `result` | Repository cache reads of jobs (`hit`, `miss`) | EE-233 |
| `plumbline_job_peak_memory_bytes` | histogram | `class` | Not exported in version 1. The wrapper reports no memory value, and `job_history.peak_memory_bytes` stays `NULL` ([Section 3.2.6](03-data-model.md)). The recording rules of Section 10.4.9 give the memory and the CPU of each job from the kubelet series of the Pod (ADR-031). | EE-200 |
| `plumbline_job_peak_disk_bytes` | histogram | `class` | Work disk use at the end of the run: `job_result.disk_used_bytes`, the largest `usedBytes` of the stats upload. `plumbline-api` observes it at the upload ([Section 7.5](07-api-reporting-events.md)). It is a lower bound of the peak, because the CLI deletes its clone before the wrapper measures ([Section 5.3.5](05-execution.md)). | EE-068 |
| `plumbline_job_disk_warnings_total` | counter | `class` | Disk use above the warning threshold | EE-068 |
| `plumbline_job_upstream_requests_total` | counter | `host` | Upstream requests that the CLI statistics report, by host (I-08) | — |
| `plumbline_job_http_revalidated_total` | counter | `host` | `304` answers that the CLI used again, from `HTTP cache statistics` ([Section 6.10](06-depot.md)) | — |
| `plumbline_job_datasource_cache_total` | counter | `datasource`, `registry_host`, `action` | L1 actions `hit`, `miss`, `set`, `skip`, from `Datasource cache statistics` (Section 6.10) | EE-234 |
| `plumbline_auth_requests_total` | counter | `scheme`, `result` | Authentication checks. `scheme`: the `Principal.Kind` values of [Section 8.1](08-auth-rbac-ui.md) (`server-secret`, `api-key`, `platform-token`, `ui-session`) and `job-token`. `result`: `ok`, `denied`, `invalid`. | EE-167 to EE-174 |
| `plumbline_rbac_cache_requests_total` | counter | `cache`, `result` | RBAC cache use (`identity`, `scope`; `hit`, `miss`) | EE-175 |
| `plumbline_ui_sessions` | gauge | — | Sessions that did not expire | EE-178 |
| `plumbline_graphql_requests_total` | counter | `endpoint`, `result` | GraphQL requests. `endpoint`: `system`, `org`, `repo`. `result`: `ok`, `error`, `rejected-depth`, `rejected-cost`. | EE-164 |
| `plumbline_events_backlog` | gauge | `stream`, `sink` | Events that wait for a sink | EE-194 |
| `plumbline_events_oldest_undelivered_seconds` | gauge | `stream`, `sink` | Age of the oldest event that waits for a sink | EE-194 |
| `plumbline_events_published_total` | counter | `stream`, `sink` | Published events (`raw`, `typed`) | EE-196 |
| `plumbline_events_dropped_total` | counter | `stream`, `sink` | Lost events that the publisher drops: chunks with `raw_pending` that it skips after the 7-day bound (`stream="raw"`), poison items, and the items of a sink that is no longer configured. The controller counts the rows and chunks that the cleanup deletes (Section 10.4.5). | ADR-015, ADR-039 |
| `plumbline_events_sink_errors_total` | counter | `sink`, `code` | Failed deliveries to a sink | EE-195 |
| `plumbline_remediate_scans_total` | counter | `result` | Results of the `remediate-scan` tasks | EE-214 |
| `plumbline_suspect_push_total` | counter | — | Suspect pushes that the inbox worker saw: a push of the Plumbline bot to a default branch that is not the merge of a pull request of the bot ([Section 11.5](11-security.md), [Section 4.5](04-discovery-scheduling.md), ADR-034). The series exists with 0 from the start. | — |

The two job statistics histograms use data from the VM. A job can send false values. Use them only to size the classes. (Design decision.)

The ingest field checks of [Section 7.6](07-api-reporting-events.md) write warnings to the log of `plumbline-api` only. No metric counts them. A refused upload counts in `plumbline_ingest_total` with its `result`. (Design decision.)

The two retention metrics have the names and the labels of Section 10.4.5. `plumbline-api` exports the targets and the tasks of its own cleanups. The controller exports the targets and the task of its task `retention`. Thus each target and each task comes from one role only. A run of the task `log-expire` or `session-expire` runs on one API replica at a time. Each API replica runs `inbox-cleanup` (its inbox worker). Use `sum by (target)` for the deleted rows and `max by (task)` over the replicas for the last success. (Design decision.)
### 10.4.5 Metrics of `plumbline-controller`

The leader exports the job and dispatch metrics. A standby exports only the metrics of all roles, `plumbline_leader` and `plumbline_token_operations_total`.

| Metric | Type | Labels | Meaning | EE row |
| --- | --- | --- | --- | --- |
| `plumbline_leader_epoch` | gauge | `lease` | Epoch of the lease that this replica holds | U-18 |
| `plumbline_leader_changes_total` | counter | `lease` | Lease takes by this replica | U-18 |
| `plumbline_scheduler_fires_total` | counter | `scheduler`, `result` | Cron fires. `result`: `fired`, `duplicate`, `replayed`, `skipped`. | EE-031, EE-032 |
| `plumbline_scheduler_next_fire_timestamp_seconds` | gauge | `scheduler` | Next due time of each cron | EE-031 |
| `plumbline_app_sync_last_success_timestamp_seconds` | gauge | — | End of the last App Sync without errors. At each lease take, the leader sets it from the newest `app-sync` row with result `success` in `task_history`. The start-up App Sync also writes such a row ([Section 4.2.7](04-discovery-scheduling.md)). | EE-014 |
| `plumbline_app_sync_duration_seconds` | histogram | `mode` | App Sync time (`bulk`, `batch`) | EE-017 |
| `plumbline_appsync_unassigned_installations` | gauge | — | Installations of the last App Sync of the current lease term whose account is in no `tenants[].orgs` list. App Sync makes no `org` row for them (ADR-026, [Section 4.2](04-discovery-scheduling.md)). The gauge has no series until the first App Sync of the term. | EE-014 |
| `plumbline_job_wait_time` | summary | — | Seconds from enqueue to the claim. Quantiles 0.5, 0.9, 0.99. | EE-205 |
| `plumbline_job_wait_seconds` | histogram | `pool`, `queue_type` | Same value as a histogram | EE-205 |
| `plumbline_dispatch_total` | counter | `pool`, `result` | Dispatch steps: `claimed`, `pod-created`, `released` (a quota refusal or an API server that is not available) and `create-failed` (an admission denial or an object that is not valid). Section 10.1.2 gives the three create cases (ADR-026). | EE-059 |
| `plumbline_dispatch_held` | gauge (0 or 1) | `gate` | 1 while a gate holds dispatch. Gates: `cluster-cap`, `pool-cap`, `tenant-cap`, `start-rate`, `rate-hold`, `content-limit`, `depot-http`, `depot-kv-cold`, `job-image`, `config-check`, `kube-api`, `quota`, `paused`. | EE-013 |
| `plumbline_config_check_state` | gauge (0 or 1) | `pool`, `state` | State of the configuration check of the current checksum of each pool ([Section 5.16](05-execution.md), ADR-025). One series for each pool and state. The series of the current state is 1. | — |
| `plumbline_job_capacity` | gauge | — | Effective cluster cap | EE-090 |
| `plumbline_kata_nodes` | gauge | `state` | Kata nodes (`ready`, `schedulable`) | EE-090 |
| `plumbline_jobs_active` | gauge | `pool`, `state` | Active jobs (`claimed`, `starting`, `running`, `finishing`) | EE-076 |
| `plumbline_jobs_oldest_active_seconds` | gauge | — | Age of the oldest active job | EE-075 |
| `plumbline_job_pod_pending_seconds` | histogram | `pool` | Pod create to container start (T1) | — |
| `plumbline_job_startup_seconds` | histogram | `pool` | Pod create to the first CLI log line (T1) | — |
| `plumbline_job_info` | gauge (1) | `job_pod`, `job_id`, `class` | One series for each active job that has a Pod. `job_pod` is the name of the job Pod. The series ends when the job ends. The recording rules of Section 10.4.9 join it with the kubelet series of the Pod (ADR-031). | EE-200 |
| `plumbline_jobs_total` | counter | `pool`, `reason`, `outcome` | Finished jobs. `outcome` is the Plumbline outcome of [Section 5.9](05-execution.md). | EE-077 |
| `plumbline_job_flags_total` | counter | `flag` | Finished jobs that have an outcome flag: `child-oom`, `logged-errors`, `ingest-timeout`, `no-report` (ADR-026, Section 5.9). A job with two flags counts in two series. | EE-077 |
| `plumbline_job_duration_seconds` | histogram | `pool`, `class`, `outcome` | Job run time | — |
| `plumbline_job_wrapper_input_refused_total` | counter | `pool` | Jobs whose wrapper refused the job input with exit code 80 (rule 10 of [Section 5.9.3](05-execution.md), ADR-035). The series of each pool exists with 0 from the start. | — |
| `plumbline_job_retries_total` | counter | `pool`, `cause` | Retries (`infra-failure`, `access-token-error`) | EE-075 |
| `plumbline_repo_infra_failure_repeats_total` | counter | `pool` | One increase each time a repository gets its second infrastructure failure in a row (ADR-022) | — |
| `plumbline_token_operations_total` | counter | `op`, `result` | Token mints and revokes of this process (`mint`, `revoke`; `ok`, `expired`, `error`). Each replica exports it, also without the lease. The series exist with 0 from the start of the role. | EE-003 |
| `plumbline_github_rate_remaining` | gauge | `org`, `resource` | Last `GET /rate_limit` value (`core`, `graphql`) | EE-013 |
| `plumbline_github_rate_limit` | gauge | `org`, `resource` | Limit of the same snapshot | EE-013 |
| `plumbline_github_rate_reset_timestamp_seconds` | gauge | `org`, `resource` | Reset time of the same snapshot | EE-013 |
| `plumbline_rate_hold_active` | gauge (0 or 1) | `org` | 1 while the budget hold applies | EE-013 |
| `plumbline_github_content_creations` | gauge | `org`, `window` | Content-creation count in the window (`1m`, `1h`) | — |
| `plumbline_host_rule_value` | gauge | `host`, `option` | Last computed value of a host-rule option, for example `concurrentRequestLimit` ([Section 6.7](06-depot.md)) | — |
| `plumbline_kube_requests_total` | counter | `verb`, `resource`, `code` | Kubernetes API calls of the controller | — |
| `plumbline_log_capture_bytes_total` | counter | — | Bytes of stdout that the controller stored | EE-097 |
| `plumbline_log_capture_errors_total` | counter | `kind` | Log capture errors (`follow`, `store`) | EE-097 |
| `plumbline_depot_kv_up` | gauge (0 or 1) | — | 1 if the last `INFO` read worked | EE-234 |
| `plumbline_depot_kv_used_memory_bytes` | gauge | — | Valkey `used_memory` | EE-234 |
| `plumbline_depot_kv_maxmemory_bytes` | gauge | — | Valkey `maxmemory` | EE-234 |
| `plumbline_depot_kv_evicted_keys_total` | counter | — | Valkey `evicted_keys` | EE-234 |
| `plumbline_depot_kv_evicted_clients_total` | counter | — | Valkey `evicted_clients`: connections that Valkey closed at `maxmemory-clients` | ADR-040 |
| `plumbline_depot_kv_rejected_connections_total` | counter | — | Valkey `rejected_connections`: connections that Valkey refused at `maxclients` | ADR-040 |
| `plumbline_depot_kv_keyspace_hits_total` | counter | — | Valkey `keyspace_hits` | EE-234 |
| `plumbline_depot_kv_keyspace_misses_total` | counter | — | Valkey `keyspace_misses` | EE-234 |
| `plumbline_depot_kv_restarts_total` | counter | — | Changes of the Valkey `run_id` | ADR-009 |
| `plumbline_depot_kv_acl_users` | gauge | — | Per-job ACL users | ADR-009 |
| `plumbline_depot_kv_acl_operations_total` | counter | `op`, `result` | ACL operations (`create`, `delete`, `recreate`) | ADR-009 |
| `plumbline_retention_deleted_total` | counter | `target` | Rows that the task `retention` deleted. `target`: the tables of the controller cleanups of [Section 3.6](03-data-model.md). Section 10.4.4 gives the targets of `plumbline-api`. | EE-102, EE-103 |
| `plumbline_retention_last_success_timestamp_seconds` | gauge | `task` | End of the last cleanup without errors. `task`: `retention`. Section 10.4.4 gives the tasks of `plumbline-api`. | EE-102, EE-103 |
| `plumbline_tasks_total` | counter | `type`, `action`, `result` | Tasks of the executor `controller` by action and result. Examples of `action` are `app-sync`, `schedule-fire` and `retention` ([Section 4.10](04-discovery-scheduling.md)). The names, the labels and the values are those of Section 10.4.4. | EE-048 |
| `plumbline_task_duration_seconds` | histogram | `type`, `action` | Run time of the tasks of the executor `controller`, as in Section 10.4.4 | — |
| `plumbline_events_dropped_total` | counter | `stream`, `sink` | Lost events that the history cleanup deletes: `event_outbox` rows that still named the sink in `pending_sinks` (`stream="typed"`), and chunks with `raw_pending` that the publisher never reached (`stream="raw"`, `sink="kafka"`, [Section 3.6](03-data-model.md)) | ADR-015, ADR-039 |
| `plumbline_db_table_bytes` | gauge | `table` | `pg_total_relation_size` of each table of the schema `plumbline`, read each 10 min (initial) with the query of [Section 3.9.2](03-data-model.md) | EE-092 |

`plumbline_token_operations_total` counts the token operations of the process, not of the lease term. A revoke in back-off goes on after a lease loss until the token expires or the process stops ([Section 5.5](05-execution.md)). Its tries still count, and the replica exports them without the lease. Thus each controller replica exports the counter, and the alert `PlumblineTokenRevokeFailed` takes the sum of the replicas (Section 10.5). (Design decision.)

The controller reads Valkey `INFO` itself with its admin connection (I-03). Plumbline thus needs no separate Valkey exporter image. (Design decision of this section.) The `plumbline_depot_kv_*` gauges have no series before the first `INFO` read. (Design decision.)

The `depot-kv` series have these rules (design decision, ADR-036):

- `plumbline_depot_kv_evicted_keys_total`, `plumbline_depot_kv_evicted_clients_total`, `plumbline_depot_kv_rejected_connections_total`, `plumbline_depot_kv_keyspace_hits_total` and `plumbline_depot_kv_keyspace_misses_total` export the raw value of the last `INFO` read. A Valkey restart sets them to 0. `rate()` treats this as a counter reset.
- `plumbline_depot_kv_up` is 1 after one good `INFO` read and 0 after 2 failed reads in a row. While it is 0, the other series keep their last value.
- `plumbline_depot_kv_acl_users` is the count of the `plb-job-*` names in the last `ACL USERS` answer. The admin user does not count.
- At the end of a lease term, the replica removes the `plumbline_depot_kv_*` gauges and the five raw counters, because a standby does not export them. With `depot.kv.enabled: false`, the controller opens no connection and exports no `plumbline_depot_kv_*` series.

### 10.4.6 Metrics of `depot-http`

[Section 6.10](06-depot.md) uses these names for the depot measurements.

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `plumbline_depot_http_requests_total` | counter | `host`, `result` | Client requests. `result`: `hit`, `miss`, `revalidated`, `stale`, `coalesced`, `bypass`, `negative`, `refused`, `error`. `error` is a client request that ended with `502` or `504` ([Section 6.10](06-depot.md)). `refused` also counts a request with a credential header, which gets `400` `credentials-not-allowed` (ADR-030). A request whose client goes away before `depot-http` answers is not counted. (Design decision.) |
| `plumbline_depot_http_bytes_total` | counter | `host`, `result` | Bytes sent to clients |
| `plumbline_depot_http_upstream_requests_total` | counter | `host`, `code` | Requests to upstreams |
| `plumbline_depot_http_upstream_duration_seconds` | histogram | `host` | Upstream request time |
| `plumbline_depot_http_upstream_inflight` | gauge | `host` | Upstream requests in flight |
| `plumbline_depot_http_budget_wait_seconds` | histogram | `host` | Wait time in the per-host budget for misses |
| `plumbline_depot_http_cache_bytes` | gauge | — | Bytes on the cache volume |
| `plumbline_depot_http_cache_limit_bytes` | gauge | — | Configured cache size |
| `plumbline_depot_http_evictions_total` | counter | — | Entries that the LRU deleted |
| `plumbline_depot_http_purges_total` | counter | `scope` | Admin deletes of cache entries (`url`, `host`) |
| `plumbline_mc_proxy_requests_total` | counter | `path`, `code` | Merge Confidence proxy requests (OD-4). `path`: `availability`, `json`, `refused`. |
| `plumbline_mc_proxy_coalesced_total` | counter | — | Requests that joined a request in flight (single flight) |
| `plumbline_mc_proxy_upstream_duration_seconds` | histogram | — | Request time to the Mend API |

### 10.4.7 Label values and buckets

| Label | Values |
| --- | --- |
| `role` | `webhook`, `api`, `controller`, `depot-http` |
| `listener` | `api` (8080), `job-api` (8444), `https` (EE-206 listener), `mirror` (8443), `admin` (8445), `metrics` (9090) |
| `queue_type`, `schedule` | `schedule-all`, `schedule-hot`, `schedule-cold`, `schedule-capped`, `requested` (EE-035). The four `schedule-*` reasons map to their own value. All other reasons map to `requested`. |
| `queue` | Worker queue names ([Section 4.8](04-discovery-scheduling.md)); the effective queue of each job (U-24) |
| `pool`, `class` | Pool names of the YAML file; `s`, `m`, `l` |
| `reason` | The 23 job reasons of EE-033 |
| `outcome` | The Plumbline outcome values of Section 5.9 |
| `flag` | `child-oom`, `logged-errors`, `ingest-timeout`, `no-report` (ADR-026) |
| `state` of `plumbline_config_check_state` | `pending`, `running`, `passed`, `failed`, `error` (Section 5.16) |
| `job_pod`, `job_id` | Only on `plumbline_job_info`: the Pod name and the job ID of an active job |
| `scheduler` | The `scheduler_state.name` values of [Section 3.2.8](03-data-model.md): `app-sync`, `schedule-hot`, `schedule-cold`, `schedule-capped`, `schedule-all`, `log-cleanup`, `history-cleanup`, `rollup-repair`, `remediate-scan`, and the rule schedulers `<scheduler>-<rule name>` of [Section 4.4](04-discovery-scheduling.md) |
| `table` | Table names of the schema `plumbline` ([Section 3.2](03-data-model.md)) |
| `stream`, `sink` | `stream`: `raw`, `typed`. `sink`: `log`, `http`, `kafka`. A series exists only for a valid pair: `typed` with each configured sink, `raw` only with `kafka` (Section 7.9). For `stream="raw"`, `plumbline_events_dropped_total` counts chunks for expired, undecodable and cleanup drops, and lines for poison lines; `plumbline_events_published_total` counts lines. Each `plumbline-api` replica computes the two backlog gauges from the database with the 15 s cache of Section 10.4.4; the value is 0 without items, and a failed read removes the series until a read succeeds. (Design decision, ADR-039.) |
| `code` of `plumbline_events_sink_errors_total` | `http`: `429`, `500`, `502`, `503`, `504`, `3xx` (a redirect, which the sink refuses), `4xx` (another `4xx`), `5xx` (another `5xx`), `network` (each other failure: no connection, a TLS error, an answer that is not HTTP or that has a status outside 200 to 599, or a batch that the sink cannot encode), `timeout`. `kafka`: the lower-case name of a known Kafka error code (for example `message_too_large`), `network`, `timeout`, `decode` (a chunk that does not decode), `other`. `log`: `write`. (Design decision, ADR-039.) |
| `endpoint`, `result` of `plumbline_graphql_requests_total` | `endpoint`: `system`, `org`, `repo`. `result`: `ok` (ran without errors), `error` (a parse, validation or operation error, an execution error, the time limit, `BAD_REQUEST`, a fault before the operation (`500`), the wait for a free place included), `rejected-depth`, `rejected-cost` (above the complexity limit, or above the memory budget during the operation). Only requests that reach the engine count: after the authentication, the API switches and the body limit ([Section 7.7](07-api-reporting-events.md)). (Design decision, ADR-039.) |
| `path` of `plumbline_mc_proxy_requests_total` | `availability`, `json`, `refused` (each answer of the proxy that is not a forwarded request: a refused method or path). While the proxy is off, it counts nothing ([Section 6.12](06-depot.md)). (Design decision, ADR-039.) |
| `result` of `plumbline_remediate_scans_total` | `success`, `first-scan`, `failed`, each set to 0 at the start of each `plumbline-api` replica. `failed` counts each failed attempt, also the end below schema 3 and an archive above the cap. `first-scan`: each ecosystem of the run was a first scan, so step 6 enqueued nothing; the re-drive of step 8 can still enqueue ([Section 4.11.3](04-discovery-scheduling.md)). `success`: each other completed run, also a mix of first and normal scans. A run that finds the scheduler off for all tenants counts nothing ([Section 4.11](04-discovery-scheduling.md)). (Design decision, ADR-039.) |

| Histogram | Buckets (initial) |
| --- | --- |
| `plumbline_job_duration_seconds` | 30, 60, 120, 300, 600, 900, 1200, 1800, 2400, 3000 |
| `plumbline_job_wait_seconds` | 1, 5, 10, 30, 60, 300, 900, 1800, 3600, 7200, 14400 |
| `plumbline_job_pod_pending_seconds`, `plumbline_job_startup_seconds` | 1, 2, 5, 10, 20, 30, 60, 120, 300 |
| `plumbline_job_peak_memory_bytes` (not exported in version 1; kept for a later version) | 512Mi, 1Gi, 2Gi, 3Gi, 4Gi, 6Gi, 8Gi |
| `plumbline_job_peak_disk_bytes` | 1Gi, 2Gi, 4Gi, 8Gi, 12Gi, 18Gi, 24Gi |
| All other duration histograms | The default buckets of `prometheus/client_golang` |

The EE documentation does not name the label of the queue type in `mend_renovate_queue_size` (EE-201). It lists the values `schedule-all`, `schedule-hot`, `schedule-cold`, `schedule-capped` and `requested`. Plumbline uses the label `queue_type`. The EE documentation also gives no unit for `mend_renovate_job_wait_time` (EE-205). Plumbline uses seconds.

### 10.4.8 EE metric names through recording rules (ADR-011)

Plumbline never exports the EE metric names (ADR-011). The `ee` compatibility mode does not change metric names. The chart contains this PrometheusRule. It records the five EE names in Prometheus. Thus a KEDA object or a dashboard that reads Prometheus can use the EE names (EE-203 KEDA examples).

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: plumbline-ee-metric-names
  namespace: monitoring
  labels:
    app.kubernetes.io/part-of: kube-prometheus-stack
    release: h3xinfra-monitoring-main
spec:
  groups:
    - name: plumbline-ee-metric-names.rules
      interval: 30s
      rules:
        # Two API replicas export the same gauge values: take the maximum.
        - record: mend_renovate_queue_size
          expr: max by (queue_type) (plumbline_queue_size)
        - record: mend_renovate_queue_max_wait
          expr: max by (queue_type) (plumbline_queue_max_wait)
        - record: mend_renovate_worker_queue_size
          expr: max by (queue, schedule, status) (plumbline_worker_queue_size)
        - record: mend_renovate_worker_queue_max_wait
          expr: max by (queue, schedule) (plumbline_worker_queue_max_wait)
        # Only the leader observes the summary. After a leader change the
        # new leader starts at zero; sums over the replicas stay correct.
        - record: mend_renovate_job_wait_time
          expr: max by (quantile) (plumbline_job_wait_time)
        - record: mend_renovate_job_wait_time_sum
          expr: sum(plumbline_job_wait_time_sum)
        - record: mend_renovate_job_wait_time_count
          expr: sum(plumbline_job_wait_time_count)
```

The h3xinfra values put the rule in the namespace `monitoring` with the labels of the `22-monitoring` rules (`terraform/layers/22-monitoring/gha-runners-monitoring.tf:L5-L14`). The Prometheus of the cluster selects all PrometheusRules (`ruleSelectorNilUsesHelmValues: false`, `terraform/layers/22-monitoring/kube-prometheus-stack-values.yaml:L299`).

### 10.4.9 CPU and memory of each job (EE-200, ADR-031)

Plumbline gives the resource use of each job from three sources (design decision):

| Value | Source | Where |
| --- | --- | --- |
| CPU | The kubelet cAdvisor series `container_cpu_usage_seconds_total` of the Pod sandbox | Recording rules of this section |
| Memory | The kubelet cAdvisor series `container_memory_working_set_bytes` of the Pod sandbox | Recording rules of this section |
| Disk | The stats upload of the wrapper | `plumbline_job_peak_disk_bytes` (Section 10.4.4) |

- The Pod sandbox series is the series of the Pod with the label `container=""`. For a Kata Pod, its cgroup holds the VM process. Thus the values contain the VM overhead. (Inference. Test T8 confirms the series and its labels for Kata Pods.)
- The values come from the node, not from the job VM. A job cannot change them.
- `plumbline_job_info` gives the job ID and the size class of each Pod (Section 10.4.5). Its label for the Pod name is `job_pod`, not `pod`.
- The reason: Prometheus sets the target label `pod` to the controller Pod. With `honorLabels: false`, a metric label `pod` becomes `exported_pod`, and a join on `pod` matches nothing.
- The metric label `endpoint` of Section 10.4.2 has the same collision: the Prometheus Operator sets the target label `endpoint` to the port name `metrics`. The ServiceMonitor `plumbline` therefore has two `metricRelabelings`. The first copies `exported_endpoint` into `endpoint` (regex `(.+)`); the second drops `exported_endpoint`. A series without the label keeps the target value.
- The rules copy `job_pod` into `pod` with `label_replace`. Then they join the two series by the label `pod`.
- `job_history.peak_memory_bytes` stays `NULL` in version 1 ([Section 3.2.6](03-data-model.md)). Prometheus holds the history of the series.
- Each job adds one series to each of the first three rules. Not measured: the series count at the design ceiling of Section 10.2.3.

The PrometheusRule `plumbline` of the chart has this group (Section 10.9.2). The namespace of the job Pods is `plumbline-jobs` (ADR-019).

```yaml
groups:
  - name: plumbline-job-resources
    interval: 30s
    rules:
      # CPU cores that each active job uses now.
      - record: plumbline:job_cpu_usage_cores:rate5m
        expr: |
          sum by (job_id, class) (
            max by (pod) (rate(container_cpu_usage_seconds_total{namespace="plumbline-jobs", container=""}[5m]))
            * on (pod) group_left (job_id, class)
              max by (pod, job_id, class) (label_replace(plumbline_job_info, "pod", "$1", "job_pod", "(.+)"))
          )
      # CPU seconds that each job used since its Pod started.
      - record: plumbline:job_cpu_seconds
        expr: |
          sum by (job_id, class) (
            max by (pod) (container_cpu_usage_seconds_total{namespace="plumbline-jobs", container=""})
            * on (pod) group_left (job_id, class)
              max by (pod, job_id, class) (label_replace(plumbline_job_info, "pod", "$1", "job_pod", "(.+)"))
          )
      # Memory working set of each active job.
      - record: plumbline:job_memory_working_set_bytes
        expr: |
          max by (job_id, class) (
            max by (pod) (container_memory_working_set_bytes{namespace="plumbline-jobs", container=""})
            * on (pod) group_left (job_id, class)
              max by (pod, job_id, class) (label_replace(plumbline_job_info, "pod", "$1", "job_pod", "(.+)"))
          )
      # Largest memory working set of the active jobs of each size class.
      - record: plumbline:job_memory_working_set_bytes:max_by_class
        expr: max by (class) (plumbline:job_memory_working_set_bytes)
```

The memory peak of one job is `max_over_time(plumbline:job_memory_working_set_bytes{job_id="<jobId>"}[1h])`. The working set is a sample each 30 s. A short peak between two samples does not show. Use these values to size the classes, together with the outcome `kernel-out-of-memory`.

Sources: ADR-010, ADR-011, ADR-015, ADR-019, ADR-022, ADR-023, ADR-025, ADR-026, ADR-030, ADR-031, ADR-034, ADR-036, ADR-037, ADR-038; ADR-039; OD-4; Appendix A; I-03, I-08 (Section 2.5); r1 EE-013, EE-033, EE-035, EE-043, EE-068, EE-092, EE-113, EE-198 to EE-205, U-24; r2 §7.5; r3 §5.11, §7; P1 §7.8; P2 §6.8, §7.11; Renovate spec Section 6.11; Sections 3.2.8, 3.6, 3.9.2, 5.5.3, 6.10, 7.6, 7.9, 12.2.6, 12.7.1; `renovate-ce-ee/docs/prometheus-metrics.md:L1-L154`; `renovate-ce-ee/docs/openapi-enterprise.yaml:L59-L71` (`/metrics` without security); `renovate-ce-ee/docs/openapi-enterprise.yaml:L2528-L2553` (23 job reasons); `terraform/layers/22-monitoring/gha-runners-monitoring.tf:L1-L24`; `terraform/layers/22-monitoring/kube-prometheus-stack-values.yaml:L287-L300`.

## 10.5 Alerts

### 10.5.1 Alert list

The thresholds and `for` values are initial. The owner sets the final values (P2 §10.5). Alertmanager sends the alerts to Telegram (Renovate spec Section 10.1). Each alert names its runbook in Section 10.10.

| Alert | Condition | Severity | Runbook |
| --- | --- | --- | --- |
| `PlumblineNoLeader` | No replica holds the lease `controller` for 2 min. | critical | Section 10.10.1 |
| `PlumblineDispatchHeld` | A gate other than a capacity cap holds dispatch for 30 min. | warning | Section 10.10.2 |
| `PlumblineQueueMaxWaitHigh` | The oldest entry of a queue type waits more than 2 h for 15 min. | warning | Section 10.10.2 |
| `PlumblineQueueWithoutPool` | A worker queue has `pending` jobs and no pool lists it, for 15 min (EE-057). | warning | Section 10.10.2 |
| `PlumblineConfigCheckFailed` | The configuration check of a pool has the state `failed` or `error` for 10 min ([Section 5.16](05-execution.md), ADR-025). The pool starts no job. | warning | Section 10.10.2 |
| `PlumblineNoValidWebhook` | No delivery with a valid signature for 24 h. The owner sets N (EE-043). | warning | Section 10.10.3 |
| `PlumblineWebhookInboxBacklog` | The oldest inbox row waits more than 5 min, for 10 min. | warning | Section 10.10.3 |
| `PlumblineSchedulerLate` | A cron fire is more than 10 min late, for 5 min. | warning | Section 10.10.4 |
| `PlumblineAppSyncStale` | No App Sync without errors for 9 h (two EE intervals and 1 h). | warning | Section 10.10.4 |
| `PlumblineJobInfraFailuresRepeated` | A repository got two infrastructure failures in a row (ADR-022). | warning | Section 10.10.5 |
| `PlumblineJobPodCreateDenied` | An admission policy denied a job Pod, or the API server refused the object as not valid, in the last 15 min (ADR-026). | warning | Section 10.10.5 |
| `PlumblineJobStuck` | An active job is older than 3900 s (3000 s deadline, 300 s `maxPending`, 600 s margin), for 5 min. | warning | Section 10.10.5 |
| `PlumblineJobFailureRatioHigh` | More than half of the jobs of a pool in 6 h end without `success`, `cancelled` or `purged`, with 4 jobs or more. | warning | Section 10.10.6 |
| `PlumblineTokenRevokeFailed` | A token revoke failed in the last 15 min. | warning | Section 10.10.7 |
| `PlumblineRateHoldLong` | The GitHub budget hold applies to an organization for 1 h. | warning | Section 10.10.8 |
| `PlumblineDepotHttpDown` | No `depot-http` target is up for 5 min. Dispatch stops. | critical | Section 10.10.9 |
| `PlumblineDepotUpstreamErrors` | More than 10 % of the client requests for one host end with `error`, for 15 min. The alert needs 20 requests or more in 15 min ([Section 6.10](06-depot.md)). | warning | Section 10.10.9 |
| `PlumblineDepotKvDown` | The controller cannot read Valkey `INFO` for 5 min. | warning | Section 10.10.10 |
| `PlumblineDepotKvEvictions` | Valkey deletes keys to free memory: the 1 h rate of `evicted_keys` stays above 0 for 1 h (Section 6.10). | warning | Section 10.10.10 |
| `PlumblineDepotKvClientsClosed` | In 15 min, Valkey closed or refused more than 10 connections at its limits for the memory and the number of the connections (Section 6.2). | warning | Section 10.10.10 |
| `PlumblineEventsBacklog` | The oldest event for a sink waits more than 1 h, for 15 min. | warning | Section 10.10.11 |
| `PlumblineEventsDropped` | The retention or the publisher deleted an event without delivery in the last 1 h. | warning | Section 10.10.11 |
| `PlumblineConfigMismatch` | The roles report more than one configuration hash for 1 h. | warning | Section 10.10.17 |
| `PlumblineTlsCertificateExpiring` | A Plumbline TLS certificate expires in less than 14 days, for 1 h. | warning | Section 10.10.12 |
| `PlumblineMergeConfidenceErrors` | The Mend API gave a `403` or a `5xx` through the proxy in the last 15 min. | warning | Section 10.10.13 |
| `PlumblineJobApiAuthFailures` | More than 10 failed job-token checks in 15 min ([Section 11.5](11-security.md)). | warning | Section 10.10.14 |
| `PlumblineSuspectPush` | The Plumbline bot pushed to a default branch without a merged pull request of the bot, in the last 1 h (TM-28, Section 11.5, ADR-034). The alert fires on the first push. It is the detection for the direct push path. The ruleset of Section 11.5 closes the pull request path: a change of a workflow file needs a review of the owner. | critical | Section 10.10.18 |
| `PlumblineWrapperInputRefused` | The wrapper of a job refused its input with exit code 80, in the last 15 min ([Section 5.9](05-execution.md), ADR-035). | warning | Section 10.10.19 |
| `PlumblineRemediateScanFailed` | 3 or more failed OSV scans in 3 h and no completed scan in the same 3 h ([Section 4.11](04-discovery-scheduling.md), ADR-039). | warning | Section 10.10.23 |
| `PlumblineConnectionsRefused` | A listener of a role closed more than 10 connections above its limit in 15 min ([Section 7.1](07-api-reporting-events.md), ADR-040). | warning | Section 10.10.24 |

These current alerts of the cluster also cover Plumbline. Plumbline adds no copy of them:

| Alert | Source | Plumbline part |
| --- | --- | --- |
| `KubePodNotReady`, `KubeDeploymentReplicasMismatch` | kube-prometheus-stack rules for all namespaces (`gha-runners-rules.yaml:L1-L12` comment) | All Pods and Deployments |
| `CNPGPrimaryWithoutReplica`, `CNPGStandbyReceiverDown`, `CNPGReplicationLag`, `CNPGMetricsUnavailable`, `CNPGMetricsMissing` | `terraform/layers/22-monitoring/cnpg-replication-rules.yaml` | `plumbline-pg`, after the owner adds `plumbline-system` to `namespaceSelector.matchNames` of the CNPG PodMonitor (`cnpg-monitoring.tf:L16`; [Section 12.7.1](12-h3xinfra-deployment.md)) |
| `PostgresLogicalBackupFailed`, `PostgresLogicalBackupOverdue` | `terraform/layers/22-monitoring/postgres-backup-rules.yaml` | `plumbline-pg`, after Section 10.8 adds the target |
| `LonghornBackupFailed`, `LonghornBackupTooOld` | `terraform/layers/22-monitoring/backup-rules.yaml` | The volumes of `plumbline-pg` and `depot-http` |
| `CertManagerCertificateNotReady`, `CertManagerCertificateExpiringSoon` | `terraform/layers/22-monitoring/platform-health-rules.yaml` | The certificates of the internal CA |
| `KubeAPIServerQuorumLost` | `platform-health-rules.yaml` | Kubernetes API outage |
| `KubeNodeNotReady` | `node-health-rules.yaml` | A Kata node that went down |
| `NodeRootFilesystemLow` | `node-health-rules.yaml` at private `origin/main` `ed707d8` (L55-L70) | Disk of the Kata nodes |

### 10.5.2 PrometheusRule

The owner can test the rules with `promtool test rules` in the style of `tests/monitoring/backup.test.yaml` (test DT-08, [Section 12.7.1](12-h3xinfra-deployment.md)).

The rule `PlumblineDepotHttpDown` reads `up{job="depot-http"}`. The Prometheus Operator sets `job` to the name of the Service when the ServiceMonitor has no `jobLabel`. (Inference: the chart names the Service `depot-http`. DT-08 checks the label with a rendered ServiceMonitor.) The headless Service `depot-http-headless` has no port `metrics`. Thus the ServiceMonitor makes no second target for a replica, and each replica has this `job` value.

The chart writes the namespace of `depot-http` into the expression of `PlumblineDepotHttpDown` from a template. The value is the release namespace when the release renders `depot-http`; else the namespace of the host of an inline `depot.http.adminUrl`; else `plumbline`, the namespace of the default `depot.http.adminUrl`. The block below shows the h3xinfra value `namespace="plumbline"`. The chart test that compares the rendered rules with this block allows this one value. (Design decision, ADR-036.)

Alerts on the first event (design decision):

- An alert of the form `increase(<counter>[w]) > 0` needs two samples of the series. A series that starts with the value 1 does not fire it.
- The counters of these alerts have fixed label sets, so each series exists with 0 from the start (Section 10.4.1): `PlumblineJobInfraFailuresRepeated`, `PlumblineJobPodCreateDenied`, `PlumblineTokenRevokeFailed`, `PlumblineJobApiAuthFailures`, `PlumblineSuspectPush`, `PlumblineWrapperInputRefused`, `PlumblineRemediateScanFailed` and `PlumblineConnectionsRefused`.
- `PlumblineMergeConfidenceErrors` reads a counter with the open label `code`. `PlumblineEventsDropped` reads a counter whose series exist with 0 for the valid pairs of the configuration (Section 10.4.7), but the cleanup of a configuration change (Section 7.9) counts the items of a sink that is no longer configured, and of the raw stream after `rawStream` is off, in a series that first appears with that count. Both alerts use the first-event form: the value of a series that did not exist one window before, else the increase.

```promql
# First-event form for a counter m with an open label set and a window w.
sum(
  (m unless m offset w)
  or
  increase(m[w])
) > 0
```

The PrometheusRule `plumbline` has three groups: `plumbline.rules` (the alerts of this section), `plumbline-depot` (the recording rules of [Section 6.10](06-depot.md)) and `plumbline-job-resources` (Section 10.4.9). The YAML after this paragraph shows the first group.

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: plumbline
  namespace: monitoring
  labels:
    app.kubernetes.io/part-of: kube-prometheus-stack
    release: h3xinfra-monitoring-main
spec:
  groups:
    - name: plumbline.rules
      rules:
        - alert: PlumblineNoLeader
          expr: |
            (max(plumbline_leader{lease="controller"}) < 1)
            or absent(plumbline_leader{lease="controller"})
          for: 2m
          labels: {severity: critical}
          annotations:
            summary: No Plumbline controller holds the lease
            description: 'No job starts and no schedule fires. Job VMs continue. Runbook: Plumbline specification Section 10.10.1.'
        - alert: PlumblineDispatchHeld
          expr: |
            max by (gate) (plumbline_dispatch_held{gate!~"cluster-cap|pool-cap|tenant-cap|start-rate"}) == 1
          for: 30m
          labels: {severity: warning}
          annotations:
            summary: Plumbline dispatch is held by the gate {{ $labels.gate }}
            description: 'No new job starts while this gate holds. Runbook: Section 10.10.2.'
        - alert: PlumblineQueueMaxWaitHigh
          expr: max by (queue_type) (plumbline_queue_max_wait) > 7200
          for: 15m
          labels: {severity: warning}
          annotations:
            summary: Plumbline jobs of {{ $labels.queue_type }} wait more than 2 hours
            description: 'Runbook: Section 10.10.2.'
        - alert: PlumblineQueueWithoutPool
          expr: |
            (max by (queue) (plumbline_worker_queue_size{status="pending"}) > 0)
            and on (queue) (max by (queue) (plumbline_worker_queue_pools) == 0)
          for: 15m
          labels: {severity: warning}
          annotations:
            summary: Plumbline worker queue {{ $labels.queue }} has jobs and no pool
            description: 'No pool lists this queue, so its jobs never start. Runbook: Section 10.10.2.'
        - alert: PlumblineConfigCheckFailed
          expr: max by (pool, state) (plumbline_config_check_state{state=~"failed|error"}) == 1
          for: 10m
          labels: {severity: warning}
          annotations:
            summary: The configuration check of pool {{ $labels.pool }} has the state {{ $labels.state }}
            description: 'The pool starts no job until its check passes. Runbook: Section 10.10.2.'
        - alert: PlumblineNoValidWebhook
          expr: time() - max(plumbline_webhook_last_valid_timestamp_seconds) > 86400
          for: 15m
          labels: {severity: warning}
          annotations:
            summary: Plumbline got no valid webhook delivery for 24 hours
            description: 'Runbook: Section 10.10.3.'
        - alert: PlumblineWebhookInboxBacklog
          expr: max(plumbline_webhook_inbox_oldest_seconds) > 300
          for: 10m
          labels: {severity: warning}
          annotations:
            summary: Plumbline webhook deliveries wait in the inbox
            description: 'The API task workers do not map the inbox rows. Runbook: Section 10.10.3.'
        - alert: PlumblineSchedulerLate
          expr: time() - max by (scheduler) (plumbline_scheduler_next_fire_timestamp_seconds) > 600
          for: 5m
          labels: {severity: warning}
          annotations:
            summary: Plumbline cron {{ $labels.scheduler }} is late
            description: 'Runbook: Section 10.10.4.'
        - alert: PlumblineAppSyncStale
          expr: time() - max(plumbline_app_sync_last_success_timestamp_seconds) > 32400
          for: 10m
          labels: {severity: warning}
          annotations:
            summary: Plumbline App Sync did not finish without errors for 9 hours
            description: 'Runbook: Section 10.10.4.'
        - alert: PlumblineJobInfraFailuresRepeated
          expr: sum by (pool) (increase(plumbline_repo_infra_failure_repeats_total[1h])) > 0
          labels: {severity: warning}
          annotations:
            summary: A repository of pool {{ $labels.pool }} failed twice in a row for infrastructure reasons
            description: 'The controller log names the repository. Runbook: Section 10.10.5.'
        - alert: PlumblineJobPodCreateDenied
          expr: sum by (pool) (increase(plumbline_dispatch_total{result="create-failed"}[15m])) > 0
          labels: {severity: warning}
          annotations:
            summary: The cluster refused a job Pod of pool {{ $labels.pool }}
            description: 'An admission policy denied the Pod, or the object is not valid. Runbook: Section 10.10.5.'
        - alert: PlumblineJobStuck
          expr: max(plumbline_jobs_oldest_active_seconds) > 3900
          for: 5m
          labels: {severity: warning}
          annotations:
            summary: A Plumbline job is older than its deadline
            description: 'Runbook: Section 10.10.5.'
        - alert: PlumblineJobFailureRatioHigh
          expr: |
            (sum by (pool) (increase(plumbline_jobs_total{outcome!~"success|cancelled|purged"}[6h]))
              / sum by (pool) (increase(plumbline_jobs_total[6h])) > 0.5)
            and (sum by (pool) (increase(plumbline_jobs_total[6h])) >= 4)
          labels: {severity: warning}
          annotations:
            summary: More than half of the jobs of pool {{ $labels.pool }} failed in 6 hours
            description: 'Runbook: Section 10.10.6.'
        - alert: PlumblineTokenRevokeFailed
          expr: sum(increase(plumbline_token_operations_total{op="revoke", result="error"}[15m])) > 0
          labels: {severity: warning}
          annotations:
            summary: Plumbline could not revoke a job token
            description: 'The token stays valid until it expires (at most 1 hour). Runbook: Section 10.10.7.'
        - alert: PlumblineRateHoldLong
          expr: max by (org) (plumbline_rate_hold_active) == 1
          for: 1h
          labels: {severity: warning}
          annotations:
            summary: Plumbline holds the jobs of {{ $labels.org }} for the GitHub budget
            description: 'Runbook: Section 10.10.8.'
        - alert: PlumblineDepotHttpDown
          expr: |
            (count(up{namespace="plumbline", job="depot-http"} == 1) < 1)
            or absent(up{namespace="plumbline", job="depot-http"} == 1)
          for: 5m
          labels: {severity: critical}
          annotations:
            summary: No depot-http replica is up
            description: 'Dispatch stops (fail closed). Runbook: Section 10.10.9.'
        - alert: PlumblineDepotUpstreamErrors
          expr: |
            (sum by (host) (rate(plumbline_depot_http_requests_total{result="error"}[15m]))
              / sum by (host) (rate(plumbline_depot_http_requests_total{result!~"bypass|refused"}[15m])) > 0.1)
            and (sum by (host) (increase(plumbline_depot_http_requests_total[15m])) >= 20)
          for: 15m
          labels: {severity: warning}
          annotations:
            summary: depot-http gets errors from {{ $labels.host }}
            description: 'Tool installs or OSV downloads from this host can fail. Runbook: Section 10.10.9.'
        - alert: PlumblineDepotKvDown
          expr: max(plumbline_depot_kv_up) < 1
          for: 5m
          labels: {severity: warning}
          annotations:
            summary: Plumbline cannot reach depot-kv
            description: 'Jobs run without the shared package cache (fail open). Runbook: Section 10.10.10.'
        - alert: PlumblineDepotKvEvictions
          expr: max(rate(plumbline_depot_kv_evicted_keys_total[1h])) > 0
          for: 1h
          labels: {severity: warning}
          annotations:
            summary: depot-kv deletes keys to free memory
            description: 'The L1 hit ratio goes down. Runbook: Section 10.10.10.'
        - alert: PlumblineDepotKvClientsClosed
          expr: |
            max(increase(plumbline_depot_kv_evicted_clients_total[15m]))
              + max(increase(plumbline_depot_kv_rejected_connections_total[15m])) > 10
          labels: {severity: warning}
          annotations:
            summary: depot-kv closes connections at its limits
            description: 'A job takes the memory or the connections of depot-kv. Runbook: Section 10.10.10.'
        - alert: PlumblineEventsBacklog
          expr: max by (sink) (plumbline_events_oldest_undelivered_seconds) > 3600
          for: 15m
          labels: {severity: warning}
          annotations:
            summary: Plumbline events for sink {{ $labels.sink }} wait more than 1 hour
            description: 'Runbook: Section 10.10.11.'
        - alert: PlumblineEventsDropped
          # First-event form: the cleanup of a removed sink starts a series with its count.
          expr: |
            sum by (stream, sink) (
              (plumbline_events_dropped_total unless plumbline_events_dropped_total offset 1h)
              or
              increase(plumbline_events_dropped_total[1h])
            ) > 0
          labels: {severity: warning}
          annotations:
            summary: Plumbline deleted {{ $labels.stream }} events for sink {{ $labels.sink }} without delivery
            description: 'The events were older than 7 days, could not be delivered (poison items), or belonged to a sink or stream that the configuration no longer has. Runbook: Section 10.10.11.'
        - alert: PlumblineConfigMismatch
          expr: count(count by (config_sha256) (plumbline_config_info)) > 1
          for: 1h
          labels: {severity: warning}
          annotations:
            summary: Plumbline roles run with different configuration files
            description: 'Finish the update order of Section 10.7.1. Runbook: Section 10.10.17.'
        - alert: PlumblineTlsCertificateExpiring
          expr: |
            min by (role, endpoint) (plumbline_tls_certificate_expiry_timestamp_seconds) - time() < 14 * 86400
          for: 1h
          labels: {severity: warning}
          annotations:
            summary: The TLS certificate of {{ $labels.endpoint }} expires in less than 14 days
            description: 'Runbook: Section 10.10.12.'
        - alert: PlumblineMergeConfidenceErrors
          # First-event form: the label code is an open set.
          expr: |
            sum(
              (plumbline_mc_proxy_requests_total{code=~"403|5.."}
                unless plumbline_mc_proxy_requests_total{code=~"403|5.."} offset 15m)
              or
              increase(plumbline_mc_proxy_requests_total{code=~"403|5.."}[15m])
            ) > 0
          labels: {severity: warning}
          annotations:
            summary: The Mend Merge Confidence API returned errors
            description: 'The CLI aborts each run that gets such an answer. Runbook: Section 10.10.13.'
        - alert: PlumblineJobApiAuthFailures
          expr: sum(increase(plumbline_auth_requests_total{scheme="job-token", result!="ok"}[15m])) > 10
          labels: {severity: warning}
          annotations:
            summary: The Plumbline job API refused many job tokens
            description: 'Code in a job VM can probe the job API. Runbook: Section 10.10.14.'
        - alert: PlumblineSuspectPush
          expr: sum(increase(plumbline_suspect_push_total[1h])) > 0
          labels: {severity: critical}
          annotations:
            summary: The Plumbline bot pushed to a default branch without a merged pull request
            description: 'A job token can be in wrong hands, or a branch automerge ran. The alert covers the direct push path. The ruleset of Section 11.5 closes the pull request path. Runbook: Section 10.10.18.'
        - alert: PlumblineWrapperInputRefused
          expr: sum by (pool) (increase(plumbline_job_wrapper_input_refused_total[15m])) > 0
          labels: {severity: warning}
          annotations:
            summary: The job wrapper of pool {{ $labels.pool }} refused its input
            description: 'The controller and the job image have different job protocols, or someone changed a job Secret. Runbook: Section 10.10.19.'
        - alert: PlumblineRemediateScanFailed
          expr: |
            sum(increase(plumbline_remediate_scans_total{result="failed"}[3h])) >= 3
            unless sum(increase(plumbline_remediate_scans_total{result=~"success|first-scan"}[3h])) > 0
          labels: {severity: warning}
          annotations:
            summary: The OSV scan of Plumbline failed 3 times in 3 h
            description: 'No remediate job starts for new advisories. Runbook: Section 10.10.23.'
        - alert: PlumblineConnectionsRefused
          expr: sum by (role, listener) (increase(plumbline_http_connections_refused_total[15m])) > 10
          labels: {severity: warning}
          annotations:
            summary: The listener {{ $labels.listener }} of the role {{ $labels.role }} closed connections above its limit
            description: 'A client that gets a closed connection sees no HTTP answer. Runbook: Section 10.10.24.'
```

Sources: ADR-009, ADR-013, ADR-015, ADR-022, ADR-025, ADR-026, ADR-034, ADR-035, ADR-036, ADR-039; OD-4; r1 EE-043, EE-057; r3 §5.5; P1 §10.4; P2 §10.5; P3 §10.5; Renovate spec Section 10.1; Sections 6.9, 6.10, 12.2.6, 12.7.1; `terraform/layers/22-monitoring/gha-runners-rules.yaml:L1-L12`, `cnpg-replication-rules.yaml`, `cnpg-monitoring.tf:L1-L40`, `postgres-backup-rules.yaml`, `backup-rules.yaml`, `platform-health-rules.yaml`, `node-health-rules.yaml`; `tests/monitoring/backup.test.yaml`; ServiceMonitor `jobLabel` default (https://docs.okd.io/4.12/rest_api/monitoring_apis/servicemonitor-monitoring-coreos-com-v1.html, accessed 2026-11-28).

## 10.6 Component logs (EE-101)

EE has `LOG_LEVEL`, `LOG_FORMAT`, a request logger and a debug mode that writes secrets as plain text (EE-101). Plumbline keeps the first three and has no such debug mode (r1 §4). EE-101 is thus partial.

| Setting | Values | Default | EE name |
| --- | --- | --- | --- |
| `PLUMBLINE_LOG_LEVEL` | `debug`, `info`, `warn`, `error` | `info` | `LOG_LEVEL` |
| `PLUMBLINE_LOG_FORMAT` | `json`, `text` | `json` | `LOG_FORMAT` |
| `PLUMBLINE_REQUEST_LOGGER_ENABLED` | `true`, `false` | `false` | `MEND_RNV_REQUEST_LOGGER_ENABLED` |
| (none) | — | — | Plumbline does not offer `MEND_RNV_DEBUG_MODE`. |

Rules (design decision):

1. Each role writes JSON lines to stdout through `log/slog`. Plumbline reuses the logger code of the prototype (prototype:internal/app/app.go:L70-L85, OD-1).
2. Each line has these fields: `time` (UTC), `level`, `msg`, `role`, `version`, `replica`. A line for one object adds the applicable fields: `job_id`, `repo`, `org`, `tenant`, `pool`, `delivery_id`, `task_id`, `lease_epoch`, `error`.
3. The request logger writes one `debug` line for each request: the request ID (`Plumbline-Request-Id`, [Section 7.2](07-api-reporting-events.md)), method, route template, status, duration and the kind of caller. It never writes request header values, query values or bodies.
4. At start, each role logs the SHA-256 of its configuration file and the paths of the secret files that it read. It also exports the SHA-256 in `plumbline_config_info` (Section 10.4.2). It never logs a secret value or the full configuration.
5. A log handler replaces the exact bytes of each known secret with `**redacted**`, the text that the CLI and the stdout capture use ([Section 5.11](05-execution.md)). Known secrets are the secret files of the role and the job secrets that the controller made (ADR-023). The controller adds each line of the redact key of a job to this handler at each start and at each adoption, so a tenant value that the operator rotated after the process start is redacted too (Section 9.3).
6. A role logs a database error. It never sends the error text in an HTTP answer, because driver errors can contain the host, the user and the database name (prototype:internal/httpserver/httpserver.go:L88-L89).
7. The event lines of the sink `log` ([Section 7.9](07-api-reporting-events.md)) are JSON lines at the level `info` with the fields of rule 2. They bypass the level filter and the text format: the sink writes them also when `PLUMBLINE_LOG_LEVEL` is `warn` or `error`, and as JSON also when `PLUMBLINE_LOG_FORMAT` is `text`. (Design decision, ADR-039.)

Job logs have two streams (ADR-023):

| Stream | Content | Store | Retention |
| --- | --- | --- | --- |
| CLI stdout at `info`, JSON | Live view, EE raw events, fallback log | `job_log_chunk` rows ([Section 3.5](03-data-model.md)); Loki through the cluster pipeline | Rows: [Section 3.6](03-data-model.md). Loki: 30 days. |
| Debug `LOG_FILE` | Log of record | Log store `postgres`, `s3` or `filesystem` | 30 days (EE-102) |

Loki gets the stdout of all Pods. Alloy sets the labels `namespace`, `pod`, `container`, `app` (from `app.kubernetes.io/name`), `job` and `instance` (`terraform/layers/25-logging/alloy-values.yaml.tftpl:L69-L113`). Loki keeps lines for 30 days (`retention_period: 30d`, `terraform/layers/25-logging/loki-values.yaml:L17-L23`). Plumbline adds no Loki labels. The job ID and the repository are JSON fields (ADR-023). The CLI writes the value of `LOG_CONTEXT` into the field `logContext` of each line (`renovate/lib/logger/index.ts:L23`). The Alloy pipeline also replaces secret query values in lines, for example `token`, `code` and `access_token` (`alloy-values.yaml.tftpl:L216-L218`; r3 §5.12).

Examples of LogQL queries:

```logql
# All CLI lines of one job (logContext is the job ID).
{namespace="plumbline-jobs", app="plumbline-job"} | json | logContext="<jobId>"

# Final result of each job of one repository.
{namespace="plumbline-jobs", app="plumbline-job"} | json
  | repository="coderpunch/h3xinfra-apps" | msg="Repository finished"

# A configuration check Pod has the same app value. Select it, or leave it out, by the Pod name.
{namespace="plumbline-jobs", app="plumbline-job", pod=~"plumbline-validate-.+"}

# Lease changes of the controller.
{namespace="plumbline-system", app="plumbline-controller"} | json | msg=~"lease.*"
```

Sources: ADR-023; ADR-039; OD-1; r1 EE-101, EE-102, §4; r3 §5.12; Renovate spec Section 10.4 (R10); `renovate-ce-ee/docs/configuration-options.md:L225-L227`; `renovate/lib/logger/index.ts:L23`; `renovate/lib/workers/repository/index.ts:L239`; prototype:internal/app/app.go:L70-L85; prototype:internal/httpserver/httpserver.go:L88-L89; `terraform/layers/25-logging/alloy-values.yaml.tftpl:L69-L113`, `:L216-L218`; `terraform/layers/25-logging/loki-values.yaml:L17-L23`.

## 10.7 Updates

### 10.7.1 Order of a Plumbline update

The schema rules are in [Section 3.7](03-data-model.md) (U-39): forward-only migrations, expand and contract, and a binary that refuses a schema older than it needs. A binary works with a schema one version newer. The owner does all deploys (context.md).

1. Make sure that the last daily backup completed ([Section 3.7.5](03-data-model.md), Section 10.8.1). Read the release notes of the new version. Check the migration notes and the CLI version.
2. Apply Terraform layer `35-plumbline` with the new controller image ([Section 12.2](12-h3xinfra-deployment.md)). On h3xinfra, the rolling update stops one controller Pod and then starts its replacement (the strategy after this list). The new Pod runs the migrations at start, under an advisory lock that lives only for the migration (U-39). Then the update does the same for the second Pod.
3. Wait until both controller Pods are ready. Check `plumbline_schema_version` on all roles.
4. Merge the update of the Argo CD application `apps/plumbline` in `h3xinfra-apps`. Argo CD then updates `plumbline-api`, `plumbline-webhook` and `depot-http` with a rolling update (ADR-020).
5. Check the alerts of Section 10.5 and one job of the canary pool.

Controller update strategy (ADR-027): the chart value `controller.strategy` gives the `strategy` of the controller Deployment (Section 10.9.4). Its default is the Kubernetes default rolling update. The chart sets no fixed `maxSurge: 0`. A deployment that has a required anti-affinity and only as many nodes for the controller as replicas must set `maxSurge: 0` and `maxUnavailable: 1`. Else a surge Pod has no node, and the update cannot finish. h3xinfra sets these values in the release of layer 35 ([Section 12.2](12-h3xinfra-deployment.md)). With these values, one replica runs during the update. If the update stops the leader, the other replica takes the lease (Section 10.1.1). The other Deployments keep the Kubernetes default strategy.

A rolling update of the controller does not stop job VMs (U-15). The new leader adopts the job Pods (Section 10.1.1).

### 10.7.2 Rollback

- Binary N-1 works with schema N (expand and contract). Thus the owner can set the previous image again after a migration.
- A task payload that release N writes must also decode in binary N-1, because the task decoder refuses unknown keys and replicas of N and N-1 claim from the same task table. (Design decision.)
- Plumbline has no down migrations. A rollback to N-2 or older needs a restore (Section 10.8).
- A contract step (a column or table that a migration deletes) comes one version after the last binary that reads it ([Section 3.7](03-data-model.md)). The release notes name each contract step.

### 10.7.3 Renovate CLI version policy

| Rule | Value | Source |
| --- | --- | --- |
| One pinned CLI version for each Plumbline version | The job image digest in the chart values | ADR-007, EE-073 |
| A pool can pin another job image digest | Pool setting | ADR-007, EE-073 |
| CI and Plumbline use the same version | The CI pin of `h3xinfra-private` is `RENOVATE_VERSION` in `tests/tool-versions.env:L28`. The value was `44.261.1` at private `origin/main` `ed707d8` on 2026-11-28. Renovate updates it often. | Renovate spec Section 10.4 (R8) |
| The parity baseline | EE 15.12.0 bundles CLI 44.249.1 | r1 header |
| Supported versions | Each Plumbline version states a range of CLI versions. The controller refuses a pool image with a version label out of that range (U-38). | ADR-007, EE-061 |
| A new CLI major version | Needs a Plumbline version that widens the range after the checks below | Design decision |
| No automerge | Renovate never automerges the job image digest. | ADR-007 |
| Canary first | A canary pool with one repository gets each new digest first (P1 §13.1 R-7). | ADR-007 |
| Minimum age | Renovate opens the update after the version is 3 days old (initial; the global `minimumReleaseAge: "3 days"` of `h3xinfra-private` `renovate.json:L17`). | Design decision |
| Cadence | At most one CLI update each week (initial). The Renovate project made 216 releases in 30 days (Renovate spec Section 5.15). | Design decision |

The checks for each CLI update (design decision):

1. The list of global options that allow code to run is the same. If not, Plumbline adds the new options to the pool-only list (ADR-016).
2. The report shape and the `Repository finished` line still pass the ingest tests ([Section 13.1](13-testing-milestones.md)).
3. The Renovate image signature and attestation verify ([Section 11.10](11-security.md)).
4. The canary pool runs one job with the `success` outcome.

Steps for a CLI update:

1. Merge the Renovate pull request of the base image in `coderpunch/plumbline`. CI builds and attests the new job image.
2. Set the new digest on the canary pool in the pool configuration ([Section 9.2](09-configuration.md)).
3. Wait for one job of the canary repository with the `success` outcome.
4. Set the new digest as the default. Then update `RENOVATE_VERSION` in the CI of the repositories (R8).

To roll back a CLI version, set the old digest on the pool again. The owner can do this in Git without Plumbline (P1 §13.1 R-7).

### 10.7.4 Image rebuilds

| Image | Rebuild when | How |
| --- | --- | --- |
| `ghcr.io/coderpunch/plumbline-job` | A new CLI version; a new digest of the same base tag; a new wrapper in a Plumbline version | CI of `coderpunch/plumbline` on the ARC Kata runners (ADR-007). Renovate tracks the `FROM` digest. |
| `ghcr.io/coderpunch/plumbline` | A Plumbline version; a Go update; a module update with a security fix; a new base image digest | Same CI. Multi-arch index for amd64 and arm64 (ADR-007). |

The job image has no CA of a deployment (ADR-027). One image works for each deployment. The controller writes the PEM text of its internal CA file into each job Secret as the key `ca.crt`, and the wrapper makes the CA bundle at run time ([Section 5.3](05-execution.md)). Thus a CA change needs no image build. The owner puts the old and the new certificate into the CA file of the controller, changes the leaf certificates and then removes the old certificate. [Section 11.8](11-security.md) gives the CA change order.

### 10.7.5 Updates of the platform parts

| Part | Effect on Plumbline | Procedure |
| --- | --- | --- |
| Kata Containers (playbook `01-k3s/kata-ci.yml`) | A Kata update changes the runtime of new VMs on that node. | Cordon the node. The cluster cap then drops, because the cap counts only schedulable Kata nodes. Wait until the jobs on the node end (at most 50 min), or drain it. Update Kata. Uncordon the node. Run one job on it. |
| `depot-kv` (Valkey image) | The restart empties the cache and deletes the ACL users. | Argo CD rolling update. The controller creates the ACL users again. The cold-L1 rule applies (Section 10.1.3). |
| PostgreSQL minor version | CNPG makes a switchover. | As the other CNPG clusters. Writes stop for the switchover time. |
| PostgreSQL major version | PostgreSQL 19 is blocked on this cluster (context.md). | Plumbline v1 stays on PostgreSQL 18.x. |
| k3s, Cilium, Envoy Gateway | A node reboot is a drain (Section 10.1.2). | Normal cluster procedure. kured drains with a 180 s grace for each Pod (`drain_grace_period`, `h3xinfra/inventory/production/host_vars/k8s/kured.yml:L22`). This value replaces the grace of the Pod spec (kured `--drain-grace-period`). |

Sources: ADR-007, ADR-016, ADR-020, ADR-027; r1 EE-061, EE-073, U-15, U-38, U-39; P1 §10.5, §13.1; P2 §3.6, §10.7; Renovate spec Sections 5.15, 10.4 (R8); h3xinfra-private@ed707d8:tests/tool-versions.env:L28; h3xinfra-private@ed707d8:renovate.json:L17; `h3xinfra/inventory/production/host_vars/k8s/kured.yml:L22`; h3xinfra@d70d0fb:playbooks/10-kured/standup.yml:L81; h3xinfra@6e60d6a:playbooks/01-k3s/kata-ci.yml; https://kured.dev/docs/configuration/ (accessed 2026-11-28); context.md.

## 10.8 Backup and restore

[Section 3.8](03-data-model.md) owns the backup content, the restore steps and the restore test. This subsection gives the operations view: which backups exist, what each one covers, and the order of work for the owner.

### 10.8.1 What the backups cover

[Section 3.1](03-data-model.md) gives the effect of a loss for each store. PostgreSQL is the only store that needs a backup. Valkey and the `depot-http` volumes hold only cache data that Plumbline can get again (ADR-003).

| Backup | Schedule | Content | Owner of the mechanism |
| --- | --- | --- | --- |
| Logical backup (`pg_dump` custom format, age-encrypted, to the NAS) | Daily at 01:30 UTC | Database `plumbline` without the rows of `job_log_chunk`, `job_artifact_part` and `repo_cache` (Section 3.8.1) | Layer `30-postgres-backup` (`terraform/layers/30-postgres-backup/README.md:L25-L60`) |
| Longhorn snapshot of the volumes of `plumbline-pg` | Daily at 03:00, 14 kept | Crash-consistent block copy | Default recurring-job group (`inventory/production/host_vars/k8s/longhorn.yml:L44-L82`) |
| Longhorn backup to the NAS | Daily at 04:00 (Monday to Saturday, 7 kept) and weekly on Sunday (8 kept) | Same | Same |

The logical backup has no PITR. The owner can lose almost one day of changes (`30-postgres-backup/README.md`). A block copy of a live PostgreSQL volume is crash-consistent only. The logical backup is thus the restore source of record. (Inference.)

Today the backup job accepts exactly two databases and has no option to leave out table data (`terraform/layers/30-postgres-backup/files/backup.py:L321-L323`, `:L367-L368`; Section 3.8.1). It also requires the Pod allowlist `<cluster>-1`, `<cluster>-2` and `<cluster>-3` for each target (`backup.py:L372`). This check does not count instances. The 2-instance cluster of OpenWebUI passes it with three names. Thus `plumbline-pg` with two instances (ADR-003) also passes with three names. Layer 30 must change for the first two points ([Section 12.7.5](12-h3xinfra-deployment.md)).

After a restore, these data are not there: the stdout chunks, the debug logs of the `postgres` log store and the repository caches. Each job then starts with a cold repository cache (r2 §7.6). The debug logs of the `s3` or `filesystem` store stay.

### 10.8.2 Restore order for the owner

WARNING: A restore over the live database deletes the changes since the backup. Restore into a new database first. Delete the old database or the old cluster only after the check of step 6 passes.

This is the one restore procedure. [Section 3.8](03-data-model.md) cites it. The names of the chart values are in Section 10.9.4.

1. Stop the roles.
   - Set `PLUMBLINE_DISPATCH_ENABLED=false` through the variable `dispatch_enabled` of Terraform layer `35-plumbline` ([Section 9.3](09-configuration.md), [Section 12.2.2](12-h3xinfra-deployment.md)).
   - Scale `plumbline-controller` to 0 (`controller.replicas: 0`).
   - Stop `plumbline-api` and `plumbline-webhook` through the Argo CD values (`api.replicas: 0`, `webhook.replicas: 0`).
   - A job VM that still runs ends by itself. Its uploads fail, and its GitHub token expires within 1 h (Section 10.1.2).
2. Make the target database with layer `35-plumbline`.
   - Make a new CNPG cluster with an empty database `plumbline`. Or make a new empty database with a new name in the current cluster, for example `plumbline_restore`.
   - Do not use the live database `plumbline` of the current cluster as the target. Keep it until the check of step 6 passes.
   - Make the four login roles in it: `plumbline_migrate`, `plumbline_controller`, `plumbline_api` and `plumbline_webhook` ([Section 3.2](03-data-model.md)). The dump has grants for these roles, so they must exist before the restore.
3. Restore the data.
   - Decrypt the backup set with the age identity of the owner.
   - Run `pg_restore` as `plumbline_migrate`, the owner of the schema, into the empty target database of step 2.
   - Run the statement of [Section 3.8.3](03-data-model.md) as `plumbline_migrate`. It marks the logs that the dump did not contain as deleted.
4. Point the roles at the new database.
   - Change the chart value in layer 35 and in the Argo CD values: `postgres.host` for a new cluster, or `postgres.database` for a new database name such as `plumbline_restore`.
   - Change the `pgpass` Secrets of the three roles, because each line names the host and the database. Use new passwords if the roles are new.
   - The Pods read the new values at their next start (step 6).
5. Register the backup target again in layer `30-postgres-backup` ([Section 12.7](12-h3xinfra-deployment.md)). A new CNPG cluster has a new `clusterUID` and a new `systemID`. A new database in the same cluster keeps them, but the target then needs the new database name.
6. Start, check and open.
   - Start one controller replica with dispatch off (`controller.replicas: 1`). It checks the schema, adopts or deletes Pods and runs App Sync.
   - Check `plumbline_schema_version`. Compare the row counts of `repo`, `job`, `job_history` and `worker_queue` with the source.
   - Set `PLUMBLINE_DISPATCH_ENABLED=true` and `controller.replicas: 2`. Then start the other roles.
   - Check one job of the canary pool.
   - After these checks pass, delete the old database or the old cluster.

Section 3.8.3 gives the data rules of a restore: the statement of step 3 and the count check of step 6.

The active job rows of the restored dump have no Pods. The adoption step of the controller sends them through the retry rule ([Section 3.3](03-data-model.md)).

The GitHub tokens of the jobs at the backup time are not in the database (ADR-008). They expire within 1 h. The restored `job_token` rows are hashes of job API tokens that ended long ago. The `expires_at` check refuses them.

### 10.8.3 Restore test

Section 3.8.3 defines the restore test: in M6, and after M6 each quarter (target). The test restores into a scratch database and runs the controller against it with dispatch off (P1 §10.5). Record each test as the layer 30 records do (`30-postgres-backup/README.md`). A scheduled backup run alone does not prove a restore (layer 30 README).

Data-safety rules (design decision; context.md: data safety first; Section 3.8.4 gives the full list):

1. Plumbline never replaces a stored repository cache with an empty or failed upload (r2 §7.6).
2. A cleanup deletes only rows and objects older than their TTL (Section 10.1.3).
3. No migration deletes data in the same version that stops its use (Section 10.7.2).
4. The API refuses a queue delete while the queue is in use or declared (U-21).

Sources: ADR-003, ADR-008; r1 U-21; r2 §7.6; P1 §10.5; P2 §3.7; Section 3.2; Section 3.3; Section 3.8; Section 12.7; context.md; `terraform/layers/30-postgres-backup/README.md:L25-L60`; `terraform/layers/30-postgres-backup/files/backup.py:L321-L323`; `inventory/production/host_vars/k8s/longhorn.yml:L44-L82`.

## 10.9 Images, chart and version policy

### 10.9.1 Images (EE-238, EE-239)

EE has three proprietary images (EE-238). Plumbline builds two own images. CI attests both images, and the chart pins them by index digest ([Section 11.10](11-security.md)). The Renovate base image has `USER 12021` and the label `org.opencontainers.image.licenses="AGPL-3.0-only"` (`renovate/tools/docker/Dockerfile:L86-L89`, `:L121`).

| Item | `ghcr.io/coderpunch/plumbline` | `ghcr.io/coderpunch/plumbline-job` |
| --- | --- | --- |
| Content | The Plumbline binary for all roles | `FROM ghcr.io/renovatebot/renovate:<version>@sha256:<index digest>` and the wrapper `/usr/local/sbin/plumbline-job` (ADR-007). No CA of a deployment: the internal CA comes with the job Secret at run time (ADR-027). |
| Platforms | linux/amd64 and linux/arm64 | linux/amd64 only (Kata runs only on the MS-01 nodes) |
| User | A non-root numeric user | `12021`, the user of the Renovate image (Renovate spec Section 5.1) |
| Entrypoint | The binary. `PLUMBLINE_ROLE` selects `webhook`, `api`, `controller` or `depot-http`. The role `api` serves the Web UI ([Section 8.6](08-auth-rbac-ui.md)). | The wrapper. [Section 5.3](05-execution.md) gives its steps. `PLUMBLINE_MODE=validate` selects the configuration check ([Section 5.16](05-execution.md)). |
| Ports | 8080, 8443, 8444, 8445, 9090 by role | None |
| Labels | `org.opencontainers.image.version`, `.revision`, `.source`, `.licenses` (`MIT`) | The same keys, `org.opencontainers.image.licenses=AGPL-3.0-only` from the base image, and `plumbline.h3x.cat/renovate-version` and `plumbline.h3x.cat/job-protocol` ([Section 5.3](05-execution.md)) |
| Variables | None that carry a secret | `RENOVATE_X_EXEC_GPID_HANDLE=true` (ADR-007). The wrapper sets the five CA names at run time ([Section 9.2](09-configuration.md), ADR-027). |

The job image reports its CLI version in a label, so the controller can check it (EE-061, U-38). EE-239 is a substitute: the images are new, but the job image keeps the Renovate user `12021`.

### 10.9.2 Chart (EE-240 to EE-243, EE-245)

| Row | EE | Plumbline |
| --- | --- | --- |
| EE-240 | One Deployment each for Server, Worker and Web UI, each with the `Recreate` strategy; one optional RWO PVC for all | One chart `plumbline`. Deployments `plumbline-webhook`, `plumbline-api`, `plumbline-controller` and `depot-kv`; StatefulSet `depot-http` with one volume for each replica; Services, with the headless Service `depot-http-headless` for the replicas of `depot-http` (ADR-027); ConfigMap; NetworkPolicies; an optional ServiceMonitor; the PrometheusRules of Sections 10.4.8 and 10.5.2, with the rule groups `plumbline-depot` and `plumbline-job-resources`; an optional Grafana dashboard (Section 10.9.5). No shared PVC. The chart value `controller.strategy` gives the update strategy of the controller Deployment; its default is the Kubernetes default (Section 10.7.1, ADR-027). The other Deployments keep the Kubernetes default strategy. Section 10.9.4 gives the values. A second chart, `plumbline-job-namespace`, has the objects of the job namespace (Section 10.9.6). Each part has an `enabled` value, so the h3xinfra split can install the controller through Terraform and the rest through Argo CD (ADR-020). The AppProject of `apps/plumbline` allows no monitoring kinds. Thus the controller release of layer 35 installs the ServiceMonitor and the PrometheusRules ([Section 12.7.1](12-h3xinfra-deployment.md)). |
| EE-241 | `renovateWorker.pools`, one Deployment for each pool | `pools` in the values. The chart writes them into the YAML configuration file ([Section 9.2](09-configuration.md)). A pool is a dispatch rule, not a Deployment. Names must be unique. |
| EE-242 | Secrets `mend-renovate-*` or `existingSecret` | The chart renders no Secret from values. Each part names a Secret that exists. h3xinfra makes them with Sealed Secrets or Terraform ([Section 12.2](12-h3xinfra-deployment.md)). |
| EE-243 | Values that do not render `false` or `0`; YAML `y` and `off` coercion | `values.schema.json` with types and `additionalProperties: false`. The templates render booleans and numbers as typed values, also `false` and `0`. An unknown key stops the start of the role (ADR-016). |
| EE-245 | Helm repository `https://mend.github.io/renovate-ce-ee` and `oci://ghcr.io/mend/charts`; chart version `10.12.0` for the application version `15.12.0` | `oci://ghcr.io/coderpunch/charts/plumbline`. The chart version equals the Plumbline version. |

The chart has the value `podDisruptionBudget.enabled`, default `false`. With the default, the chart renders no PodDisruptionBudget (FR-OPS-022, NFR-HA-005). The h3xinfra values keep it off, because a PodDisruptionBudget can block node drains and kured reboots (EE-244, [Section 12.4](12-h3xinfra-deployment.md)). The rolling update strategies of the row EE-240 are also part of the EE-244 rule (ADR-027).

### 10.9.3 Version policy (EE-247) and Compose (EE-246)

Plumbline uses SemVer, as EE (EE-247):

| Change | Version part |
| --- | --- |
| A change that is not backward compatible: the configuration schema, the extension API, a removed option, a contract migration that needs an order of steps | Major |
| New features, a new CLI minor version, an expand migration | Minor |
| Fixes, a CLI patch version, a new base image digest | Patch |

The EE API contract does not change with the Plumbline version. The OpenAPI conformance test keeps it ([Section 7.11](07-api-reporting-events.md)). The release notes of each version give the CLI version, the migrations and the contract steps.

EE-246 has the status "not covered". Docker Compose is out of scope, because Plumbline runs only on Kubernetes (Q1 default). A developer uses a throwaway PostgreSQL and the stub job image instead.

### 10.9.4 Chart values reference (ADR-027)

These tables give each value of the chart `plumbline`. The file `values.schema.json` of the chart has the same keys, types and defaults, with `additionalProperties: false` ([Section 9.8](09-configuration.md)). "Required" means that the chart render fails without a value. A component is one of `controller`, `api`, `webhook`, `depotKv` and `depotHttp`. The examples of [Section 12.2](12-h3xinfra-deployment.md) and [Section 12.4](12-h3xinfra-deployment.md) use these values. (Design decision.)

Values of the release:

| Value | Type | Default | Meaning |
| --- | --- | --- | --- |
| `releaseName` | `string` | `""` | Value of the label `app.kubernetes.io/instance`. Empty: the name of the Helm release. |
| `fullnameOverride` | `string` | `""` | Name prefix of the Plumbline roles. Empty: the release name. With `plumbline`, the names are `plumbline-controller`, `plumbline-api` and `plumbline-webhook`. The names `depot-kv`, `depot-http` and `depot-http-headless` have no prefix (ADR-019). |
| `image.repository` | `string` | `ghcr.io/coderpunch/plumbline` | Image of all Plumbline roles |
| `image.tag` | `string` | Required | `<version>@sha256:<index digest>`. The chart refuses a tag without a digest (Section 10.9.1). |
| `config` | `object` | `{}` | The YAML file of [Section 9.2](09-configuration.md). The chart writes it into the ConfigMap `plumbline-config`, key `config.yaml`. |
| `config.existingConfigMap` | `string` | `""` | Name of a ConfigMap that has the key `config.yaml`. With a value, the chart renders no ConfigMap and ignores the other keys of `config`. The exception: the port keys `config.server.httpPort`, `config.server.httpsPort`, `config.server.metricsPort` and `config.server.jobApiPort` still set the ports of the chart, and they must match the file. (Design decision, ADR-038.) |
| `config.checksum` | `string` | `""` | SHA-256 of the configuration file, for the Pod annotation `checksum/config`. Required with `config.existingConfigMap`. Else the chart computes it. |
| `caConfigMap` | `string` | `""` | ConfigMap with the key `ca.crt`, the internal CA. Each role mounts it at `/etc/plumbline/ca/` (`server.internalCaFile`). Each component needs a value, from `<component>.caConfigMap` or from this value. The chart render fails if a rendered component has none. |
| `postgres.host` | `string` | `plumbline-pg-rw.plumbline-system.svc` | `PGHOST` of each role with a database ([Section 3.1](03-data-model.md)) |
| `postgres.port` | `int` | `5432` | `PGPORT` |
| `postgres.database` | `string` | `plumbline` | `PGDATABASE` |
| `postgres.sslMode` | `enum(verify-full, verify-ca)` | `verify-full` | `PGSSLMODE`. `PGSSLROOTCERT` is the file of `caConfigMap`. `PGUSER` is the fixed database role of the component (Section 3.2). |
| `priorityClassName` | `string` | `""` | PriorityClass of each component that sets no own value |
| `preferNonKataNodes` | `bool` | `false` | `true` gives each component a preferred node affinity away from the nodes with the label `h3xinfra.io/kata-ci=true` (Section 12.4). Initial: the label is fixed. |
| `networkPolicies.enabled` | `bool` | `true` | The NetworkPolicies of the components |
| `podDisruptionBudget.enabled` | `bool` | `false` | Section 10.9.2 |
| `serviceMonitors.enabled` | `bool` | `false` | The ServiceMonitor `plumbline` for each Service with a port `metrics` (Section 10.4.1) |
| `serviceMonitors.namespaces` | `list<string>` | The release namespace | Namespaces that the ServiceMonitor selects |
| `prometheusRules.enabled` | `bool` | `false` | The PrometheusRules `plumbline` and `plumbline-ee-metric-names` (Section 10.5.2, Section 10.4.8) |
| `prometheusRules.namespace` | `string` | The release namespace | Namespace of the two objects |
| `prometheusRules.labels` | `map<string,string>` | `{}` | More labels of the two objects, for the rule selector of a Prometheus |
| `prometheusRules.depotAlerts` | `bool` | `true` | `false` leaves out the group `plumbline-depot` and the `PlumblineDepot*` alerts of `plumbline.rules`, for a deployment without the depot (M1, [Section 13.4.3](13-testing-milestones.md)). (Design decision.) |
| `grafanaDashboard.enabled` | `bool` | `false` | The ConfigMap `plumbline-dashboard` of Section 10.9.5 |
| `grafanaDashboard.namespace` | `string` | The release namespace | Namespace of the ConfigMap |
| `grafanaDashboard.folder` | `string` | `Plumbline` | Value of the annotation `grafana_folder` |
| `webhookRoute.enabled` | `bool` | `false` | `true` renders the HTTPRoute `plumbline-webhook` for `POST /webhook`. With `config.server.httpDisabled: true`, the render fails: the route needs the port `http` of the Service `plumbline-webhook` (Section 10.1.4). (Design decision.) |
| `webhookRoute.parentRefs` | `list<object>` | `[]` | Gateway references of the route. Required with `webhookRoute.enabled`. |
| `webhookRoute.hostnames` | `list<string>` | `[]` | Host names of the route. Required with `webhookRoute.enabled`. |
| `uiRoute.enabled` | `bool` | `false` | `true` renders the HTTPRoute `plumbline-ui` for a deployment with the modes `oidc` or `github`: the matches `PathPrefix /ui` and `PathPrefix /oauth/` to the port `http` of the Service `plumbline-api`, with the request timeout and the backend timeout of 300 s ([Section 8.6](08-auth-rbac-ui.md)). The render fails with `gateway` in `config.ui.signInModes`, because that mode needs the SecurityPolicy of the deployment ([Section 12.5](12-h3xinfra-deployment.md)), with `config.server.httpDisabled: true`, and without `api.enabled`. coderpunch keeps it `false`: layer `35-plumbline` owns the UI route (ADR-020). (Design decision, ADR-038.) |
| `uiRoute.parentRefs` | `list<object>` | `[]` | Gateway references of the route. Required with `uiRoute.enabled`. |
| `uiRoute.hostnames` | `list<string>` | `[]` | Host names of the route. Required with `uiRoute.enabled`. |

Values of each component:

| Value | Type | Default | Meaning |
| --- | --- | --- | --- |
| `<component>.enabled` | `bool` | `true` | `false` leaves out all objects of the component. |
| `<component>.replicas` | `int` | `2`. The value does not exist for `depotKv`, which has 1 replica. | Replicas of the Deployment or the StatefulSet. The chart also writes `depotHttp.replicas` into the key `depot.http.replicas` (Section 9.2). |
| `<component>.resources` | `object` | Initial: the values of the examples in Section 12.2 and Section 12.4 | Kubernetes resources of the container |
| `<component>.nodeSelector` | `map<string,string>` | `{}` | Node selector of the Pods |
| `<component>.affinity` | `object` | `{}` | Affinity of the Pods. The chart adds the block of `preferNonKataNodes` to it. |
| `<component>.priorityClassName` | `string` | The value of `priorityClassName` | PriorityClass of the Pods |
| `<component>.caConfigMap` | `string` | The value of `caConfigMap` | For a release that sets the CA only for one component, as the controller release of Section 12.2 does |
| `<component>.podAnnotations` | `map<string,string>` | `{}` | More Pod annotations, for example the checksum of a Secret |
| `<component>.env` | `map<string,string>` | `{}` | More variables of [Section 9.3](09-configuration.md) for the component, for example `PLUMBLINE_GITHUB_APP_ID`. No secret value. Not for `depotKv`. The render fails for the names that the chart sets or derives from `config`: the port names, `PLUMBLINE_HTTP_SERVER_DISABLED`, `PLUMBLINE_LOG_STORE`, `PLUMBLINE_LOG_HISTORY_DIR`, `PLUMBLINE_LOG_STORE_SHARED_VOLUME`, `PLUMBLINE_DEPOT_HTTP_REPLICAS`, `PLUMBLINE_DEPOT_HTTP_CACHE_DIR`, `PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES`, `PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE` and `PLUMBLINE_SERVER_SHUTDOWN_GRACE`. The exception: with `config.existingConfigMap`, `api.env` and `webhook.env` can set `PLUMBLINE_HTTP_SERVER_DISABLED`, because the chart cannot read `server.httpDisabled` there. The chart then uses this value for the ports and the probes of Section 10.1.4. For the same reason, with `config.existingConfigMap` the port `https` of `api` and `webhook` (Section 10.1.4) follows `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` or `PLUMBLINE_SERVER_HTTPS_CONFIG` in `api.env` and `webhook.env`, and the chart ignores `config.server.httpsConfigFile`. Point `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` at the same file as `server.httpsConfigFile` in the ConfigMap. (Design decision, ADR-038.) |
| `<component>.secretMounts.<key>` | `string` | `""` | Name of a Secret that exists. The next table gives the keys. The next table names no key for `depotKv`; its Secrets are `depotKv.aclSecret` and `depotKv.tlsSecret`. The chart renders no Secret (EE-242). |
| `<component>.extraSecretMounts` | `list<object>` | `[]` | Entries `{secret, mountPath}` for files that the next table does not name, for example the Kafka files and the M7 platform tokens. |
| `<component>.terminationGracePeriodSeconds` | `integer` | `0` | For `controller`, `api`, `webhook` and `depotHttp` ([Section 6.6](06-depot.md), ADR-036). `0`: the chart sets ceil(`server.shutdownGrace`) + 10 s, at least 30 s. Set it with `config.existingConfigMap` and a `server.shutdownGrace` above `20s`. (Design decision.) |
| `controller.dispatchEnabled` | `bool` | `true` | `PLUMBLINE_DISPATCH_ENABLED` (Section 9.3, Section 10.8.2) |
| `api.logStoreClaim` | `string` | `""` | A PersistentVolumeClaim that exists. The chart mounts it at `logStore.filesystem.dir`. Required with `logStore.type: filesystem`. The api render also fails for this type with more than one replica and no `logStore.sharedVolume: true` ([Section 3.5](03-data-model.md)). With `config.existingConfigMap` the chart mounts a given claim at `/var/lib/plumbline/logs`, and the operator keeps the replica rule. (Design decision.) |
| `controller.strategy` | `object` | `{}` (the Kubernetes default rolling update) | The Deployment `strategy` of the controller. A deployment with a required anti-affinity and only as many controller nodes as replicas must set `rollingUpdate` with `maxSurge: 0` and `maxUnavailable: 1` (Section 10.7.1). |
| `depotKv.image.repository` | `string` | `docker.io/valkey/valkey` | Valkey image |
| `depotKv.image.tag` | `string` | Required with `depotKv.enabled` | `<tag>@sha256:<index digest>` |
| `depotKv.maxmemory` | `string` | `1gb` (initial) | Valkey `maxmemory` ([Section 6.2](06-depot.md)). The render fails for `0` (no limit), and when `depotKv.resources.limits.memory` is less than 2 times this value or less than 512 MiB above it. (Design decision, ADR-040.) |
| `depotKv.aclSecret` | `string` | Required with `depotKv.enabled` | Secret with the ACL file of Valkey |
| `depotKv.tlsSecret` | `string` | Required with `depotKv.enabled` | Secret with `tls.crt` and `tls.key` of `depot-kv` |
| `depotKv.restartOnCertificateChange` | `bool` | `true` | The liveness check of Section 10.1.4 that restarts `depot-kv` after a certificate renewal |
| `depotHttp.storage.storageClass` | `string` | `""` (the default class of the cluster) | Storage class of the cache volume of each replica |
| `depotHttp.storage.size` | `quantity` | `20Gi` (initial) | Size of that volume. The chart mounts it at `depot.http.cacheDir` (with `config.existingConfigMap`: `/var/cache/depot-http`). It must be larger than `depot.http.cacheMaxBytes`. With an inline configuration the render fails otherwise. (Design decision.) |
| `api.egressHosts` | `list<string>` | `[]` | Host names of an extra egress rule of the `plumbline-api` network policy: `toFQDNs` on the port of the endpoint, default 443. An entry is `host` or `host:port`. A host without a port takes the port of the S3 endpoint with `logStore.type: s3`, else 443. The chart renders one `toFQDNs` rule for each port (ADR-038). An OIDC issuer outside the cluster also belongs in the list, for the discovery and the JWKS of the Web UI. The chart does not check it, because Cilium cannot match an issuer behind the in-cluster Gateway by name: the connection goes to the Envoy Pod ([Section 12.4](12-h3xinfra-deployment.md)). (Design decision, ADR-038.) With `logStore.type: s3` and `networkPolicies.enabled`, the render fails when the S3 host of the inline configuration, on the port of the endpoint, is not covered by the "Covered" rule below the table: an entry of this list or, for a host `<service>.<namespace>.svc` or `<service>.<namespace>.svc.cluster.local`, an `api.egressEndpoints` entry with that namespace and port. The S3 host is the host of `logStore.s3.endpoint`, else `s3.<region>.amazonaws.com`, with `<bucket>.` in front when the store uses the virtual host style (Section 3.5.2). Without such a host, the render fails when this list and `api.egressEndpoints` are both empty. When the host of `logStore.s3.endpoint` is an IPv4 address, the render fails, because neither list can cover it; the message names `logStore.s3.endpoint` and asks for a `<service>.<namespace>.svc` host name with an `api.egressEndpoints` entry, or an external host name (ADR-039). With `logStore.type: s3`, the render also fails when `api.secretMounts.s3` is empty. (Design decision, ADR-037.) The event sinks use the same list, with the render rules for sinks below the table (ADR-039). |
| `depotHttp.egressHosts` | `list<string>` | `[]` | Host names of the egress rule of the `depot-http` network policy. The list must cover `depot.http.hosts` and the Merge Confidence upstream. Required with `depotHttp.enabled` and `networkPolicies.enabled`. With an inline configuration, the render fails when a host or a redirect target of `config.depot.http.hosts` is not in the list. With `config.existingConfigMap`, the chart cannot see the hosts, and IN-17 checks the list. Without `depot.http.hosts` in the inline configuration, the chart checks the host list of the release (Section 6.6). (Design decision, ADR-036.) The Merge Confidence upstream must be in the list only while `config.depot.mergeConfidence.enabled` is `true` (render rules below the table, ADR-039). |
| `api.egressEndpoints`, `depotHttp.egressEndpoints` | `list<object>` | `[]` | Egress to peers in the cluster. Each entry has `namespace` (string, required), `matchLabels` (map of strings, required, not empty) and `ports` (list of integers from 1 to 65535, required, not empty). The chart renders one `toEndpoints` rule for each entry, with the label `k8s:io.kubernetes.pod.namespace` set to `namespace`, the given labels and the ports on TCP. `ports` are the Pod (container) ports: Cilium checks a `toEndpoints` rule against the port of the backend Pod after the Service translation. The render check of the "Covered" rule below the table needs the port of the URL (the Service port) in `ports`, so when a Service maps its port to another `targetPort`, list both ports. `toFQDNs` does not match a Service of the cluster, so an in-cluster event sink or the stub Mend server of ET-14 needs an entry here ([Section 12.4.5](12-h3xinfra-deployment.md)). (Design decision, ADR-039.) |

Secret mounts. The chart mounts each key of a Secret at the default path of its configuration key in Section 9.2. Thus the configuration needs no path keys.

| Value | Keys of the Secret | Mount path |
| --- | --- | --- |
| `controller.secretMounts.githubAppKey` | `private-key.pem` | `/etc/plumbline/secrets/github-app/private-key.pem` |
| `<component>.secretMounts.pgpass` (`controller`, `api`, `webhook`) | `pgpass` | `/etc/plumbline/secrets/pg/pgpass`. The chart sets `PGPASSFILE` to this path. |
| `controller.secretMounts.depotKvAdmin` | `admin-password` | `/etc/plumbline/secrets/depot-kv/admin-password` |
| `controller.secretMounts.tenants.<tenant id>` | The files of the tenant, for example `host-rules.json` | `/etc/plumbline/secrets/tenants/<tenant id>/` |
| `api.secretMounts.apiSecrets` | `server-secret`, `session-key`, `encryption-key` | `/etc/plumbline/secrets/api/server-secret`, `/etc/plumbline/secrets/ui/session-key`, `/etc/plumbline/secrets/ui/encryption-key` |
| `api.secretMounts.jobApiTls` | `tls.crt`, `tls.key` | `/etc/plumbline/tls/job-api/` |
| `api.secretMounts.depotHttpAdmin`, `depotHttp.secretMounts.adminToken` | `admin-token` | `/etc/plumbline/secrets/depot-http/admin-token` |
| `api.secretMounts.oidcClientSecret` | `client-secret` | `/etc/plumbline/secrets/oidc/client-secret` |
| `api.secretMounts.githubOauth` | `client-secret` | `/etc/plumbline/secrets/github-oauth/client-secret` |
| `api.secretMounts.s3` | `access-key-id`, `secret-access-key` | `/etc/plumbline/secrets/s3/` |
| `api.secretMounts.eventsHttp` | `http-hmac` | `/etc/plumbline/secrets/events/http-hmac` |
| `webhook.secretMounts.webhookSecret` | `secret` | `/etc/plumbline/secrets/webhook/secret` |
| `api.secretMounts.httpsTls`, `webhook.secretMounts.httpsTls` | `tls.crt`, `tls.key`, and the optional `ca.crt` for client certificates | `/etc/plumbline/tls/https/`, for the server HTTPS options of [Section 11.8](11-security.md). The chart mounts the Secret without `items`, because `ca.crt` is optional (design decision, ADR-038). |
| `depotHttp.secretMounts.tls` | `tls.crt`, `tls.key` | `/etc/plumbline/tls/depot-http/` |
| `depotHttp.secretMounts.mergeConfidenceKey` | `key` | `/etc/plumbline/mc/key`. Empty: no mount (OD-4). |

- `secretMounts.apiSecrets` mounts the Secret as two volumes with `items`: `server-secret` under `/etc/plumbline/secrets/api/`, and `session-key` and `encryption-key` under `/etc/plumbline/secrets/ui/`. No mount uses `subPath`.
- With an inline configuration and a sign-in mode in `config.ui.signInModes`, the render fails without `api.secretMounts.apiSecrets` when `config.ui.sessionKeyFile` or `config.ui.encryptionKeyFile` stays at its default path, without `api.secretMounts.oidcClientSecret` (mode `oidc`), or without `api.secretMounts.githubOauth` (mode `github`, or any mode with a value in `config.ui.github.clientId` for the GitHub account link of [Section 8.5](08-auth-rbac-ui.md), EE-180). The rule for a client secret applies only while its file stays at its default path ([Section 9.2](09-configuration.md)). An `extraSecretMounts` entry at the default directory counts as the mount. The conditions are those of CHK-03 for the `api` role ([Section 9.8](09-configuration.md)). (Design decision, ADR-038.)
- A component mounts only the Secrets that its `secretMounts` name. No other Pod template names them (ADR-013).
- Render rules for the event sinks and the Merge Confidence key (design decision, ADR-039). They apply only when the component renders and, except the IPv4 rule for `egressHosts` entries at the end of the egress item, only with an inline configuration. With `config.existingConfigMap`, the roles check CHK-15 and CHK-16 ([Section 9.8](09-configuration.md)), and IN-17 reviews the lists. Each failure message names the value and this section, never a secret value. When the part of `logStore.s3.endpoint`, `events.http.url` or `depot.mergeConfidence.upstream` between the scheme and the first `/`, `?` or `#`, without the user information up to its last `@`, is not a host name or an IP address with an optional port, the render fails with a message that names only the key, because the value may hold credentials (Section 9.3).
  - Egress, only with `networkPolicies.enabled`: with `http` in `config.events.sinks`, the host and port of `events.http.url` (default port 443; 80 for an `http://` URL of the development mode) must be covered on the `api` side. With `kafka`, each plain entry of `metadata.broker.list` or `bootstrap.servers` in `producerGlobalConfig` must be covered on the `api` side; a broker without a port has the port 9092 and matches only an `api.egressHosts` entry `host:9092`. A `file://` or `base64://` broker list is not checked. With `config.depot.mergeConfidence.enabled: true`, the host and port of `depot.mergeConfidence.upstream` (default port 443; CHK-16 refuses an `http://` upstream, also in the development mode) must be covered on the `depot-http` side. "Covered" means: an `egressHosts` entry of the role with the same host and port, or, for a host of the form `<service>.<namespace>.svc` or `<service>.<namespace>.svc.cluster.local`, an `egressEndpoints` entry of the role with that namespace and that port (the Service port of the URL) in `ports`; the policy itself needs the `targetPort` of the Pod, so a Service that maps ports needs both in `ports`. A `depotHttp.egressHosts` entry covers port 443 only; an upstream on another port needs a `depotHttp.egressEndpoints` entry. The chart cannot match labels to a Service; DT-04 and DT-06 test that part. An `egressHosts` entry that is an IPv4 address covers nothing, because `toFQDNs` matches only the addresses of DNS answers: with `networkPolicies.enabled`, the render fails for such an entry in `api.egressHosts` or `depotHttp.egressHosts` of a rendered component, and the message names the entry and points to a host name or an `egressEndpoints` entry. This rule reads only chart values, so it applies also with `config.existingConfigMap`: such an entry covers nothing whatever the source of the configuration. (Design decision, ADR-039.)
  - Mounts, also without `networkPolicies.enabled`: with `http` in the sinks and `events.http.hmacSecretFile` at its default path, `api.secretMounts.eventsHttp` or an `api.extraSecretMounts` entry at `/etc/plumbline/secrets/events`. With `kafka`, each `file://` value and each plain `ssl.*.location` path of the two Kafka maps is an absolute path without whitespace and, after path cleaning (a `..` that leaves the mount does not count), lies under the `mountPath` of an `api.extraSecretMounts` entry; for a value that is not such a path, the message names only the key; a `base64://` value needs no mount. With Merge Confidence on and `depot.mergeConfidence.keyFile` at its default path, `depotHttp.secretMounts.mergeConfidenceKey` or a `depotHttp.extraSecretMounts` entry at `/etc/plumbline/mc`.
- The chart sets `enableServiceLinks: false` on each Pod (Section 9.3).
- The `plumbline-api` Pod has the emptyDir volume `remediate-spool` with `sizeLimit: 512Mi` for the OSV scan, and the container default `ephemeral-storage` limit is 1Gi (Section 10.2.3). (Design decision, ADR-039.)
- The job image of each pool is a value of `config.pools[].image`, not a chart value of its own (Section 10.7.3).

### 10.9.5 Grafana dashboard (ADR-027)

With `grafanaDashboard.enabled: true`, the chart renders the ConfigMap `plumbline-dashboard`. It has the key `plumbline.json`, the label `grafana_dashboard: "1"` and the annotation `grafana_folder`. The dashboard has one variable, `pool`. It uses only the metrics of Section 10.4 and the recording rules of this specification. (Design decision.)

| Row | Panel | Metric or rule |
| --- | --- | --- |
| Control plane | Leader and lease changes | `plumbline_leader`, `plumbline_leader_changes_total` |
| Control plane | Versions and configuration hash of each role | `plumbline_build_info`, `plumbline_config_info` |
| Control plane | HTTP requests and `5xx` answers by role | `plumbline_http_requests_total`, `plumbline_http_request_duration_seconds` |
| Queue | Queue size and oldest wait by queue type | `plumbline_queue_size`, `plumbline_queue_max_wait` |
| Queue | Worker queues and their pools | `plumbline_worker_queue_size`, `plumbline_worker_queue_pools` |
| Dispatch | Active jobs against the capacity | `plumbline_jobs_active`, `plumbline_job_capacity`, `plumbline_kata_nodes` |
| Dispatch | Gates that hold, and the configuration check of each pool | `plumbline_dispatch_held`, `plumbline_config_check_state` |
| Dispatch | Dispatch steps by result | `plumbline_dispatch_total` |
| Jobs | Finished jobs by outcome, and outcome flags | `plumbline_jobs_total`, `plumbline_job_flags_total` |
| Jobs | Job time and start time (p50, p95) | `plumbline_job_duration_seconds`, `plumbline_job_startup_seconds` |
| Jobs | CPU and memory of the jobs | `plumbline:job_cpu_usage_cores:rate5m`, `plumbline:job_memory_working_set_bytes:max_by_class` |
| Jobs | Work disk by class | `plumbline_job_peak_disk_bytes` |
| Intake | Webhook deliveries by result, and the inbox age | `plumbline_webhook_deliveries_total`, `plumbline_webhook_inbox_oldest_seconds` |
| Intake | Scheduler fires and App Sync | `plumbline_scheduler_fires_total`, `plumbline_app_sync_last_success_timestamp_seconds`, `plumbline_appsync_unassigned_installations` |
| GitHub | Budget of each organization, and holds | `plumbline_github_rate_remaining`, `plumbline_github_rate_limit`, `plumbline_rate_hold_active` |
| Depot | Hit ratio of `depot-http` by host, and the cache size | `plumbline:depot_http_hit_ratio:rate1h`, `plumbline_depot_http_cache_bytes`, `plumbline_depot_http_cache_limit_bytes` |
| Depot | Hit ratio and memory of `depot-kv` | `plumbline:depot_kv_hit_ratio:rate1h`, `plumbline_depot_kv_used_memory_bytes`, `plumbline_depot_kv_evicted_keys_total` |
| Depot | Repository cache restores and uploads by result, and the share of `api.github.com` requests that reused a `304` (L3, ADR-036) | `plumbline_repo_cache_requests_total`, `plumbline_ingest_total`, `plumbline:job_github_revalidated_ratio:rate1h` |
| Events and database | Event backlog, lost events and table sizes | `plumbline_events_backlog`, `plumbline_events_dropped_total`, `plumbline_db_table_bytes` |

### 10.9.6 Chart `plumbline-job-namespace` (ADR-027)

The product repository has a second chart, `plumbline-job-namespace`, beside the chart `plumbline`. It has the objects of the job namespace. Its version equals the Plumbline version. Its OCI address is `oci://ghcr.io/coderpunch/charts/plumbline-job-namespace`. (Design decision.)

| Object | Owner section |
| --- | --- |
| ValidatingAdmissionPolicy `plumbline-job-pods` and its binding, with the second shape for the configuration check Pod | [Section 5.8](05-execution.md), [Section 5.16](05-execution.md) |
| ResourceQuota `plumbline-jobs` and PriorityClass `plumbline-job` | [Section 5.12](05-execution.md) |
| ServiceAccount `plumbline-job`, without a token and without a binding | [Section 5.2](05-execution.md) |
| Role and RoleBinding of the controller in the job namespace; ClusterRole and ClusterRoleBinding for the read of nodes and of the job namespace | [Section 11.4](11-security.md) |
| NetworkPolicy `plumbline-jobs-base`, the base policy of each Pod that is not a configuration check Pod | [Section 5.7](05-execution.md) |
| NetworkPolicy `plumbline-jobs-public443` for the profile `public443`; the policy `plumbline-jobs-allowlist` for the profile `allowlist`, only with `networkProfiles.allowlist.enabled` | Section 5.7 |
| NetworkPolicy `plumbline-jobs-validate`, without a rule. It denies all egress and ingress of a Pod with the label `plumbline.h3x.cat/kind: validate`. | Section 5.7, Section 5.16 |

| Value | Type | Default | Meaning |
| --- | --- | --- | --- |
| `namespace` | `string` | `plumbline-jobs` | The job namespace (ADR-019). The chart does not make the namespace. |
| `controller.serviceAccount.name` | `string` | `plumbline-controller` | Subject of the RoleBinding and the ClusterRoleBinding |
| `controller.serviceAccount.namespace` | `string` | `plumbline-system` | Namespace of that ServiceAccount |
| `apiNamespace` | `string` | `plumbline` | Namespace of `plumbline-api`, `depot-kv` and `depot-http`, for the egress rules of the job Pods |
| `runtimeClassName` | `string` | `kata-ci` | RuntimeClass that the admission policy requires |
| `fullImagePools` | `list<string>` | `[]` | Names of the pools with `imageVariant: full`, for the second image pattern of the policy (Section 5.8) |
| `quota` | `map<string,quantity>` | The values of Section 5.12 | `hard` values of the ResourceQuota |
| `priorityClass.value` | `int` | `1000` | Value of the PriorityClass `plumbline-job` |
| `publicEgressExceptCidrs` | `list<string>` | The private, CGNAT, loopback and link-local ranges of the policy in Section 5.7: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`, `169.254.0.0/16`, `127.0.0.0/8`, `fc00::/7`, `fe80::/10`, `::1/128` | Ranges that the profile `public443` leaves out. Layer 35 sets it from the list of layer 34 (Section 5.7). |
| `sitePublicIPv4` | `string` | `""` | The site public IPv4 address of Section 5.7. With a value, the chart adds `<value>/32` to the ranges that `public443` leaves out. |
| `siteIPv6Prefix` | `string` | `""` | The site IPv6 prefix of Section 5.7. With a value, the chart adds it to the ranges that `public443` leaves out. |
| `networkProfiles.allowlist.enabled` | `bool` | `false` | `true` renders the policy of the profile `allowlist`. The profile waits for test T6 (Section 5.7). |

- The chart has no object of the namespaces of the Plumbline roles. A deployment installs it with rights for the job namespace and for the cluster-scope objects.
- The `kind` tests of [Section 13.1](13-testing-milestones.md) install this chart. Thus the tests and each deployment use the same policy.
- On h3xinfra, Terraform layer `35-plumbline` renders the chart and applies the output (Section 12.2). Argo CD does not install it. Thus the ownership split of ADR-020 stays.

Sources: ADR-007, ADR-013, ADR-016, ADR-018, ADR-019, ADR-020, ADR-025, ADR-027, ADR-036, ADR-037, ADR-038; ADR-039; Q1; r1 EE-061, EE-238 to EE-247, U-38; Renovate spec Sections 5.1, 7.1, 7.17; Sections 12.3, 12.4, 12.7.1; `renovate/tools/docker/Dockerfile:L86-L89`, `:L121`; `renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L3-L4`; `renovate-ce-ee/.github/workflows/main.yml:L53`; `renovate-ce-ee/docs/installation-helm.md:L19`; `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L21-L22`; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L40-L42 (no PodDisruptionBudget).

## 10.10 Runbooks

Each runbook has a symptom, checks and actions. The owner runs the actions. Commands assume the namespaces of ADR-019. Run the SQL checks with `psql` on the primary instance of `plumbline-pg`, database `plumbline`.

### 10.10.1 No leader (`PlumblineNoLeader`)

Checks:

```bash
kubectl -n plumbline-system get pods -o wide
kubectl -n plumbline-system logs deploy/plumbline-controller --since=15m
```

```sql
SELECT name, holder, epoch, renewed_at, expires_at, now() AS db_now FROM leader_lease;
```

Actions:

1. If no controller Pod is ready, look at the Pod events. A Secret that does not exist, or a configuration error, stops the start.
2. If the Pods run but the lease row is old, check the database access of the controller. Then check `CNPG*` alerts.
3. If a LAN outage cuts off the arm64 nodes, recover the link first. Job VMs continue meanwhile.
4. After the recovery, check that `plumbline_dispatch_total` increases again.

### 10.10.2 Dispatch held or long waits (`PlumblineDispatchHeld`, `PlumblineQueueMaxWaitHigh`, `PlumblineQueueWithoutPool`)

Checks:

```promql
max by (gate) (plumbline_dispatch_held) == 1
plumbline_job_capacity
plumbline_kata_nodes
max by (queue) (plumbline_worker_queue_pools) == 0
```

Actions by gate:

| Gate | Action |
| --- | --- |
| `depot-http` | Section 10.10.9. |
| `rate-hold`, `content-limit` | Section 10.10.8. |
| `kube-api` | Check `KubeAPIServerQuorumLost`. Recover the control plane. The gate opens after one good probe of the job namespace (ADR-026). |
| `quota` | `kubectl -n plumbline-jobs describe resourcequota`. Delete Pods that stay after their job ended. The gate opens when the quota status shows room. A released entry stays `pending` and has no failure (ADR-026). If a follow-up entry exists, the release uses case B of the retry with the outcome `infra-failure` and writes a history row ([Section 5.1](05-execution.md)). |
| `paused` | The owner stopped dispatch. Set `PLUMBLINE_DISPATCH_ENABLED=true` again. |
| `depot-kv-cold` | Normal after a Valkey restart. It ends after the first job of each trust domain. |
| `job-image` | The pool image has a CLI version that this Plumbline version does not support. Set a supported digest (Section 10.7.3). |
| `config-check` (`PlumblineConfigCheckFailed`) | The configuration check of the pool did not pass ([Section 5.16](05-execution.md)). Read `state` and `message` with the query after this table. `failed`: the validator refused the configuration. Correct the pool configuration in Git. `error`: the check Pod ran and did not end with the exit code 0 or 1. Look at the Pod events in `plumbline-jobs`. A new checksum or a controller restart starts a new check. `pending` for a long time: the quota or the API server refuses the check Pod. The controller tries again every 30 s (initial), and this state is not an `error`. |
| No gate, long waits | The caps are full. Compare the mean job time with Section 10.2.2. Raise the tenant cap or add a Kata node. |
| No pool for a queue | Add the queue to a pool in the YAML file. Or remove the queue assignment through the System API. |

```sql
SELECT pool, state, attempts, exit_code, message, finished_at
FROM pool_check ORDER BY created_at DESC LIMIT 10;
```

A create that the quota or the API server refuses releases the claim. The gates `quota` and `kube-api` open by themselves ([Section 4.9](04-discovery-scheduling.md)).

### 10.10.3 No webhooks (`PlumblineNoValidWebhook`, `PlumblineWebhookInboxBacklog`)

Checks:

1. Look at the recent deliveries in the GitHub App settings (Advanced). A `401` answer means a secret mismatch (prototype:internal/httpserver/httpserver.go:L161-L164; [Section 4.5](04-discovery-scheduling.md) gives the answer codes). A `503` answer has one of two reasons, and its body tells which one:
   - `inbox unavailable`: the insert failed, for example because the database was down. The role logs the error `webhook inbox insert failed`.
   - `intake busy`, with the header `Retry-After: 5`: the body budget was in use ([Section 4.5.1](04-discovery-scheduling.md)). The role logs the warning `webhook refused: the body memory budget is in use`.
2. `sum by (result) (increase(plumbline_webhook_deliveries_total[1h]))`. Many `bad-signature` results mean a secret mismatch. The result `unavailable` counts both reasons of a `503`. A client that sends its body too slowly gets `400` and counts as `bad-request`.
3. For an inbox backlog, check that the API Pods are ready and that `plumbline_webhook_inbox_backlog` goes down. The `inbox-map` work has no `task` row ([Section 4.10](04-discovery-scheduling.md)).

Actions:

1. For a secret mismatch, set the same value in the App settings and in the webhook Secret. Then restart `plumbline-webhook`.
2. After an outage, and after `intake busy` answers, start App Sync through `POST /system/v1/sync`. App Sync asks GitHub to send the failed deliveries again (P1 §4.1).
3. For `intake busy` answers, look for slow clients that do not know the secret (many `bad-request` results at the same time). Limit them at the gateway. Without such clients, GitHub sent many large deliveries at the same moment, or the database was slow.
4. On a quiet weekend, the alert can fire without a fault. Raise N if this occurs often.

### 10.10.4 Late fires or App Sync (`PlumblineSchedulerLate`, `PlumblineAppSyncStale`)

Checks:

```sql
SELECT name, cron, last_scheduling, next_fire_at FROM scheduler_state ORDER BY name;
SELECT name, fire_at FROM scheduler_fire ORDER BY fire_at DESC LIMIT 20;
```

Actions:

1. If no leader exists, use Section 10.10.1.
2. For App Sync, read the controller log for `app sync` errors. A GitHub `401` means a wrong App key or App ID. Section 11.3 gives the key change.
3. The new leader does not replay a missed fire older than one interval (ADR-005). The next fire covers it.
4. If `plumbline_appsync_unassigned_installations` is above 0, an installation has no tenant. Add its account to a `tenants[].orgs` list ([Section 9.2](09-configuration.md)). Until then, Plumbline runs no job for it (ADR-026). If the gauge has no series, no App Sync has run in the current lease term. Then find the accounts in the last App Sync warning log `appsync: installations whose account is in no tenants[].orgs list`.

### 10.10.5 Infrastructure failures and stuck jobs (`PlumblineJobInfraFailuresRepeated`, `PlumblineJobStuck`)

Checks:

```bash
kubectl -n plumbline-jobs get pods -l app.kubernetes.io/name=plumbline-job,plumbline.h3x.cat/kind=job -o wide
kubectl get nodes -l h3xinfra.io/kata-ci=true
```

```sql
SELECT id, repo_id, state, attempts, pod_name, node_name, started_at, last_alive
FROM job WHERE state <> 'pending' ORDER BY started_at;
```

Actions:

1. If the failures are on one node, cordon that node. Then check `KubeNodeNotReady` and the journal of the Kata shim on the node.
2. A Pod stuck in `Terminating` after a VM fault is a known Kata pattern (r3 §9, KATA-3542). Delete the Pod with `--grace-period=0 --force` only after the node is down or the VM process is gone.
3. For a job without a Pod, cancel the job with `POST /plumbline/v1/jobs/{jobId}/cancel` of the extension API ([Section 7.4](07-api-reporting-events.md)). The controller revokes the token first.
4. If one repository fails again on healthy nodes, check its size class (test T9). A `maxPending` failure often means that no node has room.
5. For `PlumblineJobPodCreateDenied`, read the controller log for the refusal text of the API server. An admission denial names the rule of the policy `plumbline-job-pods`. The cause is a Pod template and a policy from different Plumbline versions, or a Plumbline bug. Install the chart `plumbline-job-namespace` of the same version (Section 10.9.6). A quota refusal does not raise this alert (Section 10.1.2).

### 10.10.6 Many failed jobs (`PlumblineJobFailureRatioHigh`)

Checks:

1. `sum by (outcome) (increase(plumbline_jobs_total{pool="<pool>"}[6h]))`.
2. Read the log of one failed job in the UI or Loki (Section 10.6).

Actions:

| Outcome | Action |
| --- | --- |
| `cli-error`, `unknown-error` after a CLI update | Set the previous job image digest on the pool (Section 10.7.3). |
| `access-token-error` | Check the App permissions and the installation ([Section 11.3](11-security.md)). |
| `timeout` | Check the job time (T9). A longer `jobTimeoutMinutes` (default 30), a larger class or a split of the repository can help. The maximum is 50 min (ADR-008). |
| `kernel-out-of-memory`, `resource-limit` | Give the repository a larger class. |
| `infra-failure` | Section 10.10.5. |

### 10.10.7 Token revoke failed (`PlumblineTokenRevokeFailed`)

The token is valid until it expires, at most 1 h after the mint (ADR-008). The controller retries the revoke until then, or until the controller process stops. A stop (for example a rollout) ends the retries. The log line `token revoke abandoned at process stop` then gives the job ID and `expires_at` (Section 5.5.3).

Actions:

1. Read the logs of all controller replicas for the revoke error and the job ID. A replica that lost the lease goes on with its revokes in back-off and counts them (Section 10.4.5).
2. If GitHub is down, wait. The token expires by itself.
3. If the revoke fails for another reason and the job VM is still there, delete the job Pod.

### 10.10.8 GitHub budget hold (`PlumblineRateHoldLong`)

Checks:

```promql
plumbline_github_rate_remaining / plumbline_github_rate_limit
plumbline_github_rate_reset_timestamp_seconds - time()
```

Actions:

1. The hold ends at the reset time. No action is necessary for one hold.
2. If holds occur each day, lower B (Section 10.2.2) or spread the schedules more.
3. Look for `403` or `429` answers with `Retry-After` in the job logs. These are secondary limits. Lower the tenant cap (r2 §9 "safe K").

### 10.10.9 `depot-http` down or upstream errors (`PlumblineDepotHttpDown`, `PlumblineDepotUpstreamErrors`)

Checks:

```bash
kubectl -n plumbline get pods -l app.kubernetes.io/name=depot-http -o wide
kubectl -n plumbline get pvc
```

```promql
sum by (host, code) (increase(plumbline_depot_http_upstream_requests_total[1h]))
```

Actions:

1. If a volume is not attached, follow the Longhorn procedure of the cluster.
2. If the volume is full, delete cache entries with `POST /plumbline/v1/depot/purge` of the extension API ([Section 7.4](07-api-reporting-events.md), [Section 6.6](06-depot.md)). Then raise the volume size. The purge goes to each replica. If one replica does not answer, the answer is `502` with the code `depot-partial` (ADR-027). Repeat the call when the replica is ready.
3. The gate `depot-http` closes only when all replicas fail 3 `/readyz` checks in a row. Dispatch starts again by itself when one replica is ready.
4. For upstream errors of one host, check the status page of that host. A `redirect-not-allowed` error in the `depot-http` log means that the host moved its files to a host outside the allowlist. Then add the new host to the allowlist in Git ([Section 6.6](06-depot.md)).

### 10.10.10 `depot-kv` down, evictions or closed connections (`PlumblineDepotKvDown`, `PlumblineDepotKvEvictions`, `PlumblineDepotKvClientsClosed`)

Jobs continue without the shared package cache (fail open, ADR-009). They send more upstream requests.

Actions:

1. Check the `depot-kv` Pod and its memory limit. An OOM kill means that `maxmemory` is too close to the limit ([Section 6.2](06-depot.md) gives the parts of the limit).
2. After the restart, check `plumbline_depot_kv_acl_operations_total{op="recreate"}`.
3. For evictions, compare `plumbline_depot_kv_used_memory_bytes` with `plumbline_depot_kv_maxmemory_bytes`. Then look at the L1 hit ratio (`plumbline:depot_kv_hit_ratio:rate1h`, [Section 6.10](06-depot.md)). Raise `maxmemory` and the memory limit of the Pod together. Some evictions are normal for an LRU cache. Raise the `for` value of the alert if the hit ratio stays good.
4. For `PlumblineDepotKvClientsClosed`, find the job. `plumbline_depot_kv_evicted_clients_total` grows: read the log of the `depot-kv` Pod. Each line `Evicting client:` has the address of the client in `addr=`, and the address is the IP of a job Pod. Valkey hides the user in this line. `plumbline_depot_kv_rejected_connections_total` grows: Valkey writes no line for a refused connection. Look for a job that runs much longer than normal, or for one with much network traffic to `depot-kv`.

   ```bash
   kubectl -n plumbline logs deploy/depot-kv --since=1h | grep 'Evicting client'
   kubectl -n plumbline-jobs get pods -o wide
   ```

5. Read the log of that job, and cancel the job ([Section 7.4](07-api-reporting-events.md)). The end of a job removes its ACL user, and Valkey then closes the connections of that user. Renovate itself uses one connection and small values, so the cause is code that the repository or a dependency ran. Follow [Section 11.5](11-security.md) if the cause is not a Plumbline bug.

### 10.10.11 Event backlog or lost events (`PlumblineEventsBacklog`, `PlumblineEventsDropped`)

Actions:

1. Check the sink: its address, its credentials, and the API log for sink errors. `plumbline_events_sink_errors_total` gives the error `code` (Section 10.4.7). For `http`, a `3xx` code means that the receiver redirects: the sink does not follow redirects. For `kafka`, a `message_too_large` code means that one record alone is larger than a size limit: `max.message.bytes` of the topic (or `message.max.bytes` of the broker), or the batch limit of the client, 1,000,012 bytes (the default of `franz-go`, equal to the Kafka default; no key of Section 7.9 changes it). The sink sends a refused batch again in smaller groups, down to one record. Only a record that is refused alone counts as a poison item. The publisher skips it at once, with no backoff and no later attempt, and counts it in `plumbline_events_sink_errors_total` and `plumbline_events_dropped_total`. The other records of the batch are delivered ([Section 7.9](07-api-reporting-events.md)). Check the limit of the topic. A record above the limit of the client cannot be delivered, for example a raw log line of almost 1 MiB ([Section 5.11.1](05-execution.md)).
2. The history cleanup deletes typed events older than 7 days. The publisher skips raw lines older than 7 days. Both count the lost events in `plumbline_events_dropped_total` (ADR-015). The publisher also counts poison items and the items of a sink that the configuration no longer has (ADR-039). Jobs do not stop (EE-195 fix). Lost events do not come back. Tell the owner of the sink.
3. To stop the delivery to a sink, remove it from `events.sinks` and restart the `api` role. The publisher drops the pending items of the removed sink and counts them. With `events.sinks: []`, nothing is delivered and the cleanup still runs (Section 7.9).

### 10.10.12 Certificate expires soon (`PlumblineTlsCertificateExpiring`)

Actions:

1. Check the cert-manager `Certificate` object of the endpoint. `CertManagerCertificateNotReady` tells a failed renewal.
2. The Go roles read a renewed certificate from the file without a restart ([Section 11.8.5](11-security.md)). `depot-kv` reads it only at start. Restart `depot-kv` after each renewal ([Section 12.2.5](12-h3xinfra-deployment.md)).

### 10.10.13 Merge Confidence errors (`PlumblineMergeConfidenceErrors`)

Actions:

1. `403` means that Mend refused the key. Check the key with the owner's Mend account. [Section 11.12](11-security.md) gives the key change. After a key change, restart `depot-http`, because it reads the key file only at start (Section 11.12).
2. For `5xx`, `502` or `504`, check the Mend status. To stop the aborted runs, set `depot.mergeConfidence.enabled: false` ([Section 7.8](07-api-reporting-events.md), [Section 9.2](09-configuration.md)). The CLI aborts each run that gets a `403`, a `5xx`, a timeout or a connection reset from the proxy (`renovate/lib/util/merge-confidence/index.ts:L284-L298`).

### 10.10.14 Job API refusals (`PlumblineJobApiAuthFailures`)

A job VM sent tokens that the job API refused. This can be a bug or a probe by code in the VM.

Actions:

1. Find the source Pods in the API log (field `job_id` and the client address).
2. Read the log of that job. Look for code that the repository or a dependency ran.
3. Follow [Section 11.5](11-security.md) if the cause is not a Plumbline bug.

### 10.10.15 PostgreSQL failover or loss

1. CNPG alerts fire. Check the CNPG cluster `plumbline-pg` in `plumbline-system`.
2. During a failover, Plumbline needs no action. All roles connect again (Section 10.1.2).
3. If CNPG loses both instances, use Section 10.8.2.

### 10.10.16 Suspected depot cache poisoning

Symptom: a Plumbline pull request proposes a version or a digest that the upstream registry does not show. [Section 11.11](11-security.md) gives the threat.

Actions:

1. Close the pull request. Do not merge it.
2. Delete the L1 keys of the trust domain with `POST /plumbline/v1/depot/kv/purge` and the body `{"domain": "<domainId>"}` ([Section 7.4](07-api-reporting-events.md)). The controller then deletes the keys of the prefix `plb:<domainId>:` page by page ([Section 6.5](06-depot.md)). The domain ID of a tenant is its tenant ID, or `<tenantId>.<credentialSetId>` for a second credential set ([Section 6.3](06-depot.md)).

   If the API is not available, the owner deletes the keys by hand. The `depot-kv` Pod has only the SHA-256 of the admin password ([Section 12.2.4](12-h3xinfra-deployment.md)). Thus, read the password from the Secret `plumbline-depot-kv-admin` and give it to `valkey-cli` through the variable `VALKEYCLI_AUTH`, not on the command line. Replace `DOMAIN_ID` with the domain ID and `CA_FILE` with the CA path of the chart. (Not verified: run the command against a test instance in M2.)

   ```bash
   kubectl -n plumbline-system get secret plumbline-depot-kv-admin -o jsonpath='{.data.admin-password}' \
     | base64 -d \
     | kubectl -n plumbline exec -i deploy/depot-kv -- sh -c '
         read -r VALKEYCLI_AUTH; export VALKEYCLI_AUTH
         valkey-cli --tls --cacert CA_FILE --user plumbline-admin EVAL "
           local cursor, n = 0, 0
           repeat
             local page = redis.call([[SCAN]], cursor, [[MATCH]], ARGV[1], [[COUNT]], 1)
             cursor = page[1]
             for _, key in ipairs(page[2]) do n = n + redis.call([[UNLINK]], key) end
           until cursor == [[0]]
           return n" 0 "plb:DOMAIN_ID:*"'
   ```

   The command prints the count of the deleted keys. The names of the keys stay inside `depot-kv`, because the code of a job can write a name with any bytes and of many MiB (Section 6.5). The other clients of `depot-kv` wait until the script ends. A script with 1,000,000 keys took 1.6 s. (Design decision, ADR-040.)

3. Delete the `depot-http` entries of the related host with `POST /plumbline/v1/depot/purge` (Section 7.4, Section 6.6).
4. Find the job that wrote the entry. Read its log and the repository change that it ran.
5. Run the affected repositories again.

### 10.10.17 Configuration hash mismatch (`PlumblineConfigMismatch`)

The roles of the two deployers read different versions of the configuration file ([Section 12.2.6](12-h3xinfra-deployment.md)).

Checks:

```promql
max by (role, config_sha256) (plumbline_config_info)
```

Actions:

1. If the controller has the new hash, merge the checksum change of `apps/plumbline` in `h3xinfra-apps` (Section 10.7.1, step 4).
2. If the Argo CD roles have the new hash, apply layer `35-plumbline`.
3. If a Pod of one role has an old hash, Kubernetes did not restart it. Check the `checksum/config` annotation of its Deployment.

### 10.10.18 Suspect push (`PlumblineSuspectPush`)

The Plumbline bot pushed to a default branch, and the commit is not the merge of a pull request of the bot ([Section 11.5](11-security.md), TM-28). Code in a job can have used the job token for this push.

Scope of the alert: it is the detection for a direct push of the bot to a default branch. The pull request path is closed by the ruleset of Section 11.5 (TM-28, ADR-034). With that ruleset and the `CODEOWNERS` file, a pull request that changes a workflow file waits for an approval of the owner. A repository without the ruleset is the residual risk. A deployment check must find such a repository (Section 11.5).

Checks:

1. Read the log of `plumbline-api` for the line of the suspect push. It names the repository, the commit and the delivery ID.
2. Look at the commit in the Activity view of the repository in GitHub.
3. A repository with `automergeType: branch` gives this event in normal operation. Then the commit is a dependency update of the bot.

Actions:

1. If the commit is a normal branch automerge, no action is necessary.
2. Else set `PLUMBLINE_DISPATCH_ENABLED=false` and revert the commit in the repository.
3. Find the job that ran for the repository at the time of the push. Read its log and the repository change that it ran.
4. Follow the incident steps of [Section 11.3](11-security.md) for the job token and the App key.

### 10.10.19 Wrapper input refused (`PlumblineWrapperInputRefused`)

The wrapper of a job stopped with exit code 80 ([Section 5.3.3](05-execution.md)). It refused the job input: a file, a setting or an environment name. The job got the outcome `infra-failure` (Section 5.9.3, ADR-035).

The cause is one of these:

- The controller and the job image have different job protocols. For example, a pool pins the image of another Plumbline release.
- Someone changed a job Secret, or put a different Secret in its place.

Checks:

1. Read the log of the job. The last line of the wrapper names the refused input (Section 5.3.4).
2. Compare the label `plumbline.h3x.cat/job-protocol` of the pool image with the job protocol of the release (Section 5.3.2).
3. If the two protocols are equal, find who can write Secrets in the job namespace. Only the controller must have this permission.

Actions:

1. For different protocols, set the pool image to the job image of the release, or update the controller (Section 10.7.1).
2. For a changed Secret, set `PLUMBLINE_DISPATCH_ENABLED=false`. Then follow the incident steps of [Section 11.3](11-security.md).

### 10.10.20 GitHub errors on RBAC calls

Callers with a platform token get `503` or `500` with `rbac-unavailable` ([Section 7.2](07-api-reporting-events.md)). This runbook has no alert. The signal is `plumbline_github_requests_total` with `code` `429`, `5xx`, `error` (no answer) or `403` on the RBAC endpoints of Section 10.4.2. GitHub often gives a rate limit as `403` with `Retry-After` or `x-ratelimit-remaining: 0`, and Plumbline counts it as `429` ([Section 8.4](08-auth-rbac-ui.md)). The metric holds the status of GitHub, so it does not separate this `403` from a `403` for the scope `none`.

Checks:

1. Read `Retry-After` of the answer. A long value is often the rate limit of the user who owns the token (Section 8.4). A `403` from GitHub with `Retry-After` is also a rate limit.
2. Check the GitHub status page.

Actions:

1. For a rate limit, tell the user to wait or to use fewer requests. All tokens of one GitHub user share one limit.
2. For a GitHub outage, use the server API secret or an API key for urgent work. Plumbline needs no action.

### 10.10.21 `s3` log store down

Log uploads of `logStore.type: s3` fail with `5xx`. This runbook has no alert. The signal is `plumbline_ingest_total{kind="log",result="error"}`.

Checks:

1. Read the API log. The error text names the store and the status, never a credential ([Section 3.5](03-data-model.md)).
2. Check the S3 service, its certificate and the network policy of `api.egressHosts` (Section 10.9.4).

Actions:

1. Restore the S3 service. Plumbline needs no other action. The stdout chunks serve the logs of the jobs that ended during the outage.
2. After a credential change, update the Secret of `api.secretMounts.s3` and restart `plumbline-api`.

### 10.10.22 UI sign-in fails

Users get the `401` page of the Web UI in a loop, or the sign-in of the mode `oidc` fails, while Keycloak is up. This runbook has no alert. The signal is `plumbline_auth_requests_total{scheme="ui-session",result="invalid"}`. A failed callback also writes a limited `session.sign-in` row with the result `denied` and a `cause` ([Section 8.3](08-auth-rbac-ui.md)). (Design decision, ADR-038.)

Checks:

1. Audience: `aud` of the ID token holds `ui.gateway.audience` (mode `gateway`) or `ui.oidc.clientId` (mode `oidc`).
2. Issuer: `iss` equals `ui.gateway.issuerUrl` or `ui.oidc.issuerUrl`, with the same final `/`.
3. Algorithm: the API log line of a new `gateway` session names `alg` and `kid` ([Section 8.5](08-auth-rbac-ui.md)). The value must be in `ui.gateway.signingAlgorithms`.
4. Clock: the node clocks and the Keycloak clock differ by less than `ui.gateway.clockSkew`.
5. JWKS: `plumbline-api` reaches the discovery document and the JWKS of the issuer, on coderpunch through Envoy port 10443 ([Section 12.4](12-h3xinfra-deployment.md)). A failure here gives the `503` page, not `401`.
6. Route: the HTTPRoute keeps the header `X-Oidc-Id-Token` ([Section 12.5](12-h3xinfra-deployment.md)).

Actions:

1. Correct the value of the check that failed and restart `plumbline-api` (ADR-016).
2. A user who still has no access signs out and signs in again, so that the Gateway gets a new ID token.

### 10.10.23 OSV scan fails (`PlumblineRemediateScanFailed`)

Signal: `plumbline_remediate_scans_total{result="failed"}` grows and no scan completes ([Section 4.11](04-discovery-scheduling.md)).

Actions:

1. Read the log of the `plumbline-api` replica that ran the `remediate-scan` task. The line names the step and the ecosystem.
2. Below schema 3, the scan stops at the start. Finish the controller update of Section 10.7.1: the new controller Pod applies migration 0003 at start. Then check `plumbline_schema_version` on all roles. The command `plumbline migrate` runs the same steps by hand ([Section 3.7.2](03-data-model.md)).
3. A `depot-http` error (`403`, `502`, `504`) means that the allowlist does not allow `/<ECOSYSTEM>/all.zip` of the OSV export host, or that the upstream fails. Check CHK-23 and Section 10.10.9.
4. An archive above the cap fails the run. The cap, `remediateArchiveMaxBytes`, is a release constant ([Section 4.11.3](04-discovery-scheduling.md)); no configuration key sets it. Record the size of the export. A release that raises the constant also raises the `sizeLimit` of `remediate-spool` and the `ephemeral-storage` limit of `plumbline-api` (Section 10.2.3).
5. The next run reads from the stored watermark of each ecosystem, so a failed run loses no advisory inside the lookback (Section 4.11.3). (Design decision, ADR-039.)

### 10.10.24 Refused connections (`PlumblineConnectionsRefused`)

Signal: `plumbline_http_connections_refused_total` grows. The role closed connections above the limit of a listener ([Section 7.1](07-api-reporting-events.md)). The client got no HTTP answer, so no request metric shows it.

Actions:

1. Read the labels. `reason="address"`: one client address holds too many connections. `reason="total"`: all clients of the listener together.
2. Find the address in the log of the role: the line "a connection above the connection limit was closed", at most one each minute for each listener.
3. If the address is a job Pod (`job-api` or `mirror`), read the log of that job. Look for code that the repository or a dependency ran. Cancel the job, and follow [Section 11.5](11-security.md) if the cause is not a Plumbline bug.
4. For `api` and `https` of `plumbline-api`, the address is the gateway. Look for many open log pages (each live log stream holds a connection, Section 10.2.3) and for clients that read slowly in the access log of the gateway.
5. The limits are release constants; no configuration key sets them. A further replica of the role adds connections. A release that raises a limit also changes the memory table of Section 10.2.5. (Design decision, ADR-040.)

Sources: ADR-005, ADR-008, ADR-009, ADR-015, ADR-016, ADR-019, ADR-022, ADR-025, ADR-026, ADR-027, ADR-034, ADR-035, ADR-037, ADR-038, ADR-039; r2 §7.4, §9; r3 §9; P1 §4.1, §13.1; P2 §9.4 (S5); Sections 6.3, 6.5, 6.10, 7.4, 12.2.4, 12.2.6; `renovate/lib/util/merge-confidence/index.ts:L284-L298`; `terraform/layers/22-monitoring/platform-health-rules.yaml`; `valkey-cli` variable `VALKEYCLI_AUTH` (https://valkey.io/topics/cli/, accessed 2026-11-28).

## 10.11 Parity rows of this section

This section owns these EE rows and this U-item. Appendix A gives the full map.

| Row | Feature | Status | Plumbline rule | Subsection |
| --- | --- | --- | --- | --- |
| EE-085 | More than one Server | covered | Stateless replicas of each role over PostgreSQL | 10.1.1 |
| EE-086 | Primary selection | covered | Lease row with a fencing epoch; TTL 15 s, renewal each 5 s | 10.1.1 |
| EE-087 | Primary-only cron jobs | covered | All periodic tasks start on the controller leader | 10.1.3 |
| EE-088 | Status on a non-primary Server | covered | Any API replica returns the full status from the database | 10.1.1 ([Section 7.3](07-api-reporting-events.md)) |
| EE-089 | Load balancer | covered | Kubernetes Services and Envoy Gateway routes | 10.1.4 |
| EE-090 | Worker scale methods | substitute | The dispatcher creates one Pod for each job; caps for the cluster, node, tenant and pool; no KEDA | 10.2 |
| EE-101 | Service logs | partial | Level, format and request logger; no debug mode that prints secrets | 10.6 |
| EE-198 | Metrics switch | covered | Port 9090 always on; the EE switch adds `GET /metrics` on port 8080; ServiceMonitors | 10.4.1 |
| EE-199 | Server Node.js runtime metrics | substitute | Go runtime and process metrics | 10.4.1 |
| EE-200 | Worker Node.js runtime metrics | substitute | Per-job disk and time metrics; CPU and memory from the kubelet series of the Pod through recording rules (Section 10.4.9, ADR-031) | 10.4.4, 10.4.5, 10.4.9 |
| EE-201 | `mend_renovate_queue_size` | substitute | `plumbline_queue_size`; EE name through a recording rule | 10.4.4, 10.4.8 |
| EE-202 | `mend_renovate_queue_max_wait` | substitute | `plumbline_queue_max_wait`; recording rule | 10.4.4, 10.4.8 |
| EE-203 | `mend_renovate_worker_queue_size` | substitute | `plumbline_worker_queue_size`; recording rule | 10.4.4, 10.4.8 |
| EE-204 | `mend_renovate_worker_queue_max_wait` | substitute | `plumbline_worker_queue_max_wait`; recording rule | 10.4.4, 10.4.8 |
| EE-205 | `mend_renovate_job_wait_time` | substitute | Summary `plumbline_job_wait_time` and histogram `plumbline_job_wait_seconds`; recording rules | 10.4.5, 10.4.8 |
| EE-238 | Images | partial | Own attested images, pinned by index digest; the job image is linux/amd64 only (ADR-033) | 10.9.1 |
| EE-239 | Image runtime facts | substitute | Own images; the job image keeps user `12021` and reports its CLI version | 10.9.1 |
| EE-240 | Helm chart structure | covered | One chart, parts with `enabled` values, no shared PVC | 10.9.2 |
| EE-241 | Worker pools in the chart | partial | `pools` in the values, written into the YAML file; a closed set of pool keys (ADR-033) | 10.9.2 |
| EE-242 | Chart Secrets | covered | No Secret from values; Sealed Secrets or Terraform | 10.9.2 |
| EE-243 | Chart value pitfalls | covered | `values.schema.json`, typed values, unknown keys stop the start | 10.9.2 |
| EE-245 | Chart distribution | covered | OCI chart on GHCR; chart version equals the Plumbline version | 10.9.2 |
| EE-246 | Docker Compose examples | not covered | Kubernetes only (Q1 default) | 10.9.3 |
| EE-247 | Release and version policy | covered | SemVer with the rules of Section 10.9.3 | 10.9.3 |
| U-19 | Owner of the periodic tasks | rule | All periodic tasks start on the controller leader; the event publisher uses the API lease `events` | 10.1.3 |

Design deviation: the design baseline names `api` as the component of EE-205 (Appendix A). The summary is a process metric, and the controller leader makes each claim. Thus the controller observes `plumbline_job_wait_time` (Section 10.4.5).

Sources: Appendix A (A.2, A.3); r1 §1.8, §1.10, §1.19, §1.26, U-19; ADR-005, ADR-011.
