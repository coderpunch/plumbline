# 11. Security model and threat model

This section specifies the security model of Plumbline. It lists the assets, the actors and the trust boundaries. It gives these items:

- The threats for each boundary, with their mitigations.
- The limits of Kata.
- The rules for secrets and for the Merge Confidence key.
- The isolation of the depot.
- The supply chain.
- The security tests.

It owns 10 EE parity rows. Section 11.15 lists them.

This section defines these IDs:

- `TB-9` to `TB-12`: trust boundaries that this section adds to `TB-1` to `TB-8` of [Section 2.3](02-architecture.md).
- `TM-01` to `TM-42`: the threats of Section 11.5.

The marks of the design apply: "design decision", "(Inference.)", "initial" and "not measured". The tests T1 to T14 are the tests of r3 §7. V1 to V3 and D1 to D4 are the tests of P3 §10.6. [Section 13.2](13-testing-milestones.md) gives the IDs of the new tests of Section 11.14.

## 11.1 Assets

| Asset | Where it is | Why it matters |
| --- | --- | --- |
| GitHub App private key | `plumbline-controller` only, as a file (ADR-008, ADR-013) | It gives write access to all repositories of each installation, with the permissions of the App. The App has Workflows write (Renovate spec Section 5.3). |
| Job installation tokens | The job Secret and the job VM | Write access to one repository for at most 1 h (ADR-008) |
| Installation tokens of the control plane | Memory of the controller | App Sync, revoke and `GET /rate_limit` calls |
| Webhook secret | `plumbline-webhook`, the GitHub App settings | A forged delivery can add jobs. |
| EE API secret (`serverApiSecret`) | `plumbline-api`, EE clients | Full System API access (EE contract, EE-167) |
| Plumbline API keys | Hashes in PostgreSQL, the clients | Scoped API access (ADR-012) |
| UI sessions and the GitHub tokens of users | PostgreSQL (encrypted tokens), browser cookies | RBAC identity of a user |
| OIDC client secret, GitHub OAuth client secret, session key, encryption key | `plumbline-api`. In the mode `gateway`, Envoy Gateway holds the OIDC client secret instead (Section 11.3.1). | Sign-in and session integrity |
| Valkey admin password and per-job Valkey passwords | Controller; job VMs (each its own password). `depot-kv` has only their SHA-256 hashes. | Write access to the package cache |
| Tenant host-rule secrets (GHCR read-only token) | Controller and job VMs (Q8) | Read access to private images |
| `privateKey` for `encrypted` values (only if the owner uses them) | Controller and job VMs | It decrypts the `encrypted` values (EE-237). |
| Mend Merge Confidence key (only after the owner adds it) | `depot-http` only (OD-4) | Access to the paid Mend API |
| `depot-http` admin token | `plumbline-api`, `depot-http` | Delete operations on the depot cache |
| PostgreSQL role passwords and the database | Each role; `plumbline-pg` | Queue, history, reports, logs, sessions |
| Internal CA private key | The SOPS file of layer `35-plumbline`; a Secret that only cert-manager reads | It can sign certificates for the depot and the job API. |
| Repository data | Clones (job VM only), logs, reports, repository caches, package index | Private code and dependency data (Renovate spec Section 5.14) |
| Integrity of cache data (L1, L2, L3) | `depot-kv`, `depot-http`, `repo_cache` | False data can reach a pull request. |
| Integrity of the default branches of the 8 repositories | GitHub | A token abuse can change code or workflows. |
| Kata nodes and the cluster | `h3xsrv01` to `h3xsrv03`, the control plane | A VM escape gives root on a node (r3 §6). |

Sources: ADR-008, ADR-012, ADR-013; OD-4; Q8; r1 EE-167, EE-237; r3 §6; P1 §9.1; P2 §9.1; P3 §9.1; Renovate spec Sections 5.3, 5.14.

## 11.2 Trust boundaries

### 11.2.1 Actors

| Actor | Controls | Trust |
| --- | --- | --- |
| The owner | The Git repositories `h3xinfra-private`, `h3xinfra-apps` and `coderpunch/plumbline`, Terraform, Sealed Secrets, the cluster | Trusted. The administrator tier of Renovate spec Section 5.14. |
| A user with the role `admin` (Keycloak group `k8s-admins`) | Admin actions in the UI and the API | Trusted. The audit log records each action. |
| A user with write access to a repository | `renovate.json`, presets, package files, scripts | Limited. Renovate accepts no global options from them (Renovate spec Section 5.14). |
| An EE API client | API calls with the EE secret or an API key | Trusted within the scope of its secret |
| GitHub | Webhook deliveries, API answers | Trusted for its API. Plumbline verifies the HMAC and the TLS certificate. |
| Package authors and registries | Package content, install scripts, registry answers | Not trusted |
| Code in a job VM | All that a repository or a dependency can run | Not trusted |
| An internet client | Requests to the public route | Not trusted |

### 11.2.2 Boundaries

ADR-013 splits the control plane into three roles, so that the holder of the App key never reads untrusted input. [Section 2.3](02-architecture.md) defines the boundaries TB-1 to TB-8 and their diagram. This section adds TB-9 to TB-12 for the threat model.

| ID | Boundary | Defined in | Untrusted side | Main controls |
| --- | --- | --- | --- | --- |
| TB-1 | Internet to `plumbline-webhook` | Section 2.3 | All internet clients | Only `/webhook` on the public route (EE-177); 25 MiB cap; HMAC; delivery-ID dedup; insert-only database role |
| TB-2 | Browser to `plumbline-api` through the Gateway. EE API clients in the cluster or on the LAN also reach `plumbline-api` here. | Section 2.3 | Users and API clients | Envoy Gateway OIDC with `k8s-admins` (Q15); ID token check; EE schemes; RBAC; CSRF tokens (ADR-012) |
| TB-3 | Job VM to `plumbline-api:8444` (job API) | Section 2.3 | Repository and dependency code | Job API token for one job; size caps; strict decoders; TLS; network policy |
| TB-4 | Job VM to `depot-kv` and `depot-http` | Section 2.3 | Same | Valkey ACL user for one job and the prefix of one trust domain; mirror allowlist; the Mend key stays in `depot-http`; network policy |
| TB-5 | `plumbline-api` to `plumbline-controller`, through PostgreSQL rows | Section 2.3 | A compromised API role | The controller reads only validated scalars (ADR-013) |
| TB-6 | `plumbline-controller` to the job: the Pod spec and the job Secret | Section 2.3 | (A bug or an attacker in the controller) | Admission policy `plumbline-job-pods`; Role in `plumbline-jobs` only; no App key in a job Secret |
| TB-7 | Job VM to GitHub and the upstreams | Section 2.3 | Repository and dependency code | Token for one repository, 1 h or less; egress only to public TCP 443 (ADR-010, ADR-008) |
| TB-8 | Kata VM to its node | Section 2.3 | Same | Kata hardening; the App key and the controller stay off the Kata nodes (Section 11.6) |
| TB-9 | `plumbline-controller` to GitHub, the Kubernetes API and the `depot-kv` admin user | This section | (The controller has the most power.) | Least privilege; the admission policy applies also to the controller |
| TB-10 | `depot-http` to the upstreams and the Mend API | This section | Registries and their content | TLS; allowlist; anonymous requests; checksums; the Mend key only for two path forms |
| TB-11 | Git and Terraform to the cluster configuration | This section | Authors and reviewers of the Git repositories | Pull request review; schema; pool-only options; AppProject kind list |
| TB-12 | `plumbline-api` to event sinks and S3 | This section | The owners of the sinks | Off by default; TLS; HMAC signatures |

```mermaid
flowchart LR
  GIT["Git repositories and Terraform"] -->|"TB-11 reviewed changes"| CFG["Configuration, Secrets, policies"]
  CTL["plumbline-controller"] -->|"TB-9 App key"| GH["GitHub API"]
  CTL -->|"TB-9 Role in plumbline-jobs"| K8S["Kubernetes API"]
  CTL -->|"TB-9 admin user"| KV["depot-kv"]
  DH["depot-http"] -->|"TB-10 anonymous GET"| UP["Registries and tool hosts"]
  DH -->|"TB-10 Mend key"| MEND["Mend API"]
  API["plumbline-api"] -->|"TB-12 HMAC, TLS"| SINK["Event sinks and S3"]
```

### 11.2.3 Exposure of the API (EE-177)

EE warns: do not expose the API to the internet, because it can show private repository names (EE-177). Plumbline applies these rules (Q15):

1. The public route forwards only the path prefix `/webhook` to `plumbline-webhook`.
2. The UI route is on the internet behind the Envoy Gateway OIDC filter with the `k8s-admins` group gate. It forwards only `/ui` and `/oauth/` to `plumbline-api`. It also matches `Exact /oauth2/callback` and `Exact /oauth2/sign_out`, the paths of the OIDC filter. The filter answers them, and they never reach `plumbline-api` ([Section 12.5.1](12-h3xinfra-deployment.md)). The browser code calls only paths under `/ui`. The UI calls the API in the process with the identity of the user (ADR-014).
3. The machine API paths `/api`, `/system` and `/plumbline` are not on any internet route. EE API clients use the Service in the cluster or a LAN route.
4. [Section 12.5](12-h3xinfra-deployment.md) gives the routes and the `EXPOSURE_MATRIX.md` row.

Sources: ADR-008, ADR-010, ADR-012, ADR-013, ADR-014; Q15; r1 EE-177; P1 §9.2; P3 §9.2; Renovate spec Section 5.14; Section 2.2.

## 11.3 Secret inventory and lifetimes

### 11.3.1 Inventory

| Secret | Process that reads it | Store | Lifetime | In a job VM |
| --- | --- | --- | --- | --- |
| GitHub App private key | Controller | Secret in `plumbline-system`, from SOPS through Terraform; a file at `PLUMBLINE_GITHUB_APP_KEY_FILE` | Until the owner changes it | No |
| Job installation token | Controller (memory, until the revoke; after a restart it reads the job Secret again); the CLI | Job Secret `plumbline-job-<jobId>`, key `config.json` | Until the Pod ends; at most 1 h (ADR-008) | Yes |
| Control-plane installation tokens | Controller | Memory only | At most 1 h | No |
| Job API token (256 random bits) | The wrapper. The controller writes its SHA-256 hash, and `plumbline-api` checks the hash. | Job Secret, key `job-token`; the hash in the table `job_token` ([Section 3.2.6](03-data-model.md)) | Until the Pod ends, plus 60 s (`limits.jobTokenGrace`, ADR-008) | Yes |
| Per-job Valkey password | The CLI; the controller makes it. Valkey gets only its SHA-256 hash (`#<hash>`, [Section 6.3](06-depot.md)). | Job Secret, `RENOVATE_REDIS_URL` in the `env` file (I-01) | Until the job ends. The controller then deletes the ACL user (ADR-009). | Yes |
| Valkey admin password | Controller. `depot-kv` gets only its SHA-256 hash in `users.acl`. | Terraform Secrets: `plumbline-depot-kv-admin` in `plumbline-system`, `plumbline-depot-kv-acl` (hash only) in `plumbline` ([Section 12.2.4](12-h3xinfra-deployment.md)) | Until the owner changes it | No |
| Tenant host-rule secrets: the GHCR read-only token; a Docker Hub token only after a measurement shows `429` (Q8) | Controller; the CLI | Terraform Secret in `plumbline-system`; copied into each job `config.json` | Until the owner changes it. The owner sets the interval. | Yes (Q8) |
| Job token for one project on GitLab or Bitbucket Data Center (M7; `platform.jobCredential: project-token`, the default; ADR-032) | Controller (it makes the token for each job and revokes it at the job end); the CLI | Job Secret, key `config.json`; in the `redact` list | Until the job ends. The platform expiry is one day ([Section 5.5](05-execution.md)). | Yes |
| Bot user token of the platform connection on GitLab or Bitbucket Data Center (M7, ADR-032) | Controller. The CLI only with the explicit setting `platform.jobCredential: bot-token`. | Terraform Secret (`gitlab.patFile`, `bitbucket.patFile`, [Section 9.3](09-configuration.md)). With `bot-token`, the controller copies it into each job `config.json` of that platform and into the `redact` list. | Until the owner changes it | No with `project-token`. Yes with `bot-token` (Section 11.7). |
| `privateKey` (only if the owner uses `encrypted` values) | Controller; the CLI | Terraform Secret; job `config.json` | Until the owner changes it. Use `privateKeyOld` during a change (Renovate spec Section 5.4). | Yes (EE-237) |
| Webhook secret | `plumbline-webhook` | SealedSecret `plumbline-webhook-secret` in `plumbline`; the App settings | Until the owner changes it | No |
| EE API secret | `plumbline-api` | SealedSecret `plumbline-api-secrets`, a file (`PLUMBLINE_API_SERVER_SECRET_FILE`) | Until the owner changes it | No |
| Plumbline API keys `plb_<id>_<secret>` | `plumbline-api` (hash only) | `api_key` table | The expiry of each key (ADR-012) | No |
| Session key, encryption key | `plumbline-api` | SealedSecret `plumbline-api-secrets` | Until the owner changes them. A new session key signs out all users. | No |
| OIDC client secret | `plumbline-api` in the `oidc` mode; Envoy Gateway in the `gateway` mode ([Section 8.5](08-auth-rbac-ui.md)) | h3xinfra: Terraform Secret `plumbline-ui-oidc` for Envoy Gateway ([Section 12.2.4](12-h3xinfra-deployment.md)); Keycloak | Until the owner changes it | No |
| GitHub OAuth client secret (only if the owner uses it) | `plumbline-api` | SealedSecret; GitHub | Until the owner changes it | No |
| GitHub tokens of UI users | `plumbline-api` | `ui_session`, encrypted with AES-256-GCM ([Section 8.5](08-auth-rbac-ui.md); P2 §3.2) | The session lifetime, 12 h by default (U-35) | No |
| `depot-http` admin token | `plumbline-api`, `depot-http` | SealedSecret `plumbline-depot-http-admin` | Until the owner changes it | No |
| Mend Merge Confidence key | `depot-http` only | SealedSecret `plumbline-mc-key` in `plumbline`, a file mounted only into `depot-http` (`depot.mergeConfidence.keyFile`, `PLUMBLINE_MC_KEY_FILE`, Section 11.12) | Until the owner changes it | No |
| PostgreSQL role passwords | Each role | The SOPS file of layer `35-plumbline`. Terraform writes the CNPG role Secrets and one `pgpass` Secret for each role ([Section 12.2.4](12-h3xinfra-deployment.md), ADR-020). | Until the owner changes them | No |
| Internal CA private key | cert-manager | The SOPS file of layer `35-plumbline` (key `ca.key`); the Secret `plumbline-internal-ca` in `cert-manager`, which only cert-manager reads (Section 11.8.5) | The CA lifetime | No. Only the CA certificate is in the job Secret, as the key `ca.crt`. |
| S3 credentials, event sink credentials (optional) | `plumbline-api` | SealedSecret | Until the owner changes them | No (EE-099) |

### 11.3.2 Rules for secrets

1. Each secret reaches a process as a file. The configuration names the file with a `*_FILE` variable ([Section 9.3](09-configuration.md)). No Pod spec has a secret in `env`.
2. The job Pod spec has one `env` entry, `PLUMBLINE_JOB_DIR` (ADR-007). The job Secret is mounted read-only at `/plumbline/job` (I-01). The Pod of the configuration check job has a second `env` entry, `PLUMBLINE_MODE=validate`, which is not a secret ([Section 5.16](05-execution.md), ADR-025).
3. No secret is in a ConfigMap, in the YAML configuration file or in Helm values. PostgreSQL holds only hashes (API keys, job API tokens) and AES-GCM ciphertext (tokens of UI users).
4. The job installation token is never in PostgreSQL (ADR-008).
5. The token request always sends `repositories` and `permissions` (ADR-008). The prototype sends no request body (prototype:internal/ghapp/ghapp.go:L244-L246). Without `repositories` and `permissions`, the token gets all repositories and all permissions of the installation (GitHub documentation). The port must add the body (OD-1).
6. The controller revokes the job token at the Pod end, on a cancel, after `maxPending` and on a node loss. It always revokes before a re-queue (ADR-008).
7. The job Secret has an ownerReference to its Pod. The controller deletes both at the end (ADR-006).
8. A role refuses to start without its secrets. No secret has a default value. The EE API secret must have 32 bytes or more. The role refuses `abc123` (the EE chart default), `renovate` (the EE webhook default) and `renovate-api-secret` (the EE OpenAPI example) (ADR-012, r1 §4, [Section 8.2](08-auth-rbac-ui.md)). The role `api` refuses the S3 key value `minioadmin`, the example of the S3 documentation (CHK-26, [Section 9.8](09-configuration.md), ADR-037).
9. Each secret comparison runs in constant time (`hmac.Equal`, prototype:internal/httpserver/httpserver.go:L46, L110).
10. The controller replaces the exact bytes of each job secret with `**redacted**` in stdout chunks before it stores them (ADR-023, [Section 5.11.1](05-execution.md)). The exact values of the job secrets are present only in the VM. Thus the job wrapper replaces them in the debug log and the report before the upload. The job Secret has the key `redact` for this step. It lists the exact secret values of the job, one for each line. These values are also in `config.json`, `env` or `job-token`. Thus the key adds no new secret to the VM ([Section 5.2.5](05-execution.md)). `plumbline-api` redacts the artifact errors of the debug log by pattern only ([Section 7.6](07-api-reporting-events.md)). Each role also redacts its own secrets in its log ([Section 10.6](10-operations.md)).
11. The controller never gives its own environment to a job, because the job is a separate Pod. The prototype removed its secrets from the environment of the CLI child process (prototype:internal/runner/runner.go:L114-L128). Plumbline does not need that step.
12. A crash between the mint and the Secret create leaves a token that nobody can revoke. It expires within 1 h. The owner accepts this (ADR-008).

### 11.3.3 Changes and incident response

Routine change of the GitHub App key:

1. Generate a new private key in the App settings.
2. Update the SOPS file of layer `35-plumbline`. Then apply the layer ([Section 12.2](12-h3xinfra-deployment.md)).
3. Check that App Sync works: `plumbline_app_sync_last_success_timestamp_seconds` increases.
4. Delete the old key in the App settings.

If the App key possibly leaked, do these steps. They follow the runner App procedure of h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L598-L621:

1. Suspend the App installation (organization Settings > Third-party Access > GitHub Apps). This ends the access of the key immediately.
2. Set `PLUMBLINE_DISPATCH_ENABLED=false` ([Section 9.3](09-configuration.md)).
3. Delete the App private key in the App settings.
4. Review the pushes, pull requests and workflow changes of the bot since the possible leak.
5. Generate a new key. Update the SOPS file and apply layer `35-plumbline`.
6. Unsuspend the installation. If the owner installs the App again, the new installation has a new installation ID.
7. Start dispatch again. Check one job.

Change of other secrets:

| Secret | Procedure | Effect during the change |
| --- | --- | --- |
| Webhook secret | Change the SealedSecret and the App settings at the same time. Restart `plumbline-webhook`. | Deliveries between the two changes fail with `401`. App Sync asks GitHub to send them again (P1 §4.1). |
| EE API secret | Add the new value as a second line of the SealedSecret ([Section 8.2](08-auth-rbac-ui.md)). The checksum annotation restarts `plumbline-api`. Give the new value to the EE clients. Then remove the old line. | Both values work between the two changes. After the second change, clients with the old value get `401`. |
| GHCR read-only token | Make a new token with package read access only. Change the Terraform Secret. Wait until the controller uses the new value. The kubelet updates the mounted file, and the controller reads the tenant files at each dispatch ([Section 5.5.1](05-execution.md)). Then revoke the old token. | Jobs that started before the change use the old token until they end. A job that starts after the revoke with the old value gets `401` from GHCR. |
| Valkey admin password | Change `depot_kv.admin_password` in the SOPS file. Apply layer `35-plumbline`, which writes both Secrets. Restart `depot-kv`. Then restart the controller. | Cold L1 ([Section 10.1.3](10-operations.md)). |
| Session key | Change the SealedSecret. Restart `plumbline-api`. | All users sign in again. |
| UI encryption key | The file `ui.encryptionKeyFile` can have two lines. Line 1 encrypts, and both lines decrypt ([Section 8.5](08-auth-rbac-ui.md), ADR-034). Put the new key in line 1 and the old key in line 2. After the maximum session age, remove line 2. | None. Without line 2, each stored GitHub token of a UI user is lost, and these users sign in again. |
| PostgreSQL role passwords | Steps below. | New connections of a role fail between the CNPG change and the restart of that role. |
| `depot-http` admin token | The file can have two lines. `depot-http` accepts each line, and `plumbline-api` sends line 1. Step 1: add the new value as line 2. Step 2: put the new value in line 1 and the old value in line 2. Step 3: remove the old value. The checksum annotations restart both roles after each step. | Both values work during the change. |
| OIDC client secret (mode `gateway`) | Change `oidc.client_secret` in the SOPS file. Run the Keycloak standup, which reads this key ([Section 12.5.3](12-h3xinfra-deployment.md)). Then increase `oidc_secret_revision` and apply layer `35-plumbline`. | Between the two steps, a new sign-in fails. (Inference: a session that exists continues until its next token refresh.) |
| Leaf certificate of the internal CA | cert-manager renews each leaf 30 days before its end, with a new key (`rotationPolicy: Always`). To replace a leaf early, run `cmctl renew <certificate>` in its namespace. The roles load the new file as Section 11.8.5 gives. | None for the Go roles and PostgreSQL. `depot-kv` restarts and starts cold. |
| Mend key | Section 11.12. | — |

Change of the PostgreSQL role passwords (ADR-034):

1. Change the keys `postgres.<role>` in the SOPS file of layer `35-plumbline`. Increase `postgres_passwords_revision`.
2. Apply layer `35-plumbline`. It writes the CNPG role Secrets and the `pgpass` Secrets ([Section 12.2.4](12-h3xinfra-deployment.md)).
3. CNPG sets the new password of each managed role. The four roles, also `plumbline_migrate`, are managed roles ([Section 12.2.7](12-h3xinfra-deployment.md)).
4. Restart `plumbline-controller`, `plumbline-api` and `plumbline-webhook`. Each role reads its `pgpass` file at start ([Section 9.3](09-configuration.md)).
5. Check that each role is ready and that the migration connection of the controller works.

Do this change outside the automerge windows of the repositories. If CNPG does not set the password of `plumbline_migrate`, run `ALTER ROLE plumbline_migrate PASSWORD` with `kubectl cnpg psql` before step 4.

The internal CA has no revocation list. Thus, a leaf certificate with a leaked key stays valid until its end. If a leaf key possibly leaked, change the CA with the steps of Section 11.8.5.

Sources: ADR-006, ADR-007, ADR-008, ADR-009, ADR-012, ADR-020, ADR-023, ADR-025, ADR-032, ADR-034, ADR-037; OD-1, OD-4; Q8; r1 EE-099, EE-237, U-35, §4; P1 §4.1; P2 §3.2, §9.2; P3 §9.4; Sections 3.2.6, 5.11.1, 5.16, 6.3, 7.6, 8.2, 8.5, 9.3, 11.8.5, 12.2.4, 12.2.7, 12.4.4, 12.5.3; I-01 (Section 2.5); Renovate spec Section 5.4; `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L141` (`abc123`); `renovate-ce-ee/docs/configuration-options.md:L156` (`renovate`); `renovate-ce-ee/docs/openapi-enterprise.yaml:L1566-L1568` (`renovate-api-secret`); GitHub documentation: an installation token expires after 1 hour; `repositories` and `permissions` limit it (https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app, accessed 2026-11-28); prototype:internal/ghapp/ghapp.go:L244-L246; prototype:internal/httpserver/httpserver.go:L34-L47, L100-L113; prototype:internal/runner/runner.go:L114-L128; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L598-L621.

## 11.4 Database roles, Kubernetes RBAC and Pod security

### 11.4.1 Database roles

[Section 3.2](03-data-model.md) names the writer role of each table. Section 3.2.12 gives the grants and the row-level security policies as SQL. These security rules apply to them (design decision):

| Role | Used by | Rules |
| --- | --- | --- |
| `plumbline_migrate` | The controller, only during the migration at start (U-39) | Owner of the schema; DDL. The controller closes this connection after the migration. |
| `plumbline_controller` | Controller | The rights of its tables in Section 3.2. On `webhook_inbox` only `SELECT (delivery_id)`. Row-level security lets it change only the lease row `controller`. No DDL. |
| `plumbline_api` | API | The rights of its tables in Section 3.2. Row-level security lets it insert, change and delete only `pending` job rows, and change only the lease row `events`. It asks for the cancel of an active job through `job_cancel`. No DDL. |
| `plumbline_webhook` | Webhook | `INSERT` on the columns of a delivery in `webhook_inbox`, `SELECT` of the column `delivery_id`, and `SELECT` on `schema_migrations`. Nothing else. |

Two facts of PostgreSQL apply to the webhook role (https://www.postgresql.org/docs/18/sql-insert.html, accessed 2026-11-28):

- All forms of `ON CONFLICT` need `SELECT` on the columns that the conflict target names, also the columns of the arbiter constraint. Thus `INSERT ... ON CONFLICT (delivery_id) DO NOTHING` needs `SELECT` on `delivery_id`, and on no other column.
- `RETURNING` needs `SELECT` on the returned columns. Thus the role uses no `RETURNING` clause. The command tag `INSERT 0 1` tells a new delivery, and `INSERT 0 0` tells a duplicate.

Table owners normally bypass row-level security, unless the table has `FORCE ROW LEVEL SECURITY`. Superusers and roles with `BYPASSRLS` always bypass it (https://www.postgresql.org/docs/18/ddl-rowsecurity.html, accessed 2026-11-28). `plumbline_migrate` owns all tables. No other role owns a table or has `BYPASSRLS`. All roles connect with TLS and `PGSSLMODE=verify-full`, so they verify the CNPG server certificate ([Section 12.2.5](12-h3xinfra-deployment.md)).

### 11.4.2 Kubernetes RBAC

| ServiceAccount | Namespace | Rights | Token mounted |
| --- | --- | --- | --- |
| `plumbline-controller` | `plumbline-system` | Role in `plumbline-jobs`: `pods` `create`, `get`, `list`, `watch`, `delete`; `secrets` the same and `patch`, for the ownerReference of step 7 of [Section 5.1](05-execution.md); `pods/log` `get`; `resourcequotas` `get`, `list`, `watch`, for the gate `quota`. ClusterRole: `nodes` `get`, `list`, `watch`, for the cluster cap and the node loss (ADR-006); `namespaces` `get` for the one name `plumbline-jobs`, for the probe of the gate `kube-api` ([Section 4.9](04-discovery-scheduling.md), ADR-026). Nothing else. [Section 5.8.3](05-execution.md) owns the Role. | Yes |
| `plumbline-api` | `plumbline` | None | No |
| `plumbline-webhook` | `plumbline` | None | No |
| `depot-kv`, `depot-http` | `plumbline` | None | No |
| `plumbline-job` | `plumbline-jobs` | None | No (`automountServiceAccountToken: false`) |
| Argo CD | `plumbline` | The kinds of the AppProject `h3xinfra-plumbline` only. No Pods in `plumbline-jobs` (r3 §5.8). | — |

The controller has no `update` or `patch` of Pods, no `update` of Secrets, no `pods/exec`, `pods/attach`, `pods/portforward` or `pods/ephemeralcontainers`, and no Secret access outside `plumbline-jobs`. The mogenius operator has `get` on Secrets in all namespaces (r4 §2.13). Plumbline does not copy that.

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
```

The ValidatingAdmissionPolicy `plumbline-job-pods` applies to each Pod create and update in `plumbline-jobs` and to `pods/ephemeralcontainers`, from all clients, also from the controller (r3 §5.8). [Section 5.8](05-execution.md) gives its rules. They pin `runtimeClassName: kata-ci`, the digest pattern of the job image, the command, the single `env` entry and the volume list. They refuse ephemeral containers and `io.katacontainers.` annotations. `failurePolicy` is `Fail`.

The same policy object allows a second shape, for the Pod of the configuration check job ([Section 5.16](05-execution.md), ADR-025). No second policy object exists. This Pod has the label `plumbline.h3x.cat/kind: validate`. A job Pod has the label `plumbline.h3x.cat/kind: job`. The CEL variable `validate` of the policy selects the shape (Section 5.8.1). The second shape pins these items:

- The same RuntimeClass, security contexts, image rule and commands as a job Pod.
- The name `plumbline-validate-<16 hex characters>` and exactly four labels, with the class `s`.
- Two `env` entries in this order: `PLUMBLINE_JOB_DIR`, then `PLUMBLINE_MODE=validate`.
- A deadline of 300 s at most and the limits of class `s` at most.
- The two work disks and only the Secret with the name of the Pod.
- No ServiceAccount token.

The policy refuses a Pod that has neither shape. The Secret of a validate Pod holds no secret value: each value is the fixed text `redacted`. The NetworkPolicy `plumbline-jobs-validate` selects this Pod and has no rule. Thus, it denies all ingress and all egress of this Pod, also DNS ([Section 5.7](05-execution.md)). The Pod gets no token, no Valkey user and no host rule with a credential.

The product repository ships the admission policy, the Role, the ResourceQuota, the PriorityClass and the network policies of the job namespace as the chart `plumbline-job-namespace` ([Section 10.9](10-operations.md), ADR-027). On h3xinfra, layer `35-plumbline` applies the rendered output of this chart ([Section 12.6](12-h3xinfra-deployment.md)).

### 11.4.3 Pod security (EE-213)

The EE chart sets `runAsNonRoot`, `RuntimeDefault` seccomp, user `12021`, no privilege escalation, drop `ALL`, `readOnlyRootFilesystem: false` and no ServiceAccount token (EE-213). Plumbline is stricter:

| Field | EE chart | Plumbline control-plane Pods | Plumbline job Pod |
| --- | --- | --- | --- |
| `runAsNonRoot` | `true` | `true` | `true` for the container `renovate`. The init container `prepare` runs as root with `CHOWN` only, until test T5 passes. |
| `runAsUser` | `12021` | The non-root user of the image | `12021` |
| `seccompProfile` | `RuntimeDefault` | `RuntimeDefault` | `RuntimeDefault`. Kata does not apply it in the guest (r3 §2.2 inference). |
| `allowPrivilegeEscalation` | `false` | `false` | `false` |
| Capabilities | Drop `ALL` | Drop `ALL` | Drop `ALL`. The init container adds `CHOWN` only. |
| `readOnlyRootFilesystem` | `false` | `true` | `true` (EE-212, test T12) |
| `automountServiceAccountToken` | `false` | `false`, except the controller | `false` |
| Pod Security of the namespace | — | `restricted` for `plumbline-system` and `plumbline` | Enforce `baseline`, warn and audit `restricted`. `baseline` allows the capability `CHOWN` and a root user. Enforce `restricted` after T5 removes the init container. |
| Admission | — | The GitOps Pod policies for the Argo CD parts ([Section 12.3](12-h3xinfra-deployment.md)) | VAP `plumbline-job-pods` |

Sources: ADR-006, ADR-007, ADR-013, ADR-020, ADR-025, ADR-026, ADR-027; r1 EE-212, EE-213, U-39; r3 §2.2, §5.8; r4 §2.13; P1 §9.3; P2 §5.9, §9.3; P3 §9.3 (TM-9); Sections 3.2.12, 3.3.11, 4.9, 5.1, 5.7, 5.8, 5.16, 10.9, 12.2.5, 12.6; `renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L340-L351` (EE security context); PostgreSQL documentation for `INSERT` privileges (https://www.postgresql.org/docs/18/sql-insert.html, accessed 2026-11-28); PostgreSQL documentation for row security (https://www.postgresql.org/docs/18/ddl-rowsecurity.html, accessed 2026-11-28); Kubernetes Pod Security Standards, `baseline` capabilities (https://kubernetes.io/docs/concepts/security/pod-security-standards/, accessed 2026-11-28).

## 11.5 Threats and mitigations

The table uses the STRIDE categories:

| Letter | Category |
| --- | --- |
| S | "Spoofing" of an identity |
| T | "Tampering" with data |
| R | "Repudiation" of an action |
| I | "Information disclosure" |
| D | "Denial of service" |
| E | "Elevation of privilege" |

Section 11.14 maps the threats to the tests.

### 11.5.1 TB-1: internet to `plumbline-webhook`

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-01 | S | A forged delivery adds jobs or changes pull request records. | HMAC-SHA256 of the raw body against `X-Hub-Signature-256`, in constant time (prototype:internal/httpserver/httpserver.go:L34-L47). No default secret. The skip switch exists only in development mode (EE-038). | A leaked secret allows load, not code. The caps limit the load. |
| TM-02 | T, R | An attacker sends a captured delivery again. | `X-GitHub-Delivery` is unique in `webhook_inbox`. GitHub sends the same ID in a redelivery (P1 §4.3; GitHub webhook documentation). | After the 7-day inbox retention, a replay can add one job. |
| TM-03 | D | A flood of requests or of large bodies | Body cap 25 MiB (`25 << 20` bytes). A `Content-Length` above the cap gets `413` before the read. The first 64 KiB of each body are outside the body budget of the process. This budget limits the rest: 50 MiB for the large bodies and 7 MiB for those of up to 1 MiB. A request waits for it for at most 2 s, and then gets `503` with `Retry-After`. The read of a body ends 10 s after the header (Section 4.5.1, ADR-040). A connection limit and a header limit bound the rest ([Section 7.1](07-api-reporting-events.md), ADR-040). GitHub caps payloads at 25 MB and does not send a larger payload (prototype:internal/httpserver/httpserver.go:L32; GitHub documentation). The role only adds a row. One `pending` job for each repository and a 10 s debounce (ADR-004). Alert `PlumblineWebhookInboxBacklog`. | Load on PostgreSQL; a flood can make genuine deliveries get `503`. Slow clients can also stop deliveries, for 10 s each time: 2 clients that each send 64 KiB of a body of 25 MiB stop those above 1 MiB, 7 clients that each send 64 KiB of a body of 1 MiB stop those between 64 KiB and 1 MiB, and 128 clients take all connections (Section 4.5.1). GitHub does not send a refused delivery again by itself. App Sync redelivery (Section 4.2.6) and the schedules find the changes later. |
| TM-04 | E, I | The public route reaches the API (EE-177). | Only `/webhook` on the public route (Section 11.2.3). The role serves only `/webhook`, `/livez` and `/readyz`. It has no Kubernetes rights and only `INSERT` on the inbox (ADR-013). | — |
| TM-05 | I | An error answer shows internal data. | No database error text in answers (prototype:internal/httpserver/httpserver.go:L88-L89). | — |

### 11.5.2 TB-2: browsers and API clients to `plumbline-api`

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-06 | S | An attacker steals or guesses the EE API secret. | A file only; 32 bytes or more; `abc123`, `renovate` and `renovate-api-secret` refused; comparison in constant time (ADR-012). The machine API is only in the cluster or on the LAN (Q15). Scoped API keys as the better choice. Audit rows. | The EE secret has full System API access (EE contract). |
| TM-07 | S | A forged user header in gateway mode | Plumbline checks the forwarded ID token: the JWKS signature, the issuer, the audience and the expiry. It never trusts a plain user header (ADR-012). | — |
| TM-08 | E | A user gets more rights than the platform gives. | GitHub RBAC with the EE-172 map; `triage` gives `repo:read` (U-33). Caches keyed by the SHA-256 of the token: scope TTL 5 min, identity TTL 1 h (U-54). Lists show only items with access (U-34). | A removed GitHub permission can stay for up to 5 min. |
| TM-09 | T | CSRF or the theft of a UI session | `HttpOnly`, `Secure`, `SameSite=Lax` cookies; CSRF tokens; a strict CSP; no CDN; sessions in PostgreSQL with a 12 h lifetime (ADR-012, ADR-014). | — |
| TM-10 | I | The API shows private repository names, logs or reports. | API switches off by default (ADR-011). Logs need `repo:read`. Only the UI paths are on the internet (Section 11.2.3). | Logs contain repository data (Renovate spec Section 5.14). |
| TM-11 | D | An expensive GraphQL query, or a query or a page of the UI over large values that a hostile repository put into the package index | Depth and cost limits, the fields of introspection included (EE-164); page size limits (EE-105), in nodes and in bytes; limits for the selections and the names of a document before its validation; a time limit checked before each field; a memory budget for each operation, and at most 4 GraphQL requests at the same time in a replica ([Section 7.7](07-api-reporting-events.md)). The pages of the UI show at most 256 characters of each value of the index and at most 10 update targets of one usage, and a replica builds at most 4 pages at the same time ([Section 8.6](08-auth-rbac-ui.md) "Memory of the pages"). | A client with GraphQL access can keep the 4 places of a replica busy, for example with slow reads up to the write deadline. Other GraphQL requests then get `500`. The other operations of the API and the UI go on. A user with a UI session can keep the 4 places of the pages busy in the same way. Other pages then get the `503` page after 10 s. The API, the log download and the live log stream go on. |
| TM-12 | R | An admin action leaves no trace. | One `audit_log` row for each admin action, kept 365 days (P2 §3.5). | — |

### 11.5.3 TB-3: job VM to the job API

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-13 | S | A job uses the identity of another job. | One job API token for each job (256 bits; the API stores only the hash). One Valkey user for each job. Each job token names one repository (ADR-008, ADR-009). | — |
| TM-14 | T | A job uploads a hostile report, log or repository cache. | A size cap for each `PUT`; strict decoders; a JSON schema check; data limited to the repository of the token. A memory limit for each decode of the ingest, a memory budget for the decoded report entries of each replica, a cap on the list elements of a report that the ingest converts, and limits on the stored values and on the facts that the ingest keeps from the debug log ([Section 7.6](07-api-reporting-events.md), step 2). A memory limit of the `plumbline-api` container above the sum of these bounds and of the upload budget ([Section 10.2](10-operations.md)). Only `plumbline-api` parses uploads (ADR-013). An empty or failed upload never replaces a stored cache (r2 §7.6). | A job can change the report and the package rows of its own repository. |
| TM-15 | T | A job forges its result. | Kubernetes reasons come first: `OOMKilled`, `DeadlineExceeded`, `Evicted` (r3 §5.11). The controller reads only validated scalars of `job_result` (ADR-013). | A job can set the status of its own repository. |

### 11.5.4 TB-4: job VM to `depot-kv` and `depot-http`

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-16 | T | A job writes false data into `depot-kv` for its trust domain. | Section 11.11. | Q6 (Section 11.7) |
| TM-17 | I | A job reads the cache data of another trust domain. | Section 11.11: one prefix and one ACL key pattern for each trust domain. | — |
| TM-18 | T | A job makes `depot-http` store false data. | Section 11.11. | — |
| TM-19 | E | A job uses `depot-http` as an open proxy to internal hosts. | Mirror mode for allowlisted hosts and paths only. `depot-http` refuses internal and metadata addresses (r2 I8). | — |
| TM-20 | D | A job floods a shared service. | A per-host budget for misses in `depot-http`; size caps on the job API; connection limits for each listener and each client address ([Section 7.1](07-api-reporting-events.md)); limits of `depot-kv` for the keys, for one value, for the buffers of all connections and for the number of connections ([Section 6.2](06-depot.md)); network policy (ADR-009, ADR-010, ADR-040). | Other jobs can get slower answers and fewer cache hits. While one job holds all 500 connections of `depot-kv`, new jobs run without the shared package cache. |
| TM-41 | D | A job chooses the shape of its uploads, log lines and requests so that a role needs more memory than its container has. The role stops, reads the same rows after the restart and stops again. | Each part of a role that can hold more than about 5 MiB has a bound, and the sum of a role stays below its soft memory limit ([Section 10.2.5](10-operations.md), ADR-040). A test of each part sends hostile input. A refused value never stops the ingest of the other values. | Others can wait or get `503` while the job uses its part of a budget. The task of a report or a webhook that fails three times ends as failed, so it does not come back. |
| TM-21 | I | A job uses the Merge Confidence proxy for other Mend paths, or a job of a tenant without Merge Confidence uses the proxy. | Two path forms and `GET` only. The proxy never forwards a header of the client (Section 11.12). | Jobs spend the Mend quota of the owner. A job of another tenant can call `/mc/` (Section 11.7). |

### 11.5.5 TB-5: `plumbline-api` to `plumbline-controller`

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-22 | E | A compromised API steers the controller. | The controller reads only the scalar columns of `job_result` and the queue rows. It checks each enum and each range. It parses no JSON that the API wrote. The job configuration comes only from the YAML file and the `org` and `repo` rows ([Section 5.4](05-execution.md)). The API has no Kubernetes rights and no App key (ADR-013). | The API can add or delete `pending` jobs and change queue assignments. |
| TM-23 | E | A queue assignment moves a repository into a pool that allows commands. | A pool that sets a pool-only option that allows code to run (`allowedCommands`, `allowScripts`, `allowedUnsafeExecutions`, `allowPlugins`) serves only queues that the YAML file declares. The API refuses an assignment to such a queue with `409` and the code `exec-pool-queue` ([Section 7.2](07-api-reporting-events.md)). (Design decision of this section; [Section 4.8](04-discovery-scheduling.md) applies it.) The CLI option `allowShellExecutorForPostUpgradeCommands` also changes how commands run, but only with `allowedCommands` (`renovate/lib/config/options/index.ts:L1289-L1295`). Thus the list of four is enough. | — |
| TM-24 | D | A compromised API floods the task and job tables. | The caps and gates of the dispatcher; one `pending` job for each repository | Queue delays |

### 11.5.6 TB-6: `plumbline-controller` to the job

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-25 | E, I | The controller makes a job Pod with more rights or with a wrong Secret, through a bug or an attacker. | The VAP `plumbline-job-pods` checks each Pod from all clients (Section 11.4.2). It pins the image digest, `kata-ci`, the command and the single `env` entry. It allows no ServiceAccount token and only the Secret with the name of the Pod. For a validate Pod, it allows only the second shape of Section 11.4.2. The controller never writes the App key into a job Secret ([Section 2.3](02-architecture.md)). | The VAP cannot check the content of the job Secret. |
| TM-26 | T | Two runs on one repository: two leaders, or two bots | A lease with holder and epoch; one active job for each repository (unique index); the fixed Pod name; revoke before a re-queue. The cut-over removes each repository from the Mend App first (Renovate spec Section 10.4, R1). | — |

### 11.5.7 TB-7: job VM to GitHub and the upstreams

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-27 | I | Code in a job sends repository data or secrets to a public host. | Egress only to public TCP 443. The network policy denies all private ranges (ADR-010). The token has one repository and at most 1 h. | Q7: any public 443 host. A FQDN allowlist comes after test T6. |
| TM-28 | E | Code in a job uses the token to push to the default branch or to change workflows. | One repository; explicit permissions; revoke at the end. `allowScripts: false`; empty `allowedCommands` and `allowedUnsafeExecutions` ([Section 5.4](05-execution.md)). Rulesets that require `ci-ok` on all 8 repositories, without a bypass for the Plumbline App (r3 §6; [Section 12.8](12-h3xinfra-deployment.md)). This ruleset stops a direct push without a passed check. The same ruleset requires a pull request and a review from the code owners, and the owner is the code owner of the workflow files (the rule below this table, ADR-034). Thus, the token cannot merge a workflow change. Test SP-20 confirms it. The alert `PlumblineSuspectPush` detects a direct push of the bot to the default branch. | The job can push to the branches of its repository until it ends. The code owner review covers only the paths of `CODEOWNERS`. Code in a job can still merge a change of another file, if `ci-ok` passes for it. A repository without the ruleset has no control for the workflow path (Section 11.7). |
| TM-29 | E | Repository configuration names an internal host (`registryUrls`, presets). | Network policy denies private ranges. `internalHostAccess: block`, a global-only option of the CLI with the values `allow`, `warn` (default) and `block`. The CLI marks it `experimental` (`renovate/lib/config/options/index.ts:L184-L193`; Renovate spec Section 5.8). | The option can change between CLI versions. The network policy is the main control. |

Control of the pull request path for TM-28 (design decision, ADR-034). The token has Contents and Workflows write. Without this control, code in a job can open a pull request with a workflow that makes `ci-ok` pass, and then merge it. (Inference. Test SP-20 records if this works without the ruleset.)

- Each repository that Plumbline serves must have a ruleset on the default branch that requires a pull request and a review from the code owners. This is a deployment prerequisite ([Section 12.8](12-h3xinfra-deployment.md)).
- Each such repository must have a `CODEOWNERS` file with the owner as the code owner of `/.github/workflows/` and of `/.github/CODEOWNERS`.
- The Plumbline App is not a code owner and not a bypass actor of the ruleset.
- Effect: a pull request that changes a workflow file waits for an approval of the owner. This applies also to a GitHub Actions update of Renovate. Other pull requests automerge as before.
- The job token keeps its Workflows permission. Thus, Renovate can still open these pull requests.
- Test SP-20 confirms in M0 that a job token cannot merge a change of a workflow file with the ruleset.
- The owner can add more paths to `CODEOWNERS`, for example a script that `ci-ok` runs.

Detection of a direct push for TM-28 (design decision, ADR-034):

- The detection covers the direct push path: a push of the bot to the default branch. The ruleset above closes the pull request path for the workflow files.
- The audit source is the `push` events of GitHub in `webhook_inbox` ([Section 4.5](04-discovery-scheduling.md)). The App receives each push of an installed repository.
- A suspect push is a `push` event on the default branch with the Plumbline bot as the sender. Its `after` commit is not the merge commit of a merged pull request of the bot.
- `plumbline-api` must count each suspect push in the counter `plumbline_suspect_push_total`. The alert `PlumblineSuspectPush` of [Section 10.5](10-operations.md) must fire on the first one.
- A branch automerge (`automergeType: branch`) also gives this event. The owner then checks the commit.
- The Activity view of the repository in GitHub shows the same pushes. The owner uses it for the review of step 4 of Section 11.3.3.

### 11.5.8 TB-8: Kata VM to its node

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-30 | E | A VM escape through a bug of QEMU or Kata | Section 11.6 | QEMU runs as root. |
| TM-31 | E | An attack on the guest kernel | The VM is the boundary. Guest seccomp stays at the Kata default (Q18). | Section 11.7 |
| TM-32 | D | A job fills the disk or the memory of a node. | Limits, `ephemeral-storage`, ResourceQuota, per-node cap 2 ([Section 10.2](10-operations.md)); alert `NodeRootFilesystemLow`. | [Section 10.2.4](10-operations.md) |

### 11.5.9 TB-9: `plumbline-controller` to GitHub, the Kubernetes API and Valkey

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-33 | E | An attacker takes over the controller. | It parses no untrusted input (ADR-013). It runs on arm64 nodes, away from the Kata nodes (r3 §5.9). Its Role covers only `plumbline-jobs` (Section 11.4.2). The VAP allows only the fixed job Pod, also for the controller. | The App key gives write access to all installed repositories. |
| TM-34 | S | The App JWT goes to a wrong host (the confused-deputy pattern of mogenius, r4 §2.13). | The YAML file sets the platform endpoint. The role checks it at start (EE-002). No API changes it. | — |
| TM-35 | I | A token appears in a log. | The controller never logs a token. It redacts the exact job secrets before it stores a chunk (ADR-023). The wrapper redacts them in the debug log and the report before the upload (Section 11.3.2, rule 10). The CLI redacts the secrets that it knows and the credentials in URLs (Renovate spec Section 5.10; `renovate/lib/util/sanitize.ts:L7-L45`, `renovate/lib/logger/utils.ts:L219-L256`). | A tool can print a secret in a changed form. Loki reads the stdout of the job Pod on the node, not the chunks of the controller. Thus the exact-value replace of the controller does not apply in Loki. Only the CLI redaction and the query-value redaction of Alloy apply there ([Section 12.7.3](12-h3xinfra-deployment.md)). (Inference from the Alloy pipeline. The job token is dead after the revoke at the job end.) |

### 11.5.10 TB-10: `depot-http` to the upstreams and the Mend API

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-36 | T | An upstream sends false data, or a network attacker changes it. | TLS with the system roots. Containerbase verifies tool checksums (r3 §6). The owner can delete cache entries. | `depot-http` serves a compromised upstream until the TTL ends. |
| TM-37 | I | The Mend key leaks. | Section 11.12 | — |
| TM-42 | D | An upstream sends a very large header, body or list, so that a role needs more memory than its container has. | A limit for the header of each answer (Section 7.1), a receive window and a slot for each answer of `depot-http` ([Section 6.6](06-depot.md)), a cap for the OSV export and its entries ([Section 4.11](04-discovery-scheduling.md)), and the memory table of [Section 10.2.5](10-operations.md) (ADR-040). | The requests that need this upstream fail. |

### 11.5.11 TB-11: Git and Terraform to the cluster configuration

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-38 | E | A reviewed change gives commands to a pool, or sends host rules to a foreign host. | Pull request review; `values.schema.json`; pool-only options; Secrets only through Terraform and Sealed Secrets; the AppProject kind list (ADR-016, ADR-020) | A reviewer who approves a bad pool gives commands to its repositories. |
| TM-39 | T | A malicious update of an image, a chart or a module | Section 11.10 | — |

### 11.5.12 TB-12: `plumbline-api` to event sinks and S3

| ID | STRIDE | Threat | Mitigation | Residual risk |
| --- | --- | --- | --- | --- |
| TM-40 | I | Event data or logs leak at a sink. | Sinks are off by default (`none` for coderpunch, Q17). TLS; an HMAC signature for `http`; S3 credentials only in the API (EE-099). | The owner of the sink controls its access. |

Sources: ADR-004, ADR-006, ADR-008 to ADR-014, ADR-016, ADR-020, ADR-023, ADR-025, ADR-034, ADR-040; Section 4.5, Section 7.1, Section 10.2, Section 10.5, Section 12.8, Section 13.2 (SP-20); Q6, Q7, Q15, Q17, Q18; r1 EE-002, EE-038, EE-099, EE-105, EE-164, EE-172, EE-177, U-33, U-34, U-54; r2 §5, §7.6, §8.2; r3 §5.9, §5.11, §6; r4 §2.13; P1 §4.3, §9.5; P2 §3.5, §9.4; P3 §9.3; Renovate spec Sections 5.8, 5.10, 5.14, 10.4; `renovate/lib/config/options/index.ts:L184-L193`, `:L213`, `:L1273-L1290`, `:L3788` (the options that allow code to run are global-only); prototype:internal/httpserver/httpserver.go:L32-L47, L88-L89; GitHub webhook documentation: payload cap 25 MB, the same `X-GitHub-Delivery` in a redelivery, a `2XX` answer within 10 s (https://docs.github.com/en/webhooks/webhook-events-and-payloads and https://docs.github.com/en/webhooks/using-webhooks/best-practices-for-using-webhooks, accessed 2026-11-28).

## 11.6 What Kata does not protect

Kata separates the job from the node. It does not protect against the threats below (r3 §6). Two rows changed against r3 §6, because the design accepts a writable L1 and public TCP 443 in Phase 1 (J §4.4).

| Threat | Why Kata does not stop it | Plumbline control | State |
| --- | --- | --- | --- |
| Abuse of the job's own token | Code that Renovate runs has the same user. It can read the token from the process or the configuration file (Renovate spec Section 5.14). | TM-28 | Residual |
| Secrets in the VM | Code in the VM can read each value of the job Secret. | Short lifetimes and narrow scopes (Section 11.3) | Residual, by design |
| Data sent out through allowed channels | The policy allows GitHub and all public 443 hosts (Q7). | TM-27 | Residual |
| False data in the shared package cache | r3 §6 wanted no writable shared cache. The design accepts a writable L1 inside one trust domain (ADR-009, Q6). | Section 11.11 | Residual (Q6) |
| False data in `depot-http` | The job selects the URLs that it asks for. | Section 11.11 | Controlled |
| Request forgery to internal hosts | Repository configuration can name internal hosts. | TM-29 | Controlled |
| VM escape | QEMU runs as root (`rootless = false`). An escape gives root on the node (r3 §2.1). | See below | Residual |
| Guest kernel surface | Kata does not apply the container seccomp profile in the guest (`disable_guest_seccomp = true`, r3 §2.2). | Q18 | Residual |
| Resource abuse | A job can use its limits until its deadline. | TM-32. (Inference of r3 §6: the host `pod-max-pids` counts only the QEMU, virtiofsd and shim processes. A fork bomb stays in the guest.) | Controlled |
| Noisy neighbors and side channels | VMs share the CPU and the memory of the node. | CPU limits. Side channels are out of scope. | Residual |
| False results | The job controls its exit code, its log lines and its report. | TM-15 | Controlled |

Kata hardening on this cluster (r3 §2.1; h3xinfra@6e60d6a:playbooks/01-k3s/tasks/kata-ci.yml:L225-L234, L300-L301): `enable_annotations = []`; `rootless = false`; QEMU `seccomp_sandbox = "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"`; `cpu_features = "pmu=off,vmx=off"`; `debug_console_enabled = false`; containerd `pod_annotations = []` and `container_annotations = []`. The VAP also refuses `io.katacontainers.` annotations.

A VM escape gives an attacker root on one Kata node. Then the attacker can read the memory of the other VMs on that node. These are at most one more Plumbline job (per-node cap 2) and the ARC runners there. (Inference.) Plumbline keeps these items off the Kata nodes:

| Item | Placement | Source |
| --- | --- | --- |
| GitHub App key, Valkey admin password, Kubernetes rights | `plumbline-controller` on arm64 nodes | r3 §5.9; [Section 2.2](02-architecture.md) |
| `plumbline-pg` | As the other CNPG clusters | Section 2.2 |
| `depot-kv` | A preferred node affinity away from nodes with the label `h3xinfra.io/kata-ci=true` | ADR-009; [Section 12.4.3](12-h3xinfra-deployment.md) |
| `depot-http` with the Mend key | A preferred node affinity away from nodes with the label `h3xinfra.io/kata-ci=true`, on nodes with Longhorn. The GitOps admission policy refuses tolerations and `nodeName`, but not an affinity (h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-admission.yaml:L148-L162). `gitops-pods.yaml` has no affinity rule either. [Section 12.3.3](12-h3xinfra-deployment.md) verifies both. A preferred affinity is not a guarantee. Section 11.7 records the rest. | Section 11.12; [Section 12.4.3](12-h3xinfra-deployment.md) |
| `plumbline-api` and `plumbline-webhook` with the EE API secret, the session and encryption keys, the `depot-http` admin token and the webhook secret | The same preferred node affinity away from Kata nodes. A preferred affinity is not a guarantee. Section 11.7 records the rest. | [Section 12.4.3](12-h3xinfra-deployment.md) |

The owner updates Kata promptly. A Renovate rule tracks the Kata version (r3 §6).

Sources: ADR-009, ADR-010; Q6, Q7, Q18; J §4.4; r3 §2.1, §2.2, §5.9, §6; Renovate spec Section 5.14; Sections 2.2, 12.4.3; h3xinfra@6e60d6a:playbooks/01-k3s/tasks/kata-ci.yml:L205-L234, L300-L301; h3xinfra-private@ed707d8:terraform/charts/h3xinfra-gitops-pre/templates/gitops-admission.yaml:L160-L162.

## 11.7 Residual risks accepted by the owner

On 2026-11-28 the owner kept the recommended defaults of the open questions Q6 to Q18. The owner thus accepted these risks. The owner can change each default. The review defaults ADR-032 and ADR-034 of the same day change two rows. They add the row about the bot user token and the row about a repository without the ruleset. They change the row about the pushes of a job. On 2026-12-25 the owner accepted the row about a public event sink (ADR-039).

| Risk | Why the design accepts it | Decision | Later reduction |
| --- | --- | --- | --- |
| False L1 data inside one trust domain. A hostile job of a trusted repository writes false release lists, digests or Merge Confidence levels into L1 for its trust domain. They stay until the TTL ends. Code that the job runs can read the Valkey password of the job (Section 6.3). | Without a writable L1, each job starts cold. That fails owner request 1 (ADR-009). | Q6: writable inside one trust domain; read-only for pools that allow commands and for untrusted repositories | Delete the prefix of the trust domain after an incident (`POST /plumbline/v1/depot/kv/purge`, [Section 10.10.16](10-operations.md)). `ci-ok` and `minimumReleaseAge` delay a merge (Section 11.11.2). |
| Code in a job can reach any public TCP 443 host. | Renovate sends its lookups direct to the registries in Phase 1 (r2 §8.8). | Q7: public 443 in Phase 1 | FQDN allowlist after test T6 (ADR-010) |
| The GHCR read-only token is in each VM. | `depot-http` injects no upstream credentials (r2 I7), and Renovate spec Section 10.4 R5 needs the token. | Q8: a narrow, rotated token; no Docker Hub token until a measurement shows `429` | Open technical item 5: a one-repository installation token can maybe read GHCR. |
| `privateKey` is in the VM if the owner uses `encrypted` values. | The CLI needs it to decrypt (EE-237). | Not used today: the 8 configurations contain no `{{ secrets.` (Renovate spec Section 10.4). | Use per-repository `secrets` instead. |
| Guest seccomp is off. | The VM is the boundary (r3 §6). | Q18: the Kata default for v1 | A separate h3xinfra change after tests with the ARC runners |
| A job can push to the branches of its repository until it ends. Code in a job can also merge a change of a file outside the `CODEOWNERS` paths, if `ci-ok` passes for it. | Renovate needs Contents write, and Workflows write for workflow updates. Automerge needs a merge without a review. | ADR-008 | The ruleset with `ci-ok` stops a direct push without a passed check. The code owner review of Section 11.5.7 stops the merge of a workflow change (ADR-034). The alert `PlumblineSuspectPush` detects a direct push of the bot to the default branch. The owner can add paths to `CODEOWNERS`. |
| A repository that Plumbline serves has no ruleset with the code owner review of Section 11.5.7. Code in a job can then merge a pull request whose workflow makes `ci-ok` pass. | The ruleset and the `CODEOWNERS` file are in GitHub, outside Plumbline. Plumbline cannot set them. | ADR-034: the ruleset is a deployment prerequisite for each repository | The check CO-02 before each move and the test SP-20 ([Section 13.5](13-testing-milestones.md), [Section 12.8](12-h3xinfra-deployment.md)). A repository that joins later needs the same check. |
| Only with the explicit setting `platform.jobCredential: bot-token` on GitLab or Bitbucket Data Center (M7): the job VM holds the bot user token. It is not for one project, and it has no short life. Code in a job can use it for each repository that the bot user can reach, until the owner changes the token. | EE uses this credential. An instance or a bot role that cannot make a token for one project needs it. | ADR-032: the default is `project-token`, a short-lived token for the one project of the job. Plumbline never changes to `bot-token` by itself: a job that cannot get its token fails with `access-token-error`. | Use the default `project-token`. IT-26 and ET-17 confirm it in M7 ([Section 13.2](13-testing-milestones.md)). The token is in the `redact` list. |
| A crash between the mint and the Secret create leaves a token for at most 1 h. | No safe revoke exists without the token. | ADR-008 | — |
| A VM escape exposes the tokens of the other VMs on that node. | QEMU runs as root. | r3 §6 | Test `rootless` later (r3 §6). |
| The EE API secret has full System API access. | EE wire compatibility (ADR-011) | OD-3 | Scoped API keys |
| Mend sees the package names and versions of the fleet when Merge Confidence is on. | Pass-through to Mend (OD-4) | OD-4 | Merge Confidence stays off until the owner adds a key. |
| A job of a tenant without Merge Confidence can call `/mc/` if it knows the URL. It then spends the Mend quota of the owner. | All jobs reach port 8443 of `depot-http` for the mirror. The proxy does not check the placeholder (Section 6.12). | OD-4; the per-host budget of the proxy bounds the use | Serve `/mc/` only to the Pods of tenants with Merge Confidence on. One method is a network policy with the label `plumbline.h3x.cat/tenant`. Another method is a proxy that refuses a request without the placeholder of such a tenant. The placeholder is not secret, so the second method only stops a mistake. Today one tenant exists, so the risk is not present. |
| The Mend key is on a Kata node if the scheduler puts `depot-http` there. A VM escape on that node can then read the key. | The chart uses a preferred node affinity away from `h3xinfra.io/kata-ci=true`, not a required affinity (Section 11.6). | OD-4; ADR-009 | A required affinity if the non-Kata nodes have room and Longhorn there ([Section 12.4.3](12-h3xinfra-deployment.md)). Merge Confidence is off today. |
| The secrets of `plumbline-api` and `plumbline-webhook` are on a Kata node if the scheduler puts a replica there. A VM escape on that node can then read these secrets: the EE API secret, the session and encryption keys, the `depot-http` admin token and the webhook secret. | The chart uses a preferred node affinity away from `h3xinfra.io/kata-ci=true` (Section 11.6). Only two untainted nodes have no Kata label, `h3xpi04` and `h3xpi05`, so a required affinity can leave replicas `Pending`. (Inference. Not measured: the free room on these two nodes.) | r3 §6; ADR-013 | A required affinity to `h3xpi04` and `h3xpi05` if they have room ([Section 12.4.3](12-h3xinfra-deployment.md)). The App key stays on the controller, so this risk gives no direct write access to the repositories. |
| The wrapper `redact()` skips values shorter than 8 characters ([Section 5.3.4](05-execution.md)). Thus a short tenant secret value stays in the uploaded debug log and report, unless the CLI redacts it. | A replace of a short value can change normal text in the log. The CLI itself redacts each host-rule `token` and `password` longer than 3 characters and each `secrets` value (renovate/lib/util/host-rules.ts:L268-L275, renovate/lib/config/secrets.ts:L72-L77). | Design decision: the start check CHK-21 refuses a tenant secret value shorter than 8 characters ([Section 9.8](09-configuration.md)). | A rotated value reaches the jobs without a restart. CHK-21 sees it only at the next start of the controller. A later version can run CHK-21 at each read of the tenant files. |
| If the owner ever ports the optional ACR provider of the prototype (OD-1), the VM gets an ACR refresh token in its host rules. The token is valid for approximately 3 hours. | `depot-http` injects no upstream credentials (r2 I7). Thus the CLI needs the registry credential in the VM. | OD-1: ACR is not a requirement. | Do not port it while coderpunch uses GHCR. If the owner ports it, keep the cache of the token short, as the prototype does (5 min). |
| A public event sink on TCP 443 is reachable at the network level from a job VM, because code in a job can reach any public TCP 443 host (Q7). The job cannot sign an HTTP event (HMAC) or authenticate to Kafka (SASL or mTLS): the sink credentials stay in `plumbline-api`. FR-EVT-008 thus means: a job Pod holds no sink credential and has no network path to an in-cluster or private-range sink ([Section 7.9](07-api-reporting-events.md)). | A refusal of public sink hosts by a DNS check at start is fragile: DNS answers change. | ADR-039; the owner accepted this risk on 2026-12-25 (record of M5, [Section 13.4.7](13-testing-milestones.md)) | Use an in-cluster sink. DT-06 and ST-10 prove that a job cannot reach the in-cluster sinks. |

The ACR lifetime is approximately 3 hours (prototype:internal/acr/acr.go:L38). Microsoft documents 3 hours for the token of `az acr login` (https://learn.microsoft.com/en-us/azure/container-registry/container-registry-authentication, accessed 2026-11-28). (Inference: that token is the ACR refresh token. Test: decode the `exp` claim of a token from `/oauth2/exchange`.)

Sources: ADR-008, ADR-009, ADR-010, ADR-011, ADR-032, ADR-034, ADR-039; OD-1, OD-3, OD-4; Q6, Q7, Q8, Q18; r1 EE-237; r2 I7, §8.8; r3 §6; P3 §9.4; Renovate spec Section 10.4; Sections 5.3.4, 6.3, 6.12, 9.8, 11.5.7, 11.6, 12.4.3, 13.2; renovate/lib/util/host-rules.ts:L268-L275; renovate/lib/config/secrets.ts:L72-L77; prototype:internal/acr/acr.go:L8, L38-L41.

## 11.8 TLS: listeners, client options and the internal CA

### 11.8.1 Listeners

| Listener | Role | Port | TLS | Client authentication |
| --- | --- | --- | --- | --- |
| API, UI | `plumbline-api` | 8080 | Plain HTTP in the cluster (product default, U-45). Envoy Gateway terminates TLS of the UI route. | EE schemes, API keys, sessions |
| API, UI (HTTPS) | `plumbline-api` | 8443 | Optional, EE-206 subset | Same, and optional client certificates |
| Job API | `plumbline-api` | 8444 | Always, internal CA (EE-209) | Job API token |
| Webhook | `plumbline-webhook` | 8080 | Plain HTTP. Envoy Gateway terminates TLS. | HMAC |
| Webhook (HTTPS) | `plumbline-webhook` | 8443 | Optional, EE-206 subset | HMAC |
| Mirror | `depot-http` | 8443 | Always, internal CA | None (network policy) |
| Admin | `depot-http` | 8445 | Always, internal CA | Bearer token |
| Package cache | `depot-kv` | 6379 | Always, `rediss://`, internal CA (ADR-009) | ACL user and password |
| Metrics | Each role | 9090 | Plain HTTP | Network policy |
| PostgreSQL | `plumbline-pg` | 5432 | CNPG server TLS | Role password. The client verifies the server certificate. |

FR-OPS-013, FR-OPS-014, EE-206 and EE-207 say "each role". In Plumbline this means each role with a plain listener for clients: `plumbline-webhook` and `plumbline-api`. `plumbline-controller` has only port 9090, and `depot-http` has only TLS listeners ([Section 7.1](07-api-reporting-events.md)). (Design decision, ADR-038.)

### 11.8.2 Server HTTPS options (EE-206, EE-207)

These variables follow the EE names with the rule `MEND_RNV_<SUFFIX>` to `PLUMBLINE_<SUFFIX>` (ADR-016):

| Variable | Default | Rule |
| --- | --- | --- |
| `PLUMBLINE_SERVER_HTTPS_CONFIG_PATH` (`server.httpsConfigFile`) | Not set | Path of a JSON file of the type `ServerHttpsConfig` |
| `PLUMBLINE_SERVER_HTTPS_CONFIG` | Not set | The JSON itself. It wins over the path, as in EE. The `key` value must be a `file://` value, so no key material is in the Pod spec ([Section 9.3](09-configuration.md)). |
| `PLUMBLINE_SERVER_HTTPS_PORT` (`server.httpsPort`) | `8443` | HTTPS port, as in EE |
| `PLUMBLINE_HTTP_SERVER_DISABLED` (`server.httpDisabled`) | `false` (U-45) | With `true`, the role serves no plain HTTP on port 8080 (EE-207). It needs an HTTPS configuration. The metrics port does not change. |

EE takes the options of Node.js `tls.createServer()`, `tls.createSecureContext()` and `http.createServer()` (Renovate spec Section 6.12). Plumbline is a Go program. It accepts only this subset (EE-206 partial):

| Key | Accepted | Meaning in Plumbline |
| --- | --- | --- |
| `baseConfig` | Yes | Options for clients without SNI, or for all clients when no `SNIConfig` exists. At least one of `baseConfig` and `SNIConfig` is necessary, as in EE. |
| `SNIConfig` | Yes | Map from a server name to options. The listener refuses a handshake with an unknown name, as in EE. |
| `cert`, `key` | Yes | PEM data. Values `file://<absolute path>` and `base64://<data>`, as in EE. |
| `ca` | Yes | CA certificates for client certificates |
| `requestCert`, `rejectUnauthorized` | Yes | Both `true`: a client certificate is necessary. `requestCert` only: a client certificate is optional but verified. With `server.httpDisabled: true`, `baseConfig` must not set both, because the probes send no client certificate (CHK-14). (Design decision.) |
| `minVersion`, `maxVersion` | Yes | `TLSv1.2` or `TLSv1.3`. Default minimum `TLSv1.2` (design decision). |
| `passphrase`, `pfx`, `ciphers` and all other Node.js keys | No | The role does not start. The error names the key. |

These rules also apply to the file (design decision, ADR-038):

- `ca` is one PEM string or an array of PEM strings. `cert` and `key` are one string; an array stops the start, and the error names the key.
- A key whose case differs from the accepted name stops the start. The error names the full path of the key, for example `SNIConfig.a.example.pfx`.
- A name of `SNIConfig` is an exact DNS name. `*`, a name with `*`, an empty name and two names that are equal after the change to lower case stop the start.
- A `minVersion` above `maxVersion` and a duplicate key in the JSON stop the start.
- A role other than `webhook` and `api` ignores `PLUMBLINE_SERVER_HTTPS_CONFIG` and logs a warning at the start.
- `rejectUnauthorized` without `requestCert` has no effect. The role logs one warning at the start, so that an EE file still works.
- A certificate or key that does not load stops the start, and the error names the file. When a file changes later, the role loads it again (Section 11.8.5); if the new file does not load, the listener keeps the last good certificate and logs the error. A role finds a change by the modification time, the size and the inode of the file, because a Kubernetes Secret changes by a symbolic link swap.

### 11.8.3 Client HTTPS options (EE-208, EE-235)

`PLUMBLINE_CLIENT_HTTPS_CONFIG_PATH` (`server.clientHttpsConfigFile`) names a JSON file. `PLUMBLINE_CLIENT_HTTPS_CONFIG` holds the JSON itself and wins over the path, as in EE ([Section 9.3](09-configuration.md)). The configuration applies to the outbound HTTPS of a role: GitHub, the OIDC issuer, S3, event sinks, the Mend API and the depot upstreams.

| Key | Rule |
| --- | --- |
| `ca` | Plumbline adds these CAs to the system roots. In EE, `ca` replaces the Mozilla list of Node.js, which can break public TLS (r1 §4; `renovate-ce-ee/docs/tls.md`, CAUTION note). |
| `replaceSystemCAs` | `true` gives the EE behavior: only `ca`. Default `false`. A Plumbline key. |
| `cert`, `key` | Client certificate for mutual TLS |
| `rejectUnauthorized` | Only `true`. With `false`, the role does not start (EE-235). |
| `passphrase`, `pfx` | Refused |

The key rules of Section 11.8.2 also apply to these options: the exact case of a key, `ca` as one string or an array, and `cert` and `key` as one string. (Design decision, ADR-038.)

The `key` value of `PLUMBLINE_CLIENT_HTTPS_CONFIG` must be a `file://` value, as for `PLUMBLINE_SERVER_HTTPS_CONFIG` ([Section 9.3](09-configuration.md)). Thus no key material is in the Pod spec. (Design decision, ADR-038.)

EE-235 has the status "not covered" by design. EE has chart switches that turn off TLS verification (`NODE_TLS_REJECT_UNAUTHORIZED=0`, `GIT_SSL_NO_VERIFY=true`; `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L200-L205`). Plumbline has no such switch. The job `env` allowlist does not contain these names (I-01). If `customEnvVariables` or another configuration layer sets one of them, the role does not start. Add a CA bundle instead.

FR-JOBCFG-008 says "no switch". Thus the refused list also holds the known switches of the package managers and tools that the CLI runs: `NPM_CONFIG_STRICT_SSL` and `npm_config_strict_ssl` (npm), `YARN_ENABLE_STRICT_SSL` (Yarn 2 and later), `YARN_STRICT_SSL` (Yarn 1), `PYTHONHTTPSVERIFY` (Python), `GOINSECURE` (Go), `BUNDLE_SSL_VERIFY_MODE` (Bundler), `HEX_UNSAFE_HTTPS` (Hex, through mix), `PIP_TRUSTED_HOST` (pip), `UV_INSECURE_HOST` (uv) and `GIT_CONFIG_PARAMETERS` (git). Every git process reads `GIT_CONFIG_PARAMETERS`, which is how `git -c` passes config to child processes, and `'http.sslVerify'='false'` there has the effect of `GIT_SSL_NO_VERIFY`. Thus it is refused whatever its value. The check compares the names without regard to case, because npm, Yarn and pip read their names without regard to case. For a name that starts with `npm_config_`, `yarn_` or `pip_`, it also reads `-` as `_`. Thus `Npm_Config_Strict_Ssl`, `npm_config_strict-ssl`, `yarn_enable_strict_ssl`, `yarn_strict-ssl` and `PIP_TRUSTED-HOST` are refused too. git 2.31 and later reads the pairs `GIT_CONFIG_KEY_<n>` and `GIT_CONFIG_VALUE_<n>`. Thus a `GIT_CONFIG_KEY_<n>` (in any case) whose value is the git key `http.sslVerify` or `http.<url>.sslVerify` (compared without regard to case) is refused too, whatever its `GIT_CONFIG_VALUE_<n>`, because it has the effect of `GIT_SSL_NO_VERIFY`. Other git keys pass. A layer also cannot set the five CA names that the wrapper sets at run time (`SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`; Section 11.8.5), because the value would replace the CA bundle of the job. The start check names the key. (Design decision, ADR-038.)

### 11.8.4 Job, UI and example (EE-209 to EE-211)

- EE-209 (substitute): the job API on port 8444 always uses TLS. The job gets the internal CA at run time, as the key `ca.crt` of the job Secret. The wrapper adds it to the CA bundle of the job and sets `NODE_EXTRA_CA_CERTS` (Section 11.8.5, ADR-027). The wrapper and the CLI verify the certificates of the job API, `depot-kv` and `depot-http`. These clients need the CA: the wrapper (`curl` to the job API), the CLI (`depot-kv` and the Merge Confidence path of `depot-http`), the tool installs of Containerbase and the `osv-offline` download. The tests of [Section 13.2](13-testing-milestones.md) show that each one completes the TLS handshake with the run-time CA. If a client ignores the settings, a new image release adds the setting of that client to the wrapper. (Design decision.) No job VM holds an orchestrator-wide secret (EE-060).
- EE-210: the UI is part of `plumbline-api` (ADR-014). It uses the server HTTPS options of Section 11.8.2. Version 1 has no separate UI role ([Section 8.6](08-auth-rbac-ui.md), ADR-034). Plumbline has no separate names for the EE UI variables `MEND_RNV_HTTPS_ENABLED`, `MEND_RNV_CERT_FILE`, `MEND_RNV_KEY_FILE` and `MEND_RNV_CLIENT_CA_CERT`. Thus one name exists for each setting (r1 §4).
- The chart mounts the Secret of the HTTPS listener with `api.secretMounts.httpsTls` or `webhook.secretMounts.httpsTls` (the keys `tls.crt`, `tls.key` and the optional `ca.crt`) at `/etc/plumbline/tls/https/` ([Section 10.9](10-operations.md); design decision, ADR-038).
- EE-211: the documentation gives a cert-manager example instead of the EE script:

```yaml
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: plumbline-api-https
  namespace: plumbline
spec:
  secretName: plumbline-api-https-tls
  duration: 2160h     # 90 days (initial)
  renewBefore: 720h   # 30 days (initial)
  privateKey: {algorithm: ECDSA, size: 256, rotationPolicy: Always}
  dnsNames:
    - plumbline-api.plumbline.svc
    - plumbline-api.plumbline.svc.cluster.local
  issuerRef:          # Section 12.2.5 gives the issuer of layer 35-plumbline
    kind: ClusterIssuer
    name: plumbline-ca
```

```json
{
  "baseConfig": {
    "cert": "file:///etc/plumbline/tls/https/tls.crt",
    "key": "file:///etc/plumbline/tls/https/tls.key",
    "minVersion": "TLSv1.2",
    "maxVersion": "TLSv1.3"
  }
}
```

### 11.8.5 Internal CA

Layer `35-plumbline` makes a new cert-manager CA issuer, the `ClusterIssuer` `plumbline-ca` (Q14, [Section 12.2.5](12-h3xinfra-deployment.md)). It issues the certificates of `depot-kv`, `depot-http`, the job API, the PostgreSQL server and the optional API HTTPS listener. These rules apply (design decision):

1. The owner keeps the CA private key in the SOPS file of layer `35-plumbline`. In the cluster, only cert-manager can read it, in the Secret `cert-manager/plumbline-internal-ca`. No Plumbline ServiceAccount can read it.
2. The CA lifetime is 5 years (initial). Leaf certificates last 90 days and renew 30 days before the end (initial).
3. The Go roles read a certificate file again when it changes. They need no restart. This rule is for TLS files only. The controller also reads the tenant files again at each dispatch ([Section 5.5.1](05-execution.md)). The configuration file and the other secret files need a restart (ADR-016). `depot-kv` reads its certificate only at start. Its liveness probe restarts it after each renewal ([Section 12.4.2](12-h3xinfra-deployment.md), [Section 10.10.12](10-operations.md)). Valkey 9.1.0 and later have the directive `tls-auto-reload-interval` (default `0`, no reload). With a pin of 9.1 or later and a value above `0`, the restart can go ([Section 12.2.5](12-h3xinfra-deployment.md)).
4. The job image has no CA of a deployment. One image works for each deployment (ADR-027). The controller and the API get the CA certificate from a mounted file (`server.internalCaFile`). The file can hold more than one certificate. The controller writes its PEM text into each job Secret as the key `ca.crt`. Before its first connection, the wrapper makes the bundle `/tmp/plumbline-ca-bundle.crt` from the system bundle and `ca.crt`. It exports `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and `REQUESTS_CA_BUNDLE` with the bundle path, and `NODE_EXTRA_CA_CERTS` with the path of `ca.crt` ([Section 5.3](05-execution.md)). `pools[].env` cannot set these five names. `ca.crt` is public data. The check Pod of Section 5.16 has no network and gets no `ca.crt`.
5. `plumbline_tls_certificate_expiry_timestamp_seconds` reports each certificate in use ([Section 10.4.2](10-operations.md)).
6. The admin client of `plumbline-api` for the `depot-http` port 8445 trusts only the internal CA, not the system roots. Its TLS server name is the Pod name of the replica. The minimum TLS version is 1.2 ([Section 7.4](07-api-reporting-events.md); design decision, ADR-036).

To change the CA, do these steps in this order:

1. Make the new CA in layer `35-plumbline`. Keep the old CA.
2. Put the old and the new CA certificate into the CA file of layer 35.
3. Apply layer 35. It gives this file to the controller and the API. Each new job then gets both certificates in `ca.crt`. The change needs no image build.
4. Wait until each job that started before step 3 ended. Then switch the issuer to the new CA. Let cert-manager issue new leaf certificates.
5. Restart `depot-kv`.
6. Remove the old CA certificate from the file and apply layer 35. Then delete the old CA.

Sources: ADR-038; ADR-007, ADR-009, ADR-014, ADR-016, ADR-027, ADR-036; Q14; r1 EE-060, EE-178, EE-206 to EE-211, EE-235, U-45, §4; Renovate spec Sections 6.12, 7.3; I-01; Sections 5.3, 5.16, 9.2, 9.3, 12.2.5, 13.2; `renovate-ce-ee/docs/tls.md` (variables, precedence of the JSON variables, `ServerHttpsConfig`, `file://` and `base64://`, the `ca` caution); `renovate-ce-ee/docs/web-ui.md:L124-L130` (UI TLS variables); `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L199-L206`.

## 11.9 Privacy and personal data

Plumbline stores some personal data. The documentation of Plumbline has one page that lists each item (P2 §9.5). [Section 3.6](03-data-model.md) gives the retention of each table.

| Data | Where | Retention | Readers |
| --- | --- | --- | --- |
| GitHub logins of pull request actors, pull request titles, branch names | `pull_request`, reports | While the repository is installed (P2 §3.5) | Users with `repo:read` |
| Commit authors and e-mail addresses in CLI debug logs | Log store | 30 days (EE-102) | Users with `repo:read` |
| Sender logins and commit data in webhook payloads | `webhook_inbox` | 7 days (P2 §3.5) | The owner (database access only) |
| OIDC subject, name, groups | `ui_session`, `audit_log` | 12 h (U-35); 365 days (P2 §3.5) | Users with the role `admin` |
| GitHub tokens of UI users | `ui_session`, encrypted | Session lifetime | Only the API process |
| Client IP addresses | Loki, from the access logs of Envoy Gateway | 30 days (Loki) | The owner |
| Package names and versions of the fleet | Mend, only if Merge Confidence is on | Not known (Mend terms not checked, OD-4) | Mend |
| Events | Sinks, off for coderpunch (Q17) | The sink owner decides | The sink owner |

Plumbline stores no e-mail address of a UI user. It does not read the claim `email` (design decision, ADR-038).

The removal of a repository deletes its package index rows (U-30). Retention deletes the other rows ([Section 10.1.3](10-operations.md)). The Merge Confidence URLs contain the datasource, the package and the two versions. They contain no repository name (`renovate/lib/util/merge-confidence/index.ts:L169-L179`; Renovate spec Section 5.12). The proxy sends no header of the job (Section 11.12.2).

Sources: ADR-038; OD-4; Q17; r1 EE-102, U-30, U-35; P2 §3.5, §9.5; Renovate spec Section 5.12; `renovate/lib/util/merge-confidence/index.ts:L169-L179`; `terraform/layers/25-logging/loki-values.yaml:L17-L23`; `terraform/layers/25-logging/alloy-values.yaml.tftpl:L19-L64`, `:L117-L150` (the Envoy access log pipeline).

## 11.10 Supply chain

### 11.10.1 Images

| Item | Control | Source |
| --- | --- | --- |
| Build | CI of `coderpunch/plumbline` builds `ghcr.io/coderpunch/plumbline` and `ghcr.io/coderpunch/plumbline-job` on the ARC Kata runners. | ADR-007 |
| Attestation | CI makes a GitHub artifact attestation for each image digest. | ADR-007; EE-238 |
| Check before a deploy | The CI of `h3xinfra-apps` checks the attestation of each Plumbline image digest before `ci-ok` passes. The CI of `h3xinfra-private` does the same before a change merges. It checks the controller image digest of layer `35-plumbline` and each job image digest of `plumbline-config.yaml` ([Section 12.2.6](12-h3xinfra-deployment.md), ADR-034; test DT-01). The attestation must come from the image workflow of `coderpunch/plumbline`. The runner image has the same rule: `ci-ok` needs a GitHub build provenance attestation on the image digest (h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L262-L270; `scripts/check-runner-image.sh` of `h3xinfra-apps`). | Design decision |
| Pins | The chart values pin `<tag>@sha256:<index digest>`. The VAP requires `@sha256:` on the job image (r3 §5.8, P2 §5.9). | ADR-007 |
| Base of the job image | `FROM ghcr.io/renovatebot/renovate:<version>@sha256:<index digest>` | ADR-007 |
| Signature of the base image | The Renovate release signs the digest of each image variant (`slim`, `full`) on GHCR and Docker Hub with keyless `cosign sign`. The release job attests the same digests with `actions/attest`. A failed signature or attestation does not stop the release (`continue-on-error: true`; an error annotation for the signature). Thus the Plumbline CI must verify both and stop the build without them. | Renovate spec Sections 5.1, 5.15; `renovate/tools/semantic-release-plugin.ts:L88-L124`; `renovate/tools/utils/docker.ts:L96-L117`; `renovate/.github/workflows/build.yml:L1043-L1078` |
| No automerge | Renovate never automerges the base digest or the CLI version of the job image. A canary pool gets each new digest first. | ADR-007 |
| Minimum age | 3 days for the CLI version (initial; [Section 10.7.3](10-operations.md)) | Design decision |

The checks of the base image in the Plumbline CI (the release job is in `.github/workflows/build.yml` of `renovatebot/renovate`, Renovate spec Section 5.15):

```bash
cosign verify "ghcr.io/renovatebot/renovate@sha256:<index digest>" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/renovatebot/renovate/\.github/workflows/build\.yml@'
gh attestation verify "oci://ghcr.io/renovatebot/renovate@sha256:<index digest>" \
  --repo renovatebot/renovate \
  --signer-workflow renovatebot/renovate/.github/workflows/build.yml
```

`--repo` and `--signer-workflow` are stricter than `--owner`: they accept only attestations of the release workflow of the Renovate repository (https://cli.github.com/manual/gh_attestation_verify, accessed 2026-11-28). (Inference: the keyless certificate of the release names `build.yml` on a branch of `renovatebot/renovate`. The M0 image build test runs both commands on a real digest.)

### 11.10.2 Code and build tools

1. Go modules are pinned in `go.sum`. Renovate updates them. CI runs `govulncheck` (design decision).
2. Build tools have exact versions. No tool uses `latest`. The mogenius release uses `latest` for two tools (r4 §2.15). Plumbline does not copy that.
3. CI compiles the UI assets with pinned tools and embeds them in the binary. The UI loads nothing from a CDN (ADR-014).
4. The GitOps Pod policies of the cluster pin image digests for the Argo CD parts (context.md).
5. The npm tools `typescript` (UI build) and `playwright` (browser test KT-05) have exact versions in `package.json` and a committed lockfile. CI installs them with `npm ci --ignore-scripts`. They are development tools: the binary embeds only the compiled JavaScript of the UI, and no npm package goes into an image (design decision, ADR-038).

### 11.10.3 Licenses and the AGPL notice

1. Plumbline is MIT (Q11 default, ADR-018). Not legal advice.
2. The owner holds the copyright of the prototype. Thus its port needs no license step beyond the Plumbline license (OD-1).
3. `THIRD_PARTY_NOTICES.md` keeps the MIT texts of the mogenius parts and of the Mend OpenAPI and GraphQL files (ADR-001, ADR-018). Generated code keeps the source notice. Each generated `.go` file of the GraphQL code starts with a fixed comment block: the source file in `third_party/mend/`, the commit `e0b0aba1cf7c`, the Mend copyright line, the MIT name and a pointer to `THIRD_PARTY_NOTICES.md`. The program `tools/gqlnotice` writes the block right after `go tool gqlgen` in the same `go:generate` step. It replaces an existing block and does not add a second copy. The generator line `// Code generated ... DO NOT EDIT.` follows the block. The CI drift check runs both steps. (Design decision, ADR-039.)
4. The server never imports, links or bundles Renovate code. Configuration checks use the published JSON schema as data and the validator program inside a job (ADR-018).
5. The job image redistributes the AGPL-3.0 CLI unchanged. It keeps the upstream license files and the label `org.opencontainers.image.licenses=AGPL-3.0-only`. The label `org.opencontainers.image.source` points to the upstream source. The Dockerfile and the wrapper source are available to each person who can pull the image. While the repository `coderpunch/plumbline` and the image are private, these persons are the members with access. The files become public when the owner makes the repository public (Q12, ADR-018, ADR-034).
6. If Plumbline ever needs a Renovate patch, the owner publishes the patch under AGPL-3.0 (ADR-018).
7. Plumbline contains no Mend proprietary code (ADR-001).
8. The About page of the Web UI shows the file `LICENSE`, the file `THIRD_PARTY_NOTICES.md` and a fixed notice that the job image holds the Renovate CLI under AGPL-3.0, with a link to the upstream source of the pinned version ([Section 8.6](08-auth-rbac-ui.md); design decision, ADR-038).

Sources: ADR-038; ADR-039; ADR-001, ADR-007, ADR-014, ADR-018, ADR-034; OD-1; Q11, Q12; Section 12.2.6; r3 §5.8; r4 §2.15; P2 §5.9, §9.4 (S16); P3 §9.3 (TM-12); Renovate spec Sections 5.1, 5.15; context.md; `renovate/tools/docker/Dockerfile:L86-L89`; `renovate/tools/semantic-release-plugin.ts:L88-L124`; `renovate/.github/workflows/build.yml:L1043-L1078`; h3xinfra-private@ed707d8:terraform/layers/34-gha-runners/README.md:L262-L270; https://cli.github.com/manual/gh_attestation_verify (accessed 2026-11-28).

## 11.11 Depot poisoning and tenant isolation

### 11.11.1 Isolation rules

A trust domain is the set of repositories that run with the same administrator credentials and the same trust tier (r2 §8.2). Its ID is the tenant ID, or `<tenantId>.<credentialSetId>` for a repository with other host-rule Secrets ([Section 6.3](06-depot.md)). The rules I1 to I10 of r2 §8.2 apply with the changes of ADR-009. Section 6.3 owns the exact form:

| Rule | Content | How Plumbline enforces it |
| --- | --- | --- |
| I1 | One Valkey prefix for each trust domain: `plb:<domainId>:` | `redisPrefix` is a fixed key of `config.json` ([Section 5.4](05-execution.md)). A tenant ID has no `.` and no `:`, so the pattern of one domain never covers the keys of another domain. |
| I2 (changed) | One ACL user for each job, not static users for each tenant | `ACL SETUSER plb-job-<jobId> on resetpass #<sha256 of the password> resetkeys ~plb:<domainId>:* resetchannels -@all +<commands>`. Valkey gets only the hash. `resetpass` removes the password of an earlier attempt (ADR-036). Test V1 gives the command list (ADR-009). |
| I3 | Read-only users for untrusted repositories and for each pool that allows commands | `%R~plb:<domainId>:*` (ADR-009). Test V3 checks that Renovate only warns. |
| I4 | A different credential set inside a tenant is its own trust domain. | Prefix `plb:<tenantId>.<credentialSetId>:` (Section 6.3) |
| I5 | `cachePrivatePackages: true` only inside one trust domain | Fixed key of `config.json` (Section 5.4) |
| I6 | `depot-http` stores only anonymous, allowlisted, cacheable answers. | No store if the request had `Authorization`, `Cookie`, `Proxy-Authorization` or `Private-Token`, or the answer has `Cache-Control: private` or `no-store` (ADR-009). Test D4. |
| I7 | `depot-http` injects no upstream credentials into mirror requests. | The Mend key of Section 11.12 is the only upstream secret. It never goes to a mirror upstream. The Merge Confidence path has no store by default (OD-4). |
| I8 | `depot-http` is not an open proxy. | Allowlist of hosts and paths, and the Mend base URL. Refusal of internal and metadata addresses, also as a redirect target. |
| I9 | The repository cache is per repository. | Only the job API reads and writes it, with a token for one job and one repository (ADR-009). |
| I10 | Network | `depot-kv` accepts only job Pods and the controller. Port 8443 of `depot-http` accepts only job Pods, the health check of the controller and `plumbline-api` (the OSV export for the `remediate` scan). Port 8445 accepts only `plumbline-api` (ADR-010, Section 6.3). |

### 11.11.2 Poisoning for each layer

| Layer | Who can write | What a hostile job can do | Controls | Residual risk |
| --- | --- | --- | --- | --- |
| L1 `depot-kv`, own trust domain | The jobs of the trust domain with read-write users | Write false release lists or digests for its trust domain until the TTL ends (r2 §5) | Per-job user, deleted at the end; read-only for untrusted repositories and command pools; CI and review on bot pull requests; `minimumReleaseAge` | Q6. The largest exposure is the automerge of digest updates for the owner's own images (P1 §9.5 S4). |
| L1, Merge Confidence results | Same | Write a false confidence level. The CLI caches each result for 60 min under the hash of the placeholder token and the URL (`renovate/lib/util/merge-confidence/index.ts:L180-L214`). | Same as L1 | Q6. Only when Merge Confidence is on. |
| L1, other trust domain | Nobody | — | ACL key pattern `~plb:<domainId>:*` | None known |
| L2 `depot-http` | Only `depot-http`, from the upstream over TLS | Select which allowlisted URLs `depot-http` gets | No write endpoint; anonymous requests only; allowlisted redirect targets; `depot-http` stores the body under the original URL; Containerbase checksums; negative entries for 5 min (ADR-009) | A compromised upstream until the TTL ends |
| L3 `repo_cache` | The job of that repository, through the job API | Store a false repository cache for its own repository | One-repository token. The wrapper uploads only after exit code 0 or a `Repository finished` line (ADR-006). Two generations. An administrator can roll back to the older one with `POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback` ([Section 7.4](07-api-reporting-events.md), [Section 6.2](06-depot.md)). | Its own repository only |
| Merge Confidence proxy | Nobody (no cache by default) | — | No response cache (OD-4) | — |

The owner sees false data only in a pull request: a version or a digest that the registry does not show. `ci-ok` and `minimumReleaseAge` delay a merge. [Section 10.10.16](10-operations.md) gives the runbook.

### 11.11.3 Other tenant isolation

- The job API token, the repository cache, the RBAC scopes and the logs are per repository.
- The caps exist for each tenant ([Section 10.2.2](10-operations.md)).
- All jobs share the namespace `plumbline-jobs`. A namespace with its own ResourceQuota for each tenant is the option for a hard tenant limit later (r3 §5.14). Today there is one tenant, `coderpunch`.

Sources: ADR-006, ADR-009, ADR-010, ADR-036; OD-4; Q6; r2 §5, §8.2; r3 §5.14, §6; P1 §9.5; P2 §9.4; Sections 5.4, 6.2, 6.3, 6.4; `renovate/lib/util/merge-confidence/index.ts:L43`, `:L180-L214`; `renovate/lib/util/cache/package/key.ts` (`buildCacheKey` joins the parts with `:`); Valkey ACL rules `#<hash>`, `%R~`, `resetkeys` and `resetchannels` (https://valkey.io/topics/acl/, accessed 2026-11-28).

## 11.12 Merge Confidence key handling (OD-4)

On 2026-11-28 the owner decided: Merge Confidence is a pass-through to the Mend API with the owner's own Mend key. Plumbline has no substitute algorithm (OD-4, ADR-024). The Mend key must not enter the job VMs. [Section 7.8](07-api-reporting-events.md) gives the feature. This subsection gives the rules for the key.

### 11.12.1 CLI facts

| Fact | Source |
| --- | --- |
| The CLI uses the host type `merge-confidence`. It finds the token with `hostRules.find({url: apiBaseUrl, hostType})`. | `renovate/lib/util/merge-confidence/index.ts:L24`, `:L271-L276` |
| Without a token, the CLI turns the feature off. | `renovate/lib/util/merge-confidence/index.ts:L111-L113`, `:L233-L236` |
| At start, the CLI sends `GET <base>api/mc/availability`. The base has a `/` at the end. | `renovate/lib/util/merge-confidence/index.ts:L238`, `:L268` |
| For an update, it sends `GET <base>api/mc/json/<datasource>/<package>/<current>/<new>`. In the package name, `/` becomes `%2f` and `:` becomes `%3A`. | `renovate/lib/util/merge-confidence/index.ts:L169-L179` |
| It sends `Authorization: Bearer <token>` for this host type. This is the default branch for a host type without `authType`. | `renovate/lib/util/http/auth.ts:L66-L67` |
| It caches each result in the package cache, namespace `merge-confidence`, for 60 min. The key is the SHA-256 of the token and the URL. A `:` joins the two parts. A `cacheTtlOverride` can change the 60 min. | `renovate/lib/util/merge-confidence/index.ts:L43`, `:L180`, `:L214`; `renovate/lib/util/cache/package/index.ts:L38-L46` |
| The default base URL is `https://developer.mend.io/`. `mergeConfidenceEndpoint` is a global-only option. | `renovate/lib/util/merge-confidence/index.ts:L253`; `renovate/lib/config/options/index.ts:L163-L171` |
| A timeout (`ETIMEDOUT`), a connection reset (`ECONNRESET`), a `403` or a `5xx` aborts the run. Other errors give a warning and `neutral`. | `renovate/lib/util/merge-confidence/index.ts:L284-L300`; Renovate spec Section 5.12 |

### 11.12.2 Rules

1. The Mend key is a file from the SealedSecret `plumbline-mc-key`. Only `depot-http` mounts it (`depot.mergeConfidence.keyFile`, `PLUMBLINE_MC_KEY_FILE`, [Section 9.2](09-configuration.md)). It is never in an environment variable, a job Secret, PostgreSQL, a metric or a log.
2. The job configuration gets `mergeConfidenceEndpoint` set to the proxy URL `https://depot-http.plumbline.svc:8443/mc/` (Section 7.8). It also gets a `merge-confidence` host rule with the placeholder token `plumbline-mc-placeholder`, which is not secret ([Section 5.4](05-execution.md)).
3. The proxy accepts only `GET` on the two path forms of Section 11.12.1. It refuses other paths under `/mc/` with `404` and other methods with `405` ([Section 6.12](06-depot.md)).
4. The proxy builds the upstream path from the escaped path of the request (Go `URL.EscapedPath()`), so `%2f` and `%3A` stay as the CLI sent them.
5. The proxy drops all request headers of the job, also the placeholder `Authorization`. It sends only `Authorization: Bearer <Mend key>`, `Accept: application/json` and `User-Agent: plumbline/<version>`, plus the `Host` header of the request line. The client turns off the transport compression, so Go adds no `Accept-Encoding` header (design decision, ADR-039). The CLI sends the same `Bearer` form when it calls Mend directly. (Inference: the Mend API accepts this form, because the CLI sends it to Mend directly.)
6. The proxy sends requests only to `depot.mergeConfidence.upstream` (default `https://developer.mend.io/`), over TLS with the client HTTPS options of `depot-http` (Section 11.8): the system roots and the configured `ca`, reloaded as the mirror does. One TLS policy serves each outbound client of the role. The proxy follows no redirect; it answers a `3xx` of Mend with `502` `upstream-error` ([Section 6.12](06-depot.md)). (Design decision, ADR-039.)
7. The proxy merges identical requests in flight (single flight; ADR-002, ADR-024).
8. The proxy stores no answers by default (`depot.mergeConfidence.responseCacheTTL: 0s`), because nobody checked the Mend terms for a cache of the answers (OD-4). The owner can set a TTL only after such a check.
9. The proxy passes the Mend status and body through unchanged, with the body limits of Section 6.12. The CLI then aborts a run on a `403` or a `5xx`, as with EE.
10. The access log of the proxy has the escaped path, the status and the time. It never has the key or a header.
11. The budget of the proxy (`depot.mergeConfidence.budget`, initial `concurrency: 4`) limits the requests to Mend (Section 6.12).
12. The controller writes `mergeConfidenceEndpoint` and the host rule only if three switches are on ([Section 9.2](09-configuration.md)). These are `depot.mergeConfidence.enabled` (default `false`), the tenant switch `tenants[].mergeConfidence` and the pool switch `pools[].depot.mergeConfidence`. While the global switch is off, the proxy answers `404`. Merge Confidence is off unless set (U-50).
13. For coderpunch, Merge Confidence is off until the owner adds a key (OD-4).
14. To change the key, change the SealedSecret. Then restart `depot-http`, because it reads the key file only at start ([Section 6.12](06-depot.md), ADR-016).

Example of the job configuration part (Section 7.8 owns the values):

```json
{
  "mergeConfidenceEndpoint": "https://depot-http.plumbline.svc:8443/mc/",
  "hostRules": [
    {
      "hostType": "merge-confidence",
      "matchHost": "https://depot-http.plumbline.svc:8443/mc/",
      "token": "plumbline-mc-placeholder"
    }
  ]
}
```

### 11.12.3 Remaining exposure

- Any job of the cluster can use the proxy, because the placeholder token is not secret. The network policy allows port 8443 only from `plumbline-jobs`, the controller health check and `plumbline-api` ([Section 12.4.5](12-h3xinfra-deployment.md)). A job of a tenant without Merge Confidence can thus call `/mc/` and spend the Mend quota (TM-21, Section 11.7).
- All jobs of a trust domain share the cached results in L1, because the placeholder token is the same. A hostile job can write a false level for its trust domain (Section 11.11.2).
- `depot-http` can run on a Kata node, because the chart uses a preferred node affinity, not a required affinity. A VM escape on that node can then read the Mend key (Sections 11.6 and 11.7).
- Mend gets the package names and versions of the fleet and the source address of the cluster (Section 11.9).

Sources: OD-4; ADR-002, ADR-009, ADR-016, ADR-024, ADR-039; r1 U-50; Sections 5.4, 6.12, 7.8, 9.2; Renovate spec Section 5.12; `renovate/lib/util/merge-confidence/index.ts:L24-L300`; `renovate/lib/util/http/auth.ts:L16-L80`; `renovate/lib/util/cache/package/index.ts:L38-L46`; `renovate/lib/config/options/index.ts:L163-L182`.

## 11.13 EE problems that Plumbline does not copy

r1 §4 lists EE problems. Plumbline fixes each one:

| EE problem | Rows | Plumbline control | Section |
| --- | --- | --- | --- |
| Public default secrets: API secret `abc123`, webhook secret `renovate`, the OpenAPI example `renovate-api-secret`, example `minioadmin` | EE-038, EE-099, EE-167, EE-244 | No defaults; no start without secrets; the known values refused | 11.3.2 |
| One shared secret for Workers, Web UI and admins | EE-060, EE-167, EE-179 | Separate secrets; a short-lived secret for each job; the UI uses the user identity | 11.3.1 |
| `noauth` Web UI with admin power | EE-181 | Gateway mode with ID token checks and a group map | [Section 8.5](08-auth-rbac-ui.md) |
| A debug mode that prints secrets | EE-101 | No such mode | [Section 10.6](10-operations.md) |
| TLS verification off switches | EE-235 | No such switches | 11.8.3 |
| The chart pins amd64 platform digests | EE-244 | Index digests | 11.10.1 |
| Two names for one variable; old metric switch name | EE-022, EE-104, EE-167, EE-198 | One name for each setting | [Section 9.3](09-configuration.md) |
| Chart values that do not render `false` or `0`; YAML coercion | EE-243 | `values.schema.json` | [Section 10.9.2](10-operations.md) |
| `Recreate` strategy, no NetworkPolicy, no ServiceMonitor, shared RWO PVC, fixed full names | EE-244 | Rolling updates, network policies, a ServiceMonitor, no shared PVC; no PodDisruptionBudget (h3xinfra rule) | [Section 12.4](12-h3xinfra-deployment.md) |
| SQLite in `emptyDir` loses state | EE-091, EE-244 | PostgreSQL only | [Section 3](03-data-model.md) |
| Webhooks not added to repositories already in the database (issue #762) | EE-010 | Reconcile on each sync (M7) | [Section 4.1](04-discovery-scheduling.md) |
| A Kafka topic that does not exist stops Workers | EE-195 | Events never block jobs | [Section 7.9](07-api-reporting-events.md) |
| No S3 log cleanup; TTL mismatch; local-time log names | EE-097, EE-102, EE-103 | One TTL for all stores; UTC | [Section 3.6](03-data-model.md) |
| `[]` instead of `404` for an unknown repository; legacy GraphQL errors with `200` | EE-145, EE-164 | Correct codes; the old behavior only in `ee` mode | [Section 7.2](07-api-reporting-events.md) |
| The task ID type changes with the database | EE-096 | One type | Section 3.2 |
| `ca` replaces the public CA list | EE-208 | Add CAs | 11.8.3 |
| An unauthenticated call to `api.github.com` at start | EE-005 | The authenticated App API | Section 4.1 |
| Graceful stop only on SIGINT | EE-069 | SIGTERM, drain and re-queue (U-15) | [Section 5.10](05-execution.md) |
| Example files that do not exist; old variable names in examples | EE-246 | No Docker Compose examples (Kubernetes only). CI tests the examples of the documentation. | [Section 10.9](10-operations.md) |

Sources: r1 §4, EE-244, EE-246; ADR-011, ADR-012, ADR-015, ADR-016; `renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L21-L22` (`Recreate`); `renovate-ce-ee/docs/tls.md` (the `ca` caution).

## 11.14 Security tests

The tests below check the controls of this section. Tests with a T, V or D ID in the last column exist in r3 §7 or P3 §10.6. [Section 13.2](13-testing-milestones.md) defines SP-20 and IT-07, and it gives the IDs of the rows with "New".

| Test | What it checks | Threats | ID |
| --- | --- | --- | --- |
| Token scope | A one-repository token works for the Dependency Dashboard, vulnerability alerts, automerge after `ci-ok` and workflow updates. | TM-28 | T13 |
| Revoke | After `DELETE /installation/token`, a push from the Pod fails with `401`. | TM-28 | T14 |
| `fsGroup` on block-plain emptyDir | If it works, remove the root init container and enforce PSA `restricted`. | TM-30 | T5 |
| Cilium `toFQDNs` from a Kata Pod | Allowed names connect, other names time out. | TM-27 | T6 |
| Read-only root file system | Each manager in use works with `readOnlyRootFilesystem: true`. | TM-30 | T12 |
| Valkey ACL command list | A job with the minimal command list shows no `NOPERM`. | TM-13, TM-16 | V1 |
| Read-only tier | A job with a `%R~` user only warns. | TM-16 | V3 |
| No cache of credentialed requests | A mirror request with `Authorization` gets `400` `credentials-not-allowed` (result `refused`). `depot-http` sends no upstream request. | TM-18 | D4 |
| Webhook signature | A delivery with a false or absent signature gets `401` and no inbox row. A body above 25 MiB gets `413`. | TM-01, TM-03 | New |
| Webhook replay | The same delivery ID two times gives one inbox row. | TM-02 | New |
| Public route | Requests to `/api`, `/system`, `/plumbline` and `/metrics` through the public host get no Plumbline answer. | TM-04, TM-10 | New |
| Secrets at start | A role without a secret, with a secret shorter than 32 bytes, or with `abc123`, `renovate` or `renovate-api-secret` does not start. | TM-06 | New |
| Gateway mode | A request with a plain user header and without a valid ID token gets `401`. | TM-07 | New |
| UI session | Cookies have `HttpOnly`, `Secure`, `SameSite=Lax`. A form without the CSRF token gets `403`. | TM-09 | New |
| Admission policy | The VAP refuses a Pod with another image or RuntimeClass. It also refuses `valueFrom` in `env`, ephemeral containers, Kata annotations and the Secret of another job. It accepts the exact validate Pod of Section 5.16 and refuses a validate Pod with another command, `env` or Secret. The tests follow `tests/helm/test_gitops_pods.py` (r3 §5.8). | TM-25, TM-30, TM-33 | New |
| Kubernetes RBAC | `kubectl auth can-i --as` for each ServiceAccount gives only the rights of Section 11.4.2. | TM-33 | New |
| Database grants | The webhook role cannot read the column `body` of `webhook_inbox`. The API role cannot change the lease row `controller`. | TM-22 | New |
| Network policy from a Kata job Pod | The allowed targets connect. LAN, node, Pod, Service and metadata addresses time out. The ARC spike did the same probes (r3 §2.1). | TM-27, TM-29 | New |
| Cross-tenant Valkey access | A job user of tenant A gets `NOPERM` on a key of tenant B. | TM-17 | New |
| `depot-http` refusals | A host outside the allowlist, an internal address, and a redirect to a host outside the allowlist all get a refusal. | TM-19 | New |
| Job API scope | The job token of job A cannot read or write the repository cache of job B. An upload above the cap gets `413`. | TM-13, TM-14 | New |
| Hostile report | The API refuses a report with wrong types or with data of another repository. The stored data does not change. | TM-14 | New |
| Import boundary of the controller | A Go test fails if the controller package imports the ingest or the webhook decoders. | TM-22, TM-33 | New |
| Log redaction | A job that prints its token, its Valkey password and its job API token gives stored chunks with `**redacted**`. The uploaded debug log and report also have `**redacted**` for each value of the Secret key `redact`. | TM-35 | New |
| TLS options and job `env` names | A client configuration with `rejectUnauthorized: false`, or a job `env` with `NODE_TLS_REJECT_UNAUTHORIZED`, stops the start. The CLI converts some `RENOVATE_X_*` names to options, for example `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL`. Such a name in a pool `env` or a tenant `jobEnvFile` also stops the start ([Section 9.2](09-configuration.md)). | EE-235, TM-38 | New |
| Merge Confidence proxy | The proxy refuses other paths with `404` and other methods with `405`. It never forwards a header of the client. The Mend key is in no job Secret and in no Pod other than `depot-http`. | TM-21, TM-37 | New |
| Pool and queue rule | An assignment through the API to a queue of a command pool gets `409`. | TM-23 | New |
| Workflow change against the `ci-ok` ruleset | With only a job token, try to merge a pull request whose workflow makes `ci-ok` pass. With the ruleset and the code owner review of Section 11.5.7, the merge must fail. The test also records the result without the ruleset. | TM-28 | SP-20 |
| Suspect push | A direct push of the bot to the default branch counts in `plumbline_suspect_push_total`. The merge commit of a merged pull request of the bot does not count. | TM-28 | IT-07 |

Sources: r3 §2.1, §5.8, §7; P3 §10.6; ADR-025; Section 5.16; Section 13.4 (M6 threat-model tests).

## 11.15 Parity rows of this section

This section owns these EE rows. Appendix A gives the full map.

| Row | Feature | Status | Plumbline rule | Subsection |
| --- | --- | --- | --- | --- |
| EE-177 | API exposure warning | covered | Public route for `/webhook` only; the UI behind OIDC; the machine API in the cluster or on the LAN | 11.2.3 |
| EE-206 | Server HTTPS listener | partial | Go subset of `ServerHttpsConfig`; Node.js-only options refused | 11.8.2 |
| EE-207 | Plain HTTP off | covered | `PLUMBLINE_HTTP_SERVER_DISABLED` | 11.8.2 |
| EE-208 | Client HTTPS options | partial | CAs added to the system roots; `replaceSystemCAs` gives the EE behavior; `rejectUnauthorized` only `true`, `passphrase` and `pfx` refused (ADR-033) | 11.8.3 |
| EE-209 | Worker to Server TLS | substitute | Job API over TLS with the internal CA, which the job gets at run time | 11.8.4 |
| EE-210 | Web UI TLS | covered | The UI uses the server HTTPS options | 11.8.4 |
| EE-211 | TLS example | covered | cert-manager example | 11.8.4 |
| EE-213 | Pod security defaults | covered | Stricter defaults; the VAP for job Pods | 11.4.3 |
| EE-235 | TLS verification switches | not covered | Refused by design; add a CA bundle | 11.8.3 |
| EE-237 | Encrypted secrets key | covered | `privateKey` in `config.json`; a residual risk | 11.3.1, 11.7 |

Sources: Appendix A; r1 §1.16, §1.20, §1.21, §1.25.
