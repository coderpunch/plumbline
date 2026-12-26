# 5. Job execution in Kata microVMs

This part specifies how Plumbline runs the Renovate CLI for one repository in one Kata Containers microVM. It gives these items:

- The life of a job, and the Pod and the Secret of a job.
- The job image, its wrapper and the job configuration.
- The credentials, the resources, the network rules and the admission rules of a job.
- The status map, cancel, retries and adoption.
- Logs, placement and quotas.
- The configuration check job of a pool (Section 5.16).

The `plumbline-controller` leader owns every step in this part (ADR-013). [Section 4.9](04-discovery-scheduling.md) gives the claim order and the gates before a job comes to this part. [Section 7.5](07-api-reporting-events.md) gives the contract of the job API that the wrapper calls.

The marks of the README apply: "Design decision", "(Inference.)", "Not measured", "Initial". A value marked "initial" is a start value. [Section 13.2](13-testing-milestones.md) gives the tests that set it.

Sources: ADR-006, ADR-013, ADR-025; design Part E.1.

## 5.1 Model and lifecycle

### 5.1.1 Run model

Plumbline uses model 1 of r3: one Pod for each repository run (ADR-006). These rules apply:

- The Pod is a bare Pod with `restartPolicy: Never`, `runtimeClassName: kata-ci` and `activeDeadlineSeconds`.
- The Pod runs one CLI process for one repository. Then it stops.
- No file system, process or secret of a job survives into the job of another repository. The VM and its disks go away with the Pod.
- The controller is the only state owner. Plumbline creates no Kubernetes `Job` and no custom resource (ADR-003, ADR-006; J §5 rejects the Jobs of P3).
- A warm pool of single-use VMs (r3 model 2) is a later option. Add it only if test T1 shows a VM start time that is large compared with the job time.
- Plumbline rejects long-lived EE-style Workers (r3 model 3). Jobs of different repositories then share one file system, one user and the secrets of the Worker (r3 §4.2).

These Kata facts of the cluster set the design of this part:

| Fact | Effect on the job | Source |
| --- | --- | --- |
| The RuntimeClass `kata-ci` adds the node selector `kubernetes.io/arch: amd64` and `h3xinfra.io/kata-ci: "true"`, and the Pod overhead `500m` CPU and `640Mi` memory. | Only `h3xsrv01`, `h3xsrv02` and `h3xsrv03` run jobs. The overhead is an estimate. | h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L23-L45, locals.tf:L58-L66 |
| Kata 4.4.0 runtime-rs sizes the VM from the container limits before boot. | Each container must have CPU and memory limits. The memory request equals the limit (Section 5.6). | r3 §2.2 |
| The guest does not give freed memory back to the node (`reclaim_guest_freed_memory = false`). | A VM holds its high-water memory until it stops. One run for each VM limits this. | r3 §2.2 |
| A block-plain emptyDir is an ext4 disk in the guest. Its root directory is `root:root` with mode `0755`. | The init container `prepare` gives the two work disks to user `12021` (Section 5.2). | r3 §2.1; context.md |
| The virtio-fs root file system is slow for many small files. An ext4 work disk made CI approximately 10 % slower than runc, against 25 % to 30 % before. | The root file system is read-only. All writes go to the two ext4 disks. | r3 §2.1; context.md |
| A fresh VM has a "tentative" IPv6 address for approximately 1 s (DAD). The first IPv6 packets fail. | The wrapper waits for the end of DAD (Section 5.3). | r3 §2.1; context.md |
| Cilium socket LB works only in the host namespace. A Kata Pod reaches ClusterIP Services through the per-packet LB. | The job reaches `depot-kv`, `depot-http` and the job API through their ClusterIP Services. | r3 §2.1 |
| Cilium applies the Pod network policy to the traffic of a Kata VM. The spike passed 125 of 125 probes. | The policies of Section 5.7 apply inside the VM. | r3 §2.1 |
| `enable_annotations = []`, QEMU seccomp sandbox on, `vmx=off`, no debug console. | A Pod cannot change the VM through annotations. The admission policy also refuses them (Section 5.8). | r3 §2.1 |
| `disable_guest_seccomp` is `true` by default. The guest does not apply the container seccomp profile. | `seccompProfile: RuntimeDefault` passes admission, but the guest does not enforce it. Q18 keeps the Kata default for v1. | r3 §2.2; owner decisions Q18 |
| On a guest OOM, containerd sets the container reason `OOMKilled`. The reason can show `Error` first. | The status map reads the final status again (Section 5.9). | r3 §2.2 |
| The kubelet counts the emptyDir volumes of a Kata Pod against its `ephemeral-storage` limit. | The ephemeral limit of each class covers both work disks (Section 5.6). | r3 §2.1 |
| A `binfmt_misc` mount must stay held for multi-arch Docker builds in Kata. | Does not apply. A job runs no Docker build, and the job image is amd64 only. | context.md |
| A CI job of the ARC runners used approximately 600 MiB of container memory at its peak. | This is not a Renovate number. Test T9 measures the jobs. | context.md |

### 5.1.2 What the prototype runner contributes

OD-1 makes the prototype `h3xcat/renovate-orchestrator` the main code source. Its package `internal/runner` starts the CLI as a child process of the orchestrator process. All children run in the orchestrator Pod, one for each worker slot (prototype:internal/runner/runner.go:L1-L11). The prototype documentation states the limit of this model: "Scrubbing is hardening, not a sandbox. The child runs as the same user in the same pod, so files mounted into the filesystem remain readable" (prototype:docs/components/credentials-and-runner.md:L35-L37). The App private key file is one of these files (same document, L37-L40).

Plumbline keeps the ideas of the runner and moves the process boundary into a VM:

| Prototype behavior | Plumbline | Reason |
| --- | --- | --- |
| Child process in the orchestrator Pod (runner.go:L174-L213). | One Kata Pod for each run. | The child can read the App key file. ADR-013 keeps the App key away from untrusted code. |
| A new installation token for each run, passed as `RENOVATE_TOKEN` (runner.go:L100-L104, L138). | A new token for each run, in the job Secret, for one repository only (Section 5.5). | The prototype token covers the full installation, because its request has no body (prototype:internal/ghapp/ghapp.go:L103, L245-L246). |
| Deny list of orchestrator variables in the child environment (runner.go:L114-L130). | An allowlist in the wrapper, and one `env` entry in the Pod spec (Section 5.3). | A deny list misses a new name. The admission policy can pin one entry exactly (P2 §5.3). |
| Host rules of registries appended after the user rules (runner.go:L34-L50, L105-L112). | Same order: fixed rules last (Section 5.4). | Renovate merges the rules that match in rank order (Renovate spec Section 5.4). |
| Basic credentials only with a user name, else a bearer token; empty `hostType` for registries (prototype:internal/registry/registry.go:L8-L22). | Kept for tenant host rules (Section 5.4). | The prototype test encodes this Renovate behavior (prototype:internal/runner/runner_test.go:L80-L96). |
| A `RENOVATE_BASE_DIR` for each slot and one shared `RENOVATE_CACHE_DIR` (runner.go:L150-L153). | A new VM with its own disks. `depot-kv` is the only shared package cache (ADR-009). | A shared writable directory is a channel between repositories (r3 §6). |
| A timer sends SIGTERM, then SIGKILL after 30 s (runner.go:L199-L207). The default timeout is 120 minutes (prototype:internal/config/config.go:L412). | `activeDeadlineSeconds` (at most 3000 s) and `terminationGracePeriodSeconds: 30`. | Kubernetes enforces the deadline and reports `DeadlineExceeded` (r3 §4.6). One token lives one hour (ADR-008). |
| A sticky stop flag under a mutex refuses new spawns during shutdown (runner.go:L180-L227). | The dispatcher creates Pods only while its lease is valid (Section 5.10). | Same intent: no orphan start. |
| Child output goes straight to the orchestrator stdout (credentials-and-runner.md:L347-L353). | The controller follows the Pod log and stores it for each job (Section 5.11). | EE keeps one log for each job (EE-097). |
| A stub `renovate` binary records its environment in the end-to-end test (prototype:internal/app/e2e_test.go:L1-L3, L205-L225). | A stub job image for the integration tests (Section 5.15). | The same pattern, one level up (design Part D.0, M0). |
| ACR workload identity host rules (prototype:internal/acr). | Optional host-rule provider only if it costs little (OD-1). | coderpunch uses GHCR. |

Why one Pod for each run (r3 §4.10):

1. It gives full isolation between repositories and tenants with the fewest parts.
2. Kubernetes enforces the deadline, the memory limit and the disk limit. It reports each one with a reason that the job cannot forge.
3. No long-lived secret enters a VM.
4. It is the EE single-job Worker mode without the shared server secret (EE-065).

### 5.1.3 Lifecycle

```mermaid
sequenceDiagram
  autonumber
  participant C as plumbline-controller leader
  participant DB as plumbline-pg
  participant GH as GitHub API
  participant KV as depot-kv
  participant K as Kubernetes API
  participant P as Job Pod in a Kata VM
  participant A as plumbline-api job API
  C->>DB: claim job J with SKIP LOCKED and the epoch check
  C->>GH: POST access_tokens for one repository
  GH-->>C: job token and expires_at
  C->>KV: ACL SETUSER plb-job-J
  C->>K: create Secret plumbline-job-J
  C->>K: create Pod plumbline-job-J
  K-->>C: admission passes
  C->>K: patch the Secret ownerReference to the Pod
  C->>DB: state starting
  P->>A: GET repo-cache with the job API token
  P->>GH: git and API calls with the job token
  C->>K: follow the container log
  C->>DB: log chunks and last_alive
  P->>A: PUT stats, log, report and repo-cache
  A->>DB: job_result
  P-->>K: container exits
  K-->>C: Pod phase, reason and exit code
  C->>GH: DELETE installation token
  C->>KV: ACL DELUSER plb-job-J
  C->>DB: map the outcome and write history
  C->>K: delete the Pod and the Secret
```

### 5.1.4 Job states

The `job` table of [Section 3.2](03-data-model.md) keeps the state of each active job. The controller leader writes every transition in this part, with the epoch check of ADR-005.

| State | Meaning | Kubernetes objects |
| --- | --- | --- |
| `pending` | The job waits in the queue ([Section 4.7](04-discovery-scheduling.md)). | None. |
| `claimed` | The dispatcher claimed the job. The controller mints the credentials. | None, or a Secret during the create. |
| `starting` | The Secret and the Pod exist. The Pod is not `Running` yet. | Secret and Pod. |
| `running` | The Pod phase is `Running`. | Secret and Pod. |
| `finishing` | The container ended, or a cancel, a node loss or `maxPending` stopped the job. The controller revokes, waits for the ingest and maps the outcome. | Secret and Pod until the delete. |
| (history) | The row moved to `job_history` with its `outcome` (Section 5.9). | None. |

```mermaid
stateDiagram-v2
  [*] --> pending
  pending --> claimed: dispatcher claim
  claimed --> starting: Secret and Pod created
  claimed --> pending: retry after a mint or create failure
  claimed --> pending: release (quota or API server)
  claimed --> [*]: cancel, or no retry left
  starting --> running: container started
  starting --> finishing: Pod ended, maxPending or cancel
  running --> finishing: Pod ended, cancel or node lost
  finishing --> pending: retry
  finishing --> [*]: history row written
  pending --> [*]: cancel or purge
```

A retry puts the same row, with the same job ID, back to `pending`. The next claim adds a new `job_attempt` row. If the repository has a follow-up entry, the retry merges the job into it instead ([Section 3.3](03-data-model.md); Section 5.10). A release also puts the row back to `pending`, but it takes one from `attempts` and writes no outcome (Section 5.1.5, ADR-026). A cancel request for a `claimed` row ends the job with `cancelled` before the Pod create.

### 5.1.5 Steps

1. The dispatcher claims job J in one transaction with `FOR UPDATE SKIP LOCKED` and the epoch check (ADR-004). The state becomes `claimed`.
2. The controller mints a GitHub installation token for the one repository of J (Section 5.5). If the tenant has `presetRepositories`, it also mints the preset token (Section 5.5.8).
3. It creates a random job API token and keeps only its SHA-256 hash in the table `job_token` (ADR-008; Section 3.3).
4. It creates the Valkey ACL user `plb-job-<J>` with a random password (ADR-009, [Section 6.3](06-depot.md)). It skips this step when the effective `depot.kv` of the pool is `off` or `depot-kv` is down.
5. It creates the Secret `plumbline-job-<J>` (Section 5.2).
6. It creates the Pod `plumbline-job-<J>` with an explicit name. The admission policy then can compare the Secret name with the Pod name (Section 5.8).
7. It patches the Secret with an ownerReference to the Pod. Kubernetes then deletes the Secret with the Pod. The state becomes `starting`.
8. If the Pod is not `Running` within `maxPending`, the controller stops the job as an infrastructure failure (Section 5.9). Before this stop, the controller reads the Pod from the API. It stops the job only when the API confirms that the container did not start. A failed read or a closed gate `kube-api` moves the stop to the next check ([Section 10.1.2](10-operations.md)).
9. While the Pod runs, the controller follows the container log and writes chunks within approximately 1 s (Section 5.11). The state is `running`.
10. The wrapper uploads the disk data, the debug log, the report and the repository cache to the job API. `plumbline-api` checks them and writes the scalar results into `job_result` (ADR-013).
11. When the container ends, the controller reads the final Pod status. The state becomes `finishing`.
12. The controller revokes the job token and the preset token, and deletes the Valkey user.
13. It waits for `job_result`, at most the ingest wait. Then it maps the outcome (Section 5.9).
14. It deletes the Pod and the Secret. The ownerReference of step 7 is the backstop: the garbage collector deletes the Secret if the controller stops first. Then the controller writes the history row and the events in one fenced transaction (Section 3.3).

Failure of a step:

| Step that fails | Action | Outcome |
| --- | --- | --- |
| 2: mint | Nothing to revoke. | `access-token-error`, one retry (Section 5.10). |
| 4: Valkey user | Continue without a Valkey user: the Secret gets no `RENOVATE_REDIS_URL`, and the job uses the file cache in the VM. Count `plumbline_depot_kv_acl_operations_total{op="create",result="error"}` and log one warning ([Section 6.3](06-depot.md); design decision, ADR-036). If `depot-kv` is down, the controller does not try step 4 ([Section 6.9](06-depot.md)). | No outcome. The job runs without L1. |
| 5 or 6: the ResourceQuota refuses the create | Revoke the token. Delete the Valkey user and the Secret. Release the claim. The gate `quota` closes ([Section 4.9](04-discovery-scheduling.md)). | No outcome, no history row, no alert. The row is `pending` again. The follow-up case below is the one exception. |
| 5 or 6: the API server is not available | The same release. The gate `kube-api` closes after 3 failed calls in a row (Section 4.9). | No outcome, no history row, no alert. |
| 5 or 6: an admission denial or an object that is not valid | Revoke the token. Delete the Valkey user and the Secret. | `infra-failure` and the alert `PlumblineJobPodCreateDenied` ([Section 10.5](10-operations.md)), because this case is a Plumbline bug. |
| 7: patch | Retry the patch. Adoption repairs it after a restart (Section 5.10). | No change. |
| A crash between 2 and 5 | Nobody can revoke the token. It expires within one hour (ADR-008, accepted). | Adoption finds the `claimed` row: `infra-failure`. |

The controller tells the three create cases apart in this way (ADR-026):

| Case | Answer of the Kubernetes API |
| --- | --- |
| Quota refusal | `403` with a status message that contains `exceeded quota` |
| API server not available | A timeout, a connection error, `429` or `5xx` |
| Admission denial or object not valid | Each other `403`, and `422` |

(Inference: the ResourceQuota admission plugin writes the text `exceeded quota` into the message. The M1 integration test checks the exact answer.) An answer `409` (`AlreadyExists`) for the Pod or the Secret means that an old object of the job still exists. The controller then does the delete and the wait of Section 5.10.2 and tries one more time. A second `409` gives `infra-failure`.

A release is one fenced transaction ([Section 3.3](03-data-model.md)). It sets the state `pending`, clears the claim columns and takes one from `attempts`. It also deletes the `job_attempt` row of the claim and sets `revoked_at` of its `job_token` row. A released row keeps its priority, its `added_at`, its `order_at` and its `not_before`. Thus, a release never uses up the retry of Section 5.10. The method is `Queue.Release`, and the dispatch result is `released` ([Section 10.4](10-operations.md)). If a follow-up entry exists, the release uses case B of the retry with the outcome `infra-failure` (Section 3.3). The row cannot go back to `pending` while a second `pending` row of the repository exists. This is the only release that writes a history row.

### 5.1.6 Timers

| Timer | Value | Status | Setting ([Section 9.2](09-configuration.md)) | Source |
| --- | --- | --- | --- | --- |
| `maxPending`: Pod create to Pod phase `Running` | 300 s | Initial | `limits.maxPending` | ADR-006 |
| `activeDeadlineSeconds` | 1800 s default, 3000 s maximum | Initial default, fixed maximum | `limits.jobTimeoutMinutes` x 60 | ADR-008; Section 5.6 |
| `terminationGracePeriodSeconds` | 30 s | Initial | `limits.jobTerminationGrace` | r3 §5.2 |
| Ingest wait after the container end | 60 s | Initial | `limits.ingestTimeout` | ADR-013 |
| Job API token after the Pod end | 60 s | Initial | `limits.jobTokenGrace` | ADR-013; [Section 3.3](03-data-model.md) |
| Second read of the Pod status after `Error` with exit code 137 | 5 s | Initial | — | P1 §5.2; ADR-022 |
| `nodeLostAfter`: node `Ready` is not `True` | 120 s | Initial, design decision | — | Section 5.10 |
| Retry delay after `access-token-error` | 60 s | Initial, design decision | — | Section 5.10 |
| Wait for the delete of the old Pod and Secret before a retry | 60 s, then a new try each 30 s | Initial, design decision | — | Section 5.10; ADR-026 |
| Deadline of a configuration check Pod | 300 s | Initial | — | Section 5.16 |
| IPv6 DAD wait in the wrapper | 10 s maximum | Initial | — | r3 §5.3 |
| Life of the job token | 3600 s | GitHub | — | Section 5.5 |
| Leader lease TTL and renewal | 15 s and 5 s | Initial | `server.leaderLease.ttl`, `server.leaderLease.renewEvery` | ADR-005 |

### 5.1.7 Controller interface

The Go package of the controller has this interface. The names are a design decision.

```go
package execution

// Launcher is the job side of the plumbline-controller leader.
type Launcher interface {
	// Launch mints the credentials, creates the Secret and the Pod,
	// patches the owner reference and moves the job to "starting".
	Launch(ctx context.Context, job ClaimedJob) error
	// Cancel revokes the credentials, then deletes the Pod with its grace period.
	Cancel(ctx context.Context, jobID string, why CancelReason) error
	// Finalize revokes, waits for job_result, classifies, writes history and deletes the Pod.
	Finalize(ctx context.Context, jobID string) (Classification, error)
	// Adopt runs after each lease take (Section 5.10).
	Adopt(ctx context.Context, epoch int64) error
}

type ClaimedJob struct {
	ID              string // lower case; see Section 5.2.1
	Epoch           int64  // leader epoch of the claim
	Tenant          string
	Pool            string
	SizeClass       string // "s", "m" or "l"
	Repository      string // "<org>/<repo>"
	InstallationID  int64
	Reason          string // EE job reason, ADR-021
	Attempt         int    // 1 for the first claim
	CheckedBranches []string
}

type CancelReason string

const (
	CancelByUser     CancelReason = "user"      // API or UI; job_cancel reason "user"
	CancelMaxPending CancelReason = "maxpending" // Section 5.1.6
	CancelNodeLost   CancelReason = "node-lost"  // Section 5.10
	CancelSystem     CancelReason = "system"     // App Sync; job_cancel reason "suspend" or "removed" (Section 4.3)
)
```

Sources: ADR-003, ADR-004, ADR-005, ADR-006, ADR-008, ADR-013, ADR-022, ADR-025, ADR-026, ADR-036; OD-1; r3 §2.1, §2.2, §4.2, §4.10, §5.1; P1 §5.2; P2 §5.2; J §5; prototype:internal/runner/runner.go:L1-L227; prototype:internal/registry/registry.go:L8-L22; prototype:docs/components/credentials-and-runner.md:L35-L40, L347-L353; prototype:internal/app/e2e_test.go:L1-L3, L205-L225; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L23-L45, locals.tf:L58-L66; context.md.

## 5.2 Pod and Secret templates

### 5.2.1 Names, labels and annotations

The controller gives the Pod and the Secret of job J the same name and the same labels (design Part C.4). The prefix `plumbline.h3x.cat/` is a placeholder of Q13.

| Item | Value | Rule |
| --- | --- | --- |
| Namespace | `plumbline-jobs` | ADR-019 |
| Name | `plumbline-job-<jobId>` | `<jobId>` must match `^[a-z0-9][a-z0-9-]{0,47}$`. A lower-case UUID matches. [Section 3.2](03-data-model.md) defines the job ID. |
| Label `app.kubernetes.io/name` | `plumbline-job` | Selector of the topology spread and the network policies. |
| Label `plumbline.h3x.cat/kind` | `job` | A configuration check Pod has `validate` (Section 5.16). The admission policy and the network policies read it. |
| Label `plumbline.h3x.cat/job` | `<jobId>` | The admission policy compares it with the name. |
| Label `plumbline.h3x.cat/tenant` | Tenant name, for example `coderpunch` | Metrics and adoption. |
| Label `plumbline.h3x.cat/pool` | Pool name, for example `default` | The admission policy checks the full-image pools with it. |
| Label `plumbline.h3x.cat/class` | `s`, `m` or `l` | Section 5.6. |
| Label `plumbline.h3x.cat/egress` | `public443` or `allowlist` | Selects the network profile (Section 5.7). |
| Annotation `plumbline.h3x.cat/repository` | `<org>/<repo>` | A label value cannot contain `/`. For people only. |
| Annotation `plumbline.h3x.cat/attempt` | `1` or `2` | For people only. |
| Annotation `plumbline.h3x.cat/epoch` | Leader epoch of the create | For the analysis of a leader change. |

### 5.2.2 Pod template

This is the full Pod for class `m` and the profile `public443`. Section 5.6 gives the values of the other classes. Values in angle brackets come from the job.

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: plumbline-job-<jobId>
  namespace: plumbline-jobs
  labels:
    app.kubernetes.io/name: plumbline-job
    plumbline.h3x.cat/kind: job
    plumbline.h3x.cat/job: "<jobId>"
    plumbline.h3x.cat/tenant: coderpunch
    plumbline.h3x.cat/pool: default
    plumbline.h3x.cat/class: m
    plumbline.h3x.cat/egress: public443
  annotations:
    plumbline.h3x.cat/repository: coderpunch/h3xinfra-apps
    plumbline.h3x.cat/attempt: "1"
    plumbline.h3x.cat/epoch: "<epoch>"
spec:
  runtimeClassName: kata-ci            # the RuntimeClass adds the node selector and the overhead
  restartPolicy: Never
  activeDeadlineSeconds: 1800          # limits.jobTimeoutMinutes x 60; admission maximum 3000
  terminationGracePeriodSeconds: 30    # limits.jobTerminationGrace; admission maximum 60
  serviceAccountName: plumbline-job    # no RoleBinding
  automountServiceAccountToken: false
  enableServiceLinks: false
  dnsPolicy: ClusterFirst
  priorityClassName: plumbline-job
  topologySpreadConstraints:
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: DoNotSchedule
      nodeTaintsPolicy: Honor          # a cordoned or NotReady node does not count
      labelSelector:
        matchLabels:
          app.kubernetes.io/name: plumbline-job
  securityContext:
    seccompProfile:
      type: RuntimeDefault             # not enforced in the guest (Q18)
  initContainers:
    - name: prepare                    # remove when test T5 shows that fsGroup works
      image: ghcr.io/coderpunch/plumbline-job:<renovate-version>@sha256:<index digest>
      command: ["/bin/chown", "12021:12021", "/tmp", "/opt/containerbase"]
      securityContext:
        runAsUser: 0
        runAsNonRoot: false
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities:
          drop: [ALL]
          add: [CHOWN]
      resources:
        requests: {cpu: 100m, memory: 4Gi, ephemeral-storage: 64Mi}
        limits: {cpu: "1", memory: 4Gi, ephemeral-storage: 64Mi}
      volumeMounts:
        - {name: tmp, mountPath: /tmp}
        - {name: containerbase, mountPath: /opt/containerbase}
  containers:
    - name: renovate
      image: ghcr.io/coderpunch/plumbline-job:<renovate-version>@sha256:<index digest>
      command: ["/usr/local/sbin/renovate-entrypoint.sh", "/usr/local/sbin/plumbline-job"]
      env:
        - name: PLUMBLINE_JOB_DIR      # the only env entry; the wrapper reads the rest from the Secret
          value: /plumbline/job
      securityContext:
        runAsUser: 12021
        runAsGroup: 12021
        runAsNonRoot: true
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities:
          drop: [ALL]
      resources:                       # class m (initial)
        requests: {cpu: 500m, memory: 4Gi, ephemeral-storage: 2Gi}
        limits: {cpu: "2", memory: 4Gi, ephemeral-storage: 12Gi}
      volumeMounts:
        - {name: tmp, mountPath: /tmp}
        - {name: containerbase, mountPath: /opt/containerbase}
        - {name: job, mountPath: /plumbline/job, readOnly: true}
  volumes:
    - name: tmp                        # ext4 work disk (block-plain): clone, caches, logs, report
      emptyDir:
        sizeLimit: 8Gi
    - name: containerbase              # ext4 work disk: installed tools
      emptyDir:
        sizeLimit: 3Gi
    - name: job
      secret:
        secretName: plumbline-job-<jobId>
        defaultMode: 0444
```

The Pod has no `nodeSelector`, no `tolerations` and no `imagePullSecrets` in the controller request. Admission plugins add some fields before the admission policy sees the Pod (Section 5.8):

- The RuntimeClass adds its node selector and its overhead (kata.tf:L23-L26).
- The plugin `DefaultTolerationSeconds` adds `NoExecute` tolerations for `node.kubernetes.io/not-ready` and `node.kubernetes.io/unreachable`, with 300 s by default. The Kubernetes documentation lists this plugin as on by default (admission controllers page, URL in the Sources line). (Inference: k3s keeps this default. The M1 dry run checks it.)
- The nodes pull GHCR images with the credentials of the k3s `registries.yaml`, not with Pod pull Secrets (h3xinfra@d70d0fb:playbooks/01-k3s/registries.yml:L1-L31; owner records).

### 5.2.3 Field reasons

| Field | Reason |
| --- | --- |
| `runtimeClassName: kata-ci` | The isolation rule of the owner (context.md). |
| Explicit name, no `generateName` | The admission policy compares the Secret volume name with the Pod name, as the runner policy does for its JIT Secret (r3 §5.2). |
| `restartPolicy: Never` | One CLI run, then stop. Retries are explicit (Section 5.10). |
| `activeDeadlineSeconds` | Kubernetes stops the Pod and reports `DeadlineExceeded` (r3 §4.6). Section 5.6 gives the values. |
| `terminationGracePeriodSeconds: 30` | The CLI has no SIGTERM handler. The 30 s let the wrapper upload the partial log (r3 §5.2). |
| `serviceAccountName: plumbline-job`, no token | The job needs no Kubernetes API access (r3 §5.2). |
| `enableServiceLinks: false` | The job needs no Service variables (r3 §5.2). |
| `priorityClassName: plumbline-job` | `preemptionPolicy: Never`: a job never preempts other Pods (Section 5.12). |
| Topology spread with `DoNotSchedule` and `nodeTaintsPolicy: Honor` | It gives the per-node cap with the cluster cap (Section 5.12). `Honor` includes only nodes without taints and tainted nodes that the Pod tolerates. A `null` value means `Ignore`. The field is GA since Kubernetes 1.33 (Kubernetes documentation, URL in the Sources line). |
| Init container `prepare` | User `12021` cannot write to the root of a block-plain disk (`root:root 0755`). The init container runs as root inside the VM and adds only `CHOWN`. |
| Init memory equal to the main memory | Kata sizes the VM from the limits before boot. Higher init limits make the VM bigger. (Inference of r3 §5.2.) |
| Same image for both containers | One digest to pin and to pull (r3 §5.2). |
| `command` with `renovate-entrypoint.sh` | It keeps the Containerbase init and `dumb-init` of the image. The entrypoint passes an executable first argument on unchanged (renovate/tools/docker/bin/renovate-entrypoint.sh:L8-L14). |
| One `env` entry | Credentials stay out of the Pod spec. The admission policy pins the list exactly (P2 §5.3). |
| User `12021`, read-only root file system | The image user (renovate/tools/docker/Dockerfile:L120-L121). Writes go only to the ext4 disks (EE-212). The home directory of the image is on the read-only root. Thus, the wrapper sets `HOME` to `/tmp/home` on the `tmp` disk (Section 5.3.3, ADR-033). |
| Two emptyDir volumes with `sizeLimit` | Containerbase needs a writable `/opt/containerbase`. The EE guide for a read-only root gives `/tmp` and `/opt/containerbase` for the EE Worker (renovate-ce-ee/docs/read-only-fs.md:L17-L19). `/tmp` holds `baseDir`, `cacheDir` and `/tmp/containerbase` (Renovate spec Section 5.2; renovate/tools/docker/bin/renovate:L8-L11). The CLI binary stays visible, because it is in `/usr/local/renovate`, not under `/opt/containerbase` (renovate/tools/docker/Dockerfile:L99-L102). (Not verified for the OSS image: T12 runs each manager with the empty volume.) A path that still fails in T12 gets a symlink into `/tmp` in a new image release, not a new volume (ADR-033). No `subPath` on block-plain volumes until a test shows that it works (r3 §5.2). |
| Secret volume with mode `0444` | One Secret, one volume, no secret in a variable. User `12021` can read the files without `fsGroup` (r3 §5.2). |

### 5.2.4 Secret template

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: plumbline-job-<jobId>
  namespace: plumbline-jobs
  labels:
    app.kubernetes.io/name: plumbline-job
    plumbline.h3x.cat/kind: job
    plumbline.h3x.cat/job: "<jobId>"
    plumbline.h3x.cat/tenant: coderpunch
    plumbline.h3x.cat/pool: default
  ownerReferences:                     # added by the patch of step 7, after the Pod create
    - apiVersion: v1
      kind: Pod
      name: plumbline-job-<jobId>
      uid: <uid of the Pod>
type: Opaque
immutable: true
stringData:
  config.json: |
    {"platform": "github", "...": "Section 5.4"}
  env: |
    LOG_LEVEL=info
    LOG_FORMAT=json
    LOG_FILE=/tmp/plumbline/log.ndjson
    LOG_FILE_LEVEL=debug
    LOG_CONTEXT=<jobId>
    RENOVATE_CONFIG_FILE=/plumbline/job/config.json
    RENOVATE_REDIS_URL=rediss://plb-job-<jobId>:<password>@depot-kv.plumbline.svc:6379
    URL_REPLACE_0_FROM=https://github.com/
    URL_REPLACE_0_TO=https://depot-http.plumbline.svc:8443/m/github.com/
    OSV_OFFLINE_DATABASE_URL=https://depot-http.plumbline.svc:8443/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip
    PLUMBLINE_JOB_ID=<jobId>
    PLUMBLINE_REPO_CACHE_FILE=/tmp/renovate/cache/renovate/repository/github/coderpunch/h3xinfra-apps.json
    PLUMBLINE_CACHE_RESTORE_TIMEOUT=30
    PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=3
    PLUMBLINE_REPORT_FILE=/tmp/plumbline/report.json
    PLUMBLINE_LOG_MAX_BYTES=134217728
    PLUMBLINE_REPORT_MAX_BYTES=16777216
    PLUMBLINE_CACHE_MAX_BYTES=33554432
    PLUMBLINE_DISK_WARN_THRESHOLD=70
    PLUMBLINE_DISK_FILTERS=/dev/**
  job-token: <256 random bits, base64url>
  job-api: https://plumbline-api.plumbline.svc:8444
  ca.crt: |
    -----BEGIN CERTIFICATE-----
    <PEM text of the internal CA file of the controller; one or more certificates>
    -----END CERTIFICATE-----
  redact: |
    <job token>
    <preset token, if the tenant has presetRepositories (Section 5.5.8)>
    <Valkey password>
    <job API token>
    <each secret value of the tenant, one for each line>
  preset-token: <preset token; only if the tenant has presetRepositories (Section 5.5.8)>
```

The `URL_REPLACE_*` and `OSV_OFFLINE_*` lines are examples. [Section 6.8](06-depot.md) gives the real list. The three size caps are the initial limits of the job API ([Section 7.5](07-api-reporting-events.md)). Their settings are `limits.uploads.logMaxBytes` (128 MiB), `limits.uploads.reportMaxBytes` (16 MiB) and `depot.state.maxBytes` (32 MiB, 33554432 bytes). Test T10 measures the log size.

`LOG_FILE_LEVEL=debug` is a fixed line. The statistics lines that the ingest reads are at level `debug`: `Package cache statistics`, `Datasource cache statistics`, `HTTP statistics` and `HTTP cache statistics` (renovate/lib/util/stats.ts:L280, L419, L557, L676). The line `PR created` is also at `debug` (renovate/lib/modules/platform/github/index.ts:L2061-L2064). A pool cannot change the line, because `pools[].env` does not accept the name ([Section 9.2](09-configuration.md)).

### 5.2.5 Secret keys

This is the job Secret contract I-01 (design Part C.1, U-13):

| Key | Reader | Content |
| --- | --- | --- |
| `config.json` | The CLI, through `RENOVATE_CONFIG_FILE` | The global configuration of this one run (Section 5.4). It contains the job token and, if the tenant has `presetRepositories`, the preset token (Section 5.5.8). |
| `env` | The wrapper | `KEY=VALUE` lines. The wrapper exports the allowlisted names and keeps the `PLUMBLINE_*` names for itself (Section 5.3). A value cannot contain a line break. |
| `job-token` | The wrapper | The job API token. The table `job_token` keeps only its SHA-256 hash ([Section 3.2](03-data-model.md)). |
| `job-api` | The wrapper | The base URL of the job API. |
| `ca.crt` | The wrapper; Node.js through `NODE_EXTRA_CA_CERTS` | The PEM text of the internal CA file of the controller (`server.internalCaFile`, [Section 9.2](09-configuration.md)). The controller copies the file as it is at each dispatch. The file can hold more than one certificate: the old and the new CA during a change. It is public data. (ADR-027) |
| `redact` | The wrapper | The exact secret values of this job, one for each line. The controller uses the same list for the stdout chunks (Section 5.11). The wrapper replaces these values in the debug log and the report before the upload (Section 5.3). |
| `preset-token` | The controller, at adoption (Section 5.10) | The preset token, one line. Only a job with a preset token has this key (Section 5.5.8). The wrapper does not read it. (Design decision.) |

This table is the list of the job-internal `PLUMBLINE_*` names. The controller writes them into the `env` key, except three names that the table marks. They exist only in the job VM. They are not settings of the Plumbline roles. [Section 9.3](09-configuration.md) links to this table.

| Name | Value | Source |
| --- | --- | --- |
| `PLUMBLINE_JOB_DIR` | `/plumbline/job`, the mount of the job Secret. It is the only `env` entry of the Pod spec, not a line of the `env` key. | Fixed (Section 5.2.2) |
| `PLUMBLINE_MODE` | `validate` in the Pod spec of a configuration check Pod (Section 5.16). A job Pod does not have the name, and the wrapper then uses the mode `job`. It is an `env` entry of the Pod spec, not a line of the `env` key. | Fixed (Section 5.16) |
| `PLUMBLINE_JOB_ID` | The job ID | The job row |
| `PLUMBLINE_REPORT_FILE` | `/tmp/plumbline/report.json`, equal to `reportPath` | Fixed (Section 5.4.1) |
| `PLUMBLINE_REPO_CACHE_FILE` | `<cacheDir>/renovate/repository/github/<org>/<repo>.json`, the `local` file of the CLI (renovate/lib/util/cache/repository/common.ts:L6-L13). The controller leaves out the line if the pool sets `depot.state: false`. | `pools[].depot.state` |
| `PLUMBLINE_LOG_MAX_BYTES` | Cap of `PUT /job/v1/log`, initial `134217728` | `limits.uploads.logMaxBytes` |
| `PLUMBLINE_REPORT_MAX_BYTES` | Cap of `PUT /job/v1/report`, initial `16777216` | `limits.uploads.reportMaxBytes` |
| `PLUMBLINE_CACHE_MAX_BYTES` | Cap of `PUT /job/v1/repo-cache`, initial `33554432` | `depot.state.maxBytes` |
| `PLUMBLINE_CACHE_RESTORE_TIMEOUT` | Time limit in seconds of `GET /job/v1/repo-cache`, initial `30`. The controller writes it with `PLUMBLINE_REPO_CACHE_FILE`. | `depot.state.restoreTimeout` |
| `PLUMBLINE_CACHE_UPLOAD_ATTEMPTS` | The most tries of `PUT /job/v1/repo-cache` before the upload deadline of Section 5.3.3, initial `3`. The controller writes it with `PLUMBLINE_REPO_CACHE_FILE`. | `depot.state.uploadAttempts` |
| `PLUMBLINE_DISK_FILTERS` | The disk filter, entries separated by spaces | `limits.diskUsage.filter` |
| `PLUMBLINE_DISK_WARN_THRESHOLD` | The warning threshold in percent | `limits.diskUsage.warnThresholdPercent` |
| `PLUMBLINE_RELEASE` | The Plumbline release. It is a build argument of the job image, not a line of the `env` key. It sets the label `plumbline.h3x.cat/release` (Section 5.3.1). | CI of the job image |

Rules for the Secret:

- `immutable: true`. The kubelet then does not watch it. (Inference: the patch of `metadata.ownerReferences` still works on an immutable Secret, because the rule covers only the data. The M1 integration test checks it.)
- The controller reads the job token from the key `token` of `config.json` and the preset token from the Secret key `preset-token` again, to revoke them after a restart (Section 5.10). Thus it must revoke before it deletes the Pod and the Secret.
- No other object holds the job token or the preset token. PostgreSQL does not hold them (ADR-008).
- The `redact` key adds no new secret to the VM. All its values are also in `config.json`, `env` or `job-token`.
- The `preset-token` key adds no new secret to the VM. Its value is also in `config.json` and in `redact`.

### 5.2.6 Create order

The order is Secret, Pod, then the patch (r3 §5.1):

1. A Pod that waits for an absent Secret volume fails its mount and backs off. Thus the Secret comes first.
2. An ownerReference needs the UID of the Pod. Thus the patch comes after the Pod create.
3. If the controller stops between step 1 and step 3, adoption finds a Secret without an owner. It revokes the token from that Secret and deletes the Secret (Section 5.10).

Sources: design Part C.1, C.4; ADR-006, ADR-007, ADR-008, ADR-019, ADR-025, ADR-027, ADR-033; U-13; renovate-ce-ee/docs/read-only-fs.md:L17-L19; renovate/tools/docker/bin/renovate:L8-L11; r3 §2.1, §4.6, §5.1, §5.2; P2 §5.3, §5.5; renovate/tools/docker/bin/renovate-entrypoint.sh:L8-L14; renovate/tools/docker/Dockerfile:L93-L121; Renovate spec Section 5.2; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L23-L26; h3xinfra@d70d0fb:playbooks/01-k3s/registries.yml:L1-L31; https://kubernetes.io/docs/concepts/scheduling-eviction/topology-spread-constraints/, https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/ (accessed 2026-11-28); renovate/lib/util/cache/repository/common.ts:L6-L13; renovate/lib/util/stats.ts:L280-L676; renovate/lib/modules/platform/github/index.ts:L2061-L2064.

## 5.3 Job image and wrapper

### 5.3.1 Image

The job image is `ghcr.io/coderpunch/plumbline-job:<renovate-version>` (ADR-007). It is the default (slim) Renovate image with two additions. It has no CA of a deployment, so one image works for each deployment (ADR-027). The Dockerfile is `images/job/Dockerfile` of the Plumbline repository. Its build context is the directory `images/`.

```dockerfile
# syntax=docker/dockerfile:1
# Renovate updates this digest through a normal pull request. It never automerges it.
FROM ghcr.io/renovatebot/renovate:45.3.2@sha256:d0358088501c7665688673c8932474b02517941703a16e970e8b4fcf235299cb

ARG PLUMBLINE_RELEASE
# No CA of a deployment in the image. The wrapper reads the internal CA of
# depot-kv, depot-http and the job API from the job Secret at run time (ADR-027).
COPY --chmod=0555 job/plumbline-job.sh /usr/local/sbin/plumbline-job
ENV RENOVATE_X_EXEC_GPID_HANDLE=true
LABEL plumbline.h3x.cat/renovate-version="45.3.2" \
      plumbline.h3x.cat/job-protocol="1" \
      plumbline.h3x.cat/release="${PLUMBLINE_RELEASE}" \
      plumbline.h3x.cat/dockerfile="https://github.com/coderpunch/plumbline/blob/main/images/job/Dockerfile"
USER 12021
```

| Addition | Reason | Source |
| --- | --- | --- |
| `RENOVATE_X_EXEC_GPID_HANDLE=true` | The CLI then stops the full process group of a child that it stops (EE-072). | renovate/lib/util/exec/common.ts:L261-L268 |
| The wrapper `/usr/local/sbin/plumbline-job` | Section 5.3.4. It changes only with a new image digest. The wrapper is in `sbin`, not in `bin`: in the upstream image `/usr/local/bin` is a symbolic link to `/opt/containerbase/bin`, and the emptyDir volume `containerbase` of the job Pod (Section 5.2.2) hides that directory. (Docker test of the M1 job image, 2026-11-29.) | ADR-007 |
| User `12021` again | The upstream image user. | renovate/tools/docker/Dockerfile:L120-L121 |

Rules:

- The image keeps the upstream labels `org.opencontainers.image.source`, `org.opencontainers.image.licenses` and `org.opencontainers.image.version` (renovate/tools/docker/Dockerfile:L87-L89, L116-L118). The CLI stays AGPL-3.0 and unchanged (ADR-018).
- CI builds the image for `linux/amd64` only, because Kata runs only on the amd64 nodes. CI builds and attests it on the ARC Kata runners, as `ghcr.io/coderpunch/h3xinfra-runner` (ADR-007; context.md).
- CI checks that `plumbline.h3x.cat/renovate-version` equals the inherited `org.opencontainers.image.version` and the tag.
- The image holds no CA of a deployment (ADR-027). The internal CA comes to each job at run time, in the key `ca.crt` of the job Secret (Section 5.2.5). The wrapper makes the CA bundle from it (Section 5.3.3).
- A change of the internal CA needs no image build. The owner puts the old and the new certificate into the CA file of the controller, changes the leaf certificates and then removes the old certificate. [Section 11.8](11-security.md) gives the CA lifetime and the steps.
- The system trust store of the image stays that of the upstream image. It holds only public CAs.
- A pool can use the full image `ghcr.io/coderpunch/plumbline-job:<version>-full` as an opt-in (EE-071). The same Dockerfile builds it from the `-full` upstream tag. The admission policy allows it only for the pools in its list (Section 5.8). Such a pool gets `binarySource: global` (Section 5.4).

### 5.3.2 Version check

One CLI version is pinned for each Plumbline release. It equals the `RENOVATE_VERSION` of the CI of the coderpunch repositories (Renovate spec Section 10.4 R8). A pool can pin another digest (EE-073).

The Dockerfile of Section 5.3.1 uses `45.3.2`, the newest CLI release on 2026-11-28 (Renovate spec Section 1). On that date, the CI pins an older version: `RENOVATE_VERSION=44.258.1` in `tests/tool-versions.env:L28` of h3xinfra-private. The Renovate spec names `44.261.1` for the CI of coderpunch. The first Plumbline release must make the two pins equal. Major version 45 is a new major for the CI. The controller checks each pool image before the first dispatch to it (EE-061, U-38):

1. At start and after each change of the configuration, the controller reads three objects of each pool image. These are the OCI index, the `linux/amd64` manifest and the image configuration. It uses the registry API of `ghcr.io` without credentials. Version 1 has no registry token (design decision, ADR-035). A later version can add registry credentials with their own design.
2. It reads the labels `plumbline.h3x.cat/job-protocol` and `plumbline.h3x.cat/renovate-version`. It keeps no other label. For the memory of the controller, an object has at most 4 MiB and a label at most 256 bytes (initial). The controller looks for the `linux/amd64` manifest in the first 1,000 entries of the index (initial). An image that needs more does not pass the check. (Design decision, ADR-040.)
3. The pool is usable only if these three conditions are true:
   - The job protocol equals the protocol of the release. Version `1` is the contract of this part.
   - The major CLI version is one that the release supports. The release notes name the supported majors.
   - The tag of the reference equals the label.
4. Else the controller marks the pool `image-refused`. It claims no job for that pool and raises an alert. The jobs of the pool wait in the queue. An image that the registry does not give without credentials also gets this state. Its message tells that the image needs credentials.
5. The controller keeps the result for each digest in memory. The digest pins the content, so the result does not change.
6. The controller leader writes the result into the `pool_state` row of the pool: `image`, `renovate_version` and `image_state` ([Section 3.2.14](03-data-model.md)). `GET /plumbline/v1/pools` reads it ([Section 7.4](07-api-reporting-events.md); design decision, ADR-037).

`GET /system/v1/status` reports the CLI version of the pool `default` as `renovateVersion` ([Section 7.3](07-api-reporting-events.md)).

### 5.3.3 Wrapper steps and exit codes

The wrapper is a bash script of approximately 200 lines. It has two modes. The Pod `env` entry `PLUMBLINE_MODE` selects the mode: `job` (also when the name is absent) or `validate`. Any other value stops the container with exit code 80. In the mode `validate`, the wrapper does only the configuration check of Section 5.16 and stops. In both modes, the wrapper first sets `HOME` to `/tmp/home` and makes that directory (ADR-033). In the mode `job`, it does only these steps (ADR-006, ADR-007):

1. It reads `/plumbline/job/env`. It exports the allowlisted names. It keeps the `PLUMBLINE_*` names as its own settings. Any other name stops the job with exit code 80. Then it makes the CA bundle and exports the five CA names (rules below, ADR-027).
2. It waits until no IPv6 address is tentative, at most 10 s. It reads the flag `0x40` (`IFA_F_TENTATIVE`) in `/proc/net/if_inet6`.
3. It connects to `depot-kv` with TLS, sends the `AUTH` of the job user and one `PING`, and reads the answers, all in 2 s. Without both right answers, it removes `RENOVATE_REDIS_URL` and logs one line. The job then runs with the file cache of the CLI ([Section 6.8](06-depot.md)).
4. It gets the repository cache from `GET /job/v1/repo-cache` with a timeout of 30 s (`PLUMBLINE_CACHE_RESTORE_TIMEOUT`). The timeout applies to the GET with all its new tries, so a job API that does not answer delays the CLI start by at most this time. It writes the file to the `local` path of the CLI (Renovate spec Section 5.7). A `404` means that no cache exists. Another error gives a warning, and the run starts cold. Without `PLUMBLINE_REPO_CACHE_FILE`, the wrapper skips this step and the cache upload ([Section 6.2](06-depot.md)).
5. It runs `/usr/local/sbin/renovate` and keeps its exit code. If `RENOVATE_NODE_OPTIONS` has a value, the CLI process gets it as `NODE_OPTIONS`. This is the EE meaning of the name (EE-070; renovate-ce-ee/docs/tls.md:L293-L298). The OSS image does not read `RENOVATE_NODE_OPTIONS` (renovate/tools/docker/bin/renovate:L13). A SIGTERM before this step ends the wrapper with 143 and no upload. If the SIGTERM comes after this check and before the start of the CLI, the wrapper sends SIGTERM again to its process group, so that the CLI and its child processes stop.
6. It measures the two work disks with `df`. It logs a warning for each disk above the threshold (EE-068).
7. It uploads, in this order, each with a size cap: the disk data, the debug log, the report, and the repository cache. Before the upload of the debug log and the report, it replaces each value of the Secret key `redact` with `**redacted**`. If this step fails, that file does not go up. A report that is larger than its cap after this step does not go up. A SIGTERM does not stop the helpers that make a body (`stat`, `tail`, `cp`, the redaction, `sha256sum`, `gzip`). They run in a subshell that ignores SIGTERM, and Node.js runs in its own session. The wrapper checks the compressed body before the upload. If the body is not ready, the wrapper makes it again once, then skips the upload with a warning. The cache goes up only after exit code 0 or a `Repository finished` line, and never after SIGTERM (P3 §5.5). A SIGTERM during the cache step stops the upload of the cache: after the signal, the wrapper starts no try and no new try. The hash that finds an unchanged cache runs in the subshell that ignores SIGTERM. If this hash fails, the cache does not go up. An unchanged cache does not go up.
8. It exits with the exit code of the CLI, or with 143 after SIGTERM.

Each upload has the header `Plumbline-Content-SHA256` with the SHA-256 of the decoded body. The job API checks it for the repository cache (Section 6.2). The four uploads share one deadline: 300 s after the start of step 7. After SIGTERM, the deadline is 20 s after the wrapper got the signal, if that is earlier. Each try of an upload ends at the deadline. After a timeout, a connection error, `408`, `429` or a `5xx` answer, the wrapper tries the upload again after 2 s, 4 s, 8 s, then each 15 s, until the deadline. The repository cache has at most `PLUMBLINE_CACHE_UPLOAD_ATTEMPTS` tries in this time. Other answers get no new try. The job API answers `400` with the code `invalid-body` for a report or a repository cache whose format it cannot read. It answers `422` only for a `Plumbline-Content-SHA256` value that does not match ([Section 7.5](07-api-reporting-events.md)). The wrapper logs each answer that is not `2xx` and continues.

The allowlist of exported names is the I-01 list (design Part C.1):

```text
^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$
```

`RENOVATE_NODE_ARGS` is a key of `pools[].env` (ADR-033). The launcher `/usr/local/sbin/renovate` of the image reads it and gives its values to Node.js as arguments (Renovate spec Section 5.1). EE sets it from the chart value `mendRnvWorkerNodeArgs` (Renovate spec Section 7.17).

The internal CA comes at run time (ADR-027). The job image has no CA of a deployment. These rules apply:

- Before its first connection, the wrapper writes the bundle `/tmp/plumbline-ca-bundle.crt`. The bundle is the system bundle `/etc/ssl/certs/ca-certificates.crt` of the image, then the Secret key `ca.crt`.
- The wrapper exports `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and `REQUESTS_CA_BUNDLE` with the path of the bundle. It exports `NODE_EXTRA_CA_CERTS` with the path `/plumbline/job/ca.crt`.
- These five names are fixed names of the wrapper. They are not on the allowlist, so `pools[].env` and a tenant file cannot set them.
- Only these clients connect to an internal host and need the CA: the wrapper (`curl` to the job API), the CLI (Node.js: `depot-kv` and the Merge Confidence path of `depot-http`), the tool installs of Containerbase and the `osv-offline` download (`depot-http`).
- Package managers connect to public hosts. They use the public CAs of the bundle or of the system store.
- The CLI gives `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS` and `GIT_SSL_CAINFO` to its child processes (Renovate spec Section 5.9). Thus, a tool install gets the bundle. (Inference: the `curl` of a tool install reads `SSL_CERT_FILE`.)
- The init container `prepare` connects to no host. It needs no CA.
- A test must show that each of these clients completes the TLS handshake with the run-time CA ([Section 13.2](13-testing-milestones.md)). If a client ignores the settings, a new image release adds the setting of that client to the wrapper. (Design decision.)

A new name needs a new wrapper, thus a new image digest. `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` are on the list for `pools[].outboundProxy` (EE-012, [Section 6.8](06-depot.md), [Section 9.2](09-configuration.md)). The CLI reads them (renovate/lib/proxy.ts:L7-L40). The controller writes them only for a pool with `outboundProxy`.

The pattern `RENOVATE_X_[A-Z0-9_]+` is wider than the accepted names. The pinned CLI converts some `RENOVATE_X_*` names to configuration options, for example `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`. The configuration load refuses these names in `pools[].env` and in `tenants[].jobEnvFile` ([Section 9.2](09-configuration.md), `pools`). Such a name could change a fixed key of Section 5.4.1, because the CLI merges the environment over the file. Thus the controller never writes such a name into the `env` key.

Exit codes of the container:

| Code | Source | Meaning |
| --- | --- | --- |
| 0 to 8 | The CLI | Renovate spec Sections 2.7 and 2.25, with `exitCodeForErrors: true`. |
| 80 | The wrapper | The job input is not usable. A file or a setting is absent, a line has no `=`, a name is not on the allowlist, or `PLUMBLINE_MODE` is not `job` or `validate`. The cause is a controller and a job image with different job protocols, or a job Secret that someone changed. The controller counts it and raises an alert (Section 5.9.3). |
| 128 + N | Signal N stopped the CLI | For example 137 for SIGKILL after a guest OOM. |
| 143 | The wrapper | Kubernetes sent SIGTERM: deadline, cancel, drain or eviction. |

Job code can choose its own exit code, also 80 or 143. The effect is at most one retry for its own repository (Section 5.9).

### 5.3.4 Wrapper script

```bash
#!/bin/bash
# /usr/local/sbin/plumbline-job: the wrapper of one Plumbline job (Plumbline spec Section 5.3).
# It runs as user 12021 under dumb-init (renovate-entrypoint.sh -> docker-entrypoint.sh).
set -u

readonly JOB_DIR="${PLUMBLINE_JOB_DIR:?PLUMBLINE_JOB_DIR is not set}"
readonly WORK=/tmp/plumbline
readonly EXPORT_RE='^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$'
readonly SETTING_RE='^PLUMBLINE_(JOB_ID|REPO_CACHE_FILE|REPORT_FILE|LOG_MAX_BYTES|REPORT_MAX_BYTES|CACHE_MAX_BYTES|CACHE_RESTORE_TIMEOUT|CACHE_UPLOAD_ATTEMPTS|DISK_WARN_THRESHOLD|DISK_FILTERS)$'

# One JSON line on stdout in the bunyan shape of the CLI (30 info, 40 warn, 50 error).
say() { printf '{"name":"plumbline-job","level":%d,"msg":"%s","time":"%s"}\n' "$1" "$2" "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)"; }

# dumb-init sends SIGTERM to the process group. The trap only records it and its time, at every step.
term=0 term_at=0
trap 'if [ "$term" -eq 0 ]; then term_at=$SECONDS; fi; term=1' TERM

# 0. HOME on the writable work disk (the root file system is read-only). Then the mode.
export HOME=/tmp/home
mkdir -p "$HOME" "$WORK"
readonly MODE="${PLUMBLINE_MODE:-job}"
if [ "$MODE" = validate ]; then
  # Configuration check (Section 5.16): no env file, no token, no network, no upload.
  [ -r "$JOB_DIR/config.json" ] || { say 50 "job input is not readable"; exit 80; }
  RENOVATE_CONFIG_FILE="$JOB_DIR/config.json" LOG_LEVEL=info \
    renovate-config-validator --strict > "$WORK/validate.out" 2>&1
  rc=$?
  cat "$WORK/validate.out"
  { tail -c 4096 "$WORK/validate.out" > /dev/termination-log; } 2>/dev/null
  [ "$term" -eq 1 ] && exit 143
  exit "$rc"
elif [ "$MODE" != job ]; then
  say 50 "PLUMBLINE_MODE is not job or validate"; exit 80
fi

# 1. Read the job input. Export only allowlisted names.
if [ ! -r "$JOB_DIR/env" ] || [ ! -r "$JOB_DIR/config.json" ] || [ ! -r "$JOB_DIR/job-token" ] || \
   [ ! -r "$JOB_DIR/job-api" ] || [ ! -r "$JOB_DIR/ca.crt" ]; then
  say 50 "job input is not readable"; exit 80
fi
while IFS= read -r line || [ -n "$line" ]; do
  [ -z "$line" ] && continue
  case "$line" in *=*) ;; *) say 50 "job env line has no ="; exit 80 ;; esac
  name="${line%%=*}"
  value="${line#*=}"
  if [[ "$name" =~ $EXPORT_RE ]]; then
    export "$name=$value"
  elif [[ "$name" =~ $SETTING_RE ]]; then
    printf -v "$name" '%s' "$value"
  else
    say 50 "job env name is not allowed"; exit 80
  fi
done < "$JOB_DIR/env"
for v in PLUMBLINE_JOB_ID PLUMBLINE_REPORT_FILE PLUMBLINE_LOG_MAX_BYTES \
         PLUMBLINE_REPORT_MAX_BYTES PLUMBLINE_CACHE_MAX_BYTES LOG_FILE; do
  [ -n "${!v:-}" ] || { say 50 "job setting $v is absent"; exit 80; }
done
JOB_API="$(cat "$JOB_DIR/job-api")"
readonly JOB_API
auth() { printf 'Authorization: Bearer %s\n' "$(cat "$JOB_DIR/job-token")"; }
mkdir -p "$WORK"

# 1b. CA bundle, before the first connection (ADR-027): the public CAs of the image
#     plus the internal CA of the deployment from the job Secret. The env file cannot
#     set these five names, because they are not on the allowlist.
readonly CA_BUNDLE=/tmp/plumbline-ca-bundle.crt
{ cat /etc/ssl/certs/ca-certificates.crt; printf '\n'; cat "$JOB_DIR/ca.crt"; } > "$CA_BUNDLE" \
  || { say 50 "CA bundle is not written"; exit 80; }
export SSL_CERT_FILE="$CA_BUNDLE" CURL_CA_BUNDLE="$CA_BUNDLE"
export GIT_SSL_CAINFO="$CA_BUNDLE" REQUESTS_CA_BUNDLE="$CA_BUNDLE"
export NODE_EXTRA_CA_CERTS="$JOB_DIR/ca.crt"

# 2. Wait for the end of IPv6 DAD (IFA_F_TENTATIVE = 0x40), at most 10 s.
dad_wait() {
  local i addr idx plen scope flags dev busy
  [ -r /proc/net/if_inet6 ] || return 0
  for ((i = 0; i < 100; i++)); do
    busy=0
    while read -r addr idx plen scope flags dev; do
      if (( 0x$flags & 0x40 )); then busy=1; fi
    done < /proc/net/if_inet6
    [ "$busy" -eq 0 ] && return 0
    sleep 0.1
  done
  say 40 "an IPv6 address is still tentative after 10 s"
}
dad_wait

# 3. Check depot-kv: TLS, the login of this job and one PING, in 2 s. Without the right answer,
#    the CLI uses its file cache (Section 6.8): with the URL, it would try to connect for ever.
#    A server that refuses the client still accepts the TCP connection, so TCP alone says nothing.
kv_answers() {
  timeout --foreground 10 /usr/local/renovate/node -e '
    const url = new URL(process.env.RENOVATE_REDIS_URL);
    const [user, password] = [url.username, url.password].map(decodeURIComponent);
    setTimeout(() => process.exit(1), 2000);
    let answer = "";
    const socket = require("tls").connect({ host: url.hostname, port: url.port }, () =>
      socket.write(`AUTH ${user} ${password}\r\nPING\r\n`));
    socket.on("data", (d) => { if ((answer += d) === "+OK\r\n+PONG\r\n") process.exit(0); });
    socket.on("error", () => process.exit(1)).on("close", () => process.exit(1));' 2>/dev/null
}
if [ -n "${RENOVATE_REDIS_URL:-}" ] && ! kv_answers; then
  unset RENOVATE_REDIS_URL
  say 40 "plumbline: depot-kv not reachable, file cache in use"
fi

# 4. Get the repository cache, if the pool uses depot-state. HTTP 404 means that no cache exists.
# depot.state.restoreTimeout and depot.state.uploadAttempts (Section 6.2 steps 1 and 6)
# come with the cache file; the image has no own default.
restored_sha=""
if [ -n "${PLUMBLINE_REPO_CACHE_FILE:-}" ]; then
  [[ "${PLUMBLINE_CACHE_RESTORE_TIMEOUT:-}" =~ ^[0-9]+(\.[0-9]+)?$ ]] && \
    [[ "${PLUMBLINE_CACHE_UPLOAD_ATTEMPTS:-}" =~ ^[1-9][0-9]*$ ]] || \
    { say 50 "job settings of the repository cache are absent or not valid"; exit 80; }
  # The time limit is for the GET with its new tries: curl applies --max-time to each try.
  code="$(timeout --foreground "$PLUMBLINE_CACHE_RESTORE_TIMEOUT" \
    curl -sS --proto '=https' --max-time "$PLUMBLINE_CACHE_RESTORE_TIMEOUT" --retry 2 --retry-connrefused --compressed \
    -H @<(auth) -o "$WORK/cache.in" -w '%{http_code}' "$JOB_API/job/v1/repo-cache")" || code=000
  case "$code" in
    200) mkdir -p "$(dirname "$PLUMBLINE_REPO_CACHE_FILE")" && mv "$WORK/cache.in" "$PLUMBLINE_REPO_CACHE_FILE"
         restored_sha="$(sha256sum "$PLUMBLINE_REPO_CACHE_FILE" | cut -d' ' -f1)" ;;
    404) rm -f "$WORK/cache.in" ;;
    *)   rm -f "$WORK/cache.in"; say 40 "repository cache GET failed with HTTP $code; the run starts cold" ;;
  esac
fi

# 5. Run the CLI, unless SIGTERM came first. The CLI also gets the SIGTERM of the group.
#    RENOVATE_NODE_OPTIONS replaces NODE_OPTIONS for the CLI only (EE-070).
if [ "$term" -eq 1 ]; then say 40 "SIGTERM before the CLI start"; exit 143; fi
if [ -n "${RENOVATE_NODE_OPTIONS:-}" ]; then
  NODE_OPTIONS="$RENOVATE_NODE_OPTIONS" /usr/local/sbin/renovate &
else
  /usr/local/sbin/renovate &
fi
pid=$!
# A SIGTERM after the check above and before the fork reached the group before the CLI existed.
# Send it again to the whole group: the launcher runs Node.js as its child. The trap records it again.
if [ "$term" -eq 1 ]; then kill -TERM 0 2>/dev/null; fi
rc=0
wait "$pid" || rc=$?
while [ "$rc" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
  rc=0
  wait "$pid" || rc=$?
done

# 6. Measure the two work disks and warn above the threshold (EE-068, U-52).
#    A filter that starts with ^ is a regular expression; other filters are globs.
read -ra filters <<< "${PLUMBLINE_DISK_FILTERS:-}"
disks=""
while read -r src tgt size used pcent; do
  pct="${pcent%\%}"
  disks="${disks:+$disks,}{\"source\":\"$src\",\"target\":\"$tgt\",\"sizeBytes\":$size,\"usedBytes\":$used,\"usedPercent\":$pct}"
  match=0
  for f in "${filters[@]}"; do
    if [[ "$f" == ^* ]]; then [[ "$src" =~ $f ]] && match=1; else [[ "$src" == $f ]] && match=1; fi
  done
  if [ "$match" -eq 1 ] && [ "${PLUMBLINE_DISK_WARN_THRESHOLD:-0}" -gt 0 ] && [ "$pct" -gt "$PLUMBLINE_DISK_WARN_THRESHOLD" ]; then
    say 40 "disk use of $tgt is $pct percent, over $PLUMBLINE_DISK_WARN_THRESHOLD percent"
  fi
done < <(df --output=source,target,size,used,pcent -B1 /tmp /opt/containerbase | tail -n +2)
sig=false; [ "$term" -eq 1 ] && sig=true
printf '{"exitCode":%d,"sigterm":%s,"disks":[%s]}\n' "$rc" "$sig" "$disks" > "$WORK/stats.json"

# 7. Upload the results with size caps. The job API applies the same caps. The uploads share one
#    deadline: 300 s after the start of this step, or 20 s after SIGTERM if that is earlier.
readonly UPLOAD_END=$((SECONDS + 300))
upload_left() { # sets left to the seconds until the shared deadline of the uploads (no subshell)
  local end="$UPLOAD_END"
  if [ "$term" -eq 1 ] && [ $((term_at + 20)) -lt "$end" ]; then end=$((term_at + 20)); fi
  left=$((end - SECONDS))
}
# dumb-init sends SIGTERM to the whole process group, and a helper that it stops leaves a cut
# file (a cut gzip stream gets HTTP 400 and no new try). So the helpers that make the body run
# in a subshell that ignores SIGTERM, and Node.js, which resets that at its start, in its own
# session. wait returns at the signal, so the trap records its time at once.
shielded() { # $@ a function or a command; returns its exit code
  local pid rc=0
  ( trap '' TERM; "$@" ) &
  pid=$!
  wait "$pid" || rc=$?
  while [ "$rc" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
    rc=0
    wait "$pid" || rc=$?
  done
  return "$rc"
}
# redact replaces each line of the Secret key redact with **redacted**, the text of the CLI.
# Node.js is the runtime of the CLI in the image (renovate/tools/docker/Dockerfile:L99-L102).
redact() { # $1 file, changed in place
  [ -s "$JOB_DIR/redact" ] || return 0
  setsid -w /usr/local/renovate/node -e '
    const fs = require("fs");
    // Longest first: a value that is a part of a longer value must not cut the longer one.
    const values = fs.readFileSync(process.argv[1], "utf8").split("\n").filter((v) => v.length >= 8)
      .sort((a, b) => b.length - a.length);
    let text = fs.readFileSync(process.argv[2], "utf8");
    for (const v of values) text = text.split(v).join("**redacted**");
    fs.writeFileSync(process.argv[2], text);' "$JOB_DIR/redact" "$1"
}
prepare() { # $1 API path, $2 file, $3 cap in bytes, $4 options. It writes put.gz and put.sha.
             # Exit 0: ready; 3: ready and cut (Plumbline-Truncated); 4: skipped, with a warning;
             # 5: a helper failed.
  local path="$1" file="$2" cap="$3" opts="$4" size trunc=0
  size="$(stat -c %s "$file")" || return 5
  # A cut can fall inside a line and inside a redact value. No value holds a line feed,
  # so the kept end starts after the first line feed: it holds no part of a cut value.
  if [ "$size" -gt "$cap" ]; then
    if [[ "$opts" != *" tail "* ]]; then say 40 "upload $path skipped: over the size cap"; return 4; fi
    tail -c "$cap" "$file" | tail -n +2 > "$WORK/put.raw"
    [ "${PIPESTATUS[*]}" = "0 0" ] || return 5
    trunc=1
  else
    cp "$file" "$WORK/put.raw" || return 5
  fi
  if [[ "$opts" == *" redact "* ]] && ! redact "$WORK/put.raw"; then
    say 40 "upload $path skipped: the redaction failed"; return 4
  fi
  # **redacted** is longer than a value of 8 to 11 bytes: the redacted text can pass the cap.
  size="$(stat -c %s "$WORK/put.raw")" || return 5
  if [ "$size" -gt "$cap" ]; then
    if [[ "$opts" != *" tail "* ]]; then say 40 "upload $path skipped: over the size cap"; return 4; fi
    tail -c "$cap" "$WORK/put.raw" | tail -n +2 > "$WORK/put.cut"
    [ "${PIPESTATUS[*]}" = "0 0" ] && mv "$WORK/put.cut" "$WORK/put.raw" || return 5
    trunc=1
  fi
  if [ ! -s "$WORK/put.raw" ]; then say 40 "upload $path skipped: no whole line in the kept end"; return 4; fi
  sha256sum "$WORK/put.raw" | cut -d' ' -f1 > "$WORK/put.sha"
  [ "${PIPESTATUS[*]}" = "0 0" ] || return 5
  gzip -c "$WORK/put.raw" > "$WORK/put.gz" && gzip -t "$WORK/put.gz" || return 5
  return $((trunc * 3))
}
put() { # $1 API path, $2 file, $3 cap in bytes, $4 options: "tail" keeps the end of a large file, "redact",
         # "noterm" makes no try after SIGTERM; $5 tries (default 0: no limit but the deadline). Only
         # a timeout, a connection error and 408/429/5xx get a new try, after 2 s, 4 s, 8 s, then each 15 s.
  local path="$1" file="$2" cap="$3" opts=" ${4:-} " tries="${5:-0}" sha left try=0 pause=2 code=000 prep made=0 extra=()
  [ -s "$file" ] || return 0
  # A failed preparation (a helper that failed or was stopped) runs again once.
  while prep=0; shielded prepare "$path" "$file" "$cap" "$opts" || prep=$?; [ "$prep" -ne 0 ] && [ "$prep" -ne 3 ]; do
    made=$((made + 1))
    upload_left
    if [ "$prep" -eq 4 ] || [ "$made" -ge 2 ] || [ "$left" -le 0 ]; then
      rm -f "$WORK/put.raw" "$WORK/put.cut" "$WORK/put.sha" "$WORK/put.gz"
      [ "$prep" -eq 4 ] || say 40 "upload $path skipped: the preparation of the file failed"
      return 0
    fi
  done
  [ "$prep" -eq 3 ] && extra=(-H 'Plumbline-Truncated: true')
  read -r sha < "$WORK/put.sha"
  while upload_left; [ "$left" -gt 0 ]; do
    if [[ "$opts" == *" noterm "* ]] && [ "$term" -eq 1 ]; then code=sigterm; break; fi
    try=$((try + 1))
    code="$(curl -sS --proto '=https' --max-time "$left" \
      -H @<(auth) -H 'Content-Type: application/octet-stream' -H 'Content-Encoding: gzip' \
      -H "Plumbline-Content-SHA256: $sha" "${extra[@]}" \
      -T "$WORK/put.gz" -o /dev/null -w '%{http_code}' "$JOB_API$path")" || code=000
    case "$code" in 2??) break ;; 000|408|429|5??) ;; *) break ;; esac
    { [ "$tries" -eq 0 ] || [ "$try" -lt "$tries" ]; } && upload_left && [ "$left" -gt "$pause" ] || break
    sleep "$pause"
    pause=$((pause < 8 ? pause * 2 : 15))
  done
  rm -f "$WORK/put.raw" "$WORK/put.sha" "$WORK/put.gz"
  case "$code" in
    2??) ;;
    sigterm) say 40 "upload $path stopped: SIGTERM after $try tries" ;;
    *) say 40 "upload $path failed with HTTP $code after $try tries" ;;
  esac
}
put /job/v1/stats "$WORK/stats.json" 65536
put /job/v1/log "$LOG_FILE" "$PLUMBLINE_LOG_MAX_BYTES" "tail redact"
put /job/v1/report "$PLUMBLINE_REPORT_FILE" "$PLUMBLINE_REPORT_MAX_BYTES" redact
# The cache never goes up after SIGTERM: the hash runs shielded (a stopped hash would look like a
# change), and put with noterm makes no try after the signal, also no new try after a stopped curl.
cache_sha() { sha256sum "$PLUMBLINE_REPO_CACHE_FILE" | cut -d' ' -f1 > "$WORK/cache.sha"; [ "${PIPESTATUS[*]}" = "0 0" ]; }
if [ -n "${PLUMBLINE_REPO_CACHE_FILE:-}" ] && [ -s "$PLUMBLINE_REPO_CACHE_FILE" ] && [ "$term" -eq 0 ] && \
   { [ "$rc" -eq 0 ] || grep -q '"msg":"Repository finished"' "$LOG_FILE" 2>/dev/null; }; then
  if ! shielded cache_sha || ! read -r now < "$WORK/cache.sha"; then
    say 40 "upload /job/v1/repo-cache skipped: the hash of the file failed"
  elif [ "$now" = "$restored_sha" ]; then
    say 30 "repository cache did not change; no upload"
  else
    put /job/v1/repo-cache "$PLUMBLINE_REPO_CACHE_FILE" "$PLUMBLINE_CACHE_MAX_BYTES" noterm "$PLUMBLINE_CACHE_UPLOAD_ATTEMPTS"
  fi
fi

# 8. Exit with the code of the CLI, or with 143 after SIGTERM.
[ "$term" -eq 1 ] && exit 143
exit "$rc"
```

Notes on the script:

- The CLI writes its debug file as JSON lines unless `LOG_FILE_FORMAT=pretty`. It creates the directory of the file (renovate/lib/logger/bunyan.ts:L51-L84). The wrapper never sets `LOG_FILE_FORMAT`.
- The `Repository finished` line has `result`, `status`, `exitCode` and `durationMs` (renovate/lib/workers/repository/index.ts:L229-L240).
- The `depot-kv` check makes the job fail open. Without it, the CLI can wait for ever in its Redis connect (Section 6.8; test V2).
- The host parse of step 3 needs a URL of the form `rediss://<user>:<password>@<host>:<port>`. The controller always writes `RENOVATE_REDIS_URL` in this form (Section 5.2.4). A URL without `@` gives a wrong host, and the job then uses the file cache. (Design decision.)
- The CLI has no SIGTERM handler. The containerbase entrypoint ends with `exec dumb-init -- "$@"` (r3 §2.3). `dumb-init` sends SIGTERM to the process group of its child, so the CLI gets it too. Each helper of the wrapper in that group gets it as well. A helper that stops leaves a cut file, and a cut `gzip` stream gets `400` with no new try. Thus `shielded` runs the helpers of step 7 in a subshell that ignores SIGTERM. Node.js resets the signal dispositions at its start, so the redaction runs in its own session (`setsid -w`). `wait` returns at the signal, so the trap records the time of the signal at once. (M1 test: `images/job/test/wrapper_test.sh`.)
- curl applies `--max-time` to each try of `--retry`. Thus `timeout --foreground` limits the GET of step 4 with all its tries to `PLUMBLINE_CACHE_RESTORE_TIMEOUT`. With `--foreground`, the SIGTERM of the group still reaches `curl`.
- The image build stage uses `curl` on the same base image (r3 §5.3). (Inference: `curl`, `gzip`, `setsid`, `timeout` and GNU `df` are in the final image. M0 checks the pinned image.)
- The job API token reaches `curl` through a file descriptor, not through the argument list. Job code can read the Secret file anyway (Section 5.13).
- The redaction is the exact-value layer of [Section 7.6](07-api-reporting-events.md). `plumbline-api` holds no tenant secret values, so it redacts only by pattern. The CLI already redacts the secrets that it knows (Renovate spec Section 5.10). The wrapper skips values shorter than 8 characters, because they can match normal text. (Design decision.) The start check CHK-21 refuses a tenant secret value shorter than 8 characters ([Section 9.8](09-configuration.md)). [Section 11.7](11-security.md) gives the residual risk.
- A value with a character that JSON escapes, for example `"`, can stay in the debug log as its escaped form. (Inference: the job token, the Valkey password and the job API token have no such character.)
- The wrapper does not redact the repository cache. A change of the file breaks its `hash` field (renovate/lib/util/cache/repository/impl/base.ts:L80-L101).
- `/usr/local/renovate/node` is the Node.js binary of the CLI. The image also links it as `/bin/node` (renovate/tools/docker/Dockerfile:L99-L102). `NODE_OPTIONS` also applies to the redaction step.
- Step 0 sets `HOME` before each other step, in both modes (ADR-033). The CLI gives `HOME` to its child processes (Renovate spec Section 5.9). Thus, the tools write their user files to the `tmp` disk.
- The mode `validate` calls `renovate-config-validator` by its name. (Inference: the image has the binary on `PATH`, because it is in all distributions, Renovate spec Section 5.13. M0 checks the pinned image.)
- `/dev/termination-log` is the default termination message file of Kubernetes. The kubelet mounts it into the container, so the read-only root file system does not block the write. (Inference. The M1 test of Section 5.16 checks it in a Kata Pod.)

### 5.3.5 Disk use report

The wrapper logs a warning for each work disk above the threshold, as the EE Worker does (EE-068). It also sends the `df` data for `/tmp` and `/opt/containerbase` in `PUT /job/v1/stats`. `plumbline-api` treats the data as untrusted, applies the same rule and stores it ([Section 7.5](07-api-reporting-events.md)). The controller writes the two settings into the `env` file:

| Setting ([Section 9.2](09-configuration.md)) | Default | `env` line | Rule |
| --- | --- | --- | --- |
| `limits.diskUsage.filter` (`PLUMBLINE_DISK_USAGE_FILTER`) | `["/dev/**"]` | `PLUMBLINE_DISK_FILTERS`, entries separated by spaces | A glob, or a regular expression if the entry starts with `^` (design decision). (Inference: the block-plain disks show as `/dev/vd*` devices in the guest. T4 records the names.) |
| `limits.diskUsage.warnThresholdPercent` (`PLUMBLINE_DISK_USAGE_WARN_THRESHOLD`) | `70` (percent) | `PLUMBLINE_DISK_WARN_THRESHOLD` | A device above the threshold gives a warning. `0` turns the warning off (U-52). |

The wrapper measures the disks after the CLI ends. At the end of a run, the CLI deletes its clone of the repository, because `persistRepoData` is `false` by default (renovate/lib/workers/repository/index.ts:L204-L210; renovate/lib/config/options/index.ts:L1256-L1262). Thus, the values are a lower bound of the peak use. `plumbline-api` writes the largest `usedBytes` into `job_result.disk_used_bytes` ([Section 3.2](03-data-model.md)) and exports it as the disk metric of [Section 10.4](10-operations.md). Test T9 records the emptyDir use during the run ([Section 13.2](13-testing-milestones.md)) and sets the `sizeLimit` values. It also shows how far the end value is below the peak. (Not measured.)

### 5.3.6 Build and update rules

- One image build for each Renovate version, through a normal Renovate pull request in the Plumbline repository (ADR-007).
- Renovate never automerges the job image digest. A canary pool with one repository gets a new digest first ([Section 10.7](10-operations.md); P1 §13.1 R-7).
- The Renovate rule that updates the base digest also updates the label `plumbline.h3x.cat/renovate-version` and the tag.
- The file `renovate.json5` of the repository holds this rule. One pull request updates the FROM lines of `images/job/Dockerfile`, `images/job/Dockerfile.full` and `images/job-stub/Dockerfile`, the label `plumbline.h3x.cat/renovate-version` of both Dockerfiles, and the Dockerfile of Section 5.3.1. The test `images/test/renovate_config_test.sh` checks the rule with the pinned CLI. (Design decision.)
- The server image `ghcr.io/coderpunch/plumbline` is a different image. The job image contains no Plumbline server code.
- The server embeds only a derived extract of `renovate-global-schema.json` of the pinned CLI, not the full file. The script `tools/renovate-schema` reads the file from the pinned base image and writes `internal/config/renovate/global-schema-extract.json`. It also writes `internal/config/renovate/cli-names-extract.json`, which holds the datasource names (the keys of `dist/modules/datasource/api.js`) and the converted `RENOVATE_X_*` names (`dist/workers/global/config/parse/env.js`) of the pinned CLI. From M2, it also writes `internal/depot/kvadmin/namespaces-extract.json`, the namespace list of the package cache for the key count of [Section 6.10](06-depot.md) (ADR-036). CI makes the files again from the pinned image and fails on a difference. The same pull request that updates the base digest thus also updates the extracts ([Section 9.5](09-configuration.md), ADR-018). (Design decision.)
- The release workflow refuses to push an image with the label `plumbline.h3x.cat/stub="true"`. Only the stub job image of the tests has this label. CI and `kind` load the stub into the nodes. No workflow pushes it to a registry ([Section 13.1](13-testing-milestones.md), ADR-035).

Sources: ADR-006, ADR-007, ADR-018, ADR-025, ADR-027, ADR-033, ADR-035, ADR-036, ADR-037; EE-061, EE-068, EE-071, EE-072, EE-073; U-38, U-52; r2 §8.8; r3 §2.3, §5.3, §5.4; P2 §5.4; P3 §5.5; P1 §13.1; Renovate spec Sections 2.7, 2.25, 5.1, 5.7, 5.8, 5.9, 5.13, 7.17, 10.4; renovate/tools/docker/Dockerfile:L87-L121; renovate/tools/docker/bin/renovate:L13; renovate/lib/util/exec/common.ts:L261-L268; renovate/lib/logger/bunyan.ts:L51-L84; renovate/lib/workers/repository/index.ts:L204-L240; renovate/lib/config/options/index.ts:L1256-L1262; renovate/lib/proxy.ts:L7-L40; renovate/lib/util/cache/repository/impl/base.ts:L80-L101; renovate-ce-ee/docs/tls.md:L293-L298; tests/tool-versions.env:L28; design Part C.1; context.md.

## 5.4 Job configuration

`config.json` is the global configuration of one run. It is in the administrator trust tier. A `renovate.json` of the repository cannot set global-only options (Renovate spec Section 5.14). The CLI reads the file through `RENOVATE_CONFIG_FILE`. A file that does not parse gives exit code 1 (Renovate spec Section 2.7).

### 5.4.1 Fixed keys

The controller writes these keys. No configuration layer can set them (design Part C.6). The configuration load refuses a layer that names one of them.

| Key | Value | Reason |
| --- | --- | --- |
| `platform` | `github` | Platform adapter (ADR-017). M7 adds the other platforms. |
| `endpoint` | `https://api.github.com/` | EE-002, [Section 4.1](04-discovery-scheduling.md). |
| `token` | The job token | Section 5.5. |
| `username` | `coderpunch-plumbline[bot]` | The App bot login (Q13 placeholder). With `username` and `gitAuthor` set, the CLI skips its GraphQL `viewer` query (renovate/lib/modules/platform/github/index.ts:L262-L296; user.ts:L9-L28). |
| `gitAuthor` | `coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>` | The form of the CLI for a GitHub App (index.ts:L289-L295). The bot user ID comes from App Sync (EE-005, [Section 4.2](04-discovery-scheduling.md)). |
| `repositories` | `["<org>/<repo>"]` | One repository for each run. |
| `autodiscover` | `false` | EE-232. |
| `forkProcessing` | The effective value of `sync.forkProcessing` for the installation of the repository: `enabled` if the setting is empty | EE-022, [Section 4.3](04-discovery-scheduling.md). App Sync does not filter forks. The CLI decides about a fork. |
| `checkedBranches` | The merged list of the job, in the bounds below | EE-047. A global-only, experimental option (renovate/lib/config/options/index.ts:L3901-L3910). |
| `baseDir`, `cacheDir` | `/tmp/renovate`, `/tmp/renovate/cache` | The defaults (Renovate spec Section 5.2), pinned so that the cache path of the wrapper stays correct. |
| `binarySource` | `install`, or `global` for a full-image pool | EE-071; ADR-007. The pool image decides it. No layer sets it. |
| `internalHostAccess` | `block` | ADR-010. |
| `exitCodeForErrors` | `true` | The status map needs the exit codes 3 to 8 (Section 5.9). |
| `reportType`, `reportPath` | `file`, `/tmp/plumbline/report.json` | The report of the run (EE-063, EE-148). |
| `repositoryCache`, `repositoryCacheType` | `enabled`, `local` | `depot-state` brokers the file (ADR-009). |
| `redisPrefix` | `plb:<domainId>:` | ADR-009. One tenant is one trust domain ([Section 6.3](06-depot.md)). The URL with the job user is `RENOVATE_REDIS_URL` in `env`. |
| `cachePrivatePackages` | `true` | Only inside one trust domain (r2 §8.2 I5). |
| `cacheHardTtlMinutes` | `10080` | r2 §8.8. |
| `toolSettings.nodeMaxMemory` | The value of the size class (Section 5.6) | The limit in MiB for the Node.js child processes of the `npm` manager. The CLI ignores a repository value above the global value (renovate/lib/config/options/index.ts:L4075-L4083). |
| `prFooter` | Own text, for example `This pull request comes from Plumbline, an orchestrator for Renovate.` | The CLI default names "Mend Renovate CLI" (renovate/lib/config/options/index.ts:L2981-L2988; ADR-019). |
| `dryRun` | `full`, only for a job of a pool with `pools[].dryRun: full` ([Section 9.2](09-configuration.md)). Else the key is absent. | The dry-run stage before a cut-over ([Section 12.9.3](12-h3xinfra-deployment.md)). The job then writes no branch, pull request or repository cache. |
| `mergeConfidenceEndpoint` | `https://depot-http.plumbline.svc:8443/mc/`, the proxy in `depot-http`. Only when Merge Confidence is on for the tenant and the pool (`tenants[].mergeConfidence`, `pools[].depot.mergeConfidence`, [Section 9.2](09-configuration.md)). | OD-4, ADR-024; [Section 7.8](07-api-reporting-events.md). The Mend key never enters a VM. |
| `mergeConfidenceDatasources` | The list `depot.mergeConfidence.datasources`, written in layer 6 only when `mergeConfidenceEndpoint` is written. Else the key is absent. | The CLI marks the option global-only (renovate/lib/config/options/index.ts:L163-L182). [Section 7.8](07-api-reporting-events.md) has the controller write it. No `renovateConfig` layer can set it. (Design decision, ADR-039.) |
| Fixed host rules | Section 5.4.4 | ADR-009, ADR-010; OD-4. |

The configuration load also refuses these keys and options in every `renovateConfig` layer: `redisUrl`, `autodiscoverFilter`, `containerbaseDir`, `dryRun`, `writeDiscoveredRepos`, `dockerSidecarImage`, `globalExtends`, `inheritConfigTrusted`. Only the pool key `pools[].dryRun` gives `dryRun` (table above). They break the one-repository model or the trust split. `privateKey` and `secrets` come only from a tenant Secret (Section 5.5).

These keys have a default that only a pool can change, through the policy of Section 5.4.5: `allowScripts: false`, `allowedCommands: []`, `allowedUnsafeExecutions: []`.

The controller does not trust the list `job.checked_branches` (TM-22). It writes `checkedBranches` with these rules. An item out of bounds does not fail the job. (Design decision.)

1. Read the items in the stored order.
2. Drop an item that is empty, that is longer than 255 bytes, or that has a control character (U+0000 to U+001F or U+007F to U+009F). These are the item bounds of [Section 7.3.2](07-api-reporting-events.md).
3. Keep the first 100 of the remaining items and drop the rest. 100 is the list bound of Section 7.3.2 and [Section 3.3.2](03-data-model.md).
4. Write the result in the same order. An empty result is `[]`.

### 5.4.2 Merge order

The controller builds `config.json` from these layers. A higher number wins:

1. Release defaults of Plumbline.
2. `pools[].renovateConfig`.
3. `tenants[].renovateConfig`.
4. `repositoryRules[].renovateConfig` of each rule that matches. The rule order is: exact rules win over glob rules; within the same kind, higher `precedence` wins, then the later rule in the file (ADR-016). The controller applies the weakest rule first, so the strongest rule is last and wins.
5. The overlay for jobs with the reason `remediate` ([Section 4.11](04-discovery-scheduling.md); EE-216).
6. Computed keys: the host rules of the fleet rate governance ([Section 6.7](06-depot.md)) and the Merge Confidence keys (OD-4).
7. The fixed keys of Section 5.4.1.

[Section 9.5](09-configuration.md) gives the schema of each layer.

Merge rules (design decision):

- An object merges key by key, at all depths. For example, a pool can set `toolSettings.jvmMaxMemory`, and `toolSettings.nodeMaxMemory` stays fixed.
- An array replaces the array of a lower layer, with two exceptions. `hostRules` and `packageRules` append in layer order.
- The fixed host rules come last. Renovate sorts the rules that match by rank, then by the length of `matchHost`, and merges them with `Object.assign` (renovate/lib/util/host-rules.ts:L759-L798; Renovate spec Section 5.4). The JavaScript sort is stable. Thus, a later rule of the same rank and length wins.
- A host rule in a YAML layer must not contain `token`, `password` or `username`. Credentials come only from Secrets (Section 5.5).
- The configuration load checks the structure of each layer with the JSON schema of the pinned CLI (ADR-002). A job of mode `validate` checks the meaning with `renovate-config-validator` ([Section 9.5](09-configuration.md)).

### 5.4.3 Example

`config.json` of a job for `coderpunch/h3xinfra-apps` in the pool `default`, with Merge Confidence off:

```json
{
  "platform": "github",
  "endpoint": "https://api.github.com/",
  "token": "ghs_<job token>",
  "username": "coderpunch-plumbline[bot]",
  "gitAuthor": "coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>",
  "repositories": ["coderpunch/h3xinfra-apps"],
  "autodiscover": false,
  "forkProcessing": "enabled",
  "checkedBranches": [],
  "baseDir": "/tmp/renovate",
  "cacheDir": "/tmp/renovate/cache",
  "binarySource": "install",
  "internalHostAccess": "block",
  "exitCodeForErrors": true,
  "reportType": "file",
  "reportPath": "/tmp/plumbline/report.json",
  "repositoryCache": "enabled",
  "repositoryCacheType": "local",
  "redisPrefix": "plb:coderpunch:",
  "cachePrivatePackages": true,
  "cacheHardTtlMinutes": 10080,
  "toolSettings": { "nodeMaxMemory": 2048 },
  "prFooter": "This pull request comes from Plumbline, an orchestrator for Renovate.",
  "allowScripts": false,
  "allowedCommands": [],
  "allowedUnsafeExecutions": [],
  "hostRules": [
    { "matchHost": "ghcr.io", "username": "<owner login>", "password": "<read-only GHCR token>" },
    { "matchHost": "depot-http.plumbline.svc" },
    { "matchHost": "plumbline-api.plumbline.svc" },
    { "matchHost": "api.github.com", "concurrentRequestLimit": 16 },
    { "matchHost": "rubygems.org", "maxRequestsPerSecond": 1 },
    { "matchHost": "https://crates.io/api/", "maxRequestsPerSecond": 1 }
  ]
}
```

With Merge Confidence on, the controller adds these three items (OD-4; `mergeConfidenceDatasources`: ADR-039). The token is a placeholder, not a secret. The CLI needs a token to turn the feature on. It looks up the token with the host type `merge-confidence` and the endpoint URL (renovate/lib/util/merge-confidence/index.ts:L37-L51, L233-L236, L271-L276):

```json
{
  "mergeConfidenceEndpoint": "https://depot-http.plumbline.svc:8443/mc/",
  "mergeConfidenceDatasources": ["go", "maven", "npm", "nuget", "packagist", "pypi", "rubygems"],
  "hostRules": [
    { "hostType": "merge-confidence", "matchHost": "https://depot-http.plumbline.svc:8443/mc/", "token": "plumbline-mc-placeholder" }
  ]
}
```

Notes:

- The `ghcr.io` rule is a tenant host rule from a Secret (Renovate spec Section 10.4 R5, Q8). It uses the prototype rule: a user name and a password give basic credentials, and an empty `hostType` covers images and OCI charts (prototype:internal/registry/registry.go:L8-L22).
- The two internal host rules have no credentials. A host rule that names a host is the implicit grant of `internalHostAccess: block` for that host (renovate/lib/util/http/host-guard.ts:L261-L279, L298-L301). The CLI always blocks the cloud metadata addresses, also with a grant (host-guard.ts:L22-L50). The wrapper, not the CLI, calls the job API. Its rule only follows design Part C.6.
- `internalHostAccess` is an experimental, global-only option with the values `allow`, `warn` and `block`. The default is `warn` (renovate/lib/config/options/index.ts:L184-L193).
- The controller computes the numbers of the governance rules for each job ([Section 6.7](06-depot.md)). The example uses the initial budgets and the Q16 caps. It has `concurrentRequestLimit` 16 in the installation scope. It has the value 1 for `rubygems.org` and `https://crates.io/api/` in the egress scope. The crates.io rule names the API path, because a rule for the host `crates.io` also matches `index.crates.io` and `static.crates.io` ([Section 6.7](06-depot.md)).
- The Merge Confidence endpoint is the one value of all files: `https://depot-http.plumbline.svc:8443/mc/` ([Section 7.8](07-api-reporting-events.md)). The placeholder token is `plumbline-mc-placeholder`.

### 5.4.4 Fixed host rules

| Rule | When | Source |
| --- | --- | --- |
| `{"matchHost": "depot-http.plumbline.svc"}` | Always | ADR-010; Renovate spec Section 5.8 |
| `{"matchHost": "plumbline-api.plumbline.svc"}` | Always | design Part C.6 |
| Governance rules (`concurrentRequestLimit`, `maxRequestsPerSecond`) | Always | ADR-009; Section 6.7 |
| `merge-confidence` rule with the placeholder token | Merge Confidence on | OD-4 |
| Tenant credentials from Secrets, for example `ghcr.io` | When the tenant names them | Section 5.5 |
| One `github` rule with the preset token for each repository of `tenants[].presetRepositories` | When the tenant has the key | Section 5.5.8 |

### 5.4.5 Policy for the options that let job code run

Some global-only options let repository content run code or read more of the VM. In this specification they are "exec options" (the term of [Section 9.5](09-configuration.md)). The configuration load accepts them only in the pool layer (ADR-016; P1 §9.4). A tenant layer or a repository rule that names one stops the start with an error. Check the list again at each CLI update, because Renovate adds options often.

| Option | Line in `renovate/lib/config/options/index.ts` | What it allows | Plumbline rule |
| --- | --- | --- | --- |
| `allowedCommands` | L213 | Commands in `postUpgradeTasks` | Pool only. Not empty: the pool sets `depot.kv` to `ro` or `off`. |
| `allowShellExecutorForPostUpgradeCommands` | L1289 | A shell for these commands | Pool only, and only with `allowedCommands`. |
| `allowScripts` | L1281 | Install scripts of package managers | Pool only. `true`: the pool sets `depot.kv` to `ro` or `off`. |
| `allowPlugins` | L1273 | Install plugins | Pool only. `true`: the pool sets `depot.kv` to `ro` or `off`. |
| `allowedUnsafeExecutions` | L3788 | `bazelModDeps`, `goGenerate`, `gradleWrapper`, `mise`, `pixi` (L3796-L3800) | Pool only. Not empty: the pool sets `depot.kv` to `ro` or `off`. |
| `exposeAllEnv` | L1264 | All variables to child processes | Pool only. Children then also get `RENOVATE_REDIS_URL` with the Valkey password: the CLI gives them all of `process.env` (renovate/lib/util/exec/env.ts:L60-L62). |
| `allowedEnv` | L136 | Variables of the repository `env` configuration | Pool only. |
| `customEnvVariables` | L770 | Variables for child processes | Pool only. |
| `detectHostRulesFromEnv` | L155 | Host rules from variables | Pool only. The VM has only the allowlisted names. |
| `allowCustomCrateGitRegistries` | L1297 | Git clones of other Cargo registries | Pool only. |
| `allowCustomJuliaRegistries` | L1305 | Git clones of other Julia registries | Pool only. |
| `binarySource` | L724 | How tools run | Fixed by the pool image (Section 5.4.1). |
| `dockerSidecarImage` | L825 | The Docker sidecar image | Refused everywhere: no Docker daemon in the VM, and `binarySource` is never `docker`. |

The `depot.kv` rule follows ADR-009 and Q6. `allowPlugins` is in the rule as well, because install plugins also run code from the repository. (Design decision.) [Section 6.3](06-depot.md) gives the read-only Valkey user, and [Section 9.5](09-configuration.md) gives the check at start.

### 5.4.6 Other inputs of the CLI

| EE item | EE form | Plumbline form |
| --- | --- | --- |
| EE-228 global `config.js` | JavaScript file on the Worker | JSON data in the layers of Section 5.4.2. No configuration as code, because the controller must merge and check it. |
| EE-229 `RENOVATE_*` variables | Chart `extraEnvVars` on the Worker | Any CLI option as a key in a layer. The VM gets only the allowlisted variables (Section 5.3.3). |
| EE-230 `.npmrc` | File `/home/ubuntu/.npmrc` | The `npmrc` option from a tenant Secret, and `npmrcMerge` in a layer. |
| EE-231 `PIP_INDEX_URL` | Worker Secret | An `env` line from a tenant Secret. The wrapper exports it. |
| EE-232 options that the server sets | `autodiscover` off, `forkProcessing`, pagination links, Merge Confidence endpoint, `RENOVATE_CONFIG` for Remediate | The fixed keys. `RENOVATE_X_REBASE_PAGINATION_LINKS` in `env` for GHES (EE-006, M7). The Merge Confidence keys (OD-4). The overlay for `remediate` jobs (layer 5). |
| EE-236 global-only options | `config.js` or variables | Every global-only option in a layer, with the policy of Section 5.4.5. |
| EE-070 Node.js options | `NODE_OPTIONS`, `RENOVATE_NODE_OPTIONS`, `MEND_RNV_NODE_OPTIONS` | `pools[].env` values that become `env` lines. The wrapper gives `RENOVATE_NODE_OPTIONS` to the CLI process as `NODE_OPTIONS` (Section 5.3.3), as the EE wrapper does. `MEND_RNV_NODE_OPTIONS` is for the EE Worker wrapper only, so it does not apply. `RENOVATE_NODE_ARGS` is also a key of `pools[].env`; the wrapper exports it to the launcher (Section 5.3.3, ADR-033). The CLI does not pass `NODE_OPTIONS` to its child processes, unless `exposeAllEnv` or `customEnvVariables` allows it (renovate/lib/util/exec/env.ts:L5-L68). |
| EE-222 HeroDevs preset | `extends: ["github>mend/herodevs-replacements:all"]` | Normal preset resolution of the CLI in a layer or in the repository. The tenant gives the registry credentials of `@neverendingsupport` as a host rule from a Secret. (Inference: the job token can read this public repository. Test T13 checks it.) |

Sources: design Part C.6; ADR-002, ADR-008, ADR-009, ADR-010, ADR-016, ADR-017, ADR-019, ADR-033; ADR-039; OD-4; Q6, Q8; EE-005, EE-022, EE-047, EE-063, EE-070, EE-071, EE-148, EE-216, EE-222, EE-228 to EE-232, EE-236; r1 §1.25; r2 §8.2, §8.8; P1 §5.5, §9.4; P2 §5.5; Renovate spec Sections 2.7, 5.2, 5.4, 5.8, 5.14, 10.4; renovate/lib/config/options/index.ts:L136-L3910, L4075-L4083; renovate/lib/modules/platform/github/index.ts:L262-L296; renovate/lib/modules/platform/github/user.ts:L9-L28; renovate/lib/util/merge-confidence/index.ts:L37-L51, L233-L236, L252-L276; renovate/lib/util/exec/env.ts:L60-L62; renovate/lib/util/http/host-guard.ts:L22-L50, L261-L301; renovate/lib/util/host-rules.ts:L759-L798; prototype:internal/registry/registry.go:L8-L22.

## 5.5 Tokens and other job credentials

### 5.5.1 Credentials of a job

| Item | Holder outside the VM | Scope | Life | Place in the VM | End |
| --- | --- | --- | --- | --- | --- |
| GitHub App private key | `plumbline-controller` only, from a mounted file | The whole App | Long | Never | Owner rotates it (EE-003). |
| Job token (`ghs_...`) | The controller, in memory and in the job Secret | One repository, the permissions of Section 5.5.2 | At most 1 hour | `config.json` `token` | Revoked at the job end, on cancel, after `maxPending` and on node loss. |
| Job API token | The table `job_token` keeps the SHA-256 hash. The controller writes the row, and `plumbline-api` checks it ([Section 3.2](03-data-model.md)). | `GET` and `PUT` of the job API for this job only ([Section 7.5](07-api-reporting-events.md)) | While the job row is active, at most `limits.jobTokenGrace` (initial 60 s) after `finishing` starts | `job-token` | The finalize sets `revoked_at` ([Section 3.3](03-data-model.md)). |
| Valkey user `plb-job-<id>` | The controller creates it with the admin password | The prefix of the trust domain, read-write or read-only ([Section 6.3](06-depot.md)) | Job | `RENOVATE_REDIS_URL` in `env` | `ACL DELUSER` at the job end. |
| GHCR read token (Phase 1) | A tenant Secret in `plumbline-system`, rotated by the owner | Read-only packages, narrowest scope | Long | `config.json` host rule | Residual risk (Q8). |
| Docker Hub credentials | None in Phase 1 | — | — | None | Only after a measurement shows HTTP 429 (Q8). |
| `privateKey` for `encrypted` values | A tenant Secret | Decrypts the values of that tenant (EE-237) | Long | `config.json` | Only if the tenant uses `encrypted` values ([Section 11.3](11-security.md)). |
| Merge Confidence token | Not in the VM: `depot-http` holds the Mend key | — | — | A placeholder only | OD-4. |
| Preset token for the repositories of `tenants[].presetRepositories` | The controller, in memory and in the job Secret | `contents: read` on those repositories only | At most 1 hour | `config.json` host rules with a URL prefix | Revoked with the job token (Section 5.5.8). |
| Job token for one project (GitLab and Bitbucket Data Center, M7; `platform.jobCredential: project-token`, the default) | The controller, in memory and in the job Secret | The one project of the job | Until the job end; the platform expiry is one day | `config.json` `token` | Revoked at each point where a GitHub job token is revoked ([Section 4.1](04-discovery-scheduling.md), ADR-032). |
| Bot user token (GitLab and Bitbucket Data Center, M7) | The controller, from a mounted file | Each project of the bot account | Long | Never, except with the explicit setting `platform.jobCredential: bot-token`: then `config.json` | Never revoked. The controller uses it to make and to revoke the project tokens (Section 4.1, ADR-032). |

The controller reads each tenant Secret at each dispatch. A rotated value then reaches the next job without a restart. (Design decision.)

No VM gets these secrets (ADR-013; OD-4):

- The App key and the Mend key.
- The PostgreSQL credentials and the Valkey admin password.
- The API secret, the S3 credentials and the sink credentials.

### 5.5.2 Mint request

The controller mints one token for each job with `POST /app/installations/{installation_id}/access_tokens` (ADR-008). It always sends both fields. Without `repositories` the token gets every repository of the installation, and without `permissions` it gets every permission (r3 §5.6). The permission list is the list of the OSS CLI (Renovate spec Section 5.3). GitHub names the keys as in this body:

```json
{
  "repositories": ["h3xinfra-apps"],
  "permissions": {
    "administration": "read",
    "checks": "write",
    "statuses": "write",
    "contents": "write",
    "issues": "write",
    "merge_queues": "write",
    "pull_requests": "write",
    "workflows": "write",
    "vulnerability_alerts": "read",
    "metadata": "read",
    "members": "read"
  }
}
```

GitHub facts for this call (GitHub REST documentation, URL in the Sources line):

- `repositories` is a "List of repository names". The name has no owner part, because one token covers one installation.
- `write` gives read and write. `workflows` accepts only `write`.
- "Installation tokens expire one hour from the time you create them."
- "The installation access token cannot be granted permissions that the app was not granted." Thus the App registration must have every permission of the list ([Section 12.8](12-h3xinfra-deployment.md)).
- A `201` response has `token`, `expires_at`, `permissions`, `repository_selection` and `repositories`.

The controller checks the response before it uses the token (design decision):

1. `repository_selection` is `selected`.
2. `repositories` has exactly one item, and its `full_name` equals the job repository without regard to case.
3. `permissions` equals the request.
4. `expires_at` is at least `activeDeadlineSeconds` + `maxPending` in the future. The 300 s margin of Section 5.6 covers a clock difference.

If a check fails, the controller revokes the token. The outcome is `access-token-error`, and an alert fires.

A network error after GitHub created a token leaves a token that nobody can revoke. It expires within one hour. This is the same accepted risk as a crash between the mint and the Secret create (ADR-008).

On GitLab and Bitbucket Data Center (M7), the mint is the make call of [Section 4.1](04-discovery-scheduling.md) (Section 4.1.7) for the one project of the job, with the bot user token (ADR-032). The controller checks that the answer has a token value. A failure gives `access-token-error`. A token that stays after a crash has the name of the job, so the next revoke of that job finds it.

### 5.5.3 Revoke

The controller revokes a job token with `DELETE /installation/token` and the job token as the bearer token. GitHub answers `204`, and "Once an installation token is revoked, the token is invalidated and cannot be used" (GitHub REST documentation).

Rules (ADR-008, ADR-022):

- Revoke at the container end, on cancel, after `maxPending`, on node loss, before every retry and before every release (Section 5.1.5).
- Revoke before the delete of the Pod and the Secret. Adoption reads the token from the Secret.
- Each rule of this list applies also to the preset token of the job (Section 5.5.8).
- On GitLab and Bitbucket Data Center (M7) with `platform.jobCredential: project-token`, the same revoke points apply. The revoke is the delete call of [Section 4.1](04-discovery-scheduling.md) with the bot user token. It finds the token by the name `plumbline-job-<jobId>`. An answer `404`, or no token with that name, means that the revoke is done. The platform expiry of one day is the backstop (ADR-032).
- A `401` answer means that the token is already invalid or expired. The revoke is then done.
- On a network error or a `5xx` answer, retry with a back-off from 5 s to 60 s until `expires_at`. The job does not wait for this. The counter `plumbline_token_operations_total{op="revoke",result="error"}` counts the failed revokes, and the alert `PlumblineTokenRevokeFailed` reports them ([Section 10.4](10-operations.md), [Section 10.5](10-operations.md)).
- A stop of the controller process ends these retries. At the stop, each revoke that waits for a retry makes one last try at once, within min(5 s, `server.shutdownGrace`/4). The controller logs each revoke that did not pass at level `error`, with `job_id` and `expires_at` and without the token. The Pod and the Secret of the job are gone, so no later leader can revoke the token. The token stays valid until `expires_at`. (Design decision.)

### 5.5.4 Port of the prototype package `internal/ghapp`

OD-1 ports the token code of the prototype. The owner holds the copyright, so the port needs no license step beyond the Plumbline license.

| Prototype item | Plumbline | Change |
| --- | --- | --- |
| `AppJWT`: RS256, `iat` 60 s back, `exp` after 9 minutes, cached until 1 minute before expiry (ghapp.go:L24-L27, L77-L97) | Reuse | None. |
| `api()`: headers `Accept`, `X-GitHub-Api-Version: 2022-11-28`, bearer token (ghapp.go:L99-L123) | Reuse | A request body for the mint. `User-Agent` becomes `plumbline/<version>` (EE-011). |
| `InstallationToken(installationID, fresh)` without a body (ghapp.go:L229-L254) | Change | Split in two. `MintJobToken` sends the body of Section 5.5.2, checks the response and never caches. The controller keeps the cached form for its own calls only, for example App Sync and `GET /rate_limit`. |
| No revoke | New | `RevokeJobToken` (Section 5.5.3). |
| `GetApp`, `BotLogin`, `BotUserID` (ghapp.go:L125-L196) | Reuse | The bot user ID gives `gitAuthor` (EE-005, [Section 4.2](04-discovery-scheduling.md)). |
| `ListInstallations`, `FindInstallationForRepo` (ghapp.go:L198-L227) | Reuse | The EE feature App Sync uses them ([Section 4.2](04-discovery-scheduling.md)). |
| Base URL for github.com, GHE.com data residency and GHES (prototype:docs/components/github.md:L118-L127) | Reuse | GHE.com and GHES acceptance tests are in M7 (OD-2). |
| `httpx.DoWithRetry`: 2 retries on network errors, `429` and `5xx`, `Retry-After` up to 60 s (prototype:internal/httpx/httpx.go:L14-L63) | Reuse | None. A retry of a mint after a network error can leave one more token (Section 5.5.2). |

### 5.5.5 Go interface

```go
package ghapp // ported from prototype:internal/ghapp (OD-1)

// Permissions maps a GitHub permission key to "read" or "write".
type Permissions map[string]string

// JobPermissions is the OSS CLI list (Renovate spec Section 5.3).
var JobPermissions = Permissions{
	"administration": "read", "checks": "write", "statuses": "write",
	"contents": "write", "issues": "write", "merge_queues": "write",
	"pull_requests": "write", "workflows": "write",
	"vulnerability_alerts": "read", "metadata": "read", "members": "read",
}

type JobToken struct {
	Value     string
	ExpiresAt time.Time
}

type Minter interface {
	// MintJobToken sends repositories [repoName] and p, then checks the
	// response (Section 5.5.2). It never returns a cached token.
	MintJobToken(ctx context.Context, installationID int64, repoName string, p Permissions) (JobToken, error)
	// MintPresetToken sends repositories repoNames and PresetPermissions, then
	// checks the response (Section 5.5.8). It never returns a cached token.
	MintPresetToken(ctx context.Context, installationID int64, repoNames []string) (JobToken, error)
	// RevokeJobToken calls DELETE /installation/token with the token itself.
	// A 401 answer counts as done. It also revokes a preset token.
	RevokeJobToken(ctx context.Context, token string) error
}

// PresetPermissions is the permission list of the preset token (Section 5.5.8).
var PresetPermissions = Permissions{"contents": "read", "metadata": "read"}
```

The GitHub adapter implements the `CredentialIssuer` part of the platform adapter ([Section 4.1](04-discovery-scheduling.md)) with this package. `ghapp.JobToken` and `platform.JobToken` have the same fields. (Design decision.)

### 5.5.6 GitHub App registration

- EE-003: the controller reads the App ID from `PLUMBLINE_GITHUB_APP_ID` and the private key only from the file `PLUMBLINE_GITHUB_APP_KEY_FILE`. Plumbline has no variable or `base64://` form of the key. Terraform writes the key Secret in `plumbline-system` ([Section 12.2](12-h3xinfra-deployment.md)).
- EE-004: the App has the permissions of Section 5.5.2 and the 8 EE webhook events (r1 EE-004). The events are Security Advisory, Check run, Check suite, Issues, Pull request, Push, Repository and Status.
- The App name and the bot login must not be "renovate" (ADR-019). The placeholder is `coderpunch-plumbline`, bot `coderpunch-plumbline[bot]` (Q13).
- The three `auto-release.yml` workflows that check `github.actor == 'renovate[bot]'` change before the cut-over (Renovate spec Section 10.4 R3; Section 12.8).

### 5.5.7 Limits and residual risks

- The CLI reads its token one time at the start and has no refresh (r3 §5.5). Thus one run has a hard limit below one hour. Plumbline caps the run at 50 minutes (Section 5.6). The owner accepts this limit (Q9). EE allows 60 minutes, so EE-064 is partial.
- Job code can read the token from the CLI process or from `config.json` (Renovate spec Section 5.14). The token can push to that repository, also to workflow files. One repository, one hour at most and the revoke limit the damage. A change of a workflow file needs a review of the owner before the merge ([Section 11.5](11-security.md), ADR-034). [Section 11.6](11-security.md) gives the other controls.
- The job token gives no access to another private repository of the installation. An EE installation token covers all repositories of the installation. Thus, these items fail in a Plumbline job without one more credential: a preset in another private repository, a private Go module, a private Git submodule, and the tags or releases of another private repository.
- For presets, Section 5.5.8 gives the preset token. For each other item, a tenant host rule from a Secret must give a credential (`tenants[].hostRulesFile`, [Section 9.2](09-configuration.md)). Plumbline mints no token for them. (Design decision.)
- On GitLab and Bitbucket Data Center (M7), the job credential is by default a token for the one project of the job (`platform.jobCredential: project-token`, ADR-032). The controller makes it in step 2 of Section 5.1.5 with the calls of Section 4.1 and revokes it at each revoke point of Section 5.5.3. The revoke finds the token by its name `plumbline-job-<jobId>`. If the platform cannot make the token, the outcome is `access-token-error`. Plumbline does not fall back to the bot user token.
- Only the explicit setting `platform.jobCredential: bot-token` puts the long-lived bot user token into the job VM, as in EE. The revoke rules do not apply to it. [Section 11.7](11-security.md) records the residual risk of this setting.

### 5.5.8 Token for private preset repositories

A repository can extend a preset of another private repository of the same organization, for example `github>coderpunch/renovate-config`. The job token cannot read that repository. The preset token gives this read access (ADR-008, `FR-JOBCFG-011`).

| Item | Rule |
| --- | --- |
| Setting | `tenants[].presetRepositories`: a list of `<org>/<repo>` names, at most 5 names ([Section 9.2](09-configuration.md)) |
| Scope | Each `<org>` is in `orgs` of the tenant (CHK-07). The controller uses, for one job, only the names whose `<org>` is the organization of the job repository. One token covers one installation. |
| When | The controller mints the preset token in step 2 of Section 5.1.5, after the job token. It mints none if the list is empty. It leaves out the job repository, because the job token covers it. |
| Request | `POST /app/installations/{installation_id}/access_tokens` with `{"repositories": ["<repo>", ...], "permissions": {"contents": "read", "metadata": "read"}}` |
| Checks | The checks 1 to 4 of Section 5.5.2, with this request: `repository_selection` is `selected`, `repositories` equals the list, and `permissions` equals the request. |
| Mint failure | The controller revokes the job token. The outcome is `access-token-error` (Section 5.9). |

The controller adds one host rule for each repository of the list to `config.json`, after the tenant host rules and before the other fixed host rules (Section 5.4.4):

```json
{
  "hostType": "github",
  "matchHost": "https://api.github.com/repos/<owner>/<repo>/",
  "token": "<preset token>"
}
```

Rules:

- `matchHost` is the `endpoint` of the job, then `repos/<owner>/<repo>/`. The `/` at the end stops a match of a repository whose name starts with the same text.
- The CLI reads a `github>` preset and a `local>` preset through the contents API below this prefix. (Inference: the rule has a longer `matchHost` than the platform rule, so it wins for these paths, Renovate spec Section 5.4. Test T13 checks it.)
- The preset token is in the job Secret only: in `config.json`, in the key `preset-token` and as a line of the key `redact` (Section 5.2.5). It is also a value of the stdout redaction (Section 5.11).
- The controller revokes it at each point where it revokes the job token (Section 5.5.3). Adoption reads the job token from the key `token` of `config.json` and the preset token from the Secret key `preset-token` (Section 5.10). Adoption does not read the host rules and does not use the configuration. Thus, a configuration change of `presetRepositories` after the start does not stop the revoke, and adoption never takes a tenant host rule of the same form. (Design decision.)
- A network error after the mint has the same accepted risk as for the job token (Section 5.5.2).
- The preset token gives read access to the full content of the listed repositories. Job code can read it, as it can read the job token. Thus, the list must hold only repositories that each repository of the tenant can read.
- If test T13 fails, the configuration load refuses the key at start, and a new ADR decides ([Section 13.2](13-testing-milestones.md)).

Sources: ADR-008, ADR-011, ADR-013, ADR-019, ADR-032, ADR-034; OD-1, OD-2, OD-4; Q8, Q9, Q13; EE-003, EE-004, EE-005, EE-011, EE-064, EE-237; r1 EE-004; r3 §4.6, §5.5, §5.6; P1 §5.5; P3 §5.4; Renovate spec Sections 5.3, 5.4, 5.14, 10.4; prototype:internal/ghapp/ghapp.go:L24-L254; prototype:internal/httpx/httpx.go:L14-L63; prototype:docs/components/github.md:L118-L127; https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app and https://docs.github.com/en/rest/apps/installations#revoke-an-installation-access-token (accessed 2026-11-28).

## 5.6 Size classes, resources and deadlines

### 5.6.1 Size classes

The values are initial (r3 §5.5, ADR-006). Tests T8 and T9 tune them. The memory request equals the memory limit, because Kata sizes the VM before boot and does not give memory back (r3 §4.5).

| Class | CPU request / limit | Memory request = limit | `tmp` sizeLimit | `containerbase` sizeLimit | Ephemeral request / limit | `toolSettings.nodeMaxMemory` (MiB) | Reference |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `s` | 500m / 1 | 3Gi | 5Gi | 2Gi | 2Gi / 8Gi | 1536 | Mend Community Cloud runner: 1 vCPU, 3 GB (Renovate spec Section 8.7) |
| `m` (default) | 500m / 2 | 4Gi | 8Gi | 3Gi | 2Gi / 12Gi | 2048 | EE chart Worker limits: 2000m, 4096Mi (Renovate spec Section 7.17) |
| `l` | 500m / 2 | 8Gi | 18Gi | 4Gi | 2Gi / 24Gi | 4096 | Mend Enterprise Cloud runner: 2 vCPU, 8 GB (Renovate spec Section 8.7) |

Rules:

- The ephemeral limit is larger than the sum of the two `sizeLimit` values, because the kubelet counts both disks against it (r3 §2.1).
- The init container `prepare` has requests `100m`, the class memory and `64Mi`. Its limits are `1` CPU, the class memory and `64Mi`.
- The `nodeMaxMemory` values are initial values: half of the class memory, as `nodeMaxMemoryMiB` of `limits.classes` ([Section 9.2](09-configuration.md)). The option limits the Node.js child processes of the `npm` manager. The rest of the memory is for the CLI process and the other tools in the same VM. The Mend FAQ gives 1.5 GB to 2.5 GB as a start for `pnpm` and `yarn` (Renovate spec Section 8.7). T9 measures the peak memory.
- An administrator sets the class of one repository with a repository rule (ADR-016). There is no automatic class increase (r3 §5.5). Mend "can raise the memory limit of a repository" in the hosted service (Renovate spec Section 8.7).
- `limits.classes` of the YAML file holds these values (Section 9.2). The admission policy caps every Pod at the `l` values (Section 5.8). A larger class needs a change of the admission policy in Terraform.

### 5.6.2 Node footprint

The RuntimeClass adds `500m` CPU and `640Mi` memory to the requests and the limits of each Pod. The scheduler and the quota count it (kata.tf:L23-L26; locals.tf:L62-L66). The overhead is an estimate. T8 measures it.

| Class | CPU request / limit with overhead | Memory with overhead | Ephemeral limit |
| --- | --- | --- | --- |
| `s` | 1 / 1.5 | 3712Mi | 8Gi |
| `m` | 1 / 2.5 | 4736Mi | 12Gi |
| `l` | 1 / 2.5 | 8832Mi | 24Gi |

(Inference: Kata runtime-rs adds its own small memory overhead to the guest size, r3 §2.2. T8 compares the cgroup peak of the Pod with the guest peak.)

### 5.6.3 Deadlines

| Setting | Default | Maximum | Rule |
| --- | --- | --- | --- |
| `limits.jobTimeoutMinutes` (`PLUMBLINE_JOB_EXECUTION_TIMEOUT`) | 30 | 50 | A value above 50 stops the start with an error that names the token life (P2 §5.7). |
| `pools[].jobTimeoutMinutes` | The global value | 50 | [Section 9.2](09-configuration.md) |
| `repositoryRules[].jobTimeoutMinutes` | The pool value | 50 | Section 9.2 |
| `activeDeadlineSeconds` | 1800 | 3000 | Minutes x 60. The admission policy refuses a value above 3000. |
| `maxPending` | 300 s | — | Section 5.1.6. |

The maximum follows from the token life (ADR-008): 3600 s token life − 300 s `maxPending` − 300 s margin = 3000 s. The Pod deadline counts from the Pod start, but the token clock starts at the mint (r3 §5.5).

The CLI option `executionTimeout` is a different limit. It stops one child process of the CLI, with a default of 15 minutes (renovate/lib/config/options/index.ts:L1595-L1601; r1 EE-064). It is a global-only option. A pool can set it in its layer.

Reference values: Mend Community Cloud uses a 30-minute timeout (Renovate spec Section 8.7). EE allows 60 minutes (EE-064). No measurement of the run times of the coderpunch repositories exists. Q9 asks for the job times of M0 and M1. T9 records `durationMs` of each repository in the dry runs of M2 ([Section 13.2](13-testing-milestones.md)).

Sources: ADR-006, ADR-008, ADR-016; Q9; EE-064; r1 EE-064; renovate/lib/config/options/index.ts:L1595-L1601, L4075-L4083; r3 §2.1, §2.2, §4.5, §5.5; P2 §5.7; Renovate spec Sections 7.17, 8.7; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L23-L26, locals.tf:L62-L66.

## 5.7 Network policy profiles

### 5.7.1 Profiles

Terraform owns all network policies of `plumbline-jobs` ([Section 12.2](12-h3xinfra-deployment.md)). The controller never writes a policy. The Pod label `plumbline.h3x.cat/egress` selects a profile. The admission policy allows only the two values (ADR-010; P1 §5.6).

| Profile | Egress | Phase |
| --- | --- | --- |
| All profiles (base) | kube-dns on 53 UDP and TCP; `depot-kv` on 6379; `depot-http` on 8443; the job API port 8444 of `plumbline-api`. No ingress. | 1 |
| `public443` | Plus TCP 443 to `0.0.0.0/0` and `::/0`, without the private, CGNAT, loopback and link-local ranges, the site IPv6 prefix and the site public IPv4 address | 1 (default, Q7) |
| `allowlist` | Plus Cilium `toFQDNs` for `api.github.com`, `github.com` and the registry hosts of the pilot logs, with a DNS rule for kube-dns | 1b, after test T6 |
| Configuration check Pods (label `plumbline.h3x.cat/kind: validate`) | No egress and no ingress. The base profile does not select these Pods. | 1 (Section 5.16) |

Rules:

- No port 80 and no port 22 unless the owner adds them. Git over HTTPS uses 443 (ADR-010).
- The `public443` list of excluded ranges is the list `public_egress_except_cidrs` of layer `34-gha-runners`. Terraform must use one copy for both layers (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L25-L43).
- The list covers the cloud metadata addresses of Renovate spec Section 5.8, for example `169.254.169.254` in `169.254.0.0/16` and `fd00:ec2::254` in `fc00::/7`.
- An `ipBlock` never matches the Pods or the nodes of the cluster (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gha-runners-pre/templates/runner-network-policy.yaml:L7-L9). Thus `public443` gives no access to the LAN, the NAS, the nodes, other Pods or the API server.
- Policies add allows. A Pod with `allowlist` must not also get the `public443` rule. The label has exactly one value, so this holds.
- The policies of the namespace `plumbline` must allow ingress from `plumbline-jobs` to the three ports of the base profile ([Section 12.4](12-h3xinfra-deployment.md)).

### 5.7.2 Base policy

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: plumbline-jobs-base
  namespace: plumbline-jobs
spec:
  podSelector:                         # each Pod that is not a configuration check Pod
    matchExpressions:
      - {key: plumbline.h3x.cat/kind, operator: NotIn, values: [validate]}
  policyTypes: [Ingress, Egress]
  egress:
    - to:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: kube-system}
          podSelector:
            matchLabels: {k8s-app: kube-dns}
      ports:
        - {port: 53, protocol: UDP}
        - {port: 53, protocol: TCP}
    - to:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: plumbline}
          podSelector:
            matchLabels: {app.kubernetes.io/name: depot-kv}
      ports:
        - {port: 6379, protocol: TCP}
    - to:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: plumbline}
          podSelector:
            matchLabels: {app.kubernetes.io/name: depot-http}
      ports:
        - {port: 8443, protocol: TCP}
    - to:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: plumbline}
          podSelector:
            matchLabels: {app.kubernetes.io/name: plumbline-api}
      ports:
        - {port: 8444, protocol: TCP}
```

The policy has no ingress rule, so it denies all ingress.

A second policy selects the configuration check Pods and has no rule. Thus, it denies all ingress and all egress of these Pods, DNS also (ADR-025):

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: plumbline-jobs-validate
  namespace: plumbline-jobs
spec:
  podSelector:
    matchLabels: {plumbline.h3x.cat/kind: validate}
  policyTypes: [Ingress, Egress]
```

The admission policy gives a configuration check Pod no `egress` label (Section 5.8.1). Thus, no profile policy selects it. Each Pod of the namespace has one of the two `kind` values, so one of the two policies selects it.

### 5.7.3 Profile `public443`

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: plumbline-jobs-public443
  namespace: plumbline-jobs
spec:
  podSelector:
    matchLabels: {plumbline.h3x.cat/egress: public443}
  policyTypes: [Egress]
  egress:
    - to:
        - ipBlock:
            cidr: 0.0.0.0/0
            except: [10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10,
                     169.254.0.0/16, 127.0.0.0/8, <site public IPv4>/32]
        - ipBlock:
            cidr: ::/0
            except: [fc00::/7, fe80::/10, "::1/128", <site IPv6 prefix>]
      ports:
        - {port: 443, protocol: TCP}
```

Terraform renders the two placeholders from the layer 34 list.

### 5.7.4 Profile `allowlist` (Phase 1b)

```yaml
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: plumbline-jobs-allowlist
  namespace: plumbline-jobs
spec:
  endpointSelector:
    matchLabels: {plumbline.h3x.cat/egress: allowlist}
  egress:
    - toEndpoints:
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: kube-system
            k8s:k8s-app: kube-dns
      toPorts:
        - ports: [{port: "53", protocol: ANY}]
          rules:
            dns: [{matchPattern: "*"}]
    - toFQDNs:
        - matchName: api.github.com
        - matchName: github.com
        # plus the registry hosts of the pilot logs (Renovate HTTP statistics, Hubble flows)
      toPorts:
        - ports: [{port: "443", protocol: TCP}]
```

Conditions for the profile:

- Test T6 passes (r3 §7). In T6, an allowed name connects and other names time out. T6 also records the DNS latency of 100 lookups from a Kata Pod.
- Cilium checks the DNS answers with its DNS proxy (r3 §5.7). The cluster had 5 s DNS delays for Pods with a DNS policy until 2026-11-11 (owner records). (Inference: Cilium sends DNS to its proxy when one rule for the port has a DNS rule, also if the base policy allows the port. T6 checks it.)
- A repository configuration can name any registry. A fixed list breaks the lookups of a host that is not on it. The job log then shows a lookup error (P2 §1.3).

### 5.7.5 Renovate settings and Kata notes

- `internalHostAccess: block`, with administrator host rules for the depot host and the job API host (Section 5.4.4). Renovate always blocks the cloud metadata addresses (Renovate spec Section 5.8).
- The job reaches the ClusterIP Services through the per-packet LB of Cilium, because the socket LB works only in the host namespace (r3 §2.1).
- The wrapper waits for the end of IPv6 DAD (Section 5.3). The `got` client of the CLI also retries a failed request 2 times (Renovate spec Section 5.8). (Inference: one of the two covers the 1 s window. T7 measures it.)
- Job code can reach any public HTTPS host in Phase 1. This is an exfiltration channel. The token scope limits the damage (ADR-010, Q7; [Section 11.7](11-security.md)).

Sources: ADR-010, ADR-025; Q7; r3 §2.1, §5.7, §7; P1 §5.6; P2 §1.3, §5.8; P3 §5.6; Renovate spec Section 5.8; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L25-L49; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gha-runners-pre/templates/runner-network-policy.yaml:L1-L45; owner records (memory index "Cilium DNS proxy IPv4 vs src_valid_mark").

## 5.8 Admission policy and Pod Security

### 5.8.1 Admission policy

The ValidatingAdmissionPolicy `plumbline-job-pods` checks every Pod in `plumbline-jobs`, from every client, on CREATE and UPDATE and on `pods/ephemeralcontainers`. It follows `h3xinfra-gitops-pods` (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-pods.yaml:L42-L233). The values are CEL literals, not a parameter object (r3 §5.8). Terraform renders the list `fullImagePools` from the pool configuration.

The policy allows two Pod shapes (ADR-025). The label `plumbline.h3x.cat/kind` selects the shape. The value `job` is a job Pod. The value `validate` is a configuration check Pod (Section 5.16). The policy refuses a Pod that has neither shape. The second shape differs from the first in these items only:

| Item | Job Pod | Configuration check Pod |
| --- | --- | --- |
| Name | `plumbline-job-<jobId>` | `plumbline-validate-<16 hex characters>` |
| Labels | The seven keys of Section 5.2.1 | Exactly four keys: `app.kubernetes.io/name`, `plumbline.h3x.cat/kind`, `plumbline.h3x.cat/pool` and `plumbline.h3x.cat/class` with the value `s`. No `egress`, `job` or `tenant` label. |
| `env` of the container `renovate` | One entry: `PLUMBLINE_JOB_DIR` | Two entries in this order: `PLUMBLINE_JOB_DIR`, then `PLUMBLINE_MODE=validate` |
| `activeDeadlineSeconds` | 60 to 3000 | 60 to 300 |
| Limits of the container `renovate` | At or below class `l` | At or below class `s` |

All other rules are the same for both shapes. These are the RuntimeClass, the security contexts, the image rule, the commands, the three volumes with the Secret of the Pod name, and no ServiceAccount token.

Admission plugins change the Pod before this policy sees it. The RuntimeClass plugin sets `spec.overhead`, and the RuntimeClass adds its node selector. The plugin `DefaultTolerationSeconds` adds two `NoExecute` tolerations. Thus the policy allows exactly these added values. The Kubernetes documentation states that the plugins that change objects run first. The checks, also a ValidatingAdmissionPolicy, run after them (admission controllers page, URL in the Sources line). The M1 test with `--dry-run=server` checks the exact Pod.

```yaml
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: plumbline-job-pods
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - apiGroups: [""]
        apiVersions: ["*"]
        operations: [CREATE, UPDATE]
        resources: [pods, pods/ephemeralcontainers]
  variables:
    - name: init
      expression: "has(object.spec.initContainers) ? object.spec.initContainers : []"
    - name: ephemerals
      expression: "has(object.spec.ephemeralContainers) ? object.spec.ephemeralContainers : []"
    - name: jobImage
      expression: >-
        r'^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$'
    - name: fullImage
      expression: >-
        r'^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+-full@sha256:[0-9a-f]{64}$'
    - name: fullImagePools
      expression: "[]"   # Terraform renders the pool names that can use the full image
    - name: labelKeys
      expression: >-
        ['app.kubernetes.io/name', 'plumbline.h3x.cat/kind', 'plumbline.h3x.cat/job',
         'plumbline.h3x.cat/tenant', 'plumbline.h3x.cat/pool', 'plumbline.h3x.cat/class',
         'plumbline.h3x.cat/egress']
    - name: validateLabelKeys
      expression: >-
        ['app.kubernetes.io/name', 'plumbline.h3x.cat/kind', 'plumbline.h3x.cat/pool',
         'plumbline.h3x.cat/class']
    - name: validate                   # true for a configuration check Pod (Section 5.16)
      expression: >-
        has(object.metadata.labels) && 'plumbline.h3x.cat/kind' in object.metadata.labels &&
        object.metadata.labels['plumbline.h3x.cat/kind'] == 'validate'
  validations:
    # Identity: name, labels, annotations, owners. One of the two shapes must match.
    - expression: >-
        (variables.validate
          ? (object.metadata.name.matches('^plumbline-validate-[0-9a-f]{16}$') &&
             size(object.metadata.labels) == 4 &&
             variables.validateLabelKeys.all(k, k in object.metadata.labels) &&
             object.metadata.labels['plumbline.h3x.cat/class'] == 's')
          : (object.metadata.name.matches('^plumbline-job-[a-z0-9][a-z0-9-]{0,47}$') &&
             has(object.metadata.labels) && variables.labelKeys.all(k, k in object.metadata.labels) &&
             object.metadata.labels['plumbline.h3x.cat/kind'] == 'job' &&
             'plumbline-job-' + object.metadata.labels['plumbline.h3x.cat/job'] == object.metadata.name &&
             object.metadata.labels['plumbline.h3x.cat/class'] in ['s', 'm', 'l'] &&
             object.metadata.labels['plumbline.h3x.cat/egress'] in ['public443', 'allowlist'])) &&
        object.metadata.labels['app.kubernetes.io/name'] == 'plumbline-job' &&
        (!has(object.metadata.ownerReferences) || size(object.metadata.ownerReferences) == 0) &&
        (!has(object.metadata.annotations) ||
          object.metadata.annotations.all(k, !k.startsWith('io.katacontainers.')))
      message: "plumbline-jobs: the name, the labels or the annotations are not those of a Plumbline job Pod."
      reason: Forbidden
    # Pod fields.
    - expression: >-
        has(object.spec.runtimeClassName) && object.spec.runtimeClassName == 'kata-ci' &&
        object.spec.restartPolicy == 'Never' &&
        has(object.spec.activeDeadlineSeconds) && object.spec.activeDeadlineSeconds >= 60 &&
        object.spec.activeDeadlineSeconds <= 3000 &&
        has(object.spec.terminationGracePeriodSeconds) && object.spec.terminationGracePeriodSeconds <= 60 &&
        has(object.spec.automountServiceAccountToken) && object.spec.automountServiceAccountToken == false &&
        object.spec.serviceAccountName == 'plumbline-job' &&
        has(object.spec.enableServiceLinks) && object.spec.enableServiceLinks == false &&
        object.spec.dnsPolicy == 'ClusterFirst' &&
        has(object.spec.priorityClassName) && object.spec.priorityClassName == 'plumbline-job' &&
        !has(object.spec.nodeName) && !has(object.spec.affinity) && !has(object.spec.imagePullSecrets) &&
        !has(object.spec.hostAliases) && !has(object.spec.readinessGates) &&
        !(has(object.spec.hostNetwork) && object.spec.hostNetwork) &&
        !(has(object.spec.hostPID) && object.spec.hostPID) &&
        !(has(object.spec.hostIPC) && object.spec.hostIPC) &&
        !has(object.spec.hostUsers) && !has(object.spec.shareProcessNamespace) &&
        (!has(object.spec.schedulerName) || object.spec.schedulerName == 'default-scheduler')
      message: "plumbline-jobs: a Pod field is not the value of the job template."
      reason: Forbidden
    # Scheduling fields after the RuntimeClass and the default toleration plugin.
    - expression: >-
        (!has(object.spec.nodeSelector) || object.spec.nodeSelector.all(k,
          (k == 'kubernetes.io/arch' && object.spec.nodeSelector[k] == 'amd64') ||
          (k == 'h3xinfra.io/kata-ci' && object.spec.nodeSelector[k] == 'true'))) &&
        (!has(object.spec.tolerations) || object.spec.tolerations.all(t,
          has(t.key) && t.key in ['node.kubernetes.io/not-ready', 'node.kubernetes.io/unreachable'] &&
          has(t.effect) && t.effect == 'NoExecute')) &&
        has(object.spec.topologySpreadConstraints) && size(object.spec.topologySpreadConstraints) == 1 &&
        object.spec.topologySpreadConstraints[0].maxSkew == 1 &&
        object.spec.topologySpreadConstraints[0].topologyKey == 'kubernetes.io/hostname' &&
        object.spec.topologySpreadConstraints[0].whenUnsatisfiable == 'DoNotSchedule'
      message: "plumbline-jobs: the node selector, the tolerations or the topology spread are not those of a job Pod."
      reason: Forbidden
    # Pod security context.
    - expression: >-
        has(object.spec.securityContext) && has(object.spec.securityContext.seccompProfile) &&
        object.spec.securityContext.seccompProfile.type == 'RuntimeDefault' &&
        !has(object.spec.securityContext.sysctls) && !has(object.spec.securityContext.seLinuxOptions) &&
        !has(object.spec.securityContext.appArmorProfile) && !has(object.spec.securityContext.windowsOptions)
      message: "plumbline-jobs: the Pod security context must have seccomp RuntimeDefault and nothing else of risk."
      reason: Forbidden
    # Containers: exactly prepare and renovate, the same pinned image, no ephemeral containers.
    - expression: >-
        size(object.spec.containers) == 1 && object.spec.containers[0].name == 'renovate' &&
        size(variables.init) == 1 && variables.init[0].name == 'prepare' &&
        size(variables.ephemerals) == 0 &&
        (object.spec.containers[0].image.matches(variables.jobImage) ||
          (object.spec.containers[0].image.matches(variables.fullImage) &&
           object.metadata.labels['plumbline.h3x.cat/pool'] in variables.fullImagePools)) &&
        variables.init[0].image == object.spec.containers[0].image
      message: "plumbline-jobs: the Pod must have the init container prepare and the container renovate of one pinned job image."
      reason: Forbidden
    # Commands, env and volume mounts.
    - expression: >-
        object.spec.containers[0].command == ['/usr/local/sbin/renovate-entrypoint.sh', '/usr/local/sbin/plumbline-job'] &&
        variables.init[0].command == ['/bin/chown', '12021:12021', '/tmp', '/opt/containerbase'] &&
        (object.spec.containers + variables.init).all(c,
          !has(c.args) && !has(c.lifecycle) && !has(c.livenessProbe) && !has(c.readinessProbe) &&
          !has(c.startupProbe) && !has(c.envFrom) && !has(c.ports) && !has(c.workingDir) &&
          !has(c.restartPolicy) && !has(c.volumeDevices)) &&
        has(object.spec.containers[0].env) &&
        size(object.spec.containers[0].env) == (variables.validate ? 2 : 1) &&
        object.spec.containers[0].env.all(e, has(e.value) && !has(e.valueFrom)) &&
        object.spec.containers[0].env[0].name == 'PLUMBLINE_JOB_DIR' &&
        object.spec.containers[0].env[0].value == '/plumbline/job' &&
        (!variables.validate || (object.spec.containers[0].env[1].name == 'PLUMBLINE_MODE' &&
          object.spec.containers[0].env[1].value == 'validate')) &&
        !has(variables.init[0].env) &&
        size(object.spec.containers[0].volumeMounts) == 3 &&
        object.spec.containers[0].volumeMounts.exists(m, m.name == 'tmp' && m.mountPath == '/tmp') &&
        object.spec.containers[0].volumeMounts.exists(m, m.name == 'containerbase' && m.mountPath == '/opt/containerbase') &&
        object.spec.containers[0].volumeMounts.exists(m, m.name == 'job' && m.mountPath == '/plumbline/job' &&
          has(m.readOnly) && m.readOnly) &&
        size(variables.init[0].volumeMounts) == 2 &&
        variables.init[0].volumeMounts.exists(m, m.name == 'tmp' && m.mountPath == '/tmp') &&
        variables.init[0].volumeMounts.exists(m, m.name == 'containerbase' && m.mountPath == '/opt/containerbase') &&
        (object.spec.containers[0].volumeMounts + variables.init[0].volumeMounts).all(m,
          !has(m.subPath) && !has(m.subPathExpr) && !has(m.mountPropagation))
      message: "plumbline-jobs: the commands, the env entry or the volume mounts are not those of the job template."
      reason: Forbidden
    # Container security contexts.
    - expression: >-
        has(object.spec.containers[0].securityContext) &&
        object.spec.containers[0].securityContext.runAsUser == 12021 &&
        object.spec.containers[0].securityContext.runAsGroup == 12021 &&
        object.spec.containers[0].securityContext.runAsNonRoot == true &&
        object.spec.containers[0].securityContext.allowPrivilegeEscalation == false &&
        object.spec.containers[0].securityContext.readOnlyRootFilesystem == true &&
        object.spec.containers[0].securityContext.capabilities.drop == ['ALL'] &&
        !has(object.spec.containers[0].securityContext.capabilities.add) &&
        has(variables.init[0].securityContext) &&
        variables.init[0].securityContext.runAsUser == 0 &&
        variables.init[0].securityContext.allowPrivilegeEscalation == false &&
        variables.init[0].securityContext.readOnlyRootFilesystem == true &&
        variables.init[0].securityContext.capabilities.drop == ['ALL'] &&
        variables.init[0].securityContext.capabilities.add == ['CHOWN'] &&
        (object.spec.containers + variables.init).all(c,
          !has(c.securityContext.privileged) && !has(c.securityContext.procMount) &&
          !has(c.securityContext.seLinuxOptions) && !has(c.securityContext.windowsOptions) &&
          !has(c.securityContext.appArmorProfile) &&
          (!has(c.securityContext.seccompProfile) || c.securityContext.seccompProfile.type == 'RuntimeDefault'))
      message: "plumbline-jobs: renovate runs as 12021 with a read-only root and no capabilities; prepare runs as 0 with CHOWN only."
      reason: Forbidden
    # Resources: Kata needs the limits; nothing above class l; memory request equals limit.
    - expression: >-
        (object.spec.containers + variables.init).all(c,
          has(c.resources.limits) && has(c.resources.requests) &&
          c.resources.limits.all(k, k in ['cpu', 'memory', 'ephemeral-storage']) && size(c.resources.limits) == 3 &&
          c.resources.requests.all(k, k in ['cpu', 'memory', 'ephemeral-storage']) && size(c.resources.requests) == 3 &&
          quantity(string(c.resources.limits['cpu'])).compareTo(quantity('2')) <= 0 &&
          quantity(string(c.resources.limits['memory'])).compareTo(quantity('8Gi')) <= 0 &&
          quantity(string(c.resources.limits['ephemeral-storage'])).compareTo(quantity('24Gi')) <= 0) &&
        quantity(string(object.spec.containers[0].resources.requests['memory'])).compareTo(
          quantity(string(object.spec.containers[0].resources.limits['memory']))) == 0 &&
        quantity(string(variables.init[0].resources.limits['memory'])).compareTo(
          quantity(string(object.spec.containers[0].resources.limits['memory']))) <= 0 &&
        quantity(string(variables.init[0].resources.limits['cpu'])).compareTo(
          quantity(string(object.spec.containers[0].resources.limits['cpu']))) <= 0
      message: "plumbline-jobs: each container needs cpu, memory and ephemeral-storage limits at or below class l."
      reason: Forbidden
    # Configuration check Pod: a short deadline and class s at most.
    - expression: >-
        !variables.validate ||
        (object.spec.activeDeadlineSeconds <= 300 &&
         quantity(string(object.spec.containers[0].resources.limits['cpu'])).compareTo(quantity('1')) <= 0 &&
         quantity(string(object.spec.containers[0].resources.limits['memory'])).compareTo(quantity('3Gi')) <= 0 &&
         quantity(string(object.spec.containers[0].resources.limits['ephemeral-storage'])).compareTo(quantity('8Gi')) <= 0)
      message: "plumbline-jobs: a configuration check Pod has a deadline of 300 s at most and the limits of class s at most."
      reason: Forbidden
    # Volumes: two ext4 work disks and the Secret of the same name.
    - expression: >-
        has(object.spec.volumes) && size(object.spec.volumes) == 3 &&
        object.spec.volumes.all(v, v.name in ['tmp', 'containerbase', 'job']) &&
        object.spec.volumes.exists(v, v.name == 'tmp' && has(v.emptyDir) && has(v.emptyDir.sizeLimit) &&
          (!has(v.emptyDir.medium) || v.emptyDir.medium == '') &&
          quantity(string(v.emptyDir.sizeLimit)).compareTo(quantity('18Gi')) <= 0) &&
        object.spec.volumes.exists(v, v.name == 'containerbase' && has(v.emptyDir) && has(v.emptyDir.sizeLimit) &&
          (!has(v.emptyDir.medium) || v.emptyDir.medium == '') &&
          quantity(string(v.emptyDir.sizeLimit)).compareTo(quantity('4Gi')) <= 0) &&
        object.spec.volumes.exists(v, v.name == 'job' && has(v.secret) &&
          v.secret.secretName == object.metadata.name && has(v.secret.defaultMode) &&
          v.secret.defaultMode == 292 && !has(v.secret.items))
      message: "plumbline-jobs: the volumes must be emptyDir tmp and containerbase with sizeLimit and the Secret with the Pod name."
      reason: Forbidden
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: plumbline-job-pods
spec:
  policyName: plumbline-job-pods
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: plumbline-jobs
```

Notes:

- `defaultMode: 0444` in YAML is `292` in the API object.
- The Kubernetes CEL quantity library has `quantity()` and `compareTo()`. The CEL documentation gives Kubernetes 1.28 in the text of the library and 1.29 in its table of libraries. The cluster runs 1.37.2, a later version than both (Kubernetes CEL documentation, URL in the Sources line; context.md).
- A runtime error in an expression denies the Pod, because `failurePolicy` is `Fail`. The `has()` guards give a clear message for the usual faults.
- The kubelet writes the Pod status through `pods/status`, which the policy does not match. The garbage collector changes only metadata, so the object still passes (r3 §5.8, model note at gitops-pods.yaml:L42-L45).
- Tests in the style of `tests/helm/test_gitops_pods.py` check the exact Pod that the controller builds, and one Pod for each refused rule (r3 §5.8).

### 5.8.2 Pod Security and the namespace

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: plumbline-jobs
  labels:
    pod-security.kubernetes.io/enforce: baseline
    pod-security.kubernetes.io/audit: restricted
    pod-security.kubernetes.io/warn: restricted
```

- PSA enforces `baseline` while the root init container exists (ADR-020). `baseline` allows `runAsUser: 0` and the capability `CHOWN`. `restricted` refuses both. The `arc-systems` namespace uses the same label set (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/main.tf:L60-L80).
- If test T5 shows that Kata applies `fsGroup` to block-plain volumes, Plumbline removes the init container, adds `fsGroup: 12021` and enforces `restricted`. This change needs a new admission policy (open technical item 4 of design Part F).
- `plumbline-jobs` is not a GitOps namespace. Argo CD cannot create Pods there (ADR-020; r3 §5.8).

### 5.8.3 Kubernetes RBAC

Only the controller ServiceAccount can create Pods and Secrets in `plumbline-jobs`. It has no `pods/exec`, no `pods/ephemeralcontainers` and no `update` (r3 §5.8; ADR-013). The ARC manager Role is the model (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/main.tf:L158-L214).

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: plumbline-controller
  namespace: plumbline-jobs
rules:
  - apiGroups: [""]
    resources: [pods]
    verbs: [create, get, list, watch, delete]
  - apiGroups: [""]
    resources: [pods/log]
    verbs: [get]
  - apiGroups: [""]
    resources: [secrets]
    verbs: [create, get, list, watch, delete, patch]
  - apiGroups: [""]
    resources: [resourcequotas]           # gate quota (Section 4.9)
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: plumbline-controller-nodes
rules:
  - apiGroups: [""]
    resources: [nodes]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [namespaces]               # probe of the gate kube-api (Section 4.9)
    resourceNames: [plumbline-jobs]
    verbs: [get]
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: plumbline-job
  namespace: plumbline-jobs
automountServiceAccountToken: false
```

- The bindings name the ServiceAccount of `plumbline-controller` in `plumbline-system`.
- Two rules need the read access to nodes. The cluster cap counts the ready Kata nodes (ADR-006). The controller detects a node loss (Section 5.10). (Design decision; it adds one read-only right to the list of ADR-013.)
- The gates `quota` and `kube-api` need two more read-only rights: the ResourceQuota of `plumbline-jobs` and a `get` of that one namespace ([Section 4.9](04-discovery-scheduling.md), ADR-026). (Design decision.)
- The ServiceAccount `plumbline-job` has no binding.

Sources: ADR-006, ADR-013, ADR-020, ADR-025, ADR-026; EE-212, EE-213; r3 §5.8; P1 §5.7; P2 §5.9; P3 §5.7; design Part F (open technical item 4); h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-pods.yaml:L42-L251; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/main.tf:L60-L80, L158-L214; https://kubernetes.io/docs/reference/using-api/cel/ and https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/ (accessed 2026-11-28); context.md.

## 5.9 Status mapping

### 5.9.1 Inputs

The controller maps the outcome from three inputs (ADR-013, ADR-022):

| Input | Trust | Fields |
| --- | --- | --- |
| Kubernetes Pod status | Trusted. The job cannot forge `OOMKilled`, `DeadlineExceeded` or `Evicted` (r3 §5.11). | Phase, `status.reason`, `status.message`, the `terminated.exitCode` and `terminated.reason` of the container `renovate`, the reasons of a container that waits, the conditions, the node state. |
| `job_result` from `plumbline-api` | Untrusted, scoped to one repository. A fake value changes only the status of its own repository. | `exit_code_reported`, the `Repository finished` line (yes or no), `cli_status`, `cli_result`, `duration_ms`, `report_present` (I-08). |
| Controller facts | Trusted | Cancel request of a user, system stop (suspend or removal), mint failure, create failure, `maxPending`, node loss, deletion by another client. |

The controller never parses job uploads or log text (ADR-013). `plumbline-api` parses them and writes only the validated scalars of `job_result` ([Section 7.6](07-api-reporting-events.md)).

### 5.9.2 Outcome enum

Plumbline has one closed `outcome` enum (U-09). Each value has one meaning:

| `outcome` | Meaning | EE `TerminationSummary` | `err.name` | Repository status after | Retry |
| --- | --- | --- | --- | --- | --- |
| `success` | The CLI finished the repository. | `success` | — | `status` of the `Repository finished` line | No |
| `cli-error` | The CLI ended in a platform, configuration, temporary or other error group (exit 4 to 7). | `cli-error` | — | `failed` | No |
| `unknown-error` | The result is unknown: exit 8, or no `Repository finished` line. | `unknown-error` | — | `unknown` | No |
| `timeout` | Kubernetes stopped the Pod at `activeDeadlineSeconds`. | `timeout` | — | `timeout` | No |
| `kernel-out-of-memory` | The guest kernel stopped the CLI for memory, or the CLI result is `out-of-memory`. | `cli-error` | `kernel-out-of-memory` | Internal `kernel-out-of-memory`; the EE API shows `resource-limit` | No |
| `resource-limit` | The disk limit stopped the job, or the CLI result is `disk-space`. | `cli-error` | `resource-limit` | `resource-limit` | No |
| `infra-failure` | The Pod did not start, the node or the sandbox went away, or a drain or eviction stopped it. | `worker-failure` | `infra-failure` | Unchanged; `unknown` after the second failure in a row | One |
| `access-token-error` | The mint failed or its response did not pass the checks. | `access-token-error` | — | Unchanged | One, after 60 s |
| `cancelled` | A user or the system cancelled the job. A user cancels through the API or the UI. The system (App Sync) cancels an active job at a suspend or a removal ([Section 4.3](04-discovery-scheduling.md), ADR-026). | `purged` | `cancelled` | Unchanged | No |
| `purged` | The purge task or App Sync removed the `pending` entry ([Section 4.7](04-discovery-scheduling.md), U-17). An active job never gets this outcome. | `purged` | `purged` | Unchanged | No |

Plumbline never sets `error-fetching-new-job`, because it has no fetch loop (U-09). EE has no `cancelled` value, so a cancel shows as `purged` with `plumblineOutcome: cancelled` (ADR-022; J §4.3).

Flags add facts without a new outcome (design decision):

| Flag | Condition |
| --- | --- |
| `child-oom` | `OOMKilled` with exit code 0. A child process ran out of memory, and the CLI went on (r3 §5.11). |
| `logged-errors` | Exit code 1 with a `Repository finished` line. The CLI logged an error, but the repository result is not in an error group (Renovate spec Section 2.7). |
| `ingest-timeout` | No `job_result` within the ingest wait. |
| `no-report` | No report upload. |

The finalize statement writes the flags of an attempt into `job_attempt.flags` and `job_history.flags` ([Section 3.2](03-data-model.md), ADR-026). Both columns are text arrays with only these four values. The operation `GET /plumbline/v1/jobs/{jobId}` returns them ([Section 7.4](07-api-reporting-events.md)). The EE operations do not show them. The counter `plumbline_job_flags_total{flag}` counts each flag ([Section 10.4](10-operations.md)).

### 5.9.3 Rules

The controller reads the final Pod status after the phase is `Succeeded` or `Failed`. The container reason can be `Error` with exit code 137. Then the controller reads the status again after 5 s, because containerd can report `Error` before `OOMKilled` (r3 §2.2; ADR-022). Then the first rule that matches gives the outcome (ADR-022; U-08):

| # | Observation | `outcome` | Repository status |
| --- | --- | --- | --- |
| 1 | A cancel request of a user exists for the job (`job_cancel` reason `user`). | `cancelled` | Unchanged |
| 2 | A system stop exists for the job (`job_cancel` reason `suspend` or `removed`, Section 4.3). | `cancelled` | Unchanged |
| 3 | The mint failed, or its response did not pass the checks of Section 5.5.2 or Section 5.5.8. | `access-token-error` | Unchanged |
| 4 | The Pod never reached `Running`: create refused by the admission policy or for an object that is not valid, image pull failure, `Unschedulable`, sandbox failure, a failed init container `prepare`, or `maxPending` passed. | `infra-failure` | Unchanged |
| 5 | Node lost (Section 5.10), sandbox lost, or another client deleted the Pod before the container ended. | `infra-failure` | Unchanged |
| 6 | `status.reason` is `DeadlineExceeded`. | `timeout` | `timeout` |
| 7 | `status.reason` is `Evicted`, and `status.message` names the ephemeral storage or an emptyDir volume. | `resource-limit` | `resource-limit` |
| 8 | Container reason `OOMKilled`, and the exit code is not 0. | `kernel-out-of-memory` | Internal `kernel-out-of-memory` |
| 9 | Exit code 143, or 137 without `OOMKilled`. Kubernetes stopped the container from outside: drain, eviction or the end of the grace period. | `infra-failure` | Unchanged |
| 10 | Exit code 80 (wrapper input refused). | `infra-failure`. The controller adds 1 to `plumbline_job_wrapper_input_refused_total{pool}`, and the alert `PlumblineWrapperInputRefused` fires ([Section 10.5](10-operations.md), ADR-035). | Unchanged |
| 11 | Exit code 3 and `cli_result` is `out-of-memory`. | `kernel-out-of-memory` | Internal `kernel-out-of-memory` |
| 12 | Exit code 3 and any other `cli_result`, also none. The group has only `disk-space` and `out-of-memory`. | `resource-limit` | `resource-limit` |
| 13 | Exit code 0 and a `Repository finished` line. | `success` | `cli_status`; `OOMKilled` adds `child-oom` |
| 14 | Exit code 1 and a `Repository finished` line. | `success`, flag `logged-errors` | `cli_status` |
| 15 | Exit code 4, 5, 6 or 7. | `cli-error` | `failed` |
| 16 | All other cases: exit code 8, or 0, 1 or 2 without the line, or any other code. | `unknown-error` | `unknown` |

After the second `infra-failure` in a row for one repository, the repository status becomes `unknown` (`InfraInARow`, Section 5.9.6).

A create that the ResourceQuota or an API server failure refuses is a release, not an outcome (Section 5.1.5). It never comes to these rules. Rules 1 and 2 give the same outcome. They differ only in `requested_by`: the user, or `system:app-sync`.

Rules for a `job_result` that is not there after the ingest wait:

- The rules that need the line or `cli_result` see "no line" and "no result".
- Exit code 0 is an exception. It gives `success` with the repository status unchanged and the flag `ingest-timeout`. An outage of the ingest then does not change the status of every repository.

Exit code 1 with a line is a case that ADR-022 does not name. Rule 14 is a design decision of this part. With `exitCodeForErrors: true`, the codes 3 to 8 come before code 1 (Renovate spec Section 2.7). Thus code 1 with a line means a result outside the error groups.

### 5.9.4 Scheduler effect

- CAPPED selects `resource-limit`, `timeout` and the internal `kernel-out-of-memory` (ADR-022; EE-026, [Section 4.4](04-discovery-scheduling.md)).
- HOT selects the internal status `new`. The EE API shows `new` as `unknown`, because `RepositoryStatus` has no `new` (U-07).
- Two `infra-failure` outcomes in a row for one repository raise an alert ([Section 10.5](10-operations.md)).

### 5.9.5 EE views of a job

| EE field | Plumbline rule |
| --- | --- |
| `ActiveJobStatus` (EE-076) | `pending` for the state `pending`. `running` for `claimed`, `starting`, `running` and `finishing`: the job left the queue. (Design decision.) |
| `JobReport.status` (EE-078) | A closed enum: `pending`, `running`, and the `TerminationSummary` values of Section 5.9.2. |
| `plumblineOutcome` | Extension field with the `outcome` value in every job object, except the two schemas with `additionalProperties: false` (ADR-011). |
| `RepositoryStatus` (EE-080) | `activated`, `disabled`, `onboarded`, `onboarding`, `unknown`, `failed`, `resource-limit`, `timeout`. The internal values `new` and `kernel-out-of-memory` show as `unknown` and `resource-limit`. |
| `JobSummary.err` | `name` from the table of Section 5.9.2. `message` comes only from trusted fields, for example the Kubernetes message, at most 1024 characters (design decision). |
| `ArtifactErrors` (EE-079) | `plumbline-api` builds the map from the artifact errors in the debug log of the CLI (renovate/lib/workers/types.ts:L42). It redacts `stderr` before storage by pattern only, because it holds no tenant secret values. The exact-value redaction happens before the upload, in the wrapper inside the VM (Section 5.3.3). [Section 7.6](07-api-reporting-events.md) gives the extraction and the patterns. |

### 5.9.6 Classifier interface

The classifier is a pure function. A table test covers each rule of Section 5.9.3.

```go
package execution

type Outcome string // closed enum of Section 5.9.2

type PodFacts struct {
	ReachedRunning  bool
	NeverStarted    string // "", "create-refused", "image-pull", "unschedulable", "sandbox", "init-failed", "maxpending"
	Reason          string // status.reason, for example "DeadlineExceeded" or "Evicted"
	Message         string // status.message
	ExitCode        *int32 // container renovate; nil if it never ended
	TermReason      string // terminated.reason after the second read: "OOMKilled", "Error", "Completed"
	NodeLost        bool
	DeletedByOther  bool
}

type JobResult struct { // plumbline-api ingest; untrusted, one repository
	FinishedLine  bool
	CLIStatus     string // activated, onboarded, onboarding, disabled, unknown
	CLIResult     string // for example done, disk-space, out-of-memory
	ReportPresent bool
}

type ControllerFacts struct {
	CancelledByUser   bool // job_cancel reason "user" (rule 1)
	CancelledBySystem bool // job_cancel reason "suspend" or "removed" (rule 2)
	MintFailed        bool
	InfraInARow       int  // infra-failure outcomes of this repository just before this job
}

type Classification struct {
	Outcome    Outcome
	EESummary  string   // TerminationSummary
	ErrName    string   // JobSummary.err.name
	RepoStatus string   // "" means unchanged
	Flags      []string // child-oom, logged-errors, ingest-timeout, no-report
	Retry      bool
}

// Classify applies the rules of Section 5.9.3 in order. r is nil after an ingest timeout.
func Classify(p PodFacts, r *JobResult, c ControllerFacts) Classification
```

Sources: ADR-011, ADR-013, ADR-021, ADR-022, ADR-026; U-07, U-08, U-09, U-17; EE-026, EE-076 to EE-081; J §4.3; r3 §2.2, §4.6, §5.11; P1 §5.8; P2 §5.10; P3 §5.8; Renovate spec Sections 2.7, 2.25; renovate/lib/workers/types.ts:L42; OA:L2464-L2468, L2652-L2671, L2857-L2891, L3141-L3151.

## 5.10 Cancellation, retries, drains and adoption

### 5.10.1 Cancel of an active job

EE documents no cancel of a job that runs (r3 §3). Plumbline adds one through the extension API `/plumbline/v1/` ([Section 7.4](07-api-reporting-events.md)). `plumbline-api` inserts a `job_cancel` row with the reason `user` and sends a notification ([Section 3.3](03-data-model.md)). App Sync inserts the same kind of row for a system stop, with the reason `suspend` or `removed` and `requested_by` = `system:app-sync` ([Section 4.3](04-discovery-scheduling.md), ADR-026). For both, the controller leader then does these steps:

1. Revoke the job token and the preset token (Section 5.5.3). From now on, the job cannot write to GitHub.
2. Delete the Valkey user of the job.
3. Delete the Pod with its grace period of 30 s. The wrapper uploads the partial log and exits with 143.
4. Delete the Secret. Map the outcome `cancelled` (rule 1 or rule 2 of Section 5.9.3). Write the history row. The job gets no retry.

A cancel request for a `claimed` row stops the start steps. The controller revokes what it made so far, and the outcome is `cancelled`. The job API token stays valid during the grace period, so the partial log can arrive. Branches and pull requests from before the cancel stay. The next run reconciles them, because each run computes the target state from the repository (r3 §4.7). A cancel of a job in the queue removes the entry ([Section 4.7](04-discovery-scheduling.md)).

### 5.10.2 Retries

| Outcome | Retry | Delay | Priority |
| --- | --- | --- | --- |
| `infra-failure` | At most one | None | The old priority |
| `access-token-error` | At most one | 60 s (initial) | The old priority |
| All other outcomes | None. The schedulers run the repository again (EE-024 to EE-027). | — | — |

Rules (ADR-022; U-14):

- The retry follows [Section 3.3.8](03-data-model.md), the authority for the retry shape. Without a follow-up entry, the same row goes back to `pending` with its job ID, its priority and its `attempts` (case A). The next claim adds a new `job_attempt` row and a new log key. With a follow-up entry, the controller finalizes the job and merges it into the follow-up entry (case B).
- `attempts` counts the claims (U-14). A job with `attempts` = 2 gets no third claim. A released claim does not count, because the release takes one from `attempts` (Section 5.1.5).
- Before the row goes back to `pending`, the controller revokes the old tokens. Then it deletes the old Pod and the old Secret and waits until both are gone from the Kubernetes API (ADR-026). The next attempt uses the same Pod name and the same Secret name. A create while an old object exists fails with `AlreadyExists`. The garbage collector deletes a Secret only some time after its Pod, so the controller must not rely on it here.
- The row has the state `finishing` during this wait. A row in `starting` or `running` whose Pod is lost gets the state `finishing` first. The wait has a limit of 60 s (initial).
- After the limit, the row stays `finishing`. This is the hold `cleanup`. In the hold, the controller repeats the delete of the Pod and of the Secret each 30 s (initial) and logs a warning at each repeat. The hold has no time limit and no outcome of its own. The retry transaction of [Section 3.3](03-data-model.md) runs only when both objects are gone.
- A `claimed` row normally has no Pod. The delete of its Secret is complete when the API call returns. Thus, such a row has no wait and no hold.
- A `claimed` row can have a Pod in two cases: the old leader stopped after the Pod create (Section 5.10.4), or a create got the answer `409` (Section 5.1.5). A retry of such a row uses the same delete and wait. The row stays `claimed` during the wait.
- A Pod on a lost node counts as gone after the force delete of Section 5.10.4. The controller deletes its Secret in the same step.
- Each attempt gets a new `job_attempt` row, a new job token and a new job API token in a new `job_token` row. It also gets a new Valkey user and a new Pod. The job ID stays.

### 5.10.3 Node drain and controller updates

- **Drain.** kured drains a node before a reboot. The bare job Pod gets SIGTERM. In a kured drain, the grace period is 180 s, not the 30 s of the Pod spec. The kured flag `--drain-grace-period` replaces the grace of the Pod (`drain_grace_period: "180"`, h3xinfra@d70d0fb:inventory/production/host_vars/k8s/kured.yml:L22; [Section 10.1.2](10-operations.md)). Other deletes, for example a cancel, use the 30 s of `limits.jobTerminationGrace`. The wrapper ends its uploads 20 s after SIGTERM (Section 5.3.3). Thus it needs no more than 30 s, and both values are sufficient. The wrapper uploads the partial log and exits with 143. Rules 5 and 9 give `infra-failure`, and the job goes back to the queue with its old priority (ADR-022; U-15). The ARC runners have the same rule: "kured drains and node faults stop the jobs on that node" (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L297).
- **No PodDisruptionBudget.** A job never blocks a drain (ADR-020).
- **Controller update.** Job Pods do not depend on the controller process. A rolling update of `plumbline-controller` does not stop them. The new leader adopts them (U-15). This replaces the EE graceful stop on SIGINT (EE-069).

### 5.10.4 Node loss

The controller watches the nodes (Section 5.8.3). The controller treats a node as lost when its `Ready` condition is not `True` for `nodeLostAfter` (120 s, initial). Then the controller does these steps for each job Pod on that node:

1. Revoke the job token, delete the Valkey user, and end the job API token.
2. Delete the Pod with `gracePeriodSeconds: 0`. The kubelet of a lost node cannot confirm a normal delete. Delete the Secret.
3. Map `infra-failure` (rule 5). Run the retry of Section 5.10.2.

A partitioned node can still run the old VM. Its credentials are dead after step 1, so two runs cannot write to one repository (r3 §4.6). When the node comes back, the kubelet stops the Pod, because the API object is gone. (Inference.)

### 5.10.5 Leader change and fencing

- Only the leader creates, deletes or patches job objects. Each database write of the leader checks the epoch in the same transaction (ADR-005).
- The leader creates a Pod only while its lease is valid by its own clock. It keeps a margin of 5 s before the TTL ends (design decision). A deposed leader thus stops its creates before a new leader can take the lease.
- The Pod name contains the job ID. A second create for the same job fails with `AlreadyExists`.
- The partial unique index `job_one_active` allows one active entry for each repository ([Section 3.2](03-data-model.md)). Thus a second Pod for the same repository needs a second active job. The index refuses it.

### 5.10.6 Adoption

At each lease take, the new leader lists the Pods and the Secrets with the label `app.kubernetes.io/name=plumbline-job` in `plumbline-jobs`. Job adoption uses only the objects with the label `plumbline.h3x.cat/kind=job`. It compares them with the active job rows (U-14). A Secret can have 1 MiB. Thus the leader reads the Secrets in pages of 5 (initial), and it keeps only the values that the adoption needs. (Design decision, ADR-040.) The first row of the table that matches decides:

| Found | Action |
| --- | --- |
| Pod and an active row in `starting`, `running` or `finishing`, Pod not ended | Attach the status watch. Follow the log again with `sinceTime` = the time of the last stored line (Section 5.11). |
| Pod and an active row in `claimed`, Pod not ended | The old leader stopped after the Pod create and before the write of `starting`. Adopt the Pod: patch the ownerReference if it is absent, write `starting` with the values below, then attach the status watch (ADR-026). |
| Pod and an active row, Pod ended | Finalize: revoke, map, history, delete (Section 5.1.5, steps 12 to 14). |
| Pod without an active row | Revoke the tokens from the Secret. Delete the Valkey user, the Pod and the Secret. Log the event `orphan-pod`. |
| Secret without an owner and without a Pod | Revoke the tokens from the Secret. If the Secret has `RENOVATE_REDIS_URL`, delete the Valkey user. Delete the Secret. (Design decision, ADR-036.) |
| Secret without an owner and with its Pod | Patch the ownerReference (step 7). |
| Active row in `starting`, `running` or `finishing` without a Pod | Revoke the tokens if the Secret exists. Delete the Secret. Map `infra-failure` (rule 5). Run the retry of Section 5.10.2. |
| Active row in `claimed` without a Pod | A token of the old leader can exist that nobody can revoke. It expires within one hour (ADR-008). Map `infra-failure`. Run the retry of Section 5.10.2. |

"The tokens" are the job token and the preset token (Section 5.5.8). For a `claimed` row with a Pod, the new leader takes the values of the `starting` write from the objects ([Section 3.3](03-data-model.md)):

| Value | Source |
| --- | --- |
| Pod name, image digest, CLI version | The Pod name and the image reference of the container `renovate` |
| Size class | The label `plumbline.h3x.cat/class` |
| Valkey user | `plb-job-<jobId>`, the fixed name of step 4 |
| Token expiry | The time of the adoption + 3600 s. A token lives 3600 s from its mint, and the mint was before the adoption. Thus, the real time is not later than this value. |

Configuration check Pods have the label `plumbline.h3x.cat/kind=validate`. Job adoption ignores them. Section 5.16 gives their adoption rules.

Plumbline keeps `last_alive` and `attempts` of EE with these meanings (EE-075, U-14):

- `last_alive` is the time of the newest stored log chunk of the job.
- `attempts` counts the claims (Section 5.10.2).
- No Worker heartbeat exists. The leader lease of ADR-005 is the lease of all active jobs.

Sources: ADR-005, ADR-008, ADR-020, ADR-022, ADR-025, ADR-026; U-14, U-15, U-17; EE-024 to EE-027, EE-069, EE-075; r1 §4; r3 §3, §4.6, §4.7, §5.13; P1 §5.9; P2 §5.11; P3 §5.9; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L297.

## 5.11 Log capture and the job's log of record

### 5.11.1 Live capture of stdout

- stdout of the CLI stays at `info` level in JSON (`LOG_LEVEL=info`, `LOG_FORMAT=json`). The cluster Loki pipeline also collects it (Renovate spec Section 10.4 R10).
- The controller follows `pods/log` of the container `renovate` with `follow=true` and `timestamps=true` from the Pod start (ADR-023).
- It cuts the stream at line ends into chunks of at most 1 s or 256 KiB (initial). The controller cuts a line longer than 1 MiB (initial).
- The controller flushes the stdout of one job each second, or when 1 MiB of text waits (initial). One flush stores all chunks that wait ([Section 3.3](03-data-model.md)). At most 2 jobs store their chunks at the same time (initial), because each store holds the lease row ([Section 3.4.3](03-data-model.md)). (Design decision, ADR-040.)
- One attempt stores at most `limits.uploads.logMaxBytes` of text ([Section 9.2](09-configuration.md)), the same limit as for its debug log. The text counts before the compression. The line that reaches the limit is the last line of the CLI that the controller stores. In the same chunk, the controller adds one marker line, a JSON line of level 40 with the name `plumbline`. Thus the live view, the raw event stream and the fallback log show that lines are missing. The controller then reads the stream on without a store, and at the end it writes the count of these lines to its log. A new leader reads the size of the stored text from PostgreSQL, so an attempt gets only one marker. (Design decision, ADR-040.)
- Before it stores a chunk, it replaces the exact bytes of the secrets that it knows with `**redacted**`. These are the job token, the preset token, the Valkey password, the job API token and the tenant secrets of the job. The tenant secrets are each host-rule `token`, `password` and `httpsPrivateKey`, and each value of `renovateSecretsFile` and `jobEnvFile`. This is a byte replace, not a parse (ADR-013, ADR-023). The controller replaces each run of overlapping secret values with one `**redacted**`; the order of the list does not matter.
- It stores each chunk as opaque zstd bytes in PostgreSQL within approximately 1 s ([Section 3.5](03-data-model.md)). The chunks feed the live view of the UI, the EE raw event stream ([Section 7.9](07-api-reporting-events.md)) and the fallback log.
- After a leader change, the new leader follows the log again with `sinceTime`. It drops the lines whose timestamp is not later than the last stored line.
- The chunk `seq` starts at 0 and counts across the attempts of a job. The first chunk of a retry, and the first chunk after a leader change, take the next value after the largest stored `seq` of the job. Thus the event `id` of the live log stream names one line of the job ([Section 7.4](07-api-reporting-events.md)). (Design decision, ADR-038.)

**Memory.** The code of a job can print without an end, and faster than PostgreSQL stores the chunks. The log stays on the node until the controller reads it. Thus a capture that has no room, or that cannot store its lines, reads no more lines, and it drops none. The values are initial. (Design decision, ADR-040.)

| Part | Bound |
| --- | --- |
| The text of all jobs of the process, from the read to the commit | 64 MiB. A capture that gets no room waits. |
| The text of one job | 4 MiB. The reader of the stream gives the writer at most 64 KiB of lines together, or one longer line. The writer takes no more lines while a store runs or after a store that failed. |
| The compression | One zstd encoder for all jobs, with a window of 256 KiB |
| One transaction of a flush | 1 MiB of compressed chunks, but at least one chunk |
| One log stream of the Kubernetes API | A receive window of 256 KiB. The default of Go is 4 MiB. The other clients of the Kubernetes API keep it. |

Limit: the kubelet rotates container logs at 10 Mi, and a follower of a rotated file loses lines (r3 §5.12). Thus debug lines never go to stdout. Test T10 measures the stdout size at `info`. A job that prints faster than the controller stores can lose lines in this way. The debug log of Section 5.11.2 has them.

### 5.11.2 Log of record

- The log of record is the debug file `LOG_FILE=/tmp/plumbline/log.ndjson` with `LOG_FILE_LEVEL=debug`. The wrapper uploads it with `PUT /job/v1/log` at the end or after SIGTERM (ADR-023).
- The level `debug` is necessary. The statistics lines that the ingest reads, and the line `PR created`, are at `debug` (Section 5.2.4). The CLI also uses `debug` for `LOG_FILE` when `LOG_FILE_LEVEL` is absent (renovate/lib/logger/bunyan.ts:L56). The fixed line makes the level independent of that default.
- The upload cap is `PLUMBLINE_LOG_MAX_BYTES` (initial 128 MiB). A larger file goes up as its last part, with the header `Plumbline-Truncated: true`. The last part starts after the first line feed after the cut. A cut can fall inside a value of the Secret key `redact`, and no value has a line feed. Thus, the last part has no piece of a cut value. The redaction can make the text longer, because `**redacted**` is longer than a value of 8 to 11 bytes. If the redacted part is larger than the cap, the wrapper cuts it again in the same way. If no whole line is left, the log does not go up.
- `LOG_CONTEXT` is the job ID. The CLI uses `LOG_CONTEXT` if the variable has a value (renovate/lib/logger/index.ts:L22-L25).
- The S3 and filesystem stores use the EE key layout `<org>/<repo>/<YYYYMMDD_HHmmss>_<logContext>.log` with the job start time in UTC (EE-097; U-27). [Section 3.5](03-data-model.md) gives the stores. [Section 3.6](03-data-model.md) gives the retention of 30 days.
- A node loss or an OOM of QEMU on the node can stop the upload. The stored stdout chunks are then the log of the job. The API returns them (EE-100; [Section 7.3](07-api-reporting-events.md)).

### 5.11.3 Redaction and access

- The CLI redacts the secrets that it knows (Renovate spec Section 5.10).
- Before the upload, the wrapper replaces the exact secret values of the Secret key `redact` in the debug log and the report (Section 5.3.3). `plumbline-api` then redacts the artifact errors by pattern only ([Section 7.6](07-api-reporting-events.md)).
- The controller revokes or deletes the per-job credentials at the job end. A value in an uploaded debug log is then dead. (Inference of ADR-023.)
- Logs contain repository data and need access control (Renovate spec Section 5.14). The API returns a log only with `repo:read` or a System API secret or key ([Section 8.4](08-auth-rbac-ui.md)).
- In Loki, the job ID and the repository are JSON fields, not labels (ADR-023).

Sources: ADR-038; ADR-013, ADR-023, ADR-026; EE-097, EE-100; U-27; r3 §5.12; P1 §5.10; P2 §5.12; P3 §5.10; Renovate spec Sections 5.10, 5.14, 10.4; renovate/lib/logger/index.ts:L22-L25; renovate/lib/logger/bunyan.ts:L56.

## 5.12 Placement, concurrency and quotas

### 5.12.1 Placement

| Component | Nodes | Reason |
| --- | --- | --- |
| Job Pods | `h3xsrv01`, `h3xsrv02`, `h3xsrv03`, through the RuntimeClass | Kata runs only on these amd64 nodes (r3 §5.9). Layer 34 lists `h3xsrv03` last, because its hardware is not reliable (locals.tf:L56-L58). |
| `plumbline-controller` | arm64 nodes, never a Kata node | It holds the App key. A VM escape gives root on that node (r3 §5.9, §6; design Part B). |
| `depot-kv` | Prefer a node without Kata | Same reason; after the L1 memory measurement (ADR-009). |

No arm64 job pool can exist with Kata isolation on this cluster. The admission policy requires `kata-ci`, and Kata is only on the amd64 nodes (r3 §5.9; P1 §4.6).

### 5.12.2 Caps

[Section 4.9](04-discovery-scheduling.md) checks the caps in the claim. This part gives the Kubernetes side. The values are the defaults of Q16, to tune after T8 and T9.

| Cap | Initial value | Where Plumbline enforces it |
| --- | --- | --- |
| Jobs for each repository | 1 | Partial unique index of the active entries (ADR-004) |
| Jobs for each tenant | 2 | Claim query (Section 4.9) |
| Jobs for each pool | `maxConcurrentJobs` of the pool | Claim query (Section 4.9) |
| Jobs for each node | 2 | Topology spread with `maxSkew: 1`, `DoNotSchedule` and `nodeTaintsPolicy: Honor`, plus the cluster cap below |
| Jobs in the cluster | min(6, ready Kata nodes x 2) | Claim query; the ResourceQuota as a backstop |
| Starts for each tenant | 2 for each minute | Dispatcher (Section 4.9) |

The per-node cap works in this way (ADR-006; P1 §4.6). The cluster cap is "ready Kata nodes x 2". Then an even spread puts at most 2 jobs on each ready node. `nodeTaintsPolicy: Honor` removes a cordoned or NotReady node from the spread, so that node does not hold the others back. (Inference from the spread rules: the default `Ignore` counts such a node as a domain with 0 Pods. Then only 2 jobs fit on the 2 other nodes. M1 tests both cases.) A Pod that stays `Pending` past `maxPending` goes back to the queue as `infra-failure`.

A "ready Kata node" has the label `h3xinfra.io/kata-ci=true`, the condition `Ready=True` and no `unschedulable` flag.

### 5.12.3 ResourceQuota and PriorityClass

The quota of `plumbline-jobs` is for 6 jobs of class `m` with the overhead (r3 §5.14). The quota counts the Pod overhead (r3 §5.14). A class `l` job uses more of the quota, so fewer jobs then run at the same time.

```yaml
apiVersion: v1
kind: ResourceQuota
metadata:
  name: plumbline-jobs
  namespace: plumbline-jobs
spec:
  hard:
    pods: "8"                          # 6 jobs and 2 Pods that stop (the gha-runners rule)
    requests.cpu: "6"                  # 6 x (500m + 500m)
    limits.cpu: "15"                   # 6 x (2 + 0.5)
    requests.memory: 28416Mi           # 6 x (4Gi + 640Mi)
    limits.memory: 28416Mi
    requests.ephemeral-storage: 12Gi   # 6 x 2Gi
    limits.ephemeral-storage: 72Gi     # 6 x 12Gi
---
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata:
  name: plumbline-job
value: 1000                            # initial; below h3xinfra-app-background (10000)
preemptionPolicy: Never
globalDefault: false
description: "Plumbline job Pods: never preempt other Pods."
```

- A job never preempts another Pod. A platform Pod with a higher priority can preempt a job. The job then ends as `infra-failure` and goes back to the queue (rules 5 and 9). (Design decision.)
- The value `10000` of `h3xinfra-app-background` comes from h3xinfra@d70d0fb:playbooks/01-priorityclasses/standup.yml:L48-L61. The value `1000` is initial.
- The Pod of a configuration check job (class `s`) counts against the ResourceQuota (Section 5.16). It does not count against the caps of Section 5.12.2. If the quota refuses its create, the check stays `pending`, and the controller tries the create again each 30 s (initial).
- The gate `quota` of [Section 4.9](04-discovery-scheduling.md) reads `status.hard` and `status.used` of this quota (ADR-026).

### 5.12.4 Memory and disk budget

| Budget | Value | Status |
| --- | --- | --- |
| Class `m` with overhead, one job | 4736Mi memory, 12Gi disk | Computed (Section 5.6) |
| Two jobs on one node | 9472Mi memory, 24Gi disk | Computed |
| ARC runners on the same nodes | Up to 6 runners, 8832Mi memory and 18Gi disk each | h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L78-L101 |
| Free root file system of a Kata node | 48 to 60 GiB | context.md |
| Two jobs and two runners on one node | Up to 60 GiB of disk | (Inference of r3 §5.10: disk, not memory, can limit the concurrency.) |
| Memory of the other workloads on the Kata nodes | Not measured | Measure before the pilot with the query below. |

```promql
max by (node) (kube_node_status_allocatable{resource="memory", node=~"h3xsrv0[1-3]"})
- sum by (node) (kube_pod_container_resource_requests{resource="memory", node=~"h3xsrv0[1-3]"})
```

kube-state-metrics reports the Pod overhead in separate experimental series, `kube_pod_overhead_cpu_cores` and `kube_pod_overhead_memory_bytes`. `kube_pod_container_resource_requests` is a series for each container (kube-state-metrics pod metrics documentation, URL in the Sources line). (Inference: the container series does not contain the overhead. Add `kube_pod_overhead_memory_bytes` of the Kata Pods to the sum. Check one Kata runner Pod against the result.)

### 5.12.5 Fairness

The claim order is the EE priority, then tenant round robin, then organization round robin, then age (U-23, Section 4.9). A namespace with its own ResourceQuota for each tenant is the option for a hard tenant limit later. Today there is one tenant, `coderpunch` (r3 §5.14).

Sources: ADR-004, ADR-006, ADR-009, ADR-020, ADR-025, ADR-026; Q16; U-23; r3 §5.9, §5.10, §5.14, §6; P1 §4.6; P2 §4.8; design Part B; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L56-L58, L78-L101; h3xinfra@d70d0fb:playbooks/01-priorityclasses/standup.yml:L48-L61; https://github.com/kubernetes/kube-state-metrics/blob/main/docs/metrics/workload/pod-metrics.md (accessed 2026-11-28); context.md.

## 5.13 What Kata does not protect

Kata separates the job from the node. It does not stop the threats in this table. [Section 11.6](11-security.md) is the owner of the full threat list. This table names the controls of this part (r3 §6).

| Threat | Why Kata does not stop it | Controls of this part |
| --- | --- | --- |
| Abuse of the job token by job code | `postUpgradeTasks`, install scripts and the commands of `allowedUnsafeExecutions` run as the same user and can read the token (Renovate spec Section 5.14). | One repository, one hour at most, revoke at the end (Section 5.5). Exec options only in pools (Section 5.4.5). Branch rulesets that require `ci-ok`, without a bypass for the App ([Section 12.8](12-h3xinfra-deployment.md)). A ruleset that requires a review of the code owners for each change of a workflow file ([Section 11.5](11-security.md), ADR-034). |
| Exfiltration through allowed channels | Phase 1 allows public TCP 443, and the policy always allows GitHub. | The token scope. The `allowlist` profile after T6 (Section 5.7). |
| Bad cache entries in `depot-kv` | A writable L1 is shared inside one trust domain. | Read-only users for pools with exec options and for untrusted repositories (Section 5.4.5; [Section 6.3](06-depot.md)). Residual risk Q6. |
| Request forgery to internal hosts | Repository configuration can name internal hosts (Renovate spec Section 5.14). | The base profile allows only DNS, the depot and the job API. `internalHostAccess: block` (Section 5.7). |
| VM escape through a QEMU or Kata bug | QEMU runs as root (`rootless = false`). | The App key, the controller and PostgreSQL run on other nodes (Section 5.12). Prompt Kata updates ([Section 10.7](10-operations.md)). |
| Guest kernel attack surface | The guest does not apply the container seccomp profile by default. | The VM is the boundary. Q18 keeps the default for v1. |
| Resource abuse | A job can use its limits until its deadline. | Limits, deadline, quota and caps (Sections 5.6 and 5.12). A fork bomb stays in the guest. The kubelet of the amd64 nodes has `pod-max-pids=8192` (h3xinfra-private:inventory/production/hosts.yml:L103). (Inference: this limit counts only the QEMU, virtiofsd and shim processes on the node, r3 §6.) |
| False results | The job controls its exit code, its log lines and its report. | The Kubernetes reasons come first (Section 5.9). The report is untrusted and scoped to one repository. |

Sources: r3 §2.1, §6; Q6, Q7, Q18; ADR-008, ADR-009, ADR-010, ADR-034; Renovate spec Section 5.14; h3xinfra-private:inventory/production/hosts.yml:L103.

## 5.14 EE rows and undocumented items of this file

### 5.14.1 EE rows

This file owns 35 rows of the parity map (design Part E). [Appendix A](appendix-a-ee-parity.md) lists all 254 rows. The last column names the requirements of [Section 1.3](01-requirements.md).

| ID | Feature | Status | Milestone | Plumbline rule | Section | Requirement |
| --- | --- | --- | --- | --- | --- | --- |
| EE-003 | GitHub App credentials | partial | M1 | The key only as a PEM file, only in the controller; no one-line form and no `base64://` form (ADR-033) | 5.5.6 | FR-PLAT-005 |
| EE-004 | GitHub App permissions and events | covered | M1 | Own App name; OSS permission list; 8 events | 5.5.6 | FR-PLAT-006 |
| EE-058 | Server and Worker split | substitute | M1 | Control plane plus one Kata Pod for each job; no Worker process | 5.1 | FR-EXEC-001 |
| EE-059 | Worker loop | substitute | M1 | The leader pushes one job into one new Pod; `NOTIFY` wakes the dispatcher | 5.1 | FR-EXEC-003, FR-DISP-001, FR-DISP-002 |
| EE-060 | Worker connection to the Server | substitute | M1 | A job API token for each job; no shared secret in a VM | 5.5 | FR-EXEC-006 |
| EE-061 | Version check | substitute | M1 | Image label check before the dispatch | 5.3.2 | FR-DISP-006 |
| EE-062 | Job payload (`NextJob`) | substitute | M1 | The job Secret: `config.json` for `globalConfig`, `env` for `settings.env`; the job API decides the log key | 5.2, 5.4 | FR-EXEC-004 |
| EE-063 | Job result (`CompleteJob`) | substitute | M1 | Pod status and the four uploads | 5.3, 5.9 | FR-EXEC-005, FR-RPT-001 |
| EE-064 | Execution timeout | partial | M1 | `activeDeadlineSeconds`, at most 50 minutes, default 30; the EE default is 60 | 5.6 | FR-EXEC-015 |
| EE-065 | Single-job Worker | covered | M1 | The normal mode | 5.1 | FR-EXEC-001 |
| EE-066 | Exit after inactivity | not covered | — | No idle Worker exists (U-16) | 5.14.2 | FR-EXEC-003 |
| EE-067 | Worker file cleanup | substitute | M1 | The VM and its disks go away after each job (U-47) | 5.1 | FR-EXEC-016 |
| EE-068 | Disk usage warning | covered | M1 | Wrapper `df`; the same filter and threshold; a metric | 5.3.5 | FR-EXEC-014 |
| EE-069 | Graceful stop | substitute | M1 | Controller updates never stop jobs; a drain requeues | 5.10.3 | FR-EXEC-017, FR-EXEC-018 |
| EE-070 | Node.js options | covered | M1 | `NODE_OPTIONS`, `RENOVATE_NODE_OPTIONS` through `env` | 5.4.6 | FR-EXEC-023 |
| EE-071 | Worker image variants | partial | M1 | Slim by default; the full image for listed pools; linux/amd64 only (ADR-033) | 5.3.1 | FR-EXEC-010 |
| EE-072 | Process-group kill | covered | M1 | `RENOVATE_X_EXEC_GPID_HANDLE=true` in the image | 5.3.1 | FR-EXEC-010 |
| EE-073 | Bundled CLI version | covered | M1 | One pinned version; a pool override; `renovateVersion` | 5.3.2 | FR-EXEC-011 |
| EE-074 | Worker health and metrics endpoint | substitute | M1 | The controller watches the Pod; per-job metrics | 5.1, 5.3.5 | FR-EXEC-012 |
| EE-075 | Heartbeat and attempts | covered | M1 | `last_alive` from the log chunks; `attempts` counts claims | 5.10.6 | FR-EXEC-019 |
| EE-076 | Active job status | covered | M1 | `pending` and `running` by job state | 5.9.5 | FR-EXEC-020 |
| EE-077 | Job termination summary | covered | M1 | Closed map; `plumblineOutcome` | 5.9.2 | FR-EXEC-020 |
| EE-078 | Job report | covered | M3 | Closed status values | 5.9.5 | FR-EXEC-020 |
| EE-079 | Artifact errors | covered | M3 | Redacted before storage | 5.9.5 | FR-EXEC-020, FR-RPT-012 |
| EE-080 | Repository status | covered | M1 | `new` internal; `kernel-out-of-memory` shown as `resource-limit` | 5.9.5 | FR-EXEC-020, FR-EXEC-021 |
| EE-081 | Status derivation | covered | M1 | The rules of Section 5.9.3 | 5.9.3 | FR-EXEC-020 |
| EE-097 | Job log file | covered | M1 | The EE key layout in UTC; `LOG_CONTEXT` = job ID | 5.11.2 | FR-EXEC-024 |
| EE-212 | Read-only root file system | covered | M1 | On for the job; writes only to the two ext4 disks; T12 | 5.2.3 | FR-EXEC-022 |
| EE-222 | HeroDevs replacement preset | covered | M1 | Normal preset resolution | 5.4.6 | FR-JOBCFG-007 |
| EE-228 | Global `config.js` | substitute | M1 | JSON layers for pool, tenant and rule; no `config.js` | 5.4.2 | FR-JOBCFG-002 |
| EE-229 | `RENOVATE_*` environment | covered | M1 | Options in `config.json`; `RENOVATE_X_*` through `env` | 5.4.6 | FR-JOBCFG-001, FR-JOBCFG-004 |
| EE-230 | `.npmrc` | covered | M1 | `npmrc` option from a Secret | 5.4.6 | FR-JOBCFG-005 |
| EE-231 | `PIP_INDEX_URL` | covered | M1 | `env` line from a Secret | 5.4.6 | FR-JOBCFG-004 |
| EE-232 | CLI options that the Server sets | covered | M1 | The fixed keys of `config.json` | 5.4.1 | FR-JOBCFG-001 |
| EE-236 | Global-only options | covered | M1 | Any global-only option in the layers; exec options only in pools | 5.4.5 | FR-JOBCFG-003 |

Counts: 21 covered, 10 substitute, 3 partial, 1 not covered.

### 5.14.2 Undocumented EE behaviors

| U | Rule of Plumbline | Section |
| --- | --- | --- |
| U-08 | The status map of ADR-022, in the rule table of Section 5.9.3. | 5.9.3 |
| U-09 | One closed `outcome` enum with one meaning for each value and a map to `TerminationSummary`. Plumbline never sets `error-fetching-new-job`. | 5.9.2 |
| U-13 | The Plumbline job protocol is the job Secret (I-01) and the job API (I-02). Protocol version `1` is in the image label. | 5.2.5, 5.3.2 |
| U-14 | The controller leader owns all active jobs. `last_alive` is the time of the newest stdout chunk. `attempts` counts claims. One retry for an infrastructure failure. A new leader adopts the Pods by label. | 5.10 |
| U-15 | The wrapper handles SIGTERM: partial log upload, exit 143. Controller updates never stop jobs. A drain requeues the job. | 5.3.3, 5.10.3 |
| U-16 | Not offered: no idle Worker exists. | 5.1 |
| U-38 | The controller refuses the dispatch to a pool whose image has an unsupported CLI version label or job protocol. | 5.3.2 |
| U-47 | No cleanup directory list: each job has a new VM. | 5.1 |
| U-52 | A disk warning threshold of `0` turns the warning off. | 5.3.5 |

Sources: design Part D.2, D.3, E; r1 §1.6, §1.7, §1.10, §1.21, §1.23, §1.25, §3.

## 5.15 Values that wait for a measurement

[Section 13.2](13-testing-milestones.md) owns the tests. This table names the values of this part that each test sets or checks.

| Test | Question (r3 §7) | Values or rules of this part |
| --- | --- | --- |
| T1 | Kata Pod start time | `maxPending`; the warm-pool option (Section 5.1.1) |
| T2 | OOM reports of runtime-rs | Rule 8 and the second read after 5 s (Section 5.9.3) |
| T3 | Deadline and grace | `terminationGracePeriodSeconds: 30`; the partial log upload |
| T4 | Disk limits on block-plain volumes | Rule 7; the device names for the disk filter (Section 5.3.5) |
| T5 | `fsGroup` on block-plain volumes | Removal of the init container; PSA `restricted` (Section 5.8.2) |
| T6 | Cilium `toFQDNs` from a Kata Pod | The `allowlist` profile (Section 5.7.4) |
| T7 | IPv6 DAD time | The 10 s wait of the wrapper |
| T8 | Real VM overhead | The RuntimeClass overhead; the quota sums (Section 5.12.3) |
| T9 | Job time, memory and disk for each repository. It runs in the dry-run stage of M2, with `dryRun: full` for the repositories that Mend still serves ([Section 12.9](12-h3xinfra-deployment.md)). | The class values; `nodeMaxMemory`; the default deadline; the caps; the end disk value against the peak (Section 5.3.5) |
| T10 | Log size | `PLUMBLINE_LOG_MAX_BYTES`; the stdout level (Section 5.11) |
| T11 | Tool install cost, in the same dry-run stage as T9 | The start cost of each job |
| T12 | Read-only root file system | The `HOME` rule of the wrapper. A symlink into `/tmp` in a new image release, if a package manager still writes elsewhere. No new volume (EE-212, ADR-033). |
| T13 | Token scope | The permission list; the HeroDevs preset read (Section 5.4.6); the preset token and its host rule (Section 5.5.8) |
| T14 | Revoke | A push after the revoke must fail with 401 (Section 5.5.3) |

M0 also checks these items of this part:

- The pinned base image has `curl`, `gzip` and GNU `df` for the wrapper. It has `renovate-config-validator` on `PATH` for the mode `validate` (Section 5.16).
- A stub job image runs the wrapper with a fake CLI. The fake CLI sleeps, writes a fake report and exits with a chosen code. The integration tests use it for each rule of Section 5.9.3 (design Part D.0).
- A server-side dry run of the exact Pod passes the admission policy after the RuntimeClass and the toleration plugins (Section 5.8.1).
- The patch of `ownerReferences` works on the immutable Secret (Section 5.2.5).

Sources: r3 §7; design Part D.0; OD-1; ADR-025, ADR-033.

## 5.16 Configuration check job

### 5.16.1 Purpose and scope

The configuration check is one run of `renovate-config-validator` for the merged Renovate configuration of one pool (ADR-025). It is the check "Meaning" of [Section 9.5](09-configuration.md). Its result decides the dispatch gate `config-check` of that pool ([Section 4.9](04-discovery-scheduling.md)). The first milestone is M1.

The check is not a job of the queue. These rules apply (design decisions of ADR-025):

- It is not a row of the table `job`. It has no repository, no tenant and no job ID.
- It has no job token, no preset token, no job API token, no Valkey user and no host rule with a credential.
- It does not count against the caps or the start rate of Section 4.9. It counts as one Pod against the ResourceQuota (Section 5.12.3).
- At most one check runs at a time for each pool.
- The check Pod runs no repository content. It reads only the configuration that the controller made.
- The check Pod has no network access (Section 5.7.2).

### 5.16.2 Check configuration and pool checksum

The controller builds the check configuration of a pool from the layers of Section 5.4.2:

1. The release defaults (layer 1) and `pools[].renovateConfig` of the pool (layer 2).
2. Each `tenants[].renovateConfig` in the order of the file (layer 3).
3. Each `repositoryRules[].renovateConfig` in the rule order of Section 5.4.2 (layer 4).
4. The `remediate` overlays, if the `remediate` scheduler is on for any tenant ([Section 4.11.2](04-discovery-scheduling.md), ADR-039) (layer 5): the release default of [Section 4.11.4](04-discovery-scheduling.md), `schedulers.remediate.preset`, each `tenants[].remediate.preset` in the order of the file (also of a tenant with `remediate.enabled: false`), then each `schedulers.remediate.orgs.<org>.preset` in byte order of the org name. (Design decision, ADR-039.)
5. The computed keys with the numbers of one active job (layer 6).
6. The fixed keys of Section 5.4.1 (layer 7), with `repositories: ["plumbline/config-check"]`.

The merge rules are those of Section 5.4.2. An object key or an array that a later layer replaces is thus not in the check with its earlier value. The structure check of Section 9.5 covers each layer by itself. (Design decision.)

The pool checksum is the SHA-256, in lower-case hex, of these bytes: the pool name, one line feed, the canonical JSON of the check configuration, one line feed, and the image reference of the pool with its digest. These rules apply:

- The pool name is part of the bytes. Thus, two pools with the same configuration and image have different checksums and different Pod names.

- Canonical JSON has the object keys in byte order and no white space (RFC 8785). (Design decision.)
- For the checksum, each secret value is replaced by the name of its source: the file path of the setting, then `#`, then the key or the index of the value. Thus, a new secret value does not change the checksum, and a new source does.
- The controller computes the checksum of each pool at each start. It computes them again in the same epoch of the lease `controller` when App Sync stores a new bot user ID or bot login. At each later lease take of a process, the controller reads the bot identity again and computes the checksums again with it, so the checksums of a term use the bot identity that the jobs of that term get. The fixed keys `username` and `gitAuthor` contain these values (Section 5.4.1). The gate `config-check` of each pool then waits for a check of the new checksum. (Design decision.) Plumbline has no load of a changed configuration in a process that runs. A new configuration needs a restart of the controller (Section 9.5).
- A pool whose image does not pass the check of Section 5.3.2 gets no configuration check. The gate `job-image` holds it.

### 5.16.3 Table `pool_check` and states

The table `pool_check` holds one row for each pool and checksum ([Section 3.2](03-data-model.md)). The controller writes it. `plumbline-api` reads it. The configuration check runner of the leader deletes old rows in its fenced loop. It deletes each row whose checksum is not current, and each row of a pool that the configuration does not have. It deletes a row only when no check Pod of that row runs. (Design decision.) The cleanup of [Section 3.6](03-data-model.md) also keeps no more than the newest 10 rows of each pool.

| Column | Content |
| --- | --- |
| `pool`, `config_checksum` | The key of the row |
| `state` | `pending`, `running`, `passed`, `failed` or `error` |
| `attempts` | The number of check Pods that the Kubernetes API accepted for this row. A create that the quota or the API server refuses does not count. |
| `exit_code` | The exit code of the container `renovate`, or `NULL` |
| `message` | The termination message of the Pod, or a text of the controller for `error`; at most 4096 bytes |
| `started_at`, `finished_at`, `created_at` | Times of the last attempt and of the row |

```mermaid
stateDiagram-v2
  [*] --> pending: new checksum
  pending --> running: Pod create accepted
  pending --> pending: create refused, new try after 30 s
  running --> passed: exit code 0
  running --> failed: exit code 1
  running --> error: each other end
  error --> running: retry
  error --> error: create refused at a retry, new try after 30 s
  error --> pending: next start of the controller
```

At each start, and after each new computation of the checksums (Section 5.16.2), the controller leader writes the current checksum of each pool into `pool_state`, in a fenced transaction. It deletes the `pool_state` row of a pool that the configuration does not have. The API cannot compute the checksum, because only the controller reads the files of the check configuration ([Section 3.2.14](03-data-model.md), ADR-013, ADR-037). Then the controller reads the row of each pool and its current checksum:

| Row found | Action |
| --- | --- |
| None | Insert a row with the state `pending`. Start the check. |
| `passed` | No new check. The gate is open. |
| `failed` | No new check. The gate stays closed until the checksum changes. |
| `error` | Set `pending` and `attempts = 0`. Start the check. |
| `pending` | Start the check. |
| `running` | Adoption (Section 5.16.6). |

### 5.16.4 Pod and Secret

The check Pod is the job Pod of Section 5.2.2 with these differences. The admission policy pins them as its second shape (Section 5.8.1).

| Item | Value |
| --- | --- |
| Name of the Pod and of the Secret | `plumbline-validate-<first 16 hex characters of the pool checksum>` |
| Labels | `app.kubernetes.io/name: plumbline-job`, `plumbline.h3x.cat/kind: validate`, `plumbline.h3x.cat/pool: <pool>`, `plumbline.h3x.cat/class: s`. No other label. |
| Annotations | `plumbline.h3x.cat/epoch` only |
| Image | The image reference of the pool, for both containers |
| `activeDeadlineSeconds` | `300` (initial) |
| `env` of the container `renovate` | `PLUMBLINE_JOB_DIR=/plumbline/job`, then `PLUMBLINE_MODE=validate` |
| Resources and `sizeLimit` values | Those of the size class `s` (Section 5.6.1), for both containers |
| Secret volume | The Secret of the same name, mode `0444`, mounted at `/plumbline/job` |

All other fields are those of Section 5.2.2. These are the RuntimeClass, the security contexts, the init container `prepare`, the two work disks, the topology spread, the PriorityClass and no ServiceAccount token.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: plumbline-validate-<16 hex>
  namespace: plumbline-jobs
  labels:
    app.kubernetes.io/name: plumbline-job
    plumbline.h3x.cat/kind: validate
    plumbline.h3x.cat/pool: default
  ownerReferences:                     # added by a patch after the Pod create, as in Section 5.2.6
    - {apiVersion: v1, kind: Pod, name: plumbline-validate-<16 hex>, uid: <uid of the Pod>}
type: Opaque
immutable: true
stringData:
  config.json: |
    {"platform": "github", "token": "redacted", "...": "the check configuration"}
```

Rules for the Secret:

- It has the one key `config.json` with the check configuration of Section 5.16.2. It has no key `ca.crt`, because the check Pod has no network (ADR-027).
- Each secret value in it is the fixed text `redacted`. These are `token`, each `token`, `password` and `httpsPrivateKey` of a host rule, `privateKey`, `npmrc`, each value of `secrets` and the placeholder of Merge Confidence.
- Thus, the Secret and the check Pod hold no secret value.
- The create order is that of Section 5.2.6: Secret, Pod, then the patch.

### 5.16.5 Run and result

The wrapper has the mode `validate` for this Pod (Section 5.3.3, Section 5.3.4). It does these steps:

1. It sets `HOME` and reads `PLUMBLINE_MODE`.
2. It runs `renovate-config-validator --strict` with `RENOVATE_CONFIG_FILE=/plumbline/job/config.json`. The validator then checks this file as a global configuration (Renovate spec Section 3.8).
3. It writes the output of the validator to stdout.
4. It writes the last 4096 bytes of the output to the termination message file `/dev/termination-log`.
5. It exits with the exit code of the validator. It makes no call to the job API or to another host.

The validator gives exit code 1 for a file that it cannot parse and for each error or warning. With `--strict`, it gives 1 also when the file needs a migration. An error that it does not expect gives 99 (Renovate spec Section 3.8).

The controller watches the Pod. When the Pod ends, it reads the exit code and the field `message` of the terminated container `renovate`. Then it writes the row in one fenced transaction:

| End of the attempt | `state` | `message` |
| --- | --- | --- |
| Exit code 0 | `passed` | The termination message |
| Exit code 1 | `failed` | The termination message |
| Each other exit code, for example 80, 99, 137 or 143 | `error` | The termination message, if present |
| `DeadlineExceeded`, an eviction, a lost node or a deleted Pod | `error` | The Kubernetes reason |
| The Pod is not `Running` within `maxPending` | `error` | The Kubernetes reason |

A create that fails is not an end of an attempt, and it never gives `error` (ADR-025). The row stays `pending`, and `attempts` does not change. If the create of a retry fails, the row stays `error`, the retry number does not change, and the controller tries the create again after 30 s (initial):

| Create failure of the Secret or the Pod | Action |
| --- | --- |
| The ResourceQuota refuses the create (`403` with `exceeded quota`) | Delete the Secret, if it exists. Try again after 30 s (initial). No retry count and no limit. |
| The API server is not available (timeout, connection error, `429`, `5xx`) | The same. |
| An admission denial or an object that is not valid | The same new try. The controller also counts the dispatch result `create-failed` for the pool, so the alert `PlumblineJobPodCreateDenied` reports it ([Section 10.5](10-operations.md)). This case is a Plumbline bug. |

Thus, only a check Pod that the Kubernetes API accepted, and that ended without the exit code 0 or 1, gives `error`. A full quota never holds a pool in `error`.

After the write, the controller deletes the Pod and the Secret and waits until both are gone, as in Section 5.10.2. The controller stores the message as opaque text. It never parses it. The controller does not store the stdout of the check Pod as a job log. The cluster log pipeline collects it.

### 5.16.6 Retries, restart and adoption

- The state `error` gets a retry after 1 minute, then after 5 minutes, then after 15 minutes (initial). Each retry is a new Pod with the same name.
- After the third retry, the state stays `error`. It changes only at the next start of the controller or with a new checksum (Section 5.16.3).
- The states `passed` and `failed` get no retry. The same input gives the same result.
- A create that fails is not a retry of this list. The row stays `pending`, and the controller tries the create again each 30 s (initial), without a count (Section 5.16.5).
- A restart with the same checksum and a `passed` row starts no new check.
- A leader change is not a start. The new leader reads the rows and continues the retries of an `error` row from its `attempts` value.
- A replica counts as started at its process start. Its first lease take resets only the `error` rows that ended before that time. (Design decision.)

Adoption at each lease take (Section 5.10.6):

| Found | Action |
| --- | --- |
| A check Pod, and the `running` row of its pool label has a checksum that starts with the 16 characters of the Pod name | Attach the status watch. If the Pod ended, write the result (Section 5.16.5). |
| A check Pod without such a row | Delete the Pod and its Secret. |
| A check Secret without a Pod | Delete the Secret. |
| A `running` row without a Pod | Treat the attempt as `error` with the message `pod lost`. Apply the retry rule. |

### 5.16.7 Gate, metric and alert

- The gate `config-check` of a pool is open only if the row of its current checksum has the state `passed` (Section 4.9). Each other state, and no row, holds the pool. Active jobs of the pool continue.
- The gauge `plumbline_config_check_state{pool,state}` has the value 1 for the current state of each pool and 0 for the other states ([Section 10.4](10-operations.md)).
- The states `failed` and `error` raise the alert `PlumblineConfigCheckFailed` ([Section 10.5](10-operations.md)).
- `GET /plumbline/v1/pools` shows the state and the message of each pool ([Section 7.4](07-api-reporting-events.md)).
- The tests of [Section 13.2](13-testing-milestones.md) run the check with the stub job image. They check each row of the result table, the gate and the refusal of a check Pod with a wrong shape.

Sources: ADR-002, ADR-016, ADR-018, ADR-025, ADR-037; ADR-039; r4 §7; P1 §1.3; Renovate spec Sections 3.8, 5.13; RFC 8785, JSON Canonicalization Scheme (not accessed for this text).
