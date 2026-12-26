# h3x tests

End-to-end tests of Plumbline spec Section 13.2 at the level `h3x`: they run
on h3xinfra against the deployed Plumbline. The Go tests have the build tag
`cluster` (Spec 13.1.5). They never run in the CI of a pull request. The M1
exit (Spec 13.4.3) runs the M1 tests, the M2 exit (Spec 13.4.4) the tests
of the section [M2 tests](#m2-tests), the M3 exit (Spec 13.4.5) the tests of
the section [M3 tests](#m3-tests), the M4 exit (Spec 13.4.6) the tests of the
section [M4 tests](#m4-tests), the M5 exit (Spec 13.4.7) the tests of the
section [M5 tests](#m5-tests), and a change that touches a component runs
the tests of that component again (Spec 13.3.1).

| Test | File | What it checks |
| --- | --- | --- |
| ET-01 | `et01_test.go` | A push to the first sandbox repository gives a job; the job runs in a Kata Pod on a Kata node and ends with `success`; the report and the debug log arrived at the job API (the TLS handshake with the run-time CA in the Kata Pod); an open pull request of the bot; with `H3X_PROM_URL`, `plumbline_config_check_state{state="passed"}` of the pool is 1; with `H3X_LOKI_URL`, Loki has the job stdout with `logContext` = job ID |
| ET-04 | `et04_test.go` | Cancel of a running Kata job through `POST /plumbline/v1/jobs/{jobId}/cancel`: `202 cancel-requested`, outcome `cancelled`, EE status `purged`, the Pod and the Secret go away, the job token gives `401` at GitHub (it gave `200` before the cancel) |
| ET-05 | `et05_test.go` | 8 jobs: at most `perNodeMaxJobs` job Pods on each node, at most min(`clusterMaxJobs`, ready Kata nodes x `perNodeMaxJobs`) in the cluster, no job Pod outside the Kata nodes, no `infra-failure`; then one Kata node cordoned: no new job Pod on it and the cap drops to 4; the controller runs on arm64 nodes without Kata |
| ET-11 | `et11_test.go` | The result of the configuration change: the two ConfigMaps `plumbline-config` are equal, each role reports their SHA-256 in `plumbline_config_info`, and `PlumblineConfigMismatch` did not fire in `H3X_ET11_WINDOW` |
| ST-03 | `st03_test.go` | `/api`, `/system`, `/plumbline`, `/metrics` and `/health` through the public host name get `404` from the gateway and no Plumbline answer |
| ST-08 | `st08_test.go` | `kubectl auth can-i --as` (with the groups of a ServiceAccount token) for each ServiceAccount of Spec 11.4.2: the rights of the controller and nothing else; no right for the other ServiceAccounts |
| ST-10 | `st10_test.go` | Probes from the container `renovate` of a running Kata job Pod (`kubectl exec`, Node.js of the job image): kube-dns, the job API port 8444, `depot-kv` and `depot-http` (when deployed) and `api.github.com:443` connect; the LAN targets, two Kata nodes on 10250, a controller Pod, the Service port 8080 of `plumbline-api`, the API server Service, `169.254.169.254` and `github.com:80` time out |
| DT-03 | `dt03_test.go` | The exact job Pod and the exact check Pod of each pool of the deployed configuration (built by `internal/jobpod`) pass `kubectl create --dry-run=server` in `plumbline-jobs`; the admitted Pods have the overhead and the node selector of the RuntimeClass `kata-ci` |
| MT-10 | `mt10_test.go` | The query of Spec 5.12.4, the Pod overhead, and the free memory and root file system of each Kata node from the kubelet summary, as a logged table |

## Environment

Each test skips when one of its variables is absent. The tests never log the
API key or the GitHub token.

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_KUBE_CONTEXT` | all except ST-03 | The kubectl context of h3xinfra, with the rights of an administrator (`exec` in `plumbline-jobs`, `cordon`, the node proxy) |
| `H3X_API_URL` | ET-01, ET-04, ET-05, ST-10 | The base URL of port 8080 of `plumbline-api`. The API has no internet route (Spec 12.5.1): use `kubectl -n plumbline port-forward svc/plumbline-api 8080` and `http://127.0.0.1:8080`, or a LAN route |
| `H3X_API_KEY` | ET-01, ET-04, ET-05, ST-10 | `serverApiSecret`, or an API key with full access: the scopes `system` and `org:write@*`. From M3 the job detail and the cancel of `/plumbline/v1` need a repository scope, and `system` alone gives none (Spec 8.3, Spec 8.4) |
| `H3X_SANDBOX_REPOS` | ET-01, ET-04, ET-05, ST-10 | Comma-separated sandbox repository full names. ET-01, ET-04 and ST-10 use the first one; ET-05 uses the first 8 |
| `H3X_GITHUB_TOKEN` | ET-01 | A token that can push to the first sandbox repository and read its pull requests |
| `H3X_ET01_PUSH_FILE` | ET-01 | The configuration file that the push changes; default `renovate.json` |
| `H3X_PUBLIC_URL` | ST-03 | `https://plumbline.app.h3x.cat` |
| `H3X_LOKI_URL` | ET-01 (optional) | The base URL of Loki, for example a port-forward |
| `H3X_PROM_URL` | ET-11, MT-10; ET-01 (optional) | The base URL of Prometheus, for example a port-forward |
| `H3X_ST10_LAN_TARGETS` | ST-10 | Comma-separated `host:port` of LAN addresses, for example the router and the NAS |
| `H3X_ET05_CORDON_NODE` | ET-05 (optional) | The Kata node to cordon; default the last ready Kata node by name (`h3xsrv03`) |
| `H3X_ET11_WINDOW` | ET-11 (optional) | The time since the apply of layer 35, as a Go duration; default `2h` |
| `H3X_LOG_MAX_BYTES` | each test that reads a job log (optional): ET-07, ET-13, ET-14, MT-09, MT-11, MT-13, SP-09, SP-11, SP-17, T11 | The `limits.uploads.logMaxBytes` of the deployment (Spec 9.2), as a quantity such as `128Mi` or a number of bytes; default `128Mi`. The tests read a job log (`GET /system/v1/jobs/logs/{jobId}`, Spec 7.3.4) in full, for up to 10 minutes, and never drop its end; a log above this size stops the test. A last line that is no JSON object (a run that stopped while it wrote) is skipped with a log line, but stops the test for a job with the outcome `success` |

## Run

```sh
export H3X_KUBE_CONTEXT=... H3X_API_URL=http://127.0.0.1:8080 H3X_API_KEY=... H3X_SANDBOX_REPOS=...
go test -tags cluster -count=1 -timeout 4h -v ./test/cluster/                 # all
go test -tags cluster -count=1 -v -run 'TestDT03|TestST08' ./test/cluster/    # one component
```

Preconditions:

- The sandbox repositories are installed in the App and have no other job in
  the queue. The first one has an outdated dependency, so a run gives a pull
  request, and a run takes long enough for ET-04 and ST-10 to see the state
  `running` (a minute or more).
- ET-01 makes a commit on the default branch of the first sandbox
  repository that changes only the trailing line break of `renovate.json`.
  The branch rules of that repository must allow the push of the token.
- ET-05 needs more running jobs than one node holds. The tenant of the
  sandbox repositories needs `maxConcurrentJobs` of 6 or more, the pool
  `maxConcurrentJobs` of 6 or more, and `limits.tenantStartsPerMinute` that
  starts them quickly enough. The coderpunch values of Spec 12.10 (tenant cap
  2) do not allow it: set the values for the test, or use a sandbox tenant.
  The test fails, with this reason, if the peak stays at the cap of one node.
  ET-05 cordons one Kata node and removes the cordon at the end, also after a
  failure.
- Each test that starts a job cancels it at the end if it is still active.

## Owner procedures

These checks are not Go tests, because a person or another repository makes
the change, or the pass condition needs a judgment. Record the result in the
M1 exit record.

| Test | Procedure | Pass condition |
| --- | --- | --- |
| ET-01, invalid configuration | Change the configuration of a test pool so that the validator refuses it (Spec 5.16), apply layer 35, and wait for the check Pod. | `GET /plumbline/v1/pools` (M3) or the row `pool_check` of the new checksum has the state `failed` and `message` holds the output of the validator; `PlumblineConfigCheckFailed` fires. This proves the write to `/dev/termination-log` in a Kata Pod with a read-only root. Revert the change. |
| ET-02 | Run a sandbox repository with a private `ghcr.io/coderpunch` dependency (`POST /system/v1/jobs/add`). | The job ends with `success`; the debug log (`GET /system/v1/jobs/logs/{jobId}`) shows the lookup of the dependency with the tenant host rule and no lookup failure for it. |
| ET-03 | Open a patch update with `automergeSchedule` on a sandbox repository and let `ci-ok` pass. | An `automerge` job merges the pull request inside the window, and not outside it. |
| ET-06 | Run a repository that extends `github>mend/herodevs-replacements:all` and a preset in a private repository of the organization that is in `tenants[].presetRepositories`. | The job ends with `success`, and the debug log shows both presets resolved. If T13 failed, run only the public preset (Spec 13.2.2). |
| ET-11, change | Change one value in `plumbline-config.yaml`. Apply layer 35. Between the two steps, watch the alerts. Merge the `h3xinfra-apps` change and wait until all rollouts end. | All roles restart one after the other. Then run `TestET11ConfigHash` with `H3X_ET11_WINDOW` set to the time since the apply. |
| MT-10 | Run `TestMT10KataNodeCapacity` with `-v` before the pilot. | Copy the logged table (free memory by requests, the Pod overhead, the free memory and the free root file system of each Kata node) into the pilot record. The query is the one of Spec 5.12.4: `max by (node) (kube_node_status_allocatable{resource="memory", node=~"h3xsrv0[1-3]"}) - sum by (node) (kube_pod_container_resource_requests{resource="memory", node=~"h3xsrv0[1-3]"})`. |

## M2 tests

The M2 tests check the depot, the dry-run stage and the measurements of
Spec 13.4.4. Most of them are measurements: they log a table for the M2
record (`docs/milestones/M2.md`, Spec 13.3.2) and fail only if a value is
absent or a limit of the spec is broken. Run them with `-v`.

| Test | File | What it checks |
| --- | --- | --- |
| SP-17 | `sp17_test.go` | A job of a pool with `dryRun: full`: the pool of the job has the key, `config.json` of the job Secret has `dryRun: full`, the debug log has `DRY-RUN:` lines, and the repository shows no write of the bot: no new branch, pull request or issue, no push to a bot branch (a prefix of `webhook.branchPrefixes` or the head of a bot pull request) or to the default branch, no change of `state`, `comments` or `updated_at` of a bot pull request or issue (the Dependency Dashboard too), and no new commit status or new or changed check run of the bot on the head of a bot branch or of the default branch |
| T9 | `t09_test.go` | For each repository of `H3X_T9_REPOS`, one job at a time: `durationMs`, the memory peak of the Pod sandbox (`container_memory_working_set_bytes{container=""}`), the emptyDir use each 10 s from the kubelet summary and from `df` in the job container, and the end value `diskUsedBytes` |
| T11 | `t11_test.go` | The time of each `install-tool` command, from the debug logs of the jobs with `depot-http` and without it |
| D1 | `d1_test.go` | Two jobs install the tool of `H3X_D1_URL`. After the first job, a `HEAD` of the original URL is a `hit` on a replica (a `HEAD` miss is not stored). The second request is a hit: the `plumbline_depot_http_requests_total` counts of the host during the second job show a hit result on a replica that held the entry, or else only a `miss` on a replica without the entry, which fetched upstream and then holds the entry. After the second job a `HEAD` gives `200` on each replica, and the purge of the original URL deletes the entry (the store key is the original URL) |
| D2 | `d2_test.go` | Ten parallel `GET` requests of `H3X_D2_URL` to each replica (kubectl port-forward): one upstream flight and one `miss` in each replica, the same body for each client, and the download time. A redirect hop is a separate upstream request under the entry host (Spec 6.6), so the test counts the final answers of `plumbline_depot_http_upstream_requests_total` (each `code` that is not a redirect); a GitHub release URL counts `302` and `200` for one flight |
| SP-09 | `sp09_test.go` | A job with a test budget that gives `429`: the `429` count of each replica, the outcome, and the debug log lines of the tool installs and of `osv-offline` |
| ET-07 | `et07_test.go` | Two jobs of the first sandbox repository; during the second one, `plumbline_depot_kv_keyspace_hits_total` and `plumbline_repo_cache_requests_total{result="hit"}` rise, and the `depot-http` counts of each replica show one hit of each of its two clients: a hit on a `URL_REPLACE` host for a tool install of Containerbase, and the hit of the one `osv-offline` request on `github.com` (no `github.com` request of the job without a hit; a further `github.com` hit counts for a tool install). The debug log of the second job must show `install-tool` commands and an `osv-offline` download without a failure |
| ET-19 | `et19_test.go` | The manual purge of Spec 10.10.16 with a test prefix: only the keys of `plb:<test domain>:` go, the admin password is on no command line and in no history file |
| MT-01 | `mt01_mt03_test.go` | Replay of recorded deliveries: each answer is `202`, and the p99 of `plumbline_http_request_duration_seconds{role="webhook"}` is below 1 s |
| MT-03 | `mt01_mt03_test.go` | `addedAt` of a job to the `creationTimestamp` of its Pod with a free slot: p95 below 5 s |
| MT-08 | `mt08_test.go` | `TestMT08DepotCycles`: the request table of each host and cycle (the SQL of Spec 6.10), ρ(h), ρ (at most `H3X_MT08_RHO`, initial 0.5), fewer requests in cycle B than in cycle Z for each repository, the GitHub budget ratios, the L2 effect and the L1 memory. `TestMT08KVKeyCounts`: the key count of each namespace. `TestMT08DockerHubRemaining`: the Docker Hub `ratelimit-remaining` |
| MT-09 | `mt09_test.go` | One cap step of the safe-K measurement: no `rate-limit-exceeded`, no secondary-limit line and no `Retry-After` of a host with a documented limit in the jobs of the window. Each CLI line for an answer with a `Retry-After` header counts: `will retry`, `delay … exceeds maxRetryAfter` (the CLI gives up), `reached maximum retries`, `date in the past` and `unsupported format` |
| MT-12 | `mt12_test.go` | `repo_cache.raw_size_bytes` of each moved repository, below `depot.state.maxBytes` |
| MT-13 | `mt13_test.go` | The two L3 ratios of Spec 6.10 for each moved repository: the `304` share of `api.github.com` in the second run (from the debug log) and `coreUsed` of the second run divided by the first (from Loki) |
| SP-06 | `sp06_test.go` | The secondary-limit answers and the `Retry-After` answers of the jobs of cycle B (counted as for MT-09) |
| SP-21 | `sp21_test.go` | The collaborator-permission operation and `GET /repos/{owner}/{repo}` with a fine-grained and a classic token of a test user, for a repository with `read`, one with `write` and one without access |

### Environment of the M2 tests

The variables of the M1 tests stay. The tests never log a token, the
webhook secret, the `depot-kv` admin password or the content of a job
`config.json`.

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_BOT_LOGIN` | SP-17 | The login of the bot of the Plumbline App, for example `plumbline-coderpunch[bot]` |
| `H3X_SP17_REPO` | SP-17 | A sandbox repository with an outdated dependency and a declared assignment to a queue that only a pool with `dryRun: full` serves |
| `H3X_T9_REPOS` | T9 | Comma-separated repositories of the dry-run stage (Spec 12.9.3) |
| `H3X_T11_DEPOT_JOBS`, `H3X_T11_NODEPOT_JOBS` | T11 | Comma-separated job IDs of runs in the pool `measure` and in the pool `measure-nodepot` (for example of cycles B and Z of MT-08) |
| `H3X_D1_REPO`, `H3X_D1_URL` | D1 | A sandbox repository whose run installs a tool with Containerbase, and the original GitHub release URL of that tool |
| `H3X_D2_URL` | D2 | The original URL of the largest tool download |
| `H3X_SP09_REPO`, `H3X_SP09_HOST` | SP-09 | A sandbox repository whose run installs a tool and downloads `osv-offline`, and the `depot.http.hosts` entry that has the test budget |
| `H3X_ET19_TEST_DOMAIN` | ET-19 (optional) | The test domain of the key prefix; default `et19-<random>` |
| `H3X_WEBHOOK_URL`, `H3X_WEBHOOK_SECRET` | MT-01 | The URL of `POST /webhook` of `plumbline-webhook` (for example a port-forward to the Service port 8080) and the webhook secret of the App |
| `H3X_MT01_DELIVERIES` | MT-01 | A directory of recorded deliveries, one JSON file each, in the form of `GET /app/hook/deliveries/{delivery_id}` of the GitHub API (`event`, `request.headers`, `request.payload`) |
| `H3X_MT03_ROUNDS` | MT-03 (optional) | How often each sandbox repository runs; default 1 |
| `H3X_MT08_CYCLES` | MT-08 | `Z=<start>/<end>,A=<start>/<end>,B=<start>/<end>`, RFC 3339 |
| `H3X_MT08_DOMAIN` | MT-08 (optional) | The domain ID of the measured repositories; default `coderpunch` |
| `H3X_MT08_RHO` | MT-08 (optional) | The acceptance value of ρ; default 0.5 (Spec 6.10) |
| `H3X_MT09_CAP`, `H3X_MT09_WINDOW` | MT-09 | The tenant cap of the step (1 to 6) and the time of the step; default `24h` |
| `H3X_MT12_REPOS` | MT-12 | Comma-separated full names of the moved repositories |
| `H3X_MT13_RUNS` | MT-13 | `<owner>/<repo>=<first job ID>:<second job ID>,...`: the first and the second normal run after each move |
| `H3X_SP06_WINDOW` | SP-06 | `<start>/<end>` of cycle B, RFC 3339 |
| `H3X_SP21_FINE_TOKEN`, `H3X_SP21_CLASSIC_TOKEN`, `H3X_SP21_USER`, `H3X_SP21_REPOS` | SP-21 | The two tokens and the login of the test user; `read=<repo>,write=<repo>,none=<repo>` |

The tests also use `H3X_KUBE_CONTEXT`, `H3X_API_URL`, `H3X_API_KEY`,
`H3X_SANDBOX_REPOS` (ET-07, MT-03), `H3X_GITHUB_TOKEN` (SP-17),
`H3X_PROM_URL` (T9, ET-07, MT-01, MT-08, SP-06) and `H3X_LOKI_URL` (MT-08,
MT-13).

How the tests reach the parts of the deployment:

- SQL runs with `psql` in the container `postgres` of the primary instance
  of `plumbline-pg`, database `plumbline` (`kubectl exec`, as
  `kubectl cnpg psql`; Spec 10.10). The statements keep their `$n`
  parameters; psql binds the values with `\bind`.
- `depot-http` is reached through `kubectl port-forward` to each replica
  (ports 8443 and 9090). The client trusts `ca.crt` of the Secret
  `plumbline-depot-http-tls` and checks the Pod name of the certificate.
- Purges of `depot-http` go through `POST /plumbline/v1/depot/purge` of the
  extension API (Spec 7.4): `H3X_API_KEY` needs the grant `system`.
- ET-19 runs the command of Spec 10.10.16 with `bash` (no history), and
  `valkey-cli` in the Pod `deploy/depot-kv` with the password on stdin. It
  makes a temporary ACL user `plb-et19-<random>` for the test keys, because
  the admin user cannot write keys, and deletes it at the end.
- The `coreUsed` values come from the controller lines `rate-limit delta` in
  Loki (`{namespace="plumbline-system"}`): `rateLimits.github.measurePerJob`
  must be `true` (Spec 6.10 step 2, Spec 12.9).

### Run of the M2 tests

```sh
go test -tags cluster -count=1 -run 'TestUpstreamFlights|TestSumBy|TestET07HTTPHits|TestET07OSVDownload|TestLimitAnswers|TestD1SecondRequest|TestBotChanges' ./test/cluster/  # counting rules on fixed data, no cluster
go test -tags cluster -count=1 -v -run 'TestSP17' ./test/cluster/                       # before the dry-run stage
go test -tags cluster -count=1 -timeout 12h -v -run 'TestT09|TestT11' ./test/cluster/    # dry-run stage
go test -tags cluster -count=1 -v -run 'TestMT08KVKeyCounts|TestMT08DockerHubRemaining' ./test/cluster/  # MT-08 steps 3, 9, 11
go test -tags cluster -count=1 -v -run 'TestMT08DepotCycles|TestSP06' ./test/cluster/   # after cycle B
go test -tags cluster -count=1 -timeout 4h -v -run 'TestD1|TestD2|TestSP09|TestET07|TestET19' ./test/cluster/
go test -tags cluster -count=1 -v -run 'TestMT12|TestMT13' ./test/cluster/              # after the first two normal runs of each move
```

Preconditions:

- No other job runs during D1, D2, ET-07, SP-09 and MT-03, because other
  jobs change the counters that these tests read and take the free slot of
  MT-03. Pause the schedules or use a quiet time.
- SP-17 runs before the dry-run stage (ADR-031). The sandbox repository
  needs an outdated dependency, so that a normal run would write. Nobody
  else writes to it during the test: the test fails on each change of a
  bot branch, of the default branch and of a bot pull request or issue.
- ET-07 needs a first sandbox repository whose run installs a Containerbase
  tool, sets `osvVulnerabilityAlerts: true`, runs with `depot.kv: rw`,
  `depot.http: true` and `depot.state: true`, and stores a repository
  cache. If its tool comes from `github.com`, a `github.com` request of
  the tool install without a hit in the second job makes the `osv-offline`
  hit impossible to tell apart, and the test fails: choose a repository
  whose tool and its version stay the same between the two jobs.
- SP-09 needs a test budget that the job exceeds: for example
  `budget: {concurrency: 1, requestsPerSecond: 0.05}` on the host entry and
  `depot.http.maxQueueWait: 2s`. Remove the test values after the test.
- MT-01 replays deliveries with new delivery IDs; the inbox worker processes
  them like new deliveries. Record only deliveries of the sandbox
  repositories.
- MT-08: follow the steps of Spec 6.10. Run `TestMT08DockerHubRemaining`
  before and after each cycle from a host that leaves through the public
  address of the Kata nodes, and `TestMT08KVKeyCounts` after cycles A and B.
- MT-09: change the tenant cap of the step (`tenants[].maxConcurrentJobs`)
  with layer 35, wait one step during the normal schedules, then run the
  test with the cap of the step. The highest cap whose step passes is the
  safe cap.

The SQL of MT-08 is the one of Spec 6.10, verbatim (`mt08Requests`):

```sql
-- $1, $2: start and end of one cycle. Add r.full_name to the GROUP BY for each repository.
SELECT h.key                AS host,
       sum(h.value::bigint) AS requests
  FROM job_history jh
  JOIN job_result jr ON jr.job_id = jh.id AND jr.attempt = jh.attempts
 CROSS JOIN LATERAL jsonb_each_text(jr.http_requests) AS h
 WHERE jh.started_at >= $1 AND jh.started_at < $2
 GROUP BY h.key
 ORDER BY requests DESC;
```

### Owner procedures of M2

| Test | Procedure | Pass condition |
| --- | --- | --- |
| ET-12 | Set a new job image digest on the canary pool only (Spec 10.7.3 steps 2 and 3). Apply layer 35 and merge the checksum in `h3xinfra-apps`. Run one job of the canary repository (`POST /system/v1/jobs/add`). Then set the digest on the default pool. | The canary job ends with `success` before the default pool changes. Record the job ID and the two digests. |
| ET-15 | Run the layer 30 backup Job for the target `plumbline` (Spec 12.7.5). | The backup set holds the database `plumbline` with the schema of all tables and without the rows of `job_log_chunk`, `job_artifact_part` and `repo_cache`. Record the Pod names of `plumbline-pg` (Spec 12.7.5). |
| MT-02 | After a replay of MT-01 (or for normal pushes), run the SQL below on the primary instance. | p95 below 5 s after the debounce (NFR-PERF-002). The SQL subtracts nothing: subtract the debounce of the event (Spec 4.5) from each value, or use events without a debounce. |
| T11 | `TestT11InstallToolCost` automates T11. | Copy the logged table into the M2 record. |
| MT-12, MT-13 | Run the tests after the first two normal runs of each move (Spec 12.9.4). | Copy the logged tables; set the final `depot.state.maxBytes` from the largest MT-12 value. |

```sql
-- MT-02: webhook delivery to pending job; $1, $2: start and end of the window.
SELECT percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM j.added_at - w.received_at)) AS p95_seconds,
       count(*)                                                                                  AS jobs
  FROM plumbline.webhook_inbox w
  JOIN plumbline.job_history j ON j.trigger_ref = w.delivery_id
 WHERE w.received_at >= $1 AND w.received_at < $2;
```

## M3 tests

The M3 tests check the reporting API and RBAC with real GitHub tokens
(Spec 13.4.5). `go vet -tags cluster ./test/cluster/` is the only CI step
for them; the owner runs them on h3xinfra after the M3 deployment.

| Test | File | What it checks |
| --- | --- | --- |
| ET-08 | `et08_test.go` | `TestET08DashboardModel`: for each repository of `H3X_ET08_REPOS`, one job (`POST /system/v1/jobs/add`) with the outcome `success`, then the 11 lists of `GET /api/v1/repos/{orgRepo}/-/dashboard` (Spec 7.6) equal to the lists of the open Dependency Dashboard issue: the same branches in each list and the same item text (title, pull request link, packages). The issue sections map to the lists by the heading table of ET-08; the subsections of a category belong to their list. A section with branch items and a heading that no table names fails. `TestET08HeadingTable`: the heading table against the dashboard source of the pinned CLI (Spec 7.6; run it at each CLI update with CT-07) |
| ET-09 | `et09_test.go` | With a fine-grained and a classic token of a test user: the scopes from GitHub match the precondition (read on one repository, write on the other), then each request of the Spec 8.4 permission matrix gives its status: the reads of both repositories `200`, the enqueue `201` or `200` on the write repository and `403` on the read repository, the organization rows by the organization scope, the filtered lists `200` without an item that the token has no scope for (U-34), `403` on the System rows and on the System rows of `/plumbline/v1` (pools, API keys, audit, depot), job detail and cancel of `/plumbline/v1` on a job of each repository. A token that GitHub refuses, a `ghs_` token, an empty value and no header give `401` |
| SP-13 | `sp13_test.go` | The permission answer for an internal repository: the visibility `internal` and `private: true` of `GET /repos/{owner}/{repo}`, the collaborator-permission operation and the scope of each lookup (logged); with `H3X_API_URL`, `GET /api/v1/repos/{orgRepo}` with the token gives `200` for `repo:read` or higher, else `403`. Without the variables it skips with the record line "no internal repository" |

### Environment of the M3 tests

The variables of the M1 and M2 tests stay. The tests never log a token.

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_ET08_REPOS` | ET-08 | Comma-separated sandbox repositories with the Dependency Dashboard on, in a pool without `dryRun` |
| `H3X_ET08_TITLE` | ET-08 (optional) | The `dependencyDashboardTitle` of the repositories; default `Dependency Dashboard` |
| `H3X_ET08_CLI_DASHBOARD` | ET-08 heading table | The path of `dependency-dashboard.js` of the job image (see "Run of the M3 tests") or of `lib/workers/repository/dependency-dashboard.ts` of the CLI tag |
| `H3X_ET09_FINE_TOKEN`, `H3X_ET09_CLASSIC_TOKEN` | ET-09 | A fine-grained and a classic token of the test user. The fine-grained token has the organization as its resource owner, the organization permission `Members: Read-only` and the repository permission `Metadata: Read-only`; the classic token has `repo` and `read:org` (Spec 8.2). The SP-21 tokens can be used |
| `H3X_ET09_REPOS` | ET-09 | `read=<owner>/<repo>,write=<owner>/<repo>`, optional `,none=<owner>/<repo>` (a repository without access) |
| `H3X_SP13_TOKEN`, `H3X_SP13_USER`, `H3X_SP13_REPO` | SP-13 | A token of a user with access to the internal repository, the login of that user, and the internal repository |

ET-08 also uses `H3X_API_URL`, `H3X_API_KEY` (full access: it enqueues and
reads the dashboard), `H3X_GITHUB_TOKEN` (reads the issues of the
repositories) and, optional, `H3X_BOT_LOGIN` (the issue must be of the
bot). ET-09 uses `H3X_API_URL` and `H3X_API_KEY` (it enqueues the job of
the read repository and cancels the jobs at the end). SP-13 uses
`H3X_API_URL` when it is set.

### Run of the M3 tests

```sh
go test -tags cluster -count=1 -run 'TestET08Rules|TestET09Matrix' ./test/cluster/   # the rules on fixed data, no cluster
id=$(docker create ghcr.io/coderpunch/plumbline-job:45.3.2)                          # the job image of the pin
docker cp "$id":/usr/local/renovate/dist/workers/repository/dependency-dashboard.js /tmp/ && docker rm "$id"
H3X_ET08_CLI_DASHBOARD=/tmp/dependency-dashboard.js go test -tags cluster -count=1 -v -run 'TestET08HeadingTable' ./test/cluster/
go test -tags cluster -count=1 -timeout 2h -v -run 'TestET08DashboardModel|TestET09|TestSP13' ./test/cluster/
```

Preconditions:

- `rbac.enabled: true` (Spec 12.10). The test user of ET-09 is on neither
  `rbac.systemAllowedUsers` nor `rbac.bypassUsers`, is a member (not an
  owner) of the organization, has the repository role `read` (not
  `triage`) on the read repository and `write` on the write repository.
  The repositories are installed in the App. The test stops with the
  reason if GitHub gives other scopes.
- ET-08: the repositories run in a pool without `dryRun` (a dry run writes
  no issue), have no other job during the test, and have no branch whose
  remediation is not possible (Spec 7.6 limit, ADR-037). Branches in
  several lists make the test stronger: for example a schedule (Awaiting
  Schedule), `dependencyDashboardApproval` (Pending Approval), open pull
  requests (Open) and a closed pull request (PR Closed (Blocked)).
- SP-13: the internal repository is installed in the App if `H3X_API_URL`
  is set.

### Owner procedures of M3

| Test | Procedure | Pass condition |
| --- | --- | --- |
| ET-08, judgment | Read the logged list counts of each repository next to the issue. | Each list of the issue has its branches in the same model list. If a difference comes from a case of the Spec 7.6 limits (remediation not possible), record it in `docs/milestones/M3.md` with the branch name and choose a sandbox repository without that case. |
| ET-08, CLI update | At each CLI update, run `TestET08HeadingTable` with the new job image before the image goes to a pool (Spec 7.6, CT-07). | The test passes. Else change the heading table of `et08_test.go` and Spec 7.6 in the same pull request. |
| ET-09 | Run `TestET09RealTokens` with `-v`. | The test passes. Copy the logged status table into `docs/milestones/M3.md`. |
| SP-13 | Run `TestSP13InternalRepoPermission` with an internal repository of the organization, if it has one. | Copy the logged lines into `docs/milestones/M3.md`. Without an internal repository, copy the record line of the skip ("SP-13 record: no internal repository"). |

## M4 tests

The M4 exit (Spec 13.4.6) runs these tests after the owner deploy of M4
(Keycloak client `plumbline`, layer 35 `edge.tf` with the route
`plumbline-ui` and the SecurityPolicy `plumbline-ui`, Spec 12.5).

| Test | File | What it checks |
| --- | --- | --- |
| ET-10 | `et10_test.go` | A cookie-jar client follows Envoy Gateway and the Keycloak login form (form `kc-form-login`). Non-member of `k8s-admins`: the `403` of Envoy, no Plumbline answer, no `__Host-plb_session`. Member: `200` of the UI, `__Host-plb_session` with `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/` and no `Domain`, Account role `admin` in mode `gateway`; with `H3X_KUBE_CONTEXT` the `alg` and `kid` of the log line "a gateway session was created" (Spec 8.5) as the record; the session held past one ID token lifetime (`refreshToken`, Spec 12.5.2): a page load without a trip to Keycloak and a form `POST`; the sign-out `303` to `/oauth2/sign_out`, then the `end_session_endpoint` of Keycloak, then `/ui/` sends to Keycloak again |
| ET-10 parsers | `et10_parse_test.go` | The login form and log line parsers on fixed data. No build tag: they run in each `go test ./...` |
| ST-03 | `st03_test.go` | `TestST03PublicRoute` also checks `/`, `GET /webhook`, `/uiapi`, `/oauthx` and `/oauth2/other` (`404`). `TestST03UIRoute`: `/ui/...`, `/ui/static/...` and `/oauth/...` without a session get `302` to the Keycloak issuer with `client_id=plumbline`, also with a forged `X-Oidc-Id-Token`; path tricks sent byte for byte (`/ui/../api/...`, `%2e%2e`, `..%2f`, `//api`, `..;`) get `400`, `404` or that `302`, never `200` and never a Plumbline answer |

### Environment of the M4 tests

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_PUBLIC_URL` | ET-10, ST-03 | `https://plumbline.app.h3x.cat` |
| `H3X_OIDC_ISSUER` | ET-10, ST-03 (optional) | The issuer of the realm; default `https://auth.app.h3x.cat/realms/h3xinfra` (Spec 12.5.2) |
| `H3X_ET10_MEMBER_USER`, `H3X_ET10_MEMBER_PASSWORD` | ET-10 | A Keycloak test user in the group `k8s-admins`. Never logged |
| `H3X_ET10_NONMEMBER_USER`, `H3X_ET10_NONMEMBER_PASSWORD` | ET-10 | A Keycloak test user not in `k8s-admins`. Never logged |
| `H3X_ET10_ID_TOKEN_LIFETIME` | ET-10 (optional) | The ID token lifespan of the realm; default `5m`. The test holds the session for this time and 30 s |
| `H3X_KUBE_CONTEXT` | ET-10 (optional) | Reads the `alg` line of the api Pods (`kubectl logs`) |

The test users have no second factor and no required action (a password
change or terms page stops the form flow). Keep the passwords out of the
shell history, for example with `read -rs`.

### Run of the M4 tests

```sh
go test -count=1 -run 'TestET10Parse' ./test/cluster/                 # parsers, no cluster
read -rs H3X_ET10_MEMBER_PASSWORD; read -rs H3X_ET10_NONMEMBER_PASSWORD
export H3X_ET10_MEMBER_PASSWORD H3X_ET10_NONMEMBER_PASSWORD
go test -tags cluster -count=1 -timeout 30m -v -run 'TestET10|TestST03' ./test/cluster/
```

### Owner procedures of M4

| Test | Procedure | Pass condition |
| --- | --- | --- |
| ET-10 | Run `TestET10GatewaySignIn` with `-v` and copy the `ET-10 record` lines (alg, kid) into `docs/milestones/M4.md`. | The test passes. |
| ET-10, fallback | When the Keycloak login page changes (another theme, a second factor) and the form flow fails, do the test in a browser in a private window: (1) open `https://plumbline.app.h3x.cat/ui/` and sign in as the non-member: the page is the `403` of Envoy, not a Plumbline page, and the browser has no cookie `__Host-plb_session`; (2) in a new private window sign in as the member: the UI opens; the developer tools show `__Host-plb_session` with `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/`; the Account page shows the role `admin` and the mode `gateway`; (3) `kubectl -n plumbline logs -l app.kubernetes.io/name=plumbline-api --since=10m \| grep 'a gateway session was created'` shows the `alg` and `kid`; (4) wait one ID token lifetime and 30 s, reload the Account page (no trip to Keycloak in the network tab) and press Sign out: the browser goes over `/oauth2/sign_out` to the Keycloak logout and `/ui/` asks for a sign-in again. | Each step as written. Record the steps, the `alg` and the `kid` in `docs/milestones/M4.md`, with the reason of the fallback. |
| ST-03 | Run `TestST03PublicRoute` and `TestST03UIRoute` with `-v` after the deploy of the UI route. | Both pass. |

## M5 tests

The M5 exit (Spec 13.4.7) runs these tests after the owner deploy of M5:
the package index (`api.enableReporting`, `api.betaPackagesEnabled` and a
pool with `packageIndex: true`), the OSV `remediate` scan, the event sinks,
and, for ET-14 only, the Merge Confidence window of Spec 12.6.5.
`go vet -tags cluster ./test/cluster/` is the only CI step for the h3x
tests. Their evaluators on fixed data (`TestRemediateLogParse`,
`TestRemediateJobChecks`, `TestRemediateFixEvidence`, `TestSP11Contrast`,
`TestMT11RecordTable`, `TestMT11JobSelection`, `TestET14Helpers`) and the
job log reader of all h3x tests (`TestJobLogRead`) are in the files
`et13_parse_test.go`, `sp11_parse_test.go`, `mt11_parse_test.go`,
`et14_parse_test.go` and `joblog_parse_test.go` with no build tag, so they
run in each `go test ./...` of CI, as the ET-10 parsers (M4 Q-96). The
records go into `docs/milestones/M5.md`.

| Test | File | What it checks |
| --- | --- | --- |
| SP-12 | `sp12_test.go` | One job of a repository with two base branches. The usages of the repository endpoint (`searchUsages` of `repository-packages.graphql`, Spec 7.7) have one base branch only, the base branch of the report (Spec 7.6: the first key of the cache scan map with package files, else `defaultBranch`). The test logs the branch for the SP-12 record; with `H3X_SP12_BASE_BRANCH` it also checks it |
| ST-10, M5 part | `st10_test.go` | With `H3X_ST10_SINK_TARGETS`, each event sink (the Kafka broker, the HTTP sink) is probed from the container of a running Kata job Pod and must time out (FR-EVT-008, Spec 7.9, Spec 11.7) |
| ET-13 | `et13_test.go` | `TestET13Remediate`: the scan of Spec 4.11.3 enqueues a remediate job with priority 85 for a dependency with a known `HIGH` advisory; the job runs with the remediate preset (Spec 4.11.4) and opens the fix pull request. The test takes the job of the repository that has the reason `remediate` and was no remediate job before the wait, whatever its `addedAt`: a new job, or a pending entry that the enqueue of the scan joined (Spec 3.3.2: the entry keeps its ID, `addedAt`, `requestedBy` and `triggerRef` and takes the reason and the priority); `H3X_ET13_JOB` names the job instead. The job must have the reason `remediate` and the priority 85. With `requestedBy` `system:remediate-scan` its `triggerRef` is the ID of the first matching advisory (step 6 of Spec 4.11.3) or null (step 8, the re-drive of a mark); an empty `triggerRef` fails the test; another `requestedBy` (a joined entry) is logged. The fix must come from the OSV lookup of the job: its log must have an OSV finding with a fix (the line "Setting allowed version ... to fix vulnerability ..."; with `H3X_ET13_ADVISORY`, a finding of that advisory), and a created pull request with a branch that ends in `-vulnerability` and `[SECURITY]` in the title must name the package of such a finding (names compared in lower case, with `-`, `_` and `.` as one, as the CLI writes Python package names). The pinned CLI also makes such pull requests from the GitHub (Dependabot) alerts of the repository, in each job, so the repository needs its Dependabot alerts off (owner procedure below): package rules of GitHub alerts in the job log (the line "alert package rules") fail the test, and with `H3X_GITHUB_TOKEN` the test reads the setting before the wait (`GET /repos/{owner}/{repo}/vulnerability-alerts`: `204`, on, stops the test; `404` is off; `403`, a token without Administration read, is logged). With `H3X_GITHUB_TOKEN` the test reads each created pull request on GitHub, and the fix pull request must be open; without it, the test takes the branch (platform line) and the title (worker line) of the two "PR created" lines of the job log, and fails when a line is missing. `TestRemediateLogParse`, `TestRemediateJobChecks` and `TestRemediateFixEvidence` (`et13_parse_test.go`, no build tag): the log parser of ET-13, SP-11 and MT-11, the job selection and the field check of ET-13 and SP-11, and the fix evidence of ET-13 on fixed data |
| SP-11 | `sp11_test.go` | The global `force.osvVulnerabilityAlerts` of the remediate preset overrides `osvVulnerabilityAlerts: false` of the repository: the remediate job log has the OSV lookup and an advisory. The test takes and checks the remediate job as ET-13 does (`H3X_SP11_JOB` names it). Then the contrast check shows that the value `false` is in effect outside `remediate`: the newest job of the repository with another reason (an active one is waited for), or, when there is none, its log is absent or ends before the update lookup, or it ran as a remediate job (an enqueue joined it, Spec 4.7.2), a job that the test enqueues, must have the line "Package releases lookups complete" and no OSV lookup. The test fails when the contrast log has the OSV lookup (the repository, a preset that it extends or an inherited configuration sets `true`) and when it cannot produce a contrast job. With `H3X_GITHUB_TOKEN` it also refuses a value other than `false` in the configuration file. `TestSP11Contrast` (`sp11_parse_test.go`, no build tag): the contrast check on fixed data |
| MT-11 | `mt11_test.go` | `TestMT11Coverage`: for each manager of EE-215 the advisories, the fixes of the CLI, the advisories without a fixed version and the pull requests of the newest finished (or the named) remediate job, as the table of `docs/milestones/M5.md`; it fails only when a value is absent. Without `@<jobId>` it reads all pages of the jobs of the repository (Spec 7.2 cursor) and logs each newer remediate job that is still pending or running. The column "Fix pull request" has only the vulnerability fix pull requests of the CLI (a branch that ends in `-vulnerability` and `[SECURITY]` in the title) whose title names the package of an OSV finding with a fix of the job, as in ET-13; the Result cell lists the other vulnerability pull requests of the job (the CLI makes them from the GitHub alerts of the repository), the other pull requests (ordinary updates), as unclassified each pull request whose "PR created" lines lack the branch or the title, and the number of package rules of GitHub alerts in the log. The repositories need their Dependabot alerts off, as for ET-13 (owner procedure below). `TestMT11RecordTable` and `TestMT11JobSelection` (`mt11_parse_test.go`, no build tag): the parser, the table and the job selection on fixed data |
| ET-14 | `et14_test.go` | `TestET14MergeConfidence`: Merge Confidence through the proxy of `depot-http` with the stub Mend server: the switches and the configuration check of the pool; the stub got the availability path and both lookup paths below its base path with a key that is not the placeholder and only `Accept`, `Authorization` and `User-Agent`; `plumbline_mc_proxy_requests_total` grew; the debug log has "merge confidence API - successfully authenticated" and no certificate error (the run-time CA, ADR-027); `matchConfidence` puts the high update on the group branch and the low update on its own branch, with the status check `renovate/merge-confidence`. Then it records the error kind of the CLI and the outcome without a ready endpoint (Spec 7.8), first for the Service of the stub, then for the ClusterIP Service `depot-http`: it patches the selector of the Service to a label that matches no Pod (the replicas and `depot-http-headless` stay, so the depot-http gate of the controller stays open, which the test checks) and restores it at the end. Both records are part of ET-14. `TestET14Helpers` (`et14_parse_test.go`, no build tag): the helpers on fixed data |

### Environment of the M5 tests

The variables of the M1 to M4 tests stay: `H3X_KUBE_CONTEXT`, `H3X_API_URL`
and `H3X_API_KEY` (full access) for each test, `H3X_GITHUB_TOKEN` for the
tests that read a repository, `H3X_PROM_URL` where it says optional, and
`H3X_LOG_MAX_BYTES` for the tests that read a job log. The tests never log
a token, the API key or the Mend key; the stub shows a credential only as
its SHA-256.

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_SP12_REPO` | SP-12 | A sandbox repository with two base branches (`baseBranches`), `<owner>/<repo>` |
| `H3X_SP12_BASE_BRANCH` | SP-12 (optional) | The base branch that the ingest must take (the first base branch with package files); without it the test only records the branch |
| `H3X_ST10_SINK_TARGETS` | ST-10 (optional) | Comma-separated `host:port` of the event sinks in the cluster or in a private range |
| `H3X_REMEDIATE_WAIT` | ET-13, SP-11 (optional) | How long the test waits for a remediate job of the repository, and then again for its end, as a Go duration; default `2h`. One test can take up to 2 x `H3X_REMEDIATE_WAIT`, and SP-11 up to 2 hours more for its contrast job (an active job of another reason, then a new job, each up to 60 minutes): give each of the two tests its own `go test` command with a `-timeout` above that plus a margin (below) |
| `H3X_ET13_REPO` | ET-13 | A sandbox repository with a dependency of a known `HIGH` advisory, with its Dependabot alerts off and without `osvVulnerabilityAlerts: true` in its configuration (owner procedure below) |
| `H3X_ET13_ADVISORY` | ET-13 (optional) | The advisory ID of which the job log must have an OSV finding with a fix; without it, each OSV finding with a fix counts |
| `H3X_ET13_JOB` | ET-13 (optional) | A remediate job of the repository: no wait for a new one |
| `H3X_SP11_REPO` | SP-11 | A sandbox repository with `osvVulnerabilityAlerts: false` and a dependency with an advisory |
| `H3X_SP11_JOB` | SP-11 (optional) | A remediate job of the repository: no wait for a new one |
| `H3X_SP11_FILE` | SP-11 (optional) | The repository configuration file, read with `H3X_GITHUB_TOKEN`; default `renovate.json` |
| `H3X_MT11_REPOS` | MT-11 | `manager=<owner>/<repo>` for each manager of EE-215, comma-separated; `manager=<owner>/<repo>@<jobId>` names the remediate job; without it the test takes the newest finished remediate job. Each repository with its Dependabot alerts off and without `osvVulnerabilityAlerts: true` in its configuration, as for ET-13 |
| `H3X_MT11_RECORD` | MT-11 (optional) | The file of the record table; default `plumbline-mt11-record.md` in the temporary directory |
| `H3X_ET14_REPO` | ET-14 | The sandbox repository with the `renovate.json` of `TestET14MergeConfidence` (two dependencies with one update each) |
| `H3X_ET14_LOW`, `H3X_ET14_HIGH` | ET-14 | `<datasource>/<package as the CLI escapes it>/<from>/<to>` of the update that gets `low` and of the update that gets `high` |
| `H3X_ET14_LOW_BRANCH` | ET-14 | The branch of the low update, for example `renovate/left-pad-1.x` |
| `H3X_ET14_GROUP_BRANCH` | ET-14 (optional) | The branch of the group "et14 confident"; default `renovate/et14-confident` |
| `H3X_ET14_STUB_NAMESPACE` | ET-14 (optional) | The namespace of the stub; default `plumbline-spike` (Spec 12.6.5) |
| `H3X_ET14_STUB_NAME` | ET-14 (optional) | The Deployment, the Service and the label `app.kubernetes.io/name` of the stub; default `mend-stub` |
| `H3X_ET14_STUB_TLS_SECRET` | ET-14 (optional) | The Secret of the stub certificate with `ca.crt`; default `<stub name>-tls` |
| `H3X_ET14_NO_ENDPOINTS` | ET-14 (optional) | The record of Spec 7.8: `both` (default), or `stub` and `depot-http` to run the two parts in separate windows; `none` fails the test (the record is incomplete) |

### Run of the M5 tests

```sh
go test -count=1 -run 'TestRemediateLogParse|TestRemediateJobChecks|TestRemediateFixEvidence|TestSP11Contrast|TestMT11RecordTable|TestMT11JobSelection|TestET14Helpers|TestJobLogRead' ./test/cluster/   # fixed data, no cluster, no build tag
go test -tags cluster -count=1 -timeout 2h -v -run 'TestSP12|TestST10|TestMT11Coverage' ./test/cluster/
go test -tags cluster -count=1 -timeout 5h -v -run 'TestET13Remediate' ./test/cluster/    # above 2 x H3X_REMEDIATE_WAIT (default 2h) plus a margin
go test -tags cluster -count=1 -timeout 7h -v -run 'TestSP11ForceOSV' ./test/cluster/     # above 2 x H3X_REMEDIATE_WAIT plus 2 h for the contrast job plus a margin
go test -tags cluster -count=1 -timeout 4h -v -run 'TestET14MergeConfidence' ./test/cluster/   # in the ET-14 window only; three jobs of up to 60 min each
```

A `go test` timeout stops the whole binary: the tests after it and their
cleanups (for example the cancel of a remediate job) do not run. With
another `H3X_REMEDIATE_WAIT`, set `-timeout` of the ET-13 command above 2 x
that value plus 30 minutes, and of the SP-11 command above 2 x that value
plus 2 hours 30 minutes (the contrast job).

### Owner procedures of M5

The ET-14 window (Spec 12.6.5, M5 Q-101, Q-102). The owner has no Mend
key (OD-4), so ET-14 uses the stub Mend server: the test fakes image of
`test/kind` in the mode `mend` (`fakes mend --addr :8443 --base /`). The
release workflow never pushes that image.

1. Set `spike_enabled = true` (Spec 12.6.5). Add to the policy of
   `plumbline-spike` an ingress rule from the `depot-http` Pods (namespace
   `plumbline`, `app.kubernetes.io/name: depot-http`) on TCP 8443 to the
   stub Pods: the namespace has default-deny ingress.
2. In `plumbline-spike`, apply a cert-manager Certificate of the internal CA
   issuer for `mend-stub.plumbline-spike.svc` (Secret `mend-stub-tls` with
   `tls.crt`, `tls.key` and `ca.crt`), a Deployment `mend-stub` (label
   `app.kubernetes.io/name: mend-stub`, the fakes image in the mode `mend`,
   the Secret mounted at `/etc/fakes/tls`, container port 8443) and a
   Service `mend-stub` on port 8443. The image is the test fakes image of
   `test/kind`, which no workflow pushes; build it as `test/kind/setup.sh`
   does and push it to a registry that you control and that h3xinfra can
   pull from:

   ```sh
   ctx=$(mktemp -d)
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$ctx/fakes" ./test/kind/fakes
   docker build -f test/kind/images/fakes.Dockerfile -t <registry>/plumbline-fakes:et14 "$ctx"
   docker push <registry>/plumbline-fakes:et14
   ```

   Reference the image by the digest that the push prints
   (`<registry>/plumbline-fakes@sha256:...`). The binary is for amd64: set
   the `nodeSelector` `kubernetes.io/arch: amd64` on the Pod (or build with
   `GOARCH=arm64` for arm64 nodes). The ENTRYPOINT is `/usr/local/bin/fakes`,
   so the container `args` are `[mend, --addr, ":8443", --base, /]`. The
   default certificate and key paths are `/etc/fakes/tls/tls.crt` and
   `/etc/fakes/tls/tls.key`; an image pull Secret goes in the Pod spec if
   the registry is private.
3. Make a dummy key Secret (any value of printable ASCII that is not the
   placeholder token) and set `depotHttp.secretMounts.mergeConfidenceKey`
   to it. With the default `depot.mergeConfidence.keyFile`, the render of
   an inline configuration fails without this mount (Spec 10.9.4).
4. Set `depotHttp.egressEndpoints` to
   `[{namespace: plumbline-spike, matchLabels: {app.kubernetes.io/name: mend-stub}, ports: [8443]}]`.
   `toFQDNs` does not match a Service of the cluster, so `depotHttp.egressHosts`
   cannot allow the stub. With an inline configuration and
   `networkPolicies.enabled`, the render fails when neither list covers the
   upstream (Spec 10.9.4); with `config.existingConfigMap`, IN-17 checks it.
5. In the configuration: `depot.mergeConfidence.enabled: true`,
   `depot.mergeConfidence.upstream: https://mend-stub.plumbline-spike.svc:8443/`,
   `mergeConfidence: true` on the tenant of `H3X_ET14_REPO` and
   `depot.mergeConfidence: true` on its pool. `depot-http` trusts the
   internal CA of the stub certificate through its client HTTPS `ca`
   (`PLUMBLINE_CLIENT_HTTPS_CONFIG`, Spec 11.8). The roles warn at start
   when the global switch and the tenant and pool switches disagree.
6. Pause any GitOps reconciliation of the Plumbline release and of the
   stub for the run (for example `flux suspend helmrelease` or the sync
   policy of Argo CD): the test patches the selector of the Service
   `mend-stub` and of the ClusterIP Service `depot-http` to a label that
   matches no Pod, and a reconcile in that time would put the selector back
   and spoil the record. The replicas of `depot-http` and the headless
   Service `depot-http-headless` stay, so the depot-http gate of the
   controller stays open (Spec 6.7, FR-DEPOT-012); the test checks
   `plumbline_dispatch_held{gate="depot-http"}` before each job and
   restores each selector at the end. Run `TestET14MergeConfidence` with
   `-v`. Both records are required: by default
   (`H3X_ET14_NO_ENDPOINTS` unset or `both`) one run makes the stub record
   and then the `depot-http` record. To split them, run once with
   `H3X_ET14_NO_ENDPOINTS=stub` and once with `depot-http`, each with a new
   update or after a purge of the key prefix: the CLI keeps its lookups
   for 60 minutes in `depot-kv` (Spec 7.8 "CLI cache"). Copy both record
   lines into `docs/milestones/M5.md`. Resume the reconciliation after the
   run.
7. After the window: remove the stub, the Certificate, the ingress rule, the
   `depotHttp.egressEndpoints` entry and the dummy key Secret and its
   mount, set `depot.mergeConfidence.enabled: false` again, and set
   `spike_enabled = false` (FR-SUB-013).

| Test | Procedure | Pass condition |
| --- | --- | --- |
| SP-12 | Run `TestSP12` with `-v`. | The usages have one base branch. Copy the logged branch into the SP-12 record of `docs/milestones/M5.md`. |
| ST-10 | Run `TestST10NetworkPolicyFromKataJob` with `H3X_ST10_SINK_TARGETS` when a sink runs in the cluster or in a private range. | The test passes. Without such a sink, record "no sink in the cluster" in `docs/milestones/M5.md`. |
| ET-13 | First turn the Dependabot alerts of `H3X_ET13_REPO` off (repository settings, Code security; or `DELETE /repos/{owner}/{repo}/vulnerability-alerts` of the GitHub REST API), and keep `osvVulnerabilityAlerts: true` out of its configuration and of the presets that it extends: the pinned CLI also makes `[SECURITY]` pull requests from GitHub alerts in each job, and with `osvVulnerabilityAlerts: true` an ordinary job of the repository opens the fix pull request before the remediate job. Add the dependency with the `HIGH` advisory to `H3X_ET13_REPO`, then run `TestET13Remediate`. The scan runs on its schedule; set `H3X_ET13_JOB` to check a job that ran before. The scan enqueues only for advisories modified after the watermark of the ecosystem minus 24 h (Spec 4.11.3), so pick a recent advisory or name the job. | The test passes and the fix pull request is open. |
| SP-11 | After a remediate job of `H3X_SP11_REPO`, set `H3X_SP11_JOB` to that job's ID and run `TestSP11ForceOSV` with `-v`; without it the test waits up to `H3X_REMEDIATE_WAIT` for a new remediate job. The contrast check takes the newest job of another reason; if there is none with a usable log, the test enqueues one job of the repository and waits for it. | The test passes: the remediate job has the OSV lookup and an advisory, and the logged contrast job reached the update lookup without the OSV lookup. A skipped contrast check is not possible: without a contrast job the test fails. |
| MT-11 | Turn the Dependabot alerts of the repositories of `H3X_MT11_REPOS` off and keep `osvVulnerabilityAlerts: true` out of their configuration, as for ET-13: the column "Fix pull request" takes only a fix of a package of an OSV finding with a fix of the job. Run `TestMT11Coverage` with `-v` after the remediate jobs of the repositories of `H3X_MT11_REPOS` have ended. A row without `@<jobId>` takes the newest finished remediate job; the test logs each newer one that is still pending or running (run again after its end to record it). | Copy the table of `H3X_MT11_RECORD` into `docs/milestones/M5.md` Section 7.3. |
| ET-14 | The window above, steps 1 to 7. | The test passes with both records (the stub and `depot-http`, in one run or in two). Copy both record lines (the error kind and the outcome without a ready endpoint of each Service) into `docs/milestones/M5.md`. |
