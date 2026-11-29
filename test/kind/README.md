# Kind tests

Real-cluster tests of Plumbline spec Section 13.2 on a kind cluster:

| Test | File | What it checks |
| --- | --- | --- |
| KT-01 | `kt01_test.go` (and the adoption and check parts of `kt07_test.go`) | The stub job image with each exit code and log line of Section 5.9.3; the Pod, the Secret, the mint, the cancel and the token revoke; the retry; the deletion of the objects; the gate `quota` and the gate `config-check`; the configuration check job (`passed`, `failed`, `error` with retries); the adoption of a check Pod without a row; no new check after a restart with a `passed` row; the shape of a check Pod |
| KT-03 | `kt03_test.go` | The real wrapper with the fake CLI: the DAD wait, the cache restore and the upload rule of the cache, the disk report and its warning, the uploads over TLS with the internal CA, `RENOVATE_NODE_OPTIONS` as `NODE_OPTIONS`, the five CA names, `**redacted**` in the uploaded debug log and report, `SIGTERM` |
| KT-04 | `kt04_test.go` | Live stdout capture: the latency from the print to the stored chunk (target 1 s) and the redaction of the tenant secret |
| KT-07 | `kt07_test.go` | Delete the leader Pod, restart both controllers, restart PostgreSQL while three stub jobs run; each job keeps its row and its Pod |
| ST-07 | `st07_test.go` | The admission policy of the chart `plumbline-job-namespace`: the exact job Pod and the exact validate Pod pass; one Pod for each refused rule is refused (server-side dry run) |

## Run

Tools: Docker, `kind`, `kubectl`, `helm` (v4), Go, `openssl`, `python3`.
The CI workflow `.github/workflows/kind.yaml` pins and checks each of them.

```sh
export KT_WORK=/tmp/plumbline-kind        # keys, passwords and archives
test/kind/setup.sh                         # cluster, images, infrastructure, charts
go test -tags kind -count=1 -timeout 45m -v ./test/kind/
test/kind/teardown.sh                      # delete the cluster and $KT_WORK
```

`setup.sh` is idempotent: run it again after a change; it rebuilds the images
and upgrades the releases. `KT_SERVER_IMAGE=local` builds the server binary on
the host and packs it with `images/server-local.Dockerfile` instead of the
root `Dockerfile`; use it where the build containers cannot reach the Go
module proxy. The default `dockerfile` builds the root `Dockerfile`, whose
final stage also runs `gofmt`, `go vet` and the unit tests.

## What setup.sh builds

- A one-node kind cluster (`cluster.yaml`) with the node label
  `h3xinfra.io/kata-ci=true`. The containerd patch `restrict_oom_score_adj`
  lets kind run on hosts without `CAP_SYS_RESOURCE` (nested containers);
  it is harmless elsewhere.
- Images: the stub job image of `images/job-stub` (tag `45.3.2`), the server
  image `ghcr.io/coderpunch/plumbline:0.0.0-kt`, the image of `fakes/` and
  `postgres:18`, loaded into the node. The charts use the digest that the node
  stores, and `setup.sh` adds the reference `<repo>@<digest>` in the node, so
  no Pod pulls.
- `deploy/infra.yaml`: the namespaces, the RuntimeClass `kata-ci`, PostgreSQL
  with TLS (`plumbline-pg-rw.plumbline-system.svc`, the chart default host),
  the fake services and NodePorts for the tests.
- A test CA (`$KT_WORK/pki`), the server certificates of PostgreSQL, the job
  API and the fakes, the App key, the four role passwords in pgpass files, the
  server API secret and the tenant secret.
- A CoreDNS rewrite: `ghcr.io` resolves to the fake registry inside the
  cluster, for the image check of the controller (Spec 5.3.2). The node
  itself does not use it.
- The charts: `plumbline-job-namespace` (`deploy/jobns-values.yaml`), the
  release `plumbline` with the controller in `plumbline-system`
  (`deploy/controller-values.yaml`), and the release `plumbline` with the api
  role in `plumbline` (`deploy/apps-values.yaml`). Both use the configuration
  `deploy/config.yaml.tmpl`.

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
  `/_fake/requests` and `/_fake/token` for the tests.
- **Fake registry** (`fakes/`): a read-only registry with the index, the
  manifest and the image configuration of the stub image, as `ghcr.io`.
- **Size classes**: the configuration sets small classes (768Mi) for a kind
  node. The admission policy allows any value up to class `l`.
- **The webhook role is not installed**; the tests enqueue jobs through
  `POST /system/v1/jobs/add` of the api role.
- **Chart network policies**: `networkPolicies.enabled: false` in the chart
  `plumbline`, because it renders CiliumNetworkPolicies and kind has no
  Cilium. The Kubernetes NetworkPolicies of `plumbline-job-namespace` are
  installed and kindnet enforces them.

## Repositories of the fake installation

`deploy/fake-github.json` lists the repositories of the organization `kt`.
Each has one behavior of the stub CLI, set in `deploy/config.yaml.tmpl` with a
repository rule (`renovateConfig.plumblineStub`): `kt/exit-<code>` for the
exit codes, `kt/timeout` (deadline 60 s), `kt/sleep-*` (150 s), `kt/cancel`,
`kt/live`, `kt/cache-*`, `kt/check-failed` and `kt/check-error` (queues of the
pools whose configuration check fails or ends with an error).
