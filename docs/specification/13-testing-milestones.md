# 13. Testing, acceptance and milestones

[Contents](README.md) | Previous: [Section 12](12-h3xinfra-deployment.md) | Next: [Appendix A](appendix-a-ee-parity.md)

This section specifies how the owner and the developer prove that Plumbline meets its requirements. It gives these items:

- The test levels, the test environments, the fakes and the CI gates.
- The test catalogue. It keeps the IDs T1 to T14 (r3 §7) and V1 to V3 and D1 to D4 (P3 §10.6). Only this section defines the other test IDs.
- The acceptance criteria of each FR and NFR of [Section 1](01-requirements.md), and the proof that each requirement has a test.
- The milestones M0 to M7 with their deliverables, exit criteria and estimates.
- The acceptance of the cut-over from Mend Renovate Cloud, and the risk register.

The marks of the README apply. A "target" has no measurement yet. An "initial" value is a start value that a named test sets. An "Estimate" is an effort value in person-weeks for one experienced Go, Kubernetes and PostgreSQL developer. No estimate comes from a measurement.

Sources: design.md Part 0, Part D.0, Part E.1; r3 §7; P3 §10.6; README (ID schemes).

## 13.1 Test levels and environments

### 13.1.1 Levels

The column Verification of [Section 1.3](01-requirements.md) and [Section 1.4](01-requirements.md) names six verification levels. This section defines them:

- **Unit.** A test of one Go package. It uses no network, no database and no container.
- **Integration.** A test of two or more parts together. Examples: a role with PostgreSQL, Valkey or Kafka in containers, job Pods on kind, or the render of the deployment code. Fakes replace GitHub and the other platforms.
- **Conformance.** A test that compares a Plumbline interface with a written contract. The contracts are the MIT OpenAPI file (OA), the GraphQL SDL files, the cron list, the filter vectors, the adapter cases and the CLI contract. The tests read the Mend files only from their copies in `third_party/mend/` of the repository (ADR-028, Section 13.4.2).
- **End-to-end.** A test on the h3xinfra cluster with real Kata VMs, the real GitHub App and sandbox repositories, or a browser test of the UI.
- **Measurement.** A run that records a number or a behavior that no source gives. The owner records the value (Section 13.3.2).
- **Inspection.** A review of an item against a checklist. The owner signs the result.

The catalogue uses these families for the levels:

| Level | Families | What the tests check | Where they run | Gate |
| --- | --- | --- | --- | --- |
| Unit | UT, and CT, ST, DT or SP with the environment `go` | One package, without a network or a database | CI of `coderpunch/plumbline`: `go test ./...` | The merge of a pull request |
| Integration | IT, KT, and CT, ST, DT or SP with the environment `pg`, `kind`, `img`, `tf` or `apps` | Roles with PostgreSQL, Valkey and the fakes; job Pods on kind; the deployment code of h3xinfra | CI of `coderpunch/plumbline`, `h3xinfra-private` and `h3xinfra-apps` | The merge of a pull request |
| Conformance | CT | A wire contract: OA, the GraphQL SDL files, the cron list, the filter vectors, the adapter cases, the CLI contract | CI of `coderpunch/plumbline` | The merge of a pull request ([Section 7.11](07-api-reporting-events.md)) |
| End-to-end | ET, KT-05, and ST, DT or SP with the environment `h3x` | Real Kata VMs, the real GitHub App and sandbox repositories; the browser tests of the UI | h3xinfra; the owner starts them | The exit of a milestone and each cut-over step |
| Measurement | T, V, D, SP, MT | A number or a behavior that no source gives | h3xinfra, or the CI for MT-04 to MT-07, D3 and D4 | The owner records the value (Section 13.3.2) |
| Inspection | IN | A checklist of the owner | Review | The exit of a milestone |

The chaos tests (XT) are end-to-end tests with a fault. KT-07 runs the same faults on kind at the integration level.

A test counts at the level of its family. A CT, ST, DT or SP test also counts at the level of its environment. Section 13.3.3 uses this rule.

### 13.1.2 Environments

| Code | Environment | Content |
| --- | --- | --- |
| `go` | Go unit tests | The CI of `coderpunch/plumbline`. No network, no database, no container. |
| `pg` | Go tests with containers | PostgreSQL 18 (the major version of `plumbline-pg`), Valkey (the image of `depot-kv`), a local Kafka broker, a local S3 store and HTTP test servers. Each image has a digest pin. `PLUMBLINE_TEST_DATABASE_URL` points to the PostgreSQL container. In CI, the tests fail if it is absent ([Section 3.7](03-data-model.md)). The Valkey tests start the pinned image of `depot-kv` with `docker run` and the TLS and ACL files of [Section 6.2](06-depot.md). `PLUMBLINE_TEST_VALKEY_IMAGE` replaces the pinned Valkey image of the depot-kv tests. The default is the `VALKEY_IMAGE` pin of `images/test/dt01_tls.sh`. In CI, these tests fail without Docker; outside CI, they skip. A certificate change restarts the test Valkey, as in Section 6.2. (Design decision, ADR-036.) The local S3 store is the Apache-2.0 server `versitygw`, pinned by digest. The S3 tests start it with `docker run`, random keys and a new bucket. `PLUMBLINE_TEST_S3_IMAGE` replaces the pinned image. A Go test keeps the pin of `.github/workflows/ci.yml` equal to the pin of the test helper. The Docker rule of the Valkey tests applies. (Design decision, ADR-037.) The local Kafka broker is the Apache-2.0 image `apache/kafka:4.4.0` (KRaft, one node), pinned by its index digest. The Kafka tests start it with `docker run` and create the test topic with `kafka-topics.sh`, because Plumbline never creates topics. `PLUMBLINE_TEST_KAFKA_IMAGE` replaces the pinned image. The pin rule and the Docker rule of the S3 tests apply. (Design decision, ADR-039.) |
| `kind` | A kind cluster in CI | One control-plane node and three worker nodes for jobs. The worker nodes have the label `h3xinfra.io/kata-ci=true` of a Kata node. A RuntimeClass `kata-ci` with the handler `runc`, only in this test cluster. The chart `plumbline-job-namespace` of the product repository, with the admission policy and the other objects of the job namespace ([Section 10.9](10-operations.md), ADR-027). Layer 35 applies the output of the same chart on h3xinfra. A read-only fake registry for `ghcr.io`. It gives the objects of the stub job image to the image check of the controller. The fake GitHub. |
| `img` | The image build job | The CI of `coderpunch/plumbline` builds, checks and attests the server image and the job image ([Section 10.9](10-operations.md)). It can also run the job image against local HTTP test servers, without a network to the internet (SP-10, SP-19). |
| `tf` | The CI of `h3xinfra-private` | `terraform test` with mocked plans, `tests/terraform`, `tests/helm` and `tests/monitoring` (`promtool`). No cluster. |
| `apps` | The CI of `h3xinfra-apps` | `scripts/render.sh` and `python3 -I scripts/check-apps.py`. |
| `h3x` | The h3xinfra cluster | Plumbline in its three namespaces, Kata on the three MS-01 nodes, the GitHub App `coderpunch-plumbline` and the sandbox repositories `coderpunch/plumbline-sandbox-*` (placeholder names). The namespace `plumbline-spike` holds the test Pods of M0, the stub job API of T3 and the stub servers of ET-14 and XT-09 ([Section 12.6.5](12-h3xinfra-deployment.md)). |
| `rev` | Review | The owner checks the items of the test and signs the milestone record. |

The ARC Kata runners have no nested virtualization, because the guest has `vmx` off (ctx). Thus, no CI job can start a Kata VM. The `kind` cluster uses runc, and only the `h3x` tests prove the Kata behavior. (Inference: kind needs only Docker, and the Kata runner runs `dockerd`. Test SP-18 checks it.)

The stub job image has the name `ghcr.io/coderpunch/plumbline-job` and the tag of the pinned CLI version, for example `45.3.2`. It has the labels of the real job image. Its label `plumbline.h3x.cat/release` is `0.0.0`. The extra label `plumbline.h3x.cat/stub="true"` marks it. Thus, check 3 of [Section 5.3.2](05-execution.md) and the real admission pattern accept it (ADR-035). CI and the `kind` setup build the stub and load it into the nodes. No workflow pushes it to a registry. The release workflow must refuse to push an image with the label `plumbline.h3x.cat/stub="true"` (DT-01).

The CI of `coderpunch/plumbline` also runs `promtool test rules` against the rule files of the product chart, with a pinned `promtool`. The Go test skips when `promtool` is absent. DT-08 in `h3xinfra-private` stays the test of record. (Design decision, ADR-036.)

### 13.1.3 Fakes and fixtures

| Fake or fixture | Source | Used by |
| --- | --- | --- |
| Fake GitHub API, package `internal/testfake/github` | prototype:internal/app/e2e_test.go:L73-L120: App JWT check, installations, access tokens, a bot lookup that needs an installation token. Plumbline adds the check of the mint body, the revoke, `GET /rate_limit`, the hook deliveries and the permission calls. It also serves the GHES path prefix `/api/v3` and a GHE.com host name (UT-23). | UT-20, UT-23, IT-02, IT-07, IT-08, IT-14, IT-22, KT tests |
| Signed webhook helper | prototype:internal/app/e2e_test.go:L271-L286 | UT-05, IT-07, ST-01, ST-02 |
| Scratch databases, package `internal/dbtest` | prototype:internal/dbtest/dbtest.go:L1-L83, with the changes of Section 3.7 | All `pg` tests |
| Stub job image | design.md Part D.0 (M0); P1 §8.3: it sleeps, writes a fake report and exits with a chosen code. With `PLUMBLINE_MODE=validate`, it writes a chosen termination message and exits with a chosen code ([Section 5.16](05-execution.md)). | KT-01, KT-02, KT-07, MT-07 |
| Stub job API | New (ADR-031). An HTTPS test server in `plumbline-spike`. It accepts `PUT /job/v1/log` and records the time and the size of each upload. M0 has no `plumbline-api` and no issuer of the internal CA. Thus, the stub has a self-signed test certificate. The Secret of the test Pod holds this certificate as the key `ca.crt`. Thus, the wrapper trusts it as it trusts the internal CA in a job (Section 11.8). One NetworkPolicy of `plumbline-spike` lets the test Pods reach the stub Pod and the test Valkey by Pod label ([Section 12.6.5](12-h3xinfra-deployment.md)). | T3 |
| Fake CLI | The stub image with the real wrapper | KT-03, KT-04, ST-16 |
| Fake GitLab and Bitbucket Data Center servers | New | CT-01, IT-26 |
| Test OIDC provider | New. It signs ID tokens with a test key and serves its JWKS. It also serves the discovery document, the authorization endpoint (with PKCE `S256`), the token endpoint and an `end_session_endpoint`, and it can change its signing key. Package `internal/testfake/oidc`. The fake GitHub API of `internal/testfake/github` serves the GitHub OAuth endpoints `/login/oauth/authorize` and `/login/oauth/access_token` for the mode `github` and the account link. Its user tokens work on the RBAC routes of Section 8.4. (Design decision, ADR-038.) | IT-23, ST-05, KT-05 |
| Fake gateway | New, in `test/kind`. A small proxy in front of a second `plumbline-api` release with the mode `gateway`. It keeps a cookie session, signs the user in at the test OIDC provider and sends the ID token in `X-Oidc-Id-Token`. Its `/oauth2/sign_out` redirects to the `end_session_endpoint`. Thus KT-05 tests the gateway mode without Envoy. (Design decision, ADR-038.) | KT-05, ST-06 |
| Fake Mend server | New, package `internal/testfake/mend`. It answers `GET /api/mc/availability` and `GET /api/mc/json/...` and records the request headers. For ET-14, the test fakes image of `test/kind` runs it in the mode `mend` with a certificate of the internal CA issuer; the release workflow never pushes that image ([Section 12.6.5](12-h3xinfra-deployment.md)). (Design decision, ADR-039.) | UT-17, IT-25, ST-18, ET-14 |
| OSV fixture | A small zip in the format of the OSV export (`<ECOSYSTEM>/all.zip`, one OSV JSON record for each entry) for each ecosystem that the test uses, generated in `testdata` from JSON sources with a `SOURCE` file ([Section 4.11.3](04-discovery-scheduling.md); design decision, ADR-039) | IT-24 |
| Recorded reports and repository caches | The reports and debug logs of the dry runs of the pinned CLI (Section 12.9.3), with the secrets removed. A dry run writes no repository cache ([Section 6.2](06-depot.md)). Thus, until the M3 exit, the repository cache fixture is a generated file in the envelope of the pinned CLI, with a file `SOURCE` that tells how it was made. Before the M3 exit, the owner adds a recording of a normal run of a sandbox repository (report, debug log and repository cache with `pullRequestsCache`), with the secrets removed. It replaces the generated file. CT-07 checks each recording at each CLI pin. (Design decision, ADR-037.) | UT-13, IT-16, CT-07 |
| Seeded database | Section 7.11, step 2 | CT-04, CT-05, MT-05, MT-06 |

### 13.1.4 Prototype tests and their Plumbline IDs

OD-1 ports the test fakes and the tests of the prototype. [Section 3.7](03-data-model.md) and [Section 2.8.4](02-architecture.md) give the changes. These are the IDs:

| Prototype test | Plumbline test |
| --- | --- |
| `internal/store`: `TestEnsureSchemaIsIdempotentAndConcurrent` | IT-01 |
| `internal/store`: `TestEnqueueClassification`, `TestClaimParkingAndOrder`, `TestParkedRerunGoesToBackOfQueue`, `TestPriorityClaimOrderAndEscalation`, `TestRequeueEscalatesParkedBatchRow` | IT-04 |
| `internal/pgqueue`: `TestCrossReplicaExclusivityAndRerun` | IT-04 |
| `internal/store`: `TestFinishIsGuarded` | IT-05 (the epoch fence) |
| `internal/pgqueue`: `TestStopWaitsForInFlightClaim` | IT-05 |
| `internal/store`: `TestPrune` | IT-18 |
| `internal/store`: `TestRecoverStaleRequeuesManagedJobs`, `TestHeartbeatCountsOwnedRows` | Removed. IT-05 and KT-01 test the adoption at the lease take. |
| `internal/store`: `TestFinishRequeuesKilledJob` | IT-04 (retry case A of [Section 3.3.8](03-data-model.md)) |
| `internal/store`: `TestListGetAndRepoStatuses`, `TestQueueSnapshot` | IT-04 (the reads behind `getJobQueue` and the status) |
| `internal/pgqueue`: `TestPersistedPendingJobIsPickedUp`, `TestKilledRunIsRequeuedFailureIsNot`, `TestInteractiveJobsOvertakeBatch`, `TestStopDrainsAndOnIdle` | Not ported as code. Section 2.8.4 ports only the exclusivity cases of this package. IT-04, IT-05 and KT-07 test the same rules. A `pending` row survives a restart. Only an infrastructure failure gets a retry. A higher priority goes first. A stop waits for the claims in flight. |
| `internal/queue`: 7 tests | IT-04, as SQL test vectors |
| `internal/hook`: 23 tests | UT-04, with the EE reasons |
| `internal/config`: the tests of the kept functions | UT-01 |
| `internal/config`: `TestGheCloudEndpoint`, `TestDeriveGitHost` | UT-01 for github.com; UT-23 (M7) for GHE.com and GHES |
| `internal/httpx`: 5 tests | UT-20, as they are |
| `internal/httpserver`: `TestVerifySignature` | UT-05 |
| `internal/runner`: `TestMergeHostRulesAppendsToUserRules`, `TestStaticHostRulesUsernameLessBecomesToken` | UT-06 |
| `internal/runner`: `TestMergeHostRulesIgnoresInvalidUserJSON` | UT-01, as a refusal at the load |
| `internal/runner`: `TestShutdownIsSticky`, `TestEnvRoundTrip` | Not ported (Section 2.8.4). Plumbline has no in-process runner. UT-06 tests the job `env` file. |
| `internal/app`: the scenarios webhook to run, wrong signature, bot skipped by ID, check suite trigger, database history | IT-07 and KT-01 |
| `internal/app`: `TestE2EHealthAndReadiness` | UT-19 |
| `internal/app`: `TestE2EFullSweepAutodiscovers`, `TestE2EDatabaseFullSweepExpands` | IT-02 (App Sync) |
| `internal/app`: `TestE2EPushPackageFileDefault` | IT-07 |
| `internal/app`: `TestE2ETriggerRepo`, `TestE2ETriggerDisabledWithoutToken`, `TestE2EAPIDisabledWithoutDatabase` | Not ported. CT-08 tests `enqueueRepoJob`. Plumbline always has a database. |
| `internal/acr`: 1 test; `internal/app`: `TestACRScopeWiring` | Not ported (OD-1) |

The prototype has 90 test functions in 10 packages (prototype:internal/*/*_test.go at 9a1b608). `internal/ghapp` has no test file. UT-20, IT-02 and UT-23 test its port.

### 13.1.5 CI gates

| Repository | Tests that must pass before a merge |
| --- | --- |
| `coderpunch/plumbline` | All tests with the environment `go`, `pg`, `kind` and `img`, except a failed record of SP-19 (Section 13.2.4). A conformance failure stops the merge (Section 7.11). |
| `h3xinfra-private` | The `tf` tests (`tests/run-all.sh`) |
| `h3xinfra-apps` | The `apps` tests (DT-05) |

Go build tags select the levels: no tag for `go`, `integration` for `pg`, `kind` for `kind`, and `cluster` for `h3x`. The `h3x` tests read the sandbox repository names and the API key from their environment. They never run in the CI of a pull request. The CI only compiles them (`go vet -tags cluster ./test/cluster/`). The directory `test/cluster` holds the `h3x` tests. `test/cluster/README.md` gives the environment variables and the owner procedures for the checks that are not Go tests: ET-02, ET-03, ET-06, the step of ET-01 with a configuration that is not valid, and the change steps of ET-11.

Each job of the CI of `coderpunch/plumbline` runs on the runner of the repository variable `CI_RUNNER`, else on the GitHub-hosted runner `ubuntu-24.04` ([Section 12.8.4](12-h3xinfra-deployment.md)). The `kind` job uses the same rule.

Each CLI update runs CT-07 in CI and ET-12 on h3xinfra before the default pool changes ([Section 10.7.3](10-operations.md)).

Sources: OD-1; ADR-025, ADR-027, ADR-031, ADR-035, ADR-036, ADR-037, ADR-038; ADR-039; design.md Part D.0; ctx (Kata hardening `vmx` off); P1 §8.3; r3 §5.8; prototype:internal/app/e2e_test.go:L1-L20, L73-L120, L271-L286; prototype:internal/dbtest/dbtest.go:L1-L83; prototype:internal/*/*_test.go (90 test functions at 9a1b608); Section 1.3, Section 1.4, Section 2.8.4, Section 3.3.8, Section 3.7, Section 7.11, Section 10.7.3, Section 10.9; Section 12.8.4.

## 13.2 Test catalogue

The tests check the rules of these parts. Each method names the section of its rule.

- [Section 2.8](02-architecture.md) and [Section 3.7](03-data-model.md): the port of the prototype, the schema and the migrations.
- [Section 4.4](04-discovery-scheduling.md) and [Section 5.9](05-execution.md): the schedulers and the status map.
- [Section 6.10](06-depot.md) and [Section 7.11](07-api-reporting-events.md): the depot measurements and the OpenAPI conformance.
- [Section 8.4](08-auth-rbac-ui.md) and [Section 9.8](09-configuration.md): RBAC and the start checks.
- [Section 10.5](10-operations.md), [Section 11.14](11-security.md) and [Section 12.9](12-h3xinfra-deployment.md): the alerts, the security tests and the cut-over.

### 13.2.1 ID scheme

| Family | Meaning | Defined by |
| --- | --- | --- |
| T1 to T14 | Kata measurements of r3 §7 | r3 §7; methods here |
| V1 to V3, D1 to D4 | Valkey and `depot-http` tests of P3 §10.6 | P3 §10.6; methods here |
| SP-nn | Spikes and single verifications that other sections name | This section |
| UT-nn | Unit tests | This section |
| IT-nn | Integration tests | This section |
| KT-nn | End-to-end tests on kind with the stub job image | This section |
| CT-nn | Conformance tests | This section |
| ET-nn | End-to-end tests on h3xinfra | This section |
| MT-nn | Measurements of targets and of the depot | This section |
| XT-nn | Chaos tests | This section |
| ST-nn | Security tests of [Section 11.14](11-security.md) | This section |
| DT-nn | Deployment checks | This section |
| IN-nn | Inspection checks | This section |
| CO-nn | Cut-over checks | Section 13.5 |
| RISK-nn | Risks | Section 13.6 |

The columns of the catalogue tables are these:

- **Method and pass condition.** The test steps and the result that the test needs.
- **Env.** The environment of Section 13.1.2.
- **M.** The first milestone at whose exit the test must pass.
- **Requirements.** The FR and NFR IDs of [Section 1.3](01-requirements.md) and [Section 1.4](01-requirements.md) that the test verifies.

### 13.2.2 Kata measurements (T1 to T14)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| T1 | Kata Pod start time | Use the kubelet histograms for `kata-ci` and runc. For each job, record `creationTimestamp`, `PodScheduled`, container `startedAt` and the first `Renovate started` line. Record p50 and p95. | `h3x` | M0 | NFR-PERF-004 |
| T2 | OOM reports of runtime-rs | Run a Pod with a 512Mi limit that allocates more memory. Expect `OOMKilled` and exit 137. Run a child OOM with a parent that continues. Read the status two times. | `h3x` | M0 | FR-EXEC-020 |
| T3 | Deadline and grace | Run a Pod with `activeDeadlineSeconds: 60` and a long sleep. Expect `DeadlineExceeded`. The wrapper must upload the partial log within 30 s. The upload goes to the stub job API of Section 13.1.3, because the job API comes in M1. | `h3x` | M0 | FR-EXEC-015, FR-EXEC-017, FR-EXEC-020 |
| T4 | Disk limits on block-plain volumes | Write past `sizeLimit`. Record which comes first: the kubelet eviction or a full guest ext4. Record the ext4 size that the guest sees. | `h3x` | M0 | FR-EXEC-020 |
| T5 | `fsGroup` on block-plain emptyDir | Run a Pod with `fsGroup: 12021`. If the mount root has group 12021 and group write, the init container can go and PSA can enforce `restricted`. | `h3x` | M0 | NFR-ISO-004 |
| T6 | Cilium `toFQDNs` from a Kata Pod | An allowed name must connect. Other names must time out. Record the DNS latency of 100 lookups. | `h3x` | M0 | NFR-ISO-003 |
| T7 | IPv6 DAD time | Record the time from the container start until `/proc/net/if_inet6` has no tentative flag. | `h3x` | M0 | FR-EXEC-013 |
| T8 | Real VM overhead | Compare `memory.peak` of the Pod cgroup with the guest peak, as the spike procedure of layer 34 does. Update the overhead copy of layer 35 if it differs. Confirm that the kubelet gives `container_cpu_usage_seconds_total` and `container_memory_working_set_bytes` with `container=""` for a Kata Pod ([Section 10.4.9](10-operations.md)). | `h3x` | M0 | FR-EXEC-012, FR-OPS-012, NFR-SCALE-004 |
| T9 | Job time, memory and disk | Record `durationMs`, the peak of the memory working set of the Pod sandbox and the emptyDir use of each repository. The memory value comes from the kubelet series ([Section 10.4.9](10-operations.md)). It contains the VM overhead. Version 1 has no source for the guest memory peak. Sample the emptyDir use during the run, for example each 10 s, from two sources: the kubelet summary API and `df` in the job container. Record both, because the kubelet can see the Kata emptyDir in another way. Compare the peak with the end value `job_result.disk_used_bytes` of the wrapper. The end value is a lower bound, because the CLI deletes its clone before the wrapper measures ([Section 5.3.5](05-execution.md)). The dry-run stage of Section 12.9 gives the runs. Set the classes from the results. | `h3x` | M2 | FR-EXEC-015, FR-OPS-012, NFR-SCALE-004 |
| T10 | Log size | Record the bytes of stdout at `info` and of the debug file of each job. Read one report line through the Pod log API. | `h3x` | M0 | FR-EXEC-024 |
| T11 | Tool install cost | Record the time of `install-tool` in each job, with and without `depot-http`. | `h3x` | M2 | NFR-RATE-004 |
| T12 | Read-only root file system | Run each manager in use (npm, pip, Go, Helm, Docker, regex) with `readOnlyRootFilesystem: true`. List each write failure. The wrapper sets `HOME` to a directory in the `/tmp` volume ([Section 5.3](05-execution.md)). The fallback for a path that still fails is a symlink into `/tmp` in a new image release, and no new volume (ADR-033). | `h3x` | M0 | FR-EXEC-022 |
| T13 | Token scope | Run a job with a token for one repository. The Dependency Dashboard, vulnerability alerts, automerge after `ci-ok` and a workflow file update must work. Read a preset in another private repository with the second token of `tenants[].presetRepositories` ([Section 5.5](05-execution.md)). Check the host rule of the preset token: the CLI must use the preset token for the API paths of that repository and the job token for all other paths. The job token alone must not read that repository. | `h3x` | M0 | FR-EXEC-007, FR-JOBCFG-007, FR-JOBCFG-011, FR-PLAT-006, NFR-SEC-003 |
| T14 | Revoke | Call `DELETE /installation/token`. A push from the Pod after the revoke must fail with `401`. | `h3x` | M0 | FR-EXEC-008, NFR-SEC-003 |

[Section 5.15](05-execution.md) names the values that each test sets. Section 13.3.2 gives the record of each value. T9 and T11 use the dry runs and the moves of M2. The other tests run in M0 in the namespace `plumbline-spike`.

Two tests have a fallback rule (ADR-031):

- T1: the warm pool has no design. If T1 shows a start time that the owner does not accept, a new ADR and a design task come before the M1 exit. The estimate does not contain this work.
- T13: if the read of the private preset with the second token fails, the key `tenants[].presetRepositories` stays refused at start. `FR-JOBCFG-011` is then not accepted, ET-06 runs only the public preset, and a new ADR decides.

### 13.2.3 Valkey and `depot-http` tests (V1 to V3, D1 to D4)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| V1 | Valkey ACL command list | Run one CLI job against a test Valkey in `plumbline-spike` with the minimal command list. The job log must have no `NOPERM`, except for `CLIENT SETINFO`, which Plumbline does not grant ([Section 6.2](06-depot.md)). The list becomes `depot.kv.jobCommands`. | `h3x` | M0 | FR-DEPOT-002, NFR-ISO-005, NFR-SEC-003 |
| V2 | Renovate start with Valkey down | Stop the test Valkey. Start a CLI job. Record the behavior of the client (r2 §10 question 1). The fail-open rule of Section 6.9 needs a job that ends. | `h3x` | M0 | FR-DEPOT-001, NFR-DATA-004 |
| V3 | Read-only tier | Run a CLI job with a `%R~` user of the test Valkey. The CLI must only log warnings (r2 §10 question 2). | `h3x` | M0 | FR-DEPOT-003, NFR-ISO-005 |

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| D1 | Redirects and the original URL | Two jobs install the same tool from a GitHub release. The second request must be a hit. The store key must be the original URL. | `h3x` | M2 | FR-DEPOT-006, FR-DEPOT-007, NFR-RATE-004 |
| D2 | Single flight against the download time | Time the largest tool download through `depot-http`. Ten parallel clients must cause one upstream request in each replica. | `h3x` | M2 | FR-DEPOT-006 |
| D3 | Budgets count misses only | Send a load of hits and misses. Count the upstream requests. Hits must take no token of the host budget. | `go` | M2 | FR-DEPOT-009 |
| D4 | No store of credentialed requests | Send a request with `Authorization`. The answer must be `400` with `credentials-not-allowed`. The result must be `refused`. `depot-http` must send no upstream request, and the store must have no entry. | `go` | M2 | FR-DEPOT-008 |

P3 §10.6 wrote D1 to D4 for an nginx `depot-http`. ADR-009 chose a Go role. The tests keep their IDs and their questions. The methods use the Go role.

### 13.2.4 Spikes and single verifications (SP)

Other sections name these checks with "verify", "check in M0" or "the M1 test".

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| SP-01 | Push payload file lists | Record pushes of 1, 20 and more than 20 commits. Check if each commit lists its files (Section 4.5, row 19). | `h3x` | M0 | FR-HOOK-013 |
| SP-02 | GitHub App events without a subscription | Check that `installation` and `installation_repositories` reach the App without a subscription. Check the event for a new repository with "All repositories". | `h3x` | M0 | FR-DISC-008 |
| SP-03 | GHCR read with an installation token | Read a private `ghcr.io/coderpunch` package with a token for one repository. If it works, the GHCR token can leave the VM (design.md Part F, item 5). | `h3x` | M0 | FR-JOBCFG-009 |
| SP-04 | `GOPROXY` against the `gomod` environment | Set `GOPROXY` through `customEnvVariables`. Record which value the child `go` command uses (r2 §10 question 3). | `h3x` | M0 | FR-DEPOT-006 |
| SP-05 | OSV split format and proxy | Check if the `index.json` of `osv-offline` has absolute GitHub URLs. Check if the client honors the depot URL (r2 §10 question 4). Confirm the OSV export URL `https://osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip` and its download through `depot-http` ([Section 6.6](06-depot.md), [Section 4.11](04-discovery-scheduling.md)). M0 has no `depot-http`. Thus, M0 confirms the URL with a direct download, and IT-13 checks the download through `depot-http` in M2. | `h3x` | M0 | FR-SUB-001, NFR-RATE-004 |
| SP-06 | Authorized `304` and secondary limits | Record the secondary-limit answers during cycle B. No source gives a limit value (r2 §10 question 10). Thus, the record is the result. | `h3x` | M2 | NFR-RATE-002 |
| SP-07 | Wrapper tools in the base image | Check that the pinned Renovate image has `curl`, `gzip` and GNU `df` (Section 5.15). Check that it has `renovate-config-validator` on `PATH`, for the mode `validate` (Section 5.16). | `go` | M0 | FR-EXEC-013 |
| SP-08 | Owner reference on an immutable Secret | Patch `metadata.ownerReferences` of an immutable Secret. The patch must pass (Section 5.2.5). | `kind` | M1 | FR-EXEC-002 |
| SP-09 | Clients on `429` | Let `depot-http` answer `429` with `Retry-After`. Record the behavior of Containerbase and `osv-offline` (Section 6.6). | `h3x` | M2 | FR-DEPOT-009 |
| SP-10 | Base path of the Merge Confidence endpoint | Run the job image with `mergeConfidenceEndpoint: https://<test server>/mc/` and the placeholder host rule. The test server must get `GET /mc/api/mc/availability` and `GET /mc/api/mc/json/...`, so `url-join` keeps the base path ([Section 6.12](06-depot.md)). Then close the port of the test server and record the error kind of the CLI (`ECONNREFUSED` or `ETIMEDOUT`) and the outcome, as SP-19 records its results. | `img` | M5 | FR-SUB-010 |
| SP-11 | `force` and `osvVulnerabilityAlerts: false` | Run a `remediate` job on a repository with `osvVulnerabilityAlerts: false`. The job must give OSV alerts (Section 4.11.4). | `h3x` | M5 | FR-SUB-003 |
| SP-12 | Two base branches in the report | Run a repository with two base branches. Check the base branch that the ingest takes (Section 7.6). | `h3x` | M5 | FR-RPT-001 |
| SP-13 | Permission of an internal repository | Check the GitHub permission answer for an internal repository, if the organization has one (Section 8.4). | `h3x` | M3 | FR-AUTH-007 |
| SP-14 | Pod overhead in the request series | Compare one Kata runner Pod with the PromQL formula of Section 5.12.4. Record if kube-state-metrics adds the overhead. | `h3x` | M0 | NFR-SCALE-004 |
| SP-15 | OpenAPI 3.1 validator | Select the validator library. Check that `license: {}` of `getStatus` passes the OA schema (ADR-011). | `go` | M0 | FR-API-002 |
| SP-16 | Declared assignment before App Sync | Declare an assignment for a repository that the installation does not have. Add the repository. Its first job must use the declared queue. | `kind` | M1 | FR-QUEUE-010, FR-QUEUE-013 |
| SP-17 | No writes in `dryRun: full` | Run a job of a pool with the pool key `dryRun: full` ([Section 12.9.3](12-h3xinfra-deployment.md)) on a sandbox repository. `config.json` must have `dryRun: full`. The repository must show no branch, pull request, issue or status of the Plumbline bot. The test runs in M2, before the dry-run stage, because M2 delivers the pool key (ADR-031). | `h3x` | M2 | FR-QUEUE-014 |
| SP-18 | kind on the CI runner | Start a kind cluster on the CI runner of `coderpunch/plumbline`. Record the start time. The `kind` tests need it. | `kind` | M0 | FR-EXEC-001 |
| SP-19 | Fractional `maxRequestsPerSecond` | Run the job image with a host rule `maxRequestsPerSecond: 0.25` for a local test host. The CLI runs with the platform `local` on a small repository whose `customDatasources` point to a local HTTPS test host. The test host CA comes through the run-time CA rule of [Section 5.3](05-execution.md). The configuration check must pass, and two requests to the host must be 4 s or more apart, by the time stamps of the test host. Record the result. The image build job runs SP-19 for each CLI pin. A pass lets the change of the release constant of Section 6.7 turn the fractional value on (ADR-036). Until it passes, Plumbline writes only integers ([Section 6.7](06-depot.md)). SP-19 is a recording test. While the release constant is false, a failed record is a valid result: it does not stop a merge or the exit of M2, and FR-GOV-002 and NFR-RATE-003 hold with integer values only. (Design decision.) (Inference from the code: the number check refuses only negative values, renovate/lib/config/validation-helpers/utils.ts:L36-L58, and the interval is `Math.ceil(1000 / maxRequestsPerSecond)` ms, renovate/lib/util/http/rate-limits.ts:L98-L105.) | `img` | M2 | FR-GOV-002, NFR-RATE-003 |
| SP-20 | Workflow change against the `ci-ok` ruleset | Use a sandbox repository with the `main` ruleset and the `CODEOWNERS` file of [Section 12.8](12-h3xinfra-deployment.md): `ci-ok`, a pull request, a review from the code owners, and no bypass. Mint a token for this repository with the permissions of [Section 5.5](05-execution.md). With only this token, push a branch whose workflow makes `ci-ok` pass, open a pull request and try the merge. The merge must fail, because the review of the code owner is absent. A change of `/.github/CODEOWNERS` must fail in the same way. A direct push of the checked commit to `main` must fail. A pull request that changes no file of `CODEOWNERS` must merge after `ci-ok` without a review. Then remove the code owner rule and record if the merge of the workflow change passes ([Section 11.5](11-security.md), ADR-034). If the control fails, a new ADR decides before the pilot. | `h3x` | M0 | NFR-SEC-003 |
| SP-21 | Permission lookup with a user token | With a fine-grained token and a classic token of a test user, call the collaborator-permission operation for the same user and `GET /repos/{owner}/{repo}`. Use one repository with `read`, one with `write` and one without access. Record each status and the `permissions` object. The result selects the lookup method of [Section 8.4](08-auth-rbac-ui.md) before the RBAC work of M3 (ADR-034). | `h3x` | M2 | FR-AUTH-007 |

### 13.2.5 Unit tests (UT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| UT-01 | Configuration loader and start checks | Feed the loader good and bad YAML files and environments. Each rule CHK-01 to CHK-26 of [Section 9.8](09-configuration.md) must refuse its bad case with one problem line. For each key of the schema, in each role, `null`, a wrong type and a text that the type refuses give one line, and no line shows the password of a URL. Each warning of Section 9.8 must give a warning and no stop. The file format rules (YAML 1.2 booleans, duplicate keys, unknown keys) must stop the start, for example `enabled: yes`. The bad cases include CHK-10 (an exec pool that lists `main`, `all` or an undeclared queue) and CHK-15 (the Kafka keys of [Section 7.9](07-api-reporting-events.md)). | `go` | M1 | FR-PLAT-004, FR-DISC-004, FR-DISC-006, FR-CFG-001, FR-CFG-002, FR-CFG-003, FR-CFG-004, FR-CFG-005, FR-CFG-007, FR-CFG-008, FR-API-003, FR-AUTH-012, FR-UI-013, FR-SUB-005, FR-SUB-013, FR-JOBCFG-003, FR-JOBCFG-008, FR-EXEC-015, FR-RPT-015, FR-EVT-009, NFR-SEC-002, NFR-SCALE-004 |
| UT-02 | Schedulers | Check the status selection, the default crons, `off` and `always`, the time zone, the spread and the boost of 5. Use a fake clock. | `go` | M1 | FR-SCHED-001, FR-SCHED-002, FR-SCHED-003, FR-SCHED-004, FR-SCHED-005, FR-DISC-002, FR-SUB-006 |
| UT-03 | Reasons, priorities and claim order | Check the ADR-021 table, the overrides, the queue type of each reason and the claim order of U-23. | `go` | M1 | FR-SCHED-010, FR-SCHED-011, FR-DISP-003, FR-QUEUE-010, FR-QUEUE-006 |
| UT-04 | GitHub event map | Port the 23 hook tests of the prototype and change the expected reasons to the EE reasons. Add one case for each row of the event map of Section 4.5. | `go` | M1 | FR-HOOK-004, FR-HOOK-005, FR-HOOK-006, FR-HOOK-007, FR-HOOK-008, FR-HOOK-009, FR-HOOK-013, FR-DISC-008, FR-SCHED-009, FR-SUB-007 |
| UT-05 | Webhook intake handler | Port `TestVerifySignature`. Check the HMAC, the delivery ID, the 25 MB cap, the `202` answer and the dev-mode switch. | `go` | M1 | FR-HOOK-002, FR-HOOK-003 |
| UT-06 | Job configuration builder | Build `config.json` and `env` for each pool and rule case. Compare with golden files. No layer can change a fixed key. The job Secret must have the key `ca.crt` with the PEM text of the internal CA file, also with two certificates. The check Secret of Section 5.16 must have no `ca.crt`. A pool `env` with `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE` or `NODE_EXTRA_CA_CERTS` must stop the load ([Section 5.3](05-execution.md), ADR-027). | `go` | M1 | FR-JOBCFG-001, FR-JOBCFG-002, FR-JOBCFG-004, FR-JOBCFG-009, FR-JOBCFG-010, FR-EXEC-023, FR-DEPOT-014, FR-GOV-001, FR-GOV-002, FR-SUB-003, FR-SUB-010, FR-SUB-016, FR-PLAT-008, FR-PLAT-011 |
| UT-07 | Status classifier | Feed each rule of Section 5.9.3 as a Pod status, an exit code and a log line. Check the outcome, the EE value and the repository status. | `go` | M1 | FR-EXEC-020, FR-EXEC-021 |
| UT-08 | Job image version check | Feed image labels with a supported and an unsupported CLI version and job protocol. The dispatcher must refuse the second. | `go` | M1 | FR-DISP-006, FR-EXEC-011 |
| UT-09 | Component logs and redaction | Check the JSON fields, the default level and the replacement of the exact secret bytes in stdout chunks. | `go` | M1 | FR-OPS-009, FR-EXEC-025, NFR-SEC-007, NFR-OBS-002 |
| UT-10 | EE REST common contract | Check the `orgRepo` split at `/-/`, the cursors and the error body. Also check the timestamps, the version header, both modes and the extension fields. | `go` | M1 | FR-API-005, FR-API-006, FR-API-007, FR-API-008, FR-API-010, FR-API-011, FR-API-012 |
| UT-11 | RBAC model | Check the GitHub and Bitbucket maps and the permission matrix of [Section 8.4](08-auth-rbac-ui.md). Check the scope rule and the bypass users. Also check the cache keys, the cache lifetimes and the list filter. | `go` | M3 | FR-AUTH-004, FR-AUTH-006, FR-AUTH-007, FR-AUTH-008, FR-AUTH-010, FR-AUTH-011 |
| UT-12 | Server API secret and API keys | Check the length rule, the public defaults and the constant-time compare. Also check `Bearer ` with and without the prefix, and the key format and hash. | `go` | M1 | FR-AUTH-001, FR-AUTH-002, FR-AUTH-013 |
| UT-13 | Report model | Feed recorded reports. Check the LibYears sums, the `ignored` count, `isStale` and the status counts. The `isStale` cases include HOT, COLD, a scheduler of a repository rule, `off`, `always`, the fallback to ALL, a time zone with a daylight saving change, and repositories that no scheduler selects: a disabled repository, a removed repository and a repository of a suspended organization ([Section 7.4](07-api-reporting-events.md)). Check the dashboard map of the 11 lists ([Section 7.6](07-api-reporting-events.md)) and the pattern redaction of artifact errors. | `go` | M3 | FR-RPT-002, FR-RPT-004, FR-RPT-007, FR-RPT-010, FR-RPT-011, FR-RPT-012 |
| UT-14 | GraphQL limits and filters | Check the depth limit, the cost limit, the memory budget, the filter rules and the cursor of each result type. | `go` | M5 | FR-PKG-005, FR-PKG-006 |
| UT-15 | Event types and sink settings | Check the fields of each typed event, the sink values, `file://` and `base64://`, and the map of the Kafka keys. | `go` | M5 | FR-EVT-003, FR-EVT-006, FR-EVT-007, FR-EVT-009 |
| UT-16 | `depot-http` cache core | Check the store key, the TTL classes and the negative entries. Check that a request with a credential header gets `400` `credentials-not-allowed` (ADR-030). Also check the redirect allowlist, the budgets and the single flight. | `go` | M2 | FR-DEPOT-006, FR-DEPOT-007, FR-DEPOT-008, FR-DEPOT-009, FR-DEPOT-010 |
| UT-17 | Merge Confidence proxy | Check the two allowed paths, the key header and the refusal of other paths. Also check the single flight, the absence of a store and the status pass-through. | `go` | M5 | FR-SUB-008, FR-SUB-009, FR-SUB-011, FR-SUB-012 |
| UT-18 | OSV matcher | Check the severity rule, the ecosystem map, the name rules and the minimum severity of each organization. | `go` | M5 | FR-SUB-001, FR-SUB-004, FR-SUB-005 |
| UT-19 | Health endpoints | Check `/livez`, `/readyz` and `/health` with a database that is up, down and on an old schema. | `go` | M1 | FR-API-023, FR-UI-014 |
| UT-20 | Platform adapter and GitHub client | Run the adapter interface with the fake GitHub of the prototype. The bot user lookup must use an installation token. Check the user agent. | `go` | M1 | FR-PLAT-001, FR-PLAT-007, FR-PLAT-010 |
| UT-21 | Metric names and labels | Check that each metric has the `plumbline_` prefix and only the allowed labels. Check the EE names only in the recording rules. | `go` | M1 | FR-OPS-011, NFR-OBS-001, NFR-BRAND-003 |
| UT-22 | TLS listener and client options | Check the Go subset of `ServerHttpsConfig`, the refusal of Node.js options, the switch for plain HTTP and the CA rules. The test is due in M4, because the UI TLS of EE-210 uses these options (ADR-031). | `go` | M4 | FR-OPS-013, FR-OPS-014, FR-OPS-015, FR-OPS-017 |
| UT-23 | GHE.com and GHES token mint | Run the ported `internal/ghapp` client against the fake GitHub with the endpoints `https://api.<subdomain>.ghe.com/` and `https://<host>/api/v3/`. The App JWT, the installation list, the mint for one repository, the revoke and the bot lookup must use the right base URL. The git host must be `<subdomain>.ghe.com` or `<host>` ([Section 4.1.3](04-discovery-scheduling.md); prototype:internal/config/config_test.go:L109-L116, L182-L183). | `go` | M7 | FR-PLAT-001, FR-PLAT-003 |

### 13.2.6 Integration tests (IT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| IT-01 | Migrations and schema versions | Port `TestEnsureSchemaIsIdempotentAndConcurrent`. Run two migrators at the same time: the advisory lock must let one apply each file one time. Change one applied file: the checksum compare must stop the start ([Section 3.7.2](03-data-model.md)). Run binary N-1 against schema N. Refuse an old schema. | `pg` | M1 | FR-OPS-006, FR-OPS-025, NFR-DATA-003 |
| IT-02 | Controller against the fake GitHub | Run App Sync, the token mint, the revoke and the redelivery against the fake GitHub, also through a test proxy. The fake checks the mint body. | `pg` | M1 | FR-PLAT-001, FR-PLAT-005, FR-PLAT-011, FR-DISC-001, FR-DISC-004, FR-DISC-007, FR-EXEC-007, FR-EXEC-008 |
| IT-03 | Database connection rules | Start each role with good and bad `PG*` values. `PGPASSWORD` and a weak `PGSSLMODE` must stop the start. | `pg` | M1 | FR-OPS-005 |
| IT-04 | Queue SQL | Port the queue tests of the prototype (Section 13.1.4). Check the enqueue classes `inserted`, `updated` and `unchanged` with the `checkedBranches` union. Check the claim order of U-23 and the follow-up entry of [Section 3.3.4](03-data-model.md). Check both retry cases of [Section 3.3.8](03-data-model.md). Case A puts the same job ID back to `pending` with a new `job_attempt` row. Case B merges the job into the follow-up entry with the higher priority. Add the active-entry index, `not_before`, the purge and the task queue. Check the release of a claim ([Section 3.3.14](03-data-model.md)): the row goes back to `pending`, `attempts` goes down by one, the `job_attempt` row goes, and the `job_token` row is revoked. With a follow-up entry, the release must use retry case B. | `pg` | M1 | FR-QUEUE-001, FR-QUEUE-002, FR-QUEUE-003, FR-QUEUE-004, FR-QUEUE-005, FR-QUEUE-006, FR-QUEUE-007, FR-QUEUE-010, FR-DISP-001, FR-DISP-003, FR-EXEC-019 |
| IT-05 | Leader lease and fencing | Run two controllers. A write with an old epoch must fail (the fence of [Section 3.4.3](03-data-model.md)). The start-up tasks must run one time. At each lease take, the new leader must adopt the active rows ([Section 3.4.6](03-data-model.md)). A row without a Pod goes through the retry rule. The leader deletes a Pod without a row. Port `TestStopWaitsForInFlightClaim`. | `pg` | M1 | FR-OPS-001, FR-OPS-002, FR-OPS-003, FR-DISP-001, FR-DISC-003 |
| IT-06 | Scheduler fires | Fire each scheduler with a fake clock. Check the fire record, the replay of one missed fire, the spread and a rule override. | `pg` | M1 | FR-SCHED-006, FR-SCHED-008, FR-SCHED-012 |
| IT-07 | Webhook to inbox to job | Port the prototype scenarios: a wrong signature, a bot skipped by ID, a check suite and the history. Add the debounce and the last valid webhook time. Check the suspect push rule of [Section 4.5](04-discovery-scheduling.md). A direct push of the bot to the default branch must count in `plumbline_suspect_push_total` after the second check. A push whose `after` commit is the merge commit of a merged pull request of the bot must not count, in both orders of the two deliveries. Measure the memory of the webhook role with the largest bodies, and of the inbox worker with the largest payload (Section 4.5.1, Section 4.5.2). A push above a limit of Section 4.5.3 must give a job. A delivery that ends the process at each attempt must get `failed`, and the next deliveries must map. | `pg` | M1 | FR-HOOK-004, FR-HOOK-010, FR-HOOK-011, NFR-SEC-005, FR-HOOK-001, FR-HOOK-005 |
| IT-08 | Redelivery after an intake outage | Fail the inbox for a period. The next App Sync must list the failed deliveries and ask the fake GitHub to send them again. Check the redelivery order of [Section 4.2](04-discovery-scheduling.md): the oldest GUID first, each GUID one time at most, a stop after 100 (initial), and the `delivered_at` of the last examined GUID in `platform.redelivery_after`. | `pg` | M1 | FR-HOOK-012 |
| IT-09 | Job API | Call each job API path of [Section 7.5](07-api-reporting-events.md) with a good, a foreign and an expired token. Check the size caps, the header `Plumbline-Content-SHA256`, the two cache generations and the refusal of an empty upload. A repository cache upload of an attempt that is not the newest must get `409` `attempt-not-active`. An upload after a `job_cancel` row must get `409` `job-cancelled`. A repository cache upload without the header `Plumbline-Content-SHA256`, or with a wrong value, must get `422` `content-sha256-mismatch` and store nothing. A call 61 s after the Pod end must get `401` (`limits.jobTokenGrace`). For the worst body of each kind, and for uploads that run together, the memory in use must not be larger than the reservation of [Section 7.5](07-api-reporting-events.md) (ADR-040). | `pg` | M1 | FR-API-022, FR-DEPOT-004, FR-DEPOT-005, FR-EXEC-005, FR-EXEC-006, FR-EXEC-024, NFR-SEC-003, FR-OPS-016 |
| IT-10 | Credential leak scan | Run jobs with known fake secrets. Scan all tables, stdout chunks and component logs for the bytes. The scan must find no match. | `pg` | M1 | FR-EXEC-009, FR-RPT-016, NFR-SEC-006, NFR-SEC-007 |
| IT-11 | Tenant files in the job configuration | Mount test tenant files. Check the `npmrc`, `privateKey` and host-rule values in `config.json`. | `pg` | M1 | FR-JOBCFG-005, FR-JOBCFG-006, FR-JOBCFG-009 |
| IT-12 | `depot-kv` ACL users | Use a Valkey container with TLS. Create, use and delete job users. Check the prefix, the read-only user and the cross-tenant refusal. A second `ACL SETUSER` for the same user must make the old password fail ([Section 6.3](06-depot.md)). The controller client must work with exactly the admin ACL line of [Section 6.2](06-depot.md). With the settings and the memory limit of Section 6.2 and a full store, a job user sends hostile input for some seconds each: large values, large key names, commands without an end, commands with many arguments, reads whose answers it does not take, refused commands with large names, large values after many small keys, and deleted keys of many sizes. `HELLO` and the commands that set a name of the connection must fail. Valkey must keep its `run_id`, another job must lose no command, and the memory peak of the container must stay below a bound for each kind of input. Then the hostile job opens more than 500 connections: a connection of another job that is already open continues to work, and `rejected_connections` grows. | `pg` | M2 | FR-DEPOT-001, FR-DEPOT-002, FR-DEPOT-003, NFR-ISO-005, NFR-SEC-003 |
| IT-13 | `depot-http` admin and metrics | Run two replicas. Check the delete of one URL and of one host. Check the metrics by host and result, and the counts of each job. Check the three other depot operations of [Section 7.4](07-api-reporting-events.md). `POST /plumbline/v1/depot/kv/purge` must make one controller task `depot-kv-purge`, and the task must delete only the keys of its prefix. The repository cache roll back must delete the newest generation. The repository cache delete must delete all generations. Each of the five operations needs `system` ([Section 8.4](08-auth-rbac-ui.md)). Each of the four operations that change state writes one audit row. The stats read writes none. Check the OSV `latest` URL with two redirects to the same host (Section 6.6). Get one OSV export file of the form `/m/osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip` from a test upstream through port 8443 (SP-05). | `pg` | M2 | FR-DEPOT-011, FR-DEPOT-013, NFR-OBS-004 |
| IT-14 | Rate governance | Feed `GET /rate_limit` answers from the fake GitHub. Check the stale read, the hold at 10 %, the refresh, the cold-L1 rule and the content counter. | `pg` | M2 | FR-GOV-003, FR-GOV-004, FR-GOV-005, FR-GOV-006, FR-GOV-007 |
| IT-15 | Metrics and probes of the roles | Scrape port 9090 of each role. Check the EE path `GET /metrics` with its switch on and off. | `pg` | M1 | FR-API-019, FR-API-023, FR-OPS-010, FR-UI-014, NFR-OBS-001 |
| IT-16 | Result ingest | Feed the reports and repository caches of the pinned CLI through the ingest steps of [Section 7.6](07-api-reporting-events.md). Check the stored rows, `job_result.http_requests`, `job_result.content_created`, the aggregates, the repair task and the pull request updates. Check the derivation of `repo.effective_branch_prefix`, because the CLI report has no `branchPrefix` field (Section 7.6). | `pg` | M3 | FR-RPT-001, FR-RPT-003, FR-RPT-006 |
| IT-17 | Log stores | Store and read logs with `postgres`, `s3` (the local S3 container of Section 13.1.2) and `filesystem`. Check the key layout, the full address, the cut at the cap, one `PutObject` for each log, the delete of the task `log-expire` (also of an orphan object of a `writing` row) and the read after a change of the type. Check the one-writer rule: two writers on one directory stay safe, and only `plumbline-api` holds a store and the S3 keys ([Section 3.5](03-data-model.md)). A download must hold at most 4 MiB for the worst log, also from an S3 endpoint with HTTP/1.1, and a lost database connection must give an error ([Section 3.5.5](03-data-model.md), ADR-040). | `pg` | M3 | FR-RPT-014, FR-RPT-015, FR-RPT-016 |
| IT-18 | Retention | Move the clock. Logs older than 30 days and history older than 120 days must go in every store. Other rows must stay. | `pg` | M1 | FR-RPT-017, NFR-DATA-005 |
| IT-19 | Package index and package jobs | Index two jobs. Remove a repository. Trigger a package job. Each repository must get one `package-api-request` job. | `pg` | M5 | FR-PKG-001, FR-PKG-002, FR-PKG-007 |
| IT-20 | Event outbox and publisher | Write state changes. Stop the publisher replica. Each event must arrive one or more times. The backlog limit and the drop counter must work. | `pg` | M5 | FR-EVT-001, FR-EVT-002, FR-EVT-004, FR-EVT-007 |
| IT-21 | Kafka and HTTP sinks | Use a local Kafka broker and an HTTP test server. Check the sinks of [Section 7.9](07-api-reporting-events.md): the raw stream, the Kafka keys, the topic, the HMAC and an outage. | `pg` | M5 | FR-EVT-003, FR-EVT-004, FR-EVT-005 |
| IT-22 | RBAC with the fake GitHub | Call the API with fine-grained, classic and invalid tokens. Check the allowlist, the bypass users, the switch and the API keys. | `pg` | M3 | FR-AUTH-003, FR-AUTH-004, FR-AUTH-005, FR-AUTH-009, FR-AUTH-013 |
| IT-23 | Web UI server | Use a test OIDC provider. Check the sessions, gateway mode, the group map, the CSRF token and the API calls with the user identity. A `github` session with a user token that expires before `created_at` + `ui.sessionAge` must end at the token expiry ([Section 8.5](08-auth-rbac-ui.md)). The task `session-expire` must delete expired rows. Each session row must have the `mode` of its sign-in. | `pg` | M4 | FR-UI-001, FR-UI-002, FR-UI-004, FR-UI-005, FR-UI-006, NFR-SEC-004, FR-OPS-017 |
| IT-24 | OSV `remediate` scan | Feed a test OSV file through a test `depot-http`. Check the matches, the `remediate` jobs and the `security_advisory` trigger. | `pg` | M5 | FR-SUB-001, FR-SUB-002, FR-SUB-007 |
| IT-25 | Merge Confidence pass-through | Use a fake Mend server. Check the job keys, the key header upstream, the single flight and the status pass-through. Stop the `/mc/` listener and check that a new connection gets "connection refused". IT-25 has no CLI. Thus SP-10 records the error kind of the CLI for a closed port, and ET-14 records it for the Service without a ready endpoint: `ECONNREFUSED` gives `neutral`, `ETIMEDOUT` stops the run ([Section 6.9](06-depot.md)). (Design decision, ADR-039; the owner accepts the change in the record of M5.) | `pg` | M5 | FR-SUB-008, FR-SUB-009, FR-SUB-010, FR-SUB-011, FR-SUB-012 |
| IT-26 | Platform adapters of M7 | Run the adapter suite against fake GitLab and Bitbucket Data Center servers. Check the webhook repair at App Sync and the Bitbucket RBAC. Check the calls and the payload fields of Section 4.1.7, Section 4.2.9 and Section 4.5.10: the organizations, the discovery and the event maps. Section 4 marks these fields as inferences, and the fakes use the same fields. Check the job credential of [Section 5.5](05-execution.md) (ADR-032). With the default `platform.jobCredential: project-token`, the controller must make a token for the one project of each job, with an expiry of one day, and revoke it at the job end. A token create that the fake refuses must give `access-token-error`, with no change to the bot token. With `bot-token`, the job Secret must hold the bot user token. Both tokens must be in the `redact` list. | `pg` | M7 | FR-PLAT-009, FR-AUTH-005, FR-AUTH-008 |
| IT-27 | Restore drill | Dump a seeded database with the excluded tables of [Section 3.8](03-data-model.md). Restore it. Start the controller with dispatch off. The counts must agree. CI runs it at each change; ET-16 is the restore test on h3xinfra. | `pg` | M6 | NFR-DATA-001, NFR-DATA-002 |

### 13.2.7 End-to-end tests on kind (KT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| KT-01 | Job lifecycle with the stub job image | Run the stub image with each exit code and log line of Section 5.9.3. Check the Pod, the Secret, the adoption, the cancel, the retry and the object count. Run the configuration check job of [Section 5.16](05-execution.md) with the stub image in the mode `validate`. Exit 0 must give `passed`, exit 1 must give `failed` with the message, and each other end of a Pod that ran must give `error` with its retries. A create that the quota or the API server refuses must keep the row `pending`, and the controller must try again. The Pod must have the name, the label and the Secret of Section 5.16, and no token. A restart with the same checksum and a `passed` row must start no new check. The adoption must watch a validate Pod with a `running` row and delete one without a row. From M2, KT-01 also reads the series `plumbline_job_info` and the cAdvisor series with `container=""` of the job Pod. Their join on the Pod name must give the job ID and the size class of the job ([Section 10.4](10-operations.md), FR-OPS-012). | `kind` | M1 | FR-EXEC-001, FR-EXEC-002, FR-EXEC-003, FR-EXEC-004, FR-EXEC-012, FR-EXEC-016, FR-EXEC-019, FR-EXEC-020, FR-EXEC-026, FR-OPS-007, NFR-HA-004, NFR-ISO-002, NFR-SCALE-002, FR-EXEC-018, FR-OPS-012 |
| KT-02 | Dispatcher caps, spread and `maxPending` | Use three labelled nodes. Check the caps and the start rate. Cordon one node. Then check the spread: with `nodeTaintsPolicy: Honor`, the two other nodes must take 2 jobs each, not 1 ([Section 10.2](10-operations.md)). Check the queue list of a pool and a Pod that stays `Pending`. Check the gate `config-check` ([Section 4.9](04-discovery-scheduling.md)): a pool must start no job while its check is `pending`, `running`, `failed` or `error`, and it must start jobs after `passed`. The other pools must continue. Fill the ResourceQuota. The API answer of a refused create must be `403` with the text `exceeded quota` ([Section 5.1](05-execution.md)). The controller must then release the claim: the row goes back to `pending`, `attempts` does not grow, the gate `quota` closes, and it opens when the quota has room. | `kind` | M1 | FR-DISP-002, FR-DISP-004, FR-DISP-005, FR-DISP-007, FR-QUEUE-014, FR-QUEUE-015, NFR-SCALE-003 |
| KT-03 | Wrapper with a fake CLI | Run the wrapper with a fake CLI. Check the DAD wait, the cache restore, the disk report, the uploads, `SIGTERM` and the upload rule of the cache. In `kind`, a job Pod has no tentative address. The shell test of the wrapper (`images/job/test/wrapper_test.sh`) checks the DAD wait with a test copy of `/proc/net/if_inet6`: no wait without a tentative address, a wait until DAD ends, and the warning after 10 s. It also checks step 3 with a test server: the wrapper keeps `RENOVATE_REDIS_URL` after a right login, and removes it when the server is full, refuses the password, gives no answer or has a certificate of another CA. Check that the uploaded debug log and report show `**redacted**` for each line of the Secret key `redact`. Check that `RENOVATE_NODE_OPTIONS` reaches the CLI process as `NODE_OPTIONS` (Section 5.3.3). Check the run-time CA: the wrapper must write `/tmp/plumbline-ca-bundle.crt` from the system bundle and the Secret key `ca.crt`, and it must export the five CA names of [Section 5.3](05-execution.md) before its first connection. Its `curl` must complete the TLS handshake with the job API (ADR-027). | `kind` | M1 | FR-EXEC-013, FR-EXEC-014, FR-EXEC-017, FR-DEPOT-005 |
| KT-04 | Live stdout capture | Print lines from the stub job. Each line must be in a stored chunk within 1 s (target). Check the replacement of the secret bytes. | `kind` | M1 | FR-EXEC-025 |
| KT-05 | Browser tests of the Web UI | Drive a pinned headless browser. Check each screen, `Run job`, `Create/Rebase`, the run action of the Packages screen (ADR-039), the live log, dark mode, the documentation link, the RBAC filter and the CSP. Check the sign-out in the modes `oidc` and `gateway`. The browser must follow the redirect to the identity provider (`form-action` of [Section 8.7](08-auth-rbac-ui.md)). | `kind` | M4 | FR-UI-007, FR-UI-008, FR-UI-009, FR-UI-010, FR-UI-011, FR-UI-012, FR-UI-015 |
| KT-06 | Depot gates in kind | Stop the `depot-http` readiness: dispatch must hold. Restart `depot-kv`: the restart must lose only cache data, and the cold-L1 rule must apply. The `depot-kv` Deployment of the chart runs here with its read-only root file system and its exec liveness check. This is the start check of `depot-kv` of [Section 12.4.2](12-h3xinfra-deployment.md). | `kind` | M2 | FR-DEPOT-012, FR-GOV-006, NFR-DATA-004 |
| KT-07 | Controller failover in kind | Delete the leader Pod while stub jobs run. Restart both controllers. Restart the PostgreSQL container. Each job must keep its row, and the stub job Pods must continue. | `kind` | M1 | NFR-HA-001, NFR-HA-002, NFR-HA-003 |

### 13.2.8 Conformance tests (CT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| CT-01 | Platform adapter conformance | Run one case list against each adapter with a fake platform server (Section 4.1). GitHub in M1, the other platforms in M7. | `pg` | M1 | FR-PLAT-001, FR-PLAT-003 |
| CT-02 | Cron conformance list | Run the list of Section 4.4 against the parser. Compare each result with `croner`. The parser must refuse a form with a different result. | `go` | M0 | FR-SCHED-004, FR-SCHED-005 |
| CT-03 | Repository filter vectors | Run the test vectors of `renovate/lib/util/string-match` against the Go filter. | `go` | M1 | FR-DISC-005 |
| CT-04 | OpenAPI conformance | Run the method of Section 7.11 in `ee` and `strict` mode against a seeded database. Each answer must match OA, except the listed differences. At the M3 exit, the test must pass for the 30 operations that exist at M3. At the M5 exit, it must pass for all 35 operations, with the 5 package operations of M5 (EE-117, EE-118, EE-135, EE-136, EE-137) (ADR-031). | `pg` | M3 | FR-API-001, FR-API-002, FR-API-004, FR-API-005, FR-API-006, FR-API-007, FR-API-010, FR-API-011, FR-API-012, FR-API-013, FR-API-014, FR-API-015, FR-API-016, FR-API-017, FR-API-018, FR-QUEUE-003, FR-QUEUE-004, FR-QUEUE-008, FR-QUEUE-009, FR-QUEUE-011, FR-QUEUE-012, FR-QUEUE-013, FR-SCHED-007, FR-SCHED-009, FR-RPT-004, FR-RPT-005, FR-RPT-006, FR-RPT-008, FR-RPT-009, FR-RPT-011, FR-RPT-013, FR-EXEC-021, FR-AUTH-002, FR-AUTH-011, FR-PKG-007, NFR-GITOPS-001, NFR-BRAND-003 |
| CT-05 | Extension API conformance | Run the same method against the OpenAPI file of `/plumbline/v1/`. Compare the contract file `api/plumbline-v1.yaml` with the server ([Section 7.4](07-api-reporting-events.md)). | `pg` | M3 | FR-API-020, FR-EXEC-026 |
| CT-06 | GraphQL conformance | Compare the introspection result with the MIT SDL files. Run the EE example queries. Check the limits. | `pg` | M5 | FR-PKG-003, FR-PKG-004, FR-PKG-005, FR-PKG-006 |
| CT-07 | CLI contract at each CLI update | Check the report shape, the `Repository finished` line and the fixed keys for the new pin. Also check the list of global options that let code run. | `go` | M1 | FR-JOBCFG-001, FR-JOBCFG-003, FR-RPT-001, FR-EXEC-011 |
| CT-08 | Conformance of the M1 System operations | Run the method of Section 7.11 for `getStatus`, `requestAppSync`, `enqueueRepoJob`, `getTaskQueue`, `getJobQueue`, `downloadJobLogs` and `getPrometheusMetrics`. | `pg` | M1 | FR-SCHED-007, FR-API-004, FR-API-013, FR-API-014, FR-API-019, FR-RPT-013, FR-QUEUE-003, FR-QUEUE-004 |

### 13.2.9 End-to-end tests on h3xinfra (ET)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| ET-01 | First run on a sandbox repository | Push to a sandbox repository. The webhook must give a job, a Kata VM and a pull request. Loki must have the job stdout with the job ID as a JSON field. Before the job, the configuration check Pod of the pool must run as a Kata Pod and give `passed`. With a configuration that is not valid, `pool_check.message` must hold the output of the validator. Thus, the write to `/dev/termination-log` works in a Kata Pod with a read-only root (Section 5.16). The uploads of the job must arrive at the job API. Thus, the wrapper completes the TLS handshake with the run-time CA in a Kata Pod. | `h3x` | M1 | FR-PLAT-002, FR-HOOK-001, FR-EXEC-001, FR-EXEC-003, FR-OPS-016, NFR-ISO-001, NFR-OBS-002, FR-PLAT-006 |
| ET-02 | Private GHCR lookup | Run a sandbox repository with a private `ghcr.io/coderpunch` dependency. The lookup must use the tenant host rule. | `h3x` | M1 | FR-JOBCFG-009 |
| ET-03 | Automerge after `ci-ok` in a window | Open a patch update with `automergeSchedule`. A passed `ci-ok` must give an `automerge` job that merges inside the window. | `h3x` | M1 | FR-HOOK-005, FR-SCHED-012 |
| ET-04 | Cancel of a live Kata job | Cancel a job through the extension API. The controller must revoke the token. The VM must stop, and the outcome must be `cancelled`. | `h3x` | M1 | FR-EXEC-008, FR-EXEC-026 |
| ET-05 | Placement and caps on the Kata nodes | Start 8 jobs. At most 2 run on each node. Cordon one node: the cap must drop to 4. The controller must run on arm64 nodes. | `h3x` | M1 | FR-DISP-005, NFR-SEC-009, NFR-SCALE-003 |
| ET-06 | Preset resolution | Run a repository that extends `github>mend/herodevs-replacements:all` and a preset in a private repository of the organization. The private repository is in `tenants[].presetRepositories` ([Section 5.5](05-execution.md)). | `h3x` | M1 | FR-JOBCFG-007, FR-JOBCFG-011 |
| ET-07 | Depot path of a live job | Run two jobs of one tenant. The second must hit `depot-kv`, `depot-http` and `depot-state`. The job image has no CA of the deployment. Thus, the hits show the TLS handshake with the run-time CA for the CLI (`depot-kv`), a tool install of Containerbase and the `osv-offline` download (`depot-http`). Check one hit of each of the three clients in the metrics ([Section 11.8](11-security.md), ADR-027). ET-14 does the same for the Merge Confidence path. | `h3x` | M2 | FR-DEPOT-001, FR-DEPOT-004, NFR-RATE-004 |
| ET-08 | Dashboard model | Compare the dashboard model of a sandbox repository (the map of [Section 7.6](07-api-reporting-events.md)) with its Dependency Dashboard issue. The 11 lists must be equal. | `h3x` | M3 | FR-RPT-007 |
| ET-09 | RBAC with real GitHub tokens | Call the API with a fine-grained token and a classic token of a test user. Use one repository with `read` and one with `write`. | `h3x` | M3 | FR-AUTH-005, FR-AUTH-009 |
| ET-10 | UI sign-in through the Gateway | Sign in through Envoy Gateway and Keycloak as a member and as a non-member of `k8s-admins`. Only the member gets the UI. Record the `alg` of the ID token from the log line of [Section 8.5](08-auth-rbac-ui.md). Keep the session of the member past one ID token lifetime and load a page again (`refreshToken`, [Section 12.5](12-h3xinfra-deployment.md); ADR-038). | `h3x` | M4 | FR-UI-003, FR-UI-005, FR-UI-006 |
| ET-11 | Configuration change and update order | Change one value. Apply layer 35. Then merge the `h3xinfra-apps` change. All roles must restart one after the other and report the same configuration hash in `plumbline_config_info`. Between the two steps, `PlumblineConfigMismatch` must not fire within its 1 h window ([Section 10.5](10-operations.md)). | `h3x` | M1 | FR-CFG-006, FR-OPS-025 |
| ET-12 | Canary pool | Set a new job image digest on the canary pool. One canary job must pass before the default pool changes. | `h3x` | M2 | FR-OPS-026 |
| ET-13 | `remediate` on a sandbox repository | Add a dependency with a known advisory of severity `HIGH`. A `remediate` job with priority 85 must open the fix pull request. | `h3x` | M5 | FR-SUB-002, FR-SUB-003 |
| ET-14 | Merge Confidence through the proxy | Point the proxy to a stub Mend server in a test namespace. `matchConfidence` and the status check must work without a CLI change. The CLI must complete the TLS handshake with the path `/mc/` of `depot-http` with the run-time CA (ADR-027). Then remove the ready endpoints of the stub Service, and in a second run the ready endpoints of the Service of `depot-http`, and record the error kind of the CLI and the outcome of each ([Section 7.8](07-api-reporting-events.md)). (Design decision, ADR-039.) | `h3x` | M5 | FR-SUB-010, FR-SUB-014 |
| ET-15 | Backup of `plumbline-pg` | Run the layer 30 Job. The set must hold `plumbline` without the data of the excluded tables. | `h3x` | M2 | NFR-DATA-001 |
| ET-16 | Restore test | Run the restore test of [Section 3.8.3](03-data-model.md) into a scratch database with dispatch off. The counts must agree. Run it in M6. After M6, run it each quarter (target). Record each run as the layer 30 records do. | `h3x` | M6 | NFR-DATA-002 |
| ET-17 | Other platforms | Run one test instance for GitHub Enterprise Server, GitLab and Bitbucket Data Center. On GitLab and Bitbucket Data Center, a job must run with the default `platform.jobCredential: project-token` (ADR-032, [Section 5.5](05-execution.md)). The controller must make a GitLab project access token or a Bitbucket HTTP access token of the repository, for the one project and with an expiry of one day. The job must push with it. After the revoke at the job end, a push with the token must fail. The token must not work on a second project. Confirm the roles that the bot needs for this. Run one job with `bot-token` also. Compare the real calls and payload fields with Section 4.1.7, Section 4.2.9 and Section 4.5.10, which are inferences. Record each difference, and correct the adapter and the fakes of IT-26. | `h3x` | M7 | FR-PLAT-003, FR-PLAT-008, FR-PLAT-012, FR-AUTH-005, FR-OPS-005 |
| ET-18 | GHE.com and GHES token mint | Install a test App on the GHES test instance of ET-17 and on a GHE.com enterprise with data residency. For each, the controller mints a token for one repository, a job pushes with it, and the revoke makes the next push fail. If the owner has no GHE.com enterprise, the record says so, and UT-23 is the only GHE.com test (OD-2). | `h3x` | M7 | FR-PLAT-003 |
| ET-19 | Manual `depot-kv` purge | Run the manual purge of [Section 10.10.16](10-operations.md) on h3xinfra with a test prefix. Read the admin password from the Secret into `VALKEYCLI_AUTH`. The password must not be on the command line or in the shell history, and only the keys of the prefix must go. | `h3x` | M2 | FR-DEPOT-001 |

### 13.2.10 Measurements (MT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| MT-01 | Webhook answer time | Replay recorded deliveries. Read `plumbline_http_request_duration_seconds` of the webhook role. Target: `202` at p99 below 1 s. | `h3x` | M2 | NFR-PERF-001 |
| MT-02 | Webhook to `pending` job | Compare `webhook_inbox.received_at` with `job.added_at`. Target: p95 below 5 s after the debounce. | `h3x` | M2 | NFR-PERF-002 |
| MT-03 | `pending` to Pod | Compare `job.added_at` with the Pod `creationTimestamp` with a free slot. Target: p95 below 5 s. | `h3x` | M2 | NFR-PERF-003 |
| MT-04 | Dispatcher pass | Seed 10,000 `pending` entries. Time one pass. Target: below 1 s. | `pg` | M6 | NFR-PERF-005 |
| MT-05 | EE list operations | Seed 10,000 repositories. Load the list operations. Target: p95 below 500 ms. | `pg` | M6 | NFR-PERF-006 |
| MT-06 | `searchUsages` | Seed 1 million usages. Query with `first: 50`. Target: p95 below 1 s. | `pg` | M6 | NFR-PERF-007 |
| MT-07 | Control-plane scale | Seed 5,000 repositories and 20 installations. Run 100 stub jobs on kind. Record the object counts and the database load. Record the time of each lease renewal at 6 and at 50 active stub jobs that print log lines (RISK-24, [Section 3.4](03-data-model.md)). Each renewal must end before the leader steps down. | `kind` | M6 | NFR-SCALE-001, NFR-SCALE-002 |
| MT-08 | Depot cycles Z, A and B | Run the plan of Section 6.10 as dry runs over the 7 repositories of stage 2 of [Section 12.9.2](12-h3xinfra-deployment.md). `warren` can join through a temporary assignment to `dryrun`. Compute the request ratios, the budget ratios, the L1 memory and the Docker Hub pulls. The key count of each namespace comes from `plumbline depot kv-keys --domain <domainId>` in the controller Pod (Section 6.10). A dry run saves no repository cache, so MT-08 does not measure L3 (MT-13 does). | `h3x` | M2 | NFR-RATE-001, NFR-RATE-004, NFR-RATE-005, FR-DEPOT-013, NFR-OBS-004 |
| MT-09 | Safe K | Raise the tenant cap from 1 to 6 during the normal schedules. The jobs must get no secondary-limit answer and no `Retry-After` of a host with a documented limit. Record the highest safe cap. | `h3x` | M2 | NFR-RATE-002, NFR-RATE-003, NFR-SCALE-004 |
| MT-10 | Kata node capacity | Run the PromQL query of Section 5.12.4 before the pilot. Record the free memory and disk of each Kata node. | `h3x` | M1 | NFR-SCALE-004 |
| MT-11 | `remediate` coverage | Use one sandbox repository for each manager of EE-215. Record which fixes the CLI makes, also for transitive dependencies. | `h3x` | M5 | FR-SUB-002 |
| MT-12 | Repository cache sizes | Use the first normal runs after each move of [Section 12.9.4](12-h3xinfra-deployment.md). Record the repository cache size of each of the 8 repositories (`repo_cache.raw_size_bytes`). A dry run writes no cache file (Section 6.2), so the dry-run stage cannot give the sizes. Each size must be below `depot.state.maxBytes` (32 MiB, initial, [Section 7.5](07-api-reporting-events.md)). The wrapper warning `over the size cap` shows a file above the cap. The owner sets the final cap from the largest value. | `h3x` | M2 | FR-DEPOT-004 |
| MT-13 | Effect of L3 | Use two normal runs of each moved repository: the first run after the move (no stored cache) and the second run (stored cache). Compute the two L3 ratios of [Section 6.10](06-depot.md). The first ratio is the `304` answers of `api.github.com` divided by its requests in the second run. The second ratio is `coreUsed` of the second run divided by `coreUsed` of the first run. The `304` counts come from the HTTP cache statistics in the debug log of each run. `rateLimits.github.measurePerJob` stays `true` during the move window, for `coreUsed` ([Section 12.9](12-h3xinfra-deployment.md)). | `h3x` | M2 | FR-DEPOT-004, FR-DEPOT-005, NFR-RATE-001 |

MT-08 is the measurement plan of [Section 6.10](06-depot.md). It runs in the dry-run stage of Section 12.9.3, before the moves. Thus, no measurement run writes to a repository that Mend still serves. The plan of Section 6.10 lets the runs open pull requests. That holds only for a repository that already moved.

### 13.2.11 Chaos tests (XT)

The owner runs these tests in a time window with no automerge window of a repository. Each test needs a plan to undo the fault. No test deletes data.

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| XT-01 | Leader stop | Delete the leader Pod while jobs run. Measure the time to the next `plumbline_dispatch_total` increase. Target: below 30 s. Check that a fire runs one time. | `h3x` | M6 | NFR-HA-001, FR-OPS-001, FR-SCHED-008 |
| XT-02 | Controller restart | Restart both controller Pods while three jobs run. Each job must keep its row and its VM. The controller must start no second VM. | `h3x` | M6 | NFR-HA-002, FR-EXEC-002, FR-EXEC-018 |
| XT-03 | PostgreSQL switchover | Run a CNPG switchover while jobs run. The VMs must continue. Intake and dispatch must start again (target: below 60 s). | `h3x` | M6 | NFR-HA-003 |
| XT-04 | Controller without the Kubernetes API | Block the controller egress to the API server for 5 min with a temporary policy. The VMs must continue. After the block, the leader must adopt them. | `h3x` | M6 | NFR-HA-003 |
| XT-05 | Drain of a Kata node | Drain a node with an active job. The job must end as `infra-failure` and run again one time with its old priority. | `h3x` | M6 | FR-EXEC-018, FR-EXEC-019 |
| XT-06 | Loss of a Kata node | The owner stops `k3s-agent` on a Kata node with an active job. The node becomes `NotReady`. The controller must revoke the token, and the cap must drop. The VM can continue, because K3s containers continue when the service stops (XT-11). Thus, the revoke is the control that stops its writes. After the test, start `k3s-agent` again. The controller must delete the old Pod. | `h3x` | M6 | FR-EXEC-008, FR-EXEC-019, FR-DISP-005 |
| XT-07 | `depot-http` down | Stop one replica. Then stop both. One replica down must cause no failed download. Both down must hold dispatch. | `h3x` | M6 | FR-DEPOT-012, NFR-DATA-004 |
| XT-08 | `depot-kv` restart | Restart `depot-kv`. The controller must make the ACL users again, and the cold-L1 rule must apply. | `h3x` | M6 | FR-GOV-006, NFR-DATA-004 |
| XT-09 | Event sink down | Stop the test sink for 1 h. Jobs must run with no delay. The backlog must deliver after the sink is back. | `h3x` | M6 | FR-EVT-004 |
| XT-10 | API and webhook replica stop | Delete one API Pod and one webhook Pod under load. Only the requests in flight can fail. | `h3x` | M6 | FR-OPS-001, FR-OPS-004 |
| XT-11 | Node of the leader down | Cut the network link of the node of the leader while jobs run, at a time when the `plumbline-pg` primary is on another node. A stop of `k3s-agent` is not enough: "the K3s containers continue running when the K3s service is stopped" (https://docs.k3s.io/upgrades/killall, accessed 2026-11-28). Measure the time to the next `plumbline_dispatch_total` increase. Target: below 30 s. Then connect the node again. Check the node and its Longhorn replicas. | `h3x` | M6 | NFR-HA-001, FR-OPS-001 |
| XT-12 | kured drain of a node with a job | Drain a Kata node with the kured settings while a job runs on it. The job Pod must get 180 s of grace (`drain_grace_period`), not the 30 s of the Pod spec ([Section 5.10.3](05-execution.md)). The wrapper must upload the partial log and exit with 143. The outcome must be `infra-failure`, the job must go back to `pending`, and the controller must revoke the tokens. | `h3x` | M6 | FR-EXEC-017, FR-EXEC-018, FR-EXEC-008 |

The failover targets of [Section 10.1.1](10-operations.md) have these tests:

| Event of Section 10.1.1 | Tests |
| --- | --- |
| The leader process stops | XT-01; KT-07 on kind |
| The node of the leader goes down | XT-11 |
| CNPG promotes the replica | XT-03; KT-07 restarts the PostgreSQL container |
| One API replica stops | XT-10 |
| One `depot-http` replica stops | XT-07 |
| A job Pod survives a controller restart | XT-02; KT-07 |

### 13.2.12 Security tests (ST)

ST-01 to ST-19 are the rows with "New" of the table in [Section 11.14](11-security.md), in the same order. The other rows of that table are T5, T6, T12, T13, T14, V1, V3, D4, SP-20 and IT-07.

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| ST-01 | Webhook signature | Send deliveries with a false and an absent signature. Each must get `401` and no inbox row. | `pg` | M1 | FR-HOOK-002, FR-HOOK-003 |
| ST-02 | Webhook replay | Send one delivery ID two times. The inbox must have one row. | `pg` | M1 | FR-HOOK-002 |
| ST-03 | Public route | Call `/api`, `/system`, `/plumbline` and `/metrics` through the public host name. Plumbline must get none of these requests. | `h3x` | M1 | FR-HOOK-001, FR-OPS-004 |
| ST-04 | Secrets at start | Start each role without a secret, with a secret shorter than 32 bytes, and with `abc123`, `renovate` or `renovate-api-secret`. Each role must refuse to start. | `go` | M1 | NFR-SEC-002, FR-AUTH-001 |
| ST-05 | Gateway mode | Send a plain user header without a valid ID token. The answer must be `401`. Also send ID tokens with a wrong signature, issuer or audience. Send a token with an algorithm outside `ui.gateway.signingAlgorithms`, and a token that expired more than `ui.gateway.clockSkew` ago. Each must get `401` ([Section 8.5](08-auth-rbac-ui.md)). | `pg` | M4 | FR-UI-005 |
| ST-06 | UI session | The cookies must have `HttpOnly`, `Secure` and `SameSite=Lax`. A `POST`, `PUT`, `PATCH` or `DELETE` under `/ui` or `/oauth` without the CSRF token must get `403`. The `Content-Security-Policy` header must have the values of [Section 8.7](08-auth-rbac-ui.md), and the pages must load no script from another origin. The test of record runs on kind with the browser. In-process tests of the `pg` level support it (ADR-038). | `kind` | M4 | FR-UI-004, FR-UI-015 |
| ST-07 | Admission policy | Create the exact Pod and one Pod for each refused rule, in the style of `tests/helm/test_gitops_pods.py`. The policy must refuse each Pod except the exact Pod. Do the same for the exact validate Pod of [Section 5.16](05-execution.md) and for a validate Pod with another command, `env` or Secret. The test installs the policy from the chart `plumbline-job-namespace`. | `kind` | M1 | NFR-ISO-001, NFR-ISO-004, NFR-SEC-008, FR-EXEC-015, FR-EXEC-022, FR-OPS-019 |
| ST-08 | Kubernetes RBAC | Run `kubectl auth can-i --as` for each ServiceAccount. Each one must have only the rights of Section 11.4.2. | `h3x` | M1 | NFR-SEC-005, NFR-OPS-004 |
| ST-09 | Database grants | Use `ConnAs` of [Section 3.7.8](03-data-model.md) for each role. The webhook role and the controller role can read only the columns of `webhook_inbox` that Section 3.2.12 grants (`SELECT (delivery_id)`), never `body`. The row-level security of [Section 3.2.12](03-data-model.md) must stop two writes of the API role. It cannot move a job out of `pending`. It cannot change the lease row `controller`. | `pg` | M1 | NFR-SEC-005 |
| ST-10 | Network policy from a Kata job Pod | Probe the allowed targets and the LAN, node, Pod, Service and metadata addresses from a Kata job Pod. The allowed targets must connect, and the other addresses must time out. | `h3x` | M1 | NFR-ISO-003, FR-API-021, FR-EVT-008 |
| ST-11 | Cross-tenant Valkey access | A job user of tenant A must get `NOPERM` on a key of tenant B. | `pg` | M2 | NFR-ISO-005 |
| ST-12 | `depot-http` refusals | Ask for a host outside the allowlist, an internal address and a redirect to a host outside the allowlist. Each must get a refusal. | `go` | M2 | FR-DEPOT-007 |
| ST-13 | Job API scope | The token of job A must not read or write the cache of job B. An upload above the cap must get `413`. | `pg` | M1 | FR-API-022, FR-EXEC-006 |
| ST-14 | Hostile report | Upload reports with wrong types and with data of another repository. The job API must refuse a report that is not JSON and a repository cache of another repository. The ingest must use no such data, and the stored data of the other repositories must not change. A value that fails its check must never stop the ingest transaction ([Section 7.6](07-api-reporting-events.md)). A report of 16 MiB with a hostile form (a long list of numbers or of empty lists, an object with many keys, lists nested to the depth limit), a report with 1048576 empty `deps`, `branches`, `upgrades` or `updates`, and a report of 16 MiB with strings that are not valid UTF-8 in `problems` and `libYearsWithStatus` must not take the memory of the ingest above the limits of Section 7.6, also with concurrent ingests. A report with objects of many keys in `problems` and `libYearsWithStatus`, a debug log with long lists of `artifactErrors` items, of `Datasource cache statistics` entries or of `HTTP cache statistics` hosts, and a repository cache with 10000 pull requests with long titles or with a JSON escape in a payload of 32 MiB, must also stay in these limits. The same applies to a report of 4 KiB with numbers of 131000 digits in `problems` and in an unknown member of `libYearsWithStatus`, to a report with 10000 long package file names, and to a repository cache of 32 MiB that does not compress or that has one long key. The test measures the peak of the heap for each case. For the debug log, it also measures the memory that the kept facts use after the scan. | `pg` | M3 | FR-RPT-001, NFR-SEC-001 |
| ST-15 | Import boundary of the controller | A Go test must fail if the controller package imports the ingest or the webhook decoders. | `go` | M1 | NFR-SEC-001 |
| ST-16 | Log redaction | A job prints its token, its Valkey password (M2, [Section 6.3](06-depot.md)) and its job API token. The stored chunks must show `**redacted**` in place of each value. The uploaded debug log and report must also show `**redacted**` for each value of the Secret key `redact` (Section 5.3.3). | `kind` | M1 | NFR-SEC-007, FR-EXEC-025 |
| ST-17 | TLS options and job `env` names | A client setting with `rejectUnauthorized: false` or a job `env` with `NODE_TLS_REJECT_UNAUTHORIZED` must stop the start. A pool `env` or a tenant `jobEnvFile` with each converted `RENOVATE_X_*` name of [Section 9.2](09-configuration.md), for example `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`, must also stop the start. | `go` | M1 | FR-JOBCFG-008, FR-OPS-015 |
| ST-18 | Merge Confidence proxy | The proxy must refuse other paths and never forward the client `Authorization`. The Mend key must not be in a job Secret. | `pg` | M5 | FR-SUB-008, FR-SUB-009, NFR-SEC-006 |
| ST-19 | Pool and queue rule | An API assignment of a repository to a queue of a command pool must get `409`. | `pg` | M3 | FR-JOBCFG-003, FR-QUEUE-011 |

### 13.2.13 Deployment checks (DT)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| DT-01 | Image build checks | In the CI of `coderpunch/plumbline`, check the base digest, the wrapper and the variables. Also check the labels, the user 12021, the license files and the attestation. The image must have no CA of a deployment (ADR-027). The release workflow must refuse to push an image with the label `plumbline.h3x.cat/stub="true"` (ADR-035). Run the image with a test CA in the Secret key `ca.crt` against a local TLS test server and a local Valkey with TLS. The `curl` of the wrapper and the CLI client of `depot-kv` (Node.js, `rediss://`) must complete the TLS handshake. Without `ca.crt`, both must fail. At a deploy, the CI gates of `h3xinfra-private` and `h3xinfra-apps` must verify the attestation of each Plumbline image digest of the change. These are the controller image, each job image of `plumbline-config.yaml` and the images of `apps/plumbline` ([Section 11.10](11-security.md), [Section 12.2.6](12-h3xinfra-deployment.md), ADR-034). A digest without an attestation must fail the gate. | `img` | M1 | FR-EXEC-010, FR-EXEC-011, FR-OPS-016, FR-OPS-020, NFR-SEC-008, NFR-LIC-005 |
| DT-02 | CLI version alignment | In the CI of `h3xinfra-private`, compare `RENOVATE_VERSION` with the version label of the default pool image. They must be equal (R8). | `tf` | M2 | FR-EXEC-011 |
| DT-03 | Server-side dry run of the job Pod | Send the exact Pod with `--dry-run=server` to `plumbline-jobs` on h3xinfra. It must pass after the RuntimeClass and the toleration plugins. | `h3x` | M1 | FR-EXEC-001, NFR-ISO-001, NFR-ISO-004 |
| DT-04 | Chart render tests | Render the chart for each role. Check the secret mounts, the security context and the checksum annotation. Check that no PDB and no shared PVC exist. The PVC rule covers the claims that the chart makes. The filesystem log store with `logStore.sharedVolume: true` uses a ReadWriteMany claim that exists (`api.logStoreClaim`). Check the schema of the values. Check that the chart value `controller.strategy` renders as the `strategy` of the controller Deployment, and that the default render has no `strategy` field. Render the chart `plumbline-job-namespace` also, and check its objects against Section 5.8, Section 5.12 and Section 5.16 ([Section 10.9](10-operations.md), ADR-027). | `go` | M1 | FR-PLAT-005, FR-OPS-010, FR-OPS-019, FR-OPS-021, FR-OPS-022, FR-AUTH-012, FR-UI-001, FR-CFG-006, NFR-SEC-001, NFR-SEC-004, NFR-SEC-006, NFR-HA-005 |
| DT-05 | `h3xinfra-apps` render and contract | Run `scripts/render.sh` and `scripts/check-apps.py` for `apps/plumbline`. Check the kinds, the route, the SealedSecrets and the Pod count. Only the `depot-http` Pod template may name the Secret `plumbline-mc-key` ([Section 12.4.2](12-h3xinfra-deployment.md)). `depot-kv` and `depot-http` must have the preferred node affinity away from `h3xinfra.io/kata-ci=true`. In M1, the depot parts are off, and the checks of the depot Pods apply from M2. | `apps` | M1 | FR-HOOK-001, FR-OPS-004, FR-OPS-022, NFR-GITOPS-002, NFR-GITOPS-004, NFR-HA-005 |
| DT-06 | Network policy renders | Render the policies of layer 35 and of `apps/plumbline`. Check each allowed peer and port against [Section 12.4.5](12-h3xinfra-deployment.md). Prometheus must reach TCP 9090 of each role. The `depot-http` egress on TCP 443 must be only the `toFQDNs` names of `depotHttp.egressHosts`, with `developer.mend.io`. The depot checks apply from M2, when `apps/plumbline` turns the depot on. The policy for validate Pods must deny all egress (Section 5.16). | `tf` | M1 | FR-API-021, FR-EVT-008, NFR-ISO-003 |
| DT-07 | Layer `32-gitops` tests | Check the project `plumbline`, the AppProject kind list, the namespace labels and the quotas in `tests/helm/test_gitops.py` and `gitops.tftest.hcl`. | `tf` | M1 | NFR-GITOPS-002 |
| DT-08 | Alert rule tests | Run `promtool test rules` for each alert of the PrometheusRule `plumbline` (Section 10.5), also `PlumblineDepotUpstreamErrors`, `PlumblineDepotKvEvictions`, `PlumblineDepotKvClientsClosed`, `PlumblineEventsDropped` and `PlumblineConfigMismatch`. Run it also for each rule of the PrometheusRule `plumbline-ee-metric-names` (Section 10.4.8). Both render into the namespace `monitoring`. `PlumblineDepotHttpDown` reads `up{job="depot-http"}` (Section 10.5). Thus the render check also asserts the Service name `depot-http` and a ServiceMonitor without `jobLabel`. Test also `PlumblineConfigCheckFailed`, `PlumblineJobPodCreateDenied` and `PlumblineSuspectPush`, the rule group `plumbline-depot`, and a `plumbline_mc_proxy_requests_total` series that starts with the value 1. The rule group `plumbline-job-resources` is an M2 deliverable. Thus, its tests apply from M2. | `tf` | M1 | FR-HOOK-010, FR-QUEUE-015, FR-EXEC-019, FR-OPS-011, NFR-OBS-003 |
| DT-09 | Layer `35-plumbline` tests | Run `terraform test` and `tests/terraform/test_plumbline_layer.py`. Check the objects of Section 12.2, the write-only data and the copies of the layer 34 values. Run `plumbline config check` on `plumbline-config.yaml` with the server image of `plumbline_image` ([Section 12.2.6](12-h3xinfra-deployment.md)). Check that the objects of `plumbline-jobs` are the rendered output of the chart `plumbline-job-namespace`. Check that the controller release sets `controller.strategy` to `maxSurge: 0` and `maxUnavailable: 1` (Section 12.2.8). Check that the ConfigMap `plumbline-ca` has the layer file `plumbline-ca.crt`. Run the attestation check of DT-01 for the controller image and each job image. | `tf` | M1 | NFR-GITOPS-003, NFR-GITOPS-004, NFR-SEC-009, FR-CFG-006 |
| DT-10 | Layers 22 and 30 tests | Check that the CNPG PodMonitor lists `plumbline-system`. Check the backup target `plumbline` ([Section 12.7.5](12-h3xinfra-deployment.md)): the Pod allowlist `plumbline-pg-1` to `plumbline-pg-3` and the Secret `plumbline-pg-migrate`. Check `--exclude-table-data` for `job_log_chunk`, `job_artifact_part` and `repo_cache`. | `tf` | M2 | NFR-DATA-001 |
| DT-11 | Renovate rules of the deployment | Check that no `renovate.json` automerges a `ghcr.io/coderpunch/plumbline` or `plumbline-job` digest. | `tf` | M2 | FR-OPS-026 |

### 13.2.14 Inspection checks (IN)

| ID | Test | Method and pass condition | Env | M | Requirements |
| --- | --- | --- | --- | --- | --- |
| IN-01 | Scope and shape | Check one binary, one server image, one chart, one YAML file, no CRD and PostgreSQL only. | `rev` | M1 | NFR-OPS-001, FR-OPS-008 |
| IN-02 | Runbooks and the TLS example | Check one runbook for each row of the failure table of Section 10.1 and the cert-manager example. | `rev` | M6 | NFR-OPS-005, FR-OPS-018 |
| IN-03 | GitHub App registration | Compare the App settings with Section 12.8: permissions, events, name and bot login. For each repository of the installation, check the ruleset with the code owner review and the `CODEOWNERS` file of Section 12.8.3. Do this check again each time a repository joins the installation (ADR-034). | `rev` | M1 | FR-PLAT-006, NFR-BRAND-002 |
| IN-04 | API version policy | Check each change of the REST API and the Package API against SemVer and the beta rule. | `rev` | M3 | FR-API-009, FR-PKG-008 |
| IN-05 | Release policy | Check the OCI chart on GHCR, the equal chart and application versions, and SemVer tags. | `rev` | M1 | FR-OPS-023, FR-OPS-024 |
| IN-06 | Simplicity review | The owner checks that the automation is plain and uses schema checks, not large validator programs. | `rev` | M1 | NFR-OPS-002 |
| IN-07 | Prototype port record | Check that Section 2.8 names a decision for each prototype package and that each ported file names its source. | `rev` | M1 | NFR-OPS-003 |
| IN-08 | Deploy authority | Check that no Plumbline identity can change the Plumbline objects. The owner deploys each change. | `rev` | M1 | NFR-OPS-004 |
| IN-09 | Declared objects in Git | Check that the queues and assignments of the YAML file are in Git and that the API refuses their change. | `rev` | M3 | NFR-GITOPS-001 |
| IN-10 | Brand review | Check the product texts, the App name, the bot login, the variables, the metrics, the headers and the user agents. | `rev` | M1 | NFR-BRAND-001, NFR-BRAND-002, NFR-BRAND-003 |
| IN-11 | License review | Check the MIT license, `THIRD_PARTY_NOTICES.md`, the file headers, the Go module list and the job image notices. | `rev` | M1 | NFR-LIC-001, NFR-LIC-002, NFR-LIC-003, NFR-LIC-004, NFR-LIC-005 |
| IN-12 | Documentation style | Run `ste_check.py` on all documentation. The owner reviews each finding. | `rev` | M6 | NFR-DOC-001 |
| IN-13 | Source marks | Check that each subsection ends with a Sources line and that each number without a source has a mark. | `rev` | M6 | NFR-DOC-002 |
| IN-14 | Personal data page | Check the page about personal data in logs, reports and the package index. | `rev` | M6 | NFR-DOC-003 |
| IN-15 | Merge Confidence badges | Check that Plumbline adds no badge preset and that the badge URLs point to Mend. | `rev` | M5 | FR-SUB-015 |
| IN-16 | Migration review | Check each migration for a step that deletes data. Such a step needs a contract version and a backup note. | `rev` | M1 | NFR-DATA-003 |
| IN-17 | Deployment split review | Check the split of Section 12.1. Terraform owns the cluster-scoped objects and the Secrets. Git holds only SealedSecrets. No PDB exists. New job images go to the canary pool first. The list `depotHttp.egressHosts` contains each host and redirect target of `depot.http.hosts` in `plumbline-config.yaml` (Section 12.4.5). | `rev` | M1 | NFR-GITOPS-003, NFR-GITOPS-004, NFR-HA-005, FR-OPS-026 |

### 13.2.15 Index of the tests that other sections name

Other sections name a rule and say that "Section 13 gives the test". This table gives the test IDs. The catalogue rows above give the method and the requirements.

| Rule | Section of the rule | Tests | Requirements |
| --- | --- | --- | --- |
| Concurrent migrations and the checksum stop | [Section 3.7](03-data-model.md) | IT-01 | FR-OPS-006, FR-OPS-025, NFR-DATA-003 |
| Enqueue classes (`inserted`, `updated`, `unchanged`) | [Section 3.3.2](03-data-model.md) | IT-04, CT-04, CT-08 | FR-QUEUE-003 |
| Claim order and the follow-up entry | Section 3.3.4, Section 3.3.5, [Section 4.9](04-discovery-scheduling.md) | UT-03, IT-04 | FR-QUEUE-002, FR-DISP-003 |
| The epoch fence | [Section 3.4.3](03-data-model.md) | IT-05 | FR-DISP-001, FR-OPS-002 |
| Retry cases A and B, and the merge into the follow-up | [Section 3.3.8](03-data-model.md), [Section 5.10](05-execution.md) | IT-04, KT-01, XT-05 | FR-EXEC-019 |
| Grants and row-level security | [Section 3.2.12](03-data-model.md) | ST-09 | NFR-SEC-005 |
| Adoption at the lease take | [Section 3.4.6](03-data-model.md) | IT-05, KT-01, XT-02 | FR-OPS-003, NFR-HA-002 |
| Restore test: M6, then each quarter (target) | [Section 3.8.3](03-data-model.md), [Section 10.8.3](10-operations.md) | IT-27, ET-16 | NFR-DATA-002 |
| The 19 new security tests | [Section 11.14](11-security.md) | ST-01 to ST-19, in the order of Section 11.14 | Section 13.2.12 |
| HA and failover targets | [Section 10.1.1](10-operations.md) | XT-01, XT-02, XT-03, XT-07, XT-10, XT-11 (map in Section 13.2.11) | NFR-HA-001, NFR-HA-002, NFR-HA-003 |
| OpenAPI conformance run (`ee` and `strict`; 30 operations at M3, all 35 at M5) | [Section 7.11](07-api-reporting-events.md) | CT-04; CT-08 for the M1 subset; CT-05 for the extension API | FR-API-001, FR-API-002 |
| Result ingest | [Section 7.6](07-api-reporting-events.md) | IT-16, UT-13, ST-14 | FR-RPT-001, FR-RPT-003 |
| Dashboard map | Section 7.6 | UT-13, ET-08 | FR-RPT-007 |
| Event sinks | [Section 7.9](07-api-reporting-events.md) | UT-15, IT-20, IT-21, XT-09 | FR-EVT-003, FR-EVT-004, FR-EVT-005 |
| Job API | [Section 7.5](07-api-reporting-events.md) | IT-09, ST-13, KT-03 | FR-API-022, FR-EXEC-006 |
| Start checks CHK-01 to CHK-26 | [Section 9.8](09-configuration.md) | UT-01, ST-04, ST-17 | FR-CFG-001, FR-CFG-002, NFR-SEC-002 |
| RBAC map and permission matrix | [Section 8.4](08-auth-rbac-ui.md) | UT-11, IT-22, ET-09 | FR-AUTH-004, FR-AUTH-007 |
| Gateway token checks | [Section 8.5](08-auth-rbac-ui.md) | ST-05, IT-23, ET-10 | FR-UI-005 |
| CSRF | [Section 8.7](08-auth-rbac-ui.md) | ST-06, IT-23 | FR-UI-015 |
| CSP | Section 8.7 | ST-06, KT-05 | FR-UI-015 |
| Measurement cycles Z, A and B | [Section 6.10](06-depot.md) | MT-08 | NFR-RATE-001, NFR-RATE-004, NFR-RATE-005 |
| The safe K step | Section 6.10 | MT-09 | NFR-RATE-002, NFR-RATE-003 |
| Repository cache file sizes | Section 7.5, [Section 6.2](06-depot.md) | MT-12 (normal runs after the moves) | FR-DEPOT-004 |
| Effect of L3 on the first two normal runs after a move | Section 6.10 | MT-13 | FR-DEPOT-005, NFR-RATE-001 |
| Depot operations of the extension API (L1 purge, L3 roll back and delete) | [Section 7.4](07-api-reporting-events.md) | IT-13, ET-19 | FR-DEPOT-001, FR-DEPOT-011 |
| kured drain grace of 180 s | [Section 5.10.3](05-execution.md) | XT-12 | FR-EXEC-018 |
| Topology spread with `nodeTaintsPolicy: Honor` and a cordoned node | [Section 10.2](10-operations.md) | KT-02 | FR-DISP-004 |
| Fractional `maxRequestsPerSecond` | [Section 6.7](06-depot.md) | SP-19 | FR-GOV-002, NFR-RATE-003 |
| `url-join` base path under `/mc/` | [Section 6.12](06-depot.md) | SP-10, ET-14 | FR-SUB-010 |
| Containerbase and `osv-offline` on `429` | [Section 6.6](06-depot.md) | SP-09 | FR-DEPOT-009 |
| D1 to D4 for the Go `depot-http` | Section 6.6 | D1, D2, D3, D4 | Section 13.2.3 |
| V1 to V3 | Section 6.2, [Section 6.3](06-depot.md) | V1, V2, V3 | Section 13.2.3 |
| GHE.com and GHES token mint (OD-2) | [Section 4.1.3](04-discovery-scheduling.md) | UT-23, ET-18 | FR-PLAT-003 |
| `dryRun: full` pool key | [Section 12.9.3](12-h3xinfra-deployment.md) | SP-17 | FR-QUEUE-014 |
| Configuration check job and the gate `config-check` | [Section 5.16](05-execution.md), [Section 4.9](04-discovery-scheduling.md) | KT-01, KT-02, ST-07 | Section 13.2.7, Section 13.2.12 |
| Run-time CA of the job and the TLS handshake of each client | [Section 5.3](05-execution.md), [Section 11.8](11-security.md) | UT-06, KT-03, DT-01 and ET-01 (M1: the job API and the `depot-kv` client); ET-07 (M2: the `depot-http` clients); ET-14 (M5: the Merge Confidence path) | FR-OPS-016 |
| Attestation check at a deploy | [Section 11.10](11-security.md), [Section 12.2.6](12-h3xinfra-deployment.md) | DT-01, DT-09 | NFR-SEC-008 |
| Workflow change against the `ci-ok` ruleset (TM-28) | [Section 11.5](11-security.md), Section 11.7 | SP-20 | NFR-SEC-003 |
| Permission lookup with a user token | [Section 8.4](08-auth-rbac-ui.md) | SP-21 | FR-AUTH-007 |
| Lease renewal time under load (RISK-24) | [Section 3.4](03-data-model.md) | MT-07 | NFR-SCALE-001 |

Sources: ADR-038; r3 §7; P3 §10.6; ADR-009, ADR-025, ADR-026, ADR-027, ADR-031, ADR-032, ADR-033, ADR-034, ADR-035, ADR-036; ADR-039; OD-2; Section 3.3.14, Section 4.1.7, Section 4.2, Section 4.2.9, Section 4.5.10, Section 5.1, Section 11.8, Section 12.8; Section 5.3, Section 5.5, Section 5.16, Section 8.6, Section 10.9, Section 11.7, Section 11.10; design.md Part D.0, Part F; renovate/lib/config/validation-helpers/utils.ts:L36-L58; renovate/lib/util/http/rate-limits.ts:L98-L105; prototype:internal/config/config_test.go:L109-L116, L182-L183; https://docs.k3s.io/upgrades/killall (accessed 2026-11-28); Section 3.2.12, Section 3.3, Section 3.4, Section 3.7, Section 3.8.3, Section 4.1.3, Section 4.4, Section 4.5, Section 4.11, Section 5.15, Section 6.6, Section 6.7, Section 6.10, Section 6.12, Section 7.5, Section 7.6, Section 7.9, Section 7.11, Section 8.4, Section 8.5, Section 8.7, Section 9.8, Section 10.1, Section 10.5, Section 11.14, Section 12.

## 13.3 Acceptance criteria

### 13.3.1 Rules

The owner accepts a requirement at the exit of its milestone (column M of Section 13.3.4). The kind of the requirement gives the rule:

| Kind | Rule |
| --- | --- |
| `pass` | Each listed test that is due at this milestone or earlier (column M of Section 13.2) passes its condition of Section 13.2. |
| `target` | The listed tests ran, and the milestone record has the measured value. The value meets the target of [Section 1.4](01-requirements.md), or the owner accepts the measured value in the record. |
| `measure` | The listed tests ran, and the record has the value. The owner set the value that depends on it (Section 13.3.2). |
| `review` | The owner checked the items of each listed IN test and signed the record. |

More rules:

- The milestone record is the file `docs/milestones/M<n>.md` in `coderpunch/plumbline`. It has the test results, the measured values and the decisions of the owner. (Design decision.)
- Each test with the environment `go`, `pg`, `kind`, `img`, `tf` or `apps` runs again in CI at each later change. Thus, a later milestone cannot break an earlier requirement without a failed check.
- An `h3x` test runs again when a change touches its component, and at the exit of M6.
- A requirement of a later milestone can have a test of an earlier milestone. The owner accepts the requirement only at its own milestone.
- A requirement can also have a test of a later milestone (ADR-031). The owner accepts the requirement at its own milestone with the listed tests that are due then. Each requirement has one or more such tests. A later test must pass at its own milestone. If it fails there, the requirement goes back to open, and the milestone of the test cannot exit until a fix passes.
- The same rule applies to the kinds `target`, `measure` and `review`.
- A target that the measured value misses blocks the milestone exit, until the owner accepts the value or a fix meets the target.

### 13.3.2 Values that a measurement sets

| Value | Initial value | Test | Section |
| --- | --- | --- | --- |
| `limits.maxPending`; the warm-pool option | 300 s; no warm pool | T1 | [Section 5.1](05-execution.md) |
| OOM rule 8 and the second status read | 5 s | T2 | Section 5.9.3 |
| `terminationGracePeriodSeconds` | 30 s | T3 | Section 5.2.2 |
| Disk rule 7 and the device filter | `/dev/**` | T4 | Section 5.3.5 |
| The init container and PSA `restricted` | `baseline` | T5 | Section 5.8.2 |
| The egress profile `allowlist` | Off | T6 | Section 5.7.4 |
| The DAD wait of the wrapper | 10 s | T7 | Section 5.3 |
| The RuntimeClass overhead and the quota sums | `500m`, `640Mi` | T8 | [Section 12.6](12-h3xinfra-deployment.md) |
| The size classes and `pools[].jobTimeoutMinutes` | Section 5.6; 50 min in each coderpunch pool (the product default of `limits.jobTimeoutMinutes` is 30 min) | T9 | Section 5.6, Section 12.10 |
| The upload caps | 128Mi log, 16Mi report, 32Mi repository cache (`depot.state.maxBytes`) | T10, MT-12 | [Section 7.5](07-api-reporting-events.md) |
| Symlinks into `/tmp` for paths that a package manager still writes | None. No new volume. | T12 | Section 5.2 |
| The permission list; the second token for presets | Section 5.5.2 | T13 | Section 5.5 |
| `depot.kv.jobCommands` | None | V1 | [Section 6.3](06-depot.md) |
| The fail-open rule for `depot-kv` | Section 6.9 | V2 | Section 6.9 |
| `depot-kv` `maxmemory`; the `depot-http` volume and store sizes | 1gb; 20Gi and 16Gi | MT-08, D2 | Section 6.2, Section 6.6 |
| The acceptance ratio ρ of `NFR-RATE-001` | 0.5 (initial): a warm run makes at most half of the upstream requests of a cold run. The owner tunes it after MT-08 (P1 §8.3 G7). | MT-08 | Section 6.10 |
| A Docker Hub credential | None | MT-08 (a `429` answer) | Section 12.9.6 |
| The GHCR token in the VM | Present | SP-03 | Section 12.9.6 |
| The rule against a workflow change that makes `ci-ok` pass | The ruleset with the code owner review and the `CODEOWNERS` file of Section 12.8 (ADR-034). SP-20 confirms the control. | SP-20 | [Section 11.5](11-security.md) |
| The permission lookup method of the GitHub RBAC | Section 8.4 | SP-21 | [Section 8.4](08-auth-rbac-ui.md) |
| The caps: cluster, node, tenant, start rate | 6, 2, 2, 2 for each minute (Q16) | T8, T9, MT-09 | Section 5.12.2 |
| The Go module mirror of Phase 1b | Not built | SP-04 | Section 6.11 |
| Fractional `maxRequestsPerSecond` values | Integers only | SP-19 | Section 6.7 |
| The OSV URL rewrite | None | SP-05 | Section 6.6, Section 6.8 |
| The cron parser and the forms it accepts | `netresearch/go-cron` v0.19.0 (candidate) | CT-02 | [Section 4.4](04-discovery-scheduling.md) |
| The OpenAPI validator library | None | SP-15 | [Section 7.11](07-api-reporting-events.md) |
| The resources of the control-plane Pods | Section 12.2.8, Section 12.4.2 | M1 pilot metrics, MT-10 | Section 12.4.2 |

The owner records each value, with the date and the test run, in the milestone record. A changed value goes into the Plumbline configuration or into the Terraform layer through a normal pull request.

### 13.3.3 Coverage proof

The script `coverage.py` checks this section against the requirements file and Section 11.14. Its durable copy is `evidence/2026-11-28-plumbline-design/tools/coverage.py` in the `h3xinfra-private` checkout of the owner. Git ignores this directory, as the other design evidence ([README](README.md)). Run it with `python3 -I evidence/2026-11-28-plumbline-design/tools/coverage.py`. It reads the files as text. It makes these checks:

1. Each FR and NFR ID of Section 1.3 and Section 1.4 is in the column Requirements of one or more catalogue rows.
2. Each requirement ID in this section exists in Section 1.
3. Each requirement has a test at the level that its column Verification names. The level rule of Section 13.1.1 applies. A named test (for example T13) must be in the list of the requirement.
4. Each test ID in the matrix of Section 13.3.4 exists in the catalogue. The matrix and the catalogue give the same tests for each requirement.
5. The catalogue has each of T1 to T14, V1 to V3 and D1 to D4, and no test ID two times.
6. Each test ID in the index of Section 13.2.15 exists in the catalogue.
7. ST-01 to ST-19 are the "New" rows of the table of [Section 11.14](11-security.md), with the same names and in the same order.

The repository has the structure check `tools/spec_check.py` (ADR-028). Run it with `python3 tools/spec_check.py` from the repository root. It checks the headings, the section references, the links, the ID families, the "Sources:" lines and the parity counts. For this section, it makes three checks. Each FR and NFR of Section 1 has a mention here. No file cites a requirement that does not exist. Each cited test ID has a row here. Thus, it does the work of checks 2 and 6 and a part of check 1. It does not do checks 3, 4, 5 and 7.

The repository has `tools/coverage.py` (Section 13.4.2). It makes the checks that `tools/spec_check.py` does not do: checks 1, 3, 4, 5 and 7, and check 8 below. Run it with `python3 -I tools/coverage.py` from the repository root. The CI job `spec` runs it and its tests `tools/coverage_test.py` at each change.

These scripts ran on 2026-11-28 and 2026-11-30:

- `coverage.py` ran last before the review changes, after the addition of the tests MT-13, XT-12 and ET-19. It gave 196 tests, 74 test IDs in the index and 0 failed checks.
- The review changes (ADR-031) then added SP-20 and SP-21, moved tests and requirements between milestones and added eight test IDs to the index. `coverage.py` did not run after these changes.
- `tools/spec_check.py` ran after the review changes.
- A separate count, not `coverage.py`, gave the values below for checks 1, 2, 4, 5, 6, 7 and 8 after the review changes. Check 3 has no new run. The line for it keeps the result of the last `coverage.py` run.
- `tools/coverage.py` ran on 2026-11-30, after the M1 changes of 2026-11-29 and 2026-11-30. It gave 324 of 324 for checks 1, 3, 4 and 8, the kept IDs present, 19 security tests equal to ST-01 to ST-19 in order, and 0 failed checks.

```text
requirements in Section 1: 324 (260 FR, 64 NFR)
tests in the catalogue: 198
requirements with one or more tests: 324 of 324
requirements with a test at their verification level: 324 of 324
requirements in the matrix, equal to the catalogue: 324 of 324
tests per requirement: minimum 1, maximum 6
kept IDs T1 to T14, V1 to V3, D1 to D4: present
test IDs in the index of Section 13.2.15: 82, all in the catalogue: yes
new security tests of Section 11.14: 19, equal to ST-01 to ST-19 in order: yes
failed checks: 0
```

ADR-031 adds check 8 to `tools/coverage.py`: each requirement has one or more listed tests that are due at its milestone or earlier. The separate count of 2026-11-28 gave 324 of 324.

### 13.3.4 Requirement matrix

Each row gives the milestone of the requirement, its kind (Section 13.3.1) and its tests.

#### `FR-PLAT`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-PLAT-001 | M1 | pass | UT-20, UT-23, IT-02, CT-01 |
| FR-PLAT-002 | M1 | pass | ET-01 |
| FR-PLAT-003 | M7 | pass | UT-23, CT-01, ET-17, ET-18 |
| FR-PLAT-004 | M1 | pass | UT-01 |
| FR-PLAT-005 | M1 | pass | IT-02, DT-04 |
| FR-PLAT-006 | M1 | pass | T13, ET-01, IN-03 |
| FR-PLAT-007 | M1 | pass | UT-20 |
| FR-PLAT-008 | M7 | pass | UT-06, ET-17 |
| FR-PLAT-009 | M7 | pass | IT-26 |
| FR-PLAT-010 | M1 | pass | UT-20 |
| FR-PLAT-011 | M1 | pass | UT-06, IT-02 |
| FR-PLAT-012 | M7 | pass | ET-17 |

#### `FR-DISC`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-DISC-001 | M1 | pass | IT-02 |
| FR-DISC-002 | M1 | pass | UT-02 |
| FR-DISC-003 | M1 | pass | IT-05 |
| FR-DISC-004 | M1 | pass | UT-01, IT-02 |
| FR-DISC-005 | M1 | pass | CT-03 |
| FR-DISC-006 | M1 | pass | UT-01 |
| FR-DISC-007 | M1 | pass | IT-02 |
| FR-DISC-008 | M1 | pass | SP-02, UT-04 |

#### `FR-SCHED`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-SCHED-001 | M1 | pass | UT-02 |
| FR-SCHED-002 | M1 | pass | UT-02 |
| FR-SCHED-003 | M1 | pass | UT-02 |
| FR-SCHED-004 | M1 | pass | UT-02, CT-02 |
| FR-SCHED-005 | M1 | pass | UT-02, CT-02 |
| FR-SCHED-006 | M1 | pass | IT-06 |
| FR-SCHED-007 | M1 | pass | CT-04, CT-08 |
| FR-SCHED-008 | M1 | pass | IT-06, XT-01 |
| FR-SCHED-009 | M1 | pass | UT-04, CT-04 |
| FR-SCHED-010 | M1 | pass | UT-03 |
| FR-SCHED-011 | M1 | pass | UT-03 |
| FR-SCHED-012 | M1 | pass | IT-06, ET-03 |

#### `FR-HOOK`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-HOOK-001 | M1 | pass | IT-07, ET-01, ST-03, DT-05 |
| FR-HOOK-002 | M1 | pass | UT-05, ST-01, ST-02 |
| FR-HOOK-003 | M1 | pass | UT-05, ST-01 |
| FR-HOOK-004 | M1 | pass | UT-04, IT-07 |
| FR-HOOK-005 | M1 | pass | UT-04, IT-07, ET-03 |
| FR-HOOK-006 | M1 | pass | UT-04 |
| FR-HOOK-007 | M1 | pass | UT-04 |
| FR-HOOK-008 | M1 | pass | UT-04 |
| FR-HOOK-009 | M1 | pass | UT-04 |
| FR-HOOK-010 | M1 | pass | IT-07, DT-08 |
| FR-HOOK-011 | M1 | pass | IT-07 |
| FR-HOOK-012 | M1 | pass | IT-08 |
| FR-HOOK-013 | M1 | pass | SP-01, UT-04 |

#### `FR-QUEUE`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-QUEUE-001 | M1 | pass | IT-04 |
| FR-QUEUE-002 | M1 | pass | IT-04 |
| FR-QUEUE-003 | M1 | pass | IT-04, CT-04, CT-08 |
| FR-QUEUE-004 | M1 | pass | IT-04, CT-04, CT-08 |
| FR-QUEUE-005 | M1 | pass | IT-04 |
| FR-QUEUE-006 | M1 | pass | UT-03, IT-04 |
| FR-QUEUE-007 | M3 | pass | IT-04 |
| FR-QUEUE-008 | M3 | pass | CT-04 |
| FR-QUEUE-009 | M3 | pass | CT-04 |
| FR-QUEUE-010 | M1 | pass | SP-16, UT-03, IT-04 |
| FR-QUEUE-011 | M3 | pass | CT-04, ST-19 |
| FR-QUEUE-012 | M3 | pass | CT-04 |
| FR-QUEUE-013 | M3 | pass | SP-16, CT-04 |
| FR-QUEUE-014 | M1 | pass | SP-17, KT-02 |
| FR-QUEUE-015 | M1 | pass | KT-02, DT-08 |

#### `FR-DISP`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-DISP-001 | M1 | pass | IT-04, IT-05 |
| FR-DISP-002 | M1 | pass | KT-02 |
| FR-DISP-003 | M1 | pass | UT-03, IT-04 |
| FR-DISP-004 | M1 | pass | KT-02 |
| FR-DISP-005 | M1 | pass | KT-02, ET-05, XT-06 |
| FR-DISP-006 | M1 | pass | UT-08 |
| FR-DISP-007 | M1 | pass | KT-02 |

#### `FR-EXEC`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-EXEC-001 | M1 | pass | SP-18, KT-01, ET-01, DT-03 |
| FR-EXEC-002 | M1 | pass | SP-08, KT-01, XT-02 |
| FR-EXEC-003 | M1 | pass | KT-01, ET-01 |
| FR-EXEC-004 | M1 | pass | KT-01 |
| FR-EXEC-005 | M1 | pass | IT-09 |
| FR-EXEC-006 | M1 | pass | IT-09, ST-13 |
| FR-EXEC-007 | M1 | pass | T13, IT-02 |
| FR-EXEC-008 | M1 | pass | T14, IT-02, ET-04, XT-06, XT-12 |
| FR-EXEC-009 | M1 | pass | IT-10 |
| FR-EXEC-010 | M1 | pass | DT-01 |
| FR-EXEC-011 | M1 | pass | UT-08, CT-07, DT-01, DT-02 |
| FR-EXEC-012 | M1 | pass | T8, KT-01 |
| FR-EXEC-013 | M1 | pass | T7, SP-07, KT-03 |
| FR-EXEC-014 | M1 | pass | KT-03 |
| FR-EXEC-015 | M2 | pass | T3, T9, UT-01, ST-07 |
| FR-EXEC-016 | M1 | pass | KT-01 |
| FR-EXEC-017 | M1 | pass | T3, KT-03, XT-12 |
| FR-EXEC-018 | M6 | pass | KT-01, XT-02, XT-05, XT-12 |
| FR-EXEC-019 | M1 | pass | IT-04, KT-01, XT-05, XT-06, DT-08 |
| FR-EXEC-020 | M1 | pass | T2, T3, T4, UT-07, KT-01 |
| FR-EXEC-021 | M1 | pass | UT-07, CT-04 |
| FR-EXEC-022 | M1 | pass | T12, ST-07 |
| FR-EXEC-023 | M1 | pass | UT-06 |
| FR-EXEC-024 | M1 | pass | T10, IT-09 |
| FR-EXEC-025 | M1 | pass | UT-09, KT-04, ST-16 |
| FR-EXEC-026 | M1 | pass | KT-01, CT-05, ET-04 |

#### `FR-JOBCFG`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-JOBCFG-001 | M1 | pass | UT-06, CT-07 |
| FR-JOBCFG-002 | M1 | pass | UT-06 |
| FR-JOBCFG-003 | M1 | pass | UT-01, CT-07, ST-19 |
| FR-JOBCFG-004 | M1 | pass | UT-06 |
| FR-JOBCFG-005 | M1 | pass | IT-11 |
| FR-JOBCFG-006 | M1 | pass | IT-11 |
| FR-JOBCFG-007 | M1 | pass | T13, ET-06 |
| FR-JOBCFG-008 | M4 | pass | UT-01, ST-17 |
| FR-JOBCFG-009 | M1 | pass | SP-03, UT-06, IT-11, ET-02 |
| FR-JOBCFG-010 | M1 | pass | UT-06 |
| FR-JOBCFG-011 | M1 | pass | T13, ET-06 |

#### `FR-DEPOT`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-DEPOT-001 | M2 | pass | V2, IT-12, ET-07, ET-19 |
| FR-DEPOT-002 | M2 | pass | V1, IT-12 |
| FR-DEPOT-003 | M2 | pass | V3, IT-12 |
| FR-DEPOT-004 | M2 | pass | IT-09, ET-07, MT-12, MT-13 |
| FR-DEPOT-005 | M2 | pass | IT-09, KT-03, MT-13 |
| FR-DEPOT-006 | M2 | pass | D1, D2, SP-04, UT-16 |
| FR-DEPOT-007 | M2 | pass | D1, UT-16, ST-12 |
| FR-DEPOT-008 | M2 | pass | D4, UT-16 |
| FR-DEPOT-009 | M2 | pass | D3, SP-09, UT-16 |
| FR-DEPOT-010 | M2 | pass | UT-16 |
| FR-DEPOT-011 | M2 | pass | IT-13 |
| FR-DEPOT-012 | M2 | pass | KT-06, XT-07 |
| FR-DEPOT-013 | M2 | pass | IT-13, MT-08 |
| FR-DEPOT-014 | M2 | pass | UT-06 |

#### `FR-GOV`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-GOV-001 | M2 | pass | UT-06 |
| FR-GOV-002 | M2 | pass | SP-19, UT-06 |
| FR-GOV-003 | M2 | pass | IT-14 |
| FR-GOV-004 | M2 | pass | IT-14 |
| FR-GOV-005 | M2 | pass | IT-14 |
| FR-GOV-006 | M2 | pass | IT-14, KT-06, XT-08 |
| FR-GOV-007 | M2 | pass | IT-14 |

#### `FR-API`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-API-001 | M5 | pass | CT-04 |
| FR-API-002 | M3 | pass | SP-15, CT-04 |
| FR-API-003 | M1 | pass | UT-01 |
| FR-API-004 | M1 | pass | CT-04, CT-08 |
| FR-API-005 | M1 | pass | UT-10, CT-04 |
| FR-API-006 | M1 | pass | UT-10, CT-04 |
| FR-API-007 | M1 | pass | UT-10, CT-04 |
| FR-API-008 | M1 | pass | UT-10 |
| FR-API-009 | M3 | review | IN-04 |
| FR-API-010 | M1 | pass | UT-10, CT-04 |
| FR-API-011 | M3 | pass | UT-10, CT-04 |
| FR-API-012 | M3 | pass | UT-10, CT-04 |
| FR-API-013 | M1 | pass | CT-04, CT-08 |
| FR-API-014 | M1 | pass | CT-04, CT-08 |
| FR-API-015 | M3 | pass | CT-04 |
| FR-API-016 | M3 | pass | CT-04 |
| FR-API-017 | M3 | pass | CT-04 |
| FR-API-018 | M3 | pass | CT-04 |
| FR-API-019 | M1 | pass | IT-15, CT-08 |
| FR-API-020 | M3 | pass | CT-05 |
| FR-API-021 | M1 | pass | ST-10, DT-06 |
| FR-API-022 | M1 | pass | IT-09, ST-13 |
| FR-API-023 | M1 | pass | UT-19, IT-15 |

#### `FR-RPT`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-RPT-001 | M3 | pass | SP-12, IT-16, CT-07, ST-14 |
| FR-RPT-002 | M3 | pass | UT-13 |
| FR-RPT-003 | M3 | pass | IT-16 |
| FR-RPT-004 | M3 | pass | UT-13, CT-04 |
| FR-RPT-005 | M3 | pass | CT-04 |
| FR-RPT-006 | M3 | pass | IT-16, CT-04 |
| FR-RPT-007 | M3 | pass | UT-13, ET-08 |
| FR-RPT-008 | M3 | pass | CT-04 |
| FR-RPT-009 | M3 | pass | CT-04 |
| FR-RPT-010 | M3 | pass | UT-13 |
| FR-RPT-011 | M3 | pass | UT-13, CT-04 |
| FR-RPT-012 | M3 | pass | UT-13 |
| FR-RPT-013 | M1 | pass | CT-04, CT-08 |
| FR-RPT-014 | M3 | pass | IT-17 |
| FR-RPT-015 | M1 | pass | UT-01, IT-17 |
| FR-RPT-016 | M3 | pass | IT-10, IT-17 |
| FR-RPT-017 | M1 | pass | IT-18 |

#### `FR-PKG`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-PKG-001 | M5 | pass | IT-19 |
| FR-PKG-002 | M5 | pass | IT-19 |
| FR-PKG-003 | M5 | pass | CT-06 |
| FR-PKG-004 | M5 | pass | CT-06 |
| FR-PKG-005 | M5 | pass | UT-14, CT-06 |
| FR-PKG-006 | M5 | pass | UT-14, CT-06 |
| FR-PKG-007 | M5 | pass | IT-19, CT-04 |
| FR-PKG-008 | M5 | review | IN-04 |

#### `FR-EVT`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-EVT-001 | M5 | pass | IT-20 |
| FR-EVT-002 | M5 | pass | IT-20 |
| FR-EVT-003 | M5 | pass | UT-15, IT-21 |
| FR-EVT-004 | M5 | pass | IT-20, IT-21, XT-09 |
| FR-EVT-005 | M5 | pass | IT-21 |
| FR-EVT-006 | M5 | pass | UT-15 |
| FR-EVT-007 | M5 | pass | UT-15, IT-20 |
| FR-EVT-008 | M5 | pass | ST-10, DT-06 |
| FR-EVT-009 | M5 | pass | UT-01, UT-15 |

#### `FR-AUTH`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-AUTH-001 | M1 | pass | UT-12, ST-04 |
| FR-AUTH-002 | M1 | pass | UT-12, CT-04 |
| FR-AUTH-003 | M3 | pass | IT-22 |
| FR-AUTH-004 | M3 | pass | UT-11, IT-22 |
| FR-AUTH-005 | M7 | pass | IT-22, IT-26, ET-09, ET-17 |
| FR-AUTH-006 | M3 | pass | UT-11 |
| FR-AUTH-007 | M3 | pass | SP-13, SP-21, UT-11 |
| FR-AUTH-008 | M7 | pass | UT-11, IT-26 |
| FR-AUTH-009 | M3 | pass | IT-22, ET-09 |
| FR-AUTH-010 | M3 | pass | UT-11 |
| FR-AUTH-011 | M3 | pass | UT-11, CT-04 |
| FR-AUTH-012 | M3 | pass | UT-01, DT-04 |
| FR-AUTH-013 | M3 | pass | UT-12, IT-22 |

#### `FR-UI`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-UI-001 | M4 | pass | IT-23, DT-04 |
| FR-UI-002 | M4 | pass | IT-23 |
| FR-UI-003 | M4 | pass | ET-10 |
| FR-UI-004 | M4 | pass | IT-23, ST-06 |
| FR-UI-005 | M4 | pass | IT-23, ET-10, ST-05 |
| FR-UI-006 | M4 | pass | IT-23, ET-10 |
| FR-UI-007 | M4 | pass | KT-05 |
| FR-UI-008 | M4 | pass | KT-05 |
| FR-UI-009 | M4 | pass | KT-05 |
| FR-UI-010 | M4 | pass | KT-05 |
| FR-UI-011 | M4 | pass | KT-05 |
| FR-UI-012 | M4 | pass | KT-05 |
| FR-UI-013 | M4 | pass | UT-01 |
| FR-UI-014 | M4 | pass | UT-19, IT-15 |
| FR-UI-015 | M4 | pass | KT-05, ST-06 |

#### `FR-CFG`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-CFG-001 | M1 | pass | UT-01 |
| FR-CFG-002 | M1 | pass | UT-01 |
| FR-CFG-003 | M1 | pass | UT-01 |
| FR-CFG-004 | M1 | pass | UT-01 |
| FR-CFG-005 | M1 | pass | UT-01 |
| FR-CFG-006 | M1 | pass | ET-11, DT-04, DT-09 |
| FR-CFG-007 | M1 | pass | UT-01 |
| FR-CFG-008 | M1 | pass | UT-01 |

#### `FR-OPS`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-OPS-001 | M1 | pass | IT-05, XT-01, XT-10, XT-11 |
| FR-OPS-002 | M1 | pass | IT-05 |
| FR-OPS-003 | M1 | pass | IT-05 |
| FR-OPS-004 | M1 | pass | XT-10, ST-03, DT-05 |
| FR-OPS-005 | M7 | pass | IT-03, ET-17 |
| FR-OPS-006 | M1 | pass | IT-01 |
| FR-OPS-007 | M1 | pass | KT-01 |
| FR-OPS-008 | M1 | review | IN-01 |
| FR-OPS-009 | M1 | pass | UT-09 |
| FR-OPS-010 | M1 | pass | IT-15, DT-04 |
| FR-OPS-011 | M1 | pass | UT-21, DT-08 |
| FR-OPS-012 | M2 | pass | T8, T9, KT-01 |
| FR-OPS-013 | M4 | pass | UT-22 |
| FR-OPS-014 | M4 | pass | UT-22 |
| FR-OPS-015 | M4 | pass | UT-22, ST-17 |
| FR-OPS-016 | M1 | pass | IT-09, ET-01, DT-01 |
| FR-OPS-017 | M4 | pass | UT-22, IT-23 |
| FR-OPS-018 | M6 | review | IN-02 |
| FR-OPS-019 | M1 | pass | ST-07, DT-04 |
| FR-OPS-020 | M1 | pass | DT-01 |
| FR-OPS-021 | M1 | pass | DT-04 |
| FR-OPS-022 | M1 | pass | DT-04, DT-05 |
| FR-OPS-023 | M1 | review | IN-05 |
| FR-OPS-024 | M1 | review | IN-05 |
| FR-OPS-025 | M1 | pass | IT-01, ET-11 |
| FR-OPS-026 | M2 | pass | ET-12, DT-11, IN-17 |

#### `FR-SUB`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| FR-SUB-001 | M5 | pass | SP-05, UT-18, IT-24 |
| FR-SUB-002 | M5 | pass | IT-24, ET-13, MT-11 |
| FR-SUB-003 | M5 | pass | SP-11, UT-06, ET-13 |
| FR-SUB-004 | M5 | pass | UT-18 |
| FR-SUB-005 | M5 | pass | UT-01, UT-18 |
| FR-SUB-006 | M5 | pass | UT-02 |
| FR-SUB-007 | M5 | pass | UT-04, IT-24 |
| FR-SUB-008 | M5 | pass | UT-17, IT-25, ST-18 |
| FR-SUB-009 | M5 | pass | UT-17, IT-25, ST-18 |
| FR-SUB-010 | M5 | pass | SP-10, UT-06, IT-25, ET-14 |
| FR-SUB-011 | M5 | pass | UT-17, IT-25 |
| FR-SUB-012 | M5 | pass | UT-17, IT-25 |
| FR-SUB-013 | M5 | pass | UT-01 |
| FR-SUB-014 | M5 | pass | ET-14 |
| FR-SUB-015 | M5 | review | IN-15 |
| FR-SUB-016 | M5 | pass | UT-06 |

#### `NFR-SEC`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-SEC-001 | M1 | pass | ST-14, ST-15, DT-04 |
| NFR-SEC-002 | M1 | pass | UT-01, ST-04 |
| NFR-SEC-003 | M2 | pass | T13, T14, V1, SP-20, IT-09, IT-12 |
| NFR-SEC-004 | M4 | pass | IT-23, DT-04 |
| NFR-SEC-005 | M1 | pass | IT-07, ST-08, ST-09 |
| NFR-SEC-006 | M5 | pass | IT-10, ST-18, DT-04 |
| NFR-SEC-007 | M1 | pass | UT-09, IT-10, ST-16 |
| NFR-SEC-008 | M1 | pass | ST-07, DT-01 |
| NFR-SEC-009 | M1 | pass | ET-05, DT-09 |

#### `NFR-ISO`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-ISO-001 | M1 | pass | ET-01, ST-07, DT-03 |
| NFR-ISO-002 | M1 | pass | KT-01 |
| NFR-ISO-003 | M1 | pass | T6, ST-10, DT-06 |
| NFR-ISO-004 | M1 | pass | T5, ST-07, DT-03 |
| NFR-ISO-005 | M2 | pass | V1, V3, IT-12, ST-11 |

#### `NFR-RATE`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-RATE-001 | M2 | measure | MT-08, MT-13 |
| NFR-RATE-002 | M2 | pass | SP-06, MT-09 |
| NFR-RATE-003 | M2 | pass | SP-19, MT-09 |
| NFR-RATE-004 | M2 | pass | T11, D1, SP-05, ET-07, MT-08 |
| NFR-RATE-005 | M2 | measure | MT-08 |

#### `NFR-HA`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-HA-001 | M6 | target | KT-07, XT-01, XT-11 |
| NFR-HA-002 | M6 | pass | KT-07, XT-02 |
| NFR-HA-003 | M6 | pass | KT-07, XT-03, XT-04 |
| NFR-HA-004 | M1 | pass | KT-01 |
| NFR-HA-005 | M1 | pass | DT-04, DT-05, IN-17 |

#### `NFR-PERF`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-PERF-001 | M2 | target | MT-01 |
| NFR-PERF-002 | M2 | target | MT-02 |
| NFR-PERF-003 | M2 | target | MT-03 |
| NFR-PERF-004 | M0 | measure | T1 |
| NFR-PERF-005 | M6 | target | MT-04 |
| NFR-PERF-006 | M6 | target | MT-05 |
| NFR-PERF-007 | M6 | target | MT-06 |

#### `NFR-SCALE`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-SCALE-001 | M6 | target | MT-07 |
| NFR-SCALE-002 | M1 | pass | KT-01, MT-07 |
| NFR-SCALE-003 | M1 | pass | KT-02, ET-05 |
| NFR-SCALE-004 | M2 | measure | T8, T9, SP-14, UT-01, MT-09, MT-10 |

#### `NFR-OPS`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-OPS-001 | M1 | review | IN-01 |
| NFR-OPS-002 | M1 | review | IN-06 |
| NFR-OPS-003 | M1 | review | IN-07 |
| NFR-OPS-004 | M1 | pass | ST-08, IN-08 |
| NFR-OPS-005 | M6 | review | IN-02 |

#### `NFR-GITOPS`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-GITOPS-001 | M3 | pass | CT-04, IN-09 |
| NFR-GITOPS-002 | M1 | pass | DT-05, DT-07 |
| NFR-GITOPS-003 | M1 | pass | DT-09, IN-17 |
| NFR-GITOPS-004 | M1 | pass | DT-05, DT-09, IN-17 |

#### `NFR-DATA`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-DATA-001 | M2 | pass | IT-27, ET-15, DT-10 |
| NFR-DATA-002 | M6 | pass | IT-27, ET-16 |
| NFR-DATA-003 | M1 | pass | IT-01, IN-16 |
| NFR-DATA-004 | M2 | pass | V2, KT-06, XT-07, XT-08 |
| NFR-DATA-005 | M1 | pass | IT-18 |

#### `NFR-OBS`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-OBS-001 | M1 | pass | UT-21, IT-15 |
| NFR-OBS-002 | M1 | pass | UT-09, ET-01 |
| NFR-OBS-003 | M2 | pass | DT-08 |
| NFR-OBS-004 | M2 | pass | IT-13, MT-08 |

#### `NFR-BRAND`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-BRAND-001 | M1 | review | IN-10 |
| NFR-BRAND-002 | M1 | review | IN-03, IN-10 |
| NFR-BRAND-003 | M1 | pass | UT-21, CT-04, IN-10 |

#### `NFR-LIC`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-LIC-001 | M1 | review | IN-11 |
| NFR-LIC-002 | M1 | review | IN-11 |
| NFR-LIC-003 | M1 | review | IN-11 |
| NFR-LIC-004 | M1 | review | IN-11 |
| NFR-LIC-005 | M1 | pass | DT-01, IN-11 |

#### `NFR-DOC`

| Requirement | M | Kind | Tests |
| --- | --- | --- | --- |
| NFR-DOC-001 | M6 | review | IN-12 |
| NFR-DOC-002 | M6 | review | IN-13 |
| NFR-DOC-003 | M6 | review | IN-14 |

Sources: P1 §8.3 (G7); design.md Part E.1; owner-decisions.md (Q16); ADR-028, ADR-031; Section 1.3, Section 1.4, Section 4.4, Section 5.1 to Section 5.12, Section 6.2 to Section 6.11, Section 7.5, Section 7.11, Section 11.14, Section 12.6, Section 12.9, Section 12.10; script `evidence/2026-11-28-plumbline-design/tools/coverage.py` (the durable copy of `scratchpad/plumbline/reconcile/F5/coverage.py`, which adds checks 6 and 7 to `scratchpad/plumbline/write/deployment-testing/coverage.py`).

## 13.4 Milestones M0 to M7

### 13.4.1 Overview

The scope and the estimates come from design.md Part D.0, which takes them from P2 §12. Since then, two owner decisions changed the scope:

- OD-1 makes the prototype the main code source. It confirms the reuse that the estimates of P1 §12 assume.
- OD-4 replaces the Merge Confidence substitute with a pass-through in M5.

No source gives a new estimate for these changes. Thus, the table keeps the values of Part D.0.

| M | Goal | Requirements accepted | Tests first due | Estimate (person-weeks) | Cumulative |
| --- | --- | --- | --- | --- | --- |
| M0 | Measurements and spikes | 1 | 26 | 2 (1.5 to 3) | 2 |
| M1 | Core run path for GitHub.com; pilot on one repository | 168 | 76 | 8 (7 to 10) | 10 |
| M2 | Depot and rate governance; cut-over of the 8 repositories | 39 | 32 | 5 (4 to 6) | 15 |
| M3 | EE API completion, RBAC, reports | 39 | 14 | 6 (5 to 7) | 21 |
| M4 | Web UI and the TLS options | 21 | 6 | 5 (4 to 6) | 26 |
| M5 | Package index, GraphQL, events, OSV `remediate`, Merge Confidence pass-through | 35 | 18 | 7.5 (6 to 9) | 33.5 |
| M6 | Hardening | 14 | 22 | 3.5 (3 to 4) | 37 |
| M7 | Other EE platforms; GHE.com and GHES acceptance (OD-2) | 7 | 4 | 7 (6 to 8) | 44 |
| | **Total** | **324** | **198** | **44 (36.5 to 53)** | |

The columns have these meanings (ADR-031):

- "Requirements accepted" counts the requirements with this milestone in column M of Section 13.3.4. The owner accepts each one with its tests that are due at this milestone or earlier (Section 13.3.1).
- 37 of the 324 requirements also list a test of a later milestone: 31 of M1, 4 of M2, 1 of M3 and 1 of M5. Their acceptance stays open to that test. If the test fails at its own milestone, the requirement goes back to open.
- "Tests first due" counts the tests with this milestone in column M of Section 13.2.

ADR-031 moved requirements and tests between the milestones. No source gives a new estimate for these moves. Thus, the estimates do not change. The TLS options moved from M6 to M4 without a change of the two estimates. (Inference: this work is small.)

The cut-over comes after M0 to M2, at approximately 15 person-weeks (Estimate). M0, M1 and M2 come in this order. M3 must come before M4, because the UI shows the RBAC view. M5 needs M3. Parts of M6 can come after each milestone (P2 §12). M7 needs M3, because it adds the Bitbucket RBAC.

These rules apply to the exit of each milestone:

1. Each test of the milestone passes. Each CI test of an earlier milestone passes.
2. The owner accepted each requirement of the milestone (Section 13.3).
3. The owner deployed the deliverables and signed the milestone record.

The full lists of tests and requirements are in Section 13.2 (column M) and Section 13.3.4.

### 13.4.2 M0: measurements and spikes

Deliverables:

- The private repository `coderpunch/plumbline` with the MIT license, `THIRD_PARTY_NOTICES.md` and CI (Q11, Q12, ADR-018). The owner adds it to the runner group `h3xinfra` ([Section 12.8.4](12-h3xinfra-deployment.md)).
- The build inputs in the repository (ADR-028):
  - The vendored Mend files in `third_party/mend/`, from `renovate-ce-ee` at `e0b0aba1cf7c`: `openapi-enterprise.yaml`, `packages.graphql`, `repository-packages.graphql`, `package-api.md`, `events.md`, the MIT `LICENSE` and the file `SOURCE` with the commit and the SHA-256 of each file. The generators and the conformance tests read only these copies ([Section 7.11](07-api-reporting-events.md)). The files are in the repository since Draft 0.2. M0 checks their SHA-256 values against `SOURCE`.
  - The script `tools/coverage.py`, with the checks of Section 13.3.3 that `tools/spec_check.py` does not do. The style checker `ste_check.py` and `STYLE.md` stay in the `h3xinfra` repository. The product repository links to them and has no copy. IN-12 uses the checker from there.
  - The port needs the prototype checkout of the owner at `9a1b608` as an input ([Section 2.8](02-architecture.md)).
- The port of `internal/ghapp`, `internal/httpx` and `internal/dbtest` (OD-1). A small tool mints a token for one repository for T13, T14 and SP-20.
- The comparison of the package-file pattern table and of list D of [Section 4.5](04-discovery-scheduling.md) with the prototype and the mogenius code. An ADR records each difference (ADR-028).
- The stub job image and the first job image. The job image has no CA of a deployment, so its build needs no CA ([Section 11.8](11-security.md), ADR-027). The stub job API of T3 (Section 13.1.3).
- The GitHub App `coderpunch-plumbline`, installed only on the sandbox repositories (Section 12.8.2). Before this step, the owner confirms or changes the placeholder names of [Section 12](12-h3xinfra-deployment.md).
- Layer `35-plumbline` with `spike_enabled = true` and only the namespace `plumbline-spike`.
- The cron conformance list, the OpenAPI harness and the choice of the validator (CT-02, SP-15).

Exit criteria:

- T1 to T8, T10, T12 to T14, V1 to V3 and the SP tests of M0 ran. The record has their values (Section 13.3.2).
- The owner decided the questions that these tests answer:
  - The warm pool (T1).
  - PSA `restricted` (T5).
  - The `allowlist` profile (T6).
  - The GHCR token in the VM (SP-03).
  - The Go module mirror (SP-04).
  - The preset token of `tenants[].presetRepositories` (T13, with the fallback of Section 13.2.2).
  - The ruleset with the code owner review for the workflow files: SP-20 confirmed it, or a new ADR decided ([Section 11.5](11-security.md)).
- `NFR-PERF-004` has its target from T1. If the owner does not accept the start time, the warm pool needs a new ADR and a design task before the M1 exit (Section 13.2.2).

Estimate: 2 person-weeks (1.5 to 3).

### 13.4.3 M1: core run path and pilot

Deliverables (design.md Part D.0, with the ports of OD-1):

- The configuration loader and its schema; the PostgreSQL schema and the migrations; the leader lease and the fire records; App Sync.
- The queue with the enqueue, the follow-up, the debounce and the claim (the queue SQL of the prototype); HOT, COLD, CAPPED and ALL.
- The webhook intake and the event map (the webhook map of the prototype); the dispatcher with its caps. The inbox map has the suspect push rule with the counter `plumbline_suspect_push_total` and the alert `PlumblineSuspectPush` ([Section 11.5](11-security.md), ADR-034).
- The token mint and revoke; the job image and the wrapper; the Pod and Secret life, the adoption and the cancel.
- The configuration check job and the gate `config-check` ([Section 5.16](05-execution.md), ADR-025).
- The job API with all paths of [Section 7.5](07-api-reporting-events.md); the status map; the logs (stores `postgres` and `filesystem`); the live capture. IT-17 tests the `filesystem` store with the `s3` store in M3, under the rule of Section 13.3.1.
- The code of the repository cache paths `GET` and `PUT /job/v1/repo-cache` and of the cache restore and upload in the wrapper. The CI tests IT-09 and KT-03 check this code in M1. On h3xinfra, the M1 file sets `depot.state.enabled: false` ([Section 12.10](12-h3xinfra-deployment.md)). Thus, the jobs of M1 run without a stored repository cache. M2 turns `depot-state` on (Section 13.4.4).
- The minimal System API: status, sync, job add and queue, tasks, logs. The metrics of all roles.
- The extension operations that [Section 7.4](07-api-reporting-events.md) gives to M1: the OpenAPI file, the job detail and the cancel. The contract file `api/plumbline-v1.yaml` starts in M1 and grows with each operation. The extension API comes operation by operation: the cancel and the job detail in M1, the depot operations in M2, the live log stream in M4 and the other operations in M3 (ADR-031).
- The two charts `plumbline` and `plumbline-job-namespace` ([Section 10.9](10-operations.md), ADR-027).
- Layer `32-gitops` changes, layer `35-plumbline` without the depot, `apps/plumbline` with `depotKv` and `depotHttp` off, and the admission policy from the chart `plumbline-job-namespace`.
- The pilot: `warren` moves (Section 12.9.4).

Owner deploy steps: Section 12.1.3, steps 1 to 4. Then the move of `warren` (Section 12.9.5).

Exit criteria:

- All tests of M1 pass, also on h3xinfra: ET-01 to ET-06, ET-11, ST-03, ST-08, ST-10, DT-03 and MT-10.
- The pilot ran 7 days (initial, P1 §10.6). It got one or more runs in each hour. It passed CO-06 to CO-11 (Section 13.5).
- No `PlumblineJobInfraFailuresRepeated` or `PlumblineTokenRevokeFailed` alert fired without a known cause.

Estimate: 8 person-weeks (7 to 10).

### 13.4.4 M2: depot, rate governance and cut-over

Deliverables:

- `depot-kv` with one ACL user for each job, the read-only rules and the cold-L1 rule; `depot-state` on h3xinfra (M1 built its job API paths); `depot-http`.
- The configuration file of M2 removes the keys `depot.kv.enabled`, `depot.http.enabled` and `depot.state.enabled` of the M1 file. Their defaults (`true`) turn the three depot parts on ([Section 12.10](12-h3xinfra-deployment.md)).
- The depot operations of the extension API: statistics, the L2 purge, the L1 prefix delete and the L3 roll back and delete ([Section 7.4](07-api-reporting-events.md)). The measurement plan uses the L1 prefix delete.
- The computed host rules, the `GET /rate_limit` hold, the start spread and the content-creation counter.
- `apps/plumbline` with `depotKv` and `depotHttp` on; the changes of layers 22 and 30 (Section 12.7).
- The pool key `dryRun: full` (Section 12.9.3). SP-17 must pass before the dry-run stage starts. The dry-run stage and the measurements of Section 12.9.3: T9, T11 and MT-08. SP-19 runs in the image build job (Section 13.1.2).
- The job resource series of `FR-OPS-012` from the kubelet series ([Section 10.4](10-operations.md), ADR-031). T9 uses them.
- SP-21, before the RBAC work of M3. MT-09, MT-12 and MT-13 run after the moves, during the normal schedules, because a dry run saves no repository cache.
- The moves of the other 7 repositories (Section 12.9.4).

Exit criteria:

- All tests of M2 pass.
- Cycle B of MT-08 meets the acceptance ratio ρ of `NFR-RATE-001` (0.5, initial). Else, the owner sets another value from MT-08 in the record, and cycle B meets it.
- The backup of layer 30 has a set with the database `plumbline` (ET-15).
- All 8 repositories moved and passed the fleet acceptance of Section 13.5.3.

Estimate: 5 person-weeks (4 to 6). Cumulative: approximately 15.

### 13.4.5 M3: EE API completion

Deliverables:

- All other EE operations. Only the 5 package operations of M5 stay out (rows 5, 6, 23, 24 and 25 of [Section 7.3.1](07-api-reporting-events.md)). The M3 operations include these items:
  - the worker queue API: the 8 operations of rows 11 to 18 of Section 7.3.1
  - the purge, the repository job operations, the reporting operations and the rate-limit operations
  - row 19 with RBAC (row 19 with the server API secret came in M1)
- GitHub RBAC with its caches ([Section 8.4](08-auth-rbac-ui.md)).
- The Plumbline API keys ([Section 8.3](08-auth-rbac-ui.md)).
- The report ingest: pull requests, dashboard lists, LibYears and aggregates.
- The log store `s3`, the purge and the other operations of the extension API. The cancel and the job detail came in M1, and the depot operations came in M2. The live log stream comes in M4.

This list gives the deliverables of M3. It does not give exclusions. The 30 operations of CT-04 are the 35 operations of OA minus the 5 package operations. (Design decision, ADR-037.)

Exit criteria:

- All tests of M3 pass. CT-04 passes in `ee` and `strict` mode for the 30 operations that exist at M3 (OD-3, ADR-031). The 5 package operations come in M5.
- ET-08 shows equal dashboard lists for each sandbox repository.

Estimate: 6 person-weeks (5 to 7).

### 13.4.6 M4: Web UI

Deliverables:

- The UI pages, gateway mode, the OIDC sign-in, the GitHub sign-in, the live log with the live log stream of the extension API ([Section 7.4](07-api-reporting-events.md)), the Dependency Dashboard actions and dark mode.
- The UI route, the SecurityPolicy and the Keycloak client of [Section 12.5](12-h3xinfra-deployment.md), deployed.
- The server HTTPS listener options and the client HTTPS options of [Section 11.8](11-security.md) (EE-206 to EE-208, `FR-OPS-013` to `FR-OPS-015` and `FR-JOBCFG-008`). The UI TLS of EE-210 uses the listener options. Thus, they come in M4 and not in M6 (ADR-031). UT-22 tests them.
- The browser tests (KT-05).

Exit criteria:

- All tests of M4 pass. ET-10 shows that only a member of `k8s-admins` gets the UI.
- ST-03 passes again with the UI route.

Estimate: 5 person-weeks (4 to 6).

### 13.4.7 M5: package index, events, `remediate` and Merge Confidence

Deliverables:

- The package index, the GraphQL Package API and the package job trigger.
- The event outbox, the raw stream and the sinks `log`, `http` and `kafka`.
- The OSV `remediate` scheduler (Q5 default: on, minimum severity `HIGH`).
- The Merge Confidence pass-through in `depot-http` (OD-4, ADR-024), not a substitute algorithm. It stays off for coderpunch until the owner adds a Mend key.

Exit criteria:

- All tests of M5 pass. ET-14 uses the stub Mend server, because the owner has no Mend key (OD-4).
- CT-04 passes for all 35 operations in `ee` and `strict` mode (OD-3). The owner then accepts `FR-API-001` (ADR-031).
- ST-18 shows that no job Secret contains the Mend key.

The record of M5 is `docs/milestones/M5.md`. It has the acceptance map, the records of SP-10, SP-12 and MT-11, and the owner confirmation items of ADR-039.

Estimate: 7.5 person-weeks (6 to 9).

### 13.4.8 M6: hardening

Deliverables:

- The chaos tests XT-01 to XT-12 and the performance and scale measurements MT-04 to MT-07. MT-07 also records the lease renewal time for RISK-24.
- The TLS example of EE-211, the restore test, the runbooks, the STE documentation and the page about personal data. The TLS options came in M4.

Exit criteria:

- All tests of M6 pass. The targets of `NFR-HA-001`, `NFR-PERF-005` to `NFR-PERF-007` and `NFR-SCALE-001` have a value in the record.
- ET-16 restored a backup with equal counts. After M6, the owner runs ET-16 each quarter (target, [Section 3.8.3](03-data-model.md)).
- IN-12 has no open finding of `ste_check.py`, other than names and Sources lines.

Estimate: 3.5 person-weeks (3 to 4).

### 13.4.9 M7: other EE platforms

Deliverables:

- The adapters for GitHub Enterprise Server, GitLab and Bitbucket Data Center, with the Bitbucket RBAC (OD-2, ADR-017).
- The GHE.com and GitHub Enterprise Server token code comes from the port of the prototype (OD-2).
- An RDS IAM password provider, only if a user needs it (EE-093).

Exit criteria:

- All tests of M7 pass. The owner chooses the test instance of each platform (P3 §12.1).
- IT-26 and ET-17 show that a job on GitLab and on Bitbucket Data Center runs with a short-lived token for its one project, the default `platform.jobCredential: project-token` (ADR-032, ADR-017, `FR-PLAT-012`). If a test instance or the role of the bot cannot make such a token, the record says so, and the owner sets `bot-token` for that platform. [Section 11.7](11-security.md) records the residual risk of `bot-token`.
- UT-23 and ET-18 show the token mint for GHE.com and GHES (OD-2). M1 to M6 test only GitHub.com.

Estimate: 7 person-weeks (6 to 8).

Sources: design.md Part D.0; P2 §12; P1 §10.6, §12; P3 §12.1; OD-1 to OD-4; ADR-017, ADR-018, ADR-024, ADR-025, ADR-027, ADR-028, ADR-031, ADR-032, ADR-037; ADR-039; Q5, Q11, Q12; Section 2.8, Section 5.16, Section 7.4, Section 7.11, Section 10.4, Section 10.9, Section 11.7, Section 11.8, Section 12.1.3, Section 12.2.5, Section 12.5, Section 12.7, Section 12.8, Section 12.9.

## 13.5 Cut-over acceptance

[Section 12.9](12-h3xinfra-deployment.md) gives the steps of the cut-over and of a rollback. This subsection gives the checks.

### 13.5.1 Before a move

| Check | Condition |
| --- | --- |
| CO-01 | The tests of the current milestone that the move needs pass. For the pilot, these are all tests of M1. For a move in M2, these are also the tests of the depot (ET-07, KT-06). |
| CO-02 | The rows of Section 12.8.3 for the repository are done: the ruleset with `ci-ok`, the actor check, the portal texts. The ruleset of the default branch requires a pull request and a review from the code owners, without a bypass for the Plumbline App. `.github/CODEOWNERS` gives `/.github/workflows/` and `/.github/CODEOWNERS` to the owner (ADR-034). A repository without these two items does not move. |
| CO-03 | From the second move: the backup of layer 30 has a set with the database `plumbline` from the last 24 h. |
| CO-04 | The alerts of [Section 10.5](10-operations.md) are live. DT-08 passes. |
| CO-05 | The owner did the rollback steps of Section 12.9.7 one time on a sandbox repository. |

### 13.5.2 After a move

The owner checks these items within 48 h (initial) after a move:

| Check | Condition |
| --- | --- |
| CO-06 | The first job ends with `success`. |
| CO-07 | Each update of the export of Section 12.9.5 is a pull request of `coderpunch-plumbline[bot]`. Else, a newer version replaced it, or a log line gives the reason. |
| CO-08 | A new Dependency Dashboard issue of the Plumbline bot exists, and its checkbox starts a `dependency-dashboard` job. |
| CO-09 | An automerge update with a passed `ci-ok` merges inside its window. A repository without automerge skips this check. |
| CO-10 | For `decapcms-gateway`, `qb-natpmp` and `h3xinfra-runner`: the next merge of the bot starts `auto-release.yml`. |
| CO-11 | `job_history` shows one or more jobs in each hour of the next automerge window or `schedule` window of the repository (Renovate spec Section 10.4 R7). |

### 13.5.3 Fleet acceptance

The cut-over is complete at the exit of M2 when these conditions are true:

1. All 8 repositories moved and passed CO-06 to CO-11.
2. 14 days (initial) passed after the last move without a rollback.
3. MT-08 ran, and the owner confirmed or changed the ratio ρ (0.5, initial).
4. The owner did the close steps of Section 12.9.7:
   - The owner uninstalled the Mend App and deleted the portal rule.
   - The owner revoked the old token.
   - The actor checks name only the Plumbline bot.

### 13.5.4 Rollback triggers

| Trigger | Action |
| --- | --- |
| A job writes outside its repository or outside its `renovate/` branches, other than an automerge | Set `dispatch_enabled = false`. Roll back all moved repositories. Follow the incident response of [Section 11.3.3](11-security.md). |
| The response check of a mint fails, or a token has more than one repository | Stop the moves. Revoke the tokens. Fix the mint. |
| `PlumblineJobInfraFailuresRepeated` for a moved repository, without a cluster cause | Stop the moves. Roll back the repository if no fix comes within 24 h (initial). |
| An automerge update with a passed `ci-ok` does not merge in two windows | Roll back the repository. |
| `auto-release.yml` does not start after a merge of the bot | Fix the actor check. Roll back the repository if no fix comes within 24 h. |
| A loss of `plumbline-pg` data without a backup set | Stop the moves until layer 30 covers the database. |
| The owner decides | Roll back one or all repositories. |

A rollback keeps the data of Plumbline. The owner analyzes the job logs, the reports and the history before the next try.

Sources: ADR-008, ADR-022, ADR-034; Renovate spec Section 10.4 (R1, R3, R7); P1 §10.6; P2 §10.6; Section 6.10, Section 10.5, Section 11.3.3, Section 12.8, Section 12.9.

## 13.6 Risk register

The register merges the risks of the three proposals and the risks of this specification. "Proposal IDs" names the rows of P1 §13.1 (R-n), P2 §13.1 (Kn) and P3 §13.1 (#n).

| ID | Risk | Effect | Mitigation | Tests | Proposal IDs |
| --- | --- | --- | --- | --- | --- |
| RISK-01 | The Kata start time is large (not measured) | Webhook jobs feel slow; lower throughput | Measure T1. The warm pool (r3 model 2) is the only fallback (ADR-006), and it has no design. If T1 fails, a new ADR and a design task come before the M1 exit. The estimate does not contain it (ADR-031). | T1, MT-03 | R-2, K1, #4 |
| RISK-02 | One installation token limits a run to 50 minutes | Large repositories end with `timeout` | Size classes; `l` class; measure T9 (Q9) | T9 | R-3, K2, #5 |
| RISK-03 | A false entry in `depot-kv` inside one trust domain | A false digest or version in a pull request | Per-job users, read-only rules, CI on each bot pull request, no automerge without `ci-ok` (Q6) | V3, ST-11, IT-12 | R-5, K3, #8 |
| RISK-04 | The Renovate Redis client needs other commands, or blocks when Valkey is down | Jobs fail or hang | V1 and V2 before M2. The fallback for V1 is the static scheme of r2 I2: one ACL user for each trust domain, with a password from a Secret, in place of one user for each job. This scheme has no design in this specification. If V1 fails, a new ADR comes before the `depot-kv` work of M2 (ADR-031). For V2, step 2 of [Section 6.9](06-depot.md) makes the job fail open. | V1, V2, V3 | R-1, K4 |
| RISK-05 | The Go code differs from the CLI or from EE: filter syntax, cron forms, dashboard lists | Wrong repositories, wrong fire times, wrong lists | Test vectors from the CLI and the croner documentation. A comparison with real Dependency Dashboard issues. | CT-02, CT-03, ET-08 | R-10, K5 |
| RISK-06 | Renovate changes its report, repository cache or log lines | Ingest or metrics break after a CLI update | One pinned CLI for each release; the CLI contract test; the canary pool | CT-07, ET-12 | R-9, K6, #9 |
| RISK-07 | An EE client depends on an EE behavior that the sources leave open | A client sees a difference | The rules of [Appendix A](appendix-a-ee-parity.md); `ee` mode | CT-04 | K7 |
| RISK-08 | The Kata nodes share their root disk with the ARC runners | Evictions; `NodeRootFilesystemLow` | Per-node cap 2, quotas, the capacity check before the pilot | MT-10, T9 | R-12, K8 |
| RISK-09 | The Cilium DNS proxy delays the lookups of the `allowlist` profile | Slow jobs | The profile only after T6 | T6 | K9 |
| RISK-10 | Full EE parity is large for one developer | Late delivery | The milestones give value early; cut-over after M2; the owner can stop after any milestone | — | R-11, K10, #12 |
| RISK-11 | Brand and license questions | Legal questions | Own names; no Mend code; the CLI as a separate program; not legal advice (ADR-018, ADR-019) | IN-10, IN-11 | K11, #13 |
| RISK-12 | PostgreSQL is the one durable store | An outage stops intake and dispatch | Two CNPG instances; VMs continue; alerts; daily backup | XT-03, KT-07, ET-15 | K12, #11 |
| RISK-13 | The `public443` egress lets job code reach any public host | Exfiltration channel | Token for one repository, at most 1 h; `allowlist` after T6 (Q7) | T6, ST-10 | R-4, #7 |
| RISK-14 | The Kubernetes API or etcd on the Raspberry Pi nodes is down | No new jobs | The VMs continue. The queue is in PostgreSQL. The leader adopts the Pods after the outage. | XT-04, KT-07 | R-6 |
| RISK-15 | Plumbline updates its own CLI pin or images, and a bad version breaks all jobs | Renovate stops for all repositories | No automerge of the Plumbline images; the canary pool; the owner reverts in Git | DT-11, ET-12 | R-7 |
| RISK-16 | The Mend Merge Confidence API answers `403` or `5xx` | The CLI stops the run (FR-SUB-012) | Off by default; the alert `PlumblineMergeConfidenceErrors` (OD-4) | IT-25, ET-14 | R-8 (changed by OD-4) |
| RISK-17 | The control-plane Pods need more memory than the Pi nodes have | OOM or slow API | Measure in the pilot; move the API to amd64 nodes without Kata if needed | MT-10 | #10 |
| RISK-18 | Updates that the owner closed under Mend come back after a move | Extra pull requests | Close them again or add an ignore rule ([Section 12.9.5](12-h3xinfra-deployment.md)) | CO-07 | — |
| RISK-19 | The dry runs of the 7 repositories use the GitHub budget of the installation | Fewer requests for the moved repositories | The governance of [Section 6.7](06-depot.md). The measurement pools run one job at a time. | MT-08, IT-14 | — |
| RISK-20 | The configuration hash differs between the controller and the Argo CD roles after a change | Roles with different settings | The update order of Section 12.2.6; each role logs its hash | ET-11 | — |
| RISK-21 | kind does not start on the CI runner | No `kind` tests in CI | SP-18 in M0; GitHub-hosted runners for the `kind` job if needed | SP-18 | — |
| RISK-22 | An inference about a platform field is wrong. Examples: the Pod Security level of the CNPG Pods, the admission plugins, Valkey with a read-only root file system, the `cmp` probe of `depot-kv`. | A failed first deploy | The M1 render tests and the server-side dry run. The CNPG certificate fields and the non-root Valkey start now have sources (Section 12.2.5, Section 12.4.2). | DT-03, DT-04, DT-09 | — |
| RISK-23 | A dry-run job writes to a repository that Mend still serves | Two bots write to one repository (Renovate spec Section 10.4 R1) | The pool key `dryRun: full` of the measurement pools; the default pool serves only `main`, not `all` ([Section 12.10](12-h3xinfra-deployment.md)); test SP-17 before the dry-run stage | SP-17, SP-16 | — |
| RISK-24 | A long chain of fenced transactions delays the lease renewal of the leader ([Section 3.4](03-data-model.md)) | The leader steps down while it is in good condition; dispatch stops until the next lease take | At most 2 jobs store stdout chunks at the same time, and one flush stores all chunks that wait (Section 3.4.3). MT-07 measures the renewal time at 6 and at 50 active jobs (ADR-031). | MT-07, IT-05 | — |

Sources: P1 §13.1; P2 §13.1; P3 §13.1; ADR-006, ADR-018, ADR-019, ADR-024, ADR-031; OD-4; Q6, Q7, Q9; r2 §8.2 (I2); r3 §4; Renovate spec Section 10.4 (R1); Section 3.4, Section 6.7, Section 6.9, Section 12.2.5, Section 12.2.6, Section 12.4.2, Section 12.9.3, Section 12.9.5, Section 12.10.
