# 8. Mend-hosted apps (Mend Renovate Cloud)

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 7](07-mend-renovate-ee.md) | Next: [Section 9](09-edition-comparison.md)

This section specifies the Renovate service that Mend hosts. Mend calls the service Mend Renovate Cloud. The Renovate documentation calls it "Mend-hosted apps" or "the Mend Renovate app". Section 2 to Section 5 specify the OSS CLI that the service runs. Section 6 and Section 7 specify the self-hosted Mend editions.

This section uses these terms:

- "Mend Renovate Cloud" is the hosted service on all platforms.
- "The Mend Renovate app" is the GitHub App with the slug `renovate`.
- "Developer Portal" is the web UI at `https://developer.mend.io/`. The Mend documentation also calls it "Mend Developer Platform".
- "Inference" marks a statement that no source states directly.

All web facts in this section have the access date 2026-11-28. The OSS facts come from the `renovate` clone at commit `317eb0752dd7`.

## 8.1 Product names and architecture

Purpose: Mend Renovate Cloud runs the Renovate CLI for repositories on public SCM services. Mend operates the job queue, the job runners, the web UI and the credential store.

The sources use these names:

| Name | Meaning |
| --- | --- |
| Mend Renovate Community Cloud | The free plan. |
| Mend Renovate Community (OSS) Cloud | A free plan with more resources. OSI-licensed projects can request it. |
| Mend Renovate Enterprise Cloud | The paid plan. |
| Developer Portal, Mend Developer Platform | The web UI. The US instance is `developer.mend.io`. The EU instance is `developer-eu.mend.io`. |
| The Mend Renovate app | GitHub App `renovate`, ID `2740`, owner `mend`, created 2017-06-02. |
| Mend Bitbucket Cloud App | The integration that the Developer Portal installs into a Bitbucket Cloud workspace. |
| "Renovate via Remediate" | Renovate inside the Mend Classic Repository Integrations. It is a different product. |

The service has these parts. Section 8.5 and Section 8.6 give the details.

```mermaid
flowchart LR
    SCM["SCM: GitHub, GitLab.com,<br>Bitbucket Cloud, Azure DevOps"] -->|webhooks| DP[Developer Platform]
    UI[Developer Portal UI] -->|run on demand| DP
    S["Job schedulers<br>hourly to monthly"] --> Q[Job Queue]
    DP --> Q
    Q --> R["Job runner:<br>Renovate CLI"]
    R -->|"branches, PRs, issues"| SCM
    R -->|job logs| UI
    R -->|Merge Confidence queries| MC["developer.mend.io/api/mc"]
```

Behavior:

1. A scheduler or a webhook selects a repository.
2. The service adds a job for the repository to the Job Queue.
3. A job runner takes the job and runs Renovate.
4. The job clones the source code into temporary storage. The service does not keep the source code after the job.
5. The job writes its log to the Developer Portal.

The hosted service listens to webhooks. It adds a job when relevant changes occur in a repository. It also adds a job when a user acts on a Renovate pull request or on the Dependency Dashboard issue.

"Renovate via Remediate" is a licensed part of the Mend repository integrations. Its configuration is in the `remediateSettings` object of the `.whitesource` file. This section does not specify Remediate. See Section 7.14.

Sources: renovate/docs/usage/mend-hosted/overview.md:L3-L17, renovate/docs/usage/mend-hosted/job-scheduling.md:L3-L4, renovate/docs/usage/security-and-permissions.md:L201-L209, `gh api /apps/renovate` (accessed 2026-11-28), https://docs.mend.io/renovate/latest/mend-renovate-cloud , https://docs.mend.io/wsk/standalone-renovate-vs-renovate-via-remediate , https://docs.mend.io/integrations/latest/mend-remediate-and-renovate (all accessed 2026-11-28)

## 8.2 Platforms and installation

The hosted service is available for these SCM platforms:

| Platform | Install unit | Repository selection | Account that writes to the SCM |
| --- | --- | --- | --- |
| GitHub (github.com) | User or organization account. The GitHub App `renovate`. | "All repositories" or "Selected repositories". | The GitHub App (Inference). |
| GitLab.com | GitLab group only. | All or selected repositories. The integration has access to all repositories of the group. | The GitLab user who onboards the group. |
| Bitbucket Cloud | Bitbucket workspace. The Mend Bitbucket Cloud App. | All or selected repositories. The integration has access to all repositories of the workspace. | Not documented. |
| Azure DevOps | Azure DevOps organization and its projects. | Organizations and repositories. | The Azure DevOps user who onboards the organization. |

The sources do not agree on the platform list:

- `renovate/docs/usage/mend-hosted/overview.md:L10-L13` lists GitHub, GitLab, Bitbucket Cloud and Azure DevOps. The Mend page `mend-renovate-cloud` lists GitHub, GitLab.com, Bitbucket Cloud and Azure DevOps.
- `renovate/readme.md:L43` lists GitHub.com and Bitbucket Cloud for "Mend Renovate Community (Cloud-Hosted)".
- `renovate/docs/usage/mend-hosted/credentials.md:L5-L7` names the Mend applications on GitHub, Bitbucket and Azure DevOps. It does not name GitLab.
- A WebFetch summary of `https://www.mend.io/renovate/` reports GitHub.com, Bitbucket.org and Azure DevOps for Community Cloud and Enterprise Cloud. This document did not verify the list verbatim.

The table above uses the first list. The Renovate FAQ lists these platforms without the Mend Renovate app: Bitbucket Server, Forgejo, Gitea and SCM-Manager. The sources do not name a hosted integration for other platforms.

GitLab.com details:

- Mend relaunched the Mend Renovate app for GitLab.com in July 2026. The Developer Platform release 26.7.1 (26-July-2026) made it generally available.
- The integration is a GitLab OAuth application with per-installation tokens. The connect flow is the OAuth 2.0 authorization-code flow with PKCE. A GitLab service account cannot do this flow.
- GitLab grants the OAuth scopes at the level of the user who authorizes. Thus, the token has all the access of that user. The group selection does not limit it.
- The Mend installation page lists a paid GitLab account as a prerequisite. It states that Mend does not support free accounts.
- This does not agree with `renovate/docs/usage/gitlab-bot-security.md:L59`. That page states that Mend did not use Project and Group Access Tokens, because they "would have excluded free-plan users from the service".
- Mend plans user installations. The sources give no date.
- Mend recommends a dedicated GitLab user for the integration.
- The service uses the refresh token of the user who onboarded the group. If that user deletes the refresh token, all groups that the user onboarded lose the integration.
- To change the dedicated user, uninstall the groups. Then onboard them again as the new user. The group configuration and the repositories stay.
- Release 26.9.3 (19-October-2026) added scheduled jobs for GitLab.com repositories. The release note says that this processes repositories "outside of push events".

Bitbucket Cloud details:

- The Developer Portal installs the Mend Bitbucket Cloud App for the full workspace.
- Bitbucket applies a rate limit of 1000 calls per hour to each workspace, for all its integrations together.
- Release 25.8.1 (24-August-2025) allows more than one workspace token. The service uses the tokens in rotation.
- Release 26.8.2 (06-September-2026) disabled the "Issues" toggle for Bitbucket Cloud. The cause is the deprecation of the native Bitbucket Cloud issue tracker.
- The Renovate FAQ lists Bitbucket as a platform without the Dependency Dashboard.

Azure DevOps details:

- The Azure DevOps organization must allow "Third party application access via OAuth". The setting is at Organization settings → Policies → Application connection policies.
- Mend recommends sign-in with Microsoft Entra ID. Mend does not support personal Microsoft accounts.
- The user who onboards the organization must have "Delete repository" and "Delete subscriptions" with the value Allow. An explicit Deny, for example from Project Contributors, blocks the organization. The organization then does not appear in the list. No error message shows.

The install procedure on the Developer Portal is:

1. Open `https://developer.mend.io/` and select SIGN IN.
2. Sign in with the OAuth credentials of your SCM.
3. Complete the Mend Registration on the first sign-in.
4. Select "Install more".
5. Follow the platform flow, for example "Go to GitHub" or "Go to Bitbucket".
6. In the Setup Wizard, select "Renovate only".
7. Select "All repositories" or "Only selected repositories".
8. Select the default mode: "Silent mode" or "Interactive mode".

An organization administrator must do the installation.

The repository selection sets these defaults:

| Selection | New repositories | Default mode |
| --- | --- | --- |
| All repositories | The service installs them automatically. | Silent. You can change each repository to Interactive. |
| Only selected repositories | You must install each one manually. | Interactive. |

Release 26.5.2 (14-June-2026) changed the GitHub flow. A change to the repository list of the GitHub App installation does not start the onboarding flow. The new repositories get the settings of the organization.

Regions and addresses:

- The FAQ maps the `us` group of addresses to `developer.mend.io` and the `eu` group to `developer-eu.mend.io`.
- The file `https://mend-resources.mend.io/ip.json` has the key `developer-platform` with 14 `us` addresses, 2 `eu` addresses and 6 `tw` addresses.
- The installation pages for GitHub, GitLab.com and Bitbucket Cloud state that the integration does not support organizations on the Mend EU environment.
- The same pages also state that `developer.mend.io` can connect to a Mend organization in the EU or outside the EU, except for Azure DevOps. The two statements do not agree.
- An Azure DevOps integration for an EU Mend organization must use `developer-eu.mend.io`.
- The Developer Platform does not support organizations hosted in India.
- To change to a different SCM, sign out of the Developer Portal. Then sign in with the other SCM.

Sources: renovate/docs/usage/mend-hosted/overview.md:L8-L13, renovate/readme.md:L43, renovate/docs/usage/mend-hosted/credentials.md:L5-L7, renovate/docs/usage/faq.md:L36-L37, renovate/docs/usage/getting-started/installing-onboarding.md:L22-L53, renovate/docs/usage/gitlab-bot-security.md:L14-L23,L53-L63, renovate/docs/usage/mend-hosted/faq.md:L68-L75, https://docs.mend.io/renovate/latest/mend-renovate-cloud , https://www.mend.io/renovate/ (WebFetch summary only) , https://docs.mend.io/integrations/latest/install-mend-developer-platform-for-gitlab-com , https://docs.mend.io/integrations/latest/install-mend-developer-platform-bitbucket-cloud , https://docs.mend.io/integrations/latest/install-mend-developer-platform-for-github , https://docs.mend.io/integrations/latest/install-mend-developer-platform-azure-devops-repos , https://docs.mend.io/integrations/latest/known-issues-for-mend-developer-platform , https://docs.mend.io/integrations/latest/developer-platform-release-notes , https://mend-resources.mend.io/ip.json (all accessed 2026-11-28)

## 8.3 Permissions

GitHub App `renovate`: the GitHub API returns these permissions. The Renovate documentation gives a table with a purpose for most of them.

| API permission | API access | Documentation table | Purpose in the documentation |
| --- | --- | --- | --- |
| `administration` | `read` | Administration `read` | Read branch protections. Assign teams to pull requests. |
| `checks` | `write` | Checks `read` and `write` | Read and write status checks. |
| `contents` | `write` | Code `read` and `write` | Read repository content. Write branches. |
| `emails` | `read` | email `read` (user permission) | Per-user consent at sign-in to the App dashboard. |
| `issues` | `write` | Issues `read` and `write` | Dependency Dashboard and Config Warning issues. |
| `members` | `read` | Not in the table. | Not documented. |
| `metadata` | `read` | Metadata `read` | Mandatory for all GitHub Apps. |
| `packages` | `read` | Not in the table. | Not documented. |
| `pull_requests` | `write` | Pull Requests `read` and `write` | Create update pull requests. |
| `statuses` | `write` | Commit statuses `read` and `write` | Commit statuses for Renovate pull requests. |
| `vulnerability_alerts` | `read` | Dependabot alerts `read` | Create vulnerability fix pull requests. |
| `workflows` | `write` | Workflows `read` and `write` | Update workflow files. |

The Mend Renovate app subscribes to these webhook events: `issues`, `issue_comment`, `pull_request`, `pull_request_review_comment`, `push` and `repository`.

GitHub limits:

- A public repository gets a token for that repository only. Thus, a public repository cannot extend a preset from a private repository.
- The Mend Renovate app does not run in GitHub Actions. It has no access to GitHub Actions secrets.
- Two helper GitHub Apps can approve automerge pull requests. They are `renovate-approve` (ID `7394`) and `renovate-approve-2` (ID `62175`). Their owner is `renovatebot`. They have `contents: write`, `metadata: read` and `pull_requests: write`. They are only for GitHub.

Azure DevOps: Mend uses two Microsoft Entra ID applications with delegated permissions only.

| Application | Requested when | `developer.mend.io` client ID | `developer-eu.mend.io` client ID | Permissions |
| --- | --- | --- | --- | --- |
| Read application ("Developer Platform", EU: "Developer Platform EU") | First sign-in. | `42db3ecb-f719-4fe5-a472-e8a915b5b79d` | `b610fc84-319f-4575-9fd4-3477f4a619f6` | `User.Read`, `vso.code`, `vso.profile`, `vso.project`, `vso.work` |
| Read/write application ("Developer Platform RW", EU: "Developer Platform EU RW") | First project onboard. | `6f9c7c50-17c8-421c-b775-dda8fba9162b` | `d239f852-ea84-468e-ad8c-372c39d57c71` | `User.Read`, `vso.code_write`, `vso.profile`, `vso.project`, `vso.work_write` |

If the tenant requires administrator consent, a tenant administrator must grant it for both applications.

GitLab.com: the OSS documentation gives `api`, `read_repository` and `write_repository` as examples of GitLab OAuth scopes. It does not list the exact scopes of the Mend integration. Bitbucket Cloud: the sources do not give the scopes of the Mend Bitbucket Cloud App.

Access rules of the Developer Portal:

| Action | Who can do it |
| --- | --- |
| Install the integration and onboard the organization | A user with admin privileges in the organization. |
| See job logs | A user with write access to a repository that has Renovate installed. |
| Add, change or delete secrets | Only administrators of the organization or the repository. |
| Change environment variables | A repository administrator, also on the organization level. |

Sources: renovate/docs/usage/security-and-permissions.md:L31-L54, renovate/docs/usage/getting-started/private-packages.md:L602-L606,L642-L648, renovate/docs/usage/key-concepts/automerge.md:L280-L281, renovate/docs/usage/troubleshooting.md:L21, renovate/docs/usage/mend-hosted/credentials.md:L15,L23, renovate/docs/usage/mend-hosted/faq.md:L45, renovate/docs/usage/gitlab-bot-security.md:L61-L63, `gh api /apps/renovate`, `gh api /apps/renovate-approve`, `gh api /apps/renovate-approve-2`, https://docs.mend.io/integrations/latest/install-mend-developer-platform-azure-devops-repos , https://docs.mend.io/renovate/latest/mend-renovate-cloud (all accessed 2026-11-28)

## 8.4 Developer Portal, job logs and data retention

The Developer Portal has these functions:

- Install, uninstall and list repositories.
- Run Renovate jobs on demand.
- Show the logs of all Renovate jobs.
- Change settings on the organization level or on the repository level.
- Basic Renovate configuration in the "Dependencies" section.

To read the log of a job, do these steps:

1. Sign in to the Developer Portal.
2. Select your organization.
3. Select an installed repository.
4. Select a job in the "Recent jobs" table.
5. Select a log level, for example "Info" or `DEBUG`.

The footer of each Renovate pull request has a link to the job log. The documented footer text is "This PR was generated by Mend Renovate CLI. View the repository job log." The OSS default of `prFooter` is `This PR has been generated by [Mend Renovate CLI](https://github.com/renovatebot/renovate).` (Inference.) The hosted service sets a different `prFooter`.

The log lines "Renovate started" and "Repository started" contain `renovateVersion`. Release 24.12.2 (12-January-2025) added a log download on each job page. Since release 25.2.1 (23-February-2025), the reason column shows a manual trigger for a job from the UI "actions" button.

Renovate version policy:

- The maintainers of the Mend Renovate app update the Renovate version manually.
- They follow no release schedule. They try to update one or more times each week.
- Thus, the hosted service can lag a few hours to a week behind the OSS version.
- The maintainers hold back a major version until they are reasonably certain that it works for most users.
- The OSS maintainers fix bugs in an older major version only in two cases. One case is when the Mend Renovate app must stay on that major version for a short time. The other case is a critical bug when the new major version is blocked.

The sources give these retention facts:

| Data | Retention | Source |
| --- | --- | --- |
| Job logs | The most recent 2 weeks of logs, for each repository. | `troubleshooting.md` |
| Clone of the source code | The hosted service does not keep it after the job. | `security-and-permissions.md` |
| Dependencies and versions of each repository, basic data of Renovate pull requests | The database of the hosted service keeps them. The sources do not give the period. | `security-and-permissions.md` |
| Package use and update success rates | Mend anonymizes and aggregates them for Merge Confidence. The sources do not give the period. | `security-and-permissions.md` |
| Onboarding pull requests that are not merged | The service closes them when they stay open for more than 366 days. | Release 26.1.1 (25-January-2026) |
| Mend audit logs | 90 days. | Mend data retention policy (Note 1) |
| Mend backups | 30 days. | Mend data retention policy (Note 1) |
| Mend account data | While the account is active. | Mend data retention policy (Note 1) |

Note 1: A WebFetch summary of `https://www.mend.io/data-retention-and-archiving-policy/` reports these three values. This document did not verify them verbatim. The same summary reports that the policy text does not name Renovate or the Developer Platform.

Sources: renovate/docs/usage/mend-hosted/overview.md:L19-L32, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L11-L49, renovate/docs/usage/troubleshooting.md:L10-L27, renovate/docs/usage/faq.md:L21-L29, renovate/docs/usage/security-and-permissions.md:L203-L209, renovate/lib/config/options/index.ts:L2981-L2988, https://docs.mend.io/integrations/latest/developer-platform-release-notes , https://docs.mend.io/integrations/latest/install-mend-developer-platform-bitbucket-cloud , https://www.mend.io/data-retention-and-archiving-policy/ (WebFetch summary only) (all accessed 2026-11-28)

## 8.5 Repository status

Each installed repository has a "Renovate Status". The organization page of the Developer Portal shows it. The job schedulers use it to select repositories.

| Renovate Status | Description in the source | Schedule column in the source | Scheduler |
| --- | --- | --- | --- |
| (blank), `new` | Renovate never ran on the repository. | Hourly | Active jobs |
| `onboarding` | The onboarding pull request is not merged. | Daily | Inactive jobs |
| `onboarded` | The onboarding pull request is merged. No Renovate pull request is merged. | Daily | Inactive jobs |
| `activated` | One or more Renovate pull requests are merged. | Hourly | Active jobs |
| `silent` | Renovate runs, but does not deliver pull requests or issues. | Daily | Inactive jobs |
| `failed` | An error occurred in the last job. | Daily | Inactive jobs |
| `timeout` | A timeout occurred in the last job. | Weekly | Blocked |
| `kernel-out-of-memory` | An OOM error occurred in the last job. | Weekly | Blocked |
| `resource-limit` | The last job hit a resource limit. | Weekly | Blocked |
| `unknown` | An unknown error occurred in the last job. | Weekly | Blocked |
| `disabled` | Renovate does not run on the repository. | Monthly | "All repos" |

The sources do not agree on the frequency for active repositories (`new`, `activated`). The status table above (`job-scheduling.md:L28`, L31) gives "Hourly". The scheduler table (`job-scheduling.md:L12`) gives "4-hourly". `known-limitations.md:L26` gives "roughly every three hours". See Section 8.6.

The OSS CLI computes a repository status at the end of each run. The values are `disabled`, `onboarded`, `activated`, `onboarding` and `unknown`. (Inference.) The hosted service uses these values. The values `silent`, `failed`, `timeout`, `kernel-out-of-memory` and `resource-limit` come from the hosted service. The sources do not tell how the service sets them.

The CLI function `processResult` gives the status. Section 2.25 gives the order of its rules and the 18 repository errors that give `disabled`. The CLI sets `repoIsActivated` when a merged pull request has a title other than `Configure Renovate` and `onboardingPrTitle`, and a source branch other than `onboardingBranch`. See Section 2.24.

Two meanings differ:

- The hosted `unknown` means an unknown error in the last job. The CLI `unknown` means a run result that the CLI does not map.
- The CLI maps `config-validation` to `onboarded`. Release 26.9.3 (19-October-2026) shows jobs with configuration validation errors or external host errors as "FAILED" in the UI.

(Inference.) A status changes only at the end of a job. For example, a merge of a Renovate pull request gives `activated` after the next job.

Sources: renovate/docs/usage/mend-hosted/job-scheduling.md:L12, renovate/docs/usage/mend-hosted/job-scheduling.md:L19-L59, renovate/docs/usage/known-limitations.md:L26, renovate/lib/workers/repository/result.ts:L20-L43,L92-L130, renovate/lib/workers/repository/finalize/index.ts:L28-L40, renovate/lib/constants/error-messages.ts:L51-L90, https://docs.mend.io/integrations/latest/developer-platform-release-notes (accessed 2026-11-28)

## 8.6 Job scheduling and triggers

Mend Renovate Cloud has four job schedulers. Each scheduler adds the selected repositories to the Job Queue.

| Job scheduler | Frequency | Renovate statuses |
| --- | --- | --- |
| Active jobs | 4-hourly. Footnote 1: Renovate Enterprise jobs run every hour on GitHub and Azure DevOps. | `new`, `activated` |
| Inactive jobs | Daily | `onboarded`, `onboarding`, `silent`, `failed` |
| Blocked | Weekly | `timeout`, `resource-limit`, `kernel-out-of-memory`, `unknown` |
| "All repos" | Monthly | All installed repositories, also `disabled` |

The table comes from `job-scheduling.md:L10-L17`. The overview page gives a footnote for Enterprise. It states that Bitbucket repositories on Renovate Enterprise run every 4 hours "to avoid hitting rate limits on GitHub APIs". The text names GitHub APIs for a rule about Bitbucket.

```mermaid
flowchart TD
    A[Installed repository] --> B{Renovate Status}
    B -->|"new, activated"| C["Active jobs<br>4-hourly<br>Enterprise on GitHub and Azure DevOps: hourly"]
    B -->|"onboarded, onboarding,<br>silent, failed"| D["Inactive jobs<br>daily"]
    B -->|"timeout, resource-limit,<br>kernel-out-of-memory, unknown"| E["Blocked<br>weekly"]
    B -->|"all, also disabled"| F["All repos<br>monthly"]
    W[Webhook or UI action] --> G
    C --> G[Job Queue]
    D --> G
    E --> G
    F --> G
    G --> H["Job runner<br>max concurrent jobs per organization"]
```

These events also add a job:

- A webhook for a relevant change in the repository.
- An action on a Renovate pull request or on the Dependency Dashboard issue, for example a checkbox.
- A run on demand from the Developer Portal.
- A push to the `renovate/reconfigure` branch. Renovate then checks the configuration and reports a status check. If a pull request from this branch exists, Renovate adds a comment.
- A commit to `org-inherited-config.json` in the `renovate-config` repository. The service then enables `inheritConfig` for the organization. The documentation tells you to wait a minute.

The sources do not agree about the frequency of the active schedule:

| Source | Statement |
| --- | --- |
| `job-scheduling.md:L12`, scheduler table | Active jobs (`new`, `activated`) run 4-hourly. |
| `job-scheduling.md:L17` and L61, footnote 1 | Renovate Enterprise jobs run every hour on GitHub and Azure DevOps. |
| `job-scheduling.md:L28-L38`, status table | (blank) and `activated` have the schedule "Hourly". |
| `overview.md:L66` and L74 | Community and Community (OSS): every 4 hours. Enterprise: hourly, but Bitbucket every 4 hours. |
| `noise-reduction.md:L62` | The queue refreshes hourly for Enterprise and every 4 hours for Community. |
| `known-limitations.md:L26` | The Mend Renovate app checks each active repository "roughly every three hours" if it saw no activity. |

Thus, the frequency for active repositories (`new`, `activated`) is "4-hourly" (L12), "Hourly" (L28, L31) or "roughly every three hours" (`known-limitations.md:L26`). This section does not select one value. In the `coderpunch` organization, the owner observed a run about every 4 hours for `activated` repositories. The owner also observed one run each day, at about 02:30 to 03:30 UTC, for `onboarded` repositories. See Section 10.3.

The repository `schedule` option does not control when a job runs. It only limits what Renovate does in a job. Thus, the documentation tells you to use a schedule window of three or four hours or more.

Without `timezone`, the OSS code uses the local time zone of the process (luxon local). The documentation says that the default is UTC. The official image sets no `TZ` variable. (Inference: in that image, the effective zone is UTC, unless `TZ` or `/etc/localtime` sets another zone.) The hosted documentation does not give the time zone of the job runners. See Section 2.18.

The concurrency limit applies to each organization. Section 8.7 gives the value for each plan. The sources do not tell the order of jobs in the queue.

To onboard a repository again, rename the original `Configure Renovate` pull request. Then remove the Renovate configuration file from the default branch. After these steps, Renovate closes the current Renovate pull requests. If no new onboarding pull request comes within a few hours, create a Discussions post. Staff can then start the job manually.

Sources: renovate/docs/usage/mend-hosted/job-scheduling.md:L6-L38,L40-L61, renovate/docs/usage/mend-hosted/overview.md:L15-L16,L59-L74, renovate/docs/usage/noise-reduction.md:L62,L66, renovate/docs/usage/known-limitations.md:L15-L29, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L95-L97,L113-L128, renovate/docs/usage/getting-started/installing-onboarding.md:L167-L178, renovate/lib/workers/repository/update/branch/schedule.ts, image `Env` of `ghcr.io/renovatebot/renovate` 45.3.2 (Section 2.18), https://docs.renovatebot.com/mend-hosted/job-scheduling/ (accessed 2026-11-28), owner observations on the `coderpunch` organization (Section 10.3)

## 8.7 Resource tiers and plans

The plan of the organization sets the resources, the schedule and the concurrency of the jobs.

| Item | Community Cloud | Community (OSS) Cloud | Enterprise Cloud |
| --- | --- | --- | --- |
| Concurrent jobs per organization | 1 | 2 | 16 |
| Job schedule (active repositories) | Every 4 hours | Every 4 hours | Hourly (Bitbucket: every 4 hours). See Section 8.6. |
| Job runner CPUs | 1 vCPU | 1 vCPU | 2 vCPU |
| Job runner memory | 3GB | 6GB | 8GB |
| Job runner disk space | 15GB | 25GB | 40GB |
| Job timeout | 30 minutes | 60 minutes | 60 minutes |
| Merge Confidence Workflows | Not included | Included | Included |
| Mend.io Helpdesk Support | Not included | Not included | Included |

The sources do not agree on the memory of a Community Cloud job runner:

- `renovate/docs/usage/mend-hosted/overview.md:L68` and the Mend page `https://docs.mend.io/renovate/latest/mend-renovate-cloud-resource-tiers` give 3GB. The table above uses this value.
- The Mend page `https://docs.mend.io/renovate/latest/mend-renovate-cloud` ("Mend Renovate Enterprise Cloud") gives 2GB.

The second page also has no Community (OSS) column. It gives "1 CPU" for Community Cloud and "2 CPU" for Enterprise Cloud. Its other values are the same as the table above.

Results at the limits:

- A job over the timeout gets the status `timeout`.
- A job that the kernel stops for lack of memory gets the status `kernel-out-of-memory`.
- A job over another resource limit gets the status `resource-limit`.
- These statuses move the repository to the weekly "Blocked" scheduler.
- (Inference.) The next successful job moves the repository back.

The FAQ tells how to fix regular `timeout` or `kernel-out-of-memory` results for `pnpm` or `yarn`:

1. Set `toolSettings.nodeMaxMemory` in the repository configuration.
2. Use a value between 1.5GB and 2.5GB as a start. Change it for your repository.

The hosted service sets no maximum for `nodeMaxMemory`. The memory of the plan is the upper limit. Mend can raise the memory limit of a repository at its discretion.

To request the Community (OSS) plan, do these steps:

1. Make sure that the project has a license that the Open Source Initiative approved.
2. Create a "Mend Hosted Request" in the Renovate GitHub Discussions.
3. Name the organization that needs more resources.

Mend decides about each request. The announcement of 2025-01-14 (discussion #33617) names memory, disk space and timeouts as resources that Mend can increase.

Sources: renovate/docs/usage/mend-hosted/overview.md:L34-L74, renovate/docs/usage/mend-hosted/faq.md:L3-L14, renovate/docs/usage/mend-hosted/job-scheduling.md:L34-L37, https://docs.mend.io/renovate/latest/mend-renovate-cloud-resource-tiers , https://docs.mend.io/renovate/latest/mend-renovate-cloud , https://github.com/renovatebot/renovate/discussions/33617 (all accessed 2026-11-28)

## 8.8 Global configuration that the hosted service sets

The page `hosted-apps-config.md` states that it "covers all non-default Renovate behavior" of the hosted service. The table compares each documented value with the OSS default in `lib/config/options/index.ts`.

| Option or behavior | OSS default | Hosted value | Condition |
| --- | --- | --- | --- |
| `dryRun` | `null` | `lookup` ("Silent" mode) | "All repositories" install. Note 1. |
| `mode` | `full` | Not documented. | Note 2. |
| `onboardingNoDeps` | `auto` | `enabled` | "Selected repositories" install. |
| `forkProcessing` | `auto` | `disabled` | "All repositories" install. |
| `forkProcessing` | `auto` | `enabled` | "Selected repositories" install. |
| `inheritConfig` | `false` | `true` for the organization | After the service detects a commit to the inherited configuration file. Note 3. |
| `inheritConfigRepoName` | `{{parentOrg}}/renovate-config` | A repository `renovate-config` in the same organization | Always. |
| `inheritConfigFileName` | `org-inherited-config.json` | `org-inherited-config.json` | Always. |
| `extends` | No preset added | `mergeConfidence:all-badges` added | Always. Note 4. |
| `onboardingConfig` | `$schema` and `extends: ["config:recommended"]` | `config:recommended` added | Always. |
| `allowedCommands` | `[]` | A limited set of approved commands. Mend does not document the set. | Note 5. |
| `allowScripts` | `false` | Scripts do not run on free plans. | Enterprise Cloud can enable scripts. |
| `allowedEnv`, `globalExtends` | `[]`, no value | `global:safeEnv` | (Inference.) Note 6. |
| `binarySource` | `install` | `install` | `node.md:L37` names the Mend Renovate app as a case of `binarySource=install`. `hosted-apps-config.md` does not name the option. No source gives a condition. |
| `internalHostAccess` | `warn` | Hosted platforms "may run with `block` regardless of this setting". | Not documented in more detail. |
| `toolSettings.nodeMaxMemory`, global maximum | No value | No maximum. | Always. |
| `encrypted` objects | Decrypted with `privateKey` | Not read. The job fails. | Section 8.12. |
| Reconfigure branch | `{{branchPrefix}}reconfigure`, `branchPrefix` = `renovate/` | `renovate/reconfigure` | Always. |
| `prFooter` | `This PR has been generated by [Mend Renovate CLI](https://github.com/renovatebot/renovate).` | Text with a link to the job log | (Inference.) Section 8.4. |
| `secrets` | `{}` | The secrets from the Developer Portal | (Inference.) Section 8.9. |
| `autodiscover` | `false` | Not documented. | (Inference.) The installation sets the repository list. |
| `repositoryCache` | `disabled` | Not documented. | - |
| `mergeConfidenceEndpoint` | `https://developer.mend.io/` | Not documented. | - |
| `executionTimeout` | `15` (minutes) | Not documented. | The job timeout is 30 or 60 minutes. |
| `onboardingRebaseCheckbox` | `false` | Not documented. | Note 7. |

Note 1: Silent mode means no pull requests and no issues. To get an onboarding pull request, change to Interactive mode on the repository level or the organization level. To check for Silent mode, search the job log for `dryRun`.

Note 2: The `mode` documentation states that the option "was created primarily for use with Mend's hosted app". `mode=silent` allows users to request updates on demand through the Mend UI. The hosted documentation describes Silent mode only as `dryRun=lookup`.

Note 3: Install the Mend Renovate app on the `renovate-config` repository before the commit. The onboarding of the `renovate-config` repository is optional. For Bitbucket, the file is in the workspace. For Azure DevOps, the file is in the project. An older statement in `self-hosted-configuration.md` says that Mend disabled `inheritConfig` in the Mend Renovate app. The cause was the API cost of `404` responses.

Note 4: To remove the badges, add `mergeConfidence:all-badges` to `ignorePresets`. `config:recommended` also extends `mergeConfidence:age-confidence-badges`. (Inference.) Thus, a repository with `config:recommended` keeps the Age and Confidence columns.

Note 5: To see the approved commands, search the job log for a line that references `allowedCommands`. Free plans cannot change the set. Community (OSS) projects can request commands. Enterprise customers can set `RENOVATE_ALLOWED_COMMANDS`. Section 8.10 gives the details.

Note 6: Two OSS documents state that Mend-hosted Renovate uses `global:safeEnv`. The preset sets `allowedEnv` to `BUN_CONFIG_MAX_HTTP_REQUESTS`, `GO*`, `GRADLE_OPTS`, `RUSTC_BOOTSTRAP`, `PNPM_WORKERS` and `PNPM_MAX_WORKERS`. With it, the `env` option of a repository can set these variables. See Section 5.9.

Note 7: The page `installing-onboarding.md` tells self-hosted users to enable `onboardingRebaseCheckbox` for the rebase checkbox. (Inference.) The hosted service enables it.

Sources: renovate/docs/usage/mend-hosted/hosted-apps-config.md:L3-L128, renovate/docs/usage/configuration-options.md:L2054-L2066,L2704-L2712,L3159-L3170,L4425, renovate/docs/usage/self-hosted-configuration.md:L1052-L1054,L1115, renovate/docs/usage/environment-variable-handling.md:L46, renovate/docs/usage/config-validation.md:L88-L92, renovate/docs/usage/node.md:L37, renovate/docs/usage/config-overview.md:L183-L191, renovate/docs/usage/getting-started/installing-onboarding.md:L73-L74, renovate/docs/usage/mend-hosted/faq.md:L9, renovate/lib/config/options/index.ts:L89,L183,L212,L394,L615,L706,L723,L880,L893,L904,L976-L1001,L1280,L1594,L2249,L2981, renovate/lib/config/presets/internal/global.preset.ts:L4-L14, renovate/lib/config/presets/internal/config.preset.ts:L26-L46, https://docs.renovatebot.com/mend-hosted/hosted-apps-config/ (accessed 2026-11-28)

## 8.9 Credentials: secrets, variables and host rules

Purpose: the Developer Portal stores secrets for the hosted service. A repository configuration refers to a secret by its name. The configuration file then contains no secret value.

The Developer Portal has two settings pages:

| Page | How to find it | Scope of a secret |
| --- | --- | --- |
| Organization settings | The page has the "Installed Repositories" table. Select "Settings". | All repositories of the organization inherit the secret. |
| Repository settings | The page has the "Recent jobs" table. Select "Settings". | Only that repository can refer to the secret. |

For Bitbucket, the organization level is the workspace. For Azure DevOps, it is the organization or the project.

To add a secret, do these steps:

1. Open the settings page of the organization or the repository.
2. Open the "Credentials" section.
3. Select `ADD SECRET`.
4. Type a `Secret Name`.
5. Paste the plain-text `Secret Value`.
6. Select `SAVE`.
7. Wait for the message "Successfully stored secret".
8. Refer to the secret in the Renovate configuration as `{{ secrets.NAME }}`.

To add a host rule in the UI, do these steps:

1. Open the "Credentials" section.
2. Select `ADD HOST RULE`.
3. Select the host type, for example `github`.
4. Select the secret type, for example `Token`.
5. Select the secret.

A host rule in the UI is an alternative to `hostRules` in a preset.

Release 26.7.2 (09-August-2026) added a "Variables" setting on the Credentials page. Variables hold values that are not secret. The release note gives the cause. Renovate stopped runs when a branch name or a commit message contained a value that it treated as a secret. (Inference.) The stop was the `config-secrets-exposed` result.

The CLI replaces each `{{ secrets.NAME }}` template with the value from the Developer Portal. Section 3.13.1 gives the name rules, the fields that cannot use a template and the order of replacement. The CLI applies the secrets before it applies the host rules. The CLI adds each secret value to the log sanitizer. Thus, the job log does not show the value.

If a template names a secret that does not exist, this occurs:

1. The CLI throws `config-validation` with "Unknown secrets name".
2. The message is "The following secrets name was not found in config: NAME".
3. The repository job stops. The CLI deletes the branch list of the run.
4. The CLI reports the error in the repository. The rules for the report follow this list.

The CLI reports a `config-validation` error with these rules, in this order:

1. If `mode` is `silent`, the CLI does not report the error in the repository.
2. If an onboarding pull request is open, the CLI adds the error to that pull request. If `dryRun` has a value, the CLI only logs this change.
3. If `dryRun` has a value, the CLI only logs the error. This is also true for the hosted Silent mode (`dryRun=lookup`).
4. If `suppressNotifications` contains `configErrorIssue`, the CLI only logs the error.
5. Else, the CLI makes sure that the issue "Action Required: Fix Renovate Configuration" exists.

An empty secret value gives the same error, because the CLI checks the value as a boolean.

If a secret value occurs in a branch name, a commit message, a commit trailer or a pull request title, the run stops with `config-secrets-exposed`.

The Developer Platform API manages secrets and variables. The Renovate documentation states that the API is for GitHub only.

| Item | Value |
| --- | --- |
| US server | `https://developer-api.mend.io/api/v1` |
| EU server | `https://developer-eu-api.mend.io/api/v1` |
| Authentication | Header `authorization` with an SCM access token, for example a GitHub token. |
| Optional header | `mend-appId`, the ID of your Mend application. |
| Secret request body | `secretName`, `secretValue` |
| Secret response | `secretName`, `rotatingTokenStatus` (`invalid` or `insufficient`). The items of a list response also have `addedAt` and `updatedAt`. |
| Variable request body | `varName`, `varValue`, `secretRef` |

| Method | Path | Operation |
| --- | --- | --- |
| `GET`, `POST` | `/orgs/{platform}/{org}/secrets` | `getOrgSecrets`, `addOrgSecret` |
| `PUT`, `DELETE` | `/orgs/{platform}/{org}/secrets/{secretName}` | `updateOrgSecrets`, `deleteOrgSecret` |
| `GET`, `POST` | `/repos/{platform}/{org}/{repo}/secrets` | `getRepoSecrets`, `addRepoSecrets` |
| `PUT`, `DELETE` | `/repos/{platform}/{org}/{repo}/secrets/{secretName}` | `updateRepoSecrets`, `deleteRepoSecret` |
| `GET`, `POST` | `/orgs/{platform}/{org}/vars` | `getOrgVars`, `addOrgVar` |
| `PUT`, `DELETE` | `/orgs/{platform}/{org}/vars/{varName}` | `updateOrgVars`, `deleteOrgVar` |
| `GET`, `POST` | `/repos/{platform}/{org}/{repo}/vars` | `getRepoVars`, `addRepoVars` |
| `PUT`, `DELETE` | `/repos/{platform}/{org}/{repo}/vars/{varName}` | `updateRepoVars`, `deleteRepoVar` |

The specification does not list the allowed values of `{platform}`. Release 25.8.2 (07-September-2025) made `PUT` create or replace a secret.

The token for the API must have these properties:

- For a public repository, no extra scopes or permissions are necessary.
- For a private repository, a classic token must have the `repo` scope.
- For a private repository, a fine-grained token must have the organization as "Resource owner". It must have `metadata:read-only` on the selected repositories.

Mend recommends fine-grained tokens.

Sources: renovate/docs/usage/mend-hosted/credentials.md:L11-L153, renovate/docs/usage/mend-hosted/migrating-secrets.md:L68-L83, renovate/docs/usage/mend-hosted/github-com-token.md:L49, renovate/lib/config/secrets.ts:L12-L31,L65-L92, renovate/lib/util/interpolator.ts:L17-L91, renovate/lib/workers/repository/init/merge.ts:L706-L718, renovate/lib/workers/repository/error.ts:L138-L160, renovate/lib/workers/repository/error-config.ts:L9-L80, renovate/lib/workers/repository/update/branch/commit.ts:L39-L50, renovate/lib/workers/repository/updates/generate.ts:L103-L109,L141-L147, https://api-docs.mend.io/developer-platform/1.0 and its bundle `https://api-docs.mend.io/_bundle/developer-platform/1.0.json?download` , https://docs.mend.io/integrations/latest/developer-platform-release-notes (all accessed 2026-11-28)

## 8.10 Environment variables for each plan

In June 2026, Mend allowed all repositories to set environment variables, separate from secrets. The plan sets which variables you can control:

| Plan | What you can control |
| --- | --- |
| Community (Free) | All repository configuration, through environment variables. An example is a default for `minimumReleaseAge`. |
| Community (OSS) | The same as Community (Free). |
| Enterprise and Mend AppSec customers | Repository configuration, and the variables in the next table. |

These variables are only for customers with a paid plan:

| Variable | Option | OSS default |
| --- | --- | --- |
| `RENOVATE_ALLOWED_COMMANDS` | `allowedCommands` | `[]` |
| `RENOVATE_ALLOWED_ENV` | `allowedEnv` | `[]` |
| `RENOVATE_ALLOWED_HEADERS` | `allowedHeaders` | `["X-*"]` |
| `RENOVATE_ALLOWED_UNSAFE_EXECUTIONS` | `allowedUnsafeExecutions` | `[]` |
| `RENOVATE_ALLOW_PLUGINS` | `allowPlugins` | `false` |
| `RENOVATE_ALLOW_SCRIPTS` | `allowScripts` | `false` |
| `RENOVATE_ALLOW_SHELL_EXECUTOR_FOR_POST_UPGRADE_COMMANDS` | `allowShellExecutorForPostUpgradeCommands` | `false` |
| `RENOVATE_CUSTOM_ENV_VARIABLES` | `customEnvVariables` | `{}` |
| `RENOVATE_FORK_PROCESSING` | `forkProcessing` | `auto` |
| `RENOVATE_INHERIT_CONFIG` | `inheritConfig` | `false` |
| `RENOVATE_INHERIT_CONFIG_FILE_NAME` | `inheritConfigFileName` | `org-inherited-config.json` |
| `RENOVATE_INHERIT_CONFIG_REPO_NAME` | `inheritConfigRepoName` | `{{parentOrg}}/renovate-config` |
| `RENOVATE_INHERIT_CONFIG_STRICT` | `inheritConfigStrict` | `false` |
| `RENOVATE_ONBOARDING_NO_DEPS` | `onboardingNoDeps` | `auto` |

Release 26.5.2 (14-June-2026) gave Enterprise Cloud custom scripts, environment variables and headers.

Behavior and limits:

- A repository administrator can manage these variables. An administrator can also set them on the organization level.
- The Developer Portal does not check a value before it saves it.
- After a change, run a new job. Make sure that the job does not fail with `config-validation`.
- The FAQ example is `RENOVATE_ALLOWED_COMMANDS=["^make tidy$"]`.

WARNING: An allowed command can run other commands. For example, a `make` target can run any command. A malicious dependency can then run code in the job.

The postUpgradeTasks rules for each plan are:

| Plan | `postUpgradeTasks` commands |
| --- | --- |
| Community (Free) | You cannot change or request commands. |
| Community (OSS) | Trusted projects can request a command through a "Mend Hosted Request". Mend decides. |
| Enterprise and Mend AppSec | Set `RENOVATE_ALLOWED_COMMANDS`. |

The hosted documentation does not give the name format of an environment variable for a repository option. (Inference.) The names use the `RENOVATE_` form of Section 3.

Sources: renovate/docs/usage/mend-hosted/environment-variables.md:L1-L34, renovate/docs/usage/mend-hosted/faq.md:L16-L66, renovate/lib/config/options/index.ts:L97,L135,L212,L394,L769,L904,L976-L1001,L1272-L1294,L3787, https://docs.renovatebot.com/mend-hosted/environment-variables/ , https://docs.mend.io/integrations/latest/developer-platform-release-notes (all accessed 2026-11-28)

## 8.11 GitHub.com token for changelogs

Purpose: Renovate uses a github.com token to get release notes, changelogs and some package files.

| Platform | Token necessary | Cause |
| --- | --- | --- |
| GitHub (github.com) | No. | The Mend Renovate app already has access to GitHub. |
| Bitbucket Cloud | Yes, for release notes and packages only on github.com. | - |
| Azure DevOps | Yes, for release notes and packages only on github.com. | - |
| GitLab.com | Recommended by the Mend installation page. | Without it, Renovate does not get GitHub release notes. A warning shows. |

Without the token, this occurs:

- Renovate pull requests contain no release notes and no changelogs.
- Lookups of packages on github.com can fail because of rate limits.
- The Developer Portal and the Dependency Dashboard show a warning.

Renovate accepts a token from any GitHub user. The token needs no scopes and no repository permissions.

To give the token, do these steps:

1. On github.com, open Developer settings → Personal access tokens.
2. Select `Generate new token`. A fine-grained or a classic token is correct.
3. Select an expiration date. Do not add scopes.
4. Copy the token.
5. In the Developer Portal, open the `Credentials` settings page.
6. Select `ADD SECRET`. Store the token, for example as `GITHUB_TOKEN`.
7. Select `ADD HOST RULE`. Select the host type `github` and the secret type `Token`.
8. Select the secret.

A token on an organization, workspace or project applies to all its child repositories.

Sources: renovate/docs/usage/mend-hosted/github-com-token.md:L1-L64, renovate/docs/usage/mend-hosted/credentials.md:L58-L62, https://docs.mend.io/integrations/latest/install-mend-developer-platform-for-gitlab-com (accessed 2026-11-28)

## 8.12 Migration of encrypted secrets

Mend Renovate Cloud does not read `encrypted` objects in Renovate configuration files. Release 25.5.2 (15-June-2025) made this change. A job on a repository with encrypted secrets stops. The service creates an issue that tells users to move the secrets to the Developer Portal.

Section 3.13.2 gives the CLI behavior for an `encrypted` object without `privateKey`. With `RENOVATE_X_ENCRYPTED_STRICT=true`, the CLI throws `config-validation` with "Encrypted config unsupported". If `MEND_HOSTED` is also `"true"`, the message tells the user to move all secrets to `https://developer.mend.io/`. The message also links to the migration document.

(Inference.) The hosted service sets `RENOVATE_X_ENCRYPTED_STRICT=true` and `MEND_HOSTED=true`. In the CLI code outside the test files, `MEND_HOSTED` occurs only in `lib/config/decrypt.ts`.

The old method was an `encrypted` object in `hostRules`, made with `https://app.renovatebot.com/encrypt`. The new method is a plain field with a template, for example `"token": "{{ secrets.GITHUB_COM_TOKEN }}"`.

To move a secret, do these steps:

1. Get the plain-text value of the secret.
2. Find the scope of the old secret.
3. Open the settings page of the same organization or repository.
4. Add the plain-text value as a secret. See Section 8.9.
5. Change the configuration to use `{{ secrets.NAME }}`.
6. Remove the `encrypted` object.

The scope rules are:

- A secret for a specific repository can go only into the settings of that repository. It cannot go into the organization settings.
- A secret without a repository can go into the organization settings or into a repository of that organization.

Rules and tips:

- Do not paste the encrypted form. The Developer Portal needs the plain text.
- If you do not have the plain text, create a new secret.
- Do not change the secret value during the migration. Rotate it after the migration.
- If a stored secret does not work, check the plain text and the scope. Then upload the secret again.

Sources: renovate/docs/usage/mend-hosted/migrating-secrets.md:L1-L97, renovate/docs/usage/mend-hosted/credentials.md:L11-L17, renovate/docs/usage/getting-started/private-packages.md:L615-L619, renovate/docs/usage/configuration-options.md:L1779-L1803, renovate/docs/usage/self-hosted-experimental.md:L52-L54, renovate/lib/config/decrypt.ts:L150-L197, https://docs.mend.io/integrations/latest/developer-platform-release-notes (accessed 2026-11-28)

## 8.13 Merge Confidence on Mend Renovate Cloud

Merge Confidence has two parts. The badges show data in the pull request. Merge Confidence Workflows change what Renovate does.

Badges:

- The hosted service adds `mergeConfidence:all-badges` to `extends`. The badges are thus on by default.
- The preset adds the columns `Age`, `Adoption`, `Passing` and `Confidence` to `prBodyColumns`. Section 5.12 gives the datasources, the update types and the badge URLs.
- Mend weights the `Adoption` and `Passing` values towards organizations, private repositories and projects with reliable tests.
- An `npm` package gets the High badge only when it is three or more days old. The cause is the `npm` unpublish window.

| Level | Meaning in the documentation | Code value |
| --- | --- | --- |
| Low | The update probably has incompatible changes. | `-1` |
| Neutral | Not enough data, or no decision between Low and High. | `0` |
| High | Age, Adoption and Passing give a very low chance of incompatible changes. | `1` |
| Very High | Months old, with high Adoption or very high Passing scores. | `2` |

Merge Confidence Workflows:

- Community (OSS) Cloud and Enterprise Cloud include them. Community Cloud does not.
- An example is "automerge Very High confidence updates".
- `packageRules.matchConfidence` needs a Mend API key. The documentation states that the option is in private beta. Free keys are not available.
- The hosted documentation does not tell how the service gives the key to the job.

The CLI reads the Merge Confidence API token from a host rule with `hostType` `merge-confidence`. Without a token, it does not call the API. Section 5.12 gives the API calls, the cache and the failure modes.

Data source: Mend anonymizes and aggregates package use and update results from the hosted service. Self-hosted Renovate sends no package data to Mend for Merge Confidence.

Sources: renovate/docs/usage/merge-confidence.md:L13-L105, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L99-L104, renovate/docs/usage/security-and-permissions.md:L58-L63,L207, renovate/docs/usage/configuration-options.md:L3532-L3536, renovate/lib/config/presets/internal/merge-confidence.preset.ts:L3-L41, renovate/lib/util/merge-confidence/index.ts:L24,L30-L35,L111-L113,L230-L236,L271-L276, Section 5.12 of this document, https://docs.mend.io/wsk/smart-merge-control (accessed 2026-11-28)

## 8.14 Plans, prices and support

| Plan | Price | Who can use it | How to get it | Support |
| --- | --- | --- | --- | --- |
| Community Cloud | Free. GitHub Marketplace shows "$0" for its only plan, "Renovate Community Cloud". | All users. Unlimited public and private repositories. Personal and organization accounts. | Install the Mend Renovate app. | Not documented. Not Mend.io Helpdesk Support. |
| Community (OSS) Cloud | Free. | Projects with an OSI-approved license. | A "Mend Hosted Request" in GitHub Discussions. Mend decides. | Not Mend.io Helpdesk Support. |
| Enterprise Cloud | Paid. | Mend customers. | Contact `sales@mend.io`. | Mend.io Helpdesk Support. |

Price facts:

- The Mend page `https://www.mend.io/pricing/` shows "Mend Renovate Enterprise" with the price "Up to $250 per dev/ per year".
- The page HTML that a curl fetch saved on 2026-11-28 contains this text verbatim (`spec/data/07-ee/web-verify/pricing.html`).
- The price unit is the "Contributing Developer". The page defines this term in its FAQ.
- The page does not tell if the price is for Enterprise Cloud or for self-hosted EE.
- The repositories and the docs.mend.io pages give no price. No source gives a price that is only for Enterprise Cloud.

The plans differ in these items:

- Concurrency, schedule, CPU, memory, disk space and timeout. See Section 8.7.
- Merge Confidence Workflows. See Section 8.13.
- `postUpgradeTasks` commands and package manager scripts. See Section 8.10.
- The 14 environment variables for global options. See Section 8.10.
- Mend.io Helpdesk Support.

Mend is ISO 27001 and SOC2 certified. The OSS project has no certification. Users of the Mend Renovate app agree to the Mend Terms of Service and Privacy Policy.

Sources: renovate/docs/usage/mend-hosted/overview.md:L3-L6,L34-L57, renovate/docs/usage/security-and-permissions.md:L10-L15,L203, renovate/docs/usage/configuration-options.md:L2704-L2712, https://github.com/marketplace/renovate (raw HTML, plan data) , https://www.mend.io/pricing/ (page HTML saved at spec/data/07-ee/web-verify/pricing.html) , https://github.com/renovatebot/renovate/discussions/33617 (all accessed 2026-11-28)

## 8.15 Service status and incidents

Mend publishes service status at `https://status.mend.io/`.

| Item | Value on 2026-11-28 |
| --- | --- |
| Page name | "Mend Public Status Page" |
| Time zone | `Etc/UTC` |
| Overall status | "All Systems Operational" |
| Component for the hosted service | Component "Developer Platform - developer.mend.io". It occurs three times. One entry has no group. The groups `APP` and `APP EU` have one entry each. It is not a group. |
| Component named "Renovate" | None. |
| Subscriptions | E-mail, text message (SMS) and webhook. The page also links Atom and RSS feeds (`history.atom`, `history.rss`). |
| Machine-readable status | `https://status.mend.io/api/v2/summary.json` and `https://status.mend.io/api/v2/incidents.json` |

The page footer says "Powered by Atlassian Statuspage". The incident links use `stspg.io`.

The incident feed had 46 incidents, from 2021-07-22 to 2026-09-23. These incidents name the Developer Platform:

| `created_at` (UTC) | `started_at` (UTC) | Name | Impact |
| --- | --- | --- | --- |
| 2026-08-03 12:30 | 2026-08-03 12:30 | "Bitbucket login in Mend Developer Platform App" | minor |
| 2026-05-22 18:00 | 2026-05-22 20:00 | "Mend Developer Platform – Scan Delays" | none |
| 2024-12-11 18:56 | 2024-12-11 18:56 | "Developer Platform EU onboarding" | none |

The sources give no availability target and no SLA for Mend Renovate Cloud.

Sources: https://status.mend.io/ , https://status.mend.io/api/v2/summary.json , https://status.mend.io/api/v2/incidents.json (all accessed 2026-11-28)

## 8.16 Known problems and limits

| Problem or limit | Effect | Workaround in the source |
| --- | --- | --- |
| `timeout` or `kernel-out-of-memory` with `pnpm` or `yarn` | The repository moves to the weekly scheduler. | Set `toolSettings.nodeMaxMemory`. See Section 8.7. |
| Error "Error deleting host rule" in the Developer Portal | You cannot delete a host rule. | Change the host rule to a valid host that the repository does not use. |
| Bitbucket rate limit of 1000 calls per hour for each workspace | The service stops for some time. The Developer Portal shows a message. | Disable some commit comments in the notification settings. |
| Renovate and Remediate pull requests have the same name pattern | You cannot see the difference. | None. Mend plans a fix. |
| The "Base branches" parameter of the Developer Portal | It does not apply to Renovate. | Set the base branches in `renovate.json`. |
| Pull requests from a base branch or a release branch to a base branch | They give an error. | None. |
| Private preset in a public repository | The preset does not resolve. | Split presets into public and private presets. |
| Inherited configuration file not detected | `inheritConfig` stays off. | Install the Mend Renovate app on `renovate-config`. Then push a commit to the file. |
| Reconfigure branch on a fork | No validation. | Push `renovate/reconfigure` to the source repository. |
| Values of environment variables | The portal does not check them before it saves them. | Run a job. Check for `config-validation`. |
| Dependency Dashboard on Bitbucket | Not available. | None. |
| Developer Platform for organizations hosted in India | Not supported. | None. |
| Change of the dedicated GitLab user | The integration needs a new onboard. | Uninstall the groups. Onboard them as the new user. |

Sources: renovate/docs/usage/mend-hosted/faq.md:L3-L14,L57-L60, renovate/docs/usage/mend-hosted/credentials.md:L145-L153, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L95-L97,L122-L123, renovate/docs/usage/getting-started/private-packages.md:L602-L608, renovate/docs/usage/faq.md:L36, https://docs.mend.io/integrations/latest/known-issues-for-mend-developer-platform , https://docs.mend.io/integrations/latest/install-mend-developer-platform-for-gitlab-com (all accessed 2026-11-28)

## 8.17 Differences from a self-hosted run of the same version

The hosted service runs the OSS CLI, but its behavior differs from a self-hosted run. A user who moves between the two must expect these differences:

| Area | Self-hosted OSS CLI | Mend Renovate Cloud |
| --- | --- | --- |
| Run frequency | The administrator decides, for example with `cron`. The CLI runs one time and stops. | Schedulers that use the Renovate Status, webhooks and runs on demand. See Section 8.6. |
| Renovate version | The administrator selects it. | Mend selects it. It can lag up to a week. Major versions come later. |
| Repository set | `autodiscover`, `autodiscoverFilter` or `repositories`. | The installation of the integration and the selection in the Developer Portal. |
| Onboarding | `onboardingNoDeps` is `auto`. `dryRun` is `null`. | "All repositories": Silent (`dryRun=lookup`). "Selected repositories": `onboardingNoDeps=enabled`. |
| Forks | `forkProcessing` is `auto`. | `disabled` or `enabled`, set by the install selection. |
| Inherited configuration | `inheritConfig` is `false`. | On for the organization after a commit to `org-inherited-config.json`. |
| Merge Confidence badges | `config:recommended` gives Age and Confidence. `mergeConfidence:all-badges` is optional. | The hosted service always adds `mergeConfidence:all-badges`. |
| `postUpgradeTasks` | The administrator sets `allowedCommands`. The default is `[]`. | A fixed set that Mend does not document. Enterprise can set it. |
| Package manager scripts | The administrator can set `allowScripts`. | Not allowed on free plans. Enterprise can enable them. |
| Child process environment | The administrator sets `allowedEnv` and `customEnvVariables`. | `global:safeEnv` (Inference). Enterprise can set the variables. |
| Internal hosts | `internalHostAccess` is `warn`. | Can be `block`. |
| Secrets | `secrets` in the global configuration, or `encrypted` with `privateKey`. | Developer Portal secrets only. `encrypted` stops the job. |
| Resources | The host of the administrator. | Fixed per plan: 1 to 2 vCPU, 3GB to 8GB, 15GB to 40GB, 30 to 60 minutes. The Mend page `mend-renovate-cloud` gives 2GB for Community Cloud. See Section 8.7. |
| Logs | `stdout` or a log file. `LOG_LEVEL` and `LOG_FORMAT` select the output. | The Developer Portal. 2 weeks for each repository. |
| Repository state | No state between runs, except caches. | A Renovate Status for each repository. |
| Data to Mend | None, except Merge Confidence badge requests. | Mend keeps dependency lists and pull request data. It uses aggregated data for Merge Confidence. |
| Public repository token (GitHub) | The token of the administrator. | A token for that repository only. |

Sources: renovate/docs/usage/noise-reduction.md:L59-L62, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L17-L111, renovate/docs/usage/troubleshooting.md:L23-L36, renovate/docs/usage/security-and-permissions.md:L58-L63,L201-L209, renovate/docs/usage/getting-started/private-packages.md:L602-L606, renovate/lib/config/options/index.ts:L183,L212,L394,L706,L904,L976, renovate/lib/config/presets/internal/config.preset.ts:L35, Sections 8.5 to 8.13 of this document

---

[Contents](README.md) | Previous: [Section 7](07-mend-renovate-ee.md) | Next: [Section 9](09-edition-comparison.md)
