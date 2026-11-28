# 1. Overview

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Next: [Section 2](02-core-engine.md)

This section tells what the document specifies, which sources it uses and how to read it. It also gives the products, the key findings and the terms.

## 1.1 Purpose and scope

This document is a technical specification of the Renovate product family. It specifies these four products:

- **Renovate OSS CLI.** The open source Renovate CLI of the project `renovatebot/renovate`.
- **Mend Renovate Community Edition (CE).** The free, self-hosted, single-container product of Mend.
- **Mend Renovate Enterprise Edition (EE).** The commercial, self-hosted product of Mend. It has separate server, worker and Web UI containers.
- **Mend Renovate Cloud.** The Renovate service that Mend hosts. It has the plans Community Cloud, Community (OSS) Cloud and Enterprise Cloud.

Section 10 applies the specification to the GitHub organization `coderpunch`.

The document uses these sources:

- The code and the documentation of the Renovate OSS clone.
- The public repository `mend/renovate-ce-ee`. It has the Mend documentation, the examples, the Helm charts, the OpenAPI files and the GraphQL schemas.
- The GitHub releases of both repositories and the image metadata in the registries.
- Public web pages of Renovate, Mend and GitHub.
- For Section 10 only: the files of the `coderpunch` repositories and the owner's records.

The document does not specify these items:

- The code of the Mend server, worker and Web UI. This software is proprietary, and the public repository does not contain it. Sections 6 to 8 give only the behavior that the public sources state.
- Prices and contract terms other than those on public pages. Section 9.3, item 14, gives the only public price.
- Legal advice. Section 9.8 reports what the license texts and the pages say.
- Mend Remediate and "Forking Renovate". Section 9.1 names them only where they touch the four products.
- Live tests. The research did not run code from the clones. Some chart facts come from `helm template` output (Sections 6.17, 7.17 and 9.5.5).

Sources: Section 2.1, Section 6 (introduction), Section 7 (introduction), Section 8.1, Section 9.1, Section 9.8, Section 10 (introduction), renovate/package.json:L140, renovate-ce-ee/LICENSE:L1, renovate-ce-ee/README.md:L15-L20, spec/summaries.md.

## 1.2 Source snapshots and evidence rules

**Snapshots.** All facts refer to these source states:

| Source | Snapshot | Notes |
| --- | --- | --- |
| Renovate OSS code and documentation | `renovatebot/renovate`, branch `main`, commit `317eb0752dd7` (2026-11-28 02:21Z) | One commit after the tag `45.3.2`. GitHub published `45.3.2` on 2026-11-27 at 17:44Z. `package.json` has the placeholder version `0.0.0-semantic-release`. |
| Renovate configuration schema | `renovate-schema.json` with `x-renovate-version` `45.3.2` from https://docs.renovatebot.com/renovate-schema.json, saved as `spec/data/renovate-schema.json` | `tools/generate-schema.ts` generates the file. `.gitignore` excludes it. Thus, the clone does not contain it. |
| Mend public repository | `mend/renovate-ce-ee`, commit `e0b0aba1cf7c` (2026-11-19 12:34Z) | Documentation, examples, Helm charts and OpenAPI files. It does not contain the server software. |
| Mend server release | `15.12.0`, published 2026-11-18T13:38:47Z | CE and EE share this version. It contains Renovate CLI `44.249.1`. |
| Mend Helm charts | `mend-renovate-ce` `15.12.0` and `mend-renovate-enterprise-edition` `10.12.0` | Both charts have `appVersion` `15.12.0`. The EE chart is in the directory `helm-charts/mend-renovate-ee`. |
| Images | Registry API reads on 2026-11-28 | Manifests and configuration JSON only, no layers. The same method read the tag lists of the OCI chart copies in `ghcr.io/mend/charts` (Section 9.9.2). |
| Web pages | Accessed 2026-11-28 | `docs.renovatebot.com`, `docs.mend.io`, `www.mend.io` and GitHub pages. |
| GitHub data | Read-only `gh` GET calls on 2026-11-28 | Release lists, release notes and `gh api /apps/renovate`. |
| `coderpunch` repositories | `h3xinfra-private` `main` at `5a96c0a` through the GitHub API, and the commits that Section 10 names | The local checkout was at `b20961b` (pull request #562). |

NOTE: The OSS clone is shallow. Thus, the verification could not confirm "one commit after `45.3.2`" in the clone. Section 2.1 cites a read-only GitHub compare call for this fact.

Appendix A compares the options of the clone with the published schema. The defaults, types and descriptions of all 266 repository options agree. The 113 global-only options are the same set as the `not.anyOf` list of the schema.

**Format of the "Sources:" lines.** Each numbered subsection ends with one "Sources:" line. The line uses these forms:

| Form | Meaning |
| --- | --- |
| `renovate/<path>` | A file of the Renovate OSS clone. |
| `renovate-ce-ee/<path>` | A file of the Mend clone. |
| `:L<n>` or `:L<n>-L<m>` after a path | Line numbers in that file, for key code facts. |
| URL and "(accessed 2026-11-28)" | A web page that the research read on that date. |
| "WebFetch summary" | Only a model summary could read the page. No verbatim check covers the fact. |
| `gh ...` or "registry API" | A read-only GitHub call or registry call, with its date. |
| `spec/tools/<label>/`, `spec/data/<slug>/` | A script of this research and its saved output. The `spec/` directory is in `evidence/2026-11-28-renovate-specification/` of the `h3xinfra-private` checkout. Git ignores `evidence/`, so the directory is only on the local disk. |
| `h3xinfra-private@5a96c0a:<path>`, `coderpunch/<repository>@<commit>:<path>` | A `coderpunch` file at a given commit. |
| "owner's records" | A fact from the notes or the brief of the owner. No file shows it. |
| "Section N.M" | Another part of this document. |

**Marks in the text:**

- "(Inference.)" marks a conclusion that no source states directly. The text gives the facts that lead to it. Some sentences use the form "(Inference: ...)".
- "Not documented." means that the sources do not give the fact.
- If two sources do not agree, the text gives both, with line numbers. Section 9.3 lists the conflicts that the comparison found.
- If the documentation and the OSS code do not agree, the text specifies the behavior of the code at the snapshot commit. It records the documentation text as a conflict (for example Sections 3.5 and 4.7).

**Verification.** A research step wrote each section. Then a separate verification step checked each section against the sources, with its own scripts in `spec/tools/verify-<label>/`. Each fix changed the section text. `spec/summaries.md` lists each fix and each open doubt.

| Verification run | Key claims checked | Key claims confirmed | Fixes | Extra facts checked |
| --- | --- | --- | --- | --- |
| Section 2 | 40 | 39 | 18 | 110 |
| Section 3 and Appendix A | 38 | 38 | 23 | 49 |
| Section 4 and Appendix B | 36 | 35 | 23 | 110 |
| Section 5 | 40 | 38 | 28 | 72 |
| Section 6 and Appendix C | 35 | 35 | 18 | 62 |
| Section 7 | 36 | 36 | 16 | 58 |
| Section 8 | 37 | 35 | 22 | 60 |
| Section 9 | 35 | 33 | 19 | 115 |
| Section 10 | 34 | 32 | 27 | 62 |
| **Total** | **331** | **321** | **194** | **698** |

A second verification step checked the subsections that a later step added, and the late changes of the final review. It checked each factual statement, not a list of key claims.

| Second verification run | Statements checked | Confirmed | Fixed | Removed |
| --- | --- | --- | --- | --- |
| Subsections 2.26 and 2.27 | 205 | 187 | 18 | 0 |
| Subsections 3.17, 3.18 and the addition to 3.13.2 | 140 | 130 | 10 | 0 |
| Subsection 4.13, first part (to Java) and Table B.3-2 | 228 | 203 | 25 | 0 |
| Subsection 4.13, second part (JavaScript to Rust) and 4.12 | 196 | 175 | 21 | 0 |
| Subsections 4.14 and 5.16 | 410 | 386 | 24 | 0 |
| Subsections 6.7, 6.21, 7.4, 7.8, 7.20, 9.9.2, C.14 and the findings of 1.4 | 295 | 281 | 14 | 0 |
| **Total** | **1474** | **1362** | **112** | **0** |

These limits apply to the verification:

- The second verification step covers Subsections 2.26, 2.27, 3.17, 3.18, 4.13, 4.14 and 5.16. Its records are in `spec/verify2.json`.
- No verbatim check covers the facts from `www.mend.io` pages that only WebFetch could read (Section 9.2.6). The price text is verbatim in a saved page (Section 9.3, item 14).
- Some facts come only from the owner's records, for example the observed job times of Mend Renovate Cloud (Section 10.3).
- The verification of Section 7 and a final pass over all files checked the Mermaid diagrams by eye only. No Mermaid parser ran.

Sources: spec/summaries.md ("Verification results"), spec/verify.json, Section 2.1, Section 3 (introduction), Section 4.7, Section 5 (introduction), Section 5.16.1, Section 6.1, Section 7.1, Section 9.2.6, Section 9.5.1, Section 10 (introduction), Appendix A.1, renovate/package.json:L4, renovate/.gitignore:L18, renovate/tools/generate-schema.ts, renovate-ce-ee/helm-charts/mend-renovate-ce/Chart.yaml:L2-L4, renovate-ce-ee/helm-charts/mend-renovate-ee/Chart.yaml:L2-L4, `git log -1` of both clones (read 2026-11-28), `gh release view 15.12.0 -R mend/renovate-ce-ee` (accessed 2026-11-28), https://docs.renovatebot.com/renovate-schema.json (accessed 2026-11-28).

## 1.3 The product family

The table names the products as the sources name them. Section 9.1 lists the other names in the sources.

| Product | Who runs it | License and cost | Platforms | Core architecture | Specified in |
| --- | --- | --- | --- | --- | --- |
| Renovate OSS CLI | You, as the self-hosted administrator | `AGPL-3.0-only`. Free. | Azure DevOps, AWS CodeCommit, Bitbucket Cloud, Bitbucket Server, Forgejo, Gerrit (experimental), Gitea, GitHub, GitLab. The code also has `scm-manager` and `local`. The code marks `codecommit`, `gerrit`, `local` and `scm-manager` as experimental. | One process. It works through its repositories and then exits. An external scheduler starts it. | Sections 2 to 5, Appendices A and B |
| Mend Renovate Community Edition (CE) | You | Proprietary, under the Mend Terms of Service (EULA). Free license key. | GitHub.com, GitHub Enterprise Server, GitLab Cloud, GitLab Enterprise Edition, Bitbucket Data Center | One container that is server and worker. Job queue in SQLite or PostgreSQL. One job at a time. | Section 6, Appendix C |
| Mend Renovate Enterprise Edition (EE) | You | Proprietary, under the same terms. Paid Enterprise license key. | Same as CE | Server containers, worker containers and an optional Web UI container. PostgreSQL for more than one server. | Section 7, Appendix C |
| Mend Renovate Community Cloud | Mend | Free. No license key. | GitHub, GitLab, Bitbucket Cloud, Azure DevOps. The sources do not agree (Section 8.2). | Mend-hosted job queue and job runners with the Renovate CLI. 1 job at a time for each organization. | Section 8 |
| Mend Renovate Community (OSS) Cloud | Mend | Free. Projects with an OSI-approved license can request it. Mend decides. | Same as Community Cloud | Same service, with more resources. 2 jobs at a time for each organization. | Section 8.7 |
| Mend Renovate Enterprise Cloud | Mend | Paid. Contact `sales@mend.io`. | Same as Community Cloud | Same service. 16 jobs at a time for each organization. | Section 8.7 |

The diagram shows how the products relate. Each Mend product runs the Renovate OSS CLI as its update engine.

```mermaid
flowchart LR
  OSS["Renovate OSS CLI"]
  subgraph CEBOX["Mend Renovate CE (self-hosted)"]
    CEC["One container:<br/>server, worker, job queue"]
  end
  subgraph EEBOX["Mend Renovate EE (self-hosted)"]
    EES["Server containers"]
    EEW["Worker containers"]
    EEDB[("PostgreSQL")]
  end
  subgraph CLOUD["Mend Renovate Cloud (Mend-hosted)"]
    RUN["Job queue and job runners"]
  end
  OSS -->|"bundled CLI"| CEC
  OSS -->|"bundled CLI"| EEW
  OSS -->|"CLI in each job"| RUN
  EEW -->|"get jobs"| EES
  EES --- EEDB
```

Sources: Section 5.1, Section 6.1, Section 6.2, Section 7.1, Section 7.2, Section 7.6, Section 8.1, Section 8.2, Section 8.7, Section 9.1, Section 9.2 (rows 1 to 8, 14 and 16), Appendix B.2, renovate/package.json:L140, renovate/docs/usage/index.md:L66-L78, renovate/lib/modules/platform/codecommit/index.ts:L48, renovate/lib/modules/platform/gerrit/index.ts:L59, renovate/lib/modules/platform/local/index.ts:L11, renovate/lib/modules/platform/scm-manager/index.ts:L49, renovate-ce-ee/LICENSE:L1, renovate-ce-ee/README.md:L17, renovate/docs/usage/getting-started/running.md:L89-L107, renovate/docs/usage/mend-hosted/overview.md:L36-L74.

## 1.4 Key findings

These findings come from the other sections. The pointer after each finding gives the section that specifies it.

**Engine and configuration (OSS CLI and all Mend products):**

1. Without `timezone`, the OSS code uses the local time zone of the process for schedules, not the documented UTC. The official image sets no `TZ` variable (Section 2.18).
2. `prHourlyLimit` can also stop the creation of a new branch, before Renovate creates a pull request. Vulnerability alerts skip this limit (Section 2.19).
3. With the default `timestamp-required`, a version without a release timestamp fails `minimumReleaseAge`. With `timestamp-optional`, it passes (Section 2.14).
4. The `docker` datasource gets release timestamps only from Docker Hub. Thus, with `timestamp-optional`, the age gate of `coderpunch` does not hold `lscr.io` tags in any edition (Section 10.3, row 6).
5. The documentation says that a global-only option in inherited configuration "will result in an error". The code logs a warning and removes the option (Section 3.5).
6. A `{{ secrets.NAME }}` template with an unknown name or an empty value gives a `config-validation` error, and the repository run stops. By default, Renovate opens the issue "Action Required: Fix Renovate Configuration" (Sections 3.13.1 and 8.9).

**Security of the OSS CLI:**

7. `private-packages.md` calls the GitHub Packages host rules automatic, but the code adds them only with the experimental `RENOVATE_X_GITHUB_HOST_RULES`. The GitHub platform README says that this feature does not work correctly with GitHub App tokens (Section 5.3).
8. The documentation states that administrator secrets are available for templates in repository configuration. (Inference.) A repository can put such a secret into its own host rule for a host that it controls (Section 5.14).

**Mend Renovate Cloud:**

9. The repository status selects the job frequency, for example daily for `onboarded`. A repository becomes `activated` only after a merged Renovate pull request (Sections 8.5 and 8.6).
10. The `schedule` and `automergeSchedule` options start no job. If no job falls inside the window, nothing merges, as in `h3xinfra-apps` (Sections 8.6 and 10.3).
11. For `activated` repositories, the sources give "4-hourly", "Hourly" and "roughly every three hours". The owner observed a job about every 4 hours (Sections 8.6 and 10.3).
12. Community Cloud gives 1 job at a time for each organization, a 30-minute timeout, 1 vCPU, 15GB disk and 3GB memory. One Mend page gives 2GB (Section 8.7).
13. Since release 25.5.2 (15-June-2025), the service does not read `encrypted` objects. A job on such a repository stops, and an issue tells you to move the secrets to the Developer Portal (Section 8.12).
14. The GitHub API shows the permissions `members:read` and `packages:read` for the Mend GitHub App `renovate`. The documentation table does not list them (Section 8.3).
15. The Developer Portal keeps the job logs of the most recent 2 weeks. The maintainers change the hosted CLI version by hand, so it can lag a few hours to a week behind OSS (Section 8.4).

**Mend CE and EE:**

16. The CE chart `mend-renovate-ce` is `15.12.0`, the same as the server. The EE chart `mend-renovate-enterprise-edition` is `10.12.0`, with `appVersion` `15.12.0` (Section 9.5.1).
17. Server `15.12.0` contains CLI `44.249.1`. On 2026-11-28, the newest OSS CLI is `45.3.2`, and the CI of `coderpunch` validates with `44.261.1` (Sections 9.9.4 and 10.5).
18. CE runs one job at a time. Its only scheduler adds a job for each repository every hour by default, but `disabled` repositories are a source conflict (Sections 6.2 and 6.7).
19. EE has four schedulers. HOT runs `new` and `activated` repositories hourly, but COLD runs `onboarded` repositories only one time each day, at `10 0 * * *` (Section 7.4).
20. The EE chart pins the amd64 platform digests, not the index digests. (Inference.) On arm64 nodes, the default EE pods get an amd64 image (Sections 7.1 and 9.5.5).
21. The EE chart sets the public API secret `abc123` by default. If you set `renovateServer.replicas: 2`, the chart renders it also without PostgreSQL, but SQLite allows only one server (Sections 7.6, 9.5.4 and 9.5.5).
22. In both charts, an unquoted `y` renders `"true"`, and a boolean `false` renders no variable. The charts set `MEND_RENOVATE_FORKS_PROCESSING`, but the documentation names `MEND_RNV_FORK_PROCESSING` (Sections 6.17, 7.17 and 9.3).
23. `GET /metrics` needs no authentication. The EE-only Web UI needs an Enterprise license key, and the EE chart Ingress routes only to the server Service (Sections 6.11 and 7.9).

**`coderpunch` environment:**

24. Each self-hosted option needs a new GitHub App with a different bot login. Three `auto-release.yml` workflows check `github.actor == 'renovate[bot]'` and must change (Section 10.4).
25. Section 10.10 recommends Mend Renovate Cloud now, with conditions. If a trigger event occurs, it recommends option A: the OSS CLI through `renovatebot/github-action` on the Kata ARC runners (Section 10.10).

Sources: Section 2.14, Section 2.18, Section 2.19, Section 3.5, Section 3.13.1, Section 5.3, Section 5.14, Section 6.2, Section 6.7, Section 6.11, Section 6.17, Section 7.1, Section 7.4, Section 7.6, Section 7.9, Section 7.17, Section 8.3 to Section 8.7, Section 8.9, Section 8.12, Section 9.3, Section 9.5, Section 9.9.4, Section 10.3, Section 10.4, Section 10.5, Section 10.10.

## 1.5 How to read this document

**Parts of the document:**

| Part | Content |
| --- | --- |
| [Section 1](01-overview.md) | Scope, sources, products, key findings, paths for each reader goal, and terms. |
| [Section 2](02-core-engine.md) | The run lifecycle of the OSS CLI: global worker, repository worker, onboarding, lookup, branches, pull requests, automerge and results. |
| [Section 3](03-configuration-model.md) | The configuration model: sources and precedence, validation, migration, presets, `packageRules`, templates and secrets. |
| [Section 4](04-modules.md) | The module interfaces: platforms, managers, custom managers, datasources, versioning, artifact updates and tool installation. |
| [Section 5](05-self-hosted-operation.md) | Self-hosted operation of the OSS CLI: distributions, authentication, host rules, global-only options, caches, HTTP, logs, OpenTelemetry, Merge Confidence, threat model and releases. Subsection 5.16 gives the development, release policy and governance of the project. |
| [Section 6](06-mend-renovate-ce.md) | Mend Renovate CE and the server behavior that CE and EE share. Subsection 6.21 collects the security controls of CE and of the shared server. |
| [Section 7](07-mend-renovate-ee.md) | The additions of Mend Renovate EE: workers, worker queues, high availability, RBAC, Web UI, extra APIs and the EE chart. |
| [Section 8](08-mend-renovate-cloud.md) | Mend Renovate Cloud: plans, permissions, status, schedules, resources and credentials. |
| [Section 9](09-edition-comparison.md) | Comparison matrix, source conflicts, API and Helm differences, licenses, releases and a decision guide. |
| [Section 10](10-coderpunch-environment.md) | Application to the `coderpunch` organization: current state, four self-hosted options and the recommendation. |
| [Appendix A](appendix-a-options.md) | Catalogue of the 501 options (113 global-only, 266 repository, 122 manager). |
| [Appendix B](appendix-b-modules.md) | Catalogue of the modules: 11 platforms, 120 managers and 2 custom managers, 85 datasources, 58 versioning schemes and 48 Containerbase tools. |
| [Appendix C](appendix-c-mend-env-vars.md) | Catalogue of the 149 Mend environment variables and 12 retired names. |

**Paths for each reader goal.** Read the parts in the order that the table gives for your goal:

| Goal | Parts to read, in order |
| --- | --- |
| Operate the OSS CLI | 5.1, 5.2, 5.3, 5.4, 5.5, 3.2, 3.3, 2.3 to 2.7, 5.7, 5.10, 5.14, Appendix A.2 |
| Choose an edition | 1.3, 9.2, 9.3, 9.10, 9.8, 9.9, then 6.20, 7.20 and 8.16 |
| Run CE or EE on Kubernetes | 6.2, 6.4 to 6.7, 6.12, 6.15 to 6.17, 6.21, then 7.2, 7.3, 7.5 to 7.8, 7.17, 9.5, Appendix C |
| Understand a Renovate decision in a repository | 2.8, 2.10, 2.12 to 2.14, 2.16, 2.18, 2.19, 2.21 to 2.23, 3.2, 3.10, 3.11, 4.7, 4.9, Appendix A.3 |
| Follow the `coderpunch` decision | 10.1, 10.3, 8.5, 8.6, 8.9, 10.4, 10.5, 10.6, 10.10 |

Sources: Section 2 to Section 10 (headings and introductions), Section 5.16, Section 6.21, Appendix A.1, Appendix B.1, Appendix B.6, Appendix C (introduction).

## 1.6 Terms

This document uses each term in the table with one meaning only. Section 3.1 defines more configuration terms. Section 7 writes "Server" and "Worker" with a capital letter for the EE components.

| Term | Meaning in this document | Section |
| --- | --- | --- |
| activated | A repository status. One or more Renovate pull requests other than the onboarding pull request are merged. | 2.25, 8.5 |
| App Sync | The cron job of a Mend server that gets the repository list from the platform and writes it to the database. | 6.6, 7.4 |
| branch | A Git branch that Renovate creates for one or more updates, for example `renovate/webpack-1.x`. | 2.1, 2.15 |
| bucket | A group of candidate versions of one dependency. Each bucket gives one update. | 2.13 |
| Dependency Dashboard | An issue that shows the state of all updates. Its checkboxes approve, force or rebase updates. | 2.23 |
| Developer Portal | The web UI of Mend Renovate Cloud at `https://developer.mend.io/`. Mend also calls it "Mend Developer Platform". | 8 |
| global configuration | The self-hosted configuration from a file, an additional file, environment variables and CLI flags. | 3.1 |
| global-only option | An option with `globalOnly: true`. Only the global configuration can set it. The clone has 113. | 3.1, 3.7.2 |
| host rule | One entry of `hostRules`. It gives credentials and request settings for the hosts that `matchHost` and `hostType` select. | 5.4 |
| inherited configuration | A file in an organization repository, by default `org-inherited-config.json` in `{{parentOrg}}/renovate-config`. | 3.1, 3.5 |
| job | The work of the Renovate CLI on one repository in a Mend product. A scheduler, a webhook, an API call or a UI action adds it. | 6.2, 6.8, 7.3, 8.6 |
| job queue | The priority queue of jobs in a Mend product. In CE and EE, it has a maximum of one entry for each repository. | 6.2, 7.4 |
| Merge Confidence | Mend data about updates. It gives the badges Age, Adoption, Passing and Confidence. | 5.12 |
| Merge Confidence Workflows | The Mend feature that lets Renovate act on the confidence level of an update. It needs a Merge Confidence API token. | 5.12, 7.16 |
| onboarding | The process that adds a configuration file to a new repository through a pull request from the branch `renovate/configure`. | 2.10 |
| onboarded | The result of `isOnboarded()` for a repository with a configuration. As a Mend status: the onboarding pull request is merged, but no other Renovate pull request is. | 2.10, 8.5 |
| option | One entry of the `options` array in `lib/config/options/index.ts`, or one manager option. | 3.1 |
| package rule | One object in `packageRules`. Its `match*` keys select updates. Its other keys are actions. | 3.11.1 |
| preset | A configuration object that a string in `extends` names. | 3.1, 3.10 |
| primary server | The EE server that runs the cron jobs. Each server checks the primary role every 30 seconds. | 7.6 |
| pull request | The Renovate term for a change request on all platforms. On Gerrit, it is a Gerrit change. | 4 |
| repository configuration | The configuration file in the repository, for example `renovate.json`. | 3.1, 3.4 |
| repository run | The work of the repository worker on one repository inside a run. | 2.8 |
| repository status | The "Renovate Status" of a repository in a Mend product. The schedulers select repositories by it. | 7.4, 8.5 |
| run | One start of the OSS CLI process. It processes the repositories of its list one after another and then exits. | 2.2, 2.7 |
| scheduler | A cron job of a Mend product that adds jobs for the repositories with given statuses. | 6.7, 7.4, 8.6 |
| secret | A value in the global `secrets` object. The template `{{ secrets.NAME }}` refers to it. On Mend Renovate Cloud, the Developer Portal keeps it. | 3.13.1, 8.9 |
| self-hosted administrator | The person who runs the Renovate process and owns its global configuration. | 5 |
| server | The Mend component that receives webhooks, serves the APIs, keeps the job queue and runs the cron jobs. In CE, one container is server and worker. | 6.2, 7.2 |
| the owner | The person who owns and runs the `coderpunch` infrastructure. | 10 |
| update | One proposed change of one dependency to a new version, digest or value. The lookup gives one update for each bucket. | 2.12, 2.13 |
| update type | The class of an update, for example `major`, `minor`, `patch`, `pin` or `digest`. | 2.13 |
| upgrade | The code name for one update inside a branch, for example in `branchifyUpgrades()` and the template field `upgrades`. The text of this document writes "update". | 2.15, 3.12, 4.5 |
| worker | The Mend component that wraps the Renovate CLI. It takes the job with the highest priority and runs the CLI for that repository. | 6.2, 7.2 |
| worker queue | An EE-only named queue. It sends the jobs of selected organizations or repositories to a dedicated worker pool. The default queue is `main`. | 7.5 |

Sources: Section 2.1, Section 2.2, Section 2.7, Section 2.8, Section 2.10, Section 2.12, Section 2.13, Section 2.15, Section 2.23, Section 2.25, Section 3.1, Section 3.5, Section 3.11.1, Section 3.13.1, Section 4 (introduction), Section 4.5, Section 5 (introduction), Section 5.4, Section 5.12, Section 6.2, Section 6.6, Section 6.7, Section 7.2 to Section 7.6, Section 7.16, Section 8 (introduction), Section 8.5, Section 8.6, Section 8.9, /workspaces/h3xinfra-private/h3xinfra/docs/style/STYLE.md ("The reader and the owner").

---

[Contents](README.md) | Next: [Section 2](02-core-engine.md)
