# 10. Application to the coderpunch environment

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 9](09-edition-comparison.md) | Next: [Appendix A](appendix-a-options.md)

This section applies Sections 2 to 9 to the GitHub organization `coderpunch`. It gives the state on 2026-11-28.

The section has three parts:

- The current Renovate configuration and the effects of Mend Renovate Cloud on it (10.1 to 10.3).
- Four self-hosted options and their requirements (10.4 to 10.9).
- A decision table and a recommendation (10.10).

NOTE: The local checkout of `h3xinfra-private` was at pull request #562 (`b20961b`). `main` on GitHub was at pull request #580 (`5a96c0a`, 2026-11-28T01:46:07Z). Thus, this section reads the newer files through the read-only GitHub API. A reference of the form `h3xinfra-private@5a96c0a:<path>` points to that state. A reference of the form `h3xinfra-private:<path>` points to the local checkout.

NOTE: In this section, "the owner's records" means the facts that the brief of this section gives, and the dated notes of the owner. An "(Inference.)" mark shows a conclusion that no source states directly.

## 10.1 Environment baseline

| Item | Value | Source |
| --- | --- | --- |
| GitHub organization | `coderpunch`, GitHub Team plan | Owner's records |
| Renovate service | Mend Renovate Cloud, the GitHub App of Mend. Its bot login is `renovate[bot]`. | Owner's records; `auto-release.yml` actor checks (10.4) |
| Repositories with Renovate | 8: `h3xinfra-private`, `h3xinfra`, `h3xinfra-apps`, `decapcms-gateway`, `qb-natpmp`, `h3xinfra-runner`, `reports`, `warren` | Owner's records; a `renovate.json` in each root |
| Nodes | k3s on 8 nodes: 3 MS-01 (Intel i9-13900H, amd64) and 5 Raspberry Pi (arm64) | Owner's records |
| Network | Cilium, Envoy Gateway with the shared Gateway `h3xinfra-gateway-pre-shared` and its listener `https-app` | `terraform/charts/h3xinfra-gitops-pre/values.yaml`; 32-gitops README |
| Identity | Keycloak OIDC, realm `h3xinfra` | `EXPOSURE_MATRIX.md` |
| Storage | Longhorn; CNPG PostgreSQL for Keycloak and Open WebUI | Owner's records; `terraform/layers/20-openwebui/main.tf`; the CNPG rule of `renovate.json` |
| Secrets | Sealed Secrets in `h3xinfra-apps`; SOPS files that Terraform writes into Secrets as write-only data | 32-gitops README; 34-gha-runners README |
| Delivery | Terraform layers `11-extservices` to `34-gha-runners`; Argo CD from `h3xinfra-apps` | `terraform/layers/`; 32-gitops README |
| CI runners | ARC 0.15, scale set `h3x-amd64`, runner group `h3xinfra`, Kata microVMs, `minRunners` 1, `maxRunners` 6 | 34-gha-runners README |
| Observability | Prometheus, Alertmanager, Loki, Grafana; alerts go to Telegram | Owner's records; 34-gha-runners README |

These facts limit the design of each option:

- The runner group `h3xinfra` allows only `h3xinfra-private` and `h3xinfra-apps`. The other six repositories use GitHub-hosted runners.
- The RuntimeClass `kata-ci` selects nodes with `kubernetes.io/arch=amd64` and `h3xinfra.io/kata-ci=true`. The label is only on `h3xsrv01`, `h3xsrv02` and `h3xsrv03`.
- Runner egress goes only to kube-dns on port 53 and to public addresses on TCP 443, 80 and 22. The runners reach no LAN, NAS, node, pod or API server address.
- The admission policy allows a runner pod no `env` `valueFrom` other than its own JIT token. Thus, a job gets its secrets only from GitHub Actions.
- No GitHub webhook comes into the cluster now. The exposure matrix states: "Argo CD polls Git. No webhook needs the route."
- The AppProjects of Argo CD allow a fixed list of kinds. See 10.8.

Sources: h3xinfra-private@5a96c0a:terraform/layers/34-gha-runners/README.md:L5,L14-16,L24,L46,L72-73,L92-93,L236,L241,L271-272,L487-491; h3xinfra-private@5a96c0a:terraform/layers/32-gitops/README.md:L366,L374,L406,L444,L453; h3xinfra-private@5a96c0a:EXPOSURE_MATRIX.md:L19,L31; h3xinfra-private@5a96c0a:terraform/charts/h3xinfra-gitops-pre/values.yaml:L25-28; h3xinfra-private:terraform/layers/ (directory names); h3xinfra-private:terraform/layers/20-openwebui/main.tf:L62-72; h3xinfra-private@5a96c0a:renovate.json:L111; `gh api repos/coderpunch/h3xinfra-apps/issues/21` (author `renovate[bot]`); `gh api repos/coderpunch/<repository>` (visibility, `allow_auto_merge`); owner's records.

## 10.2 Current Renovate configuration of each repository

All eight repositories keep one file, `renovate.json`, in the root. Each file sets `$schema` to `https://docs.renovatebot.com/renovate-schema.json`.

**Identity and presets**

| Repository | Visibility | Commit of `renovate.json` | `extends` | CI runner |
| --- | --- | --- | --- | --- |
| `h3xinfra-private` | private | `5a96c0a` (2026-11-28) | `config:recommended`, `:semanticCommits`, `docker:enableMajor`, `helpers:pinGitHubActionDigests` | ARC `h3x-amd64` |
| `h3xinfra` | public | `55eeddb` (2026-11-25) | same four presets | GitHub-hosted |
| `h3xinfra-apps` | private | `741a205` (2026-11-28) | same four presets | ARC `h3x-amd64` |
| `decapcms-gateway` | private | `85c812e` (2026-11-28) | `config:recommended`, `docker:pinDigests`, `helpers:pinGitHubActionDigests`; `semanticCommits: "enabled"` | GitHub-hosted |
| `qb-natpmp` | public | `9f33851` (2026-11-28) | `config:recommended`, `:semanticCommits`, `helpers:pinGitHubActionDigests` | GitHub-hosted |
| `h3xinfra-runner` | public | `5118fc8` (2026-11-28) | same three presets | GitHub-hosted |
| `reports` | private | `c5df7fa` (2026-11-28, first configuration) | same three presets | GitHub-hosted |
| `warren` | public | `5e38073` (2026-11-28, first configuration) | same three presets | GitHub-hosted |

**Key rules**

| Repository | Automerge | Time windows | Age gate | Custom managers | Other managers and features |
| --- | --- | --- | --- | --- | --- |
| `h3xinfra-private` | `patch`, `pin`, `digest`; minor of `renovatebot/renovate` | `schedule` `* 0-9 * * 1` for groups `Kubernetes` and `Cilium` | `3 days`; `null` for 4 rule sets; `timestamp-optional` for `docker` | 5 `regex`: the `# renovate:` marker, 2 devcontainer pins, `k3s_version`, `install_tools.py` | `git-submodules` enabled; `pip-compile` with lock file maintenance |
| `h3xinfra` | `patch`, `pin`, `digest`; minor of `renovatebot/renovate` | same Monday `schedule` | `3 days`; `null` for 2 rule sets; `timestamp-optional` | 2 `regex`: the marker, `k3s_version` | `git-tags` age gate `null` |
| `h3xinfra-apps` | 5 rules (see the list after this table) | `automergeSchedule` `* 21-23 * * *`, `* 0-5 * * *` in 3 rules | `3 days`; `null` for `ghcr.io`, `quay.io`, `mcr.microsoft.com`; `timestamp-optional` | 1 `regex`: the marker in `tool-versions.env` | `kubernetes` manager on `apps/*/*.yaml`; `charts/**` off |
| `decapcms-gateway` | `digest`, `patch`, `pin`, `lockFileMaintenance` | none | `3 days`; `null` for lock file maintenance; `timestamp-optional` | 2 `regex`: Decap CMS lock, Python of the lock header | `enabledManagers` 4; lock file maintenance |
| `qb-natpmp` | `digest`, `patch`, `pin`, `lockFileMaintenance` | none | same as `decapcms-gateway` | 1 `regex`: Python of the lock header | `pip-compile`; `pip_requirements` off |
| `h3xinfra-runner` | `digest`, `patch`, `pin`; runner `minor`, `patch`, `digest` | none | `3 days`; `timestamp-optional` for `docker` and `deb` | 1 `regex`: runner base image as `actions/runner` release | `deb` datasource with `registryUrls`; `minimumGroupSize` 2 |
| `reports` | none | none | `3 days`; `null` for `ghcr.io/**` | 1 `regex`: gateway image in `scripts/check-decap-config.sh` | none |
| `warren` | `digest`, `patch`, `pin` | none | `3 days`; `timestamp-optional` | 3 `regex`: Open Terminal, Staticcheck, Calico | `gomod` indirect enabled; `postUpdateOptions` `gomodTidy`, `gomodUpdateImportPaths` |

The five automerge rules of `h3xinfra-apps` are these:

1. `patch`, `pin` and `digest` updates at any time. The rule `apps/**` sets `automerge: false` after it. Thus, this rule applies only outside `apps/`.
2. Minor updates of `renovatebot/renovate`.
3. Patch updates of seven media images, in the window.
4. Patch and digest updates of the `python` base of `arr-import-fixer`, in the window.
5. Minor, patch and digest updates of `ghcr.io/coderpunch/**` and `ghcr.io/h3xcat/**`, in the window.

The window is 21:00 to 05:59 in `America/Los_Angeles`. That is 05:00 to 13:59 UTC in winter time. Pull request #57 (commit `741a205`) set this window.

Four repositories set `timezone` to `America/Los_Angeles`: `h3xinfra-private`, `h3xinfra`, `h3xinfra-apps` and `decapcms-gateway`. The other four set no `timezone` and no `schedule`.

These settings are the same in all eight files:

- `platformAutomerge: false`. Renovate merges a pull request itself, in a later run, after all check runs pass.
- `osvVulnerabilityAlerts: true` and `vulnerabilityAlerts.labels: ["security"]`.
- `minimumReleaseAge: "3 days"`.
- A `GitHub Actions` group. Seven repositories set `automerge: false` on it. `reports` automerges nothing.

The repositories keep these items outside the files:

- Four repositories have a `main` ruleset: `h3xinfra-private` (id 27699201), `h3xinfra` (id 27699203), `h3xinfra-apps` (id 28069835) and `h3xinfra-runner` (id 28250976). Each ruleset requires the check `ci-ok` from GitHub Actions (`integration_id` 15368). `decapcms-gateway`, `qb-natpmp`, `reports` and `warren` have no ruleset.
- `allow_auto_merge` is `false` on all eight repositories.
- The credentials for the private packages on `ghcr.io` are a docker host rule in the Mend Developer Portal. The rule has a user name and a classic personal access token. No `renovate.json` contains them.

CI in `h3xinfra-private` checks the two configurations of `h3xinfra-private` and `h3xinfra` with these steps:

1. `renovate-config-validator --strict --no-global` checks both files.
2. `renovate --platform=local --dry-run=extract` writes a JSON log for each repository.
3. `tests/renovate` asserts invariants on the files and on the log.

The Renovate version of these steps is `RENOVATE_VERSION=44.261.1` in `tests/tool-versions.env`. `npx` runs the npm package `renovate` of that version.

Sources: h3xinfra-private@5a96c0a:renovate.json:L3-8,L17-18,L28-34,L41-47,L73,L85,L94,L145,L164,L200,L228,L265,L277; coderpunch/h3xinfra@55eeddb:renovate.json:L3-8,L76,L114,L126,L130; coderpunch/h3xinfra-apps@741a205:renovate.json:L11,L19-24,L42-57,L109-116,L126,L135,L162-171; coderpunch/decapcms-gateway@85c812e:renovate.json:L5-9,L26-44,L48; coderpunch/qb-natpmp@9f33851:renovate.json:L15-22,L40; coderpunch/h3xinfra-runner@5118fc8:renovate.json:L27,L36-43,L58-68,L71-83; coderpunch/reports@c5df7fa:renovate.json:L11-19; coderpunch/warren@5e38073:renovate.json:L24,L36-41,L56-78; h3xinfra-private@5a96c0a:docs/ci-branch-ruleset.md:L5-7,L63; `gh api repos/coderpunch/<repository>/rulesets` and `gh api repos/coderpunch/h3xinfra-runner/rulesets/28250976`; h3xinfra-private@5a96c0a:.github/workflows/ci.yml:L199-237; h3xinfra-private@5a96c0a:tests/tool-versions.env:L28; h3xinfra-private:tests/renovate/test_config.py, test_extract.py; `gh api repos/coderpunch/<repository>/commits?path=renovate.json`; owner's records (portal host rule).

## 10.3 Mend Renovate Cloud behaviors that affect this configuration

(Inference.) The organization uses Mend Renovate Community Cloud. The observed 4-hour interval matches Community Cloud and Community (OSS) Cloud. The Community (OSS) plan needs a request to Mend. Mend Renovate Enterprise Cloud schedules active repositories hourly. Section 8.7 specifies the plans.

| # | Observation | Mechanism (Section 8) | Source of the mechanism |
| --- | --- | --- | --- |
| 1 | A repository in the state `onboarded` gets one run each day, at approximately 02:30 to 03:30 UTC. | The "Inactive jobs" scheduler runs `onboarded`, `onboarding`, `silent` and `failed` repositories daily (Section 8.6). | `renovate/docs/usage/mend-hosted/job-scheduling.md:L13,L29-30` |
| 2 | An `activated` repository gets a run approximately every 4 hours. | The "Active jobs" scheduler runs `new` and `activated` repositories every 4 hours on Community Cloud. The same file also gives "Hourly" (see the conflict after this table). | `job-scheduling.md:L12`; `overview.md:L66` |
| 3 | No run of `h3xinfra-apps` fell in the automerge window. Thus, no Renovate pull request automerged there. | `automergeSchedule` allows a merge only in a run inside the window. A schedule does not start a run. | `renovate/docs/usage/configuration-options.md:L304-312,L5073-5079` |
| 4 | The Mend secret `GHCR_READ_TOKEN` disappeared. Each run of `h3xinfra-apps` stopped until the owner removed the reference. | Secrets live in the portal. An unknown name in `{{ secrets.NAME }}` stops the repository run (Section 8.9). | `credentials.md`; `migrating-secrets.md:L6-7`; `renovate/lib/util/interpolator.ts:L79-89` |
| 5 | The `ghcr.io` credentials are a host rule in the portal. | The Credentials page of the portal stores host rules for an organization or for one repository (Section 8.9). | `credentials.md:L49-73` |
| 6 | `lscr.io` tags have no release timestamp. Thus, the age gate does not hold them. | The `docker` datasource gets timestamps only from Docker Hub. `timestamp-optional` treats a release without a timestamp as stable. | `renovate/lib/modules/datasource/docker/index.ts:L107-109`; `configuration-options.md:L3070-3078` |
| 7 | The hosted Renovate version and the CI version can differ. | Mend updates the version by hand. The lag is a few hours to a week. Mend holds back majors. | `renovate/docs/usage/mend-hosted/hosted-apps-config.md:L19-23` |
| 8 | (Inference.) All eight repositories share one job slot. | Community Cloud gives 1 concurrent job for each organization, a 30-minute timeout, 1 vCPU, 15GB disk and 3GB memory. The Mend page `mend-renovate-cloud` gives 2GB (see the note on row 8). | `overview.md:L65-70`; Mend tiers page; Section 8.7 |
| 9 | The job logs are not in Loki. | The logs of Mend Renovate Cloud are on the Mend Developer Portal only. | `hosted-apps-config.md:L13` |
| 10 | The run uses presets that no `renovate.json` names. | Mend adds `mergeConfidence:all-badges` (Section 8.8). For a "Selected repositories" install, Mend also sets `onboardingNoDeps` and `forkProcessing` to `enabled`. The sources do not show the install mode of the organization. | `hosted-apps-config.md:L73,L83,L101` |
| 11 | The owner starts a run with the checkbox of the Dependency Dashboard. | Mend listens to webhooks. It starts a job on a repository change and on actions in Renovate pull requests or in the dashboard. | `overview.md:L16` |

The rows that follow give more detail.

**Rows 1 to 3.** The old window of `h3xinfra-apps` was 20:00 to 22:59 in Los Angeles. The daily run at approximately 02:30 to 03:30 UTC is 18:30 to 19:30 in Los Angeles in winter time. Thus, in winter time, the daily run falls in neither the old window nor the new window. On 2026-11-28 at 01:12 UTC, the owner merged the Renovate pull requests #44 and #45 of `h3xinfra-apps`. These are its first merged Renovate pull requests. Renovate opened #55 and #56 at 01:13 UTC. Thus, a job ran after the merges. (Inference.) That job made the repository `activated` (Section 8.5), and the repository now gets a run every 4 hours. The new window is 9 hours wide. Thus, it gets two or more runs each night.

```mermaid
flowchart LR
  S["Repository status"] -->|onboarded| D["One run each day<br/>02:30-03:30 UTC"]
  S -->|activated| F["One run every<br/>4 hours"]
  D --> W{"Run inside<br/>automergeSchedule?"}
  F --> W
  W -->|no| N["No merge in this run"]
  W -->|yes and ci-ok passed| M["Renovate merges"]
```

**Row 2, a conflict in the sources.** The sources do not agree on the frequency for active repositories (`new`, `activated`):

- The scheduler table of `job-scheduling.md` (L12) gives "4-hourly". Its footnote (L17) states that Renovate Enterprise jobs run every hour on GitHub and Azure DevOps.
- The status table of the same file (L28, L31) gives "Hourly".
- `known-limitations.md:L26` gives "roughly every three hours".

The owner observed a run about every 4 hours for `activated` repositories. Section 8.6 lists all sources of this conflict.

**Row 4.** The OSS code throws `CONFIG_VALIDATION` with "Unknown secrets name". The repository worker then removes the branch list and opens the issue "Action Required: Fix Renovate Configuration". Section 8.9 gives the full failure path and the rules for the report.

In `h3xinfra-apps`, Renovate opened issue #21 with that title on 2026-11-25T11:16:12Z. Pull request #35 removed the reference at 20:07:43Z. The issue closed at 20:08:37Z. (Inference.) In that period, the repository was `onboarded` or `failed`. The CLI maps a `config-validation` result to `onboarded`, and the Mend UI shows such a job as "FAILED" (Section 8.5). The daily scheduler runs both states.

**Row 5.** The host rule is not in a repository. Thus, the CI extract with `--platform=local` runs without it. (Inference.) Only the portal records the credential. The descriptions in `h3xinfra-apps` (L21, L59) and `reports` (L14) point to the portal.

**Row 6.** This is not a mechanism of Mend Renovate Cloud. The same datasource code runs in every edition. A self-hosted option does not change it. The `h3xinfra-apps` file records an example: `sabnzbd` `5.1.3-ls283` passed the age gate 39 minutes after its release.

**Row 7.** CI validates with Renovate 44.261.1. Renovate 45.0.0 came out on 2026-11-26T15:57:24Z. The release 45.3.2 came out on 2026-11-27. The sources do not show the version that Mend runs now. The portal job log shows it (Section 8.4).

**Row 8.** Two Mend sources do not agree on the memory of a Community Cloud job runner. `overview.md` (L68) and the Mend tiers page give 3GB. The Mend page `mend-renovate-cloud` gives 2GB.

Sources: renovate/docs/usage/mend-hosted/job-scheduling.md:L10-38; renovate/docs/usage/known-limitations.md:L26; renovate/docs/usage/mend-hosted/overview.md:L16,L38,L65-70; renovate/docs/usage/mend-hosted/hosted-apps-config.md:L13,L19-23,L73,L83,L101; renovate/docs/usage/mend-hosted/credentials.md:L13-14,L49-73,L145-153; `renovate/docs/usage/mend-hosted/migrating-secrets.md:L6-7`; renovate/docs/usage/configuration-options.md:L304-312,L3070-3078,L5073-5079; renovate/lib/util/interpolator.ts:L79-89; renovate/lib/workers/repository/error.ts:L138-145; renovate/lib/workers/repository/error-config.ts:L14; renovate/lib/modules/datasource/docker/index.ts:L107-109; coderpunch/h3xinfra-apps@741a205:renovate.json:L21,L59,L82,L109; coderpunch/reports@c5df7fa:renovate.json:L14; `gh api repos/coderpunch/h3xinfra-apps/issues/21`; `gh api repos/coderpunch/h3xinfra-apps/pulls/35`, `/44`, `/45`, `/55` and `/56`; `gh release view 45.0.0 -R renovatebot/renovate`; https://docs.mend.io/renovate/latest/mend-renovate-cloud-resource-tiers and https://docs.mend.io/renovate/latest/mend-renovate-cloud (accessed 2026-11-28); owner's records (observed run times, `GHCR_READ_TOKEN`, checkbox use).

## 10.4 Requirements common to all self-hosted options

Each self-hosted option (A to D) must meet these requirements:

| ID | Requirement | Reason | Source |
| --- | --- | --- | --- |
| R1 | One Renovate identity for each repository. Remove the repository from the Mend GitHub App before the new bot runs on it. | (Inference.) Two bots write to the same `renovate/*` branches. The documentation warns against a shared bot identity because of "flip-flopping". | `renovate/docs/usage/getting-started/running.md:L233-234` |
| R2 | A GitHub App that the organization owns, with the permissions of Section 5.3 (OSS CLI) or Section 6.5 (CE/EE). | The OSS CLI and Mend CE/EE use a GitHub App. | `renovate/lib/modules/platform/github/readme.md:L68-95`; `renovate-ce-ee/docs/setup-for-github.md:L10-34` |
| R3 | A new bot login in the `auto-release.yml` workflows. | Three workflows check `github.actor == 'renovate[bot]'`. The name "Renovate" belongs to the Mend GitHub App on github.com. | `decapcms-gateway:.github/workflows/auto-release.yml:L25`; `qb-natpmp:…:L24`; `h3xinfra-runner:…:L26`; `setup-for-github.md:L8` |
| R4 | No `GITHUB_TOKEN` as the Renovate token. | GitHub states two rules. A pull request that `GITHUB_TOKEN` opens or updates gets `pull_request` workflow runs that need an approval. Other `GITHUB_TOKEN` events, except `workflow_dispatch` and `repository_dispatch`, start no workflow run. Thus, `ci-ok` does not start by itself. | GitHub events documentation; `renovatebot/github-action` README (`token`) |
| R5 | The `ghcr.io` credentials in the global configuration of Renovate, not in the portal. | The portal host rule does not exist outside Mend Renovate Cloud. The experimental variable `RENOVATE_X_GITHUB_HOST_RULES` adds the platform token for `ghcr.io`. But the readme states that it "is not working correctly with app tokens" (Section 5.3). | 10.3, row 5; `renovate/lib/modules/platform/github/readme.md:L138-147` |
| R6 | Docker Hub credentials for the `docker` datasource. | (Inference.) Lookups from the home address share the anonymous limit of 100 pulls per 6 hours. | 34-gha-runners README:L187 |
| R7 | One run each hour, or more often. | The window of `h3xinfra-apps` and the Monday `schedule` then get a run in each hour. The documentation advises a window of 3 to 4 hours for less frequent runs. | `configuration-options.md:L5079` |
| R8 | One Renovate version for CI and for the runs. | CI validates with `RENOVATE_VERSION`. The OSS options can run that version. CE and EE run the CLI version of their release. | `tests/tool-versions.env:L28`; 10.5 |
| R9 | Egress to GitHub, the registries and the tool downloads. | `binarySource` is `install` by default. Renovate then downloads tools such as Python and Go at run time (Section 4.10). | `renovate/docs/usage/self-hosted-configuration.md` (`binarySource`); `renovate/lib/config/options/index.ts:L724-731` |
| R10 | JSON log lines on stdout. | (Inference.) The Loki pipeline of the cluster then keeps the logs of a pod. | `renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L252-253` (`logFormat: json`) |

The two permission lists of R2 differ in two items. The OSS list has "Merge queues" (read and write). The Mend list does not have it, and it marks "Dependabot alerts" as optional. Mend CE/EE also need 8 webhook events (Section 6.5).

**Changes to the Renovate configuration**

| Item | Mend Renovate Cloud now | OSS CLI (A, B) | Mend CE/EE (C, D) |
| --- | --- | --- | --- |
| Platform token | The Mend GitHub App | An installation token of the new GitHub App. It expires after 1 hour. | `MEND_RNV_GITHUB_APP_ID` and `MEND_RNV_GITHUB_APP_KEY` |
| Repository list | The installation in the portal | `repositories`, or `autodiscover` with `autodiscoverFilter` | The App installation and `MEND_RNV_AUTODISCOVER_FILTER` |
| Values for `{{ secrets.NAME }}` | Portal Credentials | Global `secrets` in a configuration file, or `RENOVATE_SECRETS` as JSON | `secrets` in `config.js` |
| Host rules | Portal host rules | Global `hostRules`, `RENOVATE_HOST_RULES`, or `detectHostRulesFromEnv` | `hostRules` in `config.js` |
| Hosted presets | `mergeConfidence:all-badges` added | Not added (Inference.) | Not documented. |
| Logs | Mend Developer Portal | Job log or pod log | Pod log and `MEND_RNV_LOG_HISTORY_DIR` |

These facts apply to the table:

- With an App token, autodiscover reads `installation/repositories`. The App installation then selects the repositories.
- A `secrets` name must start with a letter. It can have only letters, digits and underscores.
- `secrets` is a global-only option. A `renovate.json` cannot set it. Renovate parses `RENOVATE_SECRETS` as JSON5.
- `detectHostRulesFromEnv` is `false` by default.
- On CE and EE, the CLI option `autodiscover` is disabled. Only `MEND_RNV_AUTODISCOVER_FILTER` filters the repositories.
- No `renovate.json` of the eight repositories contains `{{ secrets.` now. Pull request #35 of `h3xinfra-apps` removed the last reference on 2026-11-25T20:07:43Z.
- The `hostRules` description of `h3xinfra-apps` (L21) and the rule text at L59 name the portal. Change the two texts at the cut-over.

Sources: `renovate/docs/usage/getting-started/running.md:L152-200,L226-234`; renovate/lib/modules/platform/github/readme.md:L68-124,L138-147; renovate/lib/modules/platform/github/index.ts:L367-370; renovate/docs/usage/self-hosted-configuration.md (`secrets`, `detectHostRulesFromEnv`, `binarySource`, `autodiscoverFilter`); renovate/lib/config/options/index.ts:L155-161,L442-451,L724-731; renovate/lib/config/options/env.ts:L6-18; renovate/lib/workers/global/config/parse/coersions.ts:L30-38; renovate/lib/config/secrets.ts:L12-14; renovate-ce-ee/docs/setup-for-github.md:L8-34; renovate-ce-ee/docs/configuration-options.md:L305-311; `gh api repos/coderpunch/{decapcms-gateway,qb-natpmp,h3xinfra-runner}/contents/.github/workflows/auto-release.yml`; https://github.com/renovatebot/github-action (README, v48.0.0); https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows (accessed 2026-11-28); h3xinfra-private@5a96c0a:terraform/layers/34-gha-runners/README.md:L187; `gh api repos/coderpunch/h3xinfra-apps/pulls/35`; coderpunch/h3xinfra-apps@741a205:renovate.json:L21,L59.

## 10.5 Images and platforms

On 2026-11-28, an anonymous read of the registry API gave these image indexes for the CI version of the OSS CLI. The read got only the manifests and the configuration JSON, not the layers.

| Image | Tag | Index digest | Platforms | User | Note |
| --- | --- | --- | --- | --- | --- |
| `ghcr.io/renovatebot/renovate` | `44.261.1` | `sha256:6acd266508ae2f370fd91fb2ee0467b31a84b4c9bd08ad2b4c1387cfa286029c` | `linux/amd64`, `linux/arm64` | `12021` | License label `AGPL-3.0-only` |
| `ghcr.io/renovatebot/renovate` | `44.261.1-full` | `sha256:dbf80ed7939cc21981cf749d7e21a77a803cc801976ec265f01cd877f0296307` | `linux/amd64`, `linux/arm64` | – | Tools preinstalled |

Each index also has two attestation manifests. Sections 6.3, 7.1 and 9.5.5 give the index digests of the Mend images of `15.12.0`. The indexes of `renovate-ce`, `renovate-ee-server`, `renovate-ee-worker` and `renovate-web-server` also have a `linux/amd64` and a `linux/arm64` manifest.

These facts affect the placement of the pods:

- The OSS documentation supports `linux/arm64`, but states: "you may still find some bugs in the `arm64` image".
- The EE chart 10.12.0 pins the image digests of the `linux/amd64` manifests, not the index digests. This applies to the server (L89), the worker (L431) and the web UI (L693). Section 7.1 gives the details.
- (Inference.) On an arm64 node, these default references pull an amd64 image. Set the index digests, or keep the EE pods on amd64 nodes.
- The ARC runners are amd64 only. Thus, option A runs on amd64.
- (Inference.) For options B to D, select `kubernetes.io/arch: amd64`. The arm64 note and the amd64 pins are the reasons.

The release notes of CE/EE `15.12.0` state "Renovate CLI: Update from `44.188.2` to `44.249.1`". The configuration JSON of the CE image sets `MEND_RNV_RENOVATE_VERSION=44.249.1`. CI validates with 44.261.1. (Inference.) Thus, CI can accept an option that the CE run does not know.

Sources: registry API `https://ghcr.io/v2/<image>/manifests/<tag>` with an anonymous pull token (accessed 2026-11-28; manifests and configuration JSON only); `renovate/docs/usage/getting-started/running.md:L36-48`; renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L86-93,L428-431,L688-693; `gh release view 15.12.0 -R mend/renovate-ce-ee`; h3xinfra-private@5a96c0a:terraform/layers/34-gha-runners/README.md:L46,L487-491.

## 10.6 Option A: OSS CLI as a scheduled workflow on the ARC runners

This option runs the OSS CLI from a scheduled GitHub Actions workflow. The workflow uses `renovatebot/github-action`. That action runs the image `ghcr.io/renovatebot/renovate` with `docker run`.

```mermaid
flowchart LR
  C["GitHub schedule<br/>hourly"] --> W["Workflow in<br/>h3xinfra-private"]
  W --> R["ARC runner h3x-amd64<br/>Kata microVM"]
  R -->|create-github-app-token| G["GitHub API"]
  R -->|docker run| V["renovate image"]
  V -->|TCP 443| G
  V -->|TCP 443| P["Public registries"]
  V -->|branches and pull requests| T["8 repositories"]
  T -->|pull_request| K["ci-ok in each repository"]
```

**Components**

| Component | Specification | Source |
| --- | --- | --- |
| Workflow | A workflow file in `h3xinfra-private` or `h3xinfra-apps`, with `on: schedule` and `workflow_dispatch`. It uses `runs-on: ${{ vars.CI_RUNNER \|\| 'ubuntu-latest' }}`. | 34-gha-runners README:L14-16; `.github/workflows/ci.yml:L72` |
| Token step | `actions/create-github-app-token` makes an installation token from the App ID and the private key. | github-action README (Example with GitHub App); GitHub platform readme:L116 |
| Renovate step | `renovatebot/github-action` v48.0.0. Inputs: `token`, `configurationFile`, `renovate-version`, `renovate-image`. | github-action `action.yml:L7-67` |
| Image | `ghcr.io/renovatebot/renovate:<RENOVATE_VERSION>`. The action default of `renovate-version` is `'45'`. | `action.yml:L28-37` |
| Global configuration | A file in the repository of the workflow: `platform`, `repositories` (8 entries) and `hostRules` for `ghcr.io` and Docker Hub. Each secret comes from an environment variable. | 10.4 |

**Secrets**

The workflow reads all secrets from GitHub Actions:

- The App ID and the App private key of the new GitHub App.
- The `ghcr.io` user name and its classic personal access token.
- Docker Hub: the organization secret `DOCKERHUB_TOKEN` and the organization variable `DOCKERHUB_USERNAME`. CI already uses them. The owner's records give their repository access: `h3xinfra-private` and `h3xinfra-apps`.

The action passes only the environment variables that match `env-regex` into the container. The default regex accepts `RENOVATE_*`, `LOG_LEVEL`, `GITHUB_COM_TOKEN`, `NODE_OPTIONS`, `NO_COLOR` and the proxy variables. Use `additional-env-list` for other names.

**Network exposure and storage**

- There is no inbound path. The job starts on a schedule, or by hand.
- Runner egress goes to public TCP 443, 80 and 22. No Renovate lookup in these eight repositories needs a LAN address. (Inference.)
- There is no persistent storage. Each job gets a new microVM, with the emptyDirs `work` and `docker` (16Gi). The `ephemeral-storage` limit of a runner is 18Gi.
- The README of the action gives an optional repository cache through `actions/cache` at `/tmp/renovate/cache/renovate/repository`. The restored files need the owner `12021`.

**Scheduling semantics**

- GitHub runs a scheduled workflow in UTC by default, on the latest commit of the default branch. A schedule can also set an IANA time zone.
- The shortest interval is 5 minutes.
- GitHub can delay a `schedule` event when the load is high. The start of every hour is a time of high load. At a very high load, GitHub can drop queued jobs. Thus, use a minute other than `0` in the cron.
- An hourly cron gives the `h3xinfra-apps` window 9 runs each night. It gives the Monday `schedule` window 10 runs.
- The repository `timezone` (`America/Los_Angeles`) still controls `schedule` and `automergeSchedule`. An hourly trigger makes the time zone of the cron unimportant.
- Without `timezone`, the OSS code uses the local time zone of the process (luxon local). The documentation says that the default is UTC. The official image sets no `TZ` variable. (Inference: in that image, the effective zone is UTC, unless `TZ` or `/etc/localtime` sets another zone.) See Section 2.18. No repository here has a `schedule` without `timezone` (10.2).
- Use a `concurrency` group to stop two runs at the same time. `ci.yml` already uses `concurrency`.
- There is no webhook. (Inference.) A checkbox on the Dependency Dashboard, or a merge, waits for the next run, up to 1 hour.

**Limits**

- The installation token expires after 1 hour. (Inference.) A run of all eight repositories can take longer. Then use one matrix job for each repository, each with its own token.
- A Renovate job uses one of the 6 runners. CI of `h3xinfra-private` and `h3xinfra-apps` shares them.
- The 30-minute job timeout of Community Cloud does not apply. The timeout of the workflow job applies.

**Changes**

1. Create the GitHub App (R2). Install it on the eight repositories.
2. Add the workflow and the global configuration.
3. Pin `renovate-version` to `RENOVATE_VERSION`. Track it with the `# renovate:` marker.
4. Change the actor check in the three `auto-release.yml` files (R3).
5. Remove each repository from the Mend GitHub App when the new bot takes it over (R1).

**Risks**

- The microVM isolates the code of the dependencies that Renovate runs, for example `pip-compile` and `go mod tidy`. The runner network policy states that the runners run "pull request code, Renovate updates and the dependencies that they download".
- The job holds write tokens for all eight repositories. The runner is ephemeral: the controller makes one `EphemeralRunner` for each job.
- If the cluster is down, Renovate stops. The recovery steps of the 34 README delete the organization variable `CI_RUNNER`. CI and Renovate then run on GitHub-hosted runners.
- The owner's records show two GitHub Actions billing blocks on private repositories (2026-11-19 and 2026-11-25). Not documented: whether a billing block also stops jobs on self-hosted runners.
- An update of `RENOVATE_VERSION` changes the Renovate of the next run. The `renovate-config` job of CI tests the new version first.
- The 34 README states: "Self-hosted runners must never serve a public repository." The workflow must stay in a private repository.

Sources: https://github.com/renovatebot/github-action v48.0.0 (2026-11-27T10:50:19Z): action.yml:L7-71, README (`token`, Example with GitHub App, Persisting the repository cache); renovate/lib/modules/platform/github/readme.md:L111-118; https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows (accessed 2026-11-28); renovate/lib/workers/repository/update/branch/schedule.ts:L157-162; registry configuration JSON of `ghcr.io/renovatebot/renovate:45.3.2` and `:44.261.1` (`Env` has no `TZ`; `spec/data/05-selfhosted/cfg-45.3.2.json`); h3xinfra-private@5a96c0a:terraform/layers/34-gha-runners/README.md:L14-16,L57,L72,L236,L289-296,L298,L487-491; h3xinfra-private@5a96c0a:terraform/charts/h3xinfra-gha-runners-pre/templates/runner-network-policy.yaml:L2-4; h3xinfra-private@5a96c0a:terraform/layers/32-gitops/README.md:L453; h3xinfra-private@5a96c0a:.github/workflows/ci.yml:L43-48,L72,L370-377; h3xinfra-private@5a96c0a:renovate.json:L77; owner's records (Kata design, repository access of the Docker Hub secret, billing blocks).

## 10.7 Option B: OSS CLI as a Kubernetes CronJob

This option runs the image `ghcr.io/renovatebot/renovate` as a Kubernetes CronJob in the cluster. The OSS documentation gives a CronJob example with `schedule: '@hourly'` and `concurrencyPolicy: Forbid`.

**Components**

| Component | Specification | Source |
| --- | --- | --- |
| Namespace | A new namespace, Pod Security `restricted`, default-deny ingress | 32-gitops README (namespace pattern) |
| CronJob | Hourly, `concurrencyPolicy: Forbid`, `restartPolicy: Never` | `renovate/docs/usage/examples/self-hosting.md:L52-84` |
| Token step | An init step makes an installation token from the App key. The OSS CLI needs a token. It does not read an App key. | `renovate/lib/modules/platform/github/readme.md:L103-118` |
| ConfigMap | The global configuration, mounted through `RENOVATE_CONFIG_FILE` | `self-hosting.md:L99-158` |
| Secret | GitHub App key, `ghcr.io` token, Docker Hub token | 10.4 |
| Network policy | Egress to kube-dns and to public TCP 443. Copy `public_egress_except_cidrs` from layer 34. | 34-gha-runners README (Network) |
| Cache | `emptyDir` at `/tmp/renovate`, or a Longhorn PVC, or Redis (`redisUrl`) | `self-hosting.md:L216-234`; `self-hosted-configuration.md` (`redisUrl`) |

The readme of the GitHub platform lists three third-party tools that make installation tokens. One of them is the image `mshekow/github-app-installation-token`. Not documented: a tool from the Renovate project for this step in Kubernetes.

**Delivery**

| Path | Fit | Source |
| --- | --- | --- |
| Argo CD, AppProject `h3xinfra-apps` | No: the project does not allow CronJob or a core Secret. | 32-gitops README:L366 |
| Argo CD, AppProject `h3xinfra-media` | The project allows CronJob, but it is for the media stack. | 32-gitops README:L374 |
| A new AppProject | `project` must be `apps`, `media` or `ci`. Thus, a new project changes layer `32-gitops`. | 32-gitops README:L86 |
| A Terraform layer | Layer `30-postgres-backup` uses this pattern for its nightly CronJob. | `terraform/layers/30-postgres-backup/README.md` |

**Secrets, network and storage**

- Secrets: SOPS and write-only Terraform data, as in layer 34. A SealedSecret is the other choice.
- The cluster holds the App key.
- Network: egress only. There is no Service and no route.
- Storage: none is necessary. A cache PVC adds a Longhorn volume. The Longhorn snapshot runs at 03:00 UTC.

**Pod security and isolation**

- The image runs as uid `12021`. For `restricted`, set `runAsNonRoot`, `seccompProfile: RuntimeDefault` and `allowPrivilegeEscalation: false`. Also drop the capabilities `ALL`.
- The pod runs with runc. Thus, the dependency code that Renovate runs (`pip-compile`, `go mod tidy`) runs in a container on a node.
- The RuntimeClass `kata-ci` exists. The policy `h3xinfra-gitops-pods` allows it only for the runner pod in `gha-runners`. (Inference.) A Terraform namespace outside GitOps can use `kata-ci`. That needs the node label `h3xinfra.io/kata-ci=true` and amd64.

**Scheduling semantics**

The CronJob controls the cadence. An hourly schedule gives the same window coverage as option A. GitHub schedule delays do not apply. There is no webhook. The note on `timezone` in 10.6 also applies.

**Risks**

- The cluster runs the bot that proposes k3s, Cilium and Longhorn updates for the same cluster. (Inference.) A cluster fault stops the bot and its updates.
- The token step is a new component. The owner rejects complex automation (owner's records: "Keep Ansible simple").
- The App key is in the cluster. A copy of a Secret in that namespace leaks write access to the eight repositories.

Sources: renovate/docs/usage/examples/self-hosting.md:L52-158,L216-234; renovate/lib/modules/platform/github/readme.md:L103-118; renovate/docs/usage/self-hosted-configuration.md (`redisUrl`, `repositoryCache`); h3xinfra-private@5a96c0a:terraform/layers/32-gitops/README.md:L86,L366,L374,L444; h3xinfra-private@5a96c0a:terraform/layers/34-gha-runners/README.md:L46-47,L69 (Network, Kata Containers); h3xinfra-private:terraform/layers/30-postgres-backup/README.md; coderpunch/h3xinfra-apps@741a205:renovate.json:L109 (Longhorn snapshot time); registry configuration JSON of `ghcr.io/renovatebot/renovate:44.261.1` (User `12021`); owner's records.

## 10.8 Option C: Mend Renovate CE with its chart

This option runs Mend Renovate Community Edition (CE) with these parts:

- The chart `mend-renovate-ce` 15.12.0 (appVersion 15.12.0), delivered by Argo CD.
- Envoy Gateway in front of the webhook path.
- A CNPG PostgreSQL database.
- A SealedSecret for the license key and the GitHub App key.

The chart version and the application version of CE are the same number. The EE chart `mend-renovate-enterprise-edition` has the version 10.12.0, with `appVersion` 15.12.0 (Section 9.5.1).

```mermaid
flowchart LR
  H["GitHub App webhook"] -->|"HTTPS /webhook"| E["Envoy Gateway<br/>listener https-app"]
  E --> S["Service port 80"]
  S --> D["mend-renovate-ce<br/>Deployment, 1 replica"]
  D -->|PGHOST| P[("CNPG Cluster<br/>from Terraform")]
  X["SealedSecret"] --> K["Secret existingSecret"]
  K --> D
  A["Argo CD from<br/>h3xinfra-apps"] --> D
  D -->|TCP 443| G["GitHub API and registries"]
  M["Prometheus"] -.->|"/metrics in the cluster"| S
```

**Components that the chart renders**

A local `helm template` used the values of this option: `renovate.existingSecret`, `postgresql.enabled: true`, `ingress.enabled: false` and `cachePersistence.enabled: false`. It rendered three objects: a ConfigMap (`config.js`), a Service and a Deployment. Section 6.17 gives all objects and values of the chart. These facts are important here:

- The Deployment has `replicas: 1` and the strategy `Recreate`. Its ports are `http` 8080 and `https` 8443. The probes use `GET /health`. `terminationGracePeriodSeconds` is 60.
- The Service is `ClusterIP`. Port 80 goes to `http`, and port 443 goes to `https`.
- The ConfigMap holds `config.js`. The pod mounts it at `/usr/src/app/config.js`.
- The chart renders a Secret only if `renovate.existingSecret` is empty. It renders a PVC only if `cachePersistence.enabled` is `true` (default `false`, `1Gi`).
- The chart renders an Ingress only if `ingress.enabled` is `true` (default `false`). Envoy Gateway needs an HTTPRoute instead.

**Fit with Argo CD**

- The AppProject `h3xinfra-apps` allows ConfigMap, Service, ServiceAccount, Deployment, NetworkPolicy, CiliumNetworkPolicy, HTTPRoute and SealedSecret.
- It does not allow a core Secret or a PVC. Thus, set `renovate.existingSecret` and keep `cachePersistence` off. The AppProject then allows the three rendered kinds.
- No AppProject allows the CNPG kind `Cluster`. Thus, Terraform owns the CNPG Cluster, as `20-openwebui` does.
- The policy allows at most `gitops_max_replicas` (2) replicas and 10 pods in a namespace. CE uses 1 replica.
- The project `apps` is always `restricted`. The chart defaults `podSecurityContext: {}` and `containerSecurityContext: {}`. Set the restricted fields. The EE chart sets them by default.
- The image runs as uid `12021`.
- (Inference.) Vendor the chart in `h3xinfra-apps`, as the media charts are. The owner's records state that Argo CD renders local Helm umbrella charts.

**Secrets**

The `existingSecret` must have the keys in the next table. The chart reads each key with `optional: true`, except `mendRnvLicenseKey`.

| Key | Environment variable | Note |
| --- | --- | --- |
| `mendRnvLicenseKey` | `MEND_RNV_LICENSE_KEY` | Necessary |
| `mendRnvGithubAppId` | `MEND_RNV_GITHUB_APP_ID` | New GitHub App (R2) |
| `mendRnvGithubAppKey` | `MEND_RNV_GITHUB_APP_KEY` | PEM text |
| `mendRnvWebhookSecret` | `MEND_RNV_WEBHOOK_SECRET` | Default `renovate`. Do not keep the default. |
| `mendRnvServerApiSecret` | `MEND_RNV_SERVER_API_SECRET` | Necessary only with the APIs. The documentation gives the new name `MEND_RNV_API_SERVER_SECRET`. |
| `githubComToken` | `GITHUB_COM_TOKEN` | Optional |
| `pgPassword` | `PGPASSWORD` | Must equal the password of the CNPG user |

Also set these values:

- `MEND_RNV_ACCEPT_TOS=y`. This accepts the Mend Terms of Service.
- `postgresql.enabled: true`, with `host`, `port`, `database` and `user`. The chart then sets `MEND_RNV_DATA_HANDLER_TYPE=postgresql`.
- The PostgreSQL user must have the Create Schema permission.
- For the `ghcr.io` host rule, add a second Secret through `extraEnvFromSecrets`. Read it in `config.js` from `process.env`. `config.js` is JavaScript. Thus, it can read environment variables.

Appendix C gives all `MEND_RNV_*` variables.

**Network exposure**

1. GitHub sends the webhooks to the path `/webhook`.
2. An HTTPRoute on the `https-app` listener sends them to the Service. Its hostname must be in the `apps` list of layer `32-gitops`.
3. Limit the route to the path `/webhook`. The server also answers the APIs and `/metrics` on its port.
4. GitHub cannot sign in to Keycloak. Thus, no Gateway OIDC gate can protect the path. The webhook signature is the control. Signature verification is on by default.

`reports.app.h3x.cat` is an internet-reachable route with no Gateway gate. It is the precedent in the exposure matrix.

The APIs are off by default. `MEND_RNV_API_ENABLED` (renamed from `MEND_RNV_ADMIN_API_ENABLED`) and the `MEND_RNV_API_ENABLE_*` variables default to `false`. Keep them off, or reach them only from the cluster.

Not documented: the behavior of CE when the webhook of the GitHub App is inactive. (Inference.) CE then runs only from its scheduler.

**Storage**

- The Mend database holds the job queue and the list of installations and repositories. With PostgreSQL, CNPG holds it. The chart mounts an `emptyDir` at `/tmp/renovate` for the cache.
- With SQLite, the chart sets the database file to `/tmp/renovate/renovate-ce.sqlite`. It needs a PVC to survive a restart.
- The job logs go to `MEND_RNV_LOG_HISTORY_DIR` (default `/tmp/renovate`, kept 30 days). An `emptyDir` loses them at a restart. `MEND_RNV_LOG_HISTORY_S3` is the other choice.
- Layer `30-postgres-backup` exports only the Keycloak and Open WebUI databases. Extend it, or accept the loss of the Mend database. Not documented: what CE does after the loss of its database.
- The CNPG image pin rule of `h3xinfra-private` applies: `<minor>-standard-trixie@sha256`, no major updates by Renovate.

**Scheduling semantics**

| Setting | Default | Effect here |
| --- | --- | --- |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | `0 * * * *` (hourly) for CE | The window of `h3xinfra-apps` gets 9 runs each night. CE has no daily scheduler for `onboarded` repositories. |
| `MEND_RNV_CRON_APP_SYNC` | `0 0,4,8,12,16,20 * * *` | The sync finds a new repository of the App installation within 4 hours. |
| `MEND_RNV_ENQUEUE_JOBS_ON_STARTUP` | `discovered` | A restart enqueues only new repositories. |
| Webhook jobs | – | These events enqueue a job: a new installation, a merged or closed Renovate pull request, and a commit to a Renovate branch. A commit on `main` that changes `renovate.json` or a package file also enqueues a job (Section 6.8). |
| `mendRnvWorkerExecutionTimeout` | 60 minutes | Replaces the 30-minute timeout of Community Cloud. |

The sources do not agree on whether `MEND_RNV_CRON_JOB_SCHEDULER_ALL` includes `disabled` repositories. `configuration-options.md:L176` ("including `disabled` ones") and L325-L326 ("regardless of their repo state") include them. L349-L351 ("Does not run on repos that are `disabled`") exclude them. Section 6.7 gives the conflict. All eight repositories here are enabled. Thus, the conflict does not change this option.

The worker of CE takes one job at a time from the queue. Mend states a limit of 1 server for CE.

Not documented: the time zone of the CE cron schedules. The CE image sets no `TZ` variable. (Inference: UTC, unless `TZ` or `/etc/localtime` sets another zone.) Section 6.7 gives the details.

**License**

The documentation gives an unregistered license key for "up to 10 repositories". The organization has 8 repositories with Renovate. A free key for "an unrestricted number of repositories" needs a registration form on the Mend website (Section 6.1). CE uses a EULA of Mend, not `AGPL-3.0-only`.

**Observability**

- `mendRnvPrometheusMetricsEnabled` renders `MEND_RNV_PROMETHEUS_METRICS_ENABLED`. The documentation names the variable `MEND_RNV_API_ENABLE_PROMETHEUS_METRICS` and says it was "renamed from `MEND_RNV_PROMETHEUS_METRICS_ENABLED`". The OpenAPI files call the new name "backward compatible" with the old name (`openapi-community.yaml:L50`). Section 6.11 gives the details.
- The server gives five queue and wait metrics, for example `mend_renovate_queue_size` (Section 6.11).
- The chart has no ServiceMonitor. The AppProject `h3xinfra-apps` does not allow one. (Inference.) Layer `22-monitoring` then owns the scrape.

**Risks**

- The option adds the first inbound GitHub webhook path to the cluster.
- It adds a database with no backup until layer 30 covers it.
- The software is proprietary. `running.md` states a release every 2 weeks. The Mend overview gives no fixed cadence (Section 9.3, item 11).
- The CE release fixes the Renovate CLI version (44.249.1 in 15.12.0). The owner cannot update the CLI apart from the CE image.
- One replica with `Recreate` stops the queue during each restart.

Sources: renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml; renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml; renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L1-5,L17-22,L137-147,L165-166,L186,L224-229,L252-253,L276-290,L300-307,L348-358,L366-385,L405; renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L14-21,L49; renovate-ce-ee/helm-charts/mend-renovate-ce/templates/secret.yaml:L18; renovate-ce-ee/helm-charts/mend-renovate-ce/templates/pvc.yaml:L1; renovate-ce-ee/helm-charts/mend-renovate-ce/templates/ingress.yaml:L1; `helm template` render output in `spec/data/10-environment/helm/ce-render.yaml` (Helm v4.3.1, rendered again 2026-11-28); renovate-ce-ee/docs/overview.md:L16-34,L45-62; renovate-ce-ee/docs/setup-for-github.md:L38-44,L78-116; renovate-ce-ee/docs/configuration-options.md:L43-57,L154-156,L176,L193-211,L296-355,L358-387,L511; renovate-ce-ee/docs/openapi-community.yaml:L50; renovate-ce-ee/docs/overview.md:L99; renovate-ce-ee/docs/configure-postgres-db.md:L5-13; renovate-ce-ee/docs/prometheus-metrics.md; `renovate/docs/usage/getting-started/running.md:L89-104`; `gh release view 15.12.0 -R mend/renovate-ce-ee`; https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted (accessed 2026-11-28); h3xinfra-private@5a96c0a:terraform/layers/32-gitops/README.md:L51,L366,L398,L405-407; h3xinfra-private@5a96c0a:EXPOSURE_MATRIX.md:L32; h3xinfra-private:terraform/layers/20-openwebui/main.tf:L50-72; h3xinfra-private:terraform/layers/30-postgres-backup/README.md:L1-12; h3xinfra-private@5a96c0a:renovate.json:L111 (CNPG rule); owner's records.

## 10.9 Option D: Mend Renovate EE

This option runs Mend Renovate Enterprise Edition (EE) with the chart `mend-renovate-enterprise-edition` 10.12.0. Delivery, exposure, CNPG and Sealed Secrets follow option C. This subsection gives only the differences. Section 7 specifies EE.

**Components**

| Component | Default | Source |
| --- | --- | --- |
| Server Deployment | `renovateServer.replicas: 1`. The values comment allows only 1 replica with SQLite. The template does not enforce this limit (Section 9.5.5). | `values.yaml:L86-93`; `server-deployment.yaml:L15` |
| Worker Deployment | `renovateWorker.replicas: 1`. `pools` can add one Deployment for each pool, for example an amd64 pool and an arm64 pool. | `values.yaml:L428-475`, L540-543 |
| Web UI | `renovateWeb.enabled: false`. It needs a GitHub OAuth client ID, a client secret and the callback path `/oauth/github/callback`. | `values.yaml:L688-720`; `setup-for-github.md:L48-57` |
| Security context | `runAsNonRoot: true`, `RuntimeDefault`, `runAsUser: 12021`, drop `ALL` | `values.yaml:L342-354` |

A local `helm template` with `existingSecret` values and PostgreSQL rendered four objects: a ConfigMap, the server Service, the server Deployment and the worker Deployment.

**Secrets**

EE needs the secrets of option C and also these secrets:

- `MEND_RNV_SERVER_API_SECRET`. The worker uses it to reach the server. The chart default is `abc123`. Replace it.
- `MEND_RNV_MC_TOKEN` for Merge Confidence Workflows. `configuration-options.md` gives the default `off`. The example env file gives `auto` (Section 9.3, item 5).
- The GitHub OAuth client secret, if the web UI is on.
- An EE license key from Mend.

**Network exposure and storage**

- The webhook path is the same as in option C.
- The worker reaches the server inside the cluster through `MEND_RNV_SERVER_HOSTNAME`.
- (Inference.) A web UI needs a second route. Keep it on the LAN, or put it behind a Gateway gate.
- More than one server needs PostgreSQL. One server becomes the primary server and runs the cron jobs.

**Images**

All EE images are multi-arch. But the chart defaults pin the amd64 manifests (10.5). For an arm64 pool, set the index digests.

**Scheduling semantics**

| Scheduler | Default | Repository states |
| --- | --- | --- |
| `MEND_RNV_CRON_JOB_SCHEDULER_HOT` | `0 * * * *` (hourly) | `new`, `activated` |
| `MEND_RNV_CRON_JOB_SCHEDULER_COLD` | `10 0 * * *` (daily) | `onboarded`, `onboarding`, `failed` |
| `MEND_RNV_CRON_JOB_SCHEDULER_CAPPED` | `20 0 * * 0` (weekly) | `resource-limit`, `timeout` |
| `MEND_RNV_CRON_JOB_SCHEDULER_ALL` | `30 0 1 * *` (monthly) | all enabled repositories |

The EE defaults hold an `onboarded` repository to one run a day. This is the same behavior as rows 1 to 3 of 10.3. To prevent it, set `MEND_RNV_CRON_JOB_SCHEDULER_COLD` to an hourly schedule. Section 7.4 gives the EE scheduler and the job priorities.

**Cost**

The self-hosted documentation states: "For an Enterprise license key, contact Mend". The Mend page https://www.mend.io/pricing/ shows "Mend Renovate Enterprise" with the price "Up to $250 per dev/ per year". The saved page HTML of 2026-11-28 contains this text verbatim. The price unit is the "Contributing Developer". The page does not tell if the price is for Enterprise Cloud or for self-hosted EE (Section 8.14). Mend also offers helpdesk support, Merge Confidence Workflows and unlimited servers for EE.

**Risks**

- EE has all risks of option C.
- It adds a paid license. The only public price is the figure on the Mend price page, and its scope is not clear.
- It adds a second workload type (workers) and an optional web UI.
- The features of EE (HA servers, worker queues, Merge Confidence) are for scale. The organization has 8 repositories and one owner.

Sources: renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml; renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L4-17,L86-93,L141,L212-224,L342-354,L428-475,L540-543,L688-720; renovate-ce-ee/helm-charts/mend-renovate-ee/templates/server-deployment.yaml:L15; renovate-ce-ee/examples/env/renovate-server-config.env:L46; `helm template` render output in `spec/data/10-environment/helm/ee-render.yaml` (rendered again 2026-11-28); renovate-ce-ee/docs/configuration-options.md:L45-57,L313-355,L516-541; renovate-ce-ee/docs/high-server-availability.md:L1-40; renovate-ce-ee/docs/worker-queues.md:L1-40; renovate-ce-ee/docs/setup-for-github.md:L48-57,L90; https://docs.mend.io/renovate/latest/mend-renovate-enterprise-self-hosted and https://www.mend.io/pricing/ (page HTML saved at spec/data/07-ee/web-verify/pricing.html, accessed 2026-11-28).

## 10.10 Decision table and recommendation

The table compares the current service with the four options. "Cloud" is Mend Renovate Community Cloud.

| Criterion | Cloud (now) | A: Actions on ARC | B: CronJob | C: Mend CE | D: Mend EE |
| --- | --- | --- | --- | --- | --- |
| Cost | Free | Free (AGPL). Cluster compute. | Free (AGPL). Cluster compute. | Free: a registered key, or the unregistered key for "up to 10 repositories" | Paid. Mend price page: "Up to $250 per dev/ per year" for "Mend Renovate Enterprise". Cloud or self-hosted: not stated (Section 8.14). |
| Run frequency control | None. Daily or 4-hourly by state. | Own cron, 5 minutes or more. GitHub can delay it. | Own cron | Hourly default, can change. Webhook jobs. | Four schedulers. Daily default for `onboarded`. |
| Response to merges and checkboxes | Webhook | Next scheduled run | Next scheduled run | Webhook | Webhook |
| Secret control | Mend portal | GitHub Actions secrets | Cluster Secret | Cluster Secret (SealedSecret) | Cluster Secret (SealedSecret) |
| Renovate version | Set by Mend; lag up to a week | `RENOVATE_VERSION` | `RENOVATE_VERSION` | Set by the CE release (44.249.1) | Set by the EE release (44.249.1) |
| Maintenance load | None | 1 workflow, 1 GitHub App | Layer, token step, policy, alerts | Chart, CNPG, route, App, backups | Option C, workers, license |
| Inbound exposure | None | None | None | Public `/webhook` | Public `/webhook`; web UI route |
| Isolation of dependency code | Mend runners | Kata microVM | runc pod; Kata only outside GitOps | runc pod | runc pods |
| Failure blast radius | A Mend fault or a lost portal secret stops runs | A cluster or runner fault stops runs; fallback to GitHub-hosted | A cluster fault stops runs | Cluster, database and route faults stop runs | Same as C |
| Observability | Mend portal only | GitHub Actions job logs | Loki keeps the pod logs | Pod logs, Prometheus queue metrics | C and web UI |

**Recommendation**

This section recommends that the owner keep Mend Renovate Cloud now, with these conditions:

1. `h3xinfra-apps` becomes `activated` after the merges of 2026-11-28. A patch pull request in the media allowlist then automerges inside the 21:00 to 05:59 window.
2. No `renovate.json` references a portal secret. On 2026-11-28, none does.
3. The owner checks for the issue "Action Required: Fix Renovate Configuration" in each repository. Renovate opens it when a configuration error stops the runs.

Move to option A if one of these events occurs:

- The window still gets no run after the repository is `activated`.
- The portal loses a secret or a host rule again.
- The owner needs a fixed Renovate version, or Loki must keep the job logs.

Option A is the best self-hosted option here, for these reasons:

- The runners, their egress policy and their Kata isolation already exist.
- CI already runs the Renovate CLI with the pinned `RENOVATE_VERSION` on these runners.
- It adds no inbound path and no database.
- It keeps the secrets in GitHub Actions. The admission policy keeps them out of Kubernetes.

The conditions of option A are R1 to R10 of 10.4 and the changes of 10.6. The most important ones are the new GitHub App, the actor check in three `auto-release.yml` files and the `ghcr.io` host rule in the global configuration.

Option B gives no benefit over option A. It runs dependency code on runc, and it needs a new token component.

Option C fits only if the owner needs a fast response to merges, rebases and checkboxes. Its webhook jobs give that response (Section 6.8). The owner must then accept a public `/webhook` route, a new database and a proprietary image.

Option D does not fit. It adds a paid license. Its default schedules repeat the daily run of `onboarded` repositories. Its scale features exceed the needs of 8 repositories.

Sources: 10.1 to 10.9 of this section; renovate/docs/usage/mend-hosted/overview.md:L38; `renovate/docs/usage/getting-started/running.md:L89-104`; renovate-ce-ee/docs/configuration-options.md:L43-57,L313-355; https://www.mend.io/pricing/ (saved page, accessed 2026-11-28); owner's records.

---

[Contents](README.md) | Previous: [Section 9](09-edition-comparison.md) | Next: [Appendix A](appendix-a-options.md)
