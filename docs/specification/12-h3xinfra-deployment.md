# 12. h3xinfra reference deployment

[Contents](README.md) | Previous: [Section 11](11-security.md) | Next: [Section 13](13-testing-milestones.md)

This section specifies the deployment of Plumbline on h3xinfra for the organization `coderpunch`. It gives these items:

- The split between Terraform and Argo CD (ADR-020).
- The Terraform layer `35-plumbline`, the changes of layer `32-gitops` and the Argo CD application `apps/plumbline`.
- The routes, the OIDC gate, the Kata objects, the quotas and the admission policy.
- The monitoring and backup wiring.
- The GitHub App, the repository changes and the cut-over of the 8 repositories from Mend Renovate Cloud.
- The deployed configuration values.

The owner deploys each change (ctx). Plumbline never changes its own deployment (`NFR-OPS-004`). This section owns the EE row EE-244 (Section 12.11).

This section is the reference deployment of the owner (ADR-034). It is a list of changes to the two infrastructure repositories `h3xinfra-private` and `h3xinfra-apps`. A reader without these repositories cannot apply it. The product requirements for the chart, its values and the chart `plumbline-job-namespace` are in [Section 10.9](10-operations.md) (ADR-027). The product does not depend on this section.

The source paths of this section use these forms:

| Form | Meaning |
| --- | --- |
| Path without a prefix | `h3xinfra-private` at `b20961b` (the local checkout) |
| `h3xinfra-private@ed707d8:<path>` | `h3xinfra-private` `origin/main` at `ed707d8`, read with `git show` |
| `h3xinfra@d70d0fb:<path>` | The public h3xinfra repository in the subdirectory `h3xinfra` |
| `h3xinfra-apps@9258439:<path>` | `coderpunch/h3xinfra-apps` `main` at `9258439`, read with a GitHub API `GET` (accessed 2026-11-28) |
| `coderpunch/<repository>:<path>` | Another repository of the organization, read with a GitHub API `GET` (accessed 2026-11-28) |

Some names are placeholders (Q13). The owner confirms or changes each one before the M0 step that registers the GitHub App ([Section 13.4.2](13-testing-milestones.md), ADR-031). A change of a name changes all rows of this section that use it.

| Placeholder | Value in this section | Sections that use it |
| --- | --- | --- |
| Hostname of the UI and the webhook | `plumbline.app.h3x.cat` | Section 12.3.1, Section 12.5, Section 12.8.2, Section 12.10 |
| GitHub App name and bot login | `coderpunch-plumbline`, `coderpunch-plumbline[bot]` | Section 12.8, Section 12.9 |
| Label prefix | `plumbline.h3x.cat/` | Pod labels ([Section 5.2](05-execution.md)) |
| Sandbox repositories | `coderpunch/plumbline-sandbox-*` | Section 12.9.2, [Section 13.1.2](13-testing-milestones.md) |
| Keycloak client ID | `plumbline` | Section 12.5.2, Section 12.5.3, Section 12.10 |

Sources: ADR-019, ADR-020, ADR-027, ADR-031, ADR-034; Q13; ctx (owner deploys); [Section 1.4](01-requirements.md) (`NFR-OPS-004`); Section 10.9; Section 13.4.2; design.md Part E.1.

## 12.1 Ownership split

### 12.1.1 Rules

The split follows the rules that h3xinfra uses for other workloads (ADR-020):

1. Terraform owns all objects that are cluster-scoped or that hold a secret. Layer `34-gha-runners` uses this rule (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L22).
2. Terraform owns the routes with a sign-in policy. "Git must never control who can reach an app or how it logs in" (terraform/layers/33-media-edge/main.tf:L1-L6).
3. Terraform owns the CNPG `Cluster` objects (terraform/layers/20-openwebui/main.tf:L62-L125).
4. Argo CD owns the namespaced workloads in a GitOps namespace. The AppProject of the namespace limits the kinds (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L38-L99).
5. Git holds secrets only as SealedSecrets (h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L361-L368).
6. No object has a PodDisruptionBudget, because "one can block node drains and kured reboots" (appproject.yaml:L42).

### 12.1.2 Owner of each object

| Object | Owner | Section |
| --- | --- | --- |
| Namespaces `plumbline-system` and `plumbline-jobs` | Layer `35-plumbline` | 12.2 |
| Namespace `plumbline`, its Pod Security labels and its GitOps quotas | Layer `32-gitops` | 12.3 |
| AppProject and ApplicationSet `h3xinfra-plumbline` | Layer `32-gitops` | 12.3 |
| `plumbline-controller` (Helm release with the controller part of the chart) | Layer `35-plumbline` | 12.2 |
| CNPG `Cluster` `plumbline-pg` and its four roles | Layer `35-plumbline` | 12.2 |
| The configuration file `plumbline-config.yaml` and its two ConfigMaps | Layer `35-plumbline` | 12.2.6 |
| Secrets with values from SOPS: App key, database passwords, Valkey admin password, tenant host rules, internal CA key, OIDC client secret | Layer `35-plumbline` | 12.2.4 |
| cert-manager `ClusterIssuer` `plumbline-ca` and the `Certificate` objects | Layer `35-plumbline` | 12.2.5 |
| ValidatingAdmissionPolicy `plumbline-job-pods`, ResourceQuota, PriorityClass, RBAC and network policies of `plumbline-jobs` | Layer `35-plumbline`. It applies the rendered output of the product chart `plumbline-job-namespace` (ADR-027). | 12.2.1, 12.6 |
| UI HTTPRoute `plumbline-ui`, SecurityPolicy `plumbline-ui` | Layer `35-plumbline` | 12.5 |
| ServiceMonitors, PrometheusRules `plumbline` and `plumbline-ee-metric-names` in the namespace `monitoring`, Grafana dashboard | Layer `35-plumbline` (chart parts of the controller release) | 12.7 |
| `plumbline-api`, `plumbline-webhook`, `depot-kv`, `depot-http` | Argo CD, `h3xinfra-apps` `apps/plumbline` | 12.4 |
| SealedSecrets of `plumbline-api`, `plumbline-webhook` and `depot-http`. The Mend key Secret `plumbline-mc-key` is for `depot-http` only. | Argo CD, `apps/plumbline/templates/` | 12.4 |
| HTTPRoute `plumbline-webhook` (path `/webhook` only, plain YAML in `apps/plumbline/templates/`) and the network policies of `plumbline` | Argo CD, `apps/plumbline` | 12.4, 12.5 |
| Keycloak client `plumbline` | `inventory/production/host_vars/k8s/keycloak.yml` (public `10-keycloak` Terraform) | 12.5 |
| CNPG PodMonitor namespace list | Layer `22-monitoring` | 12.7 |
| Backup target `plumbline` | Layer `30-postgres-backup` | 12.7 |
| RuntimeClass `kata-ci` and the Kata node label | Layer `34-gha-runners` (no change) | 12.6 |
| GitHub App `coderpunch-plumbline`, its installation, the rulesets, the `auto-release.yml` changes | The owner, in GitHub | 12.8 |
| Job Pods and job Secrets `plumbline-job-<jobId>`; the Pods and Secrets `plumbline-validate-<checksum part>` of the configuration check job | `plumbline-controller` at run time | [Section 5.2](05-execution.md), [Section 5.16](05-execution.md) |

```mermaid
flowchart LR
  TF35["Terraform layer 35-plumbline"] --> SYS["plumbline-system: controller, plumbline-pg, App key"]
  TF35 --> JOBS["plumbline-jobs: VAP, quota, policies"]
  TF35 --> EDGE["plumbline: UI route, SecurityPolicy, ConfigMap, TLS and DB Secrets"]
  TF32["Terraform layer 32-gitops"] --> NS["namespace plumbline, AppProject h3xinfra-plumbline"]
  APPS["h3xinfra-apps apps/plumbline"] -->|"Argo CD"| WL["plumbline: api, webhook, depot-kv, depot-http"]
  SYS -->|"creates at run time"| POD["job Pod and Secret"]
  POD --> JOBS
```

### 12.1.3 Apply order

Step 0 (from M4): the owner adds the Keycloak client `plumbline` of Section 12.5.3 and runs the standup of `10-keycloak`. The SecurityPolicy of layer 35 needs this client and its secret. (Design decision, ADR-038.)

1. Layer `32-gitops`: the namespace `plumbline` and the AppProject `h3xinfra-plumbline`.
2. Layer `34-gha-runners`: no change. Layer 35 needs its RuntimeClass `kata-ci`.
3. Layer `35-plumbline`: all objects of Section 12.2. The controller runs the migrations at start (U-39).
4. `h3xinfra-apps`: merge `apps/plumbline`. Argo CD then deploys the API, the webhook and the depot.
5. Layer `22-monitoring` and layer `30-postgres-backup`: the changes of Section 12.7.

The numeric order of the layers is also the dependency order (h3xinfra-private@ed707d8:playbooks/stack-standup.yml:L49-L75). The stack standup stops only when no layer has state on the NAS (stack-standup.yml:L96-L115). It does not stop for one new layer without state. It makes the state directory of each layer (stack-standup.yml:L122-L129). The owner applies layer 35 by hand the first time, because the first plan needs a review and the SOPS file (design decision). Then the owner adds `35-plumbline` after `34-gha-runners` to `tf_layers`.

An update follows the same order: layer 35 first, then the Argo CD application. The API works with a schema one version newer (ADR-020, [Section 10.7](10-operations.md)).

Sources: ADR-038; ADR-003, ADR-020, ADR-025, ADR-027; U-39; `NFR-OPS-004`; Section 5.16; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L22; terraform/layers/33-media-edge/main.tf:L1-L11; terraform/layers/20-openwebui/main.tf:L62-L125; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L38-L101; h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L361-L368; h3xinfra-private@ed707d8:playbooks/stack-standup.yml:L49-L75, L96-L129.

## 12.2 Terraform layer `35-plumbline`

### 12.2.1 Files

The layer follows the file pattern of layer `34-gha-runners` (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/).

| File | Content |
| --- | --- |
| `README.md` | What the layer owns, the configuration, the secrets, the bootstrap, the updates and the incident response. In STE (`NFR-DOC-001`). |
| `backend.tf` | Local state at `/h3xinfra/state/35-plumbline/terraform.tfstate` on the NAS, as layer 34 |
| `versions.tf` | Terraform `>= 1.16.0`; providers `hashicorp/helm ~> 3.3`, `hashicorp/kubernetes ~> 3.5`, `carlpett/sops ~> 1.4` (the layer 34 pins) |
| `providers.tf` | The cluster context of the other layers |
| `locals.tf` | Fixed names, the copies of the layer 34 values, the quota sums, the CIDR lists |
| `variables.tf` | Pins, revision counters and two switches (Section 12.2.2) |
| `versions.auto.tfvars` | `plumbline_chart_version`, `plumbline_image`, `postgresql_image`, with `# renovate:` markers |
| `chart-digests.tf` | The sha256 of each reviewed chart archive, as layer 34 |
| `charts/plumbline-<version>.tgz` | The vendored chart from `oci://ghcr.io/coderpunch/charts/plumbline` (EE-245) |
| `charts/plumbline-job-namespace-<version>.tgz` | The vendored second chart of the product, with the objects of the job namespace ([Section 10.9](10-operations.md), ADR-027). It has the same version as the chart `plumbline`. |
| `plumbline-config.yaml` | The Plumbline configuration file (Section 12.10) |
| `plumbline-ca.crt` | The public certificate of the internal CA. It can hold two certificates during a CA change (Section 12.2.5). |
| `secrets.sops.yaml` | The secret values (Section 12.2.4) |
| `main.tf` | Namespaces and ConfigMaps. The chart `plumbline-job-namespace` gives the ServiceAccount `plumbline-job` and the RBAC of the controller. |
| `cnpg.tf` | CNPG `Cluster` `plumbline-pg` and its role Secrets |
| `secrets.tf` | The ephemeral `sops_file` read and the Secrets with write-only data |
| `ca.tf` | The CA Secret, the `ClusterIssuer` and the `Certificate` objects |
| `jobs.tf` | The render of the chart `plumbline-job-namespace` and the apply of its output: the admission policy, its binding, the ResourceQuota, the PriorityClass, the RBAC and the network policies of `plumbline-jobs` (Section 12.6) |
| `network-policy.tf`, `network-policies.yaml` | The policies of `plumbline-system` |
| `controller.tf`, `controller-values.yaml` | The Helm release `plumbline-controller` |
| `edge.tf` | The UI HTTPRoute, the SecurityPolicy and its OIDC Secret |
| `spike.tf` | The temporary namespace `plumbline-spike` of M0 (Section 12.6.5) |
| `tests/plumbline.tftest.hcl` | Mocked plan tests |

The h3xinfra-private tests also get `tests/terraform/test_plumbline_layer.py` and `tests/helm/test_plumbline.py` (test DT-09, [Section 13.2](13-testing-milestones.md)).

### 12.2.2 Variables

| Variable | Default | Use |
| --- | --- | --- |
| `plumbline_chart_version` | Pin | The two chart archives, `plumbline` and `plumbline-job-namespace`. Each must have an entry in `chart-digests.tf`. |
| `plumbline_image` | Pin | `ghcr.io/coderpunch/plumbline:<version>@sha256:<index digest>` of the controller |
| `postgresql_image` | Pin | `<minor>-standard-trixie@sha256:<index digest>`, the same rule as layer `20-openwebui` (terraform/layers/20-openwebui/versions.auto.tfvars:L4-L7) |
| `dispatch_enabled` | `true` | `PLUMBLINE_DISPATCH_ENABLED` of the controller. `false` for a restore ([Section 10.8](10-operations.md)). |
| `spike_enabled` | `false` | `true` adds the namespace `plumbline-spike` for the M0 tests |
| `github_app_key_revision` | `1` | Increase it by one to write a changed SOPS value again |
| `postgres_passwords_revision` | `1` | Same, for the four role passwords |
| `depot_kv_password_revision` | `1` | Same, for the Valkey admin password |
| `tenant_secrets_revision` | `1` | Same, for the tenant files |
| `ca_key_revision` | `1` | Same, for the internal CA key |
| `oidc_secret_revision` | `1` | Same, for the client secret of the Keycloak client `plumbline` |

Terraform writes each secret with `data_wo`. Thus, the plan and the state do not hold it. A changed SOPS value needs an increase of its revision counter (h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L99-L107).

### 12.2.3 Namespaces, ServiceAccounts and RBAC

| Namespace | Pod Security | Content |
| --- | --- | --- |
| `plumbline-system` | enforce `restricted`, audit and warn `restricted` | `plumbline-controller`, `plumbline-pg`, the controller Secrets |
| `plumbline-jobs` | enforce `baseline`, audit and warn `restricted` (Section 12.6) | Job Pods and job Secrets |

The CNPG operator makes the instance Pods. Thus, no render shows them before the first apply. (Inference: CNPG instance Pods pass `restricted`.) The M1 deploy check verifies it: both instances start, and the events show no Pod Security refusal. If the check fails, the layer enforces `baseline` on `plumbline-system`. Layer 20 has the same choice (terraform/layers/20-openwebui/variables.tf:L26-L42).

Both namespaces get the default-deny ingress module (`terraform/modules/default-deny-ingress`).

| Object | Namespace | Rights |
| --- | --- | --- |
| ServiceAccount `plumbline-controller` | `plumbline-system` | Token mounted. The only Plumbline identity with Kubernetes rights. |
| Role and RoleBinding `plumbline-controller` | `plumbline-jobs` | Pods: `create`, `get`, `list`, `watch`, `delete`. `pods/log`: `get`. Secrets: `create`, `get`, `list`, `watch`, `delete`, `patch`. ResourceQuotas: `get`, `list`, `watch`, for the gate `quota` ([Section 5.8.3](05-execution.md)) |
| ClusterRole and ClusterRoleBinding `plumbline-controller-nodes` | cluster | Nodes: `get`, `list`, `watch`. Namespaces: `get` with `resourceNames: [plumbline-jobs]`, for the probe of the gate `kube-api` ([Section 4.9](04-discovery-scheduling.md), ADR-026) |
| ServiceAccount `plumbline-job` | `plumbline-jobs` | `automountServiceAccountToken: false`, no binding |

The Role, the ClusterRole, their bindings and the ServiceAccount `plumbline-job` come from the chart `plumbline-job-namespace` (Section 12.6.2). Layer 35 makes the two namespaces with their Pod Security labels.

The controller has no right in `plumbline` and `plumbline-system`. It reads its configuration and its secrets from mounted files. Thus, Plumbline cannot change its own deployment (`NFR-OPS-004`).

### 12.2.4 Secrets

The SOPS file has these keys. The repository `.sops.yaml` encrypts it to the infrastructure age key, as the other layers do.

```yaml
# terraform/layers/35-plumbline/secrets.sops.yaml (key layout; the values are encrypted)
github_app:
  private_key: <PEM of the GitHub App coderpunch-plumbline>
postgres:
  plumbline_migrate: <password>
  plumbline_controller: <password>
  plumbline_api: <password>
  plumbline_webhook: <password>
depot_kv:
  admin_password: <password>
ca:
  key: <PEM private key of the internal CA>
tenants:
  coderpunch:
    host_rules: <JSON array of Renovate host rules>
oidc:
  client_secret: <secret of the Keycloak client plumbline>
```

Terraform writes these Secrets:

| Secret | Namespace | Keys | Source | Read by |
| --- | --- | --- | --- | --- |
| `plumbline-github-app` | `plumbline-system` | `private-key.pem` | `github_app.private_key` | `plumbline-controller` only (EE-003) |
| `plumbline-pg-migrate`, `plumbline-pg-controller`, `plumbline-pg-api`, `plumbline-pg-webhook` | `plumbline-system` | `username`, `password` (type `kubernetes.io/basic-auth`) | `postgres.<role>` | CNPG (bootstrap and managed roles) |
| `plumbline-pgpass-controller` | `plumbline-system` | `pgpass` (libpq password file with the `plumbline_controller` and `plumbline_migrate` lines) | `postgres.*` | `plumbline-controller` |
| `plumbline-pgpass-api`, `plumbline-pgpass-webhook` | `plumbline` | `pgpass` | `postgres.plumbline_api`, `postgres.plumbline_webhook` | `plumbline-api`, `plumbline-webhook` |
| `plumbline-depot-kv-admin` | `plumbline-system` | `admin-password` | `depot_kv.admin_password` | `plumbline-controller` |
| `plumbline-depot-kv-acl` | `plumbline` | `users.acl` (the line `user default off` and the `user plumbline-admin` line with the SHA-256 of the password, [Section 6.2](06-depot.md)) | `depot_kv.admin_password` | `depot-kv` (`aclfile`, Section 12.4.3) |
| `plumbline-tenant-coderpunch` | `plumbline-system` | `host-rules.json` | `tenants.coderpunch.host_rules` | `plumbline-controller` |
| `plumbline-internal-ca` | `cert-manager` | `tls.crt` (from `plumbline-ca.crt`), `tls.key` | `ca.key` | cert-manager only |
| `plumbline-ui-oidc` | `plumbline` | `client-secret` | `oidc.client_secret` | Envoy Gateway |

The `pgpass` lines use the host `plumbline-pg-rw.plumbline-system.svc`, the port `5432` and the database `plumbline` ([Section 3.1](03-data-model.md)). Each role gets only its own lines. The key `pgpass` mounts at `/etc/plumbline/secrets/pg/pgpass`, and the chart sets `PGPASSFILE` to it ([Section 10.9](10-operations.md)).

The tenant host rules of coderpunch hold the GHCR read-only token (Section 12.9.6, Q8). The controller copies them into each job `config.json`. This is a residual risk that the owner accepted (Q8, [Section 11.7](11-security.md)).

The SealedSecrets of the Argo CD application are in Section 12.4.

### 12.2.5 Internal CA and certificates

The owner did not change the default of Q14: a new cert-manager CA issuer in layer 35. cert-manager runs in the namespace `cert-manager` (h3xinfra@d70d0fb:inventory/production/host_vars/k8s/certmanager.yml:L3). The cluster has an ACME `ClusterIssuer`, but no internal CA (J §4.2).

These rules apply (design decision):

1. The owner makes the CA key one time and keeps it in SOPS. The public certificate `plumbline-ca.crt` is a file in the layer. The job image has no CA of a deployment, and the product repository has no copy of this file (ADR-027). The controller reads the file from the ConfigMap `plumbline-ca` and writes its PEM text into each job Secret as the key `ca.crt`. The wrapper adds it to the CA bundle of the job at run time ([Section 5.3](05-execution.md), [Section 11.8.5](11-security.md)). Thus, a CA change needs no image build.
2. A `ClusterIssuer` of type `ca` reads the Secret `cert-manager/plumbline-internal-ca`. Only cert-manager can read that namespace. No Plumbline identity can read the key ([Section 11.8.5](11-security.md)).
3. No AppProject allows `Certificate` or `CertificateRequest`. Thus, only Terraform can ask this issuer for a certificate (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L48-L99).
4. The CA lifetime is 5 years and the leaf lifetime is 90 days (initial values of Section 11.8.5).

```yaml
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: plumbline-ca
spec:
  ca:
    secretName: plumbline-internal-ca     # in the cluster resource namespace cert-manager
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: plumbline-job-api
  namespace: plumbline
spec:
  secretName: plumbline-job-api-tls
  duration: 2160h                         # 90 days (initial)
  renewBefore: 720h                       # 30 days (initial)
  privateKey: {algorithm: ECDSA, size: 256, rotationPolicy: Always}
  dnsNames:
    - plumbline-api.plumbline.svc
    - plumbline-api.plumbline.svc.cluster.local
  issuerRef: {kind: ClusterIssuer, name: plumbline-ca}
```

| Certificate | Namespace | Secret | DNS names | User |
| --- | --- | --- | --- | --- |
| `plumbline-job-api` | `plumbline` | `plumbline-job-api-tls` | `plumbline-api.plumbline.svc` and the long form | `plumbline-api` port 8444 |
| `plumbline-depot-kv` | `plumbline` | `plumbline-depot-kv-tls` | `depot-kv.plumbline.svc` and the long form | `depot-kv` port 6379 |
| `plumbline-depot-http` | `plumbline` | `plumbline-depot-http-tls` | `depot-http.plumbline.svc` and the long form. `*.depot-http-headless.plumbline.svc` and the long form, for the Pod names of the replicas under the headless Service `depot-http-headless` ([Section 6.6](06-depot.md), ADR-027). | `depot-http` ports 8443 and 8445 |
| `plumbline-api-https` (optional) | `plumbline` | `plumbline-api-https-tls` | `plumbline-api.plumbline.svc` and the long form | The optional HTTPS listener of `plumbline-api` on port 8443 ([Section 11.8](11-security.md)), mounted with `api.secretMounts.httpsTls`. coderpunch does not use it, because Envoy Gateway terminates TLS of the UI route (U-45; design decision, ADR-038). |
| `plumbline-pg-server` | `plumbline-system` | `plumbline-pg-server-tls` (label `cnpg.io/reload`) | `plumbline-pg-rw`, `plumbline-pg-ro`, `plumbline-pg-r`, each also with `.plumbline-system` and `.plumbline-system.svc` (the CNPG example form) | `plumbline-pg` |

The PostgreSQL server certificate comes from the same CA (design decision). CNPG takes it through `spec.certificates.serverTLSSecret` (a Secret of type `kubernetes.io/tls` with `tls.crt` and `tls.key`) and `serverCASecret` (a Secret with the key `ca.crt`). The cert-manager example of CNPG sets both fields to the same Secret, as Section 12.2.7 does (CNPG documentation, `docs/src/certificates.md`, sections "Server certificates" and "Cert-manager example", accessed 2026-11-28). CNPG still makes and manages the client certificates. Thus, every client uses one CA file, `PGSSLROOTCERT=/etc/plumbline/ca/ca.crt`, with `PGSSLMODE=verify-full`.

Rules for a certificate renewal:

- The Certificate `plumbline-pg-server` sets `secretTemplate.labels` to `cnpg.io/reload: ""`. CNPG reloads a Secret with this label in the instances. Without the label, the owner must run `kubectl cnpg reload` (CNPG `docs/src/certificates.md`).
- The Go roles read a renewed certificate file without a restart ([Section 11.8.5](11-security.md)).
- `depot-kv` reads its certificate only at start ([Section 6.2](06-depot.md), Section 11.8.5). Thus, `depot-kv` must restart after each renewal of `plumbline-depot-kv-tls`. Section 12.4.2 gives the probe that does this. A restart loses only cache data (ADR-009). The controller then makes the ACL users again ([Section 10.1.3](10-operations.md)).
- Valkey 9.1.0 and later have the directive `tls-auto-reload-interval`. Its default `0` gives no reload (valkey-io/valkey `valkey.conf` at tag 9.1.0, L333-L341, accessed 2026-11-28). Tag 9.0.8 does not have it. With a pin of 9.1 or later and a value above `0`, `depot-kv` can read a renewed certificate without a restart. This needs a change of the configuration of Section 6.2. Until then, the restart rule applies.

Terraform also writes the ConfigMap `plumbline-ca` with the key `ca.crt` (the content of `plumbline-ca.crt`) into `plumbline-system` and `plumbline`. The roles mount it at `/etc/plumbline/ca/` (`server.internalCaFile`, [Section 9.2](09-configuration.md)).

### 12.2.6 Configuration file and ConfigMaps

All roles read the same YAML file ([Section 9.1](09-configuration.md)). The roles run in two namespaces with two deployers. Thus, the file has one source (design decision):

1. The source is `terraform/layers/35-plumbline/plumbline-config.yaml` in `h3xinfra-private`. Section 12.10 gives its content.
2. Terraform writes the ConfigMap `plumbline-config` with the key `config.yaml` into `plumbline-system` and `plumbline`. The content is the file, byte for byte.
3. The controller release sets the Pod annotation `checksum/config` to the SHA-256 of the file. A change restarts the controller with a rolling update.
4. `apps/plumbline/values.yaml` sets the same SHA-256 in `plumbline.config.checksum`. The chart puts it on the Pods of `plumbline-api`, `plumbline-webhook` and `depot-http`.
5. Both releases set `config.existingConfigMap: plumbline-config`. The chart then renders no ConfigMap of its own.

The reasons for this choice are these:

- The controller reads most sections of the file (Section 9.1). It is a Terraform release.
- The pool options that let job code run stay in the repository that owns the App key (ADR-016, TM-38 of [Section 11.5](11-security.md)).
- One file gives one hash. Each role logs the SHA-256 of its file at start and exports it in `plumbline_config_info` ([Section 10.4](10-operations.md)). Test ET-11 compares the values ([Section 13.2](13-testing-milestones.md)).

A configuration change has two steps, in the update order of Section 12.1.3. Apply layer 35 first. Then merge the new checksum in `h3xinfra-apps`. Between the two steps, the API, the webhook and `depot-http` run with the old file in memory. This is safe, because they read the file only at start.

The CI of `h3xinfra-private` runs `plumbline config check --file terraform/layers/35-plumbline/plumbline-config.yaml` ([Section 9.8](09-configuration.md)). The check needs no secret file. It needs the Plumbline binary of the deployed release (test DT-09). These rules apply (design decision):

1. The CI job runs the server image of `plumbline_image` in `versions.auto.tfvars`, with the same tag and digest. Thus, the check uses the schema of the release that the layer deploys, and one Renovate update changes both.
2. The command is `docker run --rm --network none -v "$PWD/terraform/layers/35-plumbline:/cfg:ro" <plumbline_image> config check --file /cfg/plumbline-config.yaml`. The ARC Kata runners have `dockerd` ([Section 13.1.2](13-testing-milestones.md)).
3. The image is private on GHCR. In the settings of the package `ghcr.io/coderpunch/plumbline`, "Manage Actions access" adds the repository `h3xinfra-private`. The CI job then signs in to GHCR with `GITHUB_TOKEN` and the permission `packages: read` (GitHub documentation "Configuring a package's access control and visibility", accessed 2026-11-28). The first CI run of M1 verifies the pull.
4. Before the change merges, the same CI gate verifies the GitHub artifact attestation of two kinds of digests (ADR-034, [Section 11.10](11-security.md)). These are the controller image digest of `plumbline_image` and the job image digest of each `pools[].image` in `plumbline-config.yaml`. The command is `gh attestation verify oci://<image>@sha256:<digest> --repo coderpunch/plumbline --signer-workflow <image workflow of coderpunch/plumbline>`. The package `ghcr.io/coderpunch/plumbline-job` gets the same "Manage Actions access" entry. A digest without a valid attestation stops `ci-ok` (tests DT-01 and DT-09).
### 12.2.7 CNPG cluster `plumbline-pg`

The cluster follows layer `20-openwebui` (terraform/layers/20-openwebui/main.tf:L62-L125):

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: plumbline-pg
  namespace: plumbline-system
spec:
  instances: 2                                  # ADR-003
  imageName: ghcr.io/cloudnative-pg/postgresql:<postgresql_image>   # PostgreSQL 18.x; 19 is blocked (ctx)
  resources:                                    # initial; not measured (Section 3.9)
    requests: {cpu: "1", memory: 1Gi}
    limits: {cpu: "1", memory: 1Gi}
  affinity:
    podAntiAffinityType: required
    topologyKey: kubernetes.io/hostname
    nodeAffinity:
      preferredDuringSchedulingIgnoredDuringExecution:
        - weight: 100
          preference:
            matchExpressions:
              - {key: h3xinfra.io/kata-ci, operator: NotIn, values: ["true"]}
  bootstrap:
    initdb:
      database: plumbline
      owner: plumbline_migrate
      secret: {name: plumbline-pg-migrate}
  managed:
    roles:
      - {name: plumbline_migrate, login: true, ensure: present, passwordSecret: {name: plumbline-pg-migrate}}   # for a password change (Section 11.3.3)
      - {name: plumbline_controller, login: true, ensure: present, passwordSecret: {name: plumbline-pg-controller}}
      - {name: plumbline_api, login: true, ensure: present, passwordSecret: {name: plumbline-pg-api}}
      - {name: plumbline_webhook, login: true, ensure: present, passwordSecret: {name: plumbline-pg-webhook}}
  certificates:                                 # CNPG docs/src/certificates.md, cert-manager example
    serverTLSSecret: plumbline-pg-server-tls
    serverCASecret: plumbline-pg-server-tls
  storage:
    storageClass: longhorn
    size: 10Gi                                  # initial; not measured (Section 3.9)
```

- The resource has `prevent_destroy`. A destroy of the `Cluster` deletes its PVCs (terraform/layers/20-openwebui/main.tf:L116-L120).
- The node preference keeps the database off the Kata nodes when a node without Kata has room. A VM escape gives root on a Kata node (r3 §6). The anti-affinity keeps the two instances on two nodes. The untainted nodes without the Kata label are only `h3xpi04` and `h3xpi05` (Section 12.2.8).
- The CNPG API has the fields `affinity.nodeAffinity`, `affinity.podAntiAffinityType` and `managed.roles[].ensure`, `.login` and `.passwordSecret` (cloudnative-pg `api/v1/cluster_types.go`, `main`, accessed 2026-11-28).
- Migration `0001` grants the table rights of [Section 3.2.2](03-data-model.md). The managed roles only give the logins.
- `plumbline_migrate` is the owner of the bootstrap and also a managed role. Thus, CNPG sets a changed password of each of the four roles ([Section 11.3.3](11-security.md), ADR-034). (Inference: CNPG accepts the bootstrap owner in `managed.roles`. The M1 deploy check verifies it. Else, the entry goes, and the `ALTER ROLE` step of Section 11.3.3 applies.)

### 12.2.8 Controller release

`helm_release.controller` installs the vendored chart with these values. The chart sets the other parts off.

```yaml
# terraform/layers/35-plumbline/controller-values.yaml (static part)
fullnameOverride: plumbline
config:
  existingConfigMap: plumbline-config
controller:
  enabled: true
  replicas: 2                        # one leader (ADR-005)
  nodeSelector:
    kubernetes.io/arch: arm64        # never a Kata node (NFR-SEC-009)
  affinity:
    podAntiAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        - topologyKey: kubernetes.io/hostname
          labelSelector:
            matchLabels: {app.kubernetes.io/name: plumbline-controller}
  strategy:                          # two replicas, a required anti-affinity and two nodes: no surge Pod
    type: RollingUpdate
    rollingUpdate: {maxSurge: 0, maxUnavailable: 1}
  priorityClassName: h3xinfra-app-background
  resources:                         # initial; the pilot measures them
    requests: {cpu: 100m, memory: 256Mi, ephemeral-storage: 64Mi}
    limits: {cpu: "1", memory: 512Mi, ephemeral-storage: 256Mi}
  secretMounts:
    githubAppKey: plumbline-github-app
    pgpass: plumbline-pgpass-controller
    depotKvAdmin: plumbline-depot-kv-admin
    tenants:
      coderpunch: plumbline-tenant-coderpunch
  caConfigMap: plumbline-ca
api: {enabled: false}
webhook: {enabled: false}
depotKv: {enabled: false}
depotHttp: {enabled: false}
podDisruptionBudget: {enabled: false}
serviceMonitors: {enabled: true, namespaces: [plumbline-system, plumbline]}
prometheusRules: {enabled: true, namespace: monitoring, depotAlerts: true, labels: {app.kubernetes.io/part-of: kube-prometheus-stack, release: h3xinfra-monitoring-main}}   # depotAlerts: the depot runs from M2
grafanaDashboard: {enabled: true, namespace: monitoring, folder: Plumbline}
```

`controller.tf` adds these values from Terraform ([Section 10.9](10-operations.md)): `image.tag` (the image), `controller.env.PLUMBLINE_GITHUB_APP_ID` (the App ID), `controller.dispatchEnabled` (from `dispatch_enabled`) and `config.checksum`.

- The controller runs on the arm64 nodes, away from the Kata nodes. The ARC controller uses the same rule for its App key (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/controller-values.yaml:L41-L44).
- The arm64 agent nodes are `h3xpi04` and `h3xpi05` (inventory/production/hosts.yml:L24-L56). The server nodes `h3xpi01` to `h3xpi03` have the taint `CriticalAddonsOnly=true:NoSchedule` (inventory/production/group_vars/k3s_cluster/main.yml:L26-L27). The controller has no toleration. Thus, the anti-affinity puts one replica on `h3xpi04` and one on `h3xpi05`. If one of them is down, the second replica stays `Pending`. The leader on the other node continues.
- The chart value `controller.strategy` is the Deployment `strategy` of the controller. Its default is the Kubernetes default rolling update ([Section 10.9](10-operations.md), ADR-027). This release sets it to `RollingUpdate` with `maxSurge: 0` and `maxUnavailable: 1`. A deployment with a required anti-affinity and only as many controller nodes as replicas must set these values, or the update cannot finish. With the required anti-affinity and two nodes, a surge Pod has no node. Thus, an update stops one replica, starts its new Pod on the same node, and then does the same for the second replica.
- The PriorityClass `h3xinfra-app-background` (value 10000) is above the job Pods (`plumbline-job`, value 1000, Section 12.6) (h3xinfra@d70d0fb:playbooks/01-priorityclasses/standup.yml:L48-L61). Under node pressure, the kubelet first evicts Pods whose use is above their requests. Then it uses the priority (Kubernetes documentation "Node-pressure Eviction"). Thus, between two Pods above their requests, the kubelet evicts the job Pod first.
- The release has the chart parts for monitoring (Section 12.7). The AppProject of `plumbline` does not allow these kinds.
- The block shows the state at the end of M2: `prometheusRules.depotAlerts: true`. M1 had no depot ([Section 13.4.3](13-testing-milestones.md)). Thus, the M1 release set `depotAlerts: false`, because the `PlumblineDepot*` alerts fire all the time without a depot. The chart file `ci/h3xinfra-controller-values.yaml` has the same value as the block. (Design decision, ADR-036.)

Sources: ADR-038; ADR-003, ADR-005, ADR-007, ADR-008, ADR-013, ADR-016, ADR-020, ADR-026, ADR-027, ADR-034, ADR-036; Q8, Q14; U-39; r3 §6; J §4.2; Section 4.9; Section 5.3, Section 10.9, Section 11.3.3, Section 11.10, Section 13.4.2; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/ (README.md, backend.tf, versions.tf, chart-digests.tf, controller-values.yaml:L41-L44); h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L99-L107; terraform/layers/20-openwebui/main.tf:L62-L125, variables.tf:L26-L42, versions.auto.tfvars:L4-L7; inventory/production/hosts.yml:L12-L56; inventory/production/group_vars/k3s_cluster/main.yml:L26-L27; h3xinfra@d70d0fb:inventory/production/host_vars/k8s/certmanager.yml:L3; h3xinfra@d70d0fb:playbooks/01-priorityclasses/standup.yml:L48-L61; CNPG `docs/src/certificates.md` and `api/v1/cluster_types.go` (`main`, accessed 2026-11-28); valkey-io/valkey `valkey.conf` at tags 9.0.8 and 9.1.0; Kubernetes documentation "Node-pressure Eviction"; GitHub documentation "Configuring a package's access control and visibility" (accessed 2026-11-28); Section 3.1, Section 3.2.2, Section 5.8.3, Section 6.2, Section 9.1, Section 9.8, Section 10.1, Section 11.8.5, Section 13.1.

## 12.3 Layer `32-gitops` changes and the AppProject `h3xinfra-plumbline`

### 12.3.1 Namespace entry

`gitops.auto.tfvars` gets one entry. The entry adds the namespace, its Pod Security labels, its project label and the three GitOps quotas (h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L26-L27, L481-L487).

```hcl
  # Plumbline: plumbline-api, plumbline-webhook, depot-kv, depot-http
  # (h3xinfra-apps apps/plumbline). Layer 35-plumbline owns the controller,
  # the database, the UI route, the ConfigMap and the TLS and database
  # Secrets in this namespace. Pods: 7 (limit 10). Longhorn: 2 x 20Gi for
  # depot-http (initial, Section 6.6).
  plumbline = {
    project          = "plumbline"
    hostnames        = ["plumbline.app.h3x.cat"]
    longhorn_storage = "40Gi"
  }
```

- The project `plumbline` is `restricted`. All Plumbline images run as non-root ([Section 11.4.3](11-security.md)).
- The default Pod limit of 10 applies. The application has 7 Pods. The chart keeps the Kubernetes default strategy for the three Deployments of this namespace ([Section 10.9](10-operations.md), ADR-027). Thus, a rolling update adds one Pod for each Deployment at a time (`maxSurge` of 25 %, rounded up), and the namespace has at most 10 Pods. The StatefulSet `depot-http` adds no Pod. Only the controller release of layer 35 sets `maxSurge: 0`, through the chart value `controller.strategy` (Section 12.2.8).
- The hostname list is the only list of route names that the namespace can use. It also covers the UI route of layer 35, because the admission policy checks every client (README.md:L403-L406).

### 12.3.2 Code changes

| File | Change |
| --- | --- |
| `terraform/layers/32-gitops/main.tf` | `project_names` gets `plumbline = "h3xinfra-plumbline"` (main.tf:L31-L35) |
| `terraform/layers/32-gitops/variables.tf` | The project validation accepts `plumbline` (variables.tf:L114-L115). Project `plumbline` must be `restricted` (the rule of L136-L137). |
| `terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml` | A kind list for `h3xinfra-plumbline` (below). A project without a list fails the render (L97-L98). |
| `terraform/layers/32-gitops/gitops.auto.tfvars` | The entry of Section 12.3.1 |
| `terraform/layers/32-gitops/README.md` | The new project and its kinds |
| `tests/helm/test_gitops.py`, `terraform/layers/32-gitops/tests/gitops.tftest.hcl` | The kind list, the namespace labels, the quotas (test DT-07) |

```yaml
  {{- else if eq $name "h3xinfra-plumbline" }}
  # Plumbline: the API, the webhook and the depot. Layer 35-plumbline owns
  # the controller, the CNPG Cluster, the UI route and SecurityPolicy, the
  # ConfigMap plumbline-config, the TLS and database Secrets, and all objects
  # of plumbline-jobs. No core Secret, RBAC, Gateway policy, cert-manager,
  # monitoring, PodDisruptionBudget, ResourceQuota or Argo CD kind.
  namespaceResourceWhitelist:
    - {group: "", kind: ConfigMap}
    - {group: "", kind: Service}
    - {group: "", kind: ServiceAccount}
    - {group: "", kind: PersistentVolumeClaim}
    - {group: apps, kind: Deployment}
    - {group: apps, kind: StatefulSet}
    - {group: networking.k8s.io, kind: NetworkPolicy}
    - {group: cilium.io, kind: CiliumNetworkPolicy}
    - {group: gateway.networking.k8s.io, kind: HTTPRoute}
    - {group: bitnami.com, kind: SealedSecret}
    # View only: Deployment -> ReplicaSet -> Pod, StatefulSet -> Pod.
    - {group: apps, kind: ReplicaSet}
    - {group: "", kind: Pod}
```

### 12.3.3 Policies that apply to `plumbline`

These current policies of layer 32 apply to every GitOps namespace. Thus, they also apply to `plumbline` (README.md:L403-L459):

| Policy | Effect on `apps/plumbline` |
| --- | --- |
| `h3xinfra-gitops-h3xinfra-apps` | An HTTPRoute lists only `plumbline.app.h3x.cat` and attaches only to the `https-app` listener. Services are `ClusterIP`. A Deployment or StatefulSet has at most 2 replicas, the PriorityClass `h3xinfra-app-background` or none, no tolerations and no `nodeName`. PVCs use the StorageClass `longhorn`. |
| `h3xinfra-gitops-pods` | The baseline rules by CEL, the allowed volume types, and no `runtimeClassName` |
| `h3xinfra-gitops-pvc-delete` | No Argo CD identity can delete the `depot-http` PVCs |
| `h3xinfra-gitops-view-only-kinds` | Git cannot create a Pod or a ReplicaSet |
| ResourceQuotas | 10 Pods, no platform PriorityClass, 40Gi of Longhorn requests |

The policy `h3xinfra-gitops-h3xinfra-apps` checks only the PriorityClass, the replicas, the tolerations and `nodeName` of a workload. It has no rule for `nodeSelector` or `affinity` (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-admission.yaml:L148-L162). The policy `h3xinfra-gitops-pods` also has no rule for these fields outside `gha-runners` (gitops-pods.yaml:L1-L45, L121-L227). Thus, `depot-kv`, `depot-http` and the other Pods of `apps/plumbline` can use a preferred node affinity away from `h3xinfra.io/kata-ci=true` (Section 12.4.3). This answers open technical item 8 of design.md Part F.

`plumbline-jobs` is not a GitOps namespace. Thus, no GitOps policy binds there, and Argo CD cannot create Pods there (ADR-020).

Sources: ADR-020, ADR-027; Section 10.9; design.md Part F (item 8); h3xinfra-private@ed707d8:terraform/layers/32-gitops/README.md:L26-L27, L45, L50-L52, L351-L459, L481-L489; h3xinfra-private@ed707d8:terraform/layers/32-gitops/main.tf:L31-L35; h3xinfra-private@ed707d8:terraform/layers/32-gitops/variables.tf:L114-L137; h3xinfra-private@ed707d8:terraform/layers/32-gitops/gitops.auto.tfvars:L26-L106; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L38-L101; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-admission.yaml:L148-L162; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-pods.yaml:L1-L45, L121-L227.

## 12.4 Argo CD application `apps/plumbline`

### 12.4.1 Layout

The application follows the rules of `h3xinfra-apps` (h3xinfra-apps@9258439:charts/README.md:L1-L90):

```text
charts/plumbline/            the Plumbline chart, vendored from oci://ghcr.io/coderpunch/charts/plumbline:<version>
charts/plumbline/VENDORED.md source, version, sha256 of the archive, list of changes (none)
apps/plumbline/Chart.yaml    umbrella chart "plumbline"; one dependency: file://../../charts/plumbline
apps/plumbline/values.yaml   values of the dependency; no secrets
apps/plumbline/templates/    the SealedSecrets of the application and the HTTPRoute plumbline-webhook (plain YAML)
```

- `scripts/check-apps.py` refuses a remote chart dependency (h3xinfra-apps@9258439:scripts/check-apps.py:L56-L62). Thus, the owner vendors the chart, as `charts/mailu`. `charts/README.md` describes the Mailu fork in its own section (charts/README.md:L85-L90). The Plumbline chart gets a section of the same kind. It names the differences from the rules: `spec.replicas` (Section 12.4.3) and the vendored source.
- "Templates for `Secret`, `HTTPRoute`, `SecurityPolicy` and `PersistentVolume` do not belong in these charts" (charts/README.md:L71-L77). Thus, the chart value `webhookRoute.enabled` is `false`. The HTTPRoute `plumbline-webhook` of Section 12.5.1 is a plain file in `apps/plumbline/templates/`, as `apps/reports/httproute.yaml` is a plain file (h3xinfra-apps@9258439:apps/reports/). The line of `apps/<ns>/templates/` in charts/README.md:L13 must name this file.
- `charts/<chart>/Chart.yaml` must have no dependencies (check-apps.py:L66-L67). The Plumbline chart has none.
- `releaseName` and `fullnameOverride` are both `plumbline`. The chart names the components `plumbline-api`, `plumbline-webhook`, `depot-kv` and `depot-http` (ADR-019).
- The images are `<tag>@sha256:<index digest>` in `image` blocks of `values.yaml`. The helm-values manager of Renovate updates them (charts/README.md:L61-L66).

```yaml
# apps/plumbline/Chart.yaml
apiVersion: v2
name: plumbline
description: Plumbline, an orchestrator for Renovate (API, webhook, depot)
version: 0.1.0
dependencies:
  - name: plumbline
    version: <chart version>
    repository: file://../../charts/plumbline
```

### 12.4.2 Values

```yaml
# apps/plumbline/values.yaml
plumbline:
  releaseName: plumbline
  fullnameOverride: plumbline
  image:
    repository: ghcr.io/coderpunch/plumbline
    tag: <version>@sha256:<index digest>
  config:
    existingConfigMap: plumbline-config          # layer 35 writes it (Section 12.2.6)
    checksum: <sha256 of plumbline-config.yaml>
  caConfigMap: plumbline-ca
  controller: {enabled: false}                   # layer 35
  podDisruptionBudget: {enabled: false}          # h3xinfra rule (EE-244)
  serviceMonitors: {enabled: false}              # not an AppProject kind; layer 35 has them
  prometheusRules: {enabled: false}
  priorityClassName: h3xinfra-app-background
  preferNonKataNodes: true                       # all four components: preferred node affinity NotIn h3xinfra.io/kata-ci=true
  api:
    enabled: true
    replicas: 2
    resources:                                   # initial; the pilot measures them
      requests: {cpu: 100m, memory: 256Mi, ephemeral-storage: 64Mi}
      limits: {cpu: "1", memory: 2048Mi, ephemeral-storage: 1Gi}  # above the sum of Section 10.2.5; 1Gi for the OSV spool (ADR-039)
    secretMounts:
      pgpass: plumbline-pgpass-api
      apiSecrets: plumbline-api-secrets
      jobApiTls: plumbline-job-api-tls
      depotHttpAdmin: plumbline-depot-http-admin
    podAnnotations:
      checksum/sealedsecret-plumbline-api-secrets: <checksum>
      checksum/sealedsecret-plumbline-depot-http-admin: <checksum>
  webhook:
    enabled: true
    replicas: 2
    resources:
      requests: {cpu: 50m, memory: 64Mi, ephemeral-storage: 16Mi}
      limits: {cpu: 500m, memory: 256Mi, ephemeral-storage: 64Mi}
    secretMounts:
      pgpass: plumbline-pgpass-webhook
      webhookSecret: plumbline-webhook-secret
    podAnnotations:
      checksum/sealedsecret-plumbline-webhook-secret: <checksum>
  depotKv:
    enabled: true
    image:
      repository: docker.io/valkey/valkey
      tag: <tag>@sha256:<index digest>
    maxmemory: 1gb                               # initial (Section 6.2); L1 memory measurement
    resources:
      requests: {cpu: 100m, memory: 1280Mi}
      limits: {cpu: "1", memory: 2048Mi}
    aclSecret: plumbline-depot-kv-acl
    tlsSecret: plumbline-depot-kv-tls
    restartOnCertificateChange: true             # liveness probe below; Valkey reads its certificate only at start
  depotHttp:
    enabled: true
    replicas: 2
    storage: {storageClass: longhorn, size: 20Gi}   # initial (Section 6.6)
    resources:
      requests: {cpu: 100m, memory: 128Mi, ephemeral-storage: 64Mi}
      limits: {cpu: "1", memory: 512Mi, ephemeral-storage: 256Mi}
    secretMounts:
      tls: plumbline-depot-http-tls
      adminToken: plumbline-depot-http-admin
      mergeConfidenceKey: ""                     # empty: no Mend key (OD-4); later plumbline-mc-key
    egressHosts:                                 # toFQDNs list of Section 12.4.5
      - github.com
      - release-assets.githubusercontent.com
      - objects.githubusercontent.com
      - containerbase.github.io
      - nodejs.org
      - osv-vulnerabilities.storage.googleapis.com   # OSV export for the remediate scan (Section 4.11)
      - developer.mend.io                        # Merge Confidence upstream (ADR-024)
    podAnnotations:
      checksum/sealedsecret-plumbline-depot-http-admin: <checksum>
  webhookRoute:
    enabled: false                               # plain YAML in apps/plumbline/templates/ (Section 12.4.1)
```

All resource values are initial. The M1 pilot measures the memory and CPU use of each container. Then the owner sets the values. Test MT-10 records the free capacity of the Kata nodes.

`depot-kv` runs as the user `valkey` (UID 999) with `readOnlyRootFilesystem: true` and no persistence (ADR-009). The entrypoint of the upstream image does the `chown` step only as root. As another user, it only warns if `/data` is not writable (valkey-io/valkey-container `docker-entrypoint.sh` and `9.1/debian/Dockerfile`, `mainline`, accessed 2026-11-28). (Inference: Valkey writes nothing to `/data` with `save ""` and AOF off. The M2 start check verifies it.) The start check of M2 is the `kind` deployment of `depot-kv` in test KT-06: the chart runs the pinned image with `readOnlyRootFilesystem: true`, the user 999 and the `cmp` liveness check. On 9.0.8, `sh`, `cmp` and the user 999 exist (ADR-036).

The chart also sets the variable `JE_MALLOC_CONF` and the two sysctls of [Section 6.2](06-depot.md) for `depot-kv` (ADR-040). `net.ipv4.tcp_rmem` and `net.ipv4.tcp_wmem` are safe sysctls since Kubernetes 1.32. Thus the Pod Security level of the namespace and the kubelet allow them without a change, and the chart needs Kubernetes 1.33 or later. A policy of the cluster that forbids `spec.securityContext.sysctls` must allow these two for `depot-kv`. The start check of KT-06 covers both settings.

`restartOnCertificateChange: true` gives `depot-kv` these parts (design decision; the rule of Section 12.2.5):

- The container command copies `/tls/tls.crt` to `/run/depot-kv/tls.crt.loaded` (an `emptyDir` with `medium: Memory`). Then it starts `valkey-server` with `exec`.
- A liveness probe runs `cmp -s /tls/tls.crt /run/depot-kv/tls.crt.loaded` each 60 s, with `failureThreshold: 3`. After cert-manager writes a renewed certificate into the Secret, the kubelet updates the mounted file. This needs a Secret volume without `subPath`, because the kubelet does not update a `subPath` mount (Kubernetes documentation "Secrets"). The probe then fails, and the kubelet restarts the container.
- The readiness probe stays the TCP check on port 6379 ([Section 10.1.4](10-operations.md)).
- (Inference: the Debian image has `sh` and `cmp`, because `diffutils` is an essential package. The M2 start check verifies it.)

The Mend key Secret `plumbline-mc-key` goes only into the `depot-http` Pods (OD-4, ADR-024). `depot-http` reads it from `/etc/plumbline/mc/key` (`PLUMBLINE_MC_KEY_FILE`, `depot.mergeConfidence.keyFile` of [Section 9.2](09-configuration.md)). No other Pod template, no job Secret and no ConfigMap names it. Test DT-05 checks the render, and test ST-18 checks the job Secrets ([Section 13.2](13-testing-milestones.md)). After the owner adds the key, the `depot-http` Pods also get the annotation `checksum/sealedsecret-plumbline-mc-key`. Thus, a new key restarts `depot-http`, which reads the key only at start ([Section 6.12](06-depot.md)).

### 12.4.3 Components

| Component | Kind | Replicas | Ports | Volumes | Placement |
| --- | --- | --- | --- | --- | --- |
| `plumbline-api` | Deployment | 2 | 8080, 8444 (TLS), 9090 | ConfigMaps `plumbline-config`, `plumbline-ca`; Secrets `plumbline-pgpass-api`, `plumbline-api-secrets`, `plumbline-job-api-tls`, `plumbline-depot-http-admin` | Spread over nodes; prefers nodes without Kata |
| `plumbline-webhook` | Deployment | 2 | 8080, 9090 | ConfigMap `plumbline-config`, `plumbline-ca`; Secrets `plumbline-pgpass-webhook`, `plumbline-webhook-secret` | Spread over nodes; prefers nodes without Kata |
| `depot-kv` | Deployment | 1 | 6379 (TLS) | ConfigMap `depot-kv` (`valkey.conf` of Section 6.2 without the `user` lines, plus `aclfile`); Secrets `plumbline-depot-kv-acl` (`user default off` and the admin line), `plumbline-depot-kv-tls`; `emptyDir` `/run/depot-kv` | Prefers nodes without Kata (ADR-009) |
| `depot-http` | StatefulSet | 2 | 8443, 8445 (TLS), 9090 | PVC `cache` (20Gi each); Secrets `plumbline-depot-http-tls`, `plumbline-depot-http-admin`; `plumbline-mc-key` only after the owner adds a Mend key | Spread over nodes; prefers nodes without Kata |

`depot-kv` and `depot-http` must prefer nodes without the label `h3xinfra.io/kata-ci=true` ([Section 6.2](06-depot.md)). The chart renders this block for each component (`preferNonKataNodes: true`):

```yaml
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        preference:
          matchExpressions:
            - {key: h3xinfra.io/kata-ci, operator: NotIn, values: ["true"]}
```

The GitOps admission policies allow this block (Section 12.3.3). `NotIn` also matches a node without the label. The untainted nodes without the Kata label are `h3xpi04` and `h3xpi05` (Section 12.2.8). When they have no room, the scheduler can still use a Kata node. That placement is a residual risk for the Mend key ([Section 11.7](11-security.md)).

The ACL lines are only in the ACL file. Users in the configuration file and an `aclfile` "are mutually incompatible, so Valkey will ask you to use one or the other" (https://valkey.io/topics/acl/, accessed 2026-11-28). [Section 6.2](06-depot.md) shows the lines in one file. The deployment splits them, because the admin line holds a password hash and goes into a Secret.

The chart sets `replicas` on the three components with two replicas. The rule "No `spec.replicas`" of `h3xinfra-apps` keeps a manual scale to 0 through Argo CD self-heal (charts/README.md:L78-L79). Plumbline needs two replicas for its availability (ADR-020). Thus, `charts/README.md` must name this exception. To stop a component, change its value in Git.

The StatefulSet `depot-http` writes its claim template in the form that the API server stores. The template carries only `metadata.name` (check-apps.py rules 9 and 10).

### 12.4.4 SealedSecrets

| SealedSecret | Keys | Content | Mounted by |
| --- | --- | --- | --- |
| `plumbline-webhook-secret` | `secret` | The webhook secret, 32 bytes or more. The owner puts the same value into the App settings. | `plumbline-webhook` |
| `plumbline-api-secrets` | `server-secret`, `session-key`, `encryption-key` | The EE API secret, and two keys from `openssl rand -hex 32` ([Section 9.3](09-configuration.md)) | `plumbline-api` |
| `plumbline-depot-http-admin` | `admin-token` | 32 bytes or more | `plumbline-api`, `depot-http` |
| `plumbline-mc-key` | `key` | The Mend key. Only after the owner adds one (OD-4). | `depot-http` only |

The chart mounts each key at the default path of its file key in [Section 9.2](09-configuration.md) (ADR-027). Thus, `plumbline-config.yaml` sets none of these paths.

| Secret | Key | File key | Path in the Pod |
| --- | --- | --- | --- |
| `plumbline-webhook-secret` | `secret` | `webhook.secretFile` | `/etc/plumbline/secrets/webhook/secret` |
| `plumbline-api-secrets` | `server-secret` | `api.serverSecretFile` | `/etc/plumbline/secrets/api/server-secret` |
| `plumbline-api-secrets` | `session-key` | `ui.sessionKeyFile` | `/etc/plumbline/secrets/ui/session-key` |
| `plumbline-api-secrets` | `encryption-key` | `ui.encryptionKeyFile` | `/etc/plumbline/secrets/ui/encryption-key` |
| `plumbline-depot-http-admin` | `admin-token` | `depot.http.adminTokenFile` | `/etc/plumbline/secrets/depot-http/admin-token` |
| `plumbline-mc-key` | `key` | `depot.mergeConfidence.keyFile` | `/etc/plumbline/mc/key` |

The Secret `plumbline-api-secrets` has keys for two directories. The chart mounts it as two volumes with `items`: the key `server-secret` under `/etc/plumbline/secrets/api/`, and the keys `session-key` and `encryption-key` under `/etc/plumbline/secrets/ui/`. No mount uses `subPath`.

Seal each value offline with the sealing certificate of layer 32 (`.sealed-secrets/cert.pem` in `h3xinfra-apps`). Use strict scope. Put the checksum of each SealedSecret into the Pod annotations (check-apps.py rule 5).

`scripts/check-apps.py` rule 4 needs each Secret that a Pod mounts to be a SealedSecret of the application or a platform Secret (check-apps.py:L45-L52, L184). The Plumbline Pods also mount Secrets of Terraform and cert-manager. Thus, `PLATFORM_SECRETS` gets this entry:

```python
PLATFORM_SECRETS = {
    "mailu": ("h3xinfra-mailu-pre-certificate",),
    # Layer 35-plumbline (Terraform) and its cert-manager Certificates.
    "plumbline": ("plumbline-pgpass-api", "plumbline-pgpass-webhook", "plumbline-depot-kv-acl",
                  "plumbline-depot-kv-tls", "plumbline-depot-http-tls", "plumbline-job-api-tls"),
}
```

### 12.4.5 Network policies of `plumbline`

The namespace gets a default-deny NetworkPolicy, as `apps/reports` has (h3xinfra-apps@9258439:apps/reports/networkpolicy.yaml:L1-L12). Each component then gets one CiliumNetworkPolicy. Cross-namespace peers must name `k8s:io.kubernetes.pod.namespace` (networkpolicy.yaml:L14-L17).

| Component | Ingress (port: peers) | Egress (port: peers) |
| --- | --- | --- |
| `plumbline-webhook` | 8080: Envoy Gateway Pods of `h3xinfra-gateway-pre-shared`; host (probes). With an HTTPS configuration also the port `https` ([Section 10.1.4](10-operations.md)). 9090: Prometheus. | 53: kube-dns. 5432: `plumbline-pg` instances in `plumbline-system`. |
| `plumbline-api` | 8080: Envoy Gateway Pods; host (probes). With an HTTPS configuration also the port `https` (Section 10.1.4). 8444: `plumbline-job` Pods in `plumbline-jobs`. 9090: Prometheus. | 53: kube-dns with the DNS rule. 5432: `plumbline-pg`. 8443 and 8445: `depot-http`. 10443: Envoy Gateway Pods (Keycloak JWKS through the Gateway, as `apps/reports`). 443: `api.github.com` and `github.com` by `toFQDNs` (RBAC calls, GitHub sign-in). The entries of `api.egressHosts` by `toFQDNs`, each on its port ([Section 10.9.4](10-operations.md)). |
| `depot-kv` | 6379: `plumbline-job` Pods in `plumbline-jobs`; `plumbline-controller` in `plumbline-system`. | None |
| `depot-http` | 8443: `plumbline-job` Pods; `plumbline-controller` (`/readyz`); `plumbline-api` (OSV, [Section 4.11](04-discovery-scheduling.md)). 8445: `plumbline-api`. 9090: Prometheus. Host (probes). | 53: kube-dns with the DNS rule. 443 by `toFQDNs` `matchName`, only to the names of `depotHttp.egressHosts`. These are each `host` and each `redirectTargets` entry of `depot.http.hosts` ([Section 6.6](06-depot.md)). The list also has `osv-vulnerabilities.storage.googleapis.com` for the OSV export and `developer.mend.io` for the Merge Confidence pass-through (ADR-024). |

Rules for the policies:

- `plumbline-api` port 8080 accepts only the Envoy Gateway Pods and the host. coderpunch has no machine API client in the cluster today. A new EE API client needs its own peer in this policy, or a LAN route ([Section 8.8](08-auth-rbac-ui.md)). The internet route carries no machine API path (Section 12.5.1).
- Each Plumbline role (`plumbline-webhook`, `plumbline-api`, `plumbline-controller`, `depot-http`) accepts TCP 9090 only from Prometheus. `depot-kv` has no metrics port. The controller reads its `INFO` ([Section 10.1.3](10-operations.md)).
- `plumbline-controller` and `plumbline-api` reach each `depot-http` replica by its Pod name under the headless Service `depot-http-headless` ([Section 6.6](06-depot.md), ADR-027). The controller uses port 8443 (`/readyz` of each replica). `plumbline-api` uses ports 8443 and 8445 of each replica. The policies select the Pods by label. Thus, the same rules allow the Service address and each Pod address, and port 8445 stays for `plumbline-api` only.
- `depot-http` is a runc Pod. Thus, `toFQDNs` works for it without test T6. The DNS rule on kube-dns is necessary, because `toFQDNs` learns the addresses from it (h3xinfra-apps@9258439:apps/reports/networkpolicy.yaml:L56-L67).
- `plumbline-api` also gets egress by `toFQDNs` to the entries of `api.egressHosts`, whatever the log store ([Section 10.9.4](10-operations.md)). An entry is `host` or `host:port`. A host without a port takes the port of the S3 endpoint with `logStore.type: s3`, else 443. The chart renders one `toFQDNs` rule for each port. With `logStore.type: s3` and `networkPolicies.enabled`, the render checks the S3 host of the inline configuration on the port of the endpoint. The render fails when the "Covered" rule of Section 10.9.4 does not cover this host and port. An entry of `api.egressHosts` covers it. For a host `<service>.<namespace>.svc` or `<service>.<namespace>.svc.cluster.local`, an `api.egressEndpoints` entry with that namespace and port also covers it. When the inline configuration gives no S3 host, the render fails when `api.egressHosts` and `api.egressEndpoints` are both empty. When the host of `logStore.s3.endpoint` is an IPv4 address, the render fails, because neither list can cover it. (Design decision, ADR-037, ADR-038, ADR-039.)
- An OIDC issuer outside the cluster also belongs in `api.egressHosts`. `plumbline-api` reads its discovery and its JWKS, and in the mode `oidc` it also calls its token endpoint ([Section 8.5](08-auth-rbac-ui.md)). The event sinks use the same list: the host and port of `events.http.url`, and each broker of the Kafka sink (port 9092 if the broker has no port). A sink in the cluster needs an entry of `api.egressEndpoints` instead, because `toFQDNs` does not match a Service of the cluster. With an inline configuration, the chart render fails for a sink that the lists do not cover ([Section 10.9.4](10-operations.md), ADR-039). The h3x deployment needs no entry for its issuer: `plumbline-api` reaches Keycloak through the Gateway on port 10443 (the egress row of `plumbline-api` above). (Design decision, ADR-038.)
- The list `depotHttp.egressHosts` must contain the hosts of `plumbline-config.yaml`. If a host is not in the list, the request fails closed: the upstream connection times out, and `depot-http` answers `502` or `504`. No other workload gets the access. Inspection IN-17 compares the two lists at each change. The address guard of Section 6.6 stays as a second control. For the Merge Confidence upstream, it is the smaller guard of Section 6.6, which allows the private ranges, so the stub server of ET-14 in the test namespace is reachable (ADR-039).
- `api.egressEndpoints` and `depotHttp.egressEndpoints` add egress to a peer in the cluster: each entry has a namespace, the labels of the Pods and the ports, and the chart renders one `toEndpoints` rule for it. The stub Mend server of ET-14 and a sink in the cluster use them, because `toFQDNs` does not match a Service of the cluster. The coderpunch values have no entry outside the test windows of ET-14 (Section 12.6.5). (Design decision, ADR-039.)

The peer labels are these:

| Peer | Labels |
| --- | --- |
| Envoy Gateway Pods | `k8s:io.kubernetes.pod.namespace: envoy-gateway-system`, `gateway.envoyproxy.io/owning-gateway-name: h3xinfra-gateway-pre-shared`, `gateway.envoyproxy.io/owning-gateway-namespace: envoy-gateway-system` (apps/reports/networkpolicy.yaml:L36-L40) |
| Prometheus | `k8s:io.kubernetes.pod.namespace: monitoring`, `app.kubernetes.io/name: prometheus`, `operator.prometheus.io/name: h3xinfra-monitoring-main-prometheus` (terraform/layers/20-openwebui/network-policies.yaml:L127-L135) |
| Job Pods | `k8s:io.kubernetes.pod.namespace: plumbline-jobs`, `app.kubernetes.io/name: plumbline-job` |
| Controller | `k8s:io.kubernetes.pod.namespace: plumbline-system`, `app.kubernetes.io/name: plumbline-controller` |
| `plumbline-pg` | `k8s:io.kubernetes.pod.namespace: plumbline-system`, `cnpg.io/cluster: plumbline-pg` |

Example, `depot-kv`:

```yaml
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: depot-kv
spec:
  endpointSelector:
    matchLabels: {app.kubernetes.io/name: depot-kv}
  ingress:
    - fromEndpoints:
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: plumbline-jobs
            app.kubernetes.io/name: plumbline-job
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: plumbline-system
            app.kubernetes.io/name: plumbline-controller
      toPorts:
        - ports: [{port: "6379", protocol: TCP}]
  # No egress section: the default-deny NetworkPolicy of the namespace blocks all egress.
```

Layer 35 owns the related policies of the other two namespaces:

- `plumbline-jobs`: the base policy and the profiles of [Section 5.7](05-execution.md).
- `plumbline-system`, controller: ingress 9090 from Prometheus and the host. Egress 53 to kube-dns, the `kube-apiserver` entity, 5432 to `plumbline-pg`, 6379 to `depot-kv`, 8443 to `depot-http`, and 443 to `api.github.com`, `ghcr.io` and `pkg-containers.githubusercontent.com` by `toFQDNs` (the pool image reads of [Section 5.3.2](05-execution.md)).
- `plumbline-system`, `plumbline-pg`: the policy of layer 20 (terraform/layers/20-openwebui/network-policies.yaml:L84-L142). It has these ingress rules:
  - 5432 from the three roles.
  - All ports from the instances of the cluster.
  - 8000 from the CNPG operator in `cnpg-system` and from the host.
  - 9187 from Prometheus.

  The backup Job uses `pods/exec` through the Kubernetes API. Thus, it needs no rule (network-policies.yaml:L86-L87).

Sources: ADR-009, ADR-010, ADR-013, ADR-019, ADR-020, ADR-024, ADR-027, ADR-036, ADR-037, ADR-038; ADR-039; OD-4; EE-244; h3xinfra-apps@9258439:charts/README.md:L1-L90; h3xinfra-apps@9258439:scripts/check-apps.py:L45-L67, L184; h3xinfra-apps@9258439:apps/reports/networkpolicy.yaml:L1-L88; h3xinfra-apps@9258439:apps/reports/httproute.yaml; h3xinfra-apps@9258439:apps/mailu/Chart.yaml; terraform/layers/20-openwebui/network-policies.yaml:L84-L142; valkey-io/valkey-container `docker-entrypoint.sh`, `9.1/debian/Dockerfile`; https://valkey.io/topics/acl/; Section 4.11, Section 5.7, Section 6.2, Section 6.6, Section 6.12, Section 9.2, Section 9.3, Section 10.1, Section 11.7.

## 12.5 Ingress and authentication

### 12.5.1 Routes

The owner did not change the default of Q15. The UI uses an internet route behind the Envoy Gateway OIDC filter with the `k8s-admins` gate. Machine API clients use only the cluster ([Section 8.8](08-auth-rbac-ui.md)).

One hostname, `plumbline.app.h3x.cat`, has two HTTPRoutes. Mailu uses the same pattern: one public route for fixed paths and one route with the OIDC gate for the rest (EXPOSURE_MATRIX.md:L45-L46).

| Route | Owner | Paths | Backend | Gate |
| --- | --- | --- | --- | --- |
| `plumbline-webhook` | Argo CD, `apps/plumbline` | `Exact /webhook` | `plumbline-webhook:8080` | None. The HMAC check is the control (EE-038). GitHub cannot sign in to Keycloak. |
| `plumbline-ui` | Layer `35-plumbline`, `edge.tf` | `PathPrefix /ui`, `PathPrefix /oauth/`, `Exact /oauth2/callback`, `Exact /oauth2/sign_out` | `plumbline-api:8080` | SecurityPolicy `plumbline-ui` (layer `35-plumbline`, `edge.tf`): OIDC and the group `k8s-admins` |

The owners follow ADR-020 and rule 2 of Section 12.1.1: Terraform owns a route with a sign-in policy. The AppProject `h3xinfra-plumbline` allows the kind HTTPRoute for the webhook route. It has no `gateway.envoyproxy.io` kind (Section 12.3.2), so Argo CD cannot apply the SecurityPolicy. Thus `apps/plumbline` contains only the route `plumbline-webhook`.

The internet route carries only the UI and the OAuth paths ([Section 7.1](07-api-reporting-events.md), [Section 8.8](08-auth-rbac-ui.md), [Section 11.2.3](11-security.md)):

- `/ui` is the UI. `/oauth/` holds the Plumbline OAuth paths, for example the GitHub account link `/oauth/github/callback`.
- `/oauth2/callback` and `/oauth2/sign_out` are the paths of the Envoy OIDC filter. The route must match them, because "the `redirectURL` and `logoutPath` must match the target HTTPRoute" (Envoy Gateway task "OIDC Authentication", https://gateway.envoyproxy.io/docs/tasks/security/oidc/, accessed 2026-11-28). The filter answers them. They do not reach `plumbline-api`.
- No rule matches `/`. Users open `/ui/`.

No route matches `/api`, `/system`, `/plumbline`, `/metrics` or `/health` (EE-177, Section 11.2.3). (Inference: Envoy answers `404` for a path that no route matches.) Test ST-03 checks it.

```yaml
# apps/plumbline/templates/httproute-plumbline-webhook.yaml (plain YAML, Argo CD)
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: plumbline-webhook
  namespace: plumbline
spec:
  parentRefs:
    - {name: h3xinfra-gateway-pre-shared, namespace: envoy-gateway-system, sectionName: https-app}
  hostnames: [plumbline.app.h3x.cat]
  rules:
    - matches:
        - path: {type: Exact, value: /webhook}
          method: POST
      backendRefs:
        - {name: plumbline-webhook, port: 8080}
```

```yaml
# terraform/layers/35-plumbline/edge.tf: the manifest of the UI route (Terraform, not Argo CD)
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: plumbline-ui
  namespace: plumbline
spec:
  parentRefs:
    - {name: h3xinfra-gateway-pre-shared, namespace: envoy-gateway-system, sectionName: https-app}
  hostnames: [plumbline.app.h3x.cat]
  rules:
    - matches:
        - path: {type: PathPrefix, value: /ui}
        - path: {type: PathPrefix, value: /oauth/}
        - path: {type: Exact, value: /oauth2/callback}      # Envoy OIDC filter (redirectURL)
        - path: {type: Exact, value: /oauth2/sign_out}      # Envoy OIDC filter (logoutPath)
      timeouts: {request: 300s, backendRequest: 300s}   # the live log (server-sent events)
      backendRefs:
        - {name: plumbline-api, port: 8080}
```

The UI route keeps the header `X-Oidc-Id-Token`. The media routes and the Loki route remove it (terraform/charts/h3xinfra-media-edge/templates/httproute.yaml:L28-L33). Plumbline needs it, because gateway mode verifies the ID token (ADR-012, [Section 8.5](08-auth-rbac-ui.md)).

### 12.5.2 SecurityPolicy

The policy follows `h3xinfra-media-edge` (terraform/charts/h3xinfra-media-edge/templates/securitypolicy.yaml:L9-L70):

```yaml
# terraform/layers/35-plumbline/edge.tf: the manifest of the SecurityPolicy (Terraform, not Argo CD)
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: plumbline-ui
  namespace: plumbline
spec:
  targetRefs:
    - {group: gateway.networking.k8s.io, kind: HTTPRoute, name: plumbline-ui}
  authorization:
    defaultAction: Deny
    rules:
      - action: Allow
        principal:
          clientCIDRs: ["0.0.0.0/0", "::/0"]
          jwt:
            provider: keycloak-id-token
            claims:
              - {name: groups, valueType: StringArray, values: [k8s-admins]}
  jwt:
    providers:
      - name: keycloak-id-token
        issuer: https://auth.app.h3x.cat/realms/h3xinfra
        audiences: [plumbline]
        remoteJWKS:
          uri: https://auth.app.h3x.cat/realms/h3xinfra/protocol/openid-connect/certs
        extractFrom:
          headers: [{name: X-Oidc-Id-Token}]
  oidc:
    provider:
      issuer: https://auth.app.h3x.cat/realms/h3xinfra
    clientID: plumbline
    clientSecret: {name: plumbline-ui-oidc}
    redirectURL: https://plumbline.app.h3x.cat/oauth2/callback
    logoutPath: /oauth2/sign_out
    forwardIDToken: {header: X-Oidc-Id-Token}
    refreshToken: true                  # renew the ID token before it expires (ADR-038)
    scopes: [openid, email, profile]
```

A Keycloak ID token lives about 5 minutes. Without `refreshToken`, Envoy redirects each request to Keycloak after the expiry, and a reconnect of the live log or a form `POST` then fails. With `refreshToken: true`, the filter uses the refresh token of its session to get a new ID token. ET-10 holds a session past one token lifetime ([Section 13.2](13-testing-milestones.md)). (Design decision, ADR-038.)

The OIDC filter removes a header that the client sends and sets it from the session (terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L51-L52). Plumbline then checks the token again: the JWKS, the issuer, the audience `plumbline` and the expiry. It never trusts a plain user header (ADR-012).

### 12.5.3 Keycloak client

The client goes into `keycloak.clients` of `inventory/production/host_vars/k8s/keycloak.yml`, as the client `loki` (keycloak.yml:L278-L292). The public `10-keycloak` Terraform makes it at the next Keycloak standup.

```yaml
  - name: "plumbline"
    pkce_code_challenge_method: "S256"
    # The gateway admits only the group k8s-admins of the Plumbline UI route
    # (terraform/layers/35-plumbline), read from the ID token groups claim.
    groups_claim: true
    client_secret: >-
      {{ lookup('community.sops.sops',
                    inventory_dir ~ '/../../terraform/layers/35-plumbline/secrets.sops.yaml',
                    extract='["oidc"]["client_secret"]',
                    age_keyfile=h3xinfra_sops_age_keyfile, rstrip=false) }}
    root_url: "https://plumbline.app.h3x.cat"
    redirect_uris:
    - "https://plumbline.app.h3x.cat/oauth2/callback"
    web_origins:
    - "https://plumbline.app.h3x.cat"
```

The Plumbline configuration then uses `ui.signInModes: [gateway]`, `ui.gateway.issuerUrl: https://auth.app.h3x.cat/realms/h3xinfra` and `ui.gateway.audience: plumbline` (Section 12.10). The group map `k8s-admins: admin` gives the role `admin` (ADR-012).

### 12.5.4 `EXPOSURE_MATRIX.md` row

Add this row to the table of Gateway routes (EXPOSURE_MATRIX.md:L28-L52):

| Hostname | Backend | Gateway gate | More protection or behavior |
| --- | --- | --- | --- |
| `plumbline.app.h3x.cat` | Plumbline: `plumbline-webhook` for `POST /webhook`; `plumbline-api` for `/ui` and `/oauth/`; the Envoy OIDC filter for `/oauth2/callback` and `/oauth2/sign_out` | `/webhook`: none (GitHub HMAC, delivery-ID dedup, 25 MB cap). Other routed paths: OIDC + `k8s-admins` group. | The first inbound GitHub webhook of the cluster. No route for `/api`, `/system`, `/plumbline`, `/metrics` or `/health`. The job API port 8444 accepts only `plumbline-jobs`. Plumbline verifies the forwarded ID token again. |

The record of the Renovate specification states that no GitHub webhook comes into the cluster today ([Renovate spec Section 10.1](../reference/renovate-specification/10-coderpunch-environment.md)). This row changes that fact.

Sources: ADR-038; ADR-012, ADR-020; Q15; EE-038, EE-177; https://gateway.envoyproxy.io/docs/tasks/security/oidc/ (accessed 2026-11-28); https://docs.github.com/en/webhooks/webhook-events-and-payloads ("Payloads are capped at 25 MB", accessed 2026-11-28); terraform/charts/h3xinfra-media-edge/templates/httproute.yaml:L1-L38; terraform/charts/h3xinfra-media-edge/templates/securitypolicy.yaml:L9-L70; terraform/charts/h3xinfra-media-edge/values.yaml:L4-L5, L30-L32; terraform/charts/h3xinfra-logging-post/templates/securitypolicy.yaml:L36-L82; terraform/layers/25-logging/main.tf:L212-L224; inventory/production/host_vars/k8s/keycloak.yml:L110-L117, L278-L292; EXPOSURE_MATRIX.md:L28-L52; Renovate spec Section 10.1; Section 7.1, Section 8.5, Section 8.8, Section 11.2.3.

## 12.6 Kata, quota and admission

### 12.6.1 RuntimeClass

Plumbline uses the RuntimeClass `kata-ci` of layer 34. It does not change it (ADR-020).

| Fact | Value | Source |
| --- | --- | --- |
| Handler | `kata-ci` | h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L27-L45 |
| Pod overhead | `500m` CPU, `640Mi` memory (an estimate; test T8 measures it) | h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L62-L66 |
| Node selector | `kubernetes.io/arch=amd64`, `h3xinfra.io/kata-ci=true` | kata.tf:L39-L44 |
| Kata nodes | `h3xsrv01`, `h3xsrv02`, `h3xsrv03`. `h3xsrv03` comes last, because its hardware is not reliable. | locals.tf:L51-L59 |

Layer 35 reads the RuntimeClass with a data source. A postcondition stops the plan if the handler, the overhead or the node selector differ from the copies in `locals.tf`. The quota sums use the copies. Thus, a change of the overhead in layer 34 stops the next plan of layer 35 (design decision; test DT-09).

If both layers must own the RuntimeClass later, move it to a shared layer (ADR-020).

### 12.6.2 Admission policy and Pod Security

- The product chart `plumbline-job-namespace` has the objects of the job namespace ([Section 10.9](10-operations.md), ADR-027). These are the admission policy and its binding, the ResourceQuota, the PriorityClass, the ServiceAccount `plumbline-job`, the RBAC of the controller and the network policies. Layer 35 renders the vendored chart and applies the output with Terraform. Argo CD does not install it. Thus, the ownership split of ADR-020 stays. The `kind` tests install the same chart ([Section 13.1.2](13-testing-milestones.md)).
- The chart gives the one ValidatingAdmissionPolicy object `plumbline-job-pods` of [Section 5.8.1](05-execution.md). Its CEL variable `validate` selects the second shape, for the validate Pod of [Section 5.16](05-execution.md) (ADR-025). No second policy object exists. Terraform sets the value for `fullImagePools` from the pools of `plumbline-config.yaml` with `imageVariant: full`.
- The binding has `validationActions: [Deny]` and the namespace selector of `plumbline-jobs`:

```yaml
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

- PSA enforces `baseline` while the root `chown` init container exists (Section 5.8.2). If test T5 passes, the owner removes the init container, changes the policy and enforces `restricted`.
- The guest seccomp setting stays the Kata default for Plumbline v1. A change is a separate h3xinfra change, tested with the ARC runners (Q18).

### 12.6.3 ResourceQuota and PriorityClass

Layer 35 makes the ResourceQuota `plumbline-jobs` and the PriorityClass `plumbline-job` of [Section 5.12.3](05-execution.md) from the chart `plumbline-job-namespace`. The values of the table are chart values. The quota is for 6 jobs of class `m` with the overhead (r3 §5.14):

| Key | Value | Sum |
| --- | --- | --- |
| `pods` | 8 | 6 jobs and 2 Pods that stop |
| `requests.cpu` | 6 | 6 x (500m + 500m) |
| `limits.cpu` | 15 | 6 x (2 + 0.5) |
| `requests.memory`, `limits.memory` | 28416Mi | 6 x (4Gi + 640Mi) |
| `requests.ephemeral-storage` | 12Gi | 6 x 2Gi |
| `limits.ephemeral-storage` | 72Gi | 6 x 12Gi |

`locals.tf` computes the sums from the class values and the overhead copy. A test compares them with this table (DT-09).

The Pod of a configuration check job has class `s` and counts against this quota (Section 5.16). The key `pods` has room for it. When 6 jobs of class `m` run, the other keys have no room, and the API server refuses its create. The check then stays `pending`, and the controller tries the create again every 30 s (initial), without a retry count (Section 5.16). Thus, a full quota does not put a pool into the state `error`. The pool starts no job until the check passes.

### 12.6.4 Job network policies

The chart `plumbline-job-namespace` gives the base policy and the profiles `public443` and `allowlist` of [Section 5.7](05-execution.md). The base policy `plumbline-jobs-base` has the `podSelector` `plumbline.h3x.cat/kind NotIn [validate]`. The chart also gives the NetworkPolicy `plumbline-jobs-validate`. It selects the Pods with the label `plumbline.h3x.cat/kind: validate` and has no rule. Thus, it denies all ingress and all egress of a validate Pod (Section 5.7.2, Section 5.16). Layer 35 sets the CIDR list as the chart value `publicEgressExceptCidrs` ([Section 10.9](10-operations.md)). The `public443` profile excludes the ranges of `public_egress_except_cidrs` of layer 34 (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L25-L43). Section 5.7.1 needs one copy for both layers. Thus, the list moves to the file `terraform/public-egress-except-cidrs.json`. Both layers read it with `jsondecode(file(...))`. Layer 30 reads a shared file in the same way (h3xinfra-private@ed707d8:terraform/layers/30-postgres-backup/main.tf:L6). FlareSolverr in `h3xinfra-apps` keeps its own copy (locals.tf:L28-L30).

The `allowlist` profile waits for test T6 (Q7). Until then, layer 35 keeps the chart value `networkProfiles.allowlist.enabled` at its default `false`.

### 12.6.5 Capacity with the ARC runners

The Plumbline jobs and the ARC runners share the three Kata nodes.

| Item | Value | Source |
| --- | --- | --- |
| ARC runners | At most 6. Each: limits 4.5 CPU, 8832Mi, 18Gi with the overhead. Sum of limits: 27 CPU, 52992Mi, 108Gi. | locals.tf:L78-L101 |
| Plumbline jobs | At most 6 of class `m`. Sum of limits: 15 CPU, 28416Mi, 72Gi. | Section 12.6.3 |
| Free root file system of a Kata node | 48 to 60 GiB | ctx |
| Two jobs and two runners on one node | Up to 60 GiB of disk | (Inference of r3 §5.10.) |
| Memory of the other workloads on the Kata nodes | Not measured | Test MT-10 runs the query of [Section 5.12.4](05-execution.md) before the pilot |

Disk, not memory, can limit the jobs (r3 §5.10). The alert `NodeRootFilesystemLow` fires below 20 % free for 30 min (r3 §2.1). The per-node cap of 2 jobs and the quota limit the Plumbline part (Q16).

For the M0 tests, `spike_enabled = true` adds the namespace `plumbline-spike`. It has PSA `baseline`, default-deny ingress, the `public443` egress and a quota for 2 Kata Pods. The owner applies the test Pods of T1 to T14 there by hand. The namespace also gets one NetworkPolicy that lets the test Pods reach the stub job API of T3 and the test Valkey of V1 to V3, by Pod label. Without it, the `public443` egress gives no path to a Pod of the cluster. The stub job API has a self-signed test certificate, not a certificate of the internal CA issuer, because the issuer comes in M1 ([Section 13.1.3](13-testing-milestones.md)). The Kata spike of layer 34 is the model (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L48). Set `spike_enabled = false` after M0. The owner sets `spike_enabled = true` again only for a test window of ET-14 (M5, and M6 if needed): the namespace then holds the stub Mend server (the test fakes image in the mode `mend`, [Section 13.1.2](13-testing-milestones.md)) with a certificate of the internal CA issuer. `depotHttp.egressEndpoints` names the stub Pods and their port. The NetworkPolicy of `plumbline-spike` also gets an ingress rule from the `depot-http` Pods (namespace `plumbline`, label `app.kubernetes.io/name: depot-http`) on TCP 8443 to the stub Pods, because the namespace has default-deny ingress. After the window, the owner removes the stub, the ingress rule, the egress entry and the dummy key, and sets `spike_enabled = false` (FR-SUB-013). (Design decision, ADR-039.)

Sources: ADR-006, ADR-010, ADR-020, ADR-025, ADR-027; ADR-039; Q7, Q16, Q18; Section 5.16, Section 10.9, Section 13.1.2; r3 §2.1, §5.8, §5.10, §5.14; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/kata.tf:L27-L45; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/locals.tf:L25-L101; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L46-L48; h3xinfra-private@ed707d8:terraform/layers/30-postgres-backup/main.tf:L6; ctx; Section 5.7, Section 5.8, Section 5.12.

## 12.7 Monitoring and backup wiring

### 12.7.1 Prometheus

| Item | Owner | Content |
| --- | --- | --- |
| ServiceMonitor `plumbline` | Controller release (layer 35) | Namespaces `plumbline-system` and `plumbline`. Selector `app.kubernetes.io/part-of: plumbline`. Endpoint port `metrics` (9090), interval 30 s. The metric label `endpoint` of Section 10.4.2 has the same collision: the Prometheus Operator sets the target label `endpoint` to the port name `metrics`. The ServiceMonitor `plumbline` therefore has two `metricRelabelings`. The first copies `exported_endpoint` into `endpoint` (regex `(.+)`); the second drops `exported_endpoint`. A series without the label keeps the target value. It covers the four roles with a metrics port: `plumbline-webhook`, `plumbline-api`, `plumbline-controller` and `depot-http` ([Section 10.4](10-operations.md)). |
| PrometheusRule `plumbline` in the namespace `monitoring` | Controller release (layer 35) | The alerts of [Section 10.5](10-operations.md) (Section 10.5.2) and the rule groups `plumbline-depot` and `plumbline-job-resources`. The alerts include `PlumblineSuspectPush`. It reports only a direct push of the bot to a default branch, not the pull request path of TM-28 ([Section 11.5](11-security.md)). Labels `app.kubernetes.io/part-of: kube-prometheus-stack` and `release: h3xinfra-monitoring-main`. |
| PrometheusRule `plumbline-ee-metric-names` in the namespace `monitoring` | Controller release (layer 35) | The EE metric names of [Section 10.4.8](10-operations.md). Same labels. |
| CNPG PodMonitor | Layer 22 | Add `plumbline-system` to `namespaceSelector.matchNames` of the PodMonitor `h3xinfra-monitoring-cnpg` (terraform/layers/22-monitoring/cnpg-monitoring.tf:L16; the list is `["keycloak", "openwebui"]` today). Then the CNPG replication alerts cover `plumbline-pg`. |

Prometheus selects all ServiceMonitors, PodMonitors and rules, because the `*SelectorNilUsesHelmValues` values are `false` (terraform/layers/22-monitoring/kube-prometheus-stack-values.yaml:L287-L300). The network policies of Section 12.4.5 and of layer 35 let Prometheus reach TCP 9090 of each role. They also let it reach TCP 9187 of the `plumbline-pg` instances.

`tests/monitoring/plumbline.test.yaml` tests the rendered rules with `promtool test rules`, as the other rule files (test DT-08). `tests/helm/tf_render.py` renders the layer.

### 12.7.2 Alertmanager

Alertmanager sends the alerts to Telegram (terraform/layers/22-monitoring/kube-prometheus-stack-values.yaml:L32-L35). Plumbline adds no receiver and no route. The alerts use the labels `severity: critical` and `severity: warning` of Section 10.5. The current cluster alerts also cover Plumbline, for example `KubePodNotReady` and `CertManagerCertificateNotReady` (Section 10.5.1).

### 12.7.3 Loki

Alloy collects the stdout of all Pods. Plumbline Pods go through the `all_pods` pipeline. It sets the labels `namespace`, `pod`, `container`, `job`, `app` and `instance` (terraform/layers/25-logging/alloy-values.yaml.tftpl:L69-L115). Plumbline needs no change:

- The job ID and the repository are JSON fields, not labels (ADR-023).
- The `all` process stage of that pipeline redacts secret query values (terraform/layers/25-logging/alloy-values.yaml.tftpl:L216-L220; r3 §5.12).

Example query for the jobs of one repository:

```logql
{namespace="plumbline-jobs", container="renovate"} | json | repository="coderpunch/warren"
```

### 12.7.4 Grafana

The controller release writes the ConfigMap `plumbline-dashboard` into `monitoring` with the label `grafana_dashboard: "1"` and the annotation `grafana_folder: Plumbline`. The Grafana sidecar imports it, as it does for the gateway dashboard (terraform/charts/h3xinfra-logging-post/templates/grafana-dashboard.yaml:L1-L18).

### 12.7.5 Backup

Layer `30-postgres-backup` makes the daily logical backup at 01:30 UTC (terraform/layers/30-postgres-backup/backup.json:L8). It must change before the cut-over (`NFR-DATA-001`):

| File | Change |
| --- | --- |
| `backup.json` | A third target with namespace `plumbline-system`, cluster `plumbline-pg`, database `plumbline`, owner `plumbline_migrate` and major 18. Its Pod allowlist is `plumbline-pg-1` to `plumbline-pg-3`. Its Secret is `plumbline-pg-migrate`. Its `excludeTableData` is `[plumbline.job_log_chunk, plumbline.job_artifact_part, plumbline.repo_cache]` ([Section 3.8](03-data-model.md)). |
| `files/backup.py` | `validate_config` accepts the three approved databases (today exactly the two namespaces `keycloak` and `openwebui`, backup.py:L367-L368). The `pg_dump` command (backup.py:L321-L322) adds `--exclude-table-data=<table>` for each entry of `excludeTableData`. The schema of these tables stays in the dump. |
| RBAC of the layer | No code change. `resources.yaml.tftpl` makes one Role and one RoleBinding for each target of `backup.json` (resources.yaml.tftpl:L7-L45). The Role gives `get` on the `Cluster`, `get` and `pods/exec` on the listed Pods, and `get` on the listed Secrets. |
| `README.md`, `tests/terraform/test_postgres_backup_layer.py` | The new target and the exclusion (test DT-10) |

`plumbline-pg` has two instances (ADR-003). The check at backup.py:L372 does not count instances. It needs the Pod allowlist to be exactly `<cluster>-1`, `<cluster>-2` and `<cluster>-3`. The 2-instance cluster `h3xinfra-openwebui-postgres` passes it today with three names (backup.json:L27-L44; terraform/layers/20-openwebui/main.tf:L71). The backup accepts only a primary Pod in the list (backup.py:L126-L128). CNPG gives a new instance the next serial number. Thus, the third name covers the first replacement instance. After a second replacement, the primary can be `plumbline-pg-4`, and the backup stops with `primary outside allowlist`. The alert `PostgresLogicalBackupFailed` then fires, and the owner updates the list. (Inference: the CNPG serial names. The M2 test ET-15 records the Pod names.) The same limit applies to the two current targets.

The target needs the `clusterUID` and the `systemID` of the live cluster, as the two current targets have them (backup.json:L9-L45). Thus, add the target after the first apply of layer 35.

The backup Job uses `pods/exec`. Thus, `plumbline-pg` needs no network rule for it (terraform/layers/20-openwebui/network-policies.yaml:L86-L87). The current alerts `PostgresLogicalBackupFailed` and `PostgresLogicalBackupOverdue` cover the new target (Section 10.5.1).

The Longhorn default recurring jobs take snapshots and backups of the `plumbline-pg` volumes ([Section 10.8](10-operations.md)). The `depot-http` volumes hold only cache data (ADR-003). The owner can remove them from the backup group to save NAS space.

Sources: ADR-003, ADR-011, ADR-020, ADR-023, ADR-027, ADR-034; `NFR-DATA-001`; Section 11.5; r3 §5.12; terraform/layers/22-monitoring/cnpg-monitoring.tf:L1-L41, gha-runners-monitoring.tf:L1-L24, kube-prometheus-stack-values.yaml:L32-L35, L287-L300; terraform/layers/25-logging/alloy-values.yaml.tftpl:L69-L115, L194-L220; terraform/charts/h3xinfra-logging-post/templates/grafana-dashboard.yaml:L1-L18; terraform/layers/30-postgres-backup/backup.json:L1-L45, files/backup.py:L122-L128, L320-L327, L361-L375, resources.yaml.tftpl:L7-L45, README.md:L1-L60; terraform/layers/20-openwebui/main.tf:L71; terraform/layers/20-openwebui/network-policies.yaml:L86-L87; Section 3.8, Section 10.4, Section 10.5, Section 10.8.

## 12.8 GitHub App and repository prerequisites

### 12.8.1 The 8 repositories

| Repository | Visibility | `main` ruleset with `ci-ok` | `ci-ok` job | `auto-release.yml` actor check | Private GHCR lookups |
| --- | --- | --- | --- | --- | --- |
| `h3xinfra-private` | private | yes (27699201) | yes (the ruleset needs it) | — | — |
| `h3xinfra` | public | yes (27699203) | yes (the ruleset needs it) | — | — |
| `h3xinfra-apps` | private | yes (28069835) | yes (the ruleset needs it) | — | yes (`renovate.json` L21, L59) |
| `decapcms-gateway` | private | no | yes (`ci.yml:L75`) | `auto-release.yml:L25` | — |
| `qb-natpmp` | public | no | no | `auto-release.yml:L24` | — |
| `h3xinfra-runner` | public | yes (28250976) | yes (the ruleset needs it) | `auto-release.yml:L26` | — |
| `reports` | private | no | no | — | yes (`renovate.json` L14) |
| `warren` | public | no | no | — | — |

The ruleset, visibility and private-package columns come from Renovate spec Section 10.2. For the other four repositories, the `ci-ok` job column and the actor lines come from a GitHub API read of the workflow files (accessed 2026-11-28). Three other workflows name `renovate[bot]` only in comments: `qb-natpmp` `docker-publish.yml:L40`, `decapcms-gateway` `release.yml:L43` and `h3xinfra-runner` `publish.yml:L108`.

### 12.8.2 GitHub App registration

The owner registers the App in the organization `coderpunch`. Its key never leaves Terraform and the controller (EE-003).

| Setting | Value |
| --- | --- |
| Name | `coderpunch-plumbline` (placeholder, Q13). It must not contain `renovate` (ADR-019). |
| Bot login | `coderpunch-plumbline[bot]` |
| Homepage URL | `https://plumbline.app.h3x.cat/ui/` |
| Webhook URL | `https://plumbline.app.h3x.cat/webhook` |
| Webhook secret | The value of the SealedSecret `plumbline-webhook-secret` |
| Repository permissions | Administration: read. Checks, Commit statuses, Contents, Issues, Merge queues, Pull requests, Workflows: read and write. Dependabot alerts, Metadata: read ([Section 5.5.2](05-execution.md), Renovate spec Section 5.3; renovate/lib/modules/platform/github/readme.md:L74-L89). The EE list has the same rows without Merge queues (renovate-ce-ee/docs/setup-for-github.md:L10-L23). |
| Organization permissions | Members: read (readme.md:L91-L95) |
| Events | Security advisory, Check run, Check suite, Issues, Pull request, Push, Repository, Status (EE-004; setup-for-github.md:L25-L34). GitHub sends `installation` and `installation_repositories` to all GitHub Apps: "All GitHub Apps receive this event by default. You cannot manually subscribe to this event." (GitHub documentation "Webhook events and payloads", accessed 2026-11-28). Test SP-02 also checks the event for a new repository. |
| User authorization on install | Off. Gateway mode needs no GitHub OAuth flow (Section 12.10). |
| Installation | Only on `coderpunch`, with "Only select repositories". Add each repository at its cut-over (Section 12.9). |

After the registration:

1. Put the App ID into `github.appId` of `plumbline-config.yaml`.
2. Put the private key into `github_app.private_key` of the SOPS file of layer 35.
3. Delete the downloaded key file.

### 12.8.3 Repository changes before the cut-over

| Change | Repositories | Reason |
| --- | --- | --- |
| Add a `ci-ok` aggregate job to CI | `qb-natpmp`, `reports`, `warren` | The ruleset needs a check that each pull request gets |
| Add a `main` ruleset that requires `ci-ok`, with no bypass for the Plumbline App | `decapcms-gateway`, `qb-natpmp`, `reports`, `warren` | The job token can push to the default branch (r3 §6). The ruleset stops a direct push without a passed check. The alert `PlumblineSuspectPush` reports a direct push of the bot to the default branch (TM-28 of [Section 11.5](11-security.md)). |
| Make the `main` ruleset require a pull request and a review from the code owners, with no bypass for the Plumbline App | All 8 | A job token must not merge a workflow change that makes `ci-ok` pass (TM-28, ADR-034; test SP-20). This is a prerequisite for each repository that Plumbline serves. |
| Add `.github/CODEOWNERS` with the owner as the code owner of `/.github/workflows/` and of `/.github/CODEOWNERS` | All 8 | The code owner review then applies to each workflow change and to a change of the file itself. The Plumbline App is not a code owner. |
| Accept both bots in the actor check | `decapcms-gateway`, `qb-natpmp`, `h3xinfra-runner` | Renovate spec Section 10.4 R3. The cut-over and a rollback then need no workflow change. |
| Change the texts that name the Mend portal | `h3xinfra-apps` (`renovate.json` L21, L59), `reports` (`renovate.json` L14) | The host rule moves to Plumbline (Section 12.9.6) |
| No automerge of the Plumbline images | `h3xinfra-apps`, `h3xinfra-private` | A bad job image can break all jobs (ADR-007; P1 §13.1 R-7) |

The actor check during the cut-over:

```yaml
    if: github.actor == 'renovate[bot]' || github.actor == 'coderpunch-plumbline[bot]'
```

After the rollback window (Section 12.9.7), remove `renovate[bot]` from the check.

The `CODEOWNERS` file and the ruleset for the code owner review (ADR-034, Section 11.5.7):

```text
# .github/CODEOWNERS
/.github/workflows/   @<GitHub login of the owner>
/.github/CODEOWNERS   @<GitHub login of the owner>
```

- The ruleset of `main` has the rule "Require a pull request before merging" with zero required approvals and with "Require review from Code Owners". It keeps the required check `ci-ok`. Its bypass list does not have the Plumbline App.
- A pull request that changes no file of `CODEOWNERS` needs no review. Thus, the other bot pull requests automerge as before. (Inference from the GitHub documentation of rulesets and code owners. Test SP-20 confirms it.)
- A pull request that changes a workflow file waits for an approval of the owner. This applies also to a GitHub Actions update of Renovate, in each automerge window.
- The ruleset refuses a direct push to `main`. Thus, each repository must keep the pull request automerge of the CLI (`automergeType: pr`, the default), not `automergeType: branch`.
- The owner checks both items before each move (CO-02 of [Section 13.5](13-testing-milestones.md)). A repository that the owner adds to the installation later needs the same two items first.

The rule against automerge of the Plumbline images:

```json
{
  "description": "Plumbline runs Renovate for this repository. A bad job image or server image stops all runs, also the run that reverts it. Never automerge them (Plumbline specification Section 12.8).",
  "matchPackageNames": ["ghcr.io/coderpunch/plumbline", "ghcr.io/coderpunch/plumbline-job"],
  "automerge": false
}
```

### 12.8.4 CI of `coderpunch/plumbline`

CI builds and attests the job image on the ARC Kata runners (ADR-007). The runner group `h3xinfra` allows only `h3xinfra-private` and `h3xinfra-apps` (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L11-L16). Thus, these changes are necessary:

1. The owner adds `coderpunch/plumbline` to the runner group `h3xinfra` in the organization settings.
2. Update the README of layer 34 with the new repository.
3. The runner group does not allow public repositories. If the owner makes the repository public later (Q12), its CI must move to GitHub-hosted runners.

The workflows select their runners with one rule. (Design decision.)

| Workflow | Runner with the repository variable `CI_RUNNER` | Runner without the variable |
| --- | --- | --- |
| CI (`ci.yml`), each job | The runner that `CI_RUNNER` names: the ARC Kata runners | The GitHub-hosted runner `ubuntu-24.04`. CI pushes no image and no chart, so this runner makes no release artifact. |
| Release (`release.yaml`), job `release` | The runner that `CI_RUNNER` names | None. The release stops before the build. |
| Release, job `runner-check` | The GitHub-hosted runner `ubuntu-24.04` | The GitHub-hosted runner `ubuntu-24.04`. The job only reads the variable, builds nothing and fails without the variable. |

- No job uses a runner label that moves to a new image, for example `ubuntu-latest`.
- The `kind` job of CI uses the same rule. Section 13.1.2 expects kind to start on the ARC Kata runners, and test SP-18 checks it. If SP-18 fails, the `kind` job runs only on `ubuntu-24.04`, and this section then says so (RISK-21, [Section 13.6](13-testing-milestones.md)).
- If the owner makes the repository public (item 3), the owner removes `CI_RUNNER`. CI then runs on `ubuntu-24.04`, and the release stops until a new decision gives it a runner.

The nodes pull the private image `ghcr.io/coderpunch/plumbline` with the credentials of the k3s `registries.yaml` (h3xinfra@d70d0fb:playbooks/01-k3s/registries.yml:L1-L31). No Pod has a pull Secret (check-apps.py rule 6). The job image `ghcr.io/coderpunch/plumbline-job` must be public, because the image check of the controller reads it without credentials ([Section 5.3](05-execution.md), ADR-035).

Sources: ADR-007, ADR-008, ADR-019, ADR-034, ADR-035; EE-003, EE-004; Q12, Q13; Section 11.5, Section 13.5; GitHub documentation of rulesets and of code owners (not accessed for this text); r3 §6; P1 §13.1; Renovate spec Section 5.3, Section 10.2, Section 10.4; renovate/lib/modules/platform/github/readme.md:L74-L95; renovate-ce-ee/docs/setup-for-github.md:L10-L34; GitHub documentation "Webhook events and payloads" (accessed 2026-11-28); coderpunch/decapcms-gateway:.github/workflows/auto-release.yml:L25, ci.yml:L75, release.yml:L43; coderpunch/qb-natpmp:.github/workflows/auto-release.yml:L24, docker-publish.yml:L40; coderpunch/h3xinfra-runner:.github/workflows/auto-release.yml:L26, publish.yml:L108; coderpunch/h3xinfra-apps:renovate.json:L21, L59; coderpunch/reports:renovate.json:L14 (all accessed 2026-11-28); h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L11-L16; h3xinfra@d70d0fb:playbooks/01-k3s/registries.yml:L1-L31; Section 5.5; Section 13.1.2, Section 13.6.

## 12.9 Cut-over from Mend Renovate Cloud

### 12.9.1 Rules

1. One Renovate identity writes to a repository at a time. Remove the repository from the Mend App before the Plumbline bot writes to it (Renovate spec Section 10.4 R1).
2. Move one repository at a time. Wait at least 24 h between two moves (initial).
3. Keep the Mend App, its portal host rule and the old token until the rollback window ends (Section 12.9.7).
4. Before a repository moves, Plumbline can read it in dry-run mode only (Section 12.9.3).
5. The owner does each step in GitHub, in Git and in Terraform. Plumbline makes no change outside its jobs.

### 12.9.2 Stages

| Stage | Milestone | Repositories | Pool | What happens |
| --- | --- | --- | --- | --- |
| 0. Sandbox | M0, M1 | Sandbox repositories `coderpunch/plumbline-sandbox-*` (placeholder names) | `default` | The tests of M0 and M1 ([Section 13.4](13-testing-milestones.md)) |
| 1. Pilot | M1 | `warren` | `canary` | The first real move. No depot until M2. Watch 7 days (P1 §10.6). |
| 2. Dry run | M2 | The other 7 | `measure`, `measure-nodepot` | `dryRun: full` runs for tests T9, T11 and MT-08 |
| 3. Moves | M2 | One at a time, in the order of Section 12.9.4 | `default` | The steps of Section 12.9.5. The first two normal runs of each moved repository give MT-12 and MT-13, because a dry run saves no repository cache ([Section 6.2](06-depot.md)). |
| 4. Close | M2 + 14 days | All 8 | — | The steps of Section 12.9.7 |

### 12.9.3 Dry-run stage

Plumbline can read a repository that Mend still serves if no job of it writes. The CLI option `dryRun: full` logs messages "instead of creating/updating/deleting branches and PRs" (renovate/lib/config/options/index.ts:L707-L714). It is global-only (`globalOnly: true`, L711). Thus, only `config.json` can set it.

The configuration load refuses `dryRun` in each `renovateConfig` layer ([Section 5.4.1](05-execution.md), [Section 9.5](09-configuration.md)). Thus, the measurement pools use a pool key, `dryRun: full`, not a `renovateConfig` value. The controller then writes `dryRun: full` into `config.json` of each job of the pool, as a fixed key. Section 5.4.1 and the `pools` table of Section 9.2 define this key. Test SP-17 checks the effect.

1. Declare the queues `dryrun` and `dryrun-nodepot` and the pools `measure` and `measure-nodepot` (Section 12.10).
2. Declare an assignment to `dryrun` for each repository that stays on Mend.
3. Apply layer 35. Then merge the checksum in `h3xinfra-apps`.
4. Add the repositories to the Plumbline App installation. App Sync finds them. Their jobs resolve to the queue `dryrun` at dequeue time (U-24).
5. Run the tests T9, T11 and the cycles of MT-08. For cycle Z, change the assignments to `dryrun-nodepot`. MT-12 and MT-13 need normal runs after the moves (Section 12.9.2).

Two facts need a test before this stage. Test SP-16 checks that a declared assignment applies to a repository that App Sync adds later. Test SP-17 checks that a dry run makes no branch, pull request, issue or status. (Inference: the CLI also skips the Dependency Dashboard issue in a dry run.)

The dry-run jobs make no write. Thus, rule 1 of Section 12.9.1 holds. The jobs use the GitHub budget of the installation for their reads. The governance of [Section 6.7](06-depot.md) applies to them.

### 12.9.4 Order of the moves

| Order | Repository | Reason |
| --- | --- | --- |
| 1 | `warren` (pilot, M1) | Public, small, new configuration, no automerge window, no private packages, no auto-release. `gomodTidy` uses the Go toolchain. |
| 2 | `qb-natpmp` | Public. Tests the actor check of `auto-release.yml`. `pip-compile` with lock file maintenance. |
| 3 | `h3xinfra-runner` | Public, ruleset present. `docker` and `deb` datasources, auto-release. |
| 4 | `decapcms-gateway` | Private. Auto-release, lock file maintenance, digest pins. |
| 5 | `reports` | Private. Needs the private GHCR host rule. No automerge. |
| 6 | `h3xinfra` | Public infrastructure repository. The Monday `schedule` window. |
| 7 | `h3xinfra-private` | CI validates the Renovate configurations with `RENOVATE_VERSION` (R8). `git-submodules`. |
| 8 | `h3xinfra-apps` | The `automergeSchedule` windows, private GHCR packages, and the application `apps/plumbline` itself. Last, because a bad run here can change the Plumbline deployment. |

The schedule and automerge windows of the repositories stay as they are. The hourly COLD scheduler and the webhook jobs give a run in each window hour (Renovate spec Section 10.4 R7, ADR-021).

### 12.9.5 Steps for one repository

Before the move:

1. Check the rows of Section 12.8.3 for the repository.
2. Export the open pull requests of `renovate[bot]` and the Dependency Dashboard issue with `gh` for the comparison.
3. Check the last Mend run in the Mend portal: no error.

The move:

1. Remove the repository from the installation of the Mend App.
2. For each open pull request of `renovate[bot]`, add ` - autoclosed` to the title. Then close it. Delete its branch.
3. Close the Dependency Dashboard issue of `renovate[bot]`.
4. If the repository has a declared `dryrun` assignment, remove it. Apply layer 35. Then merge the checksum in `h3xinfra-apps`.
5. Start one `api-request` job with `POST /system/v1/jobs/add`. Use a port-forward to `plumbline-api`, because the machine API has no route (Q15).

Keep `rateLimits.github.measurePerJob: true` during the move window. The first and the second normal run of each moved repository then give `coreUsed` for test MT-13. MT-13 reads the `304` counts from the debug log of each run ([Section 6.10](06-depot.md); design decision, ADR-036).

The CLI looks for a closed pull request with the same branch and the same title. If it finds one, it does not open the update again (renovate/lib/workers/repository/update/branch/check-existing.ts:L11-L61). The CLI adds ` - autoclosed` when it closes a pull request itself (renovate/lib/workers/repository/finalize/prune.ts:L105-L106). With the suffix of step 2, these closed pull requests do not block the updates after a rollback. (Inference.) Plumbline sees only the pull requests and issues of its own bot. The CLI filters them by the bot user if `ignorePrAuthor` is off (renovate/lib/modules/platform/github/index.ts:L644, L1036, L1424).

After the move, check these items:

| Check | Pass condition |
| --- | --- |
| First run | The job ends with `success`. |
| Pull requests | The updates of the export come back as pull requests of `coderpunch-plumbline[bot]`, or a log line gives the reason. Newer versions are correct. |
| Dependency Dashboard | A new issue of the Plumbline bot exists. |
| Automerge | The next automerge update merges after `ci-ok`, inside its window. |
| Workflow review | A pull request of the bot that changes a workflow file stays open until the owner approves it (Section 12.8.3). |
| Auto-release | For the three repositories with `auto-release.yml`: the next merge of the bot starts the release workflow. |
| Logs | Loki has the job stdout. The UI shows the log (from M4). |

Updates that the owner closed under Mend can come back. Plumbline does not see the closed pull requests of `renovate[bot]`. (Inference.) Close them again, or add an ignore rule.

### 12.9.6 Host rules from the Mend portal

The Mend portal holds one docker host rule for `ghcr.io` with a user name and a classic personal access token. No `renovate.json` holds it (Renovate spec Section 10.2). The rule reads the private packages `ghcr.io/coderpunch/decapcms-gateway` and `ghcr.io/h3xcat/decapcms-gateway` (h3xinfra-apps `renovate.json` L59).

1. Make a new classic token for the same user with only the scope `read:packages`.
2. Put the host rule into `tenants.coderpunch.host_rules` of the SOPS file of layer 35:

```json
[
  {
    "matchHost": "ghcr.io",
    "hostType": "docker",
    "username": "<GitHub login of the token owner>",
    "password": "<token with read:packages>"
  }
]
```

3. Apply layer 35. The tenant file goes into each job `config.json` (ADR-008, Q8).
4. If test SP-03 shows that an installation token reads the packages, remove the host rule. Then no GHCR token enters a VM.
5. Do not add a Docker Hub credential. Add one only after a measurement shows `429` (Q8, test MT-08).

The texts in `h3xinfra-apps` (`renovate.json` L21, L59) and `reports` (L14) then name the Plumbline tenant host rule, not the portal.

### 12.9.7 Close and rollback

At the close, 14 days (initial) after the last move with no rollback, do these steps:

1. Uninstall the Mend App from the organization.
2. Delete the host rule in the Mend portal. Revoke the old token.
3. Remove `renovate[bot]` from the three actor checks.
4. Remove the queues `dryrun` and `dryrun-nodepot` and the pools `measure` and `measure-nodepot`, if the owner needs no more measurements.

Rollback of one repository (before the close):

1. Remove the repository from the Plumbline App installation. App Sync marks it removed, and Plumbline starts no more jobs.
2. Add ` - autoclosed` to the title of each open pull request of `coderpunch-plumbline[bot]`. Then close it. Delete its branch.
3. Close the Dependency Dashboard issue of the Plumbline bot.
4. Add the repository to the Mend App installation again.

Rollback of all repositories is the same steps for each moved repository. Plumbline can stay deployed for the analysis. To stop all new jobs, set `dispatch_enabled = false` in layer 35. [Section 13.5](13-testing-milestones.md) gives the triggers for a rollback.

Sources: ADR-007, ADR-008, ADR-021, ADR-034, ADR-036; Q8; U-24; Section 12.8.3; P1 §10.6; P2 §10.6; P3 §10.4; Renovate spec Section 10.2, Section 10.3, Section 10.4 (R1, R3, R5, R6, R7, R8); renovate/lib/config/options/index.ts:L707-L714; renovate/lib/workers/repository/update/branch/check-existing.ts:L11-L61; renovate/lib/workers/repository/finalize/prune.ts:L105-L106; renovate/lib/modules/platform/github/index.ts:L644, L1036, L1424; coderpunch/h3xinfra-apps:renovate.json:L21, L59 (accessed 2026-11-28); Section 5.4.1, Section 6.7, Section 9.2, Section 9.5.

## 12.10 Coderpunch configuration values

This is the content of `terraform/layers/35-plumbline/plumbline-config.yaml` at the end of M2. It uses the coderpunch values of [Section 9.7](09-configuration.md). It adds the queues, the assignments and the pools of the cut-over (Section 12.9). The keys follow the schema of [Section 9.2](09-configuration.md). Values in angle brackets are placeholders. The comments name the owner decision or the default.

```yaml
schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: <App ID of coderpunch-plumbline>          # Q13 placeholder name
timeZone: UTC                                       # U-04
sync:
  cron: "0 0,4,8,12,16,20 * * *"                    # EE default
  forkProcessing: ""
schedulers:
  hot: "0 * * * *"                                  # EE default
  cold: "5 * * * *"                                 # hourly (Renovate spec Section 10.4 R7, ADR-021)
  capped: "20 0 * * 0"                              # EE default
  all: "30 0 1 * *"                                 # EE default
  remediate:
    enabled: true                                   # Q5 default
    minSeverity: HIGH                               # Q5 default; the severity values of Section 9.2
webhook:
  debounce: 10s                                     # initial (ADR-004)
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    trustTier: trusted                              # Q6 default
    maxConcurrentJobs: 2                            # Q16 default
    hostRulesFile: /etc/plumbline/secrets/tenants/coderpunch/host-rules.json   # GHCR read-only token (Q8)
    mergeConfidence: false                          # OD-4: no Mend key yet
queues:
  - {name: canary, description: "New job image digests first", locked: true}
  - {name: dryrun, description: "Dry runs before a cut-over", locked: true}
  - {name: dryrun-nodepot, description: "Dry runs without the depot (cycle Z)", locked: true}
assignments:
  repos:
    coderpunch/warren: canary
    # Stage 2 of Section 12.9: one line for each repository that has not moved, for example
    # coderpunch/h3xinfra-apps: dryrun
pools:
  - name: default
    queues: [main]                                  # not [all]: see the difference table below
    class: m
    image: ghcr.io/coderpunch/plumbline-job:<CLI version>@sha256:<index digest>
    maxConcurrentJobs: 6
    jobTimeoutMinutes: 50                           # Q9: maximum; M0 and M1 measure the run times
    depot:
      kv: rw
      http: true
      state: true
      mergeConfidence: false
    egress: public443                               # Q7 default
  - name: canary
    queues: [canary]
    class: m
    maxConcurrentJobs: 1
    image: ghcr.io/coderpunch/plumbline-job:<CLI version>@sha256:<index digest>   # equal to default between updates
    jobTimeoutMinutes: 50
    egress: public443
  - name: measure
    queues: [dryrun]
    class: m
    maxConcurrentJobs: 1                            # one job at a time (Section 6.10)
    image: ghcr.io/coderpunch/plumbline-job:<CLI version>@sha256:<index digest>
    jobTimeoutMinutes: 50
    dryRun: full                                    # pool key of Section 9.2 (Section 12.9.3)
    egress: public443
  - name: measure-nodepot
    queues: [dryrun-nodepot]
    class: m
    maxConcurrentJobs: 1
    image: ghcr.io/coderpunch/plumbline-job:<CLI version>@sha256:<index digest>
    jobTimeoutMinutes: 50
    dryRun: full
    depot: {kv: off, http: false, state: false}
    egress: public443
rateLimits:
  github:
    monitoringEnabled: true
    holdEnabled: true
    lowPercent: 10                                  # default
    measurePerJob: false                            # true during the cycles of MT-08 and the move window of Section 12.9.4 (MT-13)
limits:
  clusterMaxJobs: 6                                 # Q16 default
  perNodeMaxJobs: 2                                 # Q16 default
  tenantStartsPerMinute: 2                          # Q16 default
  defaultClass: m
depot:
  mergeConfidence:
    enabled: false                                  # OD-4: off until the owner adds a Mend key
api:
  enabled: true
  enableSystem: true
  enableJobs: true
  enableReporting: true
  betaPackagesEnabled: true
  enablePrometheusMetrics: false                    # EE path GET /metrics on port 8080 stays off; port 9090 serves the metrics (Section 7.1)
  enableExtension: true
  compatMode: strict                                # OD-3
  serverSecretFile: /etc/plumbline/secrets/api/server-secret
rbac:
  enabled: true                                     # U-45: the coderpunch values turn RBAC on
  oidcGroups:
    k8s-admins: admin
ui:
  signInModes: [gateway]                            # Q15 default
  publicUrl: https://plumbline.app.h3x.cat
  gateway:
    idTokenHeader: X-Oidc-Id-Token
    issuerUrl: https://auth.app.h3x.cat/realms/h3xinfra
    audience: plumbline
events:
  sinks: []                                         # Q17 default: none; Loki reads stdout
logStore:
  type: postgres
```

Differences from the example of Section 9.7:

| Key | Section 9.7 | This file | Reason |
| --- | --- | --- | --- |
| `pools[default].queues` | `[main]` | `[main]` | No difference. With `all`, the default pool would also claim the jobs of the queues `canary`, `dryrun` and `dryrun-nodepot`. A dry-run job then runs without `dryRun: full` and can write to a repository that Mend still serves (rule 1 of Section 12.9.1). |
| `queues`, `assignments`, the pools `canary`, `measure` and `measure-nodepot` | None | Present | The cut-over stages of Section 12.9.2 |
| `ui.publicUrl`, `ui.gateway.*` | Placeholders | The values of Section 12.5 | — |
| `sync`, `rateLimits.github.lowPercent`, `rateLimits.github.measurePerJob`, `limits.defaultClass`, `ui.gateway.idTokenHeader`, `api.serverSecretFile` | Not set | The defaults of Section 9.2 | The file shows them for the review. They change nothing. |

Notes on the values:

- The API switches keep the EE default `false` in the product, also `api.enableExtension` and `api.enablePrometheusMetrics`. These values turn them on, except `api.enablePrometheusMetrics`, because port 9090 serves the metrics ([Section 7.1](07-api-reporting-events.md); ADR-011, Section 9.2).
- The machine API is only in the cluster (Q15). A client needs a Plumbline API key or the server API secret ([Section 8.2](08-auth-rbac-ui.md), [Section 8.3](08-auth-rbac-ui.md)).
- `minSeverity: HIGH` uses the severity names of the GitHub advisories (`LOW`, `MODERATE`, `HIGH`, `CRITICAL`). The CLI writes a severity in upper case. It takes the CVSS base severity if the advisory has a CVSS vector, else the `database_specific.severity` value of the advisory (renovate/lib/workers/repository/process/vulnerabilities.ts:L764-L794). A CVSS v3 base severity uses `MEDIUM`, not `MODERATE`. [Section 9.2](09-configuration.md) gives the accepted values and the map.
- In M1, the depot does not exist yet. Thus, the M1 file sets the global switches `depot.kv.enabled`, `depot.http.enabled` and `depot.state.enabled` of Section 9.2 to `false`. They override the `depot` values of each pool. M2 removes the three keys, and the defaults (`true`) turn the depot on (Section 9.2, [Section 13.4.4](13-testing-milestones.md)).
- The canary pool serves `warren` with the same image as the default pool. A new digest goes to the canary pool first ([Section 10.7.3](10-operations.md)).
- The two measurement pools serve only the queues `dryrun` and `dryrun-nodepot`. No repository uses them after the close of Section 12.9.7.
- The pool key `pools[].dryRun` is in the schema of Section 9.2. The controller writes it as the fixed key `dryRun: full` ([Section 5.4.1](05-execution.md)).

Sources: design.md Part C.5; owner-decisions.md (OD-3, OD-4, Q5 to Q17); ADR-004, ADR-011, ADR-016, ADR-019, ADR-021; U-04, U-45; Renovate spec Section 10.4 (R7); renovate/lib/workers/repository/process/vulnerabilities.ts:L764-L794; Section 6.10, Section 8.2, Section 8.3, Section 9.2, Section 9.7, Section 9.8, Section 10.7.3, Section 12.9.

## 12.11 Parity row of this section

This section owns one EE row. [Appendix A](appendix-a-ee-parity.md) gives the full map.

| Row | Feature | Treatment | Plumbline rule | Subsection |
| --- | --- | --- | --- | --- |
| EE-244 | Chart availability gaps | covered | The chart has rolling updates, network policies and a ServiceMonitor. The h3xinfra deployment has no PodDisruptionBudget, because one can block node drains and kured reboots. Two replicas and a spread over nodes give the availability. | 12.1.1, 12.4.3, 12.4.5, 12.7.1 |

The requirements `FR-OPS-021` and `FR-OPS-022` trace this row ([Section 1.3](01-requirements.md)). `NFR-HA-005` gives the rule without a PodDisruptionBudget ([Section 1.4](01-requirements.md)). Tests DT-04, DT-05 and IN-17 verify them ([Section 13.2](13-testing-milestones.md)).

Sources: r1 EE-244; ADR-020; design.md Part D.2; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-main/templates/appproject.yaml:L42; Appendix A; Section 1.3, Section 1.4.
