# 6. Depot: shared upstream cache and rate governance

The depot is the part of Plumbline that answers owner request 1: "cache upstream packages, so that each repo does not cause renovate hit same endpoints multiple times, reducing the chances of hitting rate limits" (context.md). It has three cache layers, one governance function in the controller and one pass-through proxy for Merge Confidence:

| Part | Component (ADR-019 names) | Function |
| --- | --- | --- |
| L1 | `depot-kv` | Valkey server for the Renovate package cache. One key prefix for each trust domain. One ACL user for each job. |
| L2 | `depot-http` | Go mirror cache with single flight for Containerbase tool downloads and the OSV database. Also the Merge Confidence pass-through proxy (Section 6.12). |
| L3 | `depot-state` | Repository cache files in PostgreSQL (`plumbline-pg`). Jobs read and write them only through the job API of `plumbline-api`. |
| Governance | `plumbline-controller` | Computed host rules for each job, the dispatch hold from `GET /rate_limit`, start spread, the cold-L1 rule and the content-creation counter. |

This section uses these terms:

- **Upstream**: a host outside the cluster that a job or the depot sends requests to, for example `api.github.com` or `nodejs.org`.
- **Hit**: the depot answers from its store and sends no upstream request.
- **Miss**: the depot sends an upstream request and stores the answer.
- **Single flight**: concurrent requests for one key cause one upstream request. All waiters get a copy of the answer.
- **Trust domain**: Section 6.3 gives the definition.

## 6.1 Goal and upstream traffic classes

### Problem

These facts define the problem:

- Each Plumbline job runs in a new Kata microVM. A new VM has an empty `cacheDir`. The default package cache of Renovate is the file back end in `cacheDir` (r2 §0; Renovate spec Section 5.7). Thus, without the depot, each job starts cold and asks the same upstream endpoints again.
- An EE Worker is a long-lived Pod. It keeps `/tmp/renovate` and its file cache between jobs, because `MEND_RNV_WORKER_CLEANUP` defaults to `off` (r2 §0). Plumbline has no long-lived Worker (ADR-006). The depot replaces that warm disk.
- All rate controls of Renovate live in one process: the per-host queue, the throttle and the `Retry-After` delay (r2 §2.5). N concurrent jobs give N times the load on one host.
- No Renovate cache merges concurrent misses across processes. `withCache()` uses an in-process mutex only (`renovate/lib/util/mutex.ts:L20-L26`, r2 §2.2).
- All jobs leave the cluster from the home address of the owner. Thus all jobs and the other cluster workloads share the per-IP limits, for example with the ARC runners (r2 §4).

### Design rules

The depot must meet these rules:

1. A lookup result that one job gets must serve the other jobs of the same trust domain until its TTL ends (ADR-009).
2. The depot must never share data from a credentialed request across trust domains (r2 §5, ADR-009).
3. The fleet load on each upstream host must stay inside a budget that the owner can change (ADR-009).
4. The depot must not change a URL that Renovate writes into a repository file, for example a lockfile (r2 §6.c).
5. The depot must not make the job run fail when a cache layer fails, except for the fail-closed paths of Section 6.9 (ADR-009).
6. The depot must give numbers that show the effect: upstream requests for each host and each repository run, cold against warm (Section 6.10).

This file specifies these requirements of [Section 1.3](01-requirements.md) and [Section 1.4](01-requirements.md):

| Requirements | Section of this file |
| --- | --- |
| FR-DEPOT-001, FR-DEPOT-014 | 6.2, 6.3, 6.8 |
| FR-DEPOT-002, FR-DEPOT-003 | 6.3 |
| FR-DEPOT-004, FR-DEPOT-005 | 6.2 |
| FR-DEPOT-006 to FR-DEPOT-011 | 6.5, 6.6 |
| FR-DEPOT-012 | 6.7, 6.9 |
| FR-DEPOT-013 | 6.10 |
| FR-GOV-001 to FR-GOV-007 | 6.7 |
| NFR-RATE-001, NFR-RATE-005 | 6.10 |
| NFR-RATE-002, NFR-RATE-003 | 6.7 |
| NFR-RATE-004 | 6.6 |

The design source is ADR-009. The coderpunch values and the residual risk of Q6 are defaults that the owner can change (owner-decisions.md, 2026-11-28).

### Traffic classes

The table lists all upstream traffic of one Renovate job. The class `TC-nn` is the class `Tnn` of r2 §3. This file writes `TC` because T1 to T14 are the test IDs of r3 §7. "Domain" means the trust domain of the job. "All" means all tenants. Section 6.4 gives the key forms and Section 6.5 gives the TTLs.

| Class | Traffic | Examples | Volume for each repository run | Depot layer | Key | TTL | Shared with | The depot cannot cache |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| TC-01 | Platform API reads | `api.github.com` REST: `repos/{r}`, `pulls`, `issues`, commit status, branch protection, `contents/`; GraphQL reads | Fixed part, plus each branch and each pull request | L3: the ETags in the repository cache | L3 row of the repository | `httpCacheTtlDays` 90 days inside the file | One repository | GraphQL `POST`; REST calls without a stored ETag |
| TC-02 | Platform API writes | Branches, commits through the API, pull requests, comments, labels, statuses | Each updated branch and pull request | None. Governance only (Section 6.7). | — | — | — | All of it |
| TC-03 | Git transport of the repository | Blobless clone, push of branches, submodules | 1 clone for each job | None | — | — | — | All of it |
| TC-04 | Git-based dependencies | `git ls-remote` for `git-refs` and `git-tags` | 1 for each remote | L1: the result | `datasource-git-refs`, `datasource-git-tags` | 30 min | Domain | The `ls-remote` traffic itself |
| TC-05 | GitHub tags and releases | GraphQL pages of 100; REST latest commit | 1 query chain for each GitHub repository | L1 | `github-tags-datasource-v2`, `github-releases-datasource-v2` | Items 30 days; refresh flag 30 min | Domain | — |
| TC-06 | Changelogs and release notes | GitHub GraphQL releases; REST `git/trees`, `git/blobs` | Each update with a `sourceUrl` | L1 | `changelog-<p>-release`, `changelog-<p>-notes@v2` | 55 min; notes 55, 1435 or 14495 min | Domain | Tree and blob calls (memory of one run) |
| TC-07 | Docker registry authentication | `GET /v2/` probe; token from the `realm` | 1 probe for each registry; 1 token for each scope | None | — | One run (memory) | — | Tokens: short-lived and bound to a credential |
| TC-08 | Docker tags | Docker Hub tags API; `/v2/{r}/tags/list` (all pages for `ghcr.io`, `quay.io`) | 1 tag list for each image | L1 | `datasource-docker-tags`, `datasource-docker-releases-v2`, `datasource-docker-hub-cache` | 30 min (hard 7 days); Docker Hub store 90 days | Domain | — |
| TC-09 | Docker manifests, labels, digests | `GET` manifest and image configuration blob for labels; `HEAD` manifest for digests | 1 to 3 GETs for each image; 1 HEAD for each candidate | L1 | `datasource-docker-labels`, `-digest`, `-imageconfig`, `-architecture` | 1440, 30, 40320, 40320 min | Domain | — |
| TC-10 | npm lookups | `registry.npmjs.org/<pkg>` | 1 for each package and registry | L1 | `datasource-npm:cache-provider` | 15 min soft, ETag revalidation | Domain | — |
| TC-11 | Python lookups | PyPI JSON API or simple index | 1 for each package and registry | L1 | `datasource-releases-pypi` | 15 min | Domain | — |
| TC-12 | Go lookups | `proxy.golang.org` `@v/list`, `.info`, `@latest` | 1 or more for each module | L1. L2 for child `go` commands in Phase 1b. | Namespaces of the `go` datasource | Code values | Domain | — |
| TC-13 | Other registries | Maven, crates, RubyGems, NuGet, Packagist, Helm `index.yaml`, Terraform | 1 for each package and registry | L1 | `datasource-<id>`, `datasource-releases-<id>` | Mostly 30 min; some 1440 min | Domain | — |
| TC-14 | Merge Confidence | `GET <base>api/mc/availability`, `GET <base>api/mc/json/...` | 1 for each major, minor or patch update, only with a token | L1 (CLI cache) and the single flight of the proxy (Section 6.12) | `merge-confidence` with the token hash | 60 min | Domain | Proxy response store: off by default |
| TC-15 | OSV database | `osv-offline.zip` through `releases/latest/download` | 1 download for each job with `osvVulnerabilityAlerts` | L2 | `v1:pub:GET:<url>:` | Fresh 1 h; stale-if-error 24 h | All | The split format (r2 §10 Q4) |
| TC-16 | Containerbase tool downloads | `github.com/<o>/<r>/releases/download/...`, `containerbase.github.io`, `nodejs.org` | Each tool version, only on branches with artifact commands | L2 | `v1:pub:GET:<url>:` | Files 30 days; indexes 5 min | All | Hosts that are not on the allowlist |
| TC-17 | Package downloads by artifact commands | npm tarballs, pip, `go mod tidy`, Cargo, Bundler, Composer, Gradle; Terraform provider zips | Each artifact update | L1 for Terraform hashes only. L2 for Go modules in Phase 1b. | `terraform-provider-hash` | 10080 min | Domain | npm, pip, Cargo, Bundler, Composer and Gradle downloads in Phase 1 |
| TC-18 | Presets | GitHub presets; npm and HTTP presets | Each `extends` entry | L3 for GitHub presets (ETag) | — | As TC-01 | One repository | npm and HTTP presets (memory of one run) |
| TC-19 | Merge Confidence badges | `developer.mend.io/api/mc/badges/...` | Not a job request. The browser of the reader loads them. | None | — | — | — | All of it |

Notes on the table:

- TC-05 and TC-09 are the largest GitHub and Docker cost drivers for the 8 repositories. `helpers:pinGitHubActionDigests` and `docker:pinDigests` cause them (Inference of r2 §3 from Renovate spec Section 10.2).
- TC-08 for `ghcr.io` and `lscr.io` images goes to L1 only with `cachePrivatePackages=true`. The gate is `registryHost === DOCKER_HUB` (`renovate/lib/modules/datasource/docker/index.ts:L938-L946`). Plumbline sets the option inside each trust domain (rule I5, Section 6.3).
- TC-17 on Terraform: 13 of the 14 `.terraform.lock.hcl` files of `h3xinfra-private` name `hashicorp/kubernetes` (r2 §3). Only a shared package cache keeps these hashes across jobs.
- The `remediate` scan of `plumbline-api` is not job traffic. Thus it has no class. It reads the OSV export of each ecosystem through L2 (Section 6.6; ADR-021).

Sources: context.md; owner-decisions.md; r2 §0, §2.2, §2.5, §3, §4, §5, §6.c, §8.9; ADR-006; ADR-009; ADR-021; Renovate spec Sections 5.7, 10.2; `renovate/lib/util/mutex.ts:L20-L26`; `renovate/lib/modules/datasource/docker/index.ts:L938-L946`.

## 6.2 Layers and boundaries

### Overview

```mermaid
flowchart LR
  subgraph VM["Kata VM: plumbline-job"]
    W["Wrapper"]
    R["Renovate CLI"]
    C["Child tools"]
  end
  KV[("depot-kv: L1")]
  DH["depot-http: L2 and /mc/"]
  API["plumbline-api: job API"]
  PG[("plumbline-pg: L3 rows")]
  CT["plumbline-controller"]
  UP(("Upstreams"))
  GH(("api.github.com"))
  MC(("Mend MC API"))
  R -- "rediss, job user" --> KV
  C -- "URL_REPLACE" --> DH
  R -- "OSV, /mc/" --> DH
  W -- "repo-cache GET, PUT" --> API
  API --> PG
  DH -- "anonymous GET" --> UP
  DH -- "Mend key" --> MC
  R -- "lookups, direct" --> UP
  R -- "platform calls, direct" --> GH
  CT -- "ACL users, INFO" --> KV
  CT -- "GET /rate_limit" --> GH
```

| Component | Function | State | Kind, replicas, owner | Does not do |
| --- | --- | --- | --- | --- |
| `depot-kv` | Renovate package cache for each trust domain | Valkey keys with `EX`; no persistence | Deployment, 1 replica, Argo CD (ADR-020) | Data for more than one domain; deletion of one package |
| `depot-http` | Server-fetched HTTP cache, mirror mode `/m/<host>/<path>`, single flight, per-host budgets, Merge Confidence proxy `/mc/` | Disk store on one Longhorn PVC for each replica, LRU by bytes | StatefulSet, 2 replicas, Argo CD (ADR-020) | Requests with credentials; platform APIs; Git |
| `depot-state` | Repository cache files, one current and one previous copy for each repository | Table `repo_cache` in `plumbline-pg` | Logical part of `plumbline-api` and `plumbline-pg` | Access by a job to another repository |
| Governance | Host rules, dispatch gates, snapshots, ACL users | Tables `org`, `rate_limit_snapshot`, `job_result` | Part of `plumbline-controller` (leader), Terraform (ADR-020) | More GitHub budget than the installation has |

Phase 1 sends Renovate lookups direct to the registries. It sets no proxy variables and no registry mirrors (r2 §8.8; ADR-009).

### depot-kv

`depot-kv` is the upstream Valkey image, pinned by digest (ADR-009). Renovate uses it as its Redis back end through `redisUrl` (`renovate/lib/util/cache/package/backend.ts:L17-L41`). The back end code sends only `GET`, `SET` with `EX`, `DEL` and the connection commands (`renovate/lib/util/cache/package/impl/redis.ts:L138-L167`). Plumbline never reads or writes the values of the cache keys of Renovate. It reads key names only for the prefix deletion of Section 6.5 and the key count of Section 6.10.

Initial server configuration. The block shows all lines in one file. The deployment puts the two `user` lines into an ACL file in a Secret, because the admin line holds a password hash. The configuration file then has `aclfile` and no `user` line. Valkey refuses users in the configuration file together with an `aclfile` (https://valkey.io/topics/acl/, accessed 2026-11-28; [Section 12.4.3](12-h3xinfra-deployment.md)):

```text
port 0
tls-port 6379
tls-cert-file /tls/tls.crt
tls-key-file /tls/tls.key
tls-ca-cert-file /tls/ca.crt
tls-auth-clients no
save ""
maxmemory 1gb
maxmemory-policy allkeys-lru
maxmemory-eviction-tenacity 40
maxmemory-clients 128mb
maxclients 500
proto-max-bulk-len 16mb
acllog-max-len 0
rename-command HELLO ""
activedefrag yes
active-defrag-ignore-bytes 50mb
active-defrag-threshold-lower 5
active-defrag-threshold-upper 25
active-defrag-cycle-min 5
active-defrag-cycle-max 75
user default off
user plumbline-admin on #<sha256 of the admin password> ~plb:* resetchannels -@all +acl|setuser +acl|deluser +acl|users +info +ping +client|setinfo +scan +unlink +eval
```

The directives have these reasons:

- `port 0` with `tls-port 6379` gives a TLS-only server. `tls-auth-clients no` turns off client certificates (Valkey TLS documentation, https://valkey.io/topics/tls/, accessed 2026-11-28). The clients authenticate with their ACL user and password.
- `save ""` turns off RDB snapshots (https://valkey.io/topics/persistence/, accessed 2026-11-28). AOF stays off, because the file does not set `appendonly yes`. Jobs build the cache data again after a loss (ADR-003).
- `maxmemory` and `allkeys-lru` set a memory bound. The Valkey default for `maxmemory` is 0 (no limit) on 64-bit systems (r2 §6.a). The value 1 GiB is initial. The L1 memory measurement of Section 6.10 sets the final value. The container memory limit is initial 2048 MiB. "Memory of `depot-kv`" below gives the use of the part above `maxmemory`.
- `proto-max-bulk-len` bounds one key name and one value. The Valkey default is 512 MiB (`valkey.conf` of Valkey 9.0.8). The value 16 MiB is initial. The code of a job can write each key name and each value below its prefix. Renovate itself has no limit for a value (`renovate/lib/util/cache/package/impl/base.ts`), but it writes compressed JSON. The largest value that we measured has 1.05 MB (Renovate 45.3.2 with the metadata of large npm packages, for example `aws-sdk` and `electron-nightly`). When a `SET` fails, Renovate logs one warning and continues without the entry (the same file). (Design decision, ADR-040.)
- `maxmemory-clients` bounds the buffers of all connections together. At the bound, Valkey closes the connection with the largest buffers first. The Valkey default is 0 (no bound). Commands without an end, and answers that a client does not read, fill these buffers. The value 128 MiB is initial. (Design decision, ADR-040.)
- `maxclients` bounds the number of connections. The Valkey default is 10000. Renovate opens one connection for each job, and the controller opens one. The value 500 is ten times the 50 concurrent jobs of [Section 10.2.3](10-operations.md). (Design decision, ADR-040.)
- `maxmemory-eviction-tenacity` gives the time that Valkey has in each command to delete old keys. After this time, it stores the new value all the same. The default 10 gives 0.5 ms, and the initial value 40 gives 33 ms (`src/evict.c` of Valkey 9.0.8). The value 100 has no time limit: one large value among many small keys then stops all other clients for some seconds. (Design decision, ADR-040.)
- `acllog-max-len 0` turns the ACL log off. By default, Valkey keeps the last 128 refused commands there, each with the full key name or user name (`src/acl.c`). No part of Plumbline reads this log. (Design decision, ADR-040.)
- `rename-command HELLO ""` removes the command `HELLO`. It can set a name of the connection, and Valkey counts the names of a connection for no limit (`getClientMemoryUsage` in `src/networking.c`). An ACL rule cannot remove `HELLO`. Renovate and the controller use RESP 2 and send no `HELLO` (Section 6.3). `valkey.conf` calls the directive `rename-command` deprecated. The Valkey tests use this configuration, so they show it when a later image does not know the directive (Section 13.2, IT-12). (Design decision, ADR-040.)
- `activedefrag yes` lets Valkey move values to other places in memory, so that the allocator can give back the pages with gaps. The five `active-defrag-*` values are initial. The work starts at 50 MiB and 5 % of gaps, and from 25 % on it uses up to 75 % of the time of Valkey. The defaults are 100 MiB, 10 %, 100 % and 25 %. (Design decision, ADR-040.)
- `user default off` removes the default user. Without a change, that user can "access every possible key (`~*`) and Pub/Sub channel (`&*`), every database, and be able to call every possible command (`+@all`)" (https://valkey.io/topics/acl/, accessed 2026-11-28).
- The admin user is for `plumbline-controller` only (ADR-013). It manages the job users (Section 6.3), reads `INFO`, and deletes one prefix with a script that runs `SCAN` and `UNLINK` (Section 6.5). The script needs `EVAL`, and Valkey also checks each command in it against the ACL of the user. Test V1 gives the final command list.
- The lines grant no `AUTH`. Valkey states that "commands which do not require authentication cannot be removed, e.g. AUTH, HELLO, and RESET" (https://valkey.io/topics/acl/, accessed 2026-11-28). Thus `-@all` does not block them. Only `rename-command` removes `HELLO`.
- Each `#<hash>` value must be 64 lowercase hex characters, because Valkey accepts only that SHA-256 form (https://valkey.io/topics/acl/, accessed 2026-11-28).

Memory of `depot-kv` (design decision, ADR-040). The code of a job has the ACL user of the job, so it can send each allowed command in each form, over many connections. With the limits of Valkey for this case left at their defaults, or with values up to 64 MiB, one job stopped `depot-kv` in about one second: the kernel ended the container at its memory limit. All jobs then lost the cache, and the job could do it again.

`maxmemory` and `maxmemory-clients` do not stop each use of memory. A job had four more ways to stop `depot-kv`. Each one is measured with the other settings of this section in place:

| Way | Why the two limits do not help | Stop after | Setting |
| --- | --- | --- | --- |
| Commands with a key name or a user name of 16 MiB that Valkey refuses | The ACL log keeps 128 of them, and Valkey can delete only keys | 2 s | `acllog-max-len 0` |
| Names of 16 MiB for the connections, with `HELLO` or `CLIENT SETINFO` | Valkey does not count them as buffers of the connections | 7 s | `rename-command HELLO ""`; no `client` command for a job (Section 6.3, CHK-22) |
| 6 million small keys, and then values of 16 MiB | Valkey stores a new value before it has deleted enough small keys | 80 s, with the time for the small keys | `maxmemory-eviction-tenacity 40` |
| Values of many sizes, most of them deleted again | Valkey does not count the gaps between the other values | 24 s | `activedefrag yes` |

The Deployment also has two settings outside Valkey:

- The environment variable `JE_MALLOC_CONF` has the value `dirty_decay_ms:0`. The allocator of Valkey (jemalloc) then gives freed memory back to the kernel at once. By default it keeps that memory for up to 10 s, and a new large value does not use it again. Without this setting, the peaks of the container in the attacks were 80 MiB to 370 MiB higher.
- The Pod sets the sysctls `net.ipv4.tcp_rmem` to `4096 65536 131072` and `net.ipv4.tcp_wmem` to `4096 16384 131072`. The kernel counts the socket buffers for the memory limit of the container (cgroup v2). Without this setting, one connection whose client reads nothing held up to 2.7 MiB in the kernel. With it, a connection held at most 280 KiB in both directions together (measured).

The parts of the memory limit, with a full store and a hostile job:

| Part | MiB | Basis |
| --- | --- | --- |
| Keys, buffers of the connections, and the gaps and the overhead of the allocator | 1680 | Measured: the highest peak of the container in the attacks of IT-12 (Section 13.2) and in 14 variants of the attack with deleted keys |
| Socket buffers | 137 | Measured: at most 280 KiB for one connection, times 500 |
| TLS state of the connections | 65 | Measured: at most 132 KiB for one connection, times 500. This is a connection whose TLS handshake does not end. |
| TLS sessions | 23 | Measured: the 20480 sessions that Valkey keeps by default, from clients with TLS 1.2 |
| Sum | 1905 | The limit is 2048 |

`maxmemory` and the memory limit go up together, because the gaps grow with `maxmemory`. The limit is at least 2 times `maxmemory`, and at least 512 MiB above it. The render of the chart fails otherwise ([Section 10.9.4](10-operations.md)).

A hostile job can still make `depot-kv` slow and fill it with its own keys. It can stop the other clients for some seconds, for example when it writes millions of small keys. In the measurements, one command of another job took up to 5 s, and no command failed. Section 6.9 gives the effect on the other jobs.

The TLS certificate comes from the cert-manager CA issuer of layer 35 (Q14 default). Its names are `depot-kv.plumbline.svc` and `depot-kv.plumbline.svc.cluster.local`. Node.js in the job trusts the CA through `NODE_EXTRA_CA_CERTS`. The wrapper sets it to the run-time CA file `ca.crt` of the job Secret ([Section 5.3](05-execution.md), ADR-027). The job image has no CA of a deployment. With this configuration, Valkey reads the certificate only at start. Thus `depot-kv` restarts after each renewal ([Section 12.2.5](12-h3xinfra-deployment.md), [Section 12.4.2](12-h3xinfra-deployment.md)). Valkey 9.1.0 and later have the directive `tls-auto-reload-interval`, with the default `0` (no reload). With a pin of 9.1 or later and a value above `0`, the restart rule can go (valkey-io/valkey `valkey.conf` at tag 9.1.0, L333-L341). (Not verified on the pinned image. Test the reload before the restart rule goes.)

Placement waits for the L1 memory measurement (ADR-009). `depot-kv` and `depot-http` must use a preferred node affinity away from nodes with the label `h3xinfra.io/kata-ci=true`. A VM escape gives root on a Kata node (r3 §6). [Section 12.3.3](12-h3xinfra-deployment.md) verifies that the GitOps admission policies allow this affinity. [Section 12.4](12-h3xinfra-deployment.md) gives the manifests.

### depot-http

`depot-http` is the role `depot-http` of the Plumbline binary (C.5: `PLUMBLINE_ROLE=depot-http`). It is a Go service with `golang.org/x/sync/singleflight` (ADR-002). It is not nginx. No test showed that nginx follows the redirects of the main tool traffic (J §4.3; P3 §6.1 test D1). Section 6.6 specifies it.

### depot-state

`depot-state` is the brokered repository cache (r2 §6.e; ADR-009). The job runs Renovate with `repositoryCache: enabled` and `repositoryCacheType: local`. Renovate then reads and writes `<cacheDir>/renovate/repository/<platform>/<repository>.json` (Renovate spec Section 5.7). For GitHub, the file is `/tmp/renovate/cache/renovate/repository/github/<org>/<repo>.json`. The job holds no store credential. The job API token names one job and thus one repository (rule I9, Section 6.3).

The wrapper ([Section 5.3](05-execution.md)) does these steps:

1. Before Renovate starts, send `GET /job/v1/repo-cache` to `plumbline-api:8444` (I-02). Use a timeout of 30 s (initial, `depot.state.restoreTimeout`). The job gets it as `PLUMBLINE_CACHE_RESTORE_TIMEOUT` ([Section 5.3](05-execution.md)).
2. If the answer is `200`, write the body to the file path above. If the answer is `404`, a timeout or an error, start without a file. Renovate then runs with a cold repository cache.
3. Run Renovate.
4. Upload the file only after exit code 0 or a `Repository finished` line, and only without `SIGTERM` (ADR-006; P3 §5.5).
5. Do not upload the file if its SHA-256 equals the SHA-256 of the restored copy. Renovate does not write the cache when its hash did not change (Renovate spec Section 5.7; `renovate/lib/util/cache/repository/impl/base.ts:L80-L86`).
6. Send `PUT /job/v1/repo-cache` with the file and the header `Plumbline-Content-SHA256` (the SHA-256 of the file before gzip, [Section 5.3](05-execution.md)). Try 3 times at most (initial, `depot.state.uploadAttempts`), before the shared upload deadline of [Section 5.3](05-execution.md). The job gets it as `PLUMBLINE_CACHE_UPLOAD_ATTEMPTS`. After the last failure, log one warning and continue.

In a dry run, Renovate does not save the repository cache. It logs `DRY-RUN: Would save repository cache.` instead (`renovate/lib/util/cache/repository/index.ts:L23-L29`). Thus a dry-run job does not change the file, and step 5 skips the upload.

`plumbline-api` stores an upload only if all these checks pass. Else it refuses the upload and keeps the stored copies. [Section 7.5](07-api-reporting-events.md) gives the `plumblineCode` of each refusal.

| Check | Refusal |
| --- | --- |
| The job API token is valid: not revoked and not expired. The token stays valid for `limits.jobTokenGrace` (initial 60 s) after the Pod end. | `401` |
| The token belongs to the newest attempt of the job. The job did not go back to `pending`, and it has no cancel request (`job_cancel`). | `409` |
| No other upload of the repository cache of this job runs | `409` |
| The decoded body size is at most `depot.state.maxBytes` (initial 32 MiB; not measured, the pilot runs of [Section 13.2](13-testing-milestones.md) record the file sizes) | `413` |
| The body has no `Content-Encoding`, `Content-Encoding: identity`, or `Content-Encoding: gzip` | `415` |
| The header `Plumbline-Content-SHA256` is present, and it equals the SHA-256 of the decoded body | `422` |
| The body is not empty. It is a JSON object. `repository` equals the repository of the job. `revision` is an integer. `payload` is a non-empty string. These are fields of the Renovate record (Renovate spec Section 5.7; `renovate/lib/util/cache/repository/impl/base.ts:L88-L100`). | `400` (`invalid-body`) |

A stored upload gets `204`.

[Section 7.5](07-api-reporting-events.md) gives the wire contract of the two job API calls. The table `repo_cache` has the columns `repo_id`, `generation`, `data` (zstd), `raw_size_bytes`, `size_bytes`, `sha256`, `job_id` and `created_at`. [Section 3.2](03-data-model.md) gives the DDL. A higher `generation` is newer. Plumbline keeps the newest two generations: the current copy and the previous copy. One upload is one transaction. It inserts generation N+1 and keeps only the newest two rows ([Section 3.8](03-data-model.md), data-safety rule 1).

The restore reads the newest generation:

```sql
SELECT data, sha256
  FROM repo_cache
 WHERE repo_id = $1
 ORDER BY generation DESC
 LIMIT 1;
```

`plumbline-api` reads `data` in parts of 256 KiB (initial) in one transaction with one snapshot, because a database connection keeps the memory of a large row after the statement. PostgreSQL does not compress `data` itself, so a part costs only its own size ([Section 3.2.10](03-data-model.md)). [Section 7.5](07-api-reporting-events.md) gives the memory of a restore. A restore can wait for this memory, and an upload, a roll back or a delete can remove the generation in the meantime. The restore then tries again with the newest generation. It makes at most three tries in all (initial), and then it ends with an error. (Design decision, ADR-040.)

The scheduler runs one job for each repository at a time (ADR-004). Thus two jobs never write the same row at the same time. An empty or failed upload never replaces a stored copy (r2 §7.6).

An administrator can roll back one repository with `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` of the extension API ([Section 7.4](07-api-reporting-events.md)). The roll back deletes the newest generation. The previous copy is then the current copy. The roll back and the delete lock the `repo` row first. Thus an upload of the same repository waits for them, or they wait for the upload (Section 3.8, ADR-036). Renovate ignores a stored payload whose fingerprint does not match (Renovate spec Section 5.7). Thus a bad copy costs one cold run at most.

### Governance

The controller leader does the governance work (ADR-009, ADR-013). Section 6.7 specifies it. The controller never parses job uploads. It reads the scalar columns of `job_result` that `plumbline-api` writes (ADR-013).

Sources: ADR-002; ADR-003; ADR-006; ADR-007; ADR-009; ADR-013; ADR-019; ADR-020; ADR-027; ADR-036; r2 §2.2, §6.a, §6.e, §7.6, §8.1, §8.6, §8.7, §8.8; r3 §6; P2 §3; P3 §5.5, §6.1; J §4.3; Renovate spec Section 5.7; `renovate/lib/util/cache/package/backend.ts:L17-L41`; `renovate/lib/util/cache/package/impl/redis.ts:L138-L167`; `renovate/lib/util/cache/repository/index.ts:L23-L29`; `renovate/lib/util/cache/repository/impl/base.ts:L80-L100`; https://valkey.io/topics/tls/, https://valkey.io/topics/persistence/, https://valkey.io/topics/acl/ (accessed 2026-11-28); valkey-io/valkey at tag 9.0.8, `valkey.conf`, `src/acl.c`, `src/evict.c` and `src/networking.c` (read 2026-12-26).

## 6.3 Trust domains and isolation

### Definition

A trust domain is the set of repositories that run with the same administrator credentials and the same trust tier (r2 §8.2). In Plumbline, the domain ID is one of these values:

| Case | Domain ID | Prefix |
| --- | --- | --- |
| The repository uses the host-rule credentials of its tenant | `<tenantId>` | `plb:<tenantId>:` |
| A `repositoryRules` entry gives the repository other host-rule files with `hostRulesFiles` (ADR-016) | `<tenantId>.<credentialSetId>` | `plb:<tenantId>.<credentialSetId>:` |

The rules for the IDs are these:

- A tenant ID must match `^[a-z][a-z0-9-]{0,31}$` (`tenants[].id`, [Section 9.2](09-configuration.md)). It has no `.` and no `:`. Thus the ACL pattern of one domain never covers the keys of another domain.
- `credentialSetId` is `cs` and the first 12 hex digits of the SHA-256 of the sorted, comma-joined file paths of `hostRulesFiles` of the rule (Section 9.2). (Design decision.)
- A read-only repository uses the prefix of its domain. It reads the data of the domain and cannot write (rule I3).

For coderpunch, there is one tenant `coderpunch` and one trust domain with the prefix `plb:coderpunch:` (P2 §6.2, Inference from one organization).

### Isolation rules

The rules I1 to I10 are those of r2 §8.2. The table gives the Plumbline form of each rule.

| Rule | Plumbline form |
| --- | --- |
| I1 | One prefix for each trust domain. `redisPrefix` in `config.json` is that prefix. `redisPrefix` is one string for each process (r2 §6.a). Thus one job uses one domain. |
| I2 | Change against r2: one ACL user for each job, not two static users for each tenant (ADR-009). The user exists only while the job exists. |
| I3 | Read-only access for the cases of the next table. Renovate catches a write error and logs one warning (`renovate/lib/util/cache/package/impl/base.ts:L75-L77`). Test V3 verifies it with `NOPERM`. |
| I4 | A second credential set in a tenant is a second domain (table above). |
| I5 | `cachePrivatePackages: true` in each job (C.6). The job reaches only the prefix of its own domain. Thus private data stays in the domain. |
| I6 | `depot-http` has one shared scope `pub`. It stores a response only for a request without `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token`, for an allowlisted host and path, and without `Cache-Control: private` or `no-store`. |
| I7 | `depot-http` injects no upstream credentials into mirror requests. The only credential of `depot-http` is the Mend key of the Merge Confidence proxy (Section 6.12). It never goes to a mirror upstream. |
| I8 | `depot-http` is not an open proxy. It sends upstream requests only for allowlisted hosts, redirect targets and the Mend base URL. It refuses internal and metadata addresses (Section 6.6). For the Mend base URL, which the administrator fixes, the guard is smaller: it refuses loopback, unspecified, link-local, multicast and metadata addresses, and allows the private ranges (Section 6.6, ADR-039). |
| I9 | `depot-state` rows are for one repository. Only the job API reads and writes them, with a job token that names one job. Section 6.2 gives the two generations. Section 6.13 gives the rule of U-48. When App Sync moves a repository to another tenant, it deletes the `repo_cache` rows of the repository in the same transaction. That transaction locks the `repo` row of each such repository (`FOR NO KEY UPDATE`) before the DELETE: for a transfer, the upsert of the row; for a move of the organization, a lock of the `repo` rows of the organization in ID order. The write transaction of a repository cache upload reads the `repo` row `FOR SHARE` and then the tenant of the repository. If that tenant is not the tenant of the job token (`job_token.tenant_id`), the API stores nothing ([Section 7.5](07-api-reporting-events.md)). A restore gives a copy only to a job whose token has the current tenant of the repository. Thus a copy of one trust domain never goes to a job of another domain ([Section 4.2](04-discovery-scheduling.md); design decision, ADR-036). |
| I10 | Network policy: `depot-kv` accepts only `plumbline-jobs` Pods and `plumbline-controller`. `depot-http` port 8443 accepts only `plumbline-jobs` Pods, the controller health check and `plumbline-api`, which reads the OSV data for the `remediate` scan ([Section 4.11](04-discovery-scheduling.md)). Port 8445 accepts only `plumbline-api` ([Section 5.7](05-execution.md), [Section 12.4.5](12-h3xinfra-deployment.md)). |

### Per-job ACL user

The controller creates one Valkey user for each job. The lifecycle has these steps:

| Event | Action of the controller |
| --- | --- |
| Dispatch, before the job Secret exists | Make a password of 32 random bytes, as 64 lowercase hex digits (URL-safe). Send `ACL SETUSER` with `on resetpass #<sha256 of the password>`. Write the plain password only into the `RENOVATE_REDIS_URL` line of the job Secret and into its `redact` key ([Section 5.2](05-execution.md)). Store the user name in `job.valkey_user` ([Section 3.2](03-data-model.md)). |
| `ACL SETUSER` fails at dispatch | The job starts without `RENOVATE_REDIS_URL` and uses the file cache in the VM. The controller adds 1 to `plumbline_depot_kv_acl_operations_total{op="create",result="error"}` and logs one warning. The job gets no `valkey_user`. The end of the attempt still sends `ACL DELUSER`, because a `SETUSER` whose answer was lost can have created the user. (Design decision, ADR-036.) |
| Pod end, cancel, `maxPending`, node loss, release, retry, admission refusal | Send `ACL DELUSER plb-job-<jobId>` in the same step as the token revoke (ADR-008), before the delete of the job Secret. A missing user is not an error. A failed `ACL DELUSER` gets no own retry. The next ACL reconcile deletes the user (ADR-036). |
| ACL reconcile, each `depot.kv.infoInterval` (initial 30 s) | Only after a good `INFO` read. Send `ACL USERS` first, then read the active jobs. Delete each `plb-job-*` user that has no active job. Also delete the user of a `starting` or `running` job whose job Secret does not exist or has no `RENOVATE_REDIS_URL` (`op="delete"`): that user belongs to an earlier attempt that ended while `depot-kv` was down, because the user name is the same for each attempt. Skip this delete for a job whose Secret read fails, and for a job whose user the controller created after the `ACL USERS` read of this reconcile. (Design decision.) Create again each missing user of a `starting` or `running` job whose Secret has `RENOVATE_REDIS_URL`, with the password of that Secret (`op="recreate"`), unless the controller deleted the user of that job at its end in this leader term. Never create a user for a `claimed` job without a Secret, for a `finishing` job, or for a job whose user the end step deleted. (Design decision.) ([Section 10.1](10-operations.md), ADR-036). |
| New Valkey `run_id` (restart) | Valkey keeps no ACL changes after a restart, because Plumbline does not save an ACL file. Create the users of all active jobs again. The controller reads each password from the job Secret `plumbline-job-<jobId>` that it wrote itself. It has `get` on Secrets in `plumbline-jobs` (ADR-013). The domain comes from `redisPrefix` of `config.json`. The access follows the read-only rules again. Then apply the cold-L1 rule (Section 6.7). |
| `depot-kv` down (Section 6.7) | The reconcile does nothing. New jobs get no `RENOVATE_REDIS_URL` (Section 6.9). The end of a job sends no `ACL DELUSER`. The first ACL reconcile after the outage deletes the user. (Design decision, ADR-036.) |

The `#<hash>` rule adds "this SHA-256 hash value to the list of valid passwords for the user" (https://valkey.io/topics/acl/, accessed 2026-11-28). Thus Valkey never gets the plain password from the controller. The user name is the same for each attempt of a job. Thus `resetpass` comes before `#<hash>`: it removes the passwords of an earlier attempt or an earlier create. After a second `ACL SETUSER`, the old password does not work (test IT-12; design decision, ADR-036).

Initial commands (test V1 gives the final command list):

```text
# Read and write
ACL SETUSER plb-job-<jobId> on resetpass #<sha256hex> resetkeys ~plb:<domainId>:* resetchannels -@all +get +set +del +ping

# Read only
ACL SETUSER plb-job-<jobId> on resetpass #<sha256hex> resetkeys %R~plb:<domainId>:* resetchannels -@all +get +ping
```

The list has these reasons:

- `GET`, `SET` and `DEL` are the data commands of the back end (`redis.ts:L138-L167`).
- The client sends a ping each 30000 ms (`redis.ts:L64`). The client is `@redis/client` 6.3.1 (`renovate/package.json:L180`).
- Renovate selects RESP 2 (`redis.ts:L24-L26`). With RESP 2, `@redis/client` 6.3.1 sends `AUTH <user> <password>` at connect, then `CLIENT SETINFO LIB-VER` and `CLIENT SETINFO LIB-NAME`. The list does not grant `CLIENT SETINFO`: a job could store names of 16 MiB with it, and Valkey counts them for no limit (Section 6.2, ADR-040). The client ignores the error of the two commands. It sends no `HELLO`, and no `SELECT` for database 0 (`@redis/client` 6.3.1 `dist/lib/client/index.js:L523-L625`, read 2026-11-28). `AUTH` needs no grant (Section 6.2). Test V1 confirms the list on the pinned CLI.
- `depot.kv.jobCommands` gives the commands of the read-and-write user, one `+<command>` for each entry. The read-only user gets the same list without `set` and `del`. The code holds this fixed write set. (Design decision, ADR-036.) CHK-22 checks the list ([Section 9.8](09-configuration.md)). The memory of Section 6.2 is measured with the list of the release. A command that you add can open a new way to use memory.
- `%R~` is the read key pattern (https://valkey.io/topics/acl/, accessed 2026-11-28). A read-only user has no `SET` and no `DEL`. The `%R~` pattern also blocks a write command that a changed list adds. The read path of Renovate deletes an entry that it cannot decode (`base.ts:L111-L119`). With a read-only user, that `DEL` fails, and Renovate logs it at debug level.
- The `@connection` category also contains `CLIENT` (https://valkey.io/topics/acl/, accessed 2026-11-28). Thus Plumbline grants single commands, not the category.

### Read-only rules

The owner kept the Q6 default on 2026-11-28: writable `depot-kv` inside one trust domain; read-only for pools that allow commands and for untrusted repositories (owner-decisions.md). The controller selects the access of a job with these rules. The first rule that matches wins.

| Order | Condition | `depot-kv` access |
| --- | --- | --- |
| 1 | The pool sets `depot.kv: off` | No `RENOVATE_REDIS_URL`; file cache in the VM |
| 2 | The pool allows commands: `allowedCommands` not empty, `allowScripts: true`, `allowedUnsafeExecutions` not empty, or `allowPlugins: true` | Read only (`%R~`) |
| 3 | A `repositoryRules` entry sets `trust: untrusted` for the repository, or the tenant of the repository sets `trustTier: untrusted` ([Section 9.2](09-configuration.md)) | Read only (`%R~`) |
| 4 | All other jobs | Read and write (`~`) |

Rule 2 follows ADR-009 and P1 §6.2. It adds `allowPlugins`, because that option allows repositories "to run install plugins" (`renovate/lib/config/options/index.ts:L1273-L1279`). (Design decision.) A pool that asks for `depot.kv: rw` and allows commands stops the start of Plumbline with a configuration error ([Section 9.5](09-configuration.md)).

### Residual risk

Code that a job runs can read the Valkey password of the job. Examples are an allowed command, an unsafe execution, or a Python source build during an artifact update. The code runs as the same user as Renovate and can read `/proc/<pid>/environ` (r2 §5). With a read-and-write user, it can write false entries for the other repositories of the domain, for example a false digest. Kata does not stop this (r3 §6). The per-job user limits the password to the life of the job. The owner accepts this risk inside one trust domain (Q6 default, owner-decisions.md). [Section 11.7](11-security.md) records it.

Sources: owner-decisions.md (Q6); ADR-008; ADR-009; ADR-013; ADR-016; ADR-036; ADR-039; r2 §5, §6.a, §8.2; r3 §6; P1 §6.2; P2 §6.2; J §4.4; `renovate/lib/util/cache/package/impl/redis.ts:L24-L26`, `:L64`, `:L138-L167`; `renovate/lib/util/cache/package/impl/base.ts:L75-L77`, `:L111-L119`; `renovate/package.json:L180`; `renovate/lib/config/options/index.ts:L1273-L1279`; `@redis/client` 6.3.1 `dist/lib/client/index.js:L523-L625` (npm tarball, read 2026-11-28); https://valkey.io/topics/acl/ (accessed 2026-11-28).

## 6.4 Key schema

| Layer | Key | Rules |
| --- | --- | --- |
| L1 | `plb:<domainId>:<namespace>-<renovateKey>` | Plumbline sets only the prefix. The rest is the format of Renovate: `<redisPrefix><namespace>-<key>` (`renovate/lib/util/cache/package/impl/redis.ts:L124-L126`). Plumbline never reads or writes the values of these keys. It reads key names only for the prefix deletion (Section 6.5) and the key count of the measurement plan (Section 6.10 gives the split rule). |
| L2 | `v1:pub:<method>:<normalizedUrl>:<varyHash>` | `method` is `GET`. `HEAD` uses the `GET` entry. `normalizedUrl` has a lowercase scheme and host and no default port. The path and the query stay as the client sent them, with no decode. `varyHash` is the hex SHA-256 of the values of the forwarded request headers that the response `Vary` names. It is empty if `Vary` names none. |
| L2 redirect | Key of the original URL | `depot-http` stores the body of the last redirect target under the key of the first URL. A signed redirect URL is never a key. |
| L3 | `repo_cache(repo_id, generation)` | The newest two generations of each repository (Section 6.2). |
| Merge Confidence proxy | `mc:GET:<escapedPath>` | Single-flight key only. No store by default (Section 6.12). |

`depot-http` forwards only the `Accept` request header of the client. Thus `varyHash` depends only on `Accept`. (Design decision.)

These examples show the forms. The L1 suffixes are internal to Renovate and can change between versions (r2 §6.a). For example, `withCache()` adds `cache-decorator:` before its key, and `buildCacheKey()` joins the parts with `:` (`renovate/lib/util/cache/package/with-cache.ts:L93`; `renovate/lib/util/cache/package/key.ts:L17-L21`):

```text
plb:coderpunch:datasource-docker-tags-cache-decorator:https://ghcr.io:coderpunch/foo
plb:coderpunch:github-tags-datasource-v2-https://api.github.com/:actions:checkout
plb:coderpunch:datasource-npm:cache-provider-https://registry.npmjs.org/react
v1:pub:GET:https://nodejs.org/dist/index.json:
v1:pub:GET:https://github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip:
mc:GET:/mc/api/mc/json/npm/@types%2fnode/20.1.0/20.2.0
```

Sources: ADR-009; r2 §6.a, §8.3; P1 §6.3; P2 §6.3; `renovate/lib/util/cache/package/impl/redis.ts:L124-L126`; `renovate/lib/util/cache/package/with-cache.ts:L93`; `renovate/lib/util/cache/package/key.ts:L17-L21`.

## 6.5 TTLs, freshness and negative entries

### L1: Renovate package cache

Plumbline keeps the code values of Renovate. It sets `cacheHardTtlMinutes: 10080`, the Renovate default (`renovate/lib/config/options/index.ts:L3471-L3477`). It sets no `cacheTtlOverride` by default (r2 §7.4; P1 §6.4).

| Data | Namespace | Soft TTL | Storage TTL | Source |
| --- | --- | --- | --- | --- |
| Release lists of `caching` datasources | `datasource-releases-<id>` | 15 min | 15 min | `renovate/lib/modules/datasource/index.ts:L169` |
| `withCache()` default | `datasource-<id>` and others | 30 min | 30 min; 10080 min with `fallback` | `renovate/lib/util/cache/package/with-cache.ts:L69`, `:L116` |
| npm packuments | `datasource-npm:cache-provider` | 15 min | 10080 min | `renovate/lib/util/http/cache/package-http-cache-provider.ts:L36`, `:L57-L63` |
| Docker tags and releases | `datasource-docker-tags`, `datasource-docker-releases-v2` | 30 min | 30 min; 10080 min | `renovate/lib/modules/datasource/docker/index.ts:L938-L943`, `:L1327-L1333` |
| Docker labels | `datasource-docker-labels` | 1440 min | 1440 min | `renovate/lib/modules/datasource/docker/index.ts:L713` |
| Image configuration and architecture (Docker) | `datasource-docker-imageconfig`, `datasource-docker-architecture` | 40320 min | 40320 min | `renovate/lib/modules/datasource/docker/index.ts:L247`, `:L496` |
| Docker Hub incremental tags | `datasource-docker-hub-cache` | n/a | 129600 min | `renovate/lib/modules/datasource/docker/dockerhub-cache.ts:L97-L105` |
| GitHub tags and releases | `github-tags-datasource-v2`, `github-releases-datasource-v2` | Refresh flag 30 min | 30 days | `renovate/lib/util/github/graphql/datasource-fetcher.ts:L305-L336`; `renovate/lib/util/github/graphql/cache-strategies/abstract-cache-strategy.ts:L21` |
| Changelog compare data | `changelog-<p>-release` | 55 min | 55 min | `renovate/lib/workers/repository/update/pr/changelog/source.ts:L237-L245` |
| Release notes | `changelog-<p>-notes@v2` | 55, 1435 or 14495 min by release age | Same | Renovate spec Section 2.27 |
| Merge Confidence | `merge-confidence` | 60 min | 60 min | `renovate/lib/util/merge-confidence/index.ts:L214` |
| Terraform provider hashes | `terraform-provider-hash` | 10080 min | 10080 min | `renovate/lib/modules/manager/terraform/lockfile/hash.ts:L40` |

All keys have `EX` (`renovate/lib/util/cache/package/impl/redis.ts:L147-L156`). Thus Valkey expires each key. `allkeys-lru` removes the least recently used keys when memory is full (r2 §6.a).

### L2: depot-http classes

The values are design decisions of r2 §8.4. The measurement of Section 6.10 tunes them.

| Class | Examples | Fresh | After fresh | `stale-if-error` | `404` and `410` |
| --- | --- | --- | --- | --- | --- |
| `immutable` | `github.com/<o>/<r>/releases/download/<tag>/<file>`, `nodejs.org/dist/v<x>/...`; Go `@v/<ver>.zip`, `.mod`, `.info` (Phase 1b) | 30 days | Revalidate with `ETag` or `Last-Modified` | 30 days | 5 min |
| `index` | `containerbase.github.io/...`, `nodejs.org/dist/index.json`; Go `@v/list`, `@latest` (Phase 1b) | 5 min | Revalidate | 1 hour | 5 min |
| `osv` | `osv-offline.zip` through `releases/latest/download`; the OSV export `<ECOSYSTEM>/all.zip` of the `remediate` scan (Section 6.6) | 1 hour | Revalidate | 23 hours: 24 hours after the store, below `OSV_OFFLINE_MAX_AGE` `1d` | Not stored |
| `pass` | Other paths of an allowlisted host | Not stored | — | — | Not stored |
| `metadata` (Phase 2 only) | Packuments, PyPI simple, sparse crates index, `maven-metadata.xml`, Helm `index.yaml` | 5 min | Revalidate | 1 hour | 5 min |

The `stale-if-error` time of an entry is its fresh time plus the `stale-if-error` value of its class, for each class. (Design decision, ADR-036.)

`depot-http` never stores answers from `api.github.com`, Git transport, token endpoints, credentialed requests or `POST` requests (r2 §8.4). It uses its class values for freshness. It does not use the upstream `max-age`, because many registries send weak or no cache headers (r2 §6.b). It always obeys `Cache-Control: no-store` and `private` (rule I6).

Metadata TTLs in L2 stay short, because L1 already holds 15 to 30 minutes, and TTLs stack (r2 §8.4).

### L3: repository cache

Renovate keeps its HTTP cache entries in the file for `httpCacheTtlDays`, default 90 days (`renovate/lib/config/options/index.ts:L3969-L3974`). Plumbline keeps two generations. The retention task deletes the rows 30 days after the repository leaves Plumbline (P2 §3; [Section 3.6](03-data-model.md)). The daily logical backup leaves out the table (ADR-003).

### Freshness and minimumReleaseAge

- TTLs stack. With `cachePrivatePackages=true`, a Docker release list can come from `datasource-releases-docker` (up to 15 min) and then from `datasource-docker-releases-v2` (30 min soft). The worst case is approximately 45 minutes before a new tag is visible. The time to the next run comes on top (r2 §7.1). (Inference of r2.)
- With the hourly COLD schedule of coderpunch (ADR-021), a new tag can thus wait up to approximately 105 minutes before a pull request. (Inference: 45 minutes of TTL plus 60 minutes of schedule.)
- All 8 repositories set `minimumReleaseAge: "3 days"` (Renovate spec Section 10.2). For those updates, minutes of delay do not matter (r2 §7.1).
- The delay matters where the age gate is `null` (Renovate spec Section 10.2). One case is the owner's own images `ghcr.io/coderpunch/**`, with automerge in a window. The other cases are `ghcr.io`, `quay.io` and `mcr.microsoft.com` in `h3xinfra-apps`, and `ghcr.io/**` in `reports`.
- In Phase 1, `depot-http` does not serve Renovate lookups. Thus L2 adds no delay to lookups. It adds at most 5 minutes to the Containerbase version indexes.
- A cache never shows a release before upstream has it (r2 §7.1).
- `withCache()` with `fallback: true` returns stale data for up to `cacheHardTtlMinutes` when the upstream call fails (r2 §2.2). Thus stale deprecation and yank data can stay in use for 7 days. `depot-http` keeps `stale-if-error` short for indexes (1 hour) for this reason (r2 §7.1).
- If the owner needs faster lookups for the images without an age gate, a pool can set `cacheTtlOverride` for one namespace, for example `{"datasource-docker-releases-v2": 10}`. The option is global-only and experimental (`renovate/lib/config/options/index.ts:L3480-L3489`). It selects a namespace, not a package (r2 §7.4). It adds upstream requests for all images of the domain.
- The `lscr.io` tags have no release time stamps. Thus the age gate does not hold them (Renovate spec Section 10.3, row 6). The depot does not change this.

### Negative entries

| Layer | Rule | Source |
| --- | --- | --- |
| L1 | Some `withCache()` paths store `null` for "not found" until the TTL ends. Maven has the namespace `datasource-maven:metadata-not-found`. `getRegistryReleases()` does not store `null`. Plumbline does not change this. | r2 §2.2, §7.2 |
| L2 | `depot-http` stores `404` and `410` answers to anonymous requests for 5 minutes in the classes `immutable` and `index`. It never stores `401`, `403`, `407`, `429` or `5xx`. | r2 §7.2; ADR-009 |
| Merge Confidence proxy | No negative entries. | Section 6.12 |

### Invalidation

- L1 has no deletion by package. Its keys are internal to Renovate (r2 §7.4).
- An administrator can delete all keys of one domain prefix with `POST /plumbline/v1/depot/kv/purge` of the extension API ([Section 7.4](07-api-reporting-events.md)). The API creates a task `depot-kv-purge` with executor `controller`. The controller deletes the keys page by page. For each page, it sends `EVAL` with a script that runs `SCAN` with `MATCH plb:<domainId>:*` and `UNLINK` inside `depot-kv`. A page ends after 1000 keys, after 1 MiB of key names, or after 1000 steps of `SCAN` (initial). The owner can use this step after a Renovate major update ([Section 10.7](10-operations.md)). The measurement plan uses it (Section 6.10).
- The code of a job can store keys with names of many MiB. Thus the script returns only the next cursor and the count of the deleted keys, never a name. For the same reason, one step of `SCAN` in the script has `COUNT 1`: with more, `depot-kv` can run out of memory when it copies the names. The controller also accepts at most 2 MiB in one reply of `depot-kv` (initial). At a larger reply, it closes the connection, and the command fails. (Design decision, ADR-040.)
- L2: the admin API deletes one URL or one host (Section 6.6). The extension operation is `POST /plumbline/v1/depot/purge`.
- L3: the roll back of Section 6.2, or a delete of all generations of one repository with `DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache` (Section 7.4).

Sources: ADR-003; ADR-009; ADR-021; ADR-036; r2 §2.2, §6.a, §6.b, §7.1, §7.2, §7.4, §8.4; P1 §6.4; P2 §3, §6.4; Renovate spec Sections 2.27, 10.2, 10.3; `renovate/lib/config/options/index.ts:L3471-L3477`, `:L3480-L3489`, `:L3969-L3974`; the code lines in the L1 table.

## 6.6 depot-http

### Listeners and paths

| Port | Protocol | Paths | Clients |
| --- | --- | --- | --- |
| 8443 | HTTPS with the internal CA | `GET`, `HEAD /m/<host>/<path>` (mirror); `GET /mc/...` (Merge Confidence, Section 6.12); `GET /readyz` | `plumbline-jobs` Pods; `plumbline-controller` (health only); `plumbline-api` (OSV export for the `remediate` scan, rule I10) |
| 8445 | HTTPS with the internal CA; bearer token from a Secret | `GET /admin/v1/stats`; `POST /admin/v1/purge` | `plumbline-api` only (I-04) |
| 9090 | HTTP | `/metrics`, `/livez`, `/readyz` | Prometheus, kubelet |

The mirror maps `/m/<host>/<path>?<query>` to `https://<host>/<path>?<query>`. The rules for the map are these:

- `<host>` must be a lowercase DNS name on the allowlist. It has no port, no user information and no IP address. The upstream port is always 443.
- `depot-http` keeps the escaped path and the query byte for byte. It does not decode `%2F` or other escapes.
- A host that is not on the allowlist gets `403` with the JSON body `{"error":"host-not-allowed"}`.
- A mirror request with `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token` gets `400` with the JSON body `{"error":"credentials-not-allowed"}`. `depot-http` never sends a credential to a mirror upstream (ADR-030).
- Methods other than `GET` and `HEAD` get `405` with `{"error":"method-not-allowed"}`.
- With `depot.mergeConfidence.enabled: true`, the `/mc/` paths get the answers of the Merge Confidence proxy of Section 6.12. With the switch off, each `/mc/` path gets the plain `404` below. (Design decision, ADR-039.)

Each refusal and each error of a mirror request (`/m/`) and of an admin call has a JSON body `{"error":"<code>"}` with `Content-Type: application/json`. These are all codes (design decision, ADR-036):

| Code | Status | Cause |
| --- | --- | --- |
| `host-not-allowed` | `403` | The host is not on the allowlist. |
| `path-not-allowed` | `403` | No rule matches the path, and the host entry has `otherPaths: refuse`. |
| `credentials-not-allowed` | `400` | The request has a credential header. |
| `method-not-allowed` | `405` | The method is not `GET` or `HEAD` (mirror), or not the method of the admin call. |
| `upstream-address-refused` | `502` | The address guard refused the upstream address. |
| `redirect-not-allowed` | `502` | A redirect goes to a host that the entry does not allow, or not to `https`. |
| `too-many-redirects` | `502` | The chain has more than `depot.http.redirectMaxHops` redirects. |
| `upstream-error` | `502` | The upstream connection or TLS failed, or the upstream sent a `5xx`, outside `stale-if-error`. |
| `upstream-timeout` | `504` | An upstream timeout, outside `stale-if-error`. |
| `budget-exceeded` | `429` | The wait over the budget reached `depot.http.maxQueueWait`. The answer has `Retry-After`. |
| `invalid-body` | `400` | The body of an admin call does not pass the checks of "Admin API and deletion". |
| `unauthorized` | `401` | An admin call without a valid token. |
| `not-ready` | `503` | An admin call with a valid token before the index load of the start ends ("Storage and eviction"). |

On ports 8443 and 8445, a request that is not a mirror request, not an admin call and not a `GET` or `HEAD` of `/readyz` gets `404` with the plain body `404 page not found` and no code. With `depot.mergeConfidence.enabled: false`, each `/mc/` path gets the same answer. On port 8445, the token check and the check of the index load come first. Thus a call to an unknown path on port 8445 gets `401` `unauthorized` or `503` `not-ready` before the `404`. (Design decision, ADR-036.)

`/readyz` on ports 8443 and 9090 answers `200` only when all of these are true: the store directory is writable, the index of the store is loaded, the TLS certificate is loaded, and the process does not stop. Else it answers `503` with the plain body `not ready`, or `store unavailable` when the store directory is not writable. A full disk does not make the store directory not writable: `depot-http` serves without a store and counts `bypass` (Section 6.9). Only a directory that cannot be created into, such as a read-only mount, a refused permission or a missing directory, is not writable. (Design decision.) It sends no data ([Section 7.10](07-api-reporting-events.md); design decision, ADR-036).

After `SIGTERM`, `depot-http` does the steps of the api role: readiness goes off; the listeners accept new connections for min(5 s, `server.shutdownGrace`/4); then they drain the open requests until `server.shutdownGrace` after `SIGTERM` ([Section 10.1](10-operations.md)). The chart derives `terminationGracePeriodSeconds` of `depot-http` in the same way as for the api role ([Section 10.9](10-operations.md)). (Design decision, ADR-036.)

The TLS certificate names are `depot-http.plumbline.svc`, `depot-http.plumbline.svc.cluster.local` and the Pod names of the headless Service `depot-http-headless` (Q14 default; ADR-027; [Section 11.8](11-security.md)).

[Section 7.1](07-api-reporting-events.md) gives the server timeouts of `depot-http`. The role has no `ReadTimeout` and no `WriteTimeout`. Its write deadline moves forward at each write. Thus a wait in the budget queue and a long body are legal (ADR-030).

### Allowlist

The allowlist is part of the `depot.http.hosts` setting (Section 6.8). Each host entry has these fields:

| Field | Meaning |
| --- | --- |
| `host` | The upstream host. |
| `replace` | If `true`, the controller adds a `URL_REPLACE_<n>_FROM` and `_TO` pair for this host to each job (Section 6.8). |
| `rules` | Ordered list of `path` glob and `class`. The first rule that matches wins. In a glob, `*` matches inside one path segment and `**` matches any number of segments. |
| `otherPaths` | `pass` (forward and do not store) or `refuse` (`403`). Default `refuse`. |
| `redirectTargets` | Other hosts that a redirect can go to. `depot-http` always allows a redirect to the host of the entry itself. All other redirect targets get `502` `redirect-not-allowed`. |
| `budget` | `concurrency` and `requestsPerSecond` for upstream requests of this host (see "Per-host budgets"). |

The block below is the list of the release. It is the default of `depot.http.hosts` ([Section 9.2](09-configuration.md)). It has the three mirror hosts `github.com`, `containerbase.github.io` and `nodejs.org` with `replace: true` (r2 §8.8), and one entry for the `remediate` scan. The values are initial. The pilot adds the other Containerbase hosts that the miss log shows (r2 §9):

```yaml
depot:
  http:
    hosts:
      - host: github.com
        replace: true
        rules:
          - path: /renovatebot/osv-offline/releases/latest/download/osv-offline.zip
            class: osv
          - path: /*/*/releases/download/**
            class: immutable
        otherPaths: pass
        redirectTargets:
          - release-assets.githubusercontent.com
          - objects.githubusercontent.com
        budget: {concurrency: 8}
      - host: containerbase.github.io
        replace: true
        rules:
          - path: /**
            class: index
        otherPaths: refuse
      - host: nodejs.org
        replace: true
        rules:
          - path: /dist/index.json
            class: index
          - path: /dist/v*/**
            class: immutable
        otherPaths: pass
      - host: osv-vulnerabilities.storage.googleapis.com   # `remediate` scan of plumbline-api only
        replace: false
        rules:
          - path: /*/all.zip
            class: osv
        otherPaths: refuse
```

The facts for the list are these:

- GitHub release downloads redirect to `release-assets.githubusercontent.com` (r2 §3, TC-15; confirmed for the OSV file on 2026-11-28, "Redirects" below). The Containerbase documentation names `objects.githubusercontent.com` as the redirect target (`containerbase/base:docs/custom-registries.md:L32-L34`, accessed 2026-11-28; r2 §2.6).
- "The image ships the tool versions data, which lists the files and checksums of the tool versions. For a version without embedded data, it's fetched from" `https://containerbase.github.io/tool-versions/v1/` (`containerbase/base:docs/custom-registries.md:L36-L41`, accessed 2026-11-28; r2 §6.d). Thus L2 sees the index traffic only for tool versions that the image does not embed.
- `otherPaths: pass` on `github.com` and `nodejs.org` keeps tool installs alive for a path that the rules do not name. The path still goes only to an allowlisted host (rule I8). (Design decision.)
- The value `concurrency: 8` is initial. No source gives a limit for these hosts (r2 §4).
- The `remediate` scan of `plumbline-api` gets the OSV export of each ecosystem as `GET /m/osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip` ([Section 4.11](04-discovery-scheduling.md); ADR-021). The upstream URL `https://osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip` is a candidate. Spike SP-05 confirms it in M0.
- No job gets the OSV export URL. Thus the entry has `replace: false`, and the controller writes no `URL_REPLACE_*` pair for it. The jobs use `osv-offline.zip` (Section 6.8).

### Request handling

```mermaid
flowchart TD
  A["GET /m/host/path"] --> B{"Host and path allowed?"}
  B -- "no" --> R["403: refused"]
  B -- "yes" --> K{"Credential header?"}
  K -- "yes" --> Q["400: refused"]
  K -- "no" --> C{"Pass class?"}
  C -- "yes" --> P["Forward, do not store: bypass"]
  C -- "no" --> E{"Entry in store?"}
  E -- "fresh" --> H["Serve from disk: hit"]
  E -- "stale or none" --> S["Single flight for the key"]
  S --> U["Budget, then upstream GET"]
  U -- "304" --> V["Refresh entry: revalidated"]
  U -- "200, 404, 410" --> M["Store, then serve: miss"]
  U -- "error" --> X{"Inside stale-if-error?"}
  X -- "yes" --> Y["Serve old entry: stale"]
  X -- "no" --> Z["502 or 504: error"]
```

`depot-http` does these steps for each mirror request:

1. Check the host, the path and the method against the allowlist.
2. If the request has `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token`, answer `400` with `{"error":"credentials-not-allowed"}`. Send no upstream request. Count the result `refused` (rule I6, ADR-030). Never log the values of these headers.
3. If the class is `pass`, forward the request and do not store the answer. Count the result `bypass`.
4. Look up the key (Section 6.4). If the entry is fresh, serve it. Count `hit`, or `negative` for a stored `404` or `410`.
5. Else, join the single flight of the key. The leader of the flight takes a budget token, then sends the upstream `GET`. For a stale entry, the leader adds `If-None-Match` and `If-Modified-Since` with the stored validators. Each other member of the flight counts `coalesced`.
6. A `304` refreshes the fresh time of the entry. Count `revalidated`.
7. A `200` goes to a temporary file. After the full body is on disk, `depot-http` renames the file into the store. Count `miss`. A `404` or `410` becomes a negative entry for 5 minutes. "Single flight" gives the rule for an answer that `depot-http` does not store.
8. An upstream error, a timeout or a `5xx` answer serves the old entry if it is inside `stale-if-error`. Count `stale`. Else answer `502`, or `504` for a timeout. Count `error` ([Section 10.4](10-operations.md)). A budget refusal (`429` `budget-exceeded`) counts in `plumbline_depot_http_requests_total` with result `refused`. (Design decision.)
9. A `429` or `403` from upstream goes to the client with its `Retry-After` header. `depot-http` does not store it.
10. Each other upstream status (for example `400`, `401` or `451`) goes to the client unchanged. `depot-http` does not store it. The key gets the mark `uncacheable` for 60 s (see "Single flight"). Count `bypass`. (Design decision, ADR-036.)

`depot-http` serves stored bodies with the Go function `http.ServeContent`. Thus it answers `Range`, `If-None-Match` and `If-Modified-Since` of the client from the stored file. (Design decision.) It adds the header `X-Plumbline-Depot` with the result word. It never stores and never forwards `Set-Cookie`.

A `HEAD` request uses the `GET` entry. A `HEAD` miss goes upstream as `HEAD`. A `HEAD` of a stored entry that is not fresh also goes upstream as `HEAD`; an upstream error, a timeout or a `5xx` serves the entry inside `stale-if-error` (step 8). (Design decision.) `depot-http` does not store its answer.

Upstream requests carry only these headers: `Accept` (from the client), `User-Agent: plumbline/<version>` (ADR-019), and the validators of step 5. Thus no mirror request carries a credential (rule I7, ADR-030). The Go client decodes `gzip` answers. `depot-http` stores the decoded body.

The host label of `plumbline_depot_http_upstream_requests_total` is the allowlist entry host. A redirect hop counts under the entry host. (Design decision.)

### Store rules

`depot-http` stores an answer only if all these conditions are true:

- The request had none of the four credential headers (rule I6). Step 2 of "Request handling" refuses a request that has one.
- The class of the path is not `pass`.
- The status is `200`, or `404` or `410` in a class with negative entries.
- The answer has no `Cache-Control: private` and no `no-store`.
- The body is at most `depot.http.maxObjectBytes` (initial 1 GiB) and at most `depot.http.cacheMaxBytes`. `depot-http` sends a larger body to the client and does not store it. The result is `bypass`. The LRU does not delete entries for a body that it cannot store. (Design decision.)

### Single flight

- Each replica has one flight for each key, with `golang.org/x/sync/singleflight` (ADR-002).
- Waiters wait until the leader commits the body, fails, or gets an answer that `depot-http` does not store. The leader also serves its own client only after the commit. (Design decision: no copy of the body to the leader client during the download in M2. Tests D2 and T11 can change this.) After a commit, each waiter reads the stored file. After a failure, each waiter gets the error of the leader.
- `depot-http` does not store the answer of the leader in these cases: `Cache-Control: no-store` or `private`, a body above `maxObjectBytes`, a `429` or `403` that passes to the client, and a disk write failure. Then each waiter sends its own upstream request under the host budget (ADR-030).
- After such an answer, the key gets the mark `uncacheable` in memory for 60 s (initial). During that time, each request for the key skips single flight and sends its own upstream request under the host budget.
- A body above `maxObjectBytes` with a `Content-Length`: the leader makes no temporary file. It streams the body to its client.
- A body above `maxObjectBytes` without a `Content-Length`: the leader writes the temporary file up to the limit. Then it sends the written part to its client, streams the rest and deletes the file.
- With two replicas, each replica merges on its own. Thus the two replicas can fetch one object two times at most (Inference of P2 §6.5). (Design decision: no key hash across replicas, to keep the service simple.)
- Single flight also covers revalidation.
- Not measured: the download time of the largest tool through `depot-http`. The check of test D2 (P3 §10.6) also applies to the Go service. Time the largest tool download. Make sure that the clients of Containerbase and `osv-offline` wait long enough.

### Redirects

- `depot-http` follows up to 5 redirects (initial) for a request of a class that it stores.
- Each target must use `https`. Its host must be the host of the entry itself, or a host in `redirectTargets` of the entry.
- Example: on 2026-11-28, `https://github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip` answered `302` to `https://github.com/renovatebot/osv-offline/releases/download/<tag>/osv-offline.zip`. That URL answered `302` to `https://release-assets.githubusercontent.com/github-production-release-asset/...` (two `HEAD` requests, 2026-11-28). Thus the OSV download needs two hops, and the first hop stays on `github.com`.
- `depot-http` stores the body of the last target under the key of the original URL (Section 6.4).
- For a revalidation, `depot-http` sends the original request again and follows the new redirect. It adds the stored validators only to the request whose URL, without its query, is the stored final URL. If the redirect did not change, this is the last request of the chain. A `304` answer to another request of the chain is an upstream error (step 8). (Design decision.)
- For a `pass` request, `depot-http` returns the redirect to the client unchanged. (Inference: the client then goes to the target direct, through the public TCP 443 egress of ADR-010.)

### Upstream address guard

`depot-http` resolves each upstream name. It refuses a connection to an internal or metadata address in the dial step, after the DNS answer. This step blocks a DNS answer that changes between the check and the connection. Renovate spec Section 5.8 gives the lists. The internal ranges are `0.0.0.0/8`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `224.0.0.0/4`, `::`, `::1`, `fc00::/7` and `fe80::/10`. `depot-http` also refuses the cloud metadata addresses of that section. A refusal gives `502` with `{"error":"upstream-address-refused"}`.

`depot-http` always verifies the TLS certificates of upstreams. It uses the client HTTPS options of [Section 11.8](11-security.md): the system CA store, plus the CAs of the key `ca`. No setting turns the verification off. Plumbline does not offer EE-235 (design.md D.1).

`depot-http` ignores the variables `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`. It always dials the upstream direct, through the address guard. Thus a proxy cannot skip the guard. (Design decision, ADR-036.)

The upstream timeouts are these:

- `depot.http.upstreamConnectTimeout` (initial 10 s): the TCP connection and the TLS handshake.
- `depot.http.upstreamHeaderTimeout` (initial 30 s): the time from the request to the response headers.
- `depot.http.upstreamIdleTimeout` (initial 60 s): the longest time without body bytes during a download. A longer time ends the download as a timeout (`504`, or `stale` inside `stale-if-error`). The same value is the idle time of a kept upstream connection. (Design decision, ADR-036.)

Only test code can replace the dialer, the root CAs and the resolver of the upstream client, with options of the Go code. No configuration key and no build tag does this. The tests of the default guarded dialer use the default dialer (design decision, ADR-036).

The Merge Confidence upstream of Section 6.12 has a smaller guard, because the administrator fixes its one host and the egress policy limits it. The guard refuses loopback (`127.0.0.0/8`, `::1`), unspecified (`0.0.0.0/8`, `::`), link-local (`169.254.0.0/16`, `fe80::/10`) and multicast (`224.0.0.0/4`) addresses, and each cloud metadata address of Renovate spec Section 5.8, also the IPv6 addresses inside `fc00::/7` such as `fd00:ec2::254`. It allows `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10` and the rest of `fc00::/7`, so a stub server in the cluster can serve test ET-14. The same dial step applies it, and a refusal gives `502` with `{"error":"upstream-address-refused"}`. The Merge Confidence client also ignores the proxy variables. (Design decision, ADR-039.)

### Per-host budgets

- Each host has a token bucket (`requestsPerSecond`, burst equal to the rate) and a concurrency cap (`concurrency`).
- Only upstream requests take a token: misses, revalidations, `pass` and `bypass` requests. Hits do not take a token. (P3 §6.1 test D3 found this problem for nginx `limit_req`.)
- A host without a `budget` gets `concurrency: 16` and no rate limit (initial). The value 16 is the per-host default of Renovate for one process (`renovate/lib/util/http/rate-limits.ts:L7-L24`).
- Each replica enforces the budget alone. With two replicas, the fleet value is two times the value of the setting.
- Over the budget, a request waits in a queue for up to `depot.http.maxQueueWait` (initial 30 s). This wait stays inside the 60 s request timeout of Renovate (`renovate/lib/util/http/http.ts:L234`; P1 §6.5). After the wait, `depot-http` answers `429` with `Retry-After` in whole seconds (at least 1).
- Renovate honors `Retry-After` on a `4xx` for at most 2 retries, if the delay is at most 60 s (r2 §2.5). No test verified the behavior of the Containerbase and `osv-offline` clients on `429`. The depot-http tests of [Section 13.2](13-testing-milestones.md) check it.

### Admin API and deletion

| Call | Body | Result |
| --- | --- | --- |
| `GET /admin/v1/stats` | — | JSON `{"hosts": {"<host>": <counts>}, "total": <counts>}`. `<counts>` is `{"entries": <n>, "bytes": <n>, "hit": <n>, "miss": <n>, "error": <n>}`: the entry count, the stored bytes, and the hit, miss and error counts since the start. `hit` counts the results `hit`, `revalidated`, `coalesced`, `negative` and `stale`, as the hit ratio of Section 6.10. `miss` counts `miss`. `error` counts `error`. |
| `POST /admin/v1/purge` | `{"url": "https://nodejs.org/dist/index.json"}` or `{"host": "nodejs.org"}` | Deletes the entries of the URL (each `varyHash` variant) or the host. JSON `{"deleted": <n>}`. |

The purge body has exactly one of the keys `url` and `host`. An unknown key, both keys or no key gives `400` `invalid-body`. `url` is an absolute `https` URL with a host, without user information and without a fragment. `depot-http` normalizes it to the key of Section 6.4. `host` is a lowercase DNS name without a port, and not an IP address. The host does not have to be on the current allowlist. Thus the owner can delete the entries of a removed host. (Design decision, ADR-036.)

Each admin call has the header `Authorization: Bearer <admin token>`. The admin token file `depot.http.adminTokenFile` can have two lines. `depot-http` accepts each line. `plumbline-api` sends line 1. Thus the owner can change the token without a failed call (ADR-034). A call without a valid token gets `401`. Until the index load of the start ends, an admin call with a valid token gets `503` `not-ready`. A purge deletes only the loaded entries, and the stats count only them. Thus the extension API counts the replica as failed, and the caller sends the call again. (Design decision, ADR-036.)

The chart has a second, headless Service for the replicas (ADR-027). `depot.http.replicaService` gives its name, default `depot-http-headless`. `plumbline-api` and the controller read its DNS records to find each replica. They then call each replica by its Pod name, for example `depot-http-0.depot-http-headless.plumbline.svc`. `depot.http.adminUrl` stays the load-balanced URL for a call that needs only one replica.

The Pod names have the fixed prefix `depot-http`, the name of the StatefulSet (ADR-019). The namespace is the second DNS label of the host of `depot.http.adminUrl`. The admin port comes from `depot.http.adminUrl`, and the mirror port from `depot.http.url`. CHK-23 checks the host form `<service>.<namespace>.svc` or `<service>.<namespace>.svc.cluster.local` ([Section 9.8](09-configuration.md)). The chart refuses a value of `config.depot.http.replicaService` other than `depot-http-headless`. (Design decision, ADR-036.)

These rules make the replica set complete:

- The headless Service sets `publishNotReadyAddresses: true`. Thus a replica that is not ready still has a DNS record.
- The expected set is the StatefulSet ordinals `depot-http-0` to `depot-http-(N-1)`. N is the key `depot.http.replicas`, with the default 2 ([Section 9.2](09-configuration.md)). The chart sets it from the chart value `depotHttp.replicas`.
- A replica of the expected set without a DNS record, or without an answer, counts as failed.

A purge call and a stats call go to each replica. Thus a deletion reaches both stores. If a replica of the expected set fails, the extension API answers `502` with the code `depot-partial` and the result of each replica ([Section 7.4](07-api-reporting-events.md)). The caller can send the call again, because a purge has the same effect each time. The extension API gives the admin call only to callers with the grant `system` (Section 7.4). `plumbline-api` writes an audit record for each deletion.

### Storage and eviction

- Each replica has one Longhorn PVC, initial size 20 GiB. The store limit `depot.http.cacheMaxBytes` is initial 16 GiB.
- Each entry is one body file and one metadata file. The metadata holds the key, the original URL and the status. It also holds the stored headers `Content-Type`, `ETag` and `Last-Modified`. The last fields are the store time, the fresh time, the `stale-if-error` time, the size and the SHA-256 of the body.
- The metadata also holds the final URL of the redirect chain, without its query. A signed redirect URL carries a token in its query, so the store keeps no query. (Design decision.)
- The file name is the hex SHA-256 of the key, under a directory with its first two hex digits.
- At start, `depot-http` loads the index from the metadata files. It also deletes each file in an entry directory that is not a file of a loaded entry. (Design decision.)
- When the store is over its limit, `depot-http` deletes the least recently used entries. A sweep each 10 min (initial) deletes entries after their `stale-if-error` time.
- If a write to the disk fails, `depot-http` serves the answer without a store and counts `bypass`.

### Go interfaces

```go
package httpcache

// Class is the TTL class of a path rule.
type Class string

const (
	ClassImmutable Class = "immutable"
	ClassIndex     Class = "index"
	ClassOSV       Class = "osv"
	ClassPass      Class = "pass"
	ClassMetadata  Class = "metadata" // Phase 2 only
)

// Entry is the metadata of one stored answer.
type Entry struct {
	Key               string
	URL               string
	Status            int
	Header            http.Header // Content-Type, ETag, Last-Modified only
	StoredAt          time.Time
	FreshUntil        time.Time
	StaleIfErrorUntil time.Time
	Size              int64
	SHA256            [32]byte
}

// Store keeps bodies and metadata on the PVC of one replica.
type Store interface {
	Get(ctx context.Context, key string) (*Entry, io.ReadSeekCloser, error)
	Put(ctx context.Context, e *Entry, body io.Reader) error
	Delete(ctx context.Context, key string) error
	DeleteHost(ctx context.Context, host string) (int, error)
}

// Budget limits the upstream requests of one host in one replica.
type Budget interface {
	// Acquire waits for a token and a concurrency slot until ctx ends.
	// It returns the wait time for Retry-After when it gives up.
	Acquire(ctx context.Context, host string) (release func(), retryAfter time.Duration, err error)
}
```

Sources: ADR-002; ADR-009; ADR-010; ADR-019; ADR-021; ADR-027; ADR-030; ADR-034; ADR-036; ADR-039; I-04; SP-05; Section 4.11, Section 7.1, Section 7.4; r2 §2.5, §2.6, §3, §4, §6.d, §7.2, §7.5, §7.6, §8.1 to §8.5, §8.8, §9; P1 §6.5; P2 §6.5; P3 §6.1, §10.6; J §4.3; Renovate spec Section 5.8; `renovate/lib/util/http/rate-limits.ts:L7-L24`; `renovate/lib/util/http/http.ts:L234`; `containerbase/base:docs/custom-registries.md:L32-L41` (accessed 2026-11-28).

## 6.7 Fleet rate governance

Renovate traffic that does not pass `depot-http` goes direct to the upstreams (ADR-010). The controller governs it with five tools: computed host rules, the GitHub dispatch hold, the content-creation counter, start control against stampedes, and the cold-L1 rule. [Section 4.9](04-discovery-scheduling.md) runs the gates in the dispatcher.

### Computed host rules

For each job, the controller writes host rules with limits into `config.json`. A budget entry has a host, a budget and a scope:

| Scope | Meaning | Divisor `N` |
| --- | --- | --- |
| `installation` | The budget belongs to one platform installation, for example the GitHub secondary limit "No more than 100 concurrent requests" (r2 §4). | The active jobs of the installation, with the new job (ADR-009, FR-GOV-001) |
| `egress` | The budget belongs to the egress IP address of the cluster, for example RubyGems "10 requests per second" per client IP (r2 §4). | The setting `limits.clusterMaxJobs`, not the effective cap of ready nodes (design decision for NFR-RATE-003, ADR-036) |

The formula for each job is:

```go
// perJob returns the host-rule value for one job. ceiling is the Renovate
// value for one process (16 for concurrentRequestLimit), or the budget itself.
func perJob(budget, n, ceiling int) int {
	v := budget / max(n, 1)
	return max(1, min(ceiling, v))
}
```

A job keeps its host rules for its whole run. Thus the two scopes have these bounds:

- **Installation scope.** For `C` active jobs of one installation, the sum of the limits is at most the sum of `max(1, min(16, floor(B / n)))` for `n` from 1 to `C`. For `B` = 50, `C` = 2 gives 32, `C` = 6 gives 78, `C` = 9 gives 96, and `C` = 10 gives 101. (Inference: arithmetic.) Thus, with `B` = 50, the tenant cap must stay at 9 or less to meet NFR-RATE-002. Else the owner must lower `B`.
- **Egress scope.** The divisor is the largest number of jobs that can run at the same time: the setting `limits.clusterMaxJobs`. Thus the sum over all jobs stays inside the budget. The exception is a floor of 0, where the formula writes 1. (Design decision: the jobs that run now are a wrong divisor here, because a job that starts first keeps a high limit.)

Renovate rules for these host rules:

- Renovate documents for `concurrentRequestLimit`: "Use an exact host for `matchHost`" and "Do not combine with `hostType`" (`renovate/docs/usage/configuration-options.md:L2418-L2419`).
- A host rule can lower the concurrency limit, but it cannot raise it above the default of the host. The default is 16 for most hosts and 999 for `registry.npmjs.org` (Renovate spec Section 5.8; `renovate/lib/util/http/rate-limits.ts:L7-L24`, `:L71-L97`).
- A `maxRequestsPerSecond` value applies only if it gives a longer interval than the default of Renovate (Renovate spec Section 5.8). The defaults are 125 ms for `rubygems.org` and 1000 ms for `https://crates.io/api/` (`rate-limits.ts:L27-L50`, `:L99-L121`).
- A host rule with a host name in `matchHost` also matches each subdomain (`renovate/lib/util/host-rules.ts:L673-L685`). Thus a rule for `crates.io` also slows `index.crates.io` and `static.crates.io`. Plumbline writes the budget rule of crates.io for `https://crates.io/api/`, the scope of the Renovate default. (Design decision.)
- `maxRequestsPerSecond` has the type `integer` (`renovate/lib/config/options/index.ts:L3382-L3390`). The documentation states: "Fractional values are allowed, e.g. `0.25` means 1 request per 4 seconds" (`renovate/docs/usage/configuration-options.md:L2538-L2543`). The code agrees: the check of an `integer` option accepts any number that is not negative (`renovate/lib/config/validation-helpers/utils.ts:L36-L62`), and the throttle interval is `Math.ceil(1000 / maxRequestsPerSecond)` ms (`rate-limits.ts:L102-L105`). No run of the pinned CLI tested a fractional value. Until the fractional test of [Section 13.2](13-testing-milestones.md) passes, Plumbline writes only integers. A release constant of the controller turns the fractional value on. It belongs to the pinned CLI. The change that records the pass of SP-19 on the pinned CLI sets the constant. No configuration key sets it. (Design decision, ADR-036.)

Initial budgets:

| Host | Option | Budget | Scope | Value for each job with the Q16 caps | Source of the budget |
| --- | --- | --- | --- | --- | --- |
| Platform API host (`api.github.com`) | `concurrentRequestLimit` | 50 | `installation` | `perJob(50, n, 16)` = 16 for 1 or 2 active jobs (tenant cap 2) | Half of the documented 100 concurrent requests (ADR-009; P2 §6.5) |
| `rubygems.org` | `maxRequestsPerSecond` | 8 | `egress` | `perJob(8, 6, 8)` = 1 | Below the 10 requests per second that RubyGems.org gives for its API as "a general guideline" (https://guides.rubygems.org/rubygems-org-rate-limits/, accessed 2026-11-28; ADR-009; r2 §4) |
| `https://crates.io/api/` | `maxRequestsPerSecond` | 1 | `egress` | 1. The floor is 0, thus the formula writes 1. The fleet can then send up to 6 requests per second. | The crates.io data access policy: "A maximum of 1 request per second" (`rust-lang/crates.io:svelte/src/routes/data-access/+page.svelte:L112`, accessed 2026-11-28; r2 §4) |

FR-GOV-002 sets a fleet budget for each host. The integer floor breaks that budget for `crates.io`. With the cluster cap of 6, the fleet can send 6 requests per second, but the budget is 1. Thus the `crates.io` row does not meet NFR-RATE-003. The fix is a fractional value for each job: `budget / N` without the floor, here 1 / 6 ≈ 0.17 requests per second, an interval of 6000 ms. The controller writes that value only after the fractional test of Section 13.2 passes on the pinned CLI. The 8 repositories of coderpunch use no Cargo manager (Inference from Renovate spec Section 10.2). Thus the gap does not affect coderpunch before the test.

```go
// perJobRate returns the fractional maxRequestsPerSecond for one job of the
// egress scope. The controller uses it only after the fractional test passes.
func perJobRate(budget float64, n int) float64 {
	return budget / float64(max(n, 1))
}
```

Example (coderpunch, initial values):

```json
{
  "hostRules": [
    { "matchHost": "api.github.com", "concurrentRequestLimit": 16 },
    { "matchHost": "rubygems.org", "maxRequestsPerSecond": 1 },
    { "matchHost": "https://crates.io/api/", "maxRequestsPerSecond": 1 }
  ]
}
```

The controller sets the gauge `plumbline_host_rule_value{host,option}` at each job build from these values. The label `host` is the host name of `matchHost`, for example `crates.io` for `https://crates.io/api/` ([Section 10.4](10-operations.md)). A check job sets no value. (Design decision, ADR-036.)

### GitHub rate-limit snapshots and the dispatch hold

The controller keeps one snapshot of `GET /rate_limit` for each organization (EE-013). GitHub documents: "Calling this endpoint does not count against your primary rate limit, but it can count against your secondary rate limit" (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, accessed 2026-11-28; r2 §4). The controller uses its own cached installation token for the call (`prototype:internal/ghapp/ghapp.go:L233-L250`).

| Behavior | Mend EE (`renovate-ce-ee/docs/configuration-options.md:L454-L499`) | Plumbline |
| --- | --- | --- |
| Switch | `MEND_RNV_GITHUB_RATE_LIMIT_MONITORING_ENABLED`, default `false` | `PLUMBLINE_GITHUB_RATE_LIMIT_MONITORING_ENABLED`, default `true` (the hold needs it, and the call costs no primary budget) |
| Snapshot refresh | At dispatch, if the snapshot is absent or older than `MEND_RNV_GITHUB_RATE_LIMIT_STALE_AFTER` (default `10m`) | The same. Also after each job end, and each 5 min while a hold applies ([Section 10.1](10-operations.md)). There is no other periodic refresh. (Design decision, ADR-036.) |
| Low threshold | Warning when the percentage of `core` that remains is at or below `MEND_RNV_GITHUB_RATE_LIMIT_LOW_PERCENT` (default `10`; `10` or `10%`) | `PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT`, same default and forms. The warning has the EE fields: `orgName`, `installationId`, `limit`, `used`, `remaining`, `reset`, `remainingPercent`, `thresholdPercent`. |
| Effect | Warning only. "A failed rate limit request does not block job dispatch." | Hold of the organization while `core` or `graphql` is at or below the threshold. A failed request does not block dispatch. `PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED=false` gives the EE behavior: no low hold and no secondary hold. |
| Storage | One snapshot for each organization | `rate_limit_snapshot(org_id, snapshot jsonb, updated_at)` (P2 §3). `snapshot` keeps `resources` and `rate` as GitHub returns them. This is the shape of `GitHubRateLimitSnapshot` (OA:L3029-L3045). |
| API | `/api/v1/orgs/-/rate-limit` and `/api/v1/orgs/{org}/-/rate-limit` | The same operations (EE-139, EE-140, EE-155; [Section 7.3](07-api-reporting-events.md)). `isStale` means older than the stale-after setting (U-51). |

The hold rule in Go:

```go
// HoldUntil returns the end of the hold for one snapshot, or the zero time.
func HoldUntil(s Snapshot, lowPercent int, now time.Time) (time.Time, string) {
	var until time.Time
	reason := ""
	for _, name := range []string{"core", "graphql"} {
		r, ok := s.Resources[name]
		if !ok || r.Limit <= 0 {
			continue
		}
		if r.Remaining*100 <= lowPercent*r.Limit {
			if t := time.Unix(r.Reset, 0); t.After(until) {
				until, reason = t, "low-"+name
			}
		}
	}
	if !until.After(now) {
		return time.Time{}, ""
	}
	return until, reason
}
```

The controller writes the hold into the organization row. The claim query skips held organizations:

```sql
UPDATE org
   SET rate_hold_until = $2
 WHERE id = $1
   AND (rate_hold_until IS NULL OR rate_hold_until < $2);

-- part of the claim query of Section 3.3
   AND (o.rate_hold_until IS NULL OR o.rate_hold_until <= now())
```

The hold applies to all job reasons, also to user actions (FR-GOV-004). The controller logs each hold with the message `rate-limit hold`, the base fields `org` and `job_id` (where a job caused it) of [Section 10.6](10-operations.md), and the reason (`low-core`, `low-graphql` or `secondary`). The low-budget warning keeps the EE fields of the table above. The dispatch gate of the hold is `rate-hold` ([Section 10.4](10-operations.md)). On GitHub, one organization has one installation. Thus the hold of the organization is the hold of the installation. Version 1 keeps the hold for each organization. M7 can change this for platforms where one organization has more installations. (Design decision, ADR-036.)

The refresh has these rules (design decision, ADR-036):

- **At dispatch.** Before a claim, the dispatcher reads the snapshot of each organization that has a due `pending` entry and a snapshot that is absent or older than `rateLimits.github.staleAfter`. Each call has a deadline of 10 s. One pass reads at most 10 organizations: first those without a snapshot, then the oldest snapshots (a constant of the code; design decision). An organization in the wait after a failed call (below) sends no call and does not count against the 10. A failed call keeps the last snapshot and does not block the claim (Section 6.9).
- **After each job end.** The controller reads the snapshot after the conclude of the job, without a wait. One call for each organization runs at a time. A second request during a call joins it. A job end never waits for the call.
- **During a hold.** Each 5 min (a constant of the code), the controller reads the snapshot of each held organization. A timer at the earliest `rate_hold_until` wakes the dispatcher.
- **After a failed call.** The controller sends no `GET /rate_limit` for that organization until the wait ends. The wait ends at the reset time of a rate-limit answer (`retry-after`, else `x-ratelimit-reset`), or 1 min after any other failure (a constant of the code). The wait applies to each refresh above and to the measurement of Section 6.10. A good answer ends the wait. A skipped call is not logged. (Design decision, ADR-036.)
- **Switches.** `rateLimits.github.monitoringEnabled: false` turns off the snapshots and the low hold. The secondary hold stays. `rateLimits.github.holdEnabled: false` turns off the low hold and the secondary hold. At the start of each leader term with this value, the controller removes the stored holds of all organizations in one fenced write (`UPDATE org SET rate_hold_until = NULL WHERE rate_hold_until IS NOT NULL`). Thus a hold written before the change does not hold dispatch. (Design decision, ADR-036.) `rateLimits.github.secondaryHold: 0s` turns off only the secondary hold.

### Secondary limits

GitHub states for a secondary limit: honor `retry-after`. Without it, wait until `x-ratelimit-reset` if `x-ratelimit-remaining` is `0`, else "wait for at least one minute before retrying" (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, accessed 2026-11-28; r2 §4). Renovate turns a secondary-limit `403` into `rate-limit-exceeded` (`renovate/lib/util/http/github.ts:L153-L198`). The repository result is then `rate-limit-exceeded` (`renovate/lib/workers/repository/error.ts:L179-L183`). The ingest of `plumbline-api` writes this result into `job_result.cli_result` (I-08). The source is the field `result` of the CLI line `Repository finished` (`renovate/lib/workers/repository/index.ts:L229-L239`; [Section 7.6](07-api-reporting-events.md)). The value is the constant `PLATFORM_RATE_LIMIT_EXCEEDED` (`renovate/lib/constants/error-messages.ts:L16`). The CLI gives the same value for the abuse-detection `403` and for a primary-limit `403` (`renovate/lib/util/http/github.ts:L153-L159`, L171-L198). Thus, Plumbline uses the reason `secondary` for all three cases. For a primary limit, the snapshot after the job can make the hold longer.

When the controller reads `cli_result = 'rate-limit-exceeded'`, it holds the organization for `rateLimits.github.secondaryHold` (initial 5 min), with the reason `secondary`. The controller commits this hold before the write that frees the slot of the job (finalize or retry, [Section 3.3.7](03-data-model.md)). Thus no claim of the organization comes between the job end and the hold. (Design decision.) The snapshot after the job can make the hold longer.

### Conditional requests

- GitHub: "Making a conditional request does not count against your primary rate limit if a `304` response is returned and the request was made while correctly authorized" (https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api, accessed 2026-11-28; r2 §4).
- Renovate keeps these ETags only in the repository cache (r2 §0). L3 keeps the file between jobs. Thus L3 is also a rate-limit measure (ADR-009).
- The `repoCacheProvider` calls on GitHub can get a `304` (r2 §2.3). Examples are branch protection, rulesets, `getRawFile`, `findPr`, commit status, issues, comments and Dependabot alerts. The first page of the pull request sync is also one.
- These calls cannot get a `304`: GraphQL (`POST`), all writes, and the REST calls with `memCacheProvider` (r2 §7.7).
- The GitHub documentation does not say whether a `304` counts against secondary limits. Not measured (open technical item 6 of design.md).
- Plumbline does not intercept `api.github.com` (r2 §7.7).

### Content-creation counter

GitHub limits "content-generating requests" to 80 per minute and 500 per hour (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, accessed 2026-11-28; r2 §4). The ingest of `plumbline-api` counts three lines in the debug log of each job. `PR created` is at debug level (`renovate/lib/modules/platform/github/index.ts:L2061-L2064`). `Comment added` and `Issue created` are at info level (`:L1869-L1872`, `:L1613`). It writes the sum into `job_result.content_created` ([Section 7.6](07-api-reporting-events.md)).

Before a claim, the controller adds up `content_created` of the jobs of the installation that ended in two windows. `content_created` is a new column of `job_result` ([Section 3.2](03-data-model.md)).

| Window | Limit | Threshold (initial 80 %) | Effect |
| --- | --- | --- | --- |
| 60 s | 80 | 64 | The dispatch gate `content-limit` holds the organization while the sum is at or above the threshold |
| 3600 s | 500 | 400 | The same |

The gate ends without an action when old jobs leave the window. The metric `plumbline_github_content_creations{org,window}` shows the two sums, with the `window` values `1m` and `1h` ([Section 10.4](10-operations.md)). The counter sees a job only after its end. It does not count Git pushes. Thus it is a lower bound. (Inference.)

### Stampede control

Stampedes come from cron fires at the full hour, from webhook bursts and from a Valkey restart (r2 §7.3). L1 cannot merge concurrent misses across jobs (Section 6.1). These controls apply:

| Control | Initial value | Owner |
| --- | --- | --- |
| Start spread of scheduled jobs: `not_before` = fire time + random(0, spread) | 10 min | ADR-004; [Section 4.4](04-discovery-scheduling.md) |
| Webhook debounce: `not_before` = now + 10 s | 10 s | ADR-004; [Section 4.5](04-discovery-scheduling.md) |
| Start rate for each tenant | 2 for each minute | Q16 default; Section 4.9 |
| Caps: cluster, each node, each tenant | 6, 2, 2 | Q16 default; ADR-006 |
| Cold-L1 rule (gate `depot-kv-cold`) | 1 job for each trust domain, for up to 15 min | This section |
| Single flight in `depot-http` | Each key in each replica | Section 6.6 |
| In-process mutex of `withCache()` | Each key in one job | `renovate/lib/util/mutex.ts:L1-L26` (r2 §2.2) |

The cold-L1 rule has these steps (r2 §7.3; ADR-009):

1. Each 30 s (initial), the controller reads `run_id` from `INFO server` with the admin user (Section 10.1).
2. If `run_id` changed, or the leader sees it for the first time, the controller marks all trust domains as cold.
3. For a cold domain, the dispatcher allows one active job.
4. A domain becomes warm when that first job ends, or after `depot.kv.coldStart.maxWait` (initial 15 min).

The state lives in the memory of the leader. A new leader applies the rule one time. The cost is one short delay. (Design decision.)

The rule has these details (design decision, ADR-036):

- The controller keeps the cold state for each trust domain. The gate works for each tenant: a tenant is cold while one or more of its domains are cold.
- The cold mark of step 2 covers the trust domains that a repository can reach: the domain of each installed and enabled repository of an enabled organization that is not suspended (Section 6.3). The controller marks the known domains ([Section 7.4](07-api-reporting-events.md)), then reads the repositories and makes each marked domain warm that no such repository reaches and that has no job yet. If the read fails, each known domain stays cold until its first job ends or `depot.kv.coldStart.maxWait`. A repository that becomes selectable after the mark gives a warm domain. (Design decision.)
- The gate applies only in the dispatch passes of pools whose effective `depot.kv` is not `off`. A pool without `depot-kv` does not wait.
- Only the active jobs of pools whose effective `depot.kv` is not `off` count as the one active job of step 3. (Design decision.)
- With `depot.kv.coldStart.enabled: true`, all domains are cold from the start of a leader term until the first good `INFO` read.
- The controller sets the cold mark of a term when the start-up tasks end, before step F ([Section 4.2.7](04-discovery-scheduling.md)). Thus `depot.kv.coldStart.maxWait` counts from that mark. (Design decision.)
- "That first job" of step 4 is the one job that the dispatcher started for the domain after the cold mark. The end of a job that started before the mark does not make the domain warm.
- A job that starts while `depot-kv` is down gets no Valkey user. It is still the job that the dispatcher started for the domain. Thus its end makes the domain warm. (Design decision.)
- If more than one job of the domain started after the mark, the end of any of them makes the domain warm. The first good `INFO` read of a term records the `run_id` and keeps the mark of the term start. (Design decision.)
- An attempt that ends before its Pod create does not make the domain warm. (Design decision, ADR-036.)
- A job whose `ACL SETUSER` failed starts without `RENOVATE_REDIS_URL` (Section 6.3). It is still the job that the dispatcher started for the domain, so its end makes the domain warm. (Design decision, ADR-036.)

### Dispatch gates of the depot

The gate names are those of the metric `plumbline_dispatch_held{gate}` ([Section 10.4](10-operations.md)).

| Gate | Condition | Effect | Fail mode |
| --- | --- | --- | --- |
| `depot-http` | The controller probes `/readyz` on port 8443 of each replica each 10 s (initial). It finds the replicas through the headless Service and the expected set of Section 6.6 (ADR-027). A replica without a DNS record fails the check. The gate closes only when all replicas of the expected set fail 3 checks in a row. Thus zero answers close the gate. It opens when one replica passes one check. The gate is closed from the start of a leader term until the first round of checks ends. Each probe has a 5 s timeout. At term start each replica counts as 3 failures, so the gate opens after the first round only when a replica passed (design decision). Only the leader probes; it starts the probes at each lease take. With `depot.http.enabled`, the gate holds all pools, also a pool with `depot.http: false` (design decision, ADR-036). | No new dispatch (FR-DEPOT-012) | Closed (ADR-009) |
| No gate: `depot-kv` down | 2 failed `INFO` reads in a row, each 30 s (initial). One good `INFO` read ends the state. | Jobs start without `RENOVATE_REDIS_URL`; tenant cap times 0.5, at least 1; no ACL reconcile (Section 6.3) | Open (r2 §7.6) |
| `depot-kv-cold` | Section above | 1 job for each domain, only in the passes of pools with `depot-kv` | — |
| `rate-hold` | `org.rate_hold_until` in the future | No new jobs of the organization | — |
| `content-limit` | Table above | No new jobs of the organization | — |

Sources: ADR-004; ADR-006; ADR-009; ADR-010; ADR-013; ADR-021; ADR-027; ADR-036; owner-decisions.md (Q16); EE-013; U-51; r2 §0, §2.2, §2.3, §2.5, §4, §7.3, §7.6, §7.7, §8.5; P1 §6.5; P2 §3, §6.5; renovate-ce-ee/docs/configuration-options.md:L454-L499; OA:L3029-L3058; Renovate spec Sections 5.8, 10.2; `renovate/docs/usage/configuration-options.md:L2418-L2419`, `:L2538-L2543`; `renovate/lib/config/options/index.ts:L3382-L3390`; `renovate/lib/config/validation-helpers/utils.ts:L36-L62`; `renovate/lib/util/http/rate-limits.ts:L7-L121`; `renovate/lib/util/host-rules.ts:L673-L685`; `renovate/lib/util/http/github.ts:L153-L198`; `renovate/lib/workers/repository/error.ts:L179-L183`; `renovate/lib/workers/repository/index.ts:L229-L239`; `renovate/lib/constants/error-messages.ts:L16`; `renovate/lib/modules/platform/github/index.ts:L1613`, `:L1869-L1872`, `:L2061-L2064`; `prototype:internal/ghapp/ghapp.go:L233-L250`; https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api, https://guides.rubygems.org/rubygems-org-rate-limits/ (accessed 2026-11-28); `rust-lang/crates.io:svelte/src/routes/data-access/+page.svelte:L112` (accessed 2026-11-28).

## 6.8 Configuration that each job gets

The controller writes the depot part of the job Secret (I-01). [Section 5.4](05-execution.md) gives the full fixed keys (C.6).

### The `env` file

These lines are on the allowlist of I-01:

```text
RENOVATE_REDIS_URL=rediss://plb-job-<jobId>:<password>@depot-kv.plumbline.svc:6379
URL_REPLACE_0_FROM=https://github.com/
URL_REPLACE_0_TO=https://depot-http.plumbline.svc:8443/m/github.com/
URL_REPLACE_1_FROM=https://containerbase.github.io/
URL_REPLACE_1_TO=https://depot-http.plumbline.svc:8443/m/containerbase.github.io/
URL_REPLACE_2_FROM=https://nodejs.org/
URL_REPLACE_2_TO=https://depot-http.plumbline.svc:8443/m/nodejs.org/
OSV_OFFLINE_DATABASE_URL=https://depot-http.plumbline.svc:8443/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip
LOG_FILE_LEVEL=debug
```

The lines have these reasons:

- `redisUrl` selects the Redis back end (`renovate/lib/config/options/index.ts:L733-L739`; `backend.ts:L17-L41`). The URL form `rediss://` uses TLS (Renovate spec Section 5.7). The controller leaves out the line when the pool sets `depot.kv: off`, or when the `depot-kv` health check fails (Section 6.7).
- Renovate copies `URL_REPLACE_<n>_FROM` and `_TO` to child processes (`renovate/lib/util/exec/env.ts:L70-L75`). Containerbase rewrites URL prefixes with them. It applies the pairs in numerical order, each to the result of the pairs before. It warns on a `FROM` value without `http://` or `https://` (`containerbase/base:docs/custom-registries.md:L9-L14`, accessed 2026-11-28; r2 §6.d). The controller adds one pair for each allowlist entry with `replace: true`, in the order of the list. No `TO` value of the list starts with a `FROM` value of a later pair. Thus the order of the pairs has no effect.
- The `osv-offline` package reads `OSV_OFFLINE_DATABASE_URL` and downloads from an internal mirror (`renovate/docs/usage/configuration-options.md:L3224`). Plumbline uses the zip format until a test answers r2 §10 Q4. The `remediate` scan of `plumbline-api` does not use this file. It reads the OSV export of each ecosystem through the mirror (Section 6.6; ADR-021). Renovate sets the database directory to `<cacheDir>/osv-offline` if `OSV_OFFLINE_ROOT_DIR` has no value (`renovate/lib/workers/repository/process/vulnerabilities.ts:L60-L75`). The `cacheDir` of a job is new in each VM. Thus each job downloads the database one time (TC-15).
- The statistics lines of Section 6.10 and the line `PR created` are at debug level (`renovate/lib/util/stats.ts:L280`, `:L419`, `:L557`, `:L676`). Thus the log file of record must be at `debug` (ADR-023).

### The `config.json` keys

```json
{
  "redisPrefix": "plb:coderpunch:",
  "cachePrivatePackages": true,
  "cacheHardTtlMinutes": 10080,
  "repositoryCache": "enabled",
  "repositoryCacheType": "local",
  "binarySource": "install",
  "internalHostAccess": "block",
  "mergeConfidenceEndpoint": "https://depot-http.plumbline.svc:8443/mc/",
  "hostRules": [
    { "matchHost": "depot-http.plumbline.svc" },
    { "matchHost": "api.github.com", "concurrentRequestLimit": 16 },
    { "matchHost": "rubygems.org", "maxRequestsPerSecond": 1 },
    { "matchHost": "https://crates.io/api/", "maxRequestsPerSecond": 1 },
    {
      "hostType": "merge-confidence",
      "matchHost": "https://depot-http.plumbline.svc:8443/mc/",
      "token": "plumbline-mc-placeholder"
    }
  ]
}
```

| Key | Value | Reason |
| --- | --- | --- |
| `redisPrefix` | `plb:<domainId>:` | Rule I1 (`options/index.ts:L741-L744`) |
| `cachePrivatePackages` | `true` | Rule I5; GHCR tag lists need it (TC-08) (`options/index.ts:L4027-L4032`) |
| `cacheHardTtlMinutes` | `10080` | Renovate default; written to fix the value (C.6) |
| `repositoryCache`, `repositoryCacheType` | `enabled`, `local` | L3 (Section 6.2); EE-233 |
| `binarySource` | `install` | Exact tool versions through Containerbase and L2 (r2 §6.d) |
| `internalHostAccess` | `block` | ADR-010. The option is global-only and experimental; its default is `warn` (`renovate/lib/config/options/index.ts:L184-L193`). The host rule for `depot-http.plumbline.svc` is the administrator grant for that internal host: "Hosts without one only need naming" (`renovate/docs/usage/self-hosted-configuration.md:L1105-L1135`; Renovate spec Section 5.8). |
| Rate host rules | Section 6.7 | Fleet budgets |
| `mergeConfidenceEndpoint` and the `merge-confidence` host rule | Only if Merge Confidence is on for the tenant and the pool | Section 6.12 |

The example shows a tenant with Merge Confidence on. For coderpunch, Merge Confidence is off (OD-4). Thus the controller leaves out `mergeConfidenceEndpoint` and the `merge-confidence` host rule.

`cacheDir` stays at its default `/tmp/renovate/cache` on the ext4 work disk (Renovate spec Section 5.2; r3 §5.2). The job image has no CA of a deployment. The controller writes the internal CA into each job Secret as the key `ca.crt`. Before its first connection, the wrapper builds the CA bundle from it and exports `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and `REQUESTS_CA_BUNDLE` (run-time CA of [Section 5.3](05-execution.md), ADR-027). Thus the `env` file does not carry them. The CLI trusts `depot-kv` and the `/mc/` path through this CA. The Containerbase tool installs and the `osv-offline` download trust `depot-http` through it.

Not set in Phase 1: `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `registryUrls` mirrors, `npm_config_registry`, `PIP_INDEX_URL` (r2 §8.8). A pool can still set `PIP_INDEX_URL` for a private index (EE-231, Section 5.4).

### Wrapper checks for the depot

Before it starts Renovate, the wrapper does these checks:

1. Open a TLS connection to `depot-kv.plumbline.svc:6379`, send the `AUTH` of the job user and one `PING`, and read both answers, all in 2 s (initial).
2. If the answers are not exactly `+OK` and `+PONG`, do not export `RENOVATE_REDIS_URL`. Log one line `plumbline: depot-kv not reachable, file cache in use`.
3. Restore the repository cache (Section 6.2).

Step 2 makes the job fail open, also if Renovate waits for ever in `await client.connect()` (`redis.ts:L101`). Test V2 records the behavior of Renovate without step 2.

A TCP connection alone does not show that Valkey serves the job. With `maxclients` connections in use, Valkey takes the TCP connection, answers with an error and closes it. The client of Renovate then connects again for ever (`redis.ts:L59-L65`), and the run does not start (measured with Renovate 45.3.2 and Valkey 9.0.8). The same applies to a password that Valkey refuses and to a certificate of another CA. Thus the wrapper does the full login. (Design decision, ADR-040.)

### Outbound proxy (EE-012)

EE has `MEND_RNV_DISABLE_GLOBAL_AGENT` and `MEND_RNV_ENABLE_HTTP2` (both default `false`) for the Server and the Worker (renovate-ce-ee/docs/configuration-options.md:L449-L451, L535-L536). The EE documentation names `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` only for Remediate: it "uses the native environment proxy settings" (renovate-ce-ee/docs/remediate.md:L23). Plumbline maps the row as follows:

| EE item | Plumbline |
| --- | --- |
| Proxy for the Server | Each role reads `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` through the Go function `http.ProxyFromEnvironment`. (Design decision.) The upstream client of `depot-http` is the exception: it ignores these variables (Section 6.6, ADR-036). |
| Proxy for the Worker | A pool can set `outboundProxy` with `httpProxy`, `httpsProxy` and `noProxy`. The controller writes `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` into the `env` file. It adds `.svc` and `.cluster.local` to `NO_PROXY`. It adds `RENOVATE_X_YARN_PROXY=1`, because Yarn 2 and later need it (r2 §6.b). |
| `MEND_RNV_DISABLE_GLOBAL_AGENT` | No Plumbline name. The Go roles have no global agent. Renovate starts `global-agent` only if `HTTP_PROXY` or `HTTPS_PROXY` has a value (`renovate/lib/proxy.ts:L37-L40`; r2 §6.b). Thus a pool without `outboundProxy` has no global agent. |
| `MEND_RNV_ENABLE_HTTP2` | A pool host rule `enableHttp2: true` (`renovate/lib/config/options/index.ts:L3362-L3370`). `enableHttp2` has no effect with a proxy (`renovate/lib/util/http/host-rules.ts:L254-L256`; Renovate spec Section 5.8). |

The proxy address needs an egress rule in the job network policy ([Section 5.7](05-execution.md)). The I-01 allowlist must add `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` for this option. The coderpunch values set no outbound proxy.

### Settings that produce this configuration

[Section 9.2](09-configuration.md) gives the schema of the YAML file. These are the depot keys and their defaults:

```yaml
depot:
  kv:
    enabled: true
    address: depot-kv.plumbline.svc:6379
    adminUser: plumbline-admin
    adminPasswordFile: /etc/plumbline/secrets/depot-kv/admin-password   # controller only
    # jobCommands: default is the list of the release (test V1, Section 6.3)
    infoInterval: 30s            # initial; INFO read and ACL reconcile
    downTenantCapFactor: 0.5     # initial
    coldStart:
      enabled: true
      maxWait: 15m               # initial
  http:
    enabled: true
    url: https://depot-http.plumbline.svc:8443
    adminUrl: https://depot-http.plumbline.svc:8445
    replicaService: depot-http-headless   # headless Service of the replicas (Section 6.6)
    adminTokenFile: /etc/plumbline/secrets/depot-http/admin-token     # plumbline-api and depot-http
    mirrorPort: 8443
    adminPort: 8445
    tlsCertFile: /etc/plumbline/tls/depot-http/tls.crt
    tlsKeyFile: /etc/plumbline/tls/depot-http/tls.key
    cacheDir: /var/cache/depot-http   # the Longhorn volume of each replica
    cacheMaxBytes: 16Gi          # initial
    maxObjectBytes: 1Gi          # initial
    maxQueueWait: 30s            # initial
    redirectMaxHops: 5           # initial
    upstreamConnectTimeout: 10s  # initial
    upstreamHeaderTimeout: 30s   # initial
    upstreamIdleTimeout: 60s     # initial
    defaultBudget: {concurrency: 16}
    # hosts: the default is the list of the release (Section 6.6):
    #   github.com, containerbase.github.io, nodejs.org and the OSV export host
    forwardProxy:
      enabled: false             # Phase 2 (Section 6.11)
  state:
    enabled: true
    maxBytes: 32Mi               # initial
    restoreTimeout: 30s          # initial
    uploadAttempts: 3            # initial
  mergeConfidence:               # Section 6.12 gives the other keys
    enabled: false
rateLimits:
  github:
    monitoringEnabled: true
    holdEnabled: true
    lowPercent: 10
    staleAfter: 10m
    secondaryHold: 5m            # initial
    measurePerJob: false         # true only in the measurement plan (Section 6.10) and the move window of MT-13 (Section 12.9.4)
    contentCreation:
      perMinute: 80
      perHour: 500
      slowDownAt: 0.8            # initial
  hostBudgets:
    - {matchHost: api.github.com, option: concurrentRequestLimit, budget: 50, scope: installation}
    - {matchHost: rubygems.org, option: maxRequestsPerSecond, budget: 8, scope: egress}
    - {matchHost: "https://crates.io/api/", option: maxRequestsPerSecond, budget: 1, scope: egress}
pools:
  - name: default
    depot:
      kv: rw                     # rw, ro or off
      http: true
      state: true
      mergeConfidence: false
    # outboundProxy: {httpProxy: ..., httpsProxy: ..., noProxy: ...}   # optional (EE-012)
```

The depot switches of a pool have these meanings:

| Key | Values | Effect |
| --- | --- | --- |
| `depot.kv` | `rw`, `ro`, `off` | Access to `depot-kv` (Section 6.3). A pool that allows commands cannot use `rw`. |
| `depot.http` | `true`, `false` | With `false`, the controller writes no `URL_REPLACE_*` lines and no `OSV_OFFLINE_DATABASE_URL`. The job downloads tools and the OSV database direct. |
| `depot.state` | `true`, `false` | With `false`, the wrapper does not restore or upload the repository cache. |
| `depot.mergeConfidence` | `true`, `false` | Pool switch of Section 6.12 |

The environment names follow the rule "`MEND_RNV_<SUFFIX>` becomes `PLUMBLINE_<SUFFIX>`" (ADR-016), for example `PLUMBLINE_GITHUB_RATE_LIMIT_LOW_PERCENT`. [Section 9.2](09-configuration.md) gives the environment name of each key. [Section 9.4](09-configuration.md) gives the map of the Mend names.

Sources: ADR-007; ADR-009; ADR-010; ADR-016; ADR-021; ADR-023; ADR-027; ADR-036; I-01; C.6; EE-012; EE-231; r2 §6.b, §6.d, §7.6, §8.8, §10 Q4; P1 §6.6; P2 §6.6; P3 §6.6; r3 §5.2; Renovate spec Sections 5.2, 5.7, 5.8; renovate-ce-ee/docs/configuration-options.md:L449-L451, L535-L536; renovate-ce-ee/docs/remediate.md:L23; `renovate/lib/config/options/index.ts:L733-L744`, `:L3362-L3370`, `:L4027-L4032`; `renovate/lib/proxy.ts:L37-L40`; `renovate/lib/util/http/host-rules.ts:L254-L256`; `renovate/lib/util/exec/env.ts:L70-L75`; `containerbase/base:docs/custom-registries.md:L9-L14` (accessed 2026-11-28); `renovate/docs/usage/configuration-options.md:L3224`; `renovate/lib/workers/repository/process/vulnerabilities.ts:L60-L75`; `renovate/lib/util/stats.ts:L280`, `:L419`, `:L557`, `:L676`; `renovate/lib/util/cache/package/impl/redis.ts:L101`.

## 6.9 Failure behavior

| Failure | Detection | Behavior | Effect on jobs | Alert |
| --- | --- | --- | --- | --- |
| `depot-kv` down at dispatch | 2 failed `INFO` reads in a row | Fail open: no `RENOVATE_REDIS_URL`; tenant cap times 0.5 (at least 1) | Cold file cache in the VM; more upstream requests | `PlumblineDepotKvDown` |
| `depot-kv` down or full of connections at job start | Wrapper check with login and `PING` (Section 6.8) | The wrapper removes `RENOVATE_REDIS_URL` | As above, for this job. A CLI that loses its place between the check and its own connection waits until it gets a connection or the job reaches its time limit. | — |
| `depot-kv` stops during a run | Renovate read and write errors | A read error is a miss. A write error is one warning (`base.ts:L14-L20`, `:L75-L77`). The client connects again each `min(retries*100, 3000)` ms (`redis.ts:L59-L65`). | The job continues without cache | `PlumblineDepotKvDown` |
| `depot-kv` restart | New `run_id` | The controller creates the users of active jobs again. It reads each password from the job Secret and sends only its SHA-256 hash (Section 6.3). Then the cold-L1 rule applies. | Short slow start | — |
| `depot-kv` memory full | `evicted_keys` grows | `allkeys-lru` deletes old keys | Lower hit ratio | `PlumblineDepotKvEvictions` |
| A job floods `depot-kv` | `evicted_clients` or `rejected_connections` grows | Valkey closes the connections with the largest buffers and refuses connections above `maxclients` (Section 6.2). It does not stop. | Slower answers and a lower hit ratio. The CLI connects again after a closed connection. A new job without a free connection runs with the file cache. | `PlumblineDepotKvClientsClosed` |
| `ACL SETUSER` fails at dispatch | Error of the admin connection | Fail open: the job starts without `RENOVATE_REDIS_URL` (Section 6.3) | Cold file cache in the VM for this job | — (`plumbline_depot_kv_acl_operations_total{op="create",result="error"}`) |
| Read-only user writes | `NOPERM` | Renovate logs one warning | None | — |
| `depot-http` down | `/readyz` of all replicas fails 3 times in a row (Section 6.7) | Fail closed: no new dispatch (FR-DEPOT-012) | A job that runs can fail a tool install or the OSV download. The next schedule runs it again. | `PlumblineDepotHttpDown` |
| One `depot-http` replica down | Service endpoints; the probe of each replica of the expected set, also a replica without a DNS record | The other replica serves. The gate stays open. A purge or stats call of the extension API gets `502` `depot-partial` (Section 6.6). | The other replica can fetch an object again | — |
| `depot-http` disk full or write error | Write error | Serve without store (`bypass`) | None | — (dashboard: `plumbline_depot_http_cache_bytes`) |
| Upstream `5xx`, timeout or connection error | Upstream answer | Serve a stale entry inside `stale-if-error`, else `502` or `504` | Tool install or OSV download can fail | `PlumblineDepotUpstreamErrors` |
| Upstream `429` | Upstream answer | Pass it with `Retry-After`; do not store | Client retry | — (the result is not `error`, because `error` counts only `502` and `504`; `plumbline_depot_http_upstream_requests_total{code="429"}` shows it) |
| Redirect to a target outside the list | Redirect check | `502` `redirect-not-allowed` | Tool install fails | `PlumblineDepotUpstreamErrors` |
| Job API down, PostgreSQL up | Wrapper `GET` or `PUT` fails | Start without a restored file; the upload fails; the stored copy stays (r2 §7.6) | Cold repository cache; full pull request sync | API alerts ([Section 10.5](10-operations.md)) |
| PostgreSQL down | Controller | Dispatch stops (ADR-003). Jobs that run continue. Uploads fail; the stored copies stay. | No new jobs | Database alerts |
| Bad repository cache copy | Renovate ignores a payload with another fingerprint (Renovate spec Section 5.7) | Roll back to the previous copy (Section 6.2) | One cold run | — |
| Upload refused | `400`, `413`, `415` or `422` | The stored copies stay | Next run uses the old copy | — (metric `plumbline_ingest_total{kind="repo-cache"}`) |
| `GET /rate_limit` fails | HTTP error | Dispatch continues (`renovate-ce-ee/docs/configuration-options.md:L467`); the last snapshot stays | None | — |
| GitHub secondary limit in a job | `cli_result = 'rate-limit-exceeded'`, the `result` of the `Repository finished` line (Section 6.7) | Hold for 5 min (Section 6.7) | Jobs of the organization wait | `PlumblineRateHoldLong` |
| Mend API down or key refused | Upstream `5xx`, timeout or `403` | The proxy passes the status (Section 6.12) | The CLI stops the run (`aborting run`) | `PlumblineMergeConfidenceErrors` |
| Mend answers `401` | Upstream `401` | The proxy passes the status (Section 6.12) | Warning and `neutral` for each lookup: the CLI stops only for `403` (`renovate/lib/util/http/status.ts:L58-L60`; `renovate/lib/util/merge-confidence/index.ts:L290-L300`) | — (proxy log and `plumbline_mc_proxy_requests_total{code="401"}`) |
| Job cannot reach `depot-http` for `/mc/` | Connection error in the CLI | None | `ECONNREFUSED`: warning and `neutral`. `ETIMEDOUT`: the run stops. Not verified which error a job gets ([Section 7.8](07-api-reporting-events.md); `renovate/lib/util/merge-confidence/index.ts:L284-L300`). | `PlumblineDepotHttpDown` |

[Section 10.1](10-operations.md) gives the failure table of all components.

Sources: ADR-003; ADR-009; ADR-027; r2 §2.2, §7.6; P1 §6.7; P2 §6.7; P3 §6.7; Renovate spec Section 5.7; renovate-ce-ee/docs/configuration-options.md:L467; `renovate/lib/util/cache/package/impl/base.ts:L14-L20`, `:L75-L77`; `renovate/lib/util/cache/package/impl/redis.ts:L59-L65`, `:L101`.

## 6.10 Observability and the measurement plan

### Metrics

[Section 10.4](10-operations.md) is the catalogue of all metrics. The depot uses these metrics of the catalogue:

| Metric | Labels | Producer | Use in the depot |
| --- | --- | --- | --- |
| `plumbline_depot_http_requests_total` | `host`, `result` | `depot-http` | Client requests by result: `hit`, `miss`, `revalidated`, `stale`, `coalesced`, `bypass`, `negative`, `refused`, `error` |
| `plumbline_depot_http_bytes_total` | `host`, `result` | `depot-http` | Bytes to clients |
| `plumbline_depot_http_upstream_requests_total` | `host`, `code` | `depot-http` | Upstream requests; the L2 effect of the measurement plan |
| `plumbline_depot_http_upstream_duration_seconds`, `plumbline_depot_http_upstream_inflight` | `host` | `depot-http` | Upstream time and load |
| `plumbline_depot_http_budget_wait_seconds` | `host` | `depot-http` | Wait for a budget token (Section 6.6) |
| `plumbline_depot_http_cache_bytes`, `plumbline_depot_http_cache_limit_bytes`, `plumbline_depot_http_evictions_total` | — | `depot-http` | Store use and LRU deletions |
| `plumbline_depot_http_purges_total` | `scope` | `depot-http` | Admin deletions (`url`, `host`) |
| `plumbline_mc_proxy_requests_total`, `plumbline_mc_proxy_coalesced_total`, `plumbline_mc_proxy_upstream_duration_seconds` | Section 6.12 | `depot-http` | Merge Confidence proxy |
| `plumbline_depot_kv_up`, `plumbline_depot_kv_used_memory_bytes`, `plumbline_depot_kv_maxmemory_bytes`, `plumbline_depot_kv_evicted_keys_total` | — | Controller, from `INFO` | Health, memory and evictions of Valkey |
| `plumbline_depot_kv_evicted_clients_total`, `plumbline_depot_kv_rejected_connections_total` | — | Controller, from `INFO` | Connections that Valkey closed or refused at its limits (Section 6.2) |
| `plumbline_depot_kv_keyspace_hits_total`, `plumbline_depot_kv_keyspace_misses_total` | — | Controller, from `INFO` | L1 hit ratio |
| `plumbline_depot_kv_restarts_total`, `plumbline_depot_kv_acl_users`, `plumbline_depot_kv_acl_operations_total` | `op`, `result` (last one) | Controller | Cold-L1 rule and per-job users |
| `plumbline_repo_cache_requests_total` | `result` (`hit`, `miss`) | `plumbline-api` | L3 restores |
| `plumbline_ingest_total` | `kind`, `result` | `plumbline-api` | L3 uploads with `kind="repo-cache"` |
| `plumbline_job_upstream_requests_total` | `host` | `plumbline-api` ingest | Requests of the CLI for each host, from `HTTP statistics` |
| `plumbline_github_rate_remaining`, `plumbline_github_rate_limit`, `plumbline_github_rate_reset_timestamp_seconds` | `org`, `resource` | Controller | Last snapshot (EE-013) |
| `plumbline_rate_hold_active` | `org` | Controller | 1 during a hold |
| `plumbline_github_content_creations` | `org`, `window` | Controller | Content-creation sums |
| `plumbline_dispatch_held` | `gate` | Controller | Gates `depot-http`, `depot-kv-cold`, `rate-hold`, `content-limit` |

The catalogue of Section 10.4 also has these metrics for the depot:

| Metric | Type | Labels | Producer | Meaning |
| --- | --- | --- | --- | --- |
| `plumbline_job_http_revalidated_total` | Counter | `host` | `plumbline-api` ingest | `304` answers that the CLI reused, from `HTTP cache statistics` |
| `plumbline_job_datasource_cache_total` | Counter | `datasource`, `registry_host`, `action` | `plumbline-api` ingest | L1 actions `hit`, `miss`, `set`, `skip`, from `Datasource cache statistics` |
| `plumbline_host_rule_value` | Gauge | `host`, `option` | Controller | Last computed host-rule value (Section 6.7) |
| `plumbline_depot_http_requests_total` result `error` | Counter | `host`, `result` | `depot-http` | A client request that ended with `502` or `504` |

Rules for the labels:

- `host` is a lowercase DNS name. Each process keeps at most 100 distinct `host` values (initial). It counts other hosts as `other`.
- For `plumbline_host_rule_value`, the allowed `host` values are the hosts of `depot.http.hosts`, `api.github.com`, `github.com` and the host names of `rateLimits.hostBudgets`. Each other host is `other` ([Section 10.4](10-operations.md), ADR-036).
- `registry_host` is the host of the registry URL, not the full URL.
- The metrics carry no repository label. PostgreSQL keeps the request counts for each job (next section).

The controller reads Valkey `INFO` itself. Thus no Valkey exporter is necessary (Section 10.4).

### Statistics from each job

At the end of each repository, Renovate logs `Package cache statistics`, `Datasource cache statistics`, `HTTP statistics` and `HTTP cache statistics` at debug level (`renovate/lib/workers/repository/index.ts:L218-L222`). The ingest of `plumbline-api` reads these lines from the uploaded debug log. It treats the log as untrusted input (ADR-013).

| Log line | Fields that the ingest reads | Destination | Source |
| --- | --- | --- | --- |
| `HTTP statistics` | `hosts.<hostname>.count` | `job_result.http_requests` (`{"<host>": <count>}`) and `plumbline_job_upstream_requests_total` | `renovate/lib/util/stats.ts:L490-L558`. Renovate writes one data point for each request that `got` sends (`renovate/lib/util/http/got.ts:L64-L71`). Memory hits are not in the count. |
| `HTTP cache statistics` | `<origin>.<path>.hit` | `plumbline_job_http_revalidated_total` | `stats.ts:L658-L677`. `hit` counts a stored answer that Renovate reuses after a `304`; `miss` counts a new `200` that it stores (`renovate/lib/util/http/cache/abstract-http-cache-provider.ts:L88-L95`, `:L120-L134`). |
| `Datasource cache statistics` | `<datasource>.<registryUrl>.hit`, `miss`, `set`, `skip` | `plumbline_job_datasource_cache_total` | `stats.ts:L369-L424` |
| `PR created`, `Comment added`, `Issue created` | Count of lines | `job_result.content_created` | Section 6.7 |

The ingest has these limits (initial):

- At most 200 hosts for each job.
- Integers from 0 to 10000000.
- Host names of 253 characters or less that match a DNS pattern.

It drops all other fields. The columns `job_result.http_requests` (`jsonb`) and `job_result.content_created` (`integer`) are in [Section 3.2](03-data-model.md). [Section 7.6](07-api-reporting-events.md) gives the ingest rules of both columns.

Containerbase and `osv-offline` downloads do not use the HTTP layer of Renovate. Thus `HTTP statistics` does not count them. (Inference.) The `depot-http` metrics count them.

### Hit ratio for each host

| Layer | Ratio | Formula |
| --- | --- | --- |
| L2 | Hit ratio of `depot-http` for each upstream host | The rule `plumbline:depot_http_hit_ratio:rate1h` after this table |
| L1 | Hit ratio for each registry host | `hit / (hit + miss)` of `plumbline_job_datasource_cache_total` |
| L1 | Hit ratio of Valkey | `keyspace_hits / (keyspace_hits + keyspace_misses)` |
| L3 | Share of GitHub requests that reused a `304` | The rule `plumbline:job_github_revalidated_ratio:rate1h` after this table |

```yaml
groups:
  - name: plumbline-depot
    rules:
      - record: plumbline:depot_http_hit_ratio:rate1h
        expr: |
          sum by (host) (rate(plumbline_depot_http_requests_total{result=~"hit|revalidated|coalesced|negative|stale"}[1h]))
          /
          sum by (host) (rate(plumbline_depot_http_requests_total{result!~"bypass|refused"}[1h]))
      - record: plumbline:depot_kv_hit_ratio:rate1h
        expr: |
          rate(plumbline_depot_kv_keyspace_hits_total[1h])
          /
          (rate(plumbline_depot_kv_keyspace_hits_total[1h]) + rate(plumbline_depot_kv_keyspace_misses_total[1h]))
      - record: plumbline:job_datasource_cache_hit_ratio:rate1h
        expr: |
          sum by (registry_host) (rate(plumbline_job_datasource_cache_total{action="hit"}[1h]))
          /
          sum by (registry_host) (rate(plumbline_job_datasource_cache_total{action=~"hit|miss"}[1h]))
      - record: plumbline:job_github_revalidated_ratio:rate1h
        expr: |
          sum(rate(plumbline_job_http_revalidated_total{host="api.github.com"}[1h]))
          /
          sum(rate(plumbline_job_upstream_requests_total{host="api.github.com"}[1h]))
```

The group `plumbline-depot` is a group of the PrometheusRule `plumbline` ([Section 10.5](10-operations.md)). The rule `plumbline:job_github_revalidated_ratio:rate1h` is the L3 effect for the dashboard row "Depot" of [Section 10.9](10-operations.md). (Design decision, ADR-036.)

### Alerts of the depot

Section 10.5 gives the full alert list. The depot alerts are these (initial thresholds):

| Alert | Condition | In Section 10.5 |
| --- | --- | --- |
| `PlumblineDepotHttpDown` | No `depot-http` target is up for 5 min | Yes |
| `PlumblineDepotKvDown` | The controller cannot read Valkey `INFO` for 5 min | Yes |
| `PlumblineRateHoldLong` | The GitHub hold applies to an organization for 1 h | Yes |
| `PlumblineDispatchHeld` | A gate other than a capacity cap holds dispatch for 30 min | Yes |
| `PlumblineMergeConfidenceErrors` | The Mend API gave a `403` or a `5xx` through the proxy in the last 15 min | Yes |
| `PlumblineDepotKvEvictions` | `rate(plumbline_depot_kv_evicted_keys_total[1h]) > 0` for 1 h | Yes |
| `PlumblineDepotKvClientsClosed` | Valkey closed or refused more than 10 connections at its limits in 15 min | Yes |
| `PlumblineDepotUpstreamErrors` | More than 10 % `error` results for one host for 15 min | Yes |

### Measurement plan for the cold and warm request ratio

No source gives request counts, hit ratios or budgets for the coderpunch fleet. Not measured: all of them (r1 §5; r2 §9). This plan gives the numbers for the upstream politeness requirement (`NFR-RATE`, [Section 1.4](01-requirements.md)). [Section 13.2](13-testing-milestones.md) gives each measurement its test ID (MT-08). The plan runs in M2, in the dry-run stage of [Section 12.9.3](12-h3xinfra-deployment.md), before the moves. Thus no measurement run writes to a repository that Mend still serves.

The plan has three cycles. Each cycle runs the measured repositories one after the other, with one job at a time. The two measurement pools have `maxConcurrentJobs: 1` ([Section 12.10](12-h3xinfra-deployment.md)). The measured repositories are the 7 repositories of stage 2 of Section 12.9.2. The pilot repository `warren` moved in M1. It can join through a temporary assignment to the queue `dryrun`. Its normal runs then wait until the owner removes that assignment. (Design decision.)

| Cycle | Pool and queue | Depot state | Meaning |
| --- | --- | --- | --- |
| Z (no depot) | `measure-nodepot`, queue `dryrun-nodepot`: `dryRun: full` and `depot: {kv: off, http: false, state: false}` | No depot | Each job starts cold, as a Kata job without a depot |
| A (cold depot) | `measure`, queue `dryrun`: `dryRun: full` | Delete the L1 prefix and the L2 stores one time before the cycle | The first job is fully cold. Later jobs share L1 with the earlier jobs. |
| B (warm depot) | `measure`, queue `dryrun` | Start 60 min after the start of cycle A | The steady state of the hourly COLD schedule (ADR-021) |

All runs of the cycles are dry runs. With `dryRun: full`, the CLI logs messages "instead of creating/updating/deleting branches and PRs" (`renovate/lib/config/options/index.ts:L707-L714`). Test SP-17 checks that a dry run makes no write (Section 13.2).

A dry run does not save the repository cache (Section 6.2). Thus L3 has no effect in the three cycles, and each run does the full pull request sync. The cycles measure L1 and L2 only. The effect of L3 needs normal runs of a moved repository. Compare the first normal run after the move (no stored cache) with the next normal run (stored cache). The moves of Section 12.9.4 give these runs. (Design decision.)

Steps:

1. Pin one CLI version for all cycles (ADR-007).
2. Set `rateLimits.github.measurePerJob: true`. The controller then takes a `GET /rate_limit` snapshot just before the Pod create and just after the Pod end. It logs one JSON line with the message `rate-limit delta`, the base fields `job_id` and `org` of [Section 10.6](10-operations.md), and `coreUsed` and `graphqlUsed`. If `reset` of `core` or `graphql` changed during the job, the line has neither value. The controller does not store the snapshot before the Pod create. Thus, after a leader change, the line of a job that started before the change has no values. Loki keeps the lines (Q17 default). A job attempt without a Pod gets no line. (Design decision, ADR-036.)
3. Record the Docker Hub `ratelimit-remaining` with a `HEAD` manifest request before and after each cycle. Docker documents: "Using GET emulates a real pull and counts towards the limit. Using HEAD won't." (https://docs.docker.com/docker-hub/usage/pulls/, accessed 2026-11-28; r2 §4, §7.5).
4. For cycle Z, change the assignments of the measured repositories to `dryrun-nodepot` (Section 12.9.3, step 5).
5. Enqueue one `api-request` job for each measured repository.
6. Wait until the jobs of the cycle end.
7. Delete the L1 prefix `plb:coderpunch:` (`POST /plumbline/v1/depot/kv/purge`) and the L2 stores of both replicas (`POST /plumbline/v1/depot/purge` for each host) ([Section 7.4](07-api-reporting-events.md)).

   NOTE: These keys and files are cache data. Renovate builds them again in the next runs (ADR-003). All repositories of the domain share the L1 prefix. Thus the next normal runs of the moved repositories also start cold.
8. Change the assignments back to `dryrun`. Run cycle A. Note the start time.
9. After cycle A, record `plumbline_depot_kv_used_memory_bytes` and the key count of each namespace. Run `plumbline depot kv-keys --domain <domainId>` in the controller Pod, for example with `kubectl exec`. The command uses the admin connection of the controller, and prints one JSON object with the count of each namespace. It reads no value. It reads the key names with a script and the pages of Section 6.5. The script returns the first 256 bytes and a hash of each name. The command keeps at most 2,000,000 hashes at a time (initial), so that it counts each key one time. With more keys, it reads the names again and counts another part of them each time. It is a second process in the container of the controller. Thus it starts the garbage collection at 20 percent (initial), and it needs less than 40 MiB of its own memory. (Design decision, ADR-036, ADR-040.)

   The split rule is: remove the prefix `plb:<domainId>:`. Compare the rest with the namespace list of the pinned CLI (`renovate/lib/util/cache/package/namespaces.ts`). The server embeds a generated extract of this list (`packageCacheNamespaces` and `cacheTtlOverrideNamespaces`, file `internal/depot/kvadmin/namespaces-extract.json`). The command prints `{"domain": ..., "total": ..., "namespaces": {...}}`. `tools/renovate-schema` makes it from the pinned job base image, and CI makes it again and fails on a difference, as for the other extracts of [Section 5.3](05-execution.md). The namespace is the longest list entry `<n>` for which the rest starts with `<n>-`. A key without such an entry counts as `other`. (Design decision: a namespace and a key can both contain `-`, thus a split at the first `-` is wrong.)
10. 60 min after the start of cycle A, run cycle B.
11. Record `used_memory` and the key counts again.
12. Compute the tables below. Give them to the owner.

Requests for each host and cycle:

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

The ratios are these. `Z(r, h)` and `B(r, h)` are the requests of repository `r` to host `h` in cycles Z and B:

| Ratio | Formula | Use |
| --- | --- | --- |
| Request ratio for each host | `ρ(h) = Σr B(r, h) / Σr Z(r, h)` | Main result for owner request 1 |
| Total request ratio | `ρ = Σr Σh B(r, h) / Σr Σh Z(r, h)` | One number for the fleet |
| GitHub core budget ratio | Sum of `coreUsed` in cycle B divided by the sum in cycle Z | Effect of L1 on the primary limit. L3 has no effect in a dry run. |
| GitHub GraphQL budget ratio | Same with `graphqlUsed` | Effect of L1 on TC-05 and TC-06 |
| Effect of L3 | For one moved repository: the `304` answers of `api.github.com` in its second normal run (`HTTP cache statistics`) divided by the requests of `api.github.com` in that run. Also `coreUsed` of the second normal run divided by `coreUsed` of the first one. | `304` answers that do not count (r2 §4). Not part of the three cycles. |
| L2 effect | Upstream requests of `depot-http` divided by its client requests, cycle B | TC-15, TC-16 |
| Docker Hub pulls | Difference of `ratelimit-remaining` for each cycle | Q8: a Docker Hub credential only after a measured `429` |

The target is G7 of P1 §8.3. Each repository needs fewer upstream requests in cycle B than in the cycle without a depot. The acceptance value of the total request ratio `ρ` is initial 0.5: the warm runs make at most half of the upstream requests of the cold runs (ADR-031). The owner tunes the value after MT-08 (design.md E.1). [Section 13.3](13-testing-milestones.md) records the value.

Two more measurements tune the caps (r2 §9):

- **Safe K.** Raise the tenant cap step by step from 1 to 6 during normal schedules. Watch for `rate-limit-exceeded` results and `Retry-After` lines. Q16 tunes the caps after tests T8 and T9 and this step.
- **Job time.** Compare the job time of cycle Z and cycle B. Test T11 measures the `install-tool` time through the depot.

Sources: ADR-007; ADR-013; ADR-021; ADR-023; ADR-031; ADR-036; `renovate/lib/util/cache/package/namespaces.ts`; owner-decisions.md (Q8, Q16); reconcile.md (measurement runs before the cut-over are dry runs); r1 §5; r2 §4, §7.5, §9; r3 §7; P1 §6.8, §8.3; P2 §6.8; P3 §6.8; design.md E.1; Section 12.9.3; MT-08; `renovate/lib/config/options/index.ts:L707-L714`; `renovate/lib/util/cache/repository/index.ts:L23-L29`; `renovate/lib/workers/repository/index.ts:L218-L222`; `renovate/lib/util/stats.ts:L369-L424`, `:L490-L558`, `:L658-L677`; `renovate/lib/util/http/got.ts:L64-L71`; `renovate/lib/util/http/cache/abstract-http-cache-provider.ts:L88-L95`, `:L120-L134`.

## 6.11 Limits, Phase 1b and Phase 2

### What the depot cannot do

- Cache platform writes (TC-02), GitHub GraphQL `POST`, or REST reads without a stored ETag (r2 §8.9).
- Cache Git clone, fetch and push (TC-03), or the `git ls-remote` traffic of TC-04. L1 shares only the result of TC-04.
- Share credentialed answers outside L1: private registries, GHCR with a token, Docker Hub with an account (r2 §8.9).
- Cache registry tokens (TC-07). They are short-lived and bound to a credential.
- Share Merge Confidence results across tokens (TC-14). Plumbline uses one placeholder token, thus all jobs of a domain share the L1 entries.
- Show a release before upstream has it. TTLs add delay (Section 6.5).
- Give more GitHub budget than the installation has. The depot lowers the use (L1, L3) and bounds the load (Section 6.7).
- Merge concurrent misses across jobs in L1, or across the two `depot-http` replicas.
- Delete one package from L1. Only a prefix deletion exists.
- Cache the package downloads of artifact commands in Phase 1 (TC-17), except the Terraform hashes in L1.
- Govern the traffic of other cluster workloads on the same egress address, for example the ARC runners (r2 §4).
- Detect changed data under the same URL without validators before the TTL ends (r2 §8.9). An example is a moved Git tag in a release download path.

### Phase 1b: Go module mirror

Phase 1b adds a Go module mirror for child `go` commands after a test (ADR-009; r2 §8.8):

- The pool configuration sets `customEnvVariables: {"GOPROXY": "https://depot-http.plumbline.svc:8443/m/proxy.golang.org,direct"}`. `customEnvVariables` is an option that grants execution. Thus only pool configuration can set it (ADR-016).
- The allowlist adds `proxy.golang.org` with these rules: `/**/@v/*.zip`, `/**/@v/*.mod` and `/**/@v/*.info` in the class `immutable`; `/**/@v/list` and `/**/@latest` in the class `index`.
- Renovate lookups keep the default `GOPROXY`. Thus `isPublicGoPackage()` does not change (Inference of r2 §8.8).
- `go.sum` holds hashes, not URLs. Thus the mirror changes no committed file (Inference of r2 §6.c).
- The test answers r2 §10 Q3: which value wins, `customEnvVariables` or the `extraEnv` of the `gomod` manager. It also checks the path of the Go checksum database. `warren` is the repository of coderpunch with `gomod` (Renovate spec Section 10.2).

### Phase 2: forward proxy

Phase 2 is off by default (`depot.http.forwardProxy.enabled: false`). Plumbline builds it only if the measurement of Section 6.10 shows a need (r2 §8.8). The rules come from r2 §6.b:

- Intercept TLS only for an allowlist of anonymous public package hosts.
- Splice (do not decrypt) `api.github.com`, `github.com`, `uploads.github.com`, all registries that receive credentials, and every host that is not on the list.
- Never store an answer to a request with `Authorization`, `Cookie` or `Private-Token`.
- Use the class `metadata` of Section 6.5.
- Set `HTTPS_PROXY` and `HTTP_PROXY` to the proxy port, and `NO_PROXY` to the cluster suffixes and `depot-kv`. Set `RENOVATE_X_YARN_PROXY=1`.
- Test the CA settings of each tool. Record the results in a matrix.

### Optional prefetch

The package index (EE-156) shows the tool versions that the fleet uses. `depot-http` can prefetch these Containerbase files after an index change. This is beyond parity, and optional after the M2 measurement (P2 §7.7.3). L1 keys are internal to Renovate. Thus `depot-http` cannot prefetch L1 entries (r2 §7.4).

### Rejected options

| Option | Reason | Source |
| --- | --- | --- |
| Mirrors for each ecosystem through `registryUrls` | Lockfile and package identity changes; changed privacy decisions | r2 §6.c; ADR-009 |
| Keys for each credential in L2 | A private cache for one credential; L1 already shares credentialed lookups inside a domain | r2 §6.b |
| nginx as `depot-http` | No test showed redirect support; hit metrics only through LogQL | J §4.3; ADR-009 |
| No writable L1 | Each job starts cold, which fails owner request 1 | ADR-009 |
| Static ACL users for each tenant | A stolen password lives longer | ADR-009 |

Sources: ADR-009; ADR-016; EE-156; r2 §4, §6.b, §6.c, §7.4, §8.8, §8.9, §8.10, §10; P2 §7.7.3; J §4.3; Renovate spec Section 10.2.

## 6.12 Merge Confidence pass-through proxy

### Decision

On 2026-11-28, the owner decided: Merge Confidence passes through to the Mend Merge Confidence API with the owner's own Mend key. Plumbline has no substitute algorithm (OD-4; ADR-024). These rules apply:

- The Mend key must not enter a job VM (OD-4).
- `depot-http` holds the key. It forwards only the two read paths of the CLI.
- The jobs get `mergeConfidenceEndpoint` = the proxy URL and a placeholder token that is not secret.
- The proxy merges identical concurrent requests (single flight).
- The proxy stores no answers by default, because nobody checked the terms of Mend for storage (OD-4).
- Merge Confidence is off for coderpunch until the owner adds a Mend key (OD-4).

[Section 7.8](07-api-reporting-events.md) owns the EE rows EE-223 to EE-227 and the U-items U-36 and U-50. This section specifies the proxy.

### CLI facts

| Fact | Source |
| --- | --- |
| The CLI finds the token in a host rule with `hostType: merge-confidence` that matches the base URL. | `renovate/lib/util/merge-confidence/index.ts:L271-L276` |
| Without a token, the CLI sends no request and gives no level. | `index.ts:L111-L113`, `:L233-L236` |
| At start, the CLI sends `GET <base>api/mc/availability` one time for each process. | `index.ts:L238-L243`; `renovate/lib/workers/global/initialize.ts:L138` |
| For a `major`, `minor` or `patch` update of a datasource in the list, the CLI sends `GET <base>api/mc/json/<datasource>/<package>/<current>/<new>`. In the package name, `/` becomes `%2f` and `:` becomes `%3A`. | `index.ts:L119-L133`, `:L169-L179` |
| `pin` and `pinDigest` get `high`; `digest`, `bump`, lock file updates, `rollback` and `replacement` get `neutral`, with no request. | `index.ts:L74-L87` |
| The CLI sends the token as `Authorization: Bearer <token>`. This is the default branch for a host type without `authType`. | `renovate/lib/util/http/auth.ts:L26-L69` |
| The answer is JSON with a string `confidence`. The levels are `low`, `neutral`, `high` and `very high`. Another string gives `neutral`. | `renovate/lib/util/merge-confidence/schema.ts:L3-L5`; `common.ts:L1-L6`; `index.ts:L207-L209` |
| The CLI stores each level in the package cache: namespace `merge-confidence`, key from the SHA-256 of the token and the URL, 60 min. | `index.ts:L180-L214` |
| A timeout, a connection reset, a `403` or a `5xx` stops the run (`aborting run`). Other errors give a warning and `neutral`. | `index.ts:L284-L300` |
| The default base URL is `https://developer.mend.io/`. The CLI adds a `/` at the end. | `index.ts:L252-L269` |
| `mergeConfidenceEndpoint` is global-only. `mergeConfidenceDatasources` allows only `go`, `maven`, `npm`, `nuget`, `packagist`, `pypi` and `rubygems`. | `renovate/lib/config/options/index.ts:L163-L182`; `renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11` |
| The default request timeout is 60000 ms. | `renovate/lib/util/http/http.ts:L234` |

### Paths

The CLI joins the base URL and the path with `url-join` 5.2.0 (`renovate/lib/util/url.ts:L10`, `:L18-L23`; `renovate/package.json:L266`). `url-join` removes only the slashes between the parts and joins them with one `/`. It keeps the path of the first part (`url-join` 5.2.0 `lib/url-join.js`, npm tarball, read 2026-11-28). With the base `https://depot-http.plumbline.svc:8443/mc/`, the CLI thus calls `https://depot-http.plumbline.svc:8443/mc/api/mc/...`. Test SP-10 checks the real request of each pinned CLI.

| Request of the job | Upstream request | Rule |
| --- | --- | --- |
| `GET /mc/api/mc/availability` | `GET <upstream>api/mc/availability` | No query, no body |
| `GET /mc/api/mc/json/<ds>/<pkg>/<from>/<to>` | `GET <upstream>api/mc/json/<ds>/<pkg>/<from>/<to>` | Exactly 4 segments after `json/`. `<ds>` is in `depot.mergeConfidence.datasources`. Each segment has at most 512 bytes (initial). |
| Any other path under `/mc/` | None | `404` |
| A method other than `GET` | None | `405` |
| Any `/mc/` path while the proxy is off | None | `404` |

Refusal rules (design decision, ADR-039):

- While the proxy is on, the method check comes first for each `/mc/` path, also for `HEAD`: `405` with `{"error":"method-not-allowed"}` and `Allow: GET`. A path refusal then gets `404` with the plain body `404 page not found`. While the proxy is off, each `/mc/` path gets the plain `404` of Section 6.6.
- These paths get `404`: a request with a query string, an empty segment, a final `/`, the exact path `/mc`, and a segment above 512 escaped bytes. The compare of `<ds>` is exact and case-sensitive on the escaped bytes.
- A segment that is `.` or `..` after the decode of the escapes of unreserved characters, compared without case (`%2e`, `%2E`, `.%2e`, `%2e.` and the other forms), gets `404`. A segment with a raw control character, a backslash or its escape `%5c` also gets `404`. The HTTP server of the listener can refuse a raw control character in the request target with `400` before the proxy reads the path; either way no request goes to Mend. Thus Mend cannot normalize a forwarded path to another API path with the owner's key.
- The proxy serves only a request target in origin form (the request URI starts with `/`).
- A path that the HTTP client of the proxy would write in another form gets `404`, so the proxy never forwards a changed path. (Design decision, ADR-039.)

`<upstream>` is `depot.mergeConfidence.upstream`, default `https://developer.mend.io/` (the CLI default).

The proxy must build the upstream path from the escaped path of the request (Go `URL.EscapedPath()`). It must not use the decoded path. A decoded `%2f` becomes `/` and changes the segment count. (Inference.)

### Authentication swap

- The proxy drops all request headers of the job, also the placeholder `Authorization`.
- It sends only `Authorization: Bearer <Mend key>`, `Accept: application/json` and `User-Agent: plumbline/<version>` (ADR-019). The CLI sends the same `Bearer` form when it calls Mend direct (`auth.ts:L66-L67`). The client turns off the automatic compression of Go, so no `Accept-Encoding` header goes to Mend: the upstream request has only these three headers and `Host`. (Design decision, ADR-039.)
- The client verifies the certificate of Mend with the client HTTPS options of the role ([Section 11.8](11-security.md)): the system roots plus the configured `ca`. Thus a stub server with a certificate of the internal CA serves test ET-14. (Design decision, ADR-039.)
- The client follows no redirect. A `3xx` answer gives `502` `upstream-error`, because a passed `Location` could send the CLI to Mend direct. (Design decision, ADR-039.)
- The client dials through the reduced address guard of Section 6.6 ("Upstream address guard").
- The key comes from the file in `PLUMBLINE_MC_KEY_FILE`. `depot-http` reads it only at start, because Plumbline has no hot reload (ADR-016). To change the key, restart `depot-http`.
- `depot-http` never logs the key, never puts it in a metric, and never sends it to a mirror upstream.

### Placeholder token

- The value is `plumbline-mc-placeholder`. It is not secret.
- The controller writes it into the `merge-confidence` host rule of `config.json` (Section 6.8). The CLI needs a token to turn on the feature (`index.ts:L111-L113`).
- The proxy does not check the value. The value has no security function.
- All jobs of a domain send the same placeholder. The CLI key contains the token hash (`index.ts:L180`). Thus the jobs of one domain share the L1 entries of the CLI for 60 min. The prefix keeps the domains apart (rule I1).
- Access control is the network policy: only `plumbline-jobs` Pods, the controller health check and `plumbline-api` reach port 8443 (rule I10). The controller writes the endpoint only for tenants and pools with Merge Confidence on. A job of another tenant can still call `/mc/` if it knows the URL. The per-host budget bounds this use. (Residual risk; [Section 11.7](11-security.md).)

### Single flight and the response store

- The single-flight key is `mc:GET:<escaped path>` (Section 6.4). Waiters get a copy of the status, the `Content-Type`, the `Retry-After` header and the body.
- The upstream request runs on a context that does not end with the client of the first request, bounded by `upstreamTimeout`. Thus the waiters get the answer also when the first client leaves. Only the first request takes a slot of the budget. A request that waits for a slot of the budget ends when its last client leaves: it leaves the queue of the budget and sends nothing to Mend. A request that is under way goes on without a client, and a new request for the same key joins it. (Design decision, ADR-039.)
- `depot.mergeConfidence.responseCacheTTL` is `0s` by default: no store.
- The owner can set a value after a check of the terms of Mend. The proxy then stores only `200` answers, in memory, for at most 60 min (the CLI TTL, `index.ts:L214`). A value above 60 min is a load problem, not a value that the proxy cuts. The store is an LRU of at most 4096 entries and 32 MiB (initial). A stored answer keeps the status, the `Content-Type` and the body, but not the `Retry-After`. The size of an entry counts its key, its body and its `Content-Type`. (Design decision, ADR-039.)
- The proxy stores no negative entries.
- `plumbline_mc_proxy_coalesced_total` counts only the requests that joined a request in flight. A hit in the store counts only in `plumbline_mc_proxy_requests_total`. (Design decision, ADR-039.)

### Status pass-through

The proxy passes the status of Mend. Thus a job sees the same effect as with a direct call to Mend. (Inference from `index.ts:L284-L300`.)

| Upstream result | Answer of the proxy | Effect in the CLI |
| --- | --- | --- |
| `200` with a JSON body of at most 64 KiB (initial) | `200`, same body | Level in use; stored in L1 for 60 min |
| `200` with a larger body | `502` `upstream-error` | Run stops |
| Another status with a body above 64 KiB | Same status, empty body, `Content-Length: 0` (design decision, ADR-039) | As the status |
| `3xx` | `502` `upstream-error` | Run stops |
| `401` | `401` | Warning; `neutral`, stored for 60 min. Only `403` stops the run (`renovate/lib/util/http/status.ts:L58-L60`). |
| `403` | `403` | Run stops (`aborting run`) |
| `404` | `404` | Warning; `neutral`, stored for 60 min |
| `429` with `Retry-After` | `429`, same `Retry-After` | At most 2 retries by `wrapWithRetry()` if the delay is at most `maxRetryAfter` (default 60 s); else warning and `neutral` (`renovate/lib/util/http/retry-after.ts:L11`, `:L21-L67`; `renovate/lib/config/options/index.ts:L3922-L3930`; r2 §2.5) |
| `5xx` | Same status | Run stops |
| Another status, for example `400` or `410` | Same status | As the status |
| No answer after `upstreamTimeout` (initial 30 s, below the 60 s CLI timeout) | `504` `upstream-timeout` | Run stops |
| Connection or TLS error | `502` `upstream-error` | Run stops |
| A header block above 64 KiB (initial) | `502` `upstream-error` | Run stops |
| An address that the guard refuses | `502` `upstream-address-refused` | Run stops |
| Over the budget after `maxQueueWait` | `429` `budget-exceeded` with `Retry-After` | As `429` |

The answers that the proxy makes itself have the JSON body `{"error":"<code>"}` with the codes of Section 6.6. A status of Mend passes with its status, its `Content-Type`, its `Retry-After` and its body. The proxy reads at most 64 KiB (initial) of response headers, as the replica client does, and at most 64 KiB + 1 byte of the body to decide. It does not check the JSON: it never makes up a level. (Design decision, ADR-039.)

The upstream budget of `developer.mend.io` is initial `concurrency: 4`. No source gives a limit of the Mend API. Not measured.

### Configuration

```yaml
depot:
  mergeConfidence:
    enabled: false                    # coderpunch: off until the owner adds a key (OD-4)
    upstream: https://developer.mend.io/
    keyFile: /etc/plumbline/mc/key    # PLUMBLINE_MC_KEY_FILE
    placeholderToken: plumbline-mc-placeholder
    datasources: [go, maven, npm, nuget, packagist, pypi, rubygems]
    upstreamTimeout: 30s              # initial
    maxQueueWait: 30s                 # initial
    budget: {concurrency: 4}          # initial
    responseCacheTTL: 0s
tenants:
  - id: coderpunch
    mergeConfidence: false
```

The defaults of `upstreamTimeout` and `maxQueueWait` (30 s each) together reach the 60 s request timeout of the CLI. `upstreamTimeout` must be above 0 and below 60 s; a higher value makes the CLI time out and stop the run before the `504` of the proxy ([Section 9.8](09-configuration.md)). (Design decision, ADR-039.)

Section 7.8 and [Section 9.2](09-configuration.md) use the same full key names, for example `depot.mergeConfidence.upstream`. `PLUMBLINE_MC_KEY_FILE` sets `keyFile`. The controller writes `mergeConfidenceEndpoint`, the host rule and `mergeConfidenceDatasources` only if all three switches are on: `depot.mergeConfidence.enabled`, the tenant switch and the pool switch `depot.mergeConfidence`. Else it writes neither the endpoint nor the token, and the CLI sends no Merge Confidence request.

### Flow

```mermaid
flowchart LR
  J["Renovate CLI in the job VM"] -- "GET /mc/api/mc/json/..., Bearer placeholder" --> D["depot-http /mc/"]
  D -- "single flight" --> D
  D -- "GET /api/mc/json/..., Bearer Mend key" --> M["Mend MC API"]
  M -- "200 confidence" --> D
  D -- "200 confidence" --> J
  J -- "60 min entry" --> KV[("depot-kv")]
```

### Security and placement

- The Mend key is the only upstream credential of `depot-http`. Its other secrets are the admin token of port 8445 and its TLS key. Only `depot-http` mounts the Secret of the Mend key ([Section 12.4](12-h3xinfra-deployment.md)).
- The preferred node affinity of Section 6.2 keeps `depot-http` away from Kata nodes when it can. A VM escape gives root on a Kata node (r3 §6). If the scheduler places `depot-http` on a Kata node, the key there is a residual risk (Section 11.7).
- `depot-http` needs egress to the Mend host on TCP 443.

### Metrics

The metrics are those of [Section 10.4](10-operations.md):

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `plumbline_mc_proxy_requests_total` | Counter | `path` (`availability`, `json`, `refused`), `code` | Requests of jobs |
| `plumbline_mc_proxy_coalesced_total` | Counter | — | Requests that joined a request in flight |
| `plumbline_mc_proxy_upstream_duration_seconds` | Histogram | — | Time of Mend requests |

The proxy logs the escaped path, the status and the time of each upstream request. It does not log headers. While the proxy is off, it counts nothing: the request metric of the server with the route `/mc/{path...}` still shows the calls. (Design decision, ADR-039.)

Sources: OD-4; ADR-016; ADR-019; ADR-024; ADR-039; owner-decisions.md; r2 §2.5, §3 (classes TC-14 and TC-19 of Section 6.1); r3 §6; `renovate/lib/util/merge-confidence/index.ts:L74-L87`, `:L111-L113`, `:L119-L133`, `:L169-L214`, `:L233-L243`, `:L252-L276`, `:L284-L300`; `renovate/lib/util/merge-confidence/schema.ts:L3-L5`; `renovate/lib/util/merge-confidence/common.ts:L1-L6`; `renovate/lib/util/http/auth.ts:L26-L69`; `renovate/lib/util/http/http.ts:L234`; `renovate/lib/util/http/status.ts:L58-L60`; `renovate/lib/util/http/retry-after.ts:L11-L67`; `renovate/lib/util/url.ts:L10`, `:L18-L23`; `renovate/package.json:L266`; `url-join` 5.2.0 `lib/url-join.js` (read 2026-11-28); `renovate/lib/workers/global/initialize.ts:L138`; `renovate/lib/config/options/index.ts:L163-L182`; `renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L11`.

## 6.13 EE rows, U-items and prototype reuse

### EE rows of this file

This file owns 4 EE rows (design.md E). [Appendix A](appendix-a-ee-parity.md) gives all 254 rows.

| ID | Feature | Class | Status | Plumbline form | Milestone | Section |
| --- | --- | --- | --- | --- | --- | --- |
| EE-012 | Outbound proxy and HTTP/2 | A | covered | Proxy variables for the roles; `outboundProxy` for pools; `enableHttp2` through pool host rules | M1 | 6.8 |
| EE-013 | GitHub installation rate-limit monitoring | A | covered | Snapshot at dispatch and after each job; dispatch hold (EE only warns); `PLUMBLINE_GITHUB_RATE_LIMIT_HOLD_ENABLED=false` gives the EE behavior | M2 | 6.7 |
| EE-233 | Repository cache | A | covered | Always on; `local` type brokered through the job API into `repo_cache` | M2 | 6.2 |
| EE-234 | Shared package cache (Redis) | A | covered | `depot-kv` with one prefix for each trust domain and one ACL user for each job; extended by `depot-http` and governance | M2 | 6.2, 6.3 |

Related rows that other files own:

- EE-139, EE-140 and EE-155 (rate-limit API and report) need the snapshots of Section 6.7. [Section 7.3](07-api-reporting-events.md) owns them.
- EE-148 (report data) reads the uploaded repository cache. [Section 7.6](07-api-reporting-events.md) owns it.
- EE-223 to EE-227 (Merge Confidence) use the proxy of Section 6.12. [Section 7.8](07-api-reporting-events.md) owns them.
- EE-071 (slim job image) is the reason for TC-16. [Section 5.3](05-execution.md) owns it.

### U-48

- **Source conflict.** The value of `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` is `enabled` in `renovate-ce-ee/docs/api.md:L43` and `true` in OA:L31. The CLI option is a boolean (r1 U-48).
- **Plumbline rule.** Not necessary (design.md D.3). Plumbline uses `repositoryCacheType: local` and brokers the file. It never sets `repositoryCacheForceLocal`. The option only keeps a local copy "after uploading to S3" (`renovate/lib/config/options/index.ts:L635-L641`). If a later version adds an `s3` type for jobs, the value must be the boolean `true`.

### Prototype reuse in the depot

The owner decided to port code from the prototype `h3xcat/renovate-orchestrator` (OD-1). [Section 2.8](02-architecture.md) gives the map of all packages. The depot uses these parts:

| Prototype package | Depot use | Action |
| --- | --- | --- |
| `internal/registry` (`HostRule`, `prototype:internal/registry/registry.go:L16-L22`) | Type of the computed host rules, the tenant host rules and the `merge-confidence` host rule in `config.json` | Reuse. Add the fields `concurrentRequestLimit`, `maxRequestsPerSecond` and `enableHttp2`. |
| `internal/httpx` (`DoWithRetry`, `parseRetryAfter`, `prototype:internal/httpx/httpx.go:L25-L80`) | Client of the controller for `GET /rate_limit`; `Retry-After` parse in `depot-http` | Reuse with a change: the context deadline bounds the total wait. `depot-http` mirror requests do not retry; `stale-if-error` applies instead. |
| `internal/ghapp` (installation token cache, `prototype:internal/ghapp/ghapp.go:L233-L250`) | Token for `GET /rate_limit` | Reuse. The cache keeps a token until 5 min before its expiry (`prototype:docs/flows.md:L442`). |
| `internal/runner` (shared `RENOVATE_CACHE_DIR` for all worker slots, `prototype:internal/runner/runner.go:L150-L153`) | — | Drop. `depot-kv` replaces the shared file cache, and each job has its own VM. |

Sources: OD-1; ADR-009; design.md D.2, D.3, E; r1 EE-012, EE-013, EE-233, EE-234, U-48; renovate-ce-ee/docs/api.md:L43; OA:L31; `renovate/lib/config/options/index.ts:L635-L641`; `prototype:internal/registry/registry.go:L16-L22`; `prototype:internal/httpx/httpx.go:L25-L80`; `prototype:internal/ghapp/ghapp.go:L233-L250`; `prototype:internal/runner/runner.go:L150-L153`; `prototype:docs/flows.md:L442`.
