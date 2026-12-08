# Kind tests

Real-cluster tests of Plumbline spec Section 13.2 on a kind cluster:

| Test | File | What it checks |
| --- | --- | --- |
| KT-01 | `kt01_test.go` (and the adoption and check parts of `kt07_test.go`) | The stub job image with each exit code and log line of Section 5.9.3; the Pod, the Secret, the mint, the cancel and the token revoke; the retry; the deletion of the objects; the gate `quota` and the gate `config-check`; the configuration check job (`passed`, `failed`, `error` with retries); a check whose create the full ResourceQuota refuses (the row stays `pending` with `attempts` 0, new tries, then the run); the adoption of a check Pod with a `running` row at a leader change (same Pod, `passed`) and of one without a row; no new check after a restart with a `passed` row; the shape of a check Pod; M2: `plumbline_job_info` of the leader and the cAdvisor series with `container=""` of the job Pod join on the Pod name to the job ID and the size class |
| KT-02 | `kt02_test.go` (and the gate `quota` in `kt01_test.go`) | On three Kata nodes: the cluster cap min(`clusterMaxJobs`, ready Kata nodes x `perNodeMaxJobs`) and the per-node cap of the topology spread; the gate `config-check` of the other pools, and of the pool `slowcheck` while its check is `pending` and `running`, then its job after `passed` (`TestKT01ConfigCheckHoldGateAdopt` in `kt01_test.go`); the queue list; the start rate of a tenant; one node cordoned: 2 job Pods on each other node with `nodeTaintsPolicy: Honor`, and 1 each with 2 `Pending` for `Ignore`; a Pod that stays `Pending` until `maxPending` (`infra-failure`, revoke, retry); a full ResourceQuota: the answer `403` with `exceeded quota`, the release of the claim, the gate `quota` closed until the quota has room |
| KT-03 | `kt03_test.go` | The real wrapper with the fake CLI: no DAD wait without a tentative address (the wait and its 10 s bound are cases of `images/job/test/wrapper_test.sh`, because a job Pod cannot make a tentative address), the cache restore and the upload rule of the cache, the disk report and its warning, the uploads over TLS with the internal CA, `RENOVATE_NODE_OPTIONS` as `NODE_OPTIONS`, the five CA names, `**redacted**` in the uploaded debug log and in a report that held the token and the tenant secret, `SIGTERM` |
| KT-04 | `kt04_test.go` | Live stdout capture: the latency from the print to the stored chunk (target 1 s) and the redaction of the tenant secret |
| KT-05 | `kt05_test.go`, `browser/kt05.mjs` | Playwright 1.63.0 with Chromium (section [Web UI](#web-ui)): the sign-in page and the return path, the sign-in in the modes `oidc` (PKCE `S256`), `github` and `gateway`, each screen with `200` for an admin, Create/Rebase on a seeded dashboard, Run job, the live log of `kt/ui-live` with a cut of the connection (a new stream request with `Last-Event-ID`, no line twice, the end status), the Jobs and Job log pages without JavaScript, dark mode (also with a blocked `localStorage`), the About page with the CLI version of `pool_state` and the documentation link, the RBAC filter of the roles admin, operator, viewer and of a user without a role who links a GitHub account, the sign-out of `oidc` and `gateway` over the end_session_endpoint, no CSP violation and no script of another origin; in the database: `reason` `web-ui`, `requested_by` `oidc:<issuer>#kt-admin` and `checked_branches` of the Create/Rebase job |
| KT-05 (helpers) | `kt05_test.go` (`TestBrowserHelpers`), `browser/selftest.mjs` | The self test of the helpers of `browser/lib.mjs` against a local server whose final pages commit at once and send their body later: the sign-in helpers return only on the signed-in layout (the URL has left `/ui/sign-in` and `nav-account` is visible), the negative navigation check fails on a page without a navigation, and the GitHub account link waits for `/ui/account?result=linked` (a Playwright wait for a URL returns at once when the current URL already matches) |
| KT-06 | `kt06_test.go` | The `depot-http` StatefulSet scaled to 0: the gate `depot-http` closes and holds a job of the pool `default`, which starts when the replicas are back; a delete of the `depot-kv` Pod (read-only root file system, exec liveness check without a restart): the running job of the pool `depot` keeps its Pod and ends with `success`, its Valkey user is created again (`op="recreate"`), and the cold-L1 rule lets one job of the domain `kt-depot` run until it ends |
| KT-07 | `kt07_test.go` | Delete the leader Pod, restart both controllers, restart PostgreSQL while three stub jobs run; each job keeps its row and its Pod |
| SP-16 | `sp16_test.go` | A declared assignment for a repository that the installation does not have; the test adds the repository and requests an App Sync; the first job runs from the declared queue in its pool |
| SP-17 (in-repo part) | `sp17_test.go` | The job of the pool `dryrun` and the Secret of the configuration check of that pool have `dryRun: full` in `config.json` (the test deletes the check rows of the pool and restarts the controllers, so the check runs again) |
| ST-07 | `st07_test.go` | The admission policy of the chart `plumbline-job-namespace`: the exact job Pod and the exact validate Pod pass; one Pod for each refused rule is refused (server-side dry run) |
| ST-06 | `st06_test.go`, `browser/st06.mjs` | The test of record of ST-06 (M4 Q-94): the `Set-Cookie` of `__Host-plb_auth` (`Max-Age=600`) and `__Host-plb_session` with `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/` and no `Domain`; `POST`, `PUT`, `PATCH` and `DELETE` on paths under `/ui` and `/oauth` (also unknown paths), with and without a session, without the CSRF token: `403`; with the token but `Sec-Fetch-Site: cross-site`, a foreign Origin or `Origin: null`: `403`; the exact `Content-Security-Policy`, HSTS, `nosniff`, `Referrer-Policy` and `Cross-Origin-Opener-Policy` on `200`, `303`, `401`, `403` and `404` of both releases; the fake gateway drops an `X-Oidc-Id-Token` of the client; in Chromium: the cookies of a real sign-in, a form `POST` without `_csrf` and a cross-site form `POST` get `403`, each screen has the CSP in the modes `oidc` and `gateway`, no script of another origin |
| ST-16 | `st16_test.go` | A stub job prints its token and its job API token and writes both into its report: the stored chunks, the uploaded debug log and the uploaded report show `**redacted**` in place of each value (the tenant secret in the report is in KT-03); M2: the job of the pool `depot` also prints the password of its Valkey user (`RENOVATE_REDIS_URL`) and writes it into its report, and the key `redact` holds it |

## Run

Tools: Docker, `kind`, `kubectl`, `helm` (v4), Go, `openssl`, `python3`.
The job `kind` of the CI workflow `.github/workflows/ci.yml` pins and checks each of them; the job `ci-ok` needs it, so the kind tests are a merge gate (Section 13.1.5).

```sh
export KT_WORK=/tmp/plumbline-kind        # keys, passwords and archives
test/kind/setup.sh                         # cluster, images, infrastructure, charts
go test -tags kind -count=1 -timeout 60m -v ./test/kind/
test/kind/teardown.sh                      # delete the cluster and $KT_WORK
```

`setup.sh` is idempotent: run it again after a change; it rebuilds the images
and upgrades the releases. `KT_SERVER_IMAGE=local` builds the server binary on
the host and packs it with `images/server-local.Dockerfile` instead of the
root `Dockerfile`; use it where the build containers cannot reach the Go
module proxy. The default `dockerfile` builds the root `Dockerfile`, whose
final stage also runs `gofmt`, `go vet` and the unit tests.

## Web UI

KT-05 and ST-06 (M4) use two releases of the api role and the fakes of
`fakes/ui.go`:

- The release `plumbline` (namespace `plumbline`) has the HTTPS listener
  (`api.secretMounts.httpsTls`, Secret `plumbline-api-https-tls`) and the
  modes `oidc` and `github` (`ui` in `deploy/config.yaml.tmpl`, below the
  line `# @UI@`).
- The release `plumbline-gw` (namespace `plumbline-gw`, values
  `deploy/gateway-values.yaml`) is api-only, uses the same database and a
  ConfigMap `plumbline-gw-config`: the configuration of `plumbline` with the
  lines from `# @UI@` replaced by `deploy/ui-gateway.yaml` (mode `gateway`
  only, M4 Q-93).
- The fakes Pod serves the test OIDC provider
  (`https://fake-oidc.kt-infra.svc:38444/realms/kt`, client `plumbline`
  for the mode `oidc` and the gateway audience), the OAuth web flow of the
  fake GitHub (`https://fake-github-web.kt-infra.svc:38445`, also
  `platform.webUrl`) and the fake gateway
  (`https://fake-gateway.kt-infra.svc:38446`): a cookie session, the ID
  token of the session in `X-Oidc-Id-Token` (any such header of the client
  is dropped, a token near its expiry is replaced), `/oauth2/sign_out` to
  the end_session_endpoint. The admin routes `/_fake/oidc/user`,
  `/_fake/oauth/signin`, `/_fake/oidc/logouts` and `/_fake/gateway` are on
  the fake GitHub API port 38443.
- Names and ports: each in-cluster name has a NodePort whose host port
  equals the port of the Service (`cluster.yaml`: 38444, 38445, 38446 and
  38843 for the HTTPS port 8443 of `plumbline-api`). Chromium maps the names
  to the loopback address with `--host-resolver-rules`; Go dials them on
  127.0.0.1. KT-05 maps `plumbline-api.plumbline.svc` to a relay on
  127.0.0.2:38843 that the live log step cuts (the offline mode of the
  browser keeps open connections).
- Users: OIDC `kt-admin` (group `kt-admins`: admin), `kt-operator`,
  `kt-viewer`, `kt-nogroup` (no role; links the GitHub user `kt-linker`,
  who has only `kt/ui-linked`); GitHub `kt-gh-admin`
  (`rbac.systemAllowedUsers`) and `kt-gh-member` (member, read on
  `kt/exit-0`). `kt/ui-live` runs 30 s with marker lines; the test seeds
  the dashboard of `kt/ui-dash`.

Install the browser once (the CI job does the same; never `npm install`):

```sh
cd test/kind/browser
npm ci --ignore-scripts                    # playwright 1.63.0 exact, package-lock.json
npx playwright install --with-deps chromium
cd -
go test -tags kind -count=1 -timeout 30m -v -run 'TestKT05|TestST06' ./test/kind/
```

The Go wrappers run `node` without `HTTP_PROXY`, `HTTPS_PROXY`,
`ALL_PROXY` and `NO_PROXY` (Playwright would send the mapped names to the
proxy) and with `NODE_EXTRA_CA_CERTS=$KT_WORK/pki/ca.crt`. A failed step
saves a screenshot under `$KT_WORK/browser/<suite>/` (the CI job uploads it). The steps never print
a cookie value, a token or a query string.

## What setup.sh builds

- A kind cluster (`cluster.yaml`) with one control-plane node and three
  worker nodes for jobs (Spec 13.1.2). The workers have the node label
  `h3xinfra.io/kata-ci=true` of a Kata node and no taint, as the Kata nodes
  of h3xinfra. The control-plane node is the node without Kata: `setup.sh`
  removes its `NoSchedule` taint, and PostgreSQL, the fakes, the controller
  and the api role run there with a node selector. KT-02 cordons and taints
  workers, then removes the cordon and the taint. The containerd patch
  `restrict_oom_score_adj` lets kind run on hosts without
  `CAP_SYS_RESOURCE` (nested containers); it is harmless elsewhere. Four
  nodes need more inotify instances than the default 128 of many hosts:
  `sudo sysctl -w fs.inotify.max_user_instances=512` (the CI workflow does
  it).
- Images: the stub job image of `images/job-stub` (its tag is the pinned CLI
  version of its label `plumbline.h3x.cat/renovate-version`), the server
  image `ghcr.io/coderpunch/plumbline:0.0.0-kt`, the image of `fakes/` and
  `postgres:18`. The job image goes into each node, the others into the
  control-plane node. The charts use the digest that the nodes store, and
  `setup.sh` adds the reference `<repo>@<digest>` in the nodes, so no Pod
  pulls.
- M2: the pinned Valkey image of `depot-kv` (the `VALKEY_IMAGE` line of
  `images/test/dt01_tls.sh`, also used by `internal/depot/kvtest`), loaded
  into the control-plane node; the chart uses the digest that the node
  stores, as for the server image.
- `deploy/infra.yaml`: the namespaces, the RuntimeClass `kata-ci`, PostgreSQL
  with TLS (`plumbline-pg-rw.plumbline-system.svc`, the chart default host),
  the fake services and NodePorts for the tests.
- A test CA (`$KT_WORK/pki`), the server certificates of PostgreSQL, the job
  API, the fakes, `depot-kv` and `depot-http` (the Service names and the Pod
  name of each replica under `depot-http-headless`), the App key, the four
  role passwords in pgpass files, the server API secret and the tenant
  secret. M2: the ACL file of `depot-kv` (`user default off` and the admin
  line of Spec 6.2 with the SHA-256 of the admin password), the admin
  password for the controller and the admin token of `depot-http` for the
  api role and `depot-http` (Spec 10.9.4, Spec 12.4.4).
- A CoreDNS rewrite: `ghcr.io` resolves to the fake registry inside the
  cluster, for the image check of the controller (Spec 5.3.2). The node
  itself does not use it.
- The charts: `plumbline-job-namespace` (`deploy/jobns-values.yaml`), the
  release `plumbline` with the controller in `plumbline-system`
  (`deploy/controller-values.yaml`), and the release `plumbline` with the api
  role, `depot-kv` and `depot-http` (2 replicas, a 1Gi volume of the default
  storage class each) in `plumbline` (`deploy/apps-values.yaml`). Both use
  the configuration `deploy/config.yaml.tmpl`. It has no global depot
  switch (Spec 12.10), so the `depot-http` gate holds all dispatch while no
  replica is ready (FR-DEPOT-012). The M1 pools keep `depot.kv: off` and
  `depot.http: false`; the pool `depot` (queue `kt-depot`, tenant and
  organization `kt-depot`) has all three depot parts, and the pool `dryrun`
  (queue `kt-dry`) has `dryRun: full`.

## Test-only substitutes

- **RuntimeClass `kata-ci` with the handler `runc`.** Kata is not available
  in kind. The job Pods keep `runtimeClassName: kata-ci`, which the admission
  policy requires (Spec 5.8.1), and run with runc. The RuntimeClass keeps the
  node selector and the memory overhead of the Kata RuntimeClass (Spec 5.6.2);
  its CPU overhead is 100m instead of 500m, so four jobs fit on a 4-CPU
  runner. Nothing about the VM isolation is tested here; the end-to-end tests
  on h3xinfra do that.
- **PostgreSQL**: one `postgres:18` Pod with TLS and a PersistentVolume, in
  place of the CNPG cluster `plumbline-pg`.
- **Fake GitHub** (`fakes/`): the fake of `internal/testfake/github` as a
  network server with TLS (that package only offers an httptest server for one
  Go test). It also serves `/_fake/mints`, `/_fake/revoked`,
  `/_fake/requests` and `/_fake/token` for the tests. For SP-16 the flag
  `-hidden` hides `kt/late-sp16` from the installation (list, installation
  lookup and mint) until `POST /_fake/reveal?repo=kt/late-sp16`.
- **Fake registry** (`fakes/`): a read-only registry with the index, the
  manifest and the image configuration of the stub image, as `ghcr.io`.
- **Size classes**: the configuration sets small classes (768Mi) for a kind
  node. The admission policy allows any value up to class `l`.
- **Caps**: `clusterMaxJobs: 5`, `perNodeMaxJobs: 2` (Q16) and
  `tenantStartsPerMinute: 6`, so KT-02 sees each term of the cluster cap and
  the start rate without slowing the other tests much. The tenant and the
  pool `default` have a cap of 8, above the cluster cap.
- **The webhook role is not installed**; the tests enqueue jobs through
  `POST /system/v1/jobs/add` of the api role.
- **Chart network policies**: `networkPolicies.enabled: false` in the chart
  `plumbline`, because it renders CiliumNetworkPolicies and kind has no
  Cilium. The Kubernetes NetworkPolicies of `plumbline-job-namespace` are
  installed and kindnet enforces them.

## Repositories of the fake installation

`deploy/fake-github.json` lists the repositories of the organization `kt`.
Each has one behavior of the stub CLI, set in `deploy/config.yaml.tmpl` with a
repository rule (`renovateConfig.variables.plumblineStub`; `variables` is a
real CLI option, so the layer passes the structure check of Spec 9.5 check
1): `kt/exit-<code>` for the exit codes, `kt/timeout` (deadline 60 s), `kt/sleep-*` (150 s), `kt/cancel`,
`kt/live`, `kt/cache-*`, `kt/check-failed` and `kt/check-error` (queues of the
pools whose configuration check fails or ends with an error), `kt/check-slow`
(queue `kt-slow` of the pool `slowcheck`, whose check Pod runs 120 s with the
stub key `validateSleepSeconds`, then passes). `kt/rate-*`,
`kt/pending` and `kt/quota` have no rule: the stub exits 0 at once.
`kt/late-sp16` (SP-16) is assigned to the queue `kt-late` of the pool `late`.
`kt/dryrun` (20 s) is assigned to the queue `kt-dry` of the pool `dryrun`. The
organization `kt-depot` (installation 102, tenant `kt-depot`, queue
`kt-depot` of the pool `depot`) has `kt-depot/kv-0` (exit 0),
`kt-depot/kv-sleep-1` to `-3` (60 s, for the cold-L1 rule of KT-06) and
`kt-depot/st16` (the M2 part of ST-16: it also prints its Valkey password).
M4: `kt/ui-live` (30 s, three marker lines, the live log of KT-05),
`kt/ui-dash` (the seeded dashboard of Create/Rebase) and `kt/ui-linked`
(the only repository of the GitHub user `kt-linker`). All repositories are
private, so the GitHub user of a session sees only the repositories of its
`Repos` list in `deploy/fake-github.json`.

SP-16 needs the first App Sync that finds `kt/late-sp16`. A second run of
the suite on the same cluster fails it with a message: run `teardown.sh` and
`setup.sh` for a new cluster.
