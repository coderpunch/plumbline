# 4. Modules: platforms, managers, datasources, versioning, tool install

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 3](03-configuration-model.md) | Next: [Section 5](05-self-hosted-operation.md)

This section specifies the module interfaces of the Renovate CLI. The source is the OSS clone at commit `317eb0752dd7` (2026-11-28 02:21Z). Appendix B gives the values of each module. Section 2 gives the run lifecycle. Section 3 gives the configuration model. Section 5 gives the self-hosted security controls.

Renovate uses the term "pull request" for all platforms. On Gerrit, a pull request is a Gerrit change.

## 4.1 Module types and registries

**Purpose.** Renovate puts all logic for one ecosystem or one Git platform into a module. There are four module types: platform, manager, datasource and versioning.

**Registries.** Each module type has a registry. A registry is a `Map` in an `api.ts` file. The key is the module `id`.

| Module type | Registry file | Value type | Registered | Selection |
| --- | --- | --- | --- | --- |
| Platform | `lib/modules/platform/api.ts` | `Platform` | 11 | The global option `platform`. One platform for each process. |
| Manager | `lib/modules/manager/api.ts` and `lib/modules/manager/custom/api.ts` | `ManagerApi` | 120 + 2 custom | All managers that `enabledManagers` and `enabled` allow. |
| Datasource | `lib/modules/datasource/api.ts` | `DatasourceApi` (class instance) | 85 | The `datasource` field of each dependency. `custom.<name>` selects `custom`. |
| Versioning | `lib/modules/versioning/api.ts` | `VersioningApi` or `VersioningApiConstructor` | 58 | The `versioning` field of each dependency, else the datasource default, else `semver-coerced`. |

**Data flow.** The diagram shows the order in which one repository run calls the modules. Section 2 gives the full lifecycle.

```mermaid
flowchart LR
  P["Platform<br>initPlatform, initRepo"] --> S["PlatformScm<br>getFileList"]
  S --> M["Manager<br>extractPackageFile or<br>extractAllPackageFiles"]
  M --> D["Datasource<br>getReleases, getDigest"]
  D --> V["Versioning<br>isVersion, sortVersions,<br>getNewValue"]
  V --> U["Manager<br>updateDependency or autoReplace,<br>updateLockedDependency"]
  U --> A["Manager<br>updateArtifacts through exec"]
  A --> C["PlatformScm<br>commitAndPush"]
  C --> R["Platform<br>createPr, updatePr, mergePr"]
```

**Unknown module names.** Each registry has its own behavior for a name that it does not know:

| Module type | Behavior for an unknown name | Source |
| --- | --- | --- |
| Platform | `setPlatformApi()` throws `Init: Platform "<name>" not found. Must be one of: ...`. | `lib/modules/platform/index.ts:L37-L47` |
| Manager | `extractPackageFile()` returns `null`. | `lib/modules/manager/index.ts:L68-L82` |
| Datasource | `fetchReleases()` logs `Unknown datasource` at warn level and returns `null`. | `lib/modules/datasource/index.ts:L448-L451` |
| Versioning | The schema logs at debug level and uses `semver-coerced`. | `lib/modules/versioning/schema.ts:L13-L19` |

Sources: renovate/lib/modules/platform/api.ts, renovate/lib/modules/manager/api.ts, renovate/lib/modules/manager/custom/api.ts, renovate/lib/modules/datasource/api.ts, renovate/lib/modules/versioning/api.ts, renovate/lib/modules/versioning/index.ts:L8, renovate/lib/workers/repository/process/lookup/index.ts:L87, renovate/docs/usage/modules/versioning/index.md

## 4.2 Platform interface

**Purpose.** A platform module connects Renovate to one Git platform, for example GitHub or GitLab. It reads files and lists, and it writes pull requests, comments, status checks and issues. A separate `PlatformScm` object does the Git work.

**Inputs.** `initPlatform()` receives `PlatformParams`: `endpoint`, `token`, `username`, `password`, `gitAuthor` and `dryRun`. `initRepo()` receives `RepoParams`: `repository`, `gitUrl`, `forkCreation`, `forkOrg`, `forkToken`, `forkProcessing`, `renovateUsername`, `cloneSubmodules`, `cloneSubmodulesFilter` and `azureWorkItemType`.

**Outputs.** `initPlatform()` returns `PlatformResult`: `endpoint`, `renovateUsername`, `token`, `gitAuthor` and `hostRules`. `initRepo()` returns `RepoResult`: `defaultBranch`, `isFork` and `repoFingerprint`.

**Behavior of platform initialization.** The core function `initPlatform(config)` in `lib/modules/platform/index.ts` does these steps:

1. It gives `gitPrivateKey` and `gitPrivateKeyPassphrase` to the Git layer. It also gives `gitNoVerify`.
2. It selects the platform module and the `PlatformScm` implementation for `config.platform`.
3. It calls `initPlatform()` of the module.
4. It merges the result into the configuration. Host rules from the platform come before `config.hostRules`.
5. It selects the Git author. A configured `gitAuthor` wins over the `gitAuthor` of the platform.
6. It makes a host rule for the platform. The rule has `matchHost` set to the host name of `endpoint` and `hostType` set to the platform `id`.
7. It moves `token`, `username` and `password` from the configuration into that host rule. Then it adds the rule to the host rule store.

**Interface members.** The `Platform` interface is in `lib/modules/platform/types.ts:L247-L360`. "M" means mandatory. "O" means optional.

| Area | Member | M/O | Function |
| --- | --- | --- | --- |
| Start | `initPlatform(PlatformParams)` | M | Checks the credentials and returns the endpoint and the bot identity. |
| Start | `initRepo(RepoParams)` | M | Prepares one repository for the run. |
| Start | `getRepos(AutodiscoverConfig?)` | M | Returns the repository names for `autodiscover`. |
| Start | `applyRepoConfig(RepoConfigParams)` | O | Applies repository options after `initRepo`. Only Azure exports it. |
| Start | `experimental` | O | The value `true` marks an experimental platform. |
| Files | `getRawFile(fileName, repoName?, branchOrTag?)` | M | Returns the text of one file, or `null`. |
| Files | `getJsonFile(fileName, repoName?, branchOrTag?)` | M | Returns one parsed JSON file. |
| Pull requests | `getPrList()`, `getPr()`, `findPr(FindPRConfig)`, `getBranchPr()` | M | They read pull requests. `findPr` filters on `branchName`, `prTitle`, `state`, `targetBranch` and `includeOtherAuthors`. |
| Pull requests | `createPr(CreatePRConfig)`, `updatePr(UpdatePrConfig)` | M | They write pull requests. The inputs carry, for example, `labels`, `draftPR`, `milestone` and `platformPrOptions`. |
| Pull requests | `mergePr(MergePRConfig)` | M | Merges a pull request with an optional `strategy`. On GitHub, if the branch has a merge queue, the module adds the pull request to the queue. |
| Pull requests | `refreshPr()`, `tryReuseAutoclosedPr()`, `getBranchForceRebase()` | O | They are platform-specific pull request helpers. |
| People | `addReviewers()`, `addAssignees()` | M | They add reviewers and assignees. |
| People | `filterUnavailableUsers()`, `expandGroupMembers()`, `extractRulesFromCodeOwnersLines()` | O | They filter busy users. They expand groups and code owner rules. |
| Labels | `deleteLabel()` | M | Removes one label from a pull request. |
| Labels | `labelCharLimit()` | O | Returns the maximum label length. |
| Comments | `ensureComment()`, `ensureCommentRemoval()` | M | They add, change or remove a comment by `topic` or by `content`. |
| Status | `setBranchStatus()`, `getBranchStatus()`, `getBranchStatusCheck()` | M | They write and read commit status checks. |
| Issues | `findIssue()`, `getIssueList()`, `ensureIssue()`, `ensureIssueClosing()` | M | They manage issues, for example the Dependency Dashboard. |
| Issues | `getIssue()` | O | Reads one issue by number. |
| Automerge | `reattemptPlatformAutomerge()`, `cancelPlatformAutomerge()` | O | They enable platform automerge again after a push, or cancel it. |
| Automerge | `isBranchMergeQueueEnabled()`, `isPrInMergeQueue()` | O | They detect a GitHub merge queue or a GitLab merge train. |
| Security | `getVulnerabilityAlerts()` | O | Returns the vulnerability alerts of the repository. |
| Text | `massageMarkdown(prBody, rebaseLabel?)`, `maxBodyLength()` | M | `massageMarkdown` adapts the Markdown to the platform and truncates it. `maxBodyLength` returns the limit. |

**Platform pull request options.** `PlatformPrOptions` carries the options that only some platforms read. The fields are `autoApprove`, `automergeCommitMessage`, `automergeStrategy`, `azureWorkItemId`, `bbUseDefaultReviewers`, `bbAutoResolvePrTasks`, `gitLabIgnoreApprovals`, `usePlatformAutomerge` and `forkModeDisallowMaintainerEdits`.

**SCM layer.** `PlatformScm` (`types.ts:L362-L377`) contains the Git operations. Examples are `branchExists`, `isBranchBehindBase`, `isBranchConflicted`, `commitAndPush`, `getFileList`, `mergeAndPush` and the optional `syncForkWithUpstream`. `lib/modules/platform/scm.ts:L10-L21` maps the platforms to these implementations:

| Implementation | Platforms |
| --- | --- |
| `DefaultGitScm` | `azure`, `bitbucket`, `bitbucket-server`, `codecommit`, `forgejo`, `gitea`, `gitlab`, `scm-manager` |
| `GithubScm` | `github` |
| `GerritScm` | `gerrit` |
| `LocalFs` | `local` |

`GithubScm.commitAndPush()` does these steps:

1. If `platformCommit` is `auto` and the token is a GitHub App token, it changes the value to `enabled`.
2. It throws an error if the pull request of the branch waits in a merge queue.
3. It changes the links in the commit message. Thus, GitHub does not add a reference to each linked issue.
4. If `platformCommit` is `enabled`, it commits through the GitHub API. Else it commits with `git`.

**Autodiscover input.** The global worker builds `AutodiscoverConfig` from the options in the table. After `getRepos()`, the worker applies `autodiscoverFilter` with `matchRegexOrGlobList`.

| `AutodiscoverConfig` field | Global option |
| --- | --- |
| `topics` | `autodiscoverTopics` |
| `sort` | `autodiscoverRepoSort` |
| `order` | `autodiscoverRepoOrder` |
| `includeMirrors` | `includeMirrors` |
| `namespaces` | `autodiscoverNamespaces` |
| `projects` | `autodiscoverProjects` |

For `platform=local`, the worker sets `repositories` to `["local"]`. If `repositories` has entries, the worker throws `Invalid configuration: repositories list not supported when platform=local`.

**Failure modes.** A platform throws an `Init: ...` error if a necessary credential or endpoint is absent. Table 4.3-1 lists the conditions. The `platform` proxy throws `PLATFORM_NOT_FOUND` if code calls it before `setPlatformApi()`.

**Limits.** Each platform truncates the pull request body to `maxBodyLength()`. Table 4.3-3 gives the values.

Sources: renovate/lib/modules/platform/types.ts:L9-L49, renovate/lib/modules/platform/types.ts:L104-L114, renovate/lib/modules/platform/types.ts:L247-L377, renovate/lib/modules/platform/index.ts:L49-L96, renovate/lib/modules/platform/scm.ts:L10-L21, renovate/lib/modules/platform/github/scm.ts:L14-L37, renovate/lib/modules/platform/github/index.ts:L2318-L2345, renovate/lib/workers/global/autodiscover.ts:L19-L48

## 4.3 Platform feature matrix

The clone has 11 platforms: `azure`, `bitbucket`, `bitbucket-server`, `codecommit`, `forgejo`, `gerrit`, `gitea`, `github`, `gitlab`, `local` and `scm-manager`. The directory `lib/modules/platform/utils` contains helpers and is not a platform. The tables use the code and the platform documents `lib/modules/platform/<name>/readme.md`. The documentation site publishes these documents at `https://docs.renovatebot.com/modules/platform/<name>/`.

### Table 4.3-1. Identity and credentials

| Platform | Status | Default endpoint | Credentials that `initPlatform()` accepts |
| --- | --- | --- | --- |
| `azure` | stable | none. `endpoint` is necessary. | `token`, or `username` and `password`. |
| `bitbucket` | stable | `https://api.bitbucket.org/` | `token`, or `username` and `password`. |
| `bitbucket-server` | stable | none. `endpoint` is necessary. | `username` and `password`, or `token`. Not `password` and `token` together. |
| `codecommit` | experimental | `https://git-codecommit.<AWS_REGION>.amazonaws.com/`. The region default is `us-east-1`. | `username` = access key ID, `password` = secret access key, `token` = session token. AWS environment variables also work. |
| `forgejo` | stable | `https://code.forgejo.org/` | `token` is necessary. |
| `gerrit` | experimental | none. `endpoint` is necessary. | `username` and `password` are necessary. |
| `gitea` | stable | `https://gitea.com/` | `token` is necessary. |
| `github` | stable | `https://api.github.com/` | `token` is necessary. `username` and `gitAuthor` are optional. |
| `gitlab` | stable | `https://gitlab.com/api/v4/` | `token` is necessary. |
| `local` | experimental | `local` | None. |
| `scm-manager` | experimental | none. `endpoint` is necessary. | `token` (API key) is necessary. |

"experimental" means that the module exports `experimental = true`. Section 5.3 gives the documented token types, permissions and token lifetimes of each platform.

Platform-specific credential rules in the code:

- `github`: The module changes a token that starts with `ghs_` to `x-access-token:ghs_...`. A token with the `x-access-token:` prefix marks a GitHub App. A fine-grained PAT fails on GitHub Enterprise Server below 3.10.0 or of unknown version. An API host that ends in `.ghe.com` is of type `ghec`.
- `azure`: The platform document states that bearer tokens work only on Azure DevOps Services. Azure DevOps Server needs a PAT. Entra tokens expire after approximately 1 hour.
- `bitbucket`: A different `endpoint` causes a warning, because Bitbucket Cloud uses one API host.
- `codecommit`: The module reads the region from the endpoint with the pattern `.*codecommit\.(?<region>.+)\.amazonaws\.com`. It writes the credentials into `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` and `AWS_REGION`.
- `local`: `initPlatform()` returns `dryRun=lookup`, or `dryRun=extract` if you set it. It also returns `persistRepoData: true` and `requireConfig: 'optional'`.

### Table 4.3-2. Repository discovery (`getRepos`)

| Platform | Discovery source | Filters that the module applies | `autodiscover*` options that the module reads |
| --- | --- | --- | --- |
| `azure` | All repositories of the token. | Removes disabled repositories (`isDisabled`). | None. |
| `bitbucket` | `autodiscoverNamespaces` as workspaces, else `/2.0/user/workspaces`. | `autodiscoverProjects` on the project name. | `namespaces`, `projects`. |
| `bitbucket-server` | `rest/api/1.0/repos?permission=REPO_WRITE&state=AVAILABLE` | Write permission and state `AVAILABLE`. | None. |
| `codecommit` | `listRepositories()` | None. The code has no pagination. | None. |
| `forgejo`, `gitea` | Repository search for the bot user (`archived: false`), or the repositories of each namespace. | Search: removes mirrors, repositories without push or pull permission, and repositories with pull requests disabled. Namespaces: removes mirrors and archived repositories. | `topics`, `namespaces`, `sort`, `order`. |
| `gerrit` | `a/projects/?type=CODE&state=ACTIVE` | Active code projects. | None. |
| `github` | `installation/repositories` for a GitHub App, else `user/repos`. | Removes archived repositories. Keeps only repositories with a topic from `topics`, if set. | `topics`. |
| `gitlab` | `projects`, or `groups/<namespace>/projects` with subgroups. | Query `membership: true`, `with_merge_requests_enabled: true`, `min_access_level: 30`, `archived: false`. Removes projects with `marked_for_deletion_at`. Removes mirrors unless `includeMirrors` is `true`. | `topics`, `namespaces`, `sort`, `order`, `includeMirrors`. |
| `local` | None. | Not applicable. | None. |
| `scm-manager` | All repositories. | Keeps type `git`. | None. |

NOTE: On Forgejo and Gitea, `topics` wins over `namespaces`. If you set `topics`, the module does not read `namespaces`.

NOTE: The option metadata of `autodiscoverNamespaces` lists `forgejo`, `gitea` and `gitlab` only. The Bitbucket Cloud module also reads `namespaces`. The code wins.

### Table 4.3-3. Issues, reviewers, assignees, labels and body length

| Platform | Issues and Dependency Dashboard | Reviewers | Assignees | Labels | `maxBodyLength()` |
| --- | --- | --- | --- | --- | --- |
| `azure` | Yes. Work items of type `Issue`, or of `azureWorkItemType`. | Yes. | Only as a comment with the topic `Add Assignees` that mentions the users. | Yes, as pull request tags. | 4000 |
| `bitbucket` | No. Bitbucket Cloud removed its issue tracker on 2026-08-24. `ensureIssue` logs `Cannot ensure issue`. | Yes. Reviewers must be workspace members. | No. The module logs `Cannot add assignees`. | No. `deleteLabel` throws `deleteLabel not implemented`. | 100000 |
| `bitbucket-server` | No. `ensureIssue` logs `Cannot ensure issue`. | Yes. | No. | No. | 30000 |
| `codecommit` | No. | Yes, as an approval rule with the reviewers as the approval pool. | No. | No. | `Infinity` |
| `forgejo` | Yes. | Yes. | Yes. | Yes. | 1000000 |
| `gerrit` | No. | Yes. | One assignee only. The module uses the first entry. | Yes, as Gerrit hashtags. | 16384 (`16 * 1024`) |
| `gitea` | Yes. | Yes, from Gitea 1.14.0. | Yes. | Yes. The module replaces the full label list. | 1000000 |
| `github` | Yes. `dependencyDashboard.pinned` pins the issue. | Yes. | Yes. | Yes. | 50000. A code comment gives the GitHub limit as 60000. |
| `gitlab` | Yes. `confidential` makes the issues confidential. | Yes, from GitLab 13.9.0. | Yes. Multiple assignees need GitLab Premium or Ultimate. | Yes. `labelCharLimit()` is 255. | 1000000. Below GitLab 13.4.0: 25000. |
| `local` | No. | No. | No. | No. | `Infinity` |
| `scm-manager` | No. | No. The module logs `Not implemented addReviewers`. | No. | No. | 200000 |

### Table 4.3-4. Merge features

| Platform | `platformAutomerge` (default `true`) | `automergeStrategy` | `autoApprove` | Merge queue | Platform-specific options |
| --- | --- | --- | --- | --- | --- |
| `azure` | Yes. | Yes. | Yes. | No. | `azureWorkItemId`, `azureWorkItemType` |
| `bitbucket` | No. | Yes. `rebase` is not available on Bitbucket Cloud. | No. | No. | `bbUseDefaultReviewers`, `bbAutoResolvePrTasks`, `bbUseDevelopmentBranch` |
| `bitbucket-server` | Yes, from Bitbucket 8.15.0. | No. All values act as `auto`. | No. | No. | `bbUseDefaultReviewers` |
| `codecommit` | No. CodeCommit has no automerge. | No. | No. | No. | None. |
| `forgejo` | Yes, from Forgejo 10.0.0. | Yes. | No. | No. | None. |
| `gerrit` | No. | No. | Yes. Automerge needs `autoApprove=true` and the right to give Code-Review +2. | No. | `statusCheckNames` maps checks to Gerrit labels. |
| `gitea` | Yes, from Gitea 1.24.0. | Yes. | No. | No. | None. |
| `github` | Yes, from GitHub Enterprise Server 3.3.0. | Yes. | No. | Yes (merge queue). On GitHub Enterprise Server, from 3.12.0. | `forkToken`, `forkOrg`, `forkCreation`, `forkModeDisallowMaintainerEdits`, `milestone`, `prCacheSyncMaxPages` |
| `gitlab` | Yes. Merge trains from GitLab 17.11.0. | No. All values act as `auto`. | Yes. | Yes (merge train). | `gitLabIgnoreApprovals`, `confidential`, `expandCodeOwnersGroups`, `filterUnavailableUsers`, `includeMirrors` |
| `local` | No. | No. | No. | No. | None. |
| `scm-manager` | No. You must merge each pull request manually. | No. | No. | No. | None. |

The "Yes" and "No" values for `platformAutomerge`, `automergeStrategy` and `autoApprove` come from the `supportedPlatforms` metadata of each option. The version limits come from the code.

On Forgejo and Gitea, Renovate uses the default merge style of the repository if the repository allows it. Else it selects an allowed style that makes fewer commits. If the repository allows no merge style, Renovate blocks the repository.

On GitLab, the environment variable `RENOVATE_X_GITLAB_AUTO_MERGEABLE_CHECK_ATTEMPS` sets the number of checks before the module enables automerge. The same value limits the attempts to enable automerge. The default is 5. This is the exact name in the code. Section 5.6 lists the experimental variables.

### Table 4.3-5. Commits, signatures, security and URL options

| Platform | `platformCommit` | Commit signature with `gitPrivateKey` | Vulnerability alerts | `gitUrl` | `draftPR` |
| --- | --- | --- | --- | --- | --- |
| `azure` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | No. | Yes. |
| `bitbucket` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | No. | Yes. |
| `bitbucket-server` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | Yes. | No. |
| `codecommit` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | No. | No. |
| `forgejo` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | Yes. | Yes. |
| `gerrit` | No. | Yes. With PGP, Renovate also sets `push.gpgSign if-asked`. | `osvVulnerabilityAlerts` only. | Yes. | No. |
| `gitea` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | Yes. | Yes. |
| `github` | Yes. Default `auto`. | Yes (Git level). With API commits, GitHub makes the signature. | Dependabot alerts through `getVulnerabilityAlerts()`, and `osvVulnerabilityAlerts`. | Yes. | Yes. |
| `gitlab` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | Yes. | Yes. |
| `local` | No. | Not applicable. | `osvVulnerabilityAlerts` only. | No. | No. |
| `scm-manager` | No. | Yes (Git level). | `osvVulnerabilityAlerts` only. | Yes. | Yes. |

Option facts for this table:

- `platformCommit` has the values `auto`, `disabled` and `enabled`. The default is `auto`. With `auto`, Renovate commits through the API only for a GitHub App token.
- The documentation says that `platformCommit` does not apply to a PAT. The code also commits through the API for a PAT if the value is `enabled`.
- `gitPrivateKey` takes a PGP or SSH private key. Renovate runs `git config user.signingkey`, `git config commit.gpgsign true` and `git config gpg.format` in the clone.
- `vulnerabilityAlerts` has `supportedPlatforms: ['github']`. The source of these alerts is `getVulnerabilityAlerts()`, and only GitHub exports it. The GitHub App needs the `Dependabot alerts: read` permission.
- `osvVulnerabilityAlerts` (default `false`, experimental) checks the dependencies against the OSV database of `osv.dev` through the package `@renovatebot/osv-offline`. It does not depend on the platform.
- `gitUrl` has the values `default`, `ssh` and `endpoint`. The default is `default`. It is a global option.
- The `gitUrl` and `draftPR` columns follow the `supportedPlatforms` metadata of each option.

NOTE: `supportedPlatforms` is option metadata for the documentation. A search of `lib/` and `tools/` found the name only in the option list and in `lib/config/types.ts`. Thus, no code enforces it at run time (Inference).

### Known limitations of each platform

- `azure`: The work item description is Markdown only on Azure DevOps Services. If the user cannot make tag definitions, an absent tag causes an error. If Renovate cannot read the work item states, it uses `New` and `Closed`.
- `bitbucket`: There are no assignees and no collapsible Markdown. There is no Dependency Dashboard and no configuration warning issue, because Bitbucket Cloud has no issues.
- `bitbucket-server`: There are no assignees and no labels. Renovate does not make issues. If the database is MySQL or MariaDB, set `unicodeEmoji` to `false`. Renovate supports the Bitbucket versions that are not EOL.
- `codecommit`: The Renovate maintainers add no new features, unless a company contributes and maintains them. Automerge, assignees and `rebaseLabel` do not work. Limit open pull requests with `prConcurrentLimit`.
- `forgejo`: `platformAutomerge` needs Forgejo 10.0.0 or newer.
- `gerrit`: The support is experimental for Gerrit 3.x. Renovate keeps its metadata in the commit message footer. `automergeType: "branch"` acts like `"pr"`. Gerrit 3.6.0 and 3.8.0 change the search operators that Renovate uses.
- `gitea`: Reviewers need Gitea 1.14.0. `platformAutomerge` needs Gitea 1.24.0. Below Gitea 1.16.0, you must enable clone filters. A later version of Renovate will remove the Forgejo support from the `gitea` platform.
- `github`: The automatic host rules for GitHub Packages registries are experimental. They need `RENOVATE_X_GITHUB_HOST_RULES`. A fine-grained PAT needs the permissions in the platform document.
- `gitlab`: `automergeStrategy` is not available. Renovate reads the server version from the version API. `RENOVATE_X_PLATFORM_VERSION` sets the version and saves one API call.
- `local`: Only `dryRun=lookup` and `dryRun=extract` work. Renovate cannot resolve `local>` presets. It ignores `baseBranchPatterns`. It does not make branches.
- `scm-manager`: The support is experimental. Renovate needs SCM-Manager 3.10.0 or newer and the Review Plugin 3.11.0 or newer. There is no automerge.

Sources: renovate/lib/modules/platform/*/readme.md, renovate/lib/modules/platform/github/index.ts:L165-L282, renovate/lib/modules/platform/github/index.ts:L365-L421, renovate/lib/modules/platform/github/index.ts:L625-L636, renovate/lib/modules/platform/github/index.ts:L1943-L1956, renovate/lib/modules/platform/github/index.ts:L2515-L2519, renovate/lib/modules/platform/gitlab/index.ts:L117-L147, renovate/lib/modules/platform/gitlab/index.ts:L196-L250, renovate/lib/modules/platform/gitlab/index.ts:L656-L772, renovate/lib/modules/platform/gitlab/index.ts:L992-L1006, renovate/lib/modules/platform/bitbucket/index.ts:L73-L200, renovate/lib/modules/platform/bitbucket/index.ts:L707-L785, renovate/lib/modules/platform/bitbucket-server/index.ts:L122-L140, renovate/lib/modules/platform/bitbucket-server/index.ts:L215, renovate/lib/modules/platform/bitbucket-server/index.ts:L1303, renovate/lib/modules/platform/bitbucket-server/index.ts:L1459, renovate/lib/modules/platform/azure/index.ts:L126-L155, renovate/lib/modules/platform/azure/index.ts:L1078, renovate/lib/modules/platform/azure/azure-got-wrapper.ts:L26, renovate/lib/modules/platform/gitea/index.ts:L219-L221, renovate/lib/modules/platform/gitea/index.ts:L192-L212, renovate/lib/modules/platform/gitea/index.ts:L395-L437, renovate/lib/modules/platform/gitea/index.ts:L1133, renovate/lib/modules/platform/gitea/index.ts:L1158-L1176, renovate/lib/modules/platform/gitea/utils.ts:L174-L193, renovate/lib/modules/platform/forgejo/index.ts:L14-L30, renovate/lib/modules/platform/gerrit/index.ts:L85-L94, renovate/lib/modules/platform/gerrit/index.ts:L613-L636, renovate/lib/modules/platform/gerrit/utils.ts:L26, renovate/lib/modules/platform/gerrit/client.ts:L57, renovate/lib/modules/platform/codecommit/index.ts:L48-L101, renovate/lib/modules/platform/codecommit/index.ts:L333, renovate/lib/modules/platform/codecommit/index.ts:L449, renovate/lib/modules/platform/scm-manager/index.ts:L49-L62, renovate/lib/modules/platform/scm-manager/index.ts:L118, renovate/lib/modules/platform/scm-manager/index.ts:L332, renovate/lib/modules/platform/local/index.ts:L11-L22, renovate/lib/modules/platform/local/index.ts:L70, renovate/lib/config/options/index.ts:L108-L134 (autodiscoverRepoOrder, autodiscoverRepoSort), renovate/lib/config/options/index.ts:L689-L705 (draftPR), renovate/lib/config/options/index.ts:L1729-L1736 (autoApprove), renovate/lib/config/options/index.ts:L1432-L1465, renovate/lib/config/options/index.ts:L2720-L2735, renovate/lib/config/options/index.ts:L2768-L2808, renovate/lib/workers/repository/process/vulnerabilities.ts:L2-L54, renovate/lib/config/options/index.ts:L3826-L3863, renovate/lib/config/options/index.ts:L3884-L3892, renovate/docs/usage/configuration-options.md (`platformCommit`), renovate/docs/usage/self-hosted-configuration.md (`gitPrivateKey`), https://docs.renovatebot.com/modules/platform/ (accessed 2026-11-28)

## 4.4 Manager interface

**Purpose.** A manager finds the dependencies in one kind of package file. It also writes the new versions back. Some managers run a package manager tool to update lock files.

**Inputs.** The extract functions receive the file content, the file path and an `ExtractConfig`. `ExtractConfig` carries `registryAliases`, `npmrc`, `npmrcMerge`, `skipInstalls`, `repository`, `currentDigest`, `newDigest`, `constraints` and `hasVulnerabilityAlertsRules`. It also carries the custom manager fields of Section 4.6.

**Outputs.** An extract function returns `PackageFileContent` with a `deps` array of `PackageDependency` objects, or `null`. A `null` result removes the file from the list of package files.

**Interface members.** `ManagerApiBase` is in `lib/modules/manager/types.ts:L542-L614`. `MaybePromise` means that the function can be sync or async.

| Member | Required | Type | Function |
| --- | --- | --- | --- |
| `defaultConfig` | yes | `Record<string, unknown>` | Default configuration of the manager, for example `managerFilePatterns`. |
| `supportedDatasources` | yes | `string[]` | Datasource ids that the manager can set. Custom managers use `['*']`. |
| `categories` | no | `Category[]` | Categories for `matchCategories` and the documentation. |
| `displayName`, `url`, `urls` | no | `string`, `string[]` | Documentation metadata from `ModuleApi`. |
| `knownDepTypes`, `supportsDynamicDepTypesNote` | no | metadata | Documentation of the `depType` values. |
| `supportsLockFileMaintenance` | no | `boolean` | `true` if the manager can do lock file maintenance. |
| `lockFileNames` | if `supportsLockFileMaintenance` is `true` | `string[]` | Names of the lock files. The type system makes it necessary. |
| `lockFileMaintenanceIsDelegatedToPackageManager` | if `supportsLockFileMaintenance` is `true` | `boolean` or Markdown `string` | Tells if the package manager tool does the maintenance. |
| `supportsNpmrc` | no | `boolean` | Only such a manager can return package files with `npmrc`. |
| `supersedesManagers` | no | `string[]` | Managers that this manager can replace for the same package file. |
| `supportsTransitiveRemediation` | no | map of alert source to `true` | Tells if the manager can fix a vulnerable transitive dependency. |
| `minimumReleaseAgeSupport` | no | metadata | Documentation of the `minimumReleaseAge` support of the tools. |
| `extractPackageFile(content, packageFile?, config?)` | one of the two extract functions | `MaybePromise<PackageFileContent \| null>` | Extracts one file. |
| `extractAllPackageFiles(config, files)` | one of the two extract functions | `MaybePromise<PackageFile[] \| null>` | Extracts all matched files in one call. |
| `getRangeStrategy(config)` | no | `RangeStrategy` | Resolves `rangeStrategy=auto` for one dependency. |
| `updateDependency({fileContent, packageFile, upgrade})` | no | `MaybePromise<string \| UpdateDependencyResult \| null>` | Writes a new value into the package file. |
| `updateLockedDependency(UpdateLockedConfig)` | no | `MaybePromise<UpdateLockedResult>` | Writes a new locked version into the lock file. |
| `updateArtifacts(UpdateArtifact)` | no | `MaybePromise<UpdateArtifactsResult[] \| null>` | Runs tools to update lock files and other artifacts. |
| `bumpPackageVersion(content, currentValue, bumpVersion, packageFile)` | no | `MaybePromise<BumpPackageVersionResult>` | Increases the version of the package itself. |
| `detectGlobalConfig()` | no | `MaybePromise<GlobalManagerConfig>` | Reads the global `npmrc` and `npmrcMerge`. |
| `enforcesMinimumReleaseAge(config)` | no | `MaybePromise<boolean>` | Tells if the tool applies the minimum release age during lock file maintenance. |

**Main data types.** The table lists the fields that most managers set. `lib/modules/manager/types.ts` gives all fields.

| Type | Important fields |
| --- | --- |
| `PackageFileContent` | `deps` (required), `datasource`, `registryUrls`, `additionalRegistryUrls`, `lockFiles`, `packageFileVersion`, `skipInstalls`, `extractedConstraints`, `sharedConstraintsScope`, `constraintsVersioning`, `packageRules`, `autoReplaceStringTemplate` |
| `PackageDependency` | `depName`, `packageName`, `currentValue`, `currentDigest`, `datasource`, `versioning`, `depType`, `registryUrls`, `registryStrategy`, `lockedVersion`, `skipReason`, `replaceString`, `autoReplaceStringTemplate`, `extractVersion`, `isLockfileOnly`, `digestManagedExternally` |
| `UpdateArtifact` | `packageFileName`, `updatedDeps`, `newPackageFileContent`, `newLockFileContent`, `config` |
| `UpdateArtifactsResult` | `{ file?, notice? }` or `{ artifactError: { fileName?, stderr? } }` |
| `UpdateLockedResult` | `status` is `unsupported`, `updated`, `already-updated` or `update-failed`. `files` is optional. |
| `UpdateDependencyResult` | `content`, and `updatedOutOfBand` if the change also went to the checkout on disk. |

**Range strategy resolution.** `getRangeStrategy(config)` in `lib/modules/manager/index.ts:L84-L110` uses this order:

1. If the manager is absent or unknown, it returns `null`.
2. If the manager exports `getRangeStrategy`, it calls it. A result of `in-range-only` becomes `update-lockfile`.
3. Else, `auto` becomes `update-lockfile` if the manager exports `updateLockedDependency`. Else `auto` becomes `replace`.
4. Else, `in-range-only` becomes `update-lockfile`.
5. Else, it returns the configured `rangeStrategy`.

NOTE: `docs/development/adding-a-package-manager.md` says that the default always returns `replace`. Step 3 shows that the code returns `update-lockfile` for a manager with `updateLockedDependency`.

**Configuration surface.** Each manager has a configuration object with its name, for example `"npm": { ... }`. The object starts from `defaultConfig`. `managerFilePatterns` adds patterns to the defaults. `enabled: false` turns a manager off. `enabledManagers` limits the run to the listed managers. Custom managers have the names `custom.regex` and `custom.jsonata` in `enabledManagers`. Four managers have `enabled: false` in `defaultConfig`: `azure-pipelines`, `git-submodules`, `nix` and `pre-commit`.

**Limits.** 11 managers have an empty default `managerFilePatterns`. They find no files until you add patterns. Appendix B, Table B.3-1, lists them.

**Edition differences.** The Mend documentation that this section used does not list manager restrictions for the Mend editions. Not documented.

Sources: renovate/lib/modules/manager/types.ts:L34-L52, renovate/lib/modules/manager/types.ts:L123-L150, renovate/lib/modules/manager/types.ts:L242-L334, renovate/lib/modules/manager/types.ts:L377-L465, renovate/lib/modules/manager/types.ts:L542-L659, renovate/lib/modules/manager/index.ts:L84-L156, renovate/lib/types/base.ts:L1-L7, `renovate/docs/development/adding-a-package-manager.md`, renovate/docs/usage/modules/manager/index.md

## 4.5 Extract and update call order

**Purpose.** This subsection tells when the engine calls each manager function. Section 2 gives the phases around it.

**Extract phase.** For each enabled manager, the engine does these steps:

1. It filters the file list of the repository with `includePaths`. A path matches if it is equal to the pattern or matches it with `minimatch` (`dot: true`).
2. It removes each file that `ignorePaths` matches. A path matches if it contains the pattern as a substring or matches it with `minimatch`.
3. It tests each `managerFilePatterns` entry with `matchRegexOrGlob`. It removes duplicates and sorts the result.
4. If the manager exports `extractAllPackageFiles`, the engine calls it one time with all matched files.
5. Else, the engine reads each file and calls `extractPackageFile(content, packageFile, config)`. It keeps each result that is not `null`.
6. It copies `packageName` to `depName` if `depName` is absent. It trims `depName`. It copies `depName` to `packageName` if `packageName` is absent.

**Superseded managers.** Three managers declare `supersedesManagers`: `bun` and `deno` supersede `npm`, and `poetry` supersedes `pep621`. For each package file that both managers extract, `processSupersedesManagers()` applies these rules:

- If the superseded manager found lock files for the file, the engine drops the result of the other manager.
- Else, the engine drops the result of the superseded manager.

**Update phase.** For each upgrade of a branch, `getUpdatedPackageFiles()` uses this order:

1. If `updateType` is `lockFileMaintenance`, it keeps the package file for step 9.
2. If the upgrade is a vulnerability remediation (`isRemediation`), it calls `updateLockedDependency` with `allowParentUpdates: true` and `allowHigherOrRemoved: true`. A status of `update-failed` or `unsupported` sets `remediationNotPossible`.
3. If the upgrade is a lock-file-only update (`isLockfileUpdate`), it calls `updateLockedDependency` with `allowParentUpdates: false`. The status `unsupported` puts the package file in the list for step 8.
4. If the manager has no `updateLockedDependency`, a lock-file-only update also goes to the list for step 8.
5. For other upgrades without `updateDependency`, it calls `doAutoReplace()`. This function finds `replaceString` in the file, else `currentValue` or `currentDigest`. In that text, it replaces the old value, name and digest, or it compiles `autoReplaceStringTemplate`. A failure throws `WORKER_FILE_UPDATE_FAILED`.
6. For other upgrades with `updateDependency`, it calls `updateDependency`. A `null` result throws `WORKER_FILE_UPDATE_FAILED`.
7. After step 5 or step 6, it calls `bumpPackageVersion` if the manager exports it. The upgrade must also have `bumpVersion` and `packageFileVersion`.
8. It calls `updateArtifacts` for each changed package file. Then it calls `updateArtifacts` for the files of steps 3 and 4. A file of steps 3 and 4 counts as changed if `updateArtifacts` returns results.
9. If the branch is new (`reuseExistingBranch` is `false`), it calls `updateArtifacts` for the lock file maintenance files with `updatedDeps: []`.

If `reuseExistingBranch` is `true` and a step finds a change or an absent file, the function starts again with `reuseExistingBranch: false`. This keeps one Renovate commit on the branch. If `skipArtifactsUpdate` is `true`, Renovate does not call `updateArtifacts`.

**Failure modes.** An `updateArtifacts` result with `artifactError` becomes an artifact error of the branch. Section 2 tells how the pull request shows it.

Sources: renovate/lib/workers/repository/extract/file-match.ts:L7-L72, renovate/lib/workers/repository/extract/manager-files.ts:L20-L93, renovate/lib/workers/repository/extract/supersedes.ts:L5-L57, renovate/lib/workers/repository/update/branch/get-updated.ts:L188-L586, renovate/lib/workers/repository/update/branch/get-updated.ts:L609-L626

## 4.6 Custom managers (regex and JSONata)

**Purpose.** A custom manager extracts dependencies from files that no built-in manager reads. The `regex` type uses regular expressions with named capture groups. The `jsonata` type uses JSONata queries on JSON, YAML or TOML files.

**Configuration surface.** The option `customManagers` is an array of objects (scope `repo`, stage `package`, default `[]`, mergeable). The validator allows only these keys in each object:

| Key | Type | Default | Rule |
| --- | --- | --- | --- |
| `customType` | `string` | none | Necessary. `regex` or `jsonata`. |
| `description` | `string[]` (the validator also takes a `string`) | none | Free text. |
| `managerFilePatterns` | `string[]` | none | Necessary. Must be a non-empty array. |
| `matchStrings` | `string[]` | none | Necessary. Must have one or more items. Each item must compile as a regex or as a JSONata query. |
| `matchStringsStrategy` | `string` | `any` | `any`, `recursive` or `combination`. Only `regex` reads it. |
| `fileFormat` | `string` | none | `json`, `toml` or `yaml`. Necessary for `jsonata`. |
| `depNameTemplate`, `packageNameTemplate`, `datasourceTemplate`, `versioningTemplate`, `depTypeTemplate`, `currentValueTemplate`, `extractVersionTemplate`, `registryUrlTemplate` | `string` | none | Handlebars templates for the dependency fields. |
| `autoReplaceStringTemplate` | `string` | none | Template for the replacement text in the file. |

The validator gives the error `Custom Manager contains disallowed fields: <keys>` for other keys.

NOTE: The TypeScript types and the JSONata document name `currentDigestTemplate`. The list of allowed keys and the option catalogue do not contain it. Thus, the validator rejects `currentDigestTemplate` (Inference from `lib/config/validation.ts:L687-L703`).

**Validation rules.** For each custom manager, the validator checks these conditions:

- A `datasource` capture group, a `datasource` query field or `datasourceTemplate` exists.
- A `currentValue` or `currentDigest` capture group or query field exists, or `currentValueTemplate` exists.
- A `depName` or `packageName` capture group or query field exists, or one of the two templates exists.

For `regex`, the validator looks for the text `(?<field>` in `matchStrings`. For `jsonata`, it looks for the field name in the query text.

**Field resolution.** For each field of `validMatchFields`, the manager uses this order. The fields are `depName`, `packageName`, `currentValue`, `currentDigest`, `datasource`, `versioning`, `extractVersion`, `registryUrl`, `depType` and `indentation`.

1. If the template `<field>Template` exists, the manager compiles it. A compile error discards the dependency.
2. Else, if the capture group or query field has a value, the manager uses that value.

Then these field rules apply:

| Field | Rule |
| --- | --- |
| `registryUrl` | The value must parse as a URL. It becomes `registryUrls: [url]`. Else the manager logs and ignores it. |
| `datasource` | `migrateDatasource()` changes old datasource names to the current names. |
| `indentation` | `regex` keeps the value only if it is empty or white space. Else it sets `''`. `jsonata` has no such rule in the code. |
| `registryAliases` | The manager replaces an alias prefix in `registryUrls`. If there are no `registryUrls`, it replaces the prefix in `packageName`. If there is also no `packageName`, it sets `packageName` to `depName` with the replaced prefix. `depName` does not change. |

The template inputs are different for the two types:

- `regex`: the named capture groups, `packageFile` (the file name only) and `packageFileDir` (the directory relative to the repository root).
- `jsonata`: the fields of the query result only.

A dependency without a name, a version and a datasource fails `isValidDependency()`. The manager logs it at trace level and discards it.

**Regex strategies.** `matchStringsStrategy` controls how `regex` combines the `matchStrings`:

| Strategy | Behavior | `replaceString` |
| --- | --- | --- |
| `any` (default) | Applies each regex to the full file. Each match becomes one dependency. | The full match. |
| `combination` | Applies all regexes to the full file. It merges the groups of all matches into one dependency. A later group overwrites an earlier group. | The last match that has a `currentValue` or `currentDigest` group. |
| `recursive` | Applies the first regex to the file. Applies each next regex to each match of the regex before it. Each match of the last regex becomes one dependency with the merged groups. | The text of the last match. |

**JSONata behavior.** The `jsonata` manager does these steps:

1. It parses the file with the parser for `fileFormat`. A parse error logs at debug level and returns `null`.
2. It evaluates each query. An evaluation error logs a warning, and the manager goes to the next query.
3. It skips an empty result. It checks the result against a schema: one object or an array of objects with optional string fields. A schema failure logs a warning, and the manager goes to the next query.
4. It builds the dependencies with the field resolution above.

**Defaults.** Both custom managers have `defaultConfig: { pinDigests: false }`, `supportedDatasources: ['*']` and `categories: ['custom']`. If a dependency has no versioning, Renovate uses `semver-coerced`.

**Limits.** `regexMatchAll()` stops after 10000 iterations for each regex. It logs `Max iterations reached for matchStrings`. Renovate uses the RE2 engine if it loads. If the environment variable `RENOVATE_X_IGNORE_RE2` has a value, or RE2 does not load, Renovate uses the JavaScript `RegExp` engine.

**Failure modes.** A file without dependencies returns `null`. A custom manager does not export `updateArtifacts` or `updateDependency`. Thus, the engine uses `doAutoReplace()` and does not update lock files (Inference from Section 4.5).

Sources: renovate/lib/config/options/index.ts:L3602-L3753, renovate/lib/config/validation.ts:L686-L755, renovate/lib/config/validation-helpers/utils.ts:L84-L200, renovate/lib/modules/manager/custom/utils.ts:L6-L93, renovate/lib/modules/manager/custom/regex/index.ts:L19-L86, renovate/lib/modules/manager/custom/regex/strategies.ts:L18-L123, renovate/lib/modules/manager/custom/regex/utils.ts:L17-L118, renovate/lib/modules/manager/custom/jsonata/index.ts:L12-L74, renovate/lib/modules/manager/custom/jsonata/utils.ts:L17-L123, renovate/lib/modules/manager/custom/jsonata/schema.ts:L3-L20, renovate/lib/modules/manager/custom/regex/readme.md, renovate/lib/modules/manager/custom/jsonata/readme.md, renovate/lib/util/regex.ts:L16-L31

## 4.7 Datasource interface and lookup

**Purpose.** A datasource gets the list of released versions of a package from a registry. Some datasources also return the digest of a version.

**Interface members.** `DatasourceApi` is in `lib/modules/datasource/types.ts:L180-L251`. The base class `Datasource` (`datasource.ts`) gives the defaults.

| Member | Required | Base class default | Function |
| --- | --- | --- | --- |
| `id` | yes | constructor argument | Datasource name. |
| `getReleases(GetReleasesConfig)` | yes | abstract | Returns `ReleaseResult` or `null` for one registry. |
| `getDigest(DigestConfig, newValue?)` | no | not present | Returns a digest. `newValue` can be `undefined`. |
| `getDefaultRegistryUrls(packageName)` | yes | returns `undefined` | Default registries for the package. |
| `supportsCustomRegistry(packageName)` | yes | returns `true` | Tells if configured registry URLs apply. |
| `registryStrategy` | yes | `first` | `first`, `hunt` or `merge`. |
| `defaultVersioning` | no | `undefined` | Versioning id for the dependencies of this datasource. |
| `defaultConfig` | no | `undefined` | Configuration that Renovate applies to the dependencies of this datasource. |
| `releaseTimestampSupport` | yes | `false` | Tells if releases have a timestamp. |
| `releaseTimestampNote` | no | `undefined` | Documentation text. |
| `sourceUrlSupport` | yes | `none` | `package`, `release` or `none`. |
| `sourceUrlNote` | no | `undefined` | Documentation text. |
| `caching` | no | `undefined` | If `true`, the datasource index caches the results. The datasource must set `isPrivate`. |
| `postprocessRelease(config, release)` | no | not present | Adds data to the selected release, or rejects it with `'reject'`. |

NOTE: `DatasourceApi` has no `defaultRegistryUrls` or `customRegistrySupport` property. The methods `getDefaultRegistryUrls(packageName)` and `supportsCustomRegistry(packageName)` give these values for each package. Some classes keep a `static defaultRegistryUrls` array for their own use.

**Inputs.** `getReleases()` receives `GetReleasesConfig`: `packageName`, `registryUrl`, `currentValue`, `constraints`, `constraintsVersioning`, `constraintsFiltering`, `customDatasources` and `datasource`. The datasource sees one registry URL only.

**Outputs.** `ReleaseResult` has `releases` and optional `tags`, `sourceUrl`, `sourceDirectory`, `homepage`, `changelogUrl`, `changelogContent`, `registryUrl`, `isPrivate`, `deprecationMessage`, `replacementName`, `replacementVersion`, `mostRecentTimestamp`, `isAbandoned` and `respectLatest`. Each `Release` has `version` and optional fields, for example `releaseTimestamp`, `isDeprecated`, `isStable`, `newDigest`, `constraints`, `sourceUrl` and `registryUrl`.

**Errors in the base class.** `handleGenericErrors()` throws an `ExternalHostError` again. It changes an `HttpError` with a rate limit or a server error into an `ExternalHostError`. It throws other errors again.

**Lookup behavior.** `getPkgReleases(config)` in `lib/modules/datasource/index.ts` uses this order:

1. If `datasource` is absent, `getRawPkgReleases()` gives the error `no-datasource`. If `packageName` is absent, it gives `no-package-name`. `getPkgReleases()` then returns `null`.
2. It looks in a memory cache for this run. The key has the datasource, the package name, `registryStrategy` and the three registry URL inputs. Parallel lookups share one promise.
3. If the datasource is unknown, it logs a warning and returns `null`. A name `custom.<name>` selects the `custom` datasource.
4. For `npm`, it sets the `npmrc` and resolves the registry from it, if `registryUrls` is empty.
5. It resolves the registry URLs. See the next list.
6. It selects the strategy: the `registryStrategy` of the dependency, else the strategy of the datasource.
7. If there is no URL, it calls `getReleases()` without a registry URL. Else it applies the strategy.
8. `HOST_BLOCKED` and `HOST_DISABLED` errors return `null`. An `ExternalHostError` goes to the caller. Other errors log at debug level and return `null`.
9. An empty result returns `null`. Else it adds metadata and removes URL credentials. If the configuration has `replacementName` and `replacementVersion`, it adds both to the result.
10. It applies the filters in this order: `extractVersion`, `versionCompatibility`, valid versions, sort and deduplicate, and `constraintsFiltering`.

Registry URL resolution (`resolveRegistryUrls()`, `index.ts:L376-L428`):

1. If `supportsCustomRegistry(packageName)` is `false`, it ignores all configured URLs. If one of the three inputs has entries, it logs `Custom registries are not allowed for this datasource and will be ignored` at warn level. It returns the datasource defaults.
2. If `registryUrls` has entries, it returns them.
3. Else, it uses `defaultRegistryUrls` from the configuration, or the datasource defaults. It appends `additionalRegistryUrls`. If both default lists are empty, it returns an empty list, and `additionalRegistryUrls` has no effect.
4. For the URLs of step 2 and step 3, it moves URL credentials into host rules. It also removes the slash at the end of each URL. A `custom` URL template keeps its credentials until compile time.

**Registry strategies.**

| Strategy | Behavior | Errors |
| --- | --- | --- |
| `first` | Queries only the first URL. It logs a warning if there are more URLs. | As the first registry returns them. |
| `hunt` | Queries the URLs in order. It returns the first result that is not `null`. | An `ExternalHostError` stops the hunt. If no registry gives a result, the last other error goes to the caller. |
| `merge` | Queries all URLs. It appends all releases and moves `registryUrl` to each release. For `release` and `latest`, it keeps the greater tag. It keeps the first release of each version. | An `ExternalHostError` does not stop the merge. If no registry gives a result, the function throws the `ExternalHostError`. If there was no `ExternalHostError`, it throws the last other error. |

NOTE: The comment for `merge` in `types.ts:L169-L177` does not agree with the code at `index.ts:L234-L349`. The comment says that an `ExternalHostError` stops the merge. The code continues with the next registry. The comment also says that the values of later registries win for the same tag. The code keeps the greater version for `release` and `latest`. The code wins.

**Package cache.** `getRegistryReleases()` caches the result of each registry in the namespace `datasource-releases-<id>`. The key is the registry URL and the package name. It caches if `caching` is `true` and the result is not `isPrivate`. It always caches if the global option `cachePrivatePackages` is `true`. The TTL is 15 minutes, unless `cacheTtlOverride` sets another value.

**Digests.** `supportsDigests(datasource)` returns `true` if `'getDigest' in datasource`. `getDigest()` uses `replacementName` if it exists, else `packageName`. It uses the `registryUrl` of the lookup result, else the first resolved URL.

**Default versioning.** `getDefaultVersioning(datasource)` returns `defaultVersioning` of the datasource. If it is absent or the datasource is unknown, it returns `semver-coerced`.

**Configuration surface.** These options control the lookup:

- `registryUrls` and `defaultRegistryUrls` (default `null`).
- `extractVersion` and `versionCompatibility`.
- `constraintsFiltering` (`none` or `strict`, default `none`).
- The global option `cachePrivatePackages` (default `false`).

`registryStrategy` and `additionalRegistryUrls` are not configuration options. Only a manager can set them on a dependency or a package file.

**Limits.** 19 of the 85 datasources support digests. 19 datasources do not accept custom registries. Appendix B, Table B.4, lists the values.

Sources: renovate/lib/modules/datasource/types.ts:L13-L251, renovate/lib/modules/datasource/datasource.ts:L36-L188, renovate/lib/modules/datasource/index.ts:L111-L176, renovate/lib/modules/datasource/index.ts:L178-L349, renovate/lib/modules/datasource/index.ts:L376-L428, renovate/lib/modules/datasource/index.ts:L442-L639, renovate/lib/modules/datasource/common.ts:L22-L67, renovate/lib/modules/datasource/common.ts:L82-L260, renovate/lib/util/cache/package/index.ts:L38-L46, renovate/lib/config/options/index.ts:L1671-L1681, renovate/lib/config/options/index.ts:L4027-L4033

## 4.8 Custom datasources

**Purpose.** A custom datasource reads version data from any HTTP(S) endpoint or local file. It changes the data into a `ReleaseResult` with JSONata.

**Configuration surface.** `customDatasources` is an object (experimental, issue 23286, default `{}`, mergeable). Each key is a datasource name. A dependency selects it with `datasource: "custom.<name>"`.

| Field | Default | Values |
| --- | --- | --- |
| `defaultRegistryUrlTemplate` | `''` | URL template. `file://` reads a file from the repository. |
| `format` | `json` | `html`, `json`, `plain`, `toml`, `yaml` |
| `transformTemplates` | `[]` | JSONata expressions. Renovate applies them in order. |

**Behavior.** The `custom` datasource does these steps:

1. It removes `custom.` from the datasource name and finds the configuration. If there is none, it returns `null`.
2. It selects the URL template: the `registryUrl` of the dependency, else `defaultRegistryUrlTemplate`. If there is none, it returns `null`.
3. It compiles the URL and each transform template with Handlebars. The inputs are `packageName` and `currentValue`.
4. It reads the data. A `file://` URL reads a local file. Else the fetcher of `format` makes the HTTP request.
5. It evaluates each JSONata expression on the result of the previous one. An invalid expression or an evaluation error logs a warning one time and returns `null`.
6. It checks the result against the schema. A failure logs at debug level and returns `null`.

| Format | Fetcher behavior |
| --- | --- |
| `json` | Parses the body as JSON. |
| `plain` | Makes one `{ "version": <line> }` release for each line of the body. |
| `html` | Makes one release for each `href` of an `a` element. It also reads links inside `pre` elements. It sends `Accept: text/html`. |
| `yaml` | Parses the body as YAML. |
| `toml` | Parses the body as TOML. |

**Output schema.** The result must have `releases`. Each release has `version` and the optional fields `isDeprecated`, `releaseTimestamp`, `sourceUrl`, `sourceDirectory`, `changelogContent`, `changelogUrl`, `digest` and `isStable`. Renovate copies `digest` to `newDigest`. The top level can also have `tags`, `sourceUrl`, `sourceDirectory`, `changelogUrl` and `homepage`.

**Interfaces.** `supportsCustomRegistry()` returns `true`. `getDigest()` always returns `null`. The digest can only come from `digest` in the releases.

Sources: renovate/lib/config/options/index.ts:L793-L804, renovate/lib/config/options/index.ts:L326, renovate/lib/config/options/index.ts:L1660, renovate/lib/config/options/index.ts:L2760, renovate/lib/config/types.ts:L504-L517, renovate/lib/modules/datasource/custom/index.ts:L15-L111, renovate/lib/modules/datasource/custom/utils.ts:L9-L73, renovate/lib/modules/datasource/custom/schema.ts:L4-L31, renovate/lib/modules/datasource/custom/formats/index.ts, renovate/lib/modules/datasource/custom/formats/plain.ts, renovate/lib/modules/datasource/custom/formats/html.ts, renovate/lib/modules/datasource/custom/readme.md

## 4.9 Versioning interface

**Purpose.** A versioning scheme answers questions about version strings. Examples: is a string a version or a range, does a version match a range, and what is the new range after an update.

**Module exports.** Each versioning module exports `id`, `displayName`, `urls`, `supportsRanges`, `supportedRangeStrategies` (if ranges exist) and `api`. `api` is an object or a class (`VersioningApiConstructor`).

**Interface members.** `VersioningApi` is in `lib/modules/versioning/types.ts:L46-L186`.

| Group | Member | Required | Function |
| --- | --- | --- | --- |
| Validation | `isValid(input)` | yes | Tells if the input is a version or a range. |
| Validation | `isVersion(input)` | yes | Tells if the input is a version. `isValid && !isVersion` means a range. |
| Validation | `isSingleVersion(input)` | yes | Tells if the input matches one version only, for example `=1.2.3` or `[1.2.3]`. Renovate uses it to pin. |
| Validation | `isStable(version)` | yes | Tells if the version is stable. |
| Validation | `isCompatible(version, current?)` | yes | Tells if the version is a valid update for the current one. For Docker, `1.2.4-alpine` is not compatible with `1.2.3`. |
| Validation | `isBreaking(current, version)` | no | Tells if the update can break, independent of `updateType`. |
| Parts | `getMajor()`, `getMinor()`, `getPatch()` | yes | Return the number or `null`. |
| Compare | `equals()`, `isGreaterThan()`, `sortVersions()` | yes | Compare two versions. `sortVersions` returns `-1`, `0` or `1`. |
| Compare | `isLessThanRange(version, range)` | no | Tells if the version is below all versions of the range. |
| Compare | `isSame(type, a, b)` | no | Compares the `major`, `minor` or `patch` part. |
| Ranges | `matches(version, range)` | yes | Tells if the version satisfies the range. |
| Ranges | `getSatisfyingVersion(versions, range)`, `minSatisfyingVersion(versions, range)` | yes | Return the highest or the lowest version in the range. |
| Ranges | `getNewValue(NewValueConfig)` | yes | Returns the new value for `currentValue`, `rangeStrategy`, `currentVersion`, `newVersion`, `isReplacement` and `allVersions`. |
| Ranges | `getPinnedValue(newVersion)` | no | Returns the pinned form. |
| Ranges | `subset(subRange, superRange)`, `intersects(subRange, superRange)` | no | Compare two ranges. `subset` can return `undefined`. |
| Other | `valueToVersion(version)` | no | Changes a value into a version. |
| Other | `allowUnstableMajorUpgrades` | no | Allows updates between unstable versions of one major version. |

**Selection.** The lookup sets `config.versioning ??= getDefaultVersioning(config.datasource)`. Thus, the order is the `versioning` of the dependency, then the datasource default, then `semver-coerced`. The versioning string has the form `<id>` or `<id>:<config>`. The schema splits at the first `:`. If the module is a class, the schema calls `new <class>(config)`. A constructor error goes to the caller. Three schemes are classes: `hermit`, `nixpkgs` and `regex`.

**Range strategies.** The `RangeStrategy` type has the values `auto`, `bump`, `future`, `pin`, `replace`, `update-lockfile`, `in-range-only` and `widen`. The option `rangeStrategy` allows all values except `future`. The default is `auto`. Section 4.4 gives the resolution of `auto`.

For vulnerability alerts, `resolveRangeStrategy()` changes the result:

- `update-lockfile` without `lockedVersion` becomes `bump`.
- A dependency without `currentValue` but with `lockedVersion` gets `update-lockfile`.

NOTE: `supportsRanges` and `supportedRangeStrategies` are documentation metadata. A search found them only in `tools/docs/versioning.ts` and a spec file. The lookup does not check `rangeStrategy` against them (Inference).

**Limits.** 29 of the 58 schemes set `supportsRanges = true`. Appendix B, Table B.5, lists the values.

Sources: renovate/lib/modules/versioning/types.ts:L33-L188, renovate/lib/modules/versioning/index.ts:L8-L39, renovate/lib/modules/versioning/schema.ts:L8-L39, renovate/lib/types/versioning.ts:L1-L9, renovate/lib/config/options/index.ts:L2232-L2248, renovate/lib/workers/repository/process/lookup/index.ts:L87, renovate/lib/workers/repository/process/lookup/range-strategy.ts:L9-L31, renovate/docs/usage/modules/versioning/index.md

## 4.10 Artifact updates and tool installation

**Purpose.** `updateArtifacts` often runs a third-party tool, for example `npm` or `go`. The exec layer in `lib/util/exec/` runs these tools. It also gets and installs the correct tool version.

**Interface.** Managers call `exec(cmd, opts)`. `cmd` is a string, an array of strings, or an array of `CommandWithOptions` (`command`, `ignoreFailure`, `shell`). `ExecOptions` has these fields:

| Field | Function |
| --- | --- |
| `cwd`, `cwdFile` | Directory of the child process. `cwdFile` selects the directory of that file in `localDir`. The default is `localDir`. |
| `env`, `extraEnv` | Environment for the child process. See the environment rules below. |
| `docker` | Docker options (`volumes`, `envVars`, `cwd`). Only `binarySource=docker` reads it. |
| `toolConstraints` | List of `{ toolName, constraint }` for the tools to install. |
| `preCommands` | Commands before the main commands. |
| `timeout`, `maxBuffer`, `input`, `shell`, `ignoreStdout`, `redactOutput` | Child process controls. |

**Binary source.** The global option `binarySource` selects the method. The default is `install`.

| Value | Behavior |
| --- | --- |
| `global` | Runs the tools from `PATH`. Renovate ignores `toolConstraints` and logs this one time. |
| `install` (default) | If Renovate runs in a Containerbase environment and all tools are in `allToolConfig`, it adds `install-tool <tool> <version>` commands before the main commands. Else it acts as `global`. |
| `hermit` | Finds `bin/hermit` in the directory of the command or a parent directory. Runs `./hermit env -r` there and merges the output into the child environment. If there is no `bin/hermit`, it throws `hermit not found for <cwd>`. |
| `docker` (deprecated) | Runs the commands in a sidecar container. The documentation marks this mode as deprecated. The `docker*` options carry the deprecation message. |

```mermaid
flowchart TD
  E["exec(cmd, opts)"] --> Q1{"binarySource is docker<br>and opts.docker is set?"}
  Q1 -- yes --> DK["docker run --rm with dockerSidecarImage:<br>install-tool, preCommands, cmd"]
  Q1 -- no --> Q2{"binarySource is install,<br>Containerbase is present and<br>all tools are in allToolConfig?"}
  Q2 -- yes --> IN["install-tool commands,<br>then preCommands, then cmd"]
  Q2 -- no --> Q3{"binarySource is hermit?"}
  Q3 -- yes --> HE["add ./hermit env -r output<br>to the environment, run cmd"]
  Q3 -- no --> GL["run cmd with the tools on PATH"]
```

NOTE: `exec()` adds `preCommands` only on the `docker` and the dynamic `install` paths. On the `global` and `hermit` paths, it runs only `cmd` (code fact at `lib/util/exec/index.ts:L117-L165`).

**Behavior of `exec()`.** The function does these steps:

1. For `binarySource` `docker` or `install`, it sets `CONTAINERBASE_CACHE_DIR` to `containerbaseDir`.
2. It builds the child options. The timeout is `opts.timeout`, else `executionTimeout` minutes. The default `maxBuffer` is 10 MiB (`10 * 1024 * 1024`).
3. It selects the path of the diagram above.
4. For each command, it removes an old sidecar container first (`docker` only). Then it runs the command.
5. If an install command fails, it clears the memory of the active tool versions.
6. If a command stops with `SIGTERM`, it throws `TEMPORARY_ERROR`. This stops the run.
7. It throws other errors to the manager. The helper `artifactErrorResult()` reports `stderr`, else `stdout`, else the error message as an artifact error.

**Tool version resolution.** A manager gets the constraint for a tool from `resolveToolConstraint(config, toolName, derive?)`. The order is:

1. `constraints[toolName]` from the configuration.
2. The result of `derive()`, which reads the updated package files.
3. `extractedConstraints[toolName]` from the extract of the base branch.
4. `sharedConstraints[toolName]` from a version manager such as `mise`. It wins over step 2 or step 3 if it is inside that range. If step 2 and step 3 give no value, it is the result. It never wins over step 1.

An empty string counts as not set. The lint rule `renovate/prefer-resolve-tool-constraint` stops managers from direct reads of these fields.

Then `resolveConstraint()` in `containerbase.ts` selects the version:

1. If the constraint is not valid for the tool versioning, it logs `Invalid tool constraint` and ignores the constraint.
2. If the constraint is a single version, it returns that version without the `=` characters at the start.
3. It gets the tool releases with the datasource of `allToolConfig`. If a parent tool has a version, it first requests releases with `constraintsFiltering: 'strict'` against that parent. If no release is compatible, it uses all releases.
4. If there are no releases, it throws `No tool releases found.`
5. It returns the highest stable release that matches. A release is stable only if the versioning says so and it is not greater than `tags.latest`.
6. Else, it returns the highest release that matches.
7. Else, it returns the last release of the list with a warning.

NOTE: In step 7, the code logs `using latest stable version` if a stable release exists. But it returns the last release of the full list (`containerbase.ts:L410-L425`).

`generateInstallCommands()` resolves the tools in list order. A parent tool, for example `node` for `npm`, comes first. With `binarySource=install`, Renovate does not repeat `install-tool` for a tool version that is active. The memory key also has the active parent version.

**Docker sidecar command.** With `binarySource=docker`, the command has this form:

```text
docker run --rm [-i] --name=<dockerChildPrefix>sidecar --label=<dockerChildPrefix>child
  [--user=<dockerUser>] [<dockerCliOptions>]
  -v "<localDir>":"<localDir>" -v "<cacheDir>":"<cacheDir>" [-v "<containerbaseDir>":"<containerbaseDir>"]
  -e <VAR> ... -w "<cwd>" <dockerSidecarImage>
  bash -l -c '<install-tool ...> && <preCommands> && <cmd>'
```

Renovate adds the `containerbaseDir` volume only if `containerbaseDir` is not inside `cacheDir`. Renovate runs `docker pull` one time for each image. At the start of each repository, Renovate removes old containers with the child label.

**Child process environment.** Section 5.9 gives the sources of the child environment and their order. `getChildEnv()` applies the `env` of the call last, so it wins over all other sources. The `allowedEnv` filter also keeps a repository variable if the self-hosted configuration supplied the same value.

With `binarySource=docker`, Renovate gives these variable names to the container with `-e <name>`:

- `CI`, and the keys of `extraEnv`, `customEnvVariables` and the repository `env` that have a value.
- The `docker.envVars` of the call.
- `CONTAINERBASE_CACHE_DIR`.

**Configuration surface.** These options control the exec layer. All are global unless the table says "repository".

| Option | Type | Default | Note |
| --- | --- | --- | --- |
| `binarySource` | `string` | `install` | `global`, `docker`, `install`, `hermit` |
| `containerbaseDir` | `string` | none | If empty, Renovate makes a subdirectory of `cacheDir`. |
| `dockerSidecarImage` | `string` | `ghcr.io/renovatebot/base-image:14.1.1` | Deprecated with `binarySource=docker`. |
| `dockerChildPrefix` | `string` | `renovate_` | Deprecated with `binarySource=docker`. |
| `dockerUser` | `string` | `12021` | Deprecated with `binarySource=docker`. |
| `dockerCliOptions` | `string` | none | Deprecated with `binarySource=docker`. |
| `executionTimeout` | `integer` | `15` | Minutes for each child process. |
| `constraints` (repository) | `object` | `{ ghActionsLock: 'v0.5.1' }` | Tool and language constraints. |
| `constraintsFiltering` (repository) | `string` | `none` | `none` or `strict` |
| `toolSettings` (repository) | `object` | Sub-option defaults: `jvmMaxMemory: 512`, `pnpmMinimumReleaseAgeExcludeSecurityUpdates: false` | The global value is the upper limit. |

For `toolSettings`, a repository value cannot be higher than the global `jvmMaxMemory` or `nodeMaxMemory`. Renovate sets the JVM memory values to 512 or more. If the global configuration sets `pnpmMinimumReleaseAgeExcludeSecurityUpdates` to `false`, a repository cannot set it to `true`.

Section 5.9 gives `exposeAllEnv`, `allowedEnv` and `customEnvVariables`. Section 5.5 gives `allowScripts`, `allowedUnsafeExecutions` and the repository option `ignoreScripts`.

**Tools.** `allToolConfig` has 48 tools that Renovate can install. Appendix B, Table B.6, lists them with their datasources.

**Failure modes.** If no tool release matches, the exec layer can install an unstable version (step 7 above). If the Docker daemon is not reachable, Renovate logs `No docker daemon found`. `ENOMEM` during container cleanup throws `SYSTEM_INSUFFICIENT_MEMORY`. Section 5 gives the security effects of `exposeAllEnv`, `allowScripts` and `allowedUnsafeExecutions`.

**Edition differences.** The Mend CE documentation gives a default image for `binarySource=install` and a "full" image with the tools for `binarySource=global`. By default, the CE chart renders the tag `15.12.0-full`, and the EE chart pins the worker image `15.12.0-full` by digest. Section 6.3, Section 6.15, Section 7.1 and Section 7.17 give the images and the read-only volumes.

Sources: renovate/lib/util/exec/types.ts:L155-L257, renovate/lib/util/exec/index.ts:L35-L264, renovate/lib/util/exec/index.ts:L276-L357, renovate/lib/util/exec/env.ts:L5-L82, renovate/lib/util/exec/utils.ts:L15-L46, renovate/lib/util/exec/hermit.ts:L10-L51, renovate/lib/util/exec/containerbase.ts:L28-L489, renovate/lib/util/exec/docker/index.ts:L18-L272, renovate/lib/modules/manager/util.ts:L66-L195, renovate/lib/workers/repository/init/filter-allowed-env.ts:L17-L45, renovate/lib/workers/repository/init/merge.ts:L544-L556, renovate/lib/workers/repository/init/merge.ts:L733, renovate/lib/config/options/index.ts:L724-L842, renovate/lib/config/options/index.ts:L1595-L1600, renovate/lib/config/options/index.ts:L3239-L3263, renovate/lib/config/options/index.ts:L4044-L4093, renovate/docs/usage/self-hosted-configuration.md:L327-L348 (`binarySource`), renovate-ce-ee/docs/installation-helm.md:L3-L12, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L4, renovate-ce-ee/helm-charts/mend-renovate-ce/templates/deployment.yaml:L49, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L428-L431

## 4.11 Contract for a new module

**Purpose.** `docs/development/adding-a-package-manager.md` gives the rules for a contributor who adds a manager. This subsection lists the rules that change the behavior.

**Code layout.** Managers are in `lib/modules/manager/*`. Datasources are in `lib/modules/datasource/*`. Versioning schemes are in `lib/modules/versioning/*`. General logic is in `lib/workers/*`.

**Rules for managers.** The document gives these rules:

- Implement `extractPackageFile`, unless the manager needs `extractAllPackageFiles`.
- If the manager implements `extractAllPackageFiles`, it must also export `updateDependency` or `extractPackageFile`.
- Extract all dependencies of a file. Give a `skipReason` for a value that the manager does not support.
- Return `null` for a file that is not a package file or has no dependencies.
- Use `updateDependency` only if the standard replace method cannot work.
- Return `{ content, updatedOutOfBand: true }` if the change also went to the checkout on disk. The `git-submodules` manager does this.
- Update the package file and its lock file in the same commit.
- Let the package manager tool update the lock file. Change a lock file format directly only as a last resort.
- Add a new tool to Containerbase first.
- For lock file maintenance, prefer `<tool> update`, because it keeps platform-specific data. If the manager deletes the lock file and runs `<tool> install`, the new lock file does not have that data.
- Return `lockedVersion` from extract if a lock file exists. Without it, lock-file-only updates cannot work. `lockedVersion` alone does not give lock-file-only updates. `updateArtifacts` must also handle upgrades with `isLockFileUpdate=true`.
- The document recommends `updateLockedDependency` for each manager that supports `rangeStrategy=update-lockfile`. The simple form returns `already-updated` or `unsupported`.

**Documentation metadata.** Put `knownDepTypes` and `supportsDynamicDepTypesNote` in `dep-types.ts`. Set `prettyDepType` only if the manager sets it on the upgrade.

Sources: `renovate/docs/development/adding-a-package-manager.md`

## 4.12 Edition differences for modules

The Mend self-hosted documentation calls the Worker "a wrapper on Renovate CLI". Thus, the self-hosted editions use the CLI modules (Inference). The editions limit the platforms that they connect to. Section 6, Section 7 and Section 8 give the details of each edition.

| Edition | Platforms | Source |
| --- | --- | --- |
| Renovate CLI (OSS) | All 11 platforms of Section 4.3. | `lib/modules/platform/api.ts` |
| Mend Renovate Community Edition and Enterprise Edition (self-hosted) | `MEND_RNV_PLATFORM` is `github`, `gitlab` or `bitbucket-server`. | `renovate-ce-ee/docs/configuration-options.md:L77` |
| Mend Renovate Cloud (Mend-hosted) | The sources do not agree. See the list below. | `renovate/docs/usage/mend-hosted/overview.md:L10-L13`, `renovate/docs/usage/mend-hosted/credentials.md:L5-L7`, https://docs.mend.io/renovate/latest/mend-renovate-cloud (accessed 2026-11-28) |

The sources give these Mend-hosted platform lists:

- `renovate/docs/usage/mend-hosted/overview.md:L10-L13` lists GitHub, GitLab, Bitbucket Cloud and Azure DevOps.
- The Mend page `mend-renovate-cloud` lists GitHub, GitLab.com, Bitbucket Cloud and Azure DevOps.
- `renovate/docs/usage/mend-hosted/credentials.md:L5-L7` names the Mend applications on GitHub, Bitbucket and Azure DevOps. It does not name GitLab.

Section 8.2 gives all sources of this conflict.

Other module facts for the editions:

- For managers, datasources and versioning schemes, the Mend documents that this section used give no edition limits. Not documented.
- For tool installation, see the edition note in Section 4.10. For Mend Renovate Cloud, `renovate/docs/usage/node.md:L37` names the Mend-hosted Renovate application as an example of `binarySource=install`. `install` is also the CLI default. Section 8.8 gives the hosted values.
- Bitbucket Cloud has no issues since 2026-08-24. Thus, the Dependency Dashboard does not work on Bitbucket Cloud in any edition (Inference from the platform document).

Sources: renovate/lib/modules/platform/api.ts, renovate-ce-ee/docs/configuration-options.md:L77, renovate-ce-ee/docs/overview.md:L5-L7, renovate-ce-ee/docs/overview.md:L58-L59, renovate/lib/modules/platform/bitbucket/readme.md, renovate/docs/usage/mend-hosted/overview.md:L10-L13, renovate/docs/usage/mend-hosted/credentials.md:L5-L7, renovate/docs/usage/node.md:L37, renovate/lib/config/options/index.ts:L724-L731 (`binarySource`), https://docs.mend.io/renovate/latest/mend-renovate-cloud (accessed 2026-11-28)

## 4.13 Ecosystem-specific behavior

**Purpose.** This subsection gives the behavior of the managers of each language ecosystem. It covers the datasources, the versioning, the artifact commands, the tool constraints, the credentials and the known limits.

**Facts in other places.** This subsection does not repeat these facts:

- Default file patterns: Appendix B, Table B.3-1.
- Supported datasources, lock file names and update functions of each manager: Appendix B, Table B.3-2.
- Default registry, strategy and default versioning of each datasource: Appendix B, Table B.4.
- Tool names and tool datasources for `binarySource=install`: Appendix B, Table B.6.
- The order of the tool constraint sources: Section 4.10. A configured `constraints` value always wins.
- The conversion of `hostRules` into package manager credentials: Section 5.4.
- The global gates `allowScripts`, `allowPlugins`, `allowedUnsafeExecutions` and `allowCustomCrateGitRegistries`: Section 5.5 and Section 5.14.
- The resolution of `rangeStrategy=auto`: Section 4.4 and Section 4.14.

**`postUpdateOptions` values.** The option is mergeable, and its default is `[]`. The table gives the 20 allowed values and their effects.

Table 4.13-1. `postUpdateOptions` values

| Value | Manager | Effect |
| --- | --- | --- |
| `bundlerConservative` | `bundler` | Adds `--conservative` to `bundler lock`. Bundler then updates only the named gem, not its subdependencies. |
| `composerWithAll` | `composer` | Uses `--with-all-dependencies` in place of `--with-dependencies`. |
| `composerNoMinimalChanges` | `composer` | Does not add `--minimal-changes`. Lock file maintenance never uses `--minimal-changes`. |
| `dotnetWorkloadRestore` | `nuget` | Runs `dotnet workload restore` before `dotnet restore`. |
| `gomodMassage` | `gomod` | Comments out `replace` directives before the `go` commands. Renovate restores them after the commands. |
| `gomodTidy` | `gomod` | Runs `go mod tidy`. |
| `gomodTidy1.17` | `gomod` | Runs `go mod tidy -compat=1.17`. |
| `gomodTidyE` | `gomod` | Runs `go mod tidy -e`. |
| `gomodTidyAll` | `gomod` | Also tidies each module that depends on the updated module through a local `replace`. It implies `gomodTidy`. |
| `gomodUpdateImportPaths` | `gomod` | Changes the import paths in Go source files for major updates. It uses the tool `mod`. |
| `gomodSkipVendor` | `gomod` | Stops the automatic vendor step. `gomodVendor` still forces the step. |
| `gomodVendor` | `gomod` | Always runs the vendor step, also without `vendor/modules.txt`. |
| `goGenerate` | `gomod` | Runs `go generate ./...`. It needs `goGenerate` in `allowedUnsafeExecutions`. |
| `helmUpdateSubChartArchives` | `helmv3` | Updates the subchart archives in the `charts` directory. |
| `kustomizeInflateHelmCharts` | `kustomize` | Inflates the updated Helm charts of the kustomization. |
| `npmDedupe` | `npm` | Adds `--prefer-dedupe` for npm 7 or later. For npm 6 or earlier, it runs `npm dedupe` after the install. |
| `npmInstallTwice` | `npm` | Runs each `npm install` command two times. |
| `pnpmDedupe` | `npm` (pnpm) | Runs `pnpm dedupe` after the lock file update. |
| `yarnDedupeFewer` | `npm` (Yarn) | Yarn 1 only: `npx yarn-deduplicate --strategy fewer`. |
| `yarnDedupeHighest` | `npm` (Yarn) | Yarn 1: `npx yarn-deduplicate --strategy highest`. Yarn 2.2.0 or later: `yarn dedupe --strategy highest`. |

### Bazel

**Managers.** `bazel-module` reads `MODULE.bazel` files (bzlmod). `bazel` reads legacy `WORKSPACE` files and `.bzl` files. `bazelisk` reads `.bazelversion`. The documentation states that Bazel support is on by default.

**`MODULE.bazel` declarations.** The `bazel-module` manager handles these declarations:

| Declaration | Behavior |
| --- | --- |
| `bazel_dep` | Renovate updates `version`. The `bazel` datasource looks up the module in the registries. |
| `git_override` | Renovate ignores the related `bazel_dep`. It updates `commit` to the newest commit of the primary branch of `remote`. The code uses the `github-tags` datasource. A remote that is not on GitHub gets the skip reason `unsupported-datasource`. |
| `single_version_override` | Renovate reads only `version` and `registry`. A `version` pins the module, and Renovate does not update it. A `registry` becomes the only registry for that module. |
| `archive_override`, `local_path_override` | Renovate ignores the related `bazel_dep`. It does not update these declarations, because they have no version. |
| `multiple_version_override` | Renovate ignores it. |
| `git_repository`, `new_git_repository` | Renovate reads `commit` and `tag`, and it uses the `github-tags` datasource. The documentation limits `remote` to `https://github.com/<owner>/<repo>.git`. Other remotes get the skip reason `unsupported-datasource`. |
| `maven.install`, `maven.artifact` | The extension variable must start with `maven`. The dependencies use the `maven` datasource and the `gradle` versioning. |
| `oci.pull` | The readme states that the extension variable must be `oci`. The code accepts each name that starts with `oci`. The dependencies use the `docker` datasource. |
| `pull` of `rules_img` | The variable must come from `use_repo_rule` with `@rules_img//img:pull.bzl`. Renovate updates the image tag and digest with the `docker` datasource. |
| `crate.spec` | The extension variable must start with `crate`. A `version` uses the `crate` datasource. A `git` value uses `github-tags`, `gitlab-tags`, `git-tags` or `git-refs`. A `path` value gets the skip reason `path-dependency`. |

With `git_override`, `single_version_override`, `archive_override` or `local_path_override`, the `version` of the `bazel_dep` is optional.

**Registries.** The `bazel` datasource uses the `hunt` strategy and the `bazel-module` versioning. Renovate reads the `--registry` values of the `.bazelrc` files of the workspace with these rules:

- It uses all `--registry` values. It also reads the files that an `import` or `try-import` line names.
- It skips an import that is not a local path.
- It ignores a value of a Bazel configuration, for example `build:ci --registry=...`.
- It queries the registries in the order of the lines. In the documentation example, the values of an imported file come before the later lines.
- Without a value, it uses the Bazel Central Registry. Table B.4 gives the URL.

**Lock file.** `bazel-module` updates `MODULE.bazel.lock` with `bazel mod deps --lockfile_mode=update`. The command runs only if all these conditions are true:

1. `MODULE.bazel.lock` exists next to `MODULE.bazel`. Else Renovate skips the step.
2. `allowedUnsafeExecutions` contains `bazelModDeps`. Else Renovate logs a warning one time and does not change the lock file. The page `bazel.md` does not give this condition. The manager readme and the code give it.
3. Bazelisk is on `PATH`, or `binarySource=install` installs it. Bazelisk selects the Bazel version from `.bazelversion`.

For lock file maintenance, Renovate deletes the lock file before the command. A command error gives an artifact error for `MODULE.bazel.lock`.

**Legacy `WORKSPACE` rules.** The `bazel` manager extracts these rules: `container_pull`, `oci_pull`, `git_repository`, `go_repository`, `maven_install`, `http_archive` and `http_file`. A name with a `_` prefix counts as the same rule. The code also accepts `new_git_repository`.

| Rule | Conditions in the documentation | Lookup |
| --- | --- | --- |
| `git_repository` | `name`, a GitHub `remote` and a SemVer `tag`. | The documentation names the GitHub tags. The code uses `github-releases` for a `tag` and `github-tags` for a `commit` only. |
| `http_archive`, `http_file` | `name`, a `url` of the form `https://github.com/<owner>/<repo>/releases/download/<semver>/<repo>.tar.gz`, and `sha256`. | GitHub releases. The code also accepts GitHub `archive` URLs (`github-tags`) and `gitlab.com` archive URLs. |
| `maven_install` | None. | `maven` datasource with the `gradle` versioning. A `packageRules` entry can set `versioning: "maven"`. |

For `http_archive` and `http_file`, `updateArtifacts` downloads the new archive and computes the new `sha256`. It caches the hash in the cache namespace `url-sha256` for 3 days. If no URL gives a hash, Renovate records an artifact error. It returns these errors only if the file did not change.

NOTE: `supportedDatasources` of `bazel` lists `docker`, `github-releases`, `github-tags` and `go`. The rule files also set `maven`, `gitlab-tags` and `gitlab-releases`. Section 4.4 describes `supportedDatasources`.

**Credentials.** `bazel.md` gives no credential rules for Bazel registries. Not documented. Section 5.4 gives the general host rule match.

**Limits.** The documentation asks for contributions for other patterns.

### Bicep

**Managers.** `bicep` reads `.bicep` files. It updates the API version of a `resource` declaration, for example `'Microsoft.Storage/storageAccounts@2022-05-01'`.

**Datasource and versioning.** The `azure-bicep-resource` datasource reads the index `https://raw.githubusercontent.com/Azure/bicep-types-az/main/generated/index.json`. Its default versioning is `azure-rest-api`. The changelog URL has the form `https://learn.microsoft.com/en-us/azure/templates/<namespace>/change-log/<type>#<version>`.

**Artifacts.** The manager has no `updateArtifacts`. Renovate changes only the version string in the file (Inference from Section 4.5).

**Credentials.** Not documented.

**Limits.** Renovate does not support these items. The documentation lists them as future work:

- The API version of a nested resource, for example `resource blobServices 'blobServices@2022-05-01'` inside its parent resource.
- `module` versions: public registry, private registry, template specs and module aliases.

### Docker and OCI images

**Managers.** Many managers set the `docker` datasource. The `docker` category contains `buildpacks`, `devcontainer`, `docker-compose`, `dockerfile` and `quadlet`. `docker.md` also names CircleCI files, Kubernetes manifests and Ansible files. Table B.3-2 gives all managers with the `docker` datasource.

**Extraction.** A manager finds the image references, for example the `FROM` lines of a `Dockerfile`. If a tag looks like a version, Renovate looks for updates in the registry. Examples are `1`, `1.1`, `1.1.0` and `1-onbuild`.

**Versioning rules.** The `docker` datasource uses the `docker` versioning. These rules apply:

- Renovate keeps the precision of the tag. `myimage:1.1` gets `1.2` or `1.3`, not `1.2.0`. Renovate cannot change an imprecise tag into a precise tag.
- The text after the first hyphen is a compatibility suffix, not a prerelease. `1.2.0-alpine` gets `1.2.1-alpine`, but never `1.2.1` or `1.2.1-stretch`.
- The `docker` versioning has no ranges. A tag `12.15` is a separate tag. It is not the range `12.15.x`.
- Renovate ignores tags that look like a Git commit hash.
- Renovate knows the Ubuntu code names and offers the latest LTS release. Use the first word of the name in lowercase, for example `noble`.
- Renovate knows the Debian code names and offers the latest stable release. It also knows dated tags, for example `bookworm-20230816`. The code name must be in lowercase.
- If an image does not follow these conventions, set `versioning` in `packageRules`. The documentation names `semver`, `pep440`, `loose` and `regex`.

`config:recommended` extends `workarounds:all`. This preset has versioning rules for some images, for example `workarounds:nodeDockerVersioning` and `workarounds:ubuntuDockerVersioning`. Section 3.10 lists the presets.

**Digests.** The documentation recommends digest pins, because the content of a tag can change. A pin keeps the tag for readability, for example `node:14.15.1@sha256:...`. After the pin, Renovate makes a pull request when the digest of the tag changes. Section 2.13 gives the update types `pin`, `pinDigest` and `digest`.

| Preset or option | Effect |
| --- | --- |
| `pinDigests` | Default `false`. |
| `docker:pinDigests` | Sets `pinDigests: true` for the `docker` datasource. A second rule sets `false` for `argocd`, `devcontainer`, `helmv3` and `pyenv`. `config:best-practices` extends this preset. |
| `default:pinDigestsDisabled` | Sets only the top-level `pinDigests: false`. Package rules that set `true` still apply. To stop `docker:pinDigests`, add it to `ignorePresets`. |
| `default:automergeDigest` | Sets `digest.automerge: true`. |
| `default:automergeBranchPush` | `docker.md` names this preset. The code maps the old name to `:automergeBranch`, which sets `automergeType: branch`. |
| `docker:disable` | Sets `enabled: false` only for `circleci`, `docker-compose` and `dockerfile`. |
| `docker:disableMajor`, `docker:enableMajor` | Turns major updates of the `docker` datasource off or on. |

**Configuration object.** `docker.md` tells you to put settings for all Docker managers in a `docker` object. The option catalogue has no `docker` option. The migration changes a `docker` object into a `packageRules` entry with `matchCategories: ["docker"]`. Section 3.9 gives this rule. To change one manager only, use the object of that manager, for example `"docker-compose": { "digest": { "enabled": false } }`.

**Credentials.** Section 5.4 gives the registry credential forms.

### Go

**Managers.** `gomod` reads `go.mod`. `ocb` (OpenTelemetry Collector Builder) is also in the `golang` category, but it has no default file pattern.

**Dependency types of `gomod`.** The types are `golang` (the `go` directive), `toolchain`, `require`, `indirect`, `replace` and `tool`. These rules apply:

- Extraction does not return `tool` entries as dependencies.
- An `indirect` dependency has `enabled: false`. A `tool` directive for a package of that module removes this flag. To update all indirect dependencies, add a rule with `matchDepTypes: ["indirect"]` and `enabled: true`.
- The `go` directive uses the `golang-version` datasource and the `go-mod-directive` versioning. This versioning reads `1.22` as `^1.22`. Thus, the default strategy keeps the value.
- With `rangeStrategy=bump`, Renovate updates the `go` directive. For Go 1.20.0 or later it writes the full version, else `major.minor`.
- The `toolchain` directive also uses `golang-version`. It gets updates by default.
- A `replace` directive with a local path gets the skip reason `local-dependency`.

**Datasource.** The `go` datasource queries a Go module proxy. These rules apply:

- Without `GOPROXY`, Renovate uses `https://proxy.golang.org,direct`. `GOPROXY=direct` turns the proxy off.
- A module that matches `GONOPROXY` or `GOPRIVATE` gets a direct lookup. Renovate resolves the source repository and reads its tags. For `github.com` and other known hosts, the module path gives the repository. For other hosts, Renovate sends a `?go-get=1` request.
- A `go-import` meta tag of type `mod` points to a module proxy. Renovate follows that URL, like the `go` command.
- A proxy returns only v0 and v1 versions in `@v/list`. Thus, Renovate also queries `@v2/list` and higher major paths. HTTP 403 and 404 answers to these queries are normal.
- If the list is empty and `@latest` returns a pseudo-version, the datasource returns that pseudo-version.
- A proxy reports the commit time as the release time. For GitHub modules, Renovate reads the publication time of the GitHub release, else the creation time of the tag. It uses that time if it is later than the proxy time. This lookup needs a GitHub token.
- If `GOPROXY` contains `off`, Renovate does not get digests.

**Artifacts.** `updateArtifacts` needs `go.sum` next to `go.mod`. Else it returns no artifacts. It runs these commands in this order:

1. `go get -t ./...`. `goGetDirs` (default `["./..."]`) replaces `./...`. For Go below 1.18, Renovate adds `-d`. Renovate drops an entry that is not a valid local path, and it logs a warning. If no entry remains, the result is an artifact error with the message `Invalid goGetDirs`.
2. With `gomodUpdateImportPaths` and `updateType=major`: `go install github.com/marwan-at-work/mod/cmd/mod@latest`, then `mod upgrade --mod-name=<module> -t=<major>`. Renovate skips `+incompatible` versions. It skips a move from v0 to v1, except for `gopkg.in/` modules. A `gomodMod` constraint with a `v` prefix replaces `@latest`.
3. `go mod tidy`, if tidy is on. `gomodTidy1.17` adds `-compat=1.17`, and `gomodTidyE` adds `-e`. For a major update without `gomodUpdateImportPaths`, Renovate does not tidy.
4. The vendor step, if `vendor/modules.txt` exists next to `go.mod` or in a parent directory, or with `gomodVendor`. `gomodSkipVendor` stops the automatic step. With a `go.work` file, Renovate runs `go work vendor` and `go work sync`. Else it runs `go mod vendor`. Then, if tidy is on, it tidies again.
5. If tidy is on, one more `go mod tidy`. The code comment names issue 6795.
6. With `gomodTidyAll`: `go -C <dir> mod tidy` for each module that depends on the updated module through a local `replace`. The order is the dependency order. This needs Go 1.20 or later.
7. With `goGenerate`: `go generate ./...`, only if `allowedUnsafeExecutions` contains `goGenerate`. Else Renovate logs a warning one time.

Tidy is on with `gomodTidy`, `gomodTidy1.17`, `gomodTidyE` or `gomodTidyAll`. It is also on for a major update with `gomodUpdateImportPaths`. The documentation tells you not to combine `gomodTidyAll` and `gomodMassage`.

Renovate returns `go.sum`, `go.work.sum`, a changed `go.mod` and the files of the dependent modules. It also returns the changed `.go` files of an import path update and the changed vendor files. After `go generate`, it returns all changed, new and deleted files. If the `go` commands change other dependencies in `go.mod`, the pull request gets a notice. The notice text names the `go get` command.

The child environment gets `GOPATH` (a cache directory), `GOPROXY`, `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB`, `GOSUMDB` and `GOINSECURE`. It gets `GOFLAGS=-modcacherw` for Go 1.14 or later, or for an unknown version. With `binarySource=docker`, it also gets `CGO_ENABLED=0`.

**Constraints.** The `golang` tool version comes from these sources in this order:

1. `constraints.go`. A code comment states that `constraints.golang` has no effect here (TODO 42601).
2. The `toolchain` directive, for example `toolchain go1.23.5`.
3. A `go` directive with a full version, for example `go 1.23.6`. Renovate uses that exact version.
4. A `go` directive `go 1.22`. Renovate uses `^1.22`. With `binarySource=install`, it thus installs the newest Go `1.x`.
5. `extractedConstraints.go`. A `sharedConstraints.go` value replaces the value of items 2 to 5 if it is inside that value. If items 2 to 5 give no value, the shared value is the result. Section 4.10 gives this rule.

`golang.md` states that a `constraints.go` value can be `1.23`, but not a patch version such as `1.23.3`. Extraction also gives two constraints. `%goMod` is `<=<major>.<minor>.x` of the `go` directive, with the `semver-coerced` versioning. The `go` datasource uses it for `constraintsFiltering=strict`. `golang` is the `toolchain` value. The `gomod` readme shows `constraintsFiltering=strict` for updates that support the Go version of the `go` directive.

**Credentials.** These rules apply:

- Before the `go` commands, Renovate exports Git `insteadOf` directives in environment variables. The token of the `github` rule for `api.github.com` is the default for `github.com`. Other rules apply if they have no `hostType`, `hostType=go`, or a platform `hostType`.
- For a private GitLab module, use a rule with `hostType=go`, `username` and `password`. The password is a personal access token with the `read_api` scope. GitLab accepts only Basic authentication for `?go-get=1`, and a `token` gives a `Bearer` header.
- Without that `go` rule, GitLab returns a truncated `go-import` path. The tags lookup then fails with HTTP 404. If GitLab is not the platform, also add a `gitlab` rule for the tags API.
- A `go` rule also authenticates the requests to a `mod` proxy, for example a private Buf Schema Registry.
- The global option `goEnvFromHostRules` (experimental, default `false`) derives `GOPROXY`, `GONOPROXY` and `GONOSUMDB` from host rules. Renovate derives a value only if you did not set that variable.

With `goEnvFromHostRules`, Renovate derives the values with these rules:

| Variable | Derived value |
| --- | --- |
| `GOPROXY` | One URL for each `go-proxy` rule, then `https://proxy.golang.org,direct`. When Renovate runs `go`, it adds `username` and `password` to the URL. It skips a rule with only a `token`. |
| `GONOPROXY` | The `matchHost` of each `go` rule that has a path, for example `github.com/my-org`. If you set `GOPRIVATE`, Renovate does not derive `GONOPROXY`. |
| `GONOSUMDB` | The `go-proxy` hosts and the derived `GONOPROXY` values. With `GOPRIVATE`, the `GOPRIVATE` value comes first. |

For a self-hosted run, `golang.md` names the variables `GOPROXY`, `GONOPROXY`, `GOPRIVATE` and `GOINSECURE`.

**Limits.** Renovate does not vendor major updates (issue 21010). Most major Go updates need code changes, and Renovate does not make them. The readme suggests `dependencyDashboardApproval=true` for major updates. `go mod tidy` is opt-in, because it can change lines that have no relation to the update.

### Java (Gradle, Maven, sbt and other tools)

**Managers.** The `java` category contains `ant`, `deps-edn`, `gradle`, `gradle-wrapper`, `kotlin-script`, `leiningen`, `maven`, `maven-wrapper`, `osgi`, `sbt`, `scalafmt` and `smithy`.

**Datasources and versioning.** Most Java managers use the `maven` datasource. The `gradle` manager sets `versioning: gradle`. The `maven` manager uses the `maven` versioning. `gradle-wrapper` uses the `gradle-version` datasource. `sbt` also uses `sbt-package`, `sbt-plugin` and `github-releases`, with the `ivy` versioning. `deps-edn` and `leiningen` use the `clojure` datasource. `scalafmt` uses `github-releases`.

**Gradle extraction.** The `gradle` manager has its own parser in JavaScript. It does not run Gradle for the extraction. These rules apply:

- It reads the strings `'group:artifact:version'` and the maps `(group:..., name:..., version:...)`.
- `java.md` lists these file kinds: `*.gradle` and `*.gradle.kts` files, versions in `gradle.properties`, `*.lockfile` lock files and version catalogs. It also lists `versions.props` and `versions.lock` of `gradle-consistent-versions`, and `gradle/verification-metadata.xml`.
- For a plugin, `depName` is `<pluginId>` and `packageName` is `<pluginId>:<pluginId>.gradle.plugin`. It reads `id(<pluginId>)` and the `kotlin(<id>)` short form.
- A rich version with `strictly` or `prefer` in a `version { ... }` block of a build file gets `enabled: false`. Vulnerability alerts still update it. To enable it, match `managerData.versionConstraint` with `matchJsonata`. A rich version in a version catalog does not get this flag.
- `workarounds:disableGradleReplacements` turns off the `replacement` updates of `gradle`.

`java.md` lists these unsupported cases:

- Android projects that need extra configuration, for example the Android SDK.
- Catalogs with version ranges, or with `reject` or `rejectAll`.
- A catalog declaration with more than one of `require`, `strictly` and `prefer`.
- Catalogs with names that do not end in `.toml`.
- Catalogs outside `gradle/` with names that do not end in `.versions.toml`, unless `managerFilePatterns` adds them.

**Gradle artifacts.** All Gradle commands run the Gradle Wrapper (`./gradlew` or `gradlew.bat`). Renovate runs it only if `allowedUnsafeExecutions` contains `gradleWrapper`. Else it logs a warning one time and does not update the artifacts. The base command is `<gradlew> --console=plain --dependency-verification lenient -q`, with the JVM memory of `toolSettings`.

| Artifact | Command |
| --- | --- |
| Lock files (`*.lockfile`, `versions.lock`) | One command with `<project>:dependencies` for the root project and each subproject. Lock file maintenance, an update without dependencies and a `versions.props` update add `--write-locks`. Other updates add `--update-locks <dependencies>`. Lock file maintenance runs only for the root build file. |
| `gradle/verification-metadata.xml` | `--write-verification-metadata <hashTypes> dependencies`. Renovate uses the `sha256` and `sha512` types that the file contains. It ignores `md5` and `sha1`. If verification is on and the file has neither type, it uses `sha256`. With `verify-signatures`, it adds `pgp`. |

The `java` tool version is `constraints.java`, else a version that fits the Gradle version of the wrapper. Then the extracted and shared constraints of Section 4.10 apply. Without lock files and without verification metadata, Renovate runs no Gradle command. It also runs no command without a Gradle Wrapper in the directory of the package file or in a parent directory.

**Gradle Wrapper.** `gradle-wrapper` reads `distributionUrl` in `gradle/wrapper/gradle-wrapper.properties`. The URL must point to a `.zip` file with the version in its name and the type `bin` or `all`. Mirrors and custom distributions work. The versions come from `gradle-version`, and a `packageRules` entry with `registryUrls` can point to another `versions.json`. Renovate runs `<gradlew> :wrapper --gradle-distribution-url <url>` with the new `distributionUrl`. If the file has `distributionSha256Sum`, Renovate downloads `<url>.sha256`, writes the new value and adds `--gradle-distribution-sha256-sum <checksum>`. Without a `distributionUrl`, it uses `--gradle-version <version>`. A command error gives only a warning. Then Renovate updates the same values in the `wrapper` task of `build.gradle` or `build.gradle.kts`, and it updates the Gradle lock files. The result changes the properties file, the build file, `gradlew`, `gradlew.bat` and `gradle/wrapper/gradle-wrapper.jar`. The `gradleWrapper` gate also applies here.

**Maven.** These rules apply:

- Renovate reads each `pom.xml` file separately.
- It reads `.mvn/settings.xml`, `.m2/settings.xml` and `settings.xml`. It adds their repository URLs to the `registryUrls` of the dependencies.
- It also reads `.mvn/extensions.xml`. XML files must declare the official namespaces.
- `workarounds:disableMavenParentRoot` turns off the dependency type `parent-root`.
- `maven` has no `updateArtifacts`. If the `maven-wrapper` version changes, `maven-wrapper` runs `wrapper:wrapper` through `mvnw`. This step needs `mvnw`. A `maven` update without a wrapper update changes only the checksums, and only if the file has `distributionSha256Sum`.

**Java runtime.** `config:recommended` extends `workarounds:all`, and that preset extends `workarounds:javaLTSVersions`. This rule sets `allowedVersions` to `/^(?:8|11|17|21|25)(?:\.|-|$)/` for the `docker` and `java-version` datasources. It applies to named JDK images, for example `eclipse-temurin`, `amazoncorretto`, `openjdk` and `sapmachine`. To get all major Java updates, add `workarounds:javaLTSVersions` to `ignorePresets`.

**Credentials.** These rules apply:

- Use a rule with `hostType=maven`, `username` and `password`, for example for Artifactory.
- A `packageRules` entry with `matchDatasources: ["maven"]` and `registryUrls` replaces the lookup repositories.
- Google Artifact Registry, self-hosted only: with Application Default Credentials or Workload Identity, give no credentials. Renovate gets them through `google-auth-library`.
- Google Artifact Registry with a service account: use the username `_json_key_base64` and the base64 service account JSON as the password. Then add `registryUrls` such as `https://europe-maven.pkg.dev/<project>/<repository>` for `maven` and `gradle`.

### JavaScript and Node.js (npm, pnpm, Yarn, Bun)

**Managers.** These managers apply:

- `npm` handles npm, pnpm and Yarn projects. It reads `package.json`, `pnpm-workspace.yaml` and `.yarnrc.yml`.
- `bun` and `deno` supersede `npm` for the same `package.json`. The `bun` or `deno` result wins, unless `npm` found an npm, pnpm or Yarn lock file for that file. Section 4.5 gives the rule.
- `nvm` (`.nvmrc`), `nodenv` (`.node-version`), `asdf` (`.tool-versions`), `mise`, `travis` (`node_js`) and `bun-version` (`.bun-version`) hold runtime versions.
- `meteor` reads `package.js`.

**Dependency types of `npm`.** The types are `dependencies`, `devDependencies`, `optionalDependencies`, `peerDependencies`, `engines`, `volta`, `resolutions`, `overrides`, `packageManager`, `pnpm`, `pnpm.overrides`, `devEngines.runtime`, `devEngines.packageManager` and the pnpm workspace overrides. `engines.node`, `devEngines.runtime` and `volta.node` use the `node-version` datasource. `packageManager` and `devEngines.packageManager` hold the package manager version.

**Versioning.** The `npm` datasource uses the `npm` versioning. The `node-version` datasource uses the `node` versioning, with these rules:

- It wraps the `npm` versioning, and it removes `v` prefixes from new values.
- A new major release becomes stable only after its release line reaches LTS. Up to Node.js 26, odd majors never reach LTS. From Node.js 27, each major becomes LTS.
- A prerelease, for example `27.0.0-alpha.1`, is never stable.
- It knows the LTS code names, for example `fermium` and `gallium`.
- It cannot replace the `docker` versioning for tags with suffixes such as `-alpine`, because `npm` versioning reads a suffix as a prerelease.

`workarounds:all` contains `workarounds:typesNodeVersioning` (the `node` versioning for `@types/node`) and `workarounds:nodeDockerVersioning`.

**Lock files and commands.** The `npm` manager selects the tool from the lock file that it finds.

| Tool | Lock file | Commands |
| --- | --- | --- |
| npm | `package-lock.json` | `npm install --package-lock-only --no-audit`. A lock-file-only update adds `<package>@<version>`, also for each workspace. `npmDedupe` adds `--prefer-dedupe` for npm 7 or later. |
| pnpm | `pnpm-lock.yaml` | `pnpm install --lockfile-only --no-frozen-lockfile`. A lock-file-only update runs `pnpm update --no-save <package>@<version>`. `pnpmDedupe` runs `pnpm dedupe`. |
| Yarn 1 | `yarn.lock` | `yarn install --ignore-engines --ignore-platform --network-timeout 100000`. A lock-file-only update runs `yarn upgrade <packages>`. |
| Yarn 2 or later | `yarn.lock` | `yarn install`. Yarn 3 or later adds `--mode=update-lockfile`, unless `skipInstalls` is `false`. A lock-file-only update runs `yarn up -R <packages>`. A Yarn update runs `yarn set version <version>`. |
| Bun | `bun.lockb`, `bun.lock` | `bun install`. |

These rules also apply:

- npm: With `skipInstalls=false`, or with `npmDedupe` for npm 6 or earlier, Renovate does a full install without `--package-lock-only`. For npm 6 or earlier, `npmDedupe` then runs `npm dedupe`.
- npm: Lock file maintenance runs `npm install` two times, because a new lock file needs a second pass. `npmInstallTwice` repeats each `npm install` command.
- pnpm: Renovate adds `--recursive` only if `pnpm-workspace.yaml` lists packages.
- Yarn 1: If `skipInstalls` is not `false`, Renovate installs `yarn-slim` to update only the lock file. An offline mirror in `.yarnrc` stops this.
- Yarn 2 or later: Renovate sets `YARN_ENABLE_IMMUTABLE_INSTALLS=false`. It enables the global cache, unless the repository uses zero-install.
- Yarn: `yarnDedupeFewer` is not available for Yarn 2 or later. `yarnDedupeHighest` needs Yarn 2.2.0 or later.
- Yarn: With `RENOVATE_X_YARN_PROXY` and Yarn 2 or later, Renovate writes `httpProxy` and `httpsProxy` into `~/.yarnrc.yml` from `HTTP_PROXY` and `HTTPS_PROXY`. It does not remove them. It does not convert `NO_PROXY`.
- Scripts: Without `allowScripts`, or with `ignoreScripts`, npm, Yarn 1 and Bun get `--ignore-scripts`. Yarn 2 gets `YARN_ENABLE_SCRIPTS=0`. Yarn 3 or later gets `--mode=skip-build` if `skipInstalls` is `false`.
- Scripts: pnpm gets `--ignore-scripts --ignore-pnpmfile` without `allowScripts`. With `allowScripts` and `ignoreScripts`, it gets `--ignore-scripts` only.

NOTE: The documentation of `skipInstalls` says that it applies to `npm` only. The code of the `npm` manager reads it for npm and for Yarn.

**Tool constraints.** Each tool version comes from the first source that gives a value:

| Tool | Sources in order |
| --- | --- |
| `node` | A `node` update in the same branch. Then `constraints.node`. Then `devEngines.runtime`, `.nvmrc`, `.node-version`, `volta.node` and `engines.node` in the lock file directory. Then the extracted and shared constraints. Without a value, Renovate uses the newest version. |
| `npm` | `constraints.npm`. Then `devEngines.packageManager`, `volta.npm`, `packageManager` (an exact SemVer version only) and `engines.npm`. Then `lockfileVersion`: `1` gives `<7`, and `2` gives `<9`. Then the extracted and shared constraints. |
| `pnpm` | A `pnpm` update in the same branch. Then the configured and `package.json` values in the order of the `npm` row. Then the lock file version. Then the extracted and shared constraints. |
| `yarn` | The Yarn version comes from a Yarn update in the same branch. Then the configured and `package.json` values in the order of the `npm` row. Then a range from the format of `yarn.lock`. Then the extracted and shared constraints. Yarn 2 or later with `packageManager`: Renovate installs Corepack, with the `corepack` constraint. Else Renovate installs Yarn 1, with `^1.22.18` or the detected Yarn 1 range. |
| `bun` | `constraints.bun`, then the extracted and shared constraints. |

If `packageManager` names the tool with a value that is not an exact SemVer version, Renovate does not read `engines` for that tool. Section 4.10 gives the rules of the extracted and shared constraints.

`node.md` tells you to set the npm version in `engines.npm` or in `constraints`. The `npm` readme states that Renovate uses Corepack for a Yarn `packageManager` value.

**Minimum release age.** The `minimumReleaseAgeSupport` metadata of the `npm` manager gives these facts:

- npm: Renovate passes `--before`, unless `.npmrc` sets `min-release-age`.
- pnpm: With `minimumReleaseAgePackageManagerSync`, Renovate passes `--config.minimum-release-age` and reads `pnpm-workspace.yaml`.
- Yarn: With `minimumReleaseAgePackageManagerSync`, Renovate passes `YARN_NPM_MINIMAL_AGE_GATE` and reads `.yarnrc.yml`.

`minimumReleaseAgePackageManagerSync` is experimental, and its default is `false`. Section 2.14 gives `minimumReleaseAge`.

**Credentials.** Renovate reads the `.npmrc` of the repository. The `npmrc` option replaces it if `npmrcMerge` is `false` (default). With `npmrcMerge=true`, Renovate puts `npmrc` before the content of the repository file. `npmToken` and `hostType=npm` rules also work. Section 5.4 gives the details. The automatic GitHub Packages host rules need `RENOVATE_X_GITHUB_HOST_RULES` (Section 4.3).

**Limits.** npm can write a lock file that fails `npm ci`. The readme suggests `npmInstallTwice` as a workaround.

### .NET (NuGet)

**Managers.** The `dotnet` category contains `cake`, `nuget`, `paket` and `unity3d`. The `nuget` manager reads SDK-style project files (`.csproj`, `.fsproj`, `.vbproj`, `.sqlproj`), `.props`, `.targets`, `global.json` and `dotnet-tools.json`.

**Extraction.** These rules apply:

- Renovate reads `<PackageReference>` and `<PackageVersion>` elements.
- It reads MSBuild SDKs from `<Sdk>`, `<Import Sdk>`, `<Project Sdk="name/version">` and `msbuild-sdks` in `global.json`.
- A .NET Framework project must use the SDK-style format.
- A project with `packages.config` gives no dependencies.
- For single-file applications (.NET 10), add the files to `managerFilePatterns`.

**Datasources and feeds.** `nuget` uses the `merge` strategy. Renovate checks all feeds and merges the same updates into one. The other datasources are `dotnet-version` and `docker`. These rules apply:

- Feeds come from a `NuGet.config` file in the repository, or from `registryUrls`. Renovate does not read feeds outside the repository.
- Renovate uses protocol `v2` by default. It uses `v3` if the URL ends with `index.json`.
- For a `v3` URL without `index.json`, set `protocolVersion="3"` in `NuGet.config`, or add `#protocolVersion=3` to the registry URL.
- If a feed has no `PackageBaseAddress` resource, for example Artifactory, Renovate uses the `projectUrl` of the catalog entry as `sourceUrl`.

**Range strategy.** In NuGet, `Version="1.2.3"` means 1.2.3 or later, and `Version="[1.2.3]"` means exactly 1.2.3. Since Renovate 43.208.2, a range is not the current version. With `replace`, a bare version thus gets no update, and Renovate closes the update pull requests. The manager readme tells you to set `rangeStrategy: bump`.

NOTE: The code already sets `rangeStrategy: 'bump'` in the `defaultConfig` of `nuget`, with a second rule for the dependency type `msbuild-sdk`. A code comment states that the next major version removes this default.

To skip exact versions, the readme uses `matchCurrentValue: "/^\\[[^,]+\\]$/"` with `enabled: false`.

**Artifacts.** The lock file is `packages.lock.json` next to each project file. Renovate writes a `nuget.config` with the feeds into its private cache directory. Then it runs `dotnet restore <project> --force-evaluate --configfile <file>`. It runs this command for each leaf project among the changed project and the projects that depend on it. A leaf project is a project that no other project references. These rules apply:

- `dotnetWorkloadRestore` adds `dotnet workload restore --configfile <file>` first.
- The environment gets `NUGET_PACKAGES` (a cache directory) and `MSBUILDDISABLENODEREUSE=1`.
- The `dotnet` tool version is `constraints.dotnet`, else `sdk.version` of the nearest `global.json`.
- Without a lock file of the changed project or of a dependent project, Renovate does not restore.
- A restore starts only for a `.csproj`, `.fsproj` or `.vbproj` file, `Directory.Packages.props`, `Packages.props`, `Directory.Build.props` or the root `global.json`. A change to another file, for example `.sqlproj` or `dotnet-tools.json`, does not start a restore.

**Credentials.** Use a rule with `hostType=nuget`, `username` and `password`. Only Basic authentication works. The generated `nuget.config` forces it. For Azure DevOps, set `matchHost` to `pkgs.dev.azure.com`. Use a PAT with the `Packaging` read permission, and the username of the PAT owner.

**Presets.** `:ignoreModulesAndTests` has a separate `nuget.ignorePaths` list without `**/test/**`, `**/tests/**` and `**/__tests__/**`. With `config:recommended`, put your own paths in `nuget.ignorePaths`. Else the preset list replaces your top-level `ignorePaths` for `nuget`.

### PHP (Composer)

**Managers.** `composer` reads `composer.json` files. Its datasources are `packagist`, `git-tags` and `bitbucket-tags`. `packagist` uses the `hunt` strategy and the `composer` versioning.

**Artifacts.** The lock file is `composer.lock`. Renovate runs these commands:

1. If the lock file contains `symfony/flex`: `git stash -- composer.json`, `composer install <args>` and `git stash pop`.
2. Update: `composer update <package>:<version> ... --with-dependencies`. `composerWithAll` uses `--with-all-dependencies`.
3. Lock file maintenance: Renovate deletes the lock file and runs `composer update`.

The arguments follow these rules:

- Renovate always adds `--no-ansi --no-interaction`.
- It adds `--no-scripts --no-autoloader`, unless `allowScripts` is `true` and `ignoreScripts` is `false`.
- It adds `--no-plugins`, unless `allowPlugins` is `true` and `ignorePlugins` is `false`.
- It adds `--minimal-changes` to `composer update` if the `composer` constraint intersects `>=2.7`. Lock file maintenance and `composerNoMinimalChanges` stop this.
- `composerIgnorePlatformReqs` (default `[]`): an empty list gives `--ignore-platform-req='ext-*' --ignore-platform-req='lib-*'` for Composer `^2.2`, else `--ignore-platform-reqs`. A list gives one `--ignore-platform-req` for each entry.
- The environment gets `COMPOSER_CACHE_DIR` and `COMPOSER_AUTH`.

**Constraints.** Renovate derives the tool versions from the updated `composer.json` and the lock file:

| Tool | Sources in order |
| --- | --- |
| `php` | `config.platform.php` as `<=<version>`. Then `require.php`. |
| `composer` | `composer/composer` in `require` or `require-dev`. Then the platform package `composer`. Then `plugin-api-version` of the lock file as `^<major>.<minor>`. Then `composer-runtime-api` in `require`, also as `^<major>.<minor>`. Else `1.*`. |

**Credentials.** Use rules with `hostType=packagist` and `username` and `password`, or a `token` for Bearer authentication. `php.md` recommends the self-hosted `config.js` for these rules. Renovate puts the credentials into `COMPOSER_AUTH` (Section 5.4).

NOTE: `php.md` tells users of Mend-hosted Renovate to encrypt the rule at `https://app.renovatebot.com/encrypt`. But `renovate/docs/usage/mend-hosted/credentials.md:L13` states that the Mend Renovate Cloud applications no longer read `encrypted` secrets from repository files (Section 5.4).

### Python (pip, pip-compile, Poetry, PDM, uv, Pipenv, PEP 621, PEP 723)

**Managers.** The table gives the managers of the `python` category with their lock files and tools.

| Manager | Files | Lock file and command |
| --- | --- | --- |
| `pip_requirements` | `.txt` and `.pip` files with `requirements` in the name, for example `requirements-dev.txt` and `dev-requirements.pip` | `hashin <package>==<version> -r <file>` updates the `--hash=` lines of a pinned dependency. |
| `pip-compile` | None by default. Configure the output `.txt` files. | The output file. Renovate runs `pip-compile` or `uv pip compile`. |
| `pip_setup`, `setup-cfg` | `setup.py`, `setup.cfg` | None. |
| `pipenv` | `Pipfile` | `Pipfile.lock` with `pipenv lock`. |
| `poetry` | `pyproject.toml` | `poetry.lock` with `poetry update --lock --no-interaction [<packages>]`. `poetry` supersedes `pep621`. |
| `pep621` | `pyproject.toml` | PDM: `pdm.lock` with `pdm update --no-sync --update-eager`. uv: `uv.lock` with `uv lock --upgrade-package <package>`. Hatch: no lock file. |
| `pixi` | `pyproject.toml`, `pixi.toml` | `pixi.lock`. `pixi lock` can run code from conda package hooks. Thus, it needs `pixi` in `allowedUnsafeExecutions`. Without it, Renovate does not change `pixi.lock`. |
| `pep723` | None by default. | None. It reads inline script metadata. |
| `pyenv`, `runtime-version` | `.python-version`, `runtime.txt` | None. They use the `docker` datasource. |

The `python` category also contains `copier` (`.copier-answers.yml`) and `homeassistant-manifest` (`manifest.json`).

**Datasource and versioning.** The `pypi` datasource uses the `merge` strategy and the `pep440` versioning. Renovate has its own PEP 440 implementation (`renovatebot/pep440`). It supports pins and ranges, and it ignores legacy versions with `===`. Renovate normalizes package names: lowercase, and each run of `.`, `_` and `-` becomes one `-`.

NOTE: `python.md` names `matchPackageName` and `matchPackagePattern`. The current option is `matchPackageNames`. Only the configuration migration knows `matchPackagePatterns` (Section 3.9).

**Registries.** Renovate uses `pypi.org` by default. The other sources are `--index-url` in `requirements.txt`, the sources of a `Pipfile`, the sources of `pyproject.toml`, and `registryUrls`. If `requirements.txt` has an `--index-url`, Renovate uses it and not the `registryUrls` value. To override the file value, set `registryUrls` in a `packageRules` entry. Renovate applies `packageRules` after the extraction.

**Artifacts and constraints.** These rules apply:

- Poetry: Lock file maintenance deletes `poetry.lock` first. The `python` version comes from the `python` dependency in `pyproject.toml`, else from `poetry.lock`. The `poetry` version comes from `poetry.lock`, else from `pyproject.toml`.
- PDM: The `python` version comes from `requires-python`. `pdm update --override` needs PDM 2.17.0 or later.
- uv: The `python` version comes from `requires-python`, and the `uv` version from `tool.uv.required-version`. Lock file maintenance runs `uv lock --upgrade`.
- Pipenv: Lock file maintenance deletes `Pipfile.lock` first. The package `@renovatebot/detect-tools` derives the `python` and `pipenv` versions.
- pip-compile: Renovate reads the original command from the header of the output file. Keep the default header. Do not use `--no-header`. Give all source files explicitly.
- pip-compile: Renovate extracts the source files with `pep621` (`pyproject.toml`), `pip_setup` (`setup.py`) and `pip_requirements` (`*.in`). Disable `pip_requirements` and `pip_setup` to stop double updates.
- pip-compile: Renovate takes the source files and `--output-file` from the header. It passes the other allowed arguments without a change.
- pip-compile: The Python version comes from the header, or from `--python-version` for `uv`. `constraints.python` overrides it.
- pip-compile: Its `defaultConfig` sets `lockFileMaintenance.enabled: true`. Dependencies that exist only in the output file get `enabled: false`. Vulnerability alerts can enable them. Renovate updates them with `--upgrade-package`.

**Credentials.** These rules apply:

- Poetry: `POETRY_HTTP_BASIC_<SOURCE>_USERNAME` and `POETRY_HTTP_BASIC_<SOURCE>_PASSWORD`.
- uv: A dependency can have a registry URL that is not the default and not a `tool.uv.index` entry. Renovate puts that URL with the credentials of the `hostType=pypi` rule into `UV_EXTRA_INDEX_URL`. For a named `[[tool.uv.index]]` entry, it sets `UV_INDEX_<NAME>_USERNAME` and `UV_INDEX_<NAME>_PASSWORD`.
- Pipenv: A source URL can contain `$VAR` placeholders. Renovate sets these variables from the `hostType=pypi` rule. It does not put the credentials into the URL, because that changes the hash of `Pipfile.lock`.
- Poetry, PDM and uv: Before the commands, Renovate exports Git `insteadOf` directives. A rule applies if it has no `hostType` or a platform `hostType`. A rule with `hostType=poetry` applies to Poetry, and a rule with `hostType=pep621` applies to PDM and uv.
- Section 5.4 gives the pip-compile rules.

**Disable.** A rule with `matchCategories: ["python"]` and `enabled: false` turns off all Python managers. `enabledManagers` is the other method.

**Limits.** Poetry can detect incompatible language constraints at lock time. Renovate then reports an artifact update error (`language-constraints-and-upgrading.md:L75`, Section 4.14).

### Ruby (Bundler)

**Managers.** The `ruby` category contains `bundler`, `gemspec`, `puppet` and `ruby-version`. `bundler` reads `Gemfile` and the lock file. Its datasources are `rubygems` (`hunt` strategy) and `ruby-version`. Its versioning is `ruby`.

**Range strategy.** `bundler` exports `updateLockedDependency` and no `getRangeStrategy`. Thus `auto` becomes `update-lockfile` (Section 4.4). `ruby.md` gives these effects:

- With `update-lockfile`, Renovate updates all gems of the `Gemfile`, also gems without a version.
- With other strategies, a gem without a version constraint gets no update. To get the latest version, write `gem 'some-gem', '> 0'`.

**Artifacts.** Renovate uses `<Gemfile>.lock` next to the package file, else `Gemfile.lock` in the repository root. If that file does not exist, it returns no artifacts. It runs these commands:

- Lock file maintenance: `bundler lock --update`.
- A Bundler update: `bundler lock --update --bundler`.
- Gem updates: `bundler lock --patch --update <gems>` for patch updates and `--minor` for minor updates. A major update has no level flag. `bundlerConservative` adds `--conservative`.
- A Ruby update: `bundler lock`.

The environment gets `GEM_HOME` (a cache directory). After a credentials error, Renovate keeps the error `BUNDLER_INVALID_CREDENTIALS` in the memory cache. Later Bundler artifact updates then throw the same error before they run Bundler.

**Constraints.** The `ruby` version comes from `constraints.ruby`. Then Renovate reads the `ruby` line of the `Gemfile`, `.ruby-version`, `.tool-versions` and the `ruby` line of the lock file. The `bundler` version comes from `constraints.bundler`, else from `BUNDLED WITH` in the lock file.

**Credentials.** A rule must have `hostType=rubygems`, with a `token` or with `username` and `password`. Renovate gives it to Bundler as a `BUNDLE_<HOST>` variable. The host is in uppercase, `.` becomes `__`, and `-` becomes `___`. A registry for more than one package type can need more than one rule.

### Rust (Cargo)

**Managers.** The `rust` category contains `cargo` and `rust-toolchain`. `cargo` reads `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]` and `[workspace.dependencies]` in `Cargo.toml`. It updates `Cargo.lock`.

**Registries.** These rules apply:

- Renovate reads registry URLs from `.cargo/config.toml` or `.cargo/config`. If both exist, it reads `.cargo/config`, like Cargo.
- It also reads `CARGO_REGISTRIES_<name>_INDEX` variables.
- The `crate` datasource uses the crates.io API, or it clones the index URL.
- A Git index registry other than `https://index.crates.io/` needs `allowCustomCrateGitRegistries`.
- A sparse registry (`sparse+https://`) uses HTTP and the host rules.

**Range strategy.** `auto` gives `widen` if the value contains `<`, else `update-lockfile`. Thus, most updates change only `Cargo.lock`.

**Artifacts.** All commands start with `cargo update --config net.git-fetch-with-cli=true --manifest-path <file>`. These rules apply:

- Lock file maintenance runs that command alone.
- If all updated dependencies are crates with a locked version, Renovate first runs `--package <name>@<lockedVersion> --precise <newVersion>`. It does this for each dependency whose `Cargo.toml` value does not change. Then it runs the command with `--workspace`.
- Else, for example for a Git dependency, Renovate runs the command with `--workspace` only. A crate without a locked version also causes a warning.
- If `cargo update` fails with `error: package ID specification`, Renovate removes the dependencies that are already at the new version. Then it tries again.
- The `rust` version comes from `constraints.rust`, else from the nearest `rust-toolchain` or `rust-toolchain.toml` file. This needs the `rust-toolchain` manager, which gives the version as a shared constraint (Section 4.10). A `mise` value wins over a toolchain file in any directory.
- A toolchain file with a channel such as `stable`, or with a `path`, gives no constraint. If both files exist in one directory, the legacy `rust-toolchain` wins. If a branch also updates the version in that file, Renovate uses the new version.
- Renovate does not use `package.rust-version`.
- With `minimumReleaseAgePackageManagerSync`, Renovate sets `CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE` and reads `.cargo/config.toml`.

**Credentials.** Before the `cargo` commands, Renovate exports Git `insteadOf` directives. A rule applies if it has no `hostType`, `hostType=cargo` or `hostType=crate`, or a platform `hostType`. One `crate` rule thus covers the lookup and the `Cargo.lock` update.

Sources: renovate/docs/usage/bazel.md, renovate/docs/usage/bicep.md, renovate/docs/usage/docker.md (all parts except registry authentication), renovate/docs/usage/golang.md, renovate/docs/usage/java.md, renovate/docs/usage/javascript.md, renovate/docs/usage/node.md, renovate/docs/usage/nuget.md, renovate/docs/usage/php.md, renovate/docs/usage/python.md, renovate/docs/usage/ruby.md, renovate/docs/usage/rust.md, renovate/docs/usage/configuration-options.md (`postUpdateOptions`, `skipInstalls`, `npmrcMerge`), renovate/lib/config/options/index.ts:L854-L861 (`goGetDirs`), renovate/lib/config/options/index.ts:L961-L968 (`goEnvFromHostRules`), renovate/lib/config/options/index.ts:L3205-L3237 (`postUpdateOptions`), renovate/lib/config/options/index.ts:L3788-L3804 (`allowedUnsafeExecutions`), renovate/lib/config/migration.ts:L140-L165, renovate/lib/config/presets/common.ts:L22, renovate/lib/config/presets/internal/docker.preset.ts:L36-L48, renovate/lib/config/presets/internal/default.preset.ts:L31-L36, renovate/lib/config/presets/internal/default.preset.ts:L303-L328, renovate/lib/config/presets/internal/default.preset.ts:L429-L435, renovate/lib/config/presets/internal/config.preset.ts:L26-L47, renovate/lib/config/presets/internal/workarounds.preset.ts:L4-L34, renovate/lib/config/presets/internal/workarounds.preset.ts:L404-L422 (`nodeDockerVersioning`), renovate/lib/config/presets/internal/workarounds.preset.ts:L459-L468 (`typesNodeVersioning`), renovate/lib/config/presets/internal/workarounds.preset.ts:L229-L269, renovate/lib/modules/manager/helmv3/artifacts.ts, renovate/lib/modules/manager/kustomize/artifacts.ts, renovate/lib/modules/manager/bazel-module/rules.ts:L236-L256, renovate/lib/modules/manager/bazel-module/rules-img.ts:L28-L33, renovate/lib/modules/manager/bazel-module/rules-img.ts:L72-L76, renovate/lib/modules/manager/bazel-module/rules.ts:L65-L92, renovate/lib/modules/manager/bazel-module/parser/extension-tags.ts:L19-L25, renovate/lib/modules/manager/bazel-module/parser/oci.ts:L6-L28, renovate/lib/modules/manager/bazel-module/parser/crate.ts:L42-L63, renovate/lib/modules/manager/util.ts:L27-L64, renovate/lib/modules/manager/bazel-module/readme.md, renovate/lib/modules/manager/bazel-module/index.ts:L15-L29, renovate/lib/modules/manager/bazel-module/artifacts.ts:L25-L40, renovate/lib/modules/manager/bazel-module/lockfile.ts:L17-L40, renovate/lib/modules/manager/bazel-module/bazelrc.ts:L180-L187, renovate/lib/modules/manager/bazel-module/parser/maven.ts:L3-L42, renovate/lib/modules/manager/bazel/index.ts:L23-L28, renovate/lib/modules/manager/bazel/rules/git.ts:L52-L59, renovate/lib/modules/manager/bazel/rules/http.ts:L55-L93, renovate/lib/modules/manager/bazel/rules/maven.ts:L4-L56, renovate/lib/modules/manager/bazel/artifacts.ts:L98-L120, renovate/lib/modules/manager/bazel/artifacts.ts:L176-L211, renovate/lib/modules/manager/bazel/rules/git.ts:L22-L27, renovate/lib/modules/datasource/bazel/index.ts:L19-L28, renovate/lib/modules/manager/bicep/index.ts, renovate/lib/modules/datasource/azure-bicep-resource/index.ts:L8-L32, renovate/lib/modules/versioning/docker/readme.md, renovate/lib/modules/manager/gomod/readme.md, renovate/lib/modules/manager/gomod/dep-types.ts, renovate/lib/modules/manager/gomod/line-parser.ts:L104-L161, renovate/lib/modules/manager/gomod/extract.ts:L56-L109, renovate/lib/modules/manager/gomod/artifacts.ts:L60-L117, renovate/lib/modules/manager/gomod/artifacts.ts:L129-L153, renovate/lib/modules/manager/gomod/artifacts.ts:L223-L395, renovate/lib/modules/manager/gomod/artifacts.ts:L446-L516, renovate/lib/modules/manager/gomod/artifacts.ts:L524-L580, renovate/lib/modules/versioning/go-mod-directive/index.ts:L22-L37, renovate/lib/modules/versioning/go-mod-directive/readme.md, renovate/lib/modules/datasource/go/readme.md, renovate/lib/modules/datasource/go/index.ts:L93-L96, renovate/lib/modules/datasource/go/releases-goproxy.ts:L118-L129, renovate/lib/modules/datasource/go/releases-goproxy.ts:L224-L291, renovate/lib/modules/datasource/go/releases-goproxy.ts:L516-L528, renovate/lib/modules/datasource/go/base.ts:L43-L95, renovate/lib/modules/datasource/go/env.ts:L94-L135, renovate/lib/modules/manager/gomod/artifacts-extra.ts:L85-L102, renovate/lib/modules/manager/util.ts:L119-L137, renovate/lib/modules/manager/gradle/readme.md, renovate/lib/modules/manager/gradle/index.ts:L10-L33, renovate/lib/modules/manager/gradle/artifacts.ts:L36-L47, renovate/lib/modules/manager/gradle/artifacts.ts:L124-L167, renovate/lib/modules/manager/gradle/artifacts.ts:L178-L273, renovate/lib/modules/manager/gradle-wrapper/artifacts.ts:L147-L239, renovate/lib/modules/manager/sbt/index.ts:L22-L30, renovate/lib/modules/manager/deps-edn/index.ts, renovate/lib/modules/manager/leiningen/index.ts, renovate/lib/modules/manager/scalafmt/index.ts, renovate/lib/modules/manager/maven/readme.md, renovate/lib/modules/manager/maven-wrapper/artifacts.ts:L245-L316, renovate/lib/modules/manager/npm/index.ts, renovate/lib/modules/manager/npm/readme.md, renovate/lib/modules/manager/npm/dep-types.ts, renovate/lib/modules/manager/npm/post-update/npm.ts:L60-L76, renovate/lib/modules/manager/npm/post-update/npm.ts:L208-L401, renovate/lib/modules/manager/npm/post-update/pnpm.ts:L272-L402, renovate/lib/modules/manager/npm/post-update/yarn.ts:L280-L491, renovate/lib/modules/manager/npm/post-update/node-version.ts:L72-L101, renovate/lib/modules/manager/npm/post-update/utils.ts:L15-L55, renovate/lib/modules/manager/bun/index.ts, renovate/lib/modules/manager/bun/artifacts.ts:L56-L68, renovate/lib/modules/manager/deno/index.ts:L17, renovate/lib/workers/repository/extract/supersedes.ts:L5-L57, renovate/lib/modules/versioning/node/readme.md, renovate/lib/modules/manager/nuget/readme.md, renovate/lib/modules/manager/nuget/index.ts:L10-L39, renovate/lib/modules/manager/nuget/artifacts.ts:L74-L220, renovate/lib/modules/manager/nuget/package-tree.ts:L18-L118, renovate/lib/modules/manager/composer/artifacts.ts:L150-L222, renovate/lib/modules/manager/composer/utils.ts:L18-L126, renovate/docs/usage/mend-hosted/credentials.md:L13, renovate/lib/modules/manager/pip-compile/readme.md, renovate/lib/modules/manager/pip-compile/index.ts, renovate/lib/modules/manager/pip_requirements/artifacts.ts:L33-L87, renovate/lib/modules/manager/pep621/readme.md, renovate/lib/modules/manager/pep621/processors/pdm.ts:L38-L198, renovate/lib/modules/manager/pep621/processors/uv.ts:L48, renovate/lib/modules/manager/pep621/processors/uv.ts:L302-L335, renovate/lib/modules/manager/pep621/processors/uv.ts:L440-L525, renovate/lib/modules/manager/poetry/artifacts.ts:L30-L220, renovate/lib/modules/manager/pipenv/artifacts.ts:L92-L180, renovate/lib/modules/manager/pixi/readme.md, renovate/lib/util/git/auth.ts:L186-L227, renovate/docs/usage/language-constraints-and-upgrading.md:L75, renovate/lib/modules/manager/pep723/index.ts, renovate/lib/modules/datasource/pypi/common.ts:L15-L17, renovate/lib/config/migrations/custom/package-rules-migration.ts:L96-L111, renovate/lib/modules/manager/bundler/index.ts, renovate/lib/modules/manager/bundler/readme.md, renovate/lib/modules/manager/bundler/lock.ts:L26-L170, renovate/lib/modules/manager/bundler/lock.ts:L210-L220, renovate/lib/modules/manager/bundler/common.ts:L20-L101, renovate/lib/modules/manager/cargo/readme.md, renovate/lib/modules/manager/cargo/index.ts, renovate/lib/modules/manager/cargo/range.ts:L4-L15, renovate/lib/modules/manager/cargo/artifacts.ts:L30-L88, renovate/lib/modules/manager/cargo/artifacts.ts:L158-L235, renovate/lib/modules/manager/cargo/utils.ts:L13-L30, renovate/lib/modules/manager/cargo/extract.ts:L33, renovate/lib/workers/repository/extract/shared-constraints.ts:L25-L27

## 4.14 Language constraints and dependency pinning

**Purpose.** This subsection gives two topics. The first topic is the language constraints of releases and of the repository. The second topic is the choice between pinned versions and ranges, and the `rangeStrategy` of each ecosystem.

### Language constraints

**Concept.** In many ecosystems, each release of a package declares the language versions that it supports. For example, the `v1` releases of an npm package can support Node.js 18 and 20, and `v2.0.0` can support Node.js 20 and 22. A package file can also declare the language versions of the project, for example `engines.node`.

**Default.** By default, Renovate does not apply language constraints to updates. `constraintsFiltering` is `none`. Renovate proposes any stable update, and it does not check if the language version of the project supports it. The documentation states that this default can be acceptable in ecosystems that change language constraints only in major releases.

**`constraintsFiltering=strict`.** With `strict`, Renovate filters the releases of a lookup. The documentation gives these conditions:

- The repository has constraints. They come from the package files or from `constraints`.
- The release declares its own constraints, for example `engines` in Node.js.
- The datasource returns release constraints. The documentation names `crate`, `go`, `jenkins-plugins`, `npm`, `packagist`, `pub`, `pypi` and `rubygems`. A private registry can omit the data.

The documentation gives the rule in this form: Renovate removes a release unless the repository constraint is a subset of the release constraint.

| Repository `engines.node` | Release `engines.node` | Result |
| --- | --- | --- |
| `18` | `16 \|\| 18` | allowed |
| `^18.10.0` | `>=18` | allowed |
| `^16.10.0 \|\| >=18.0.0` | `>= 16.0.0` | allowed |
| `>=16` | `16 \|\| 18` | filtered |
| `16` | `^16.10.0` | filtered |

The code in `applyConstraintsFiltering()` does these checks for each constraint name of the repository:

1. If the repository has no constraints, or the release has none, Renovate keeps the release.
2. If the repository constraint is not valid for the versioning, Renovate logs `Invalid constraint used with strict constraintsFiltering` one time. It skips that name.
3. If the release has no value for the name, the name passes.
4. Renovate checks the release values in order. An empty value makes the name pass. A value that is not valid stops the check, and the name fails.
5. The name passes if one release value is equal to the repository value, or if `subset()` returns `true`.
6. The name also passes if one value `matches()` the other value, in either direction.
7. Renovate removes a release that fails one name. It logs the removed versions.

The versioning is the versioning of the dependency. `constraintsVersioning` can set another versioning for an additional constraint name, for example `rubygems`. For the lookup, the configured `constraints` win over the extracted constraints of the package file (`fetch.ts`).

For npm, the documentation recommends `constraintsFiltering` for `dependencies`, not for `devDependencies`. It also recommends that you do not enable `rollbackPrs` at the same time. Else Renovate can roll back the current version if it is not compatible.

WARNING: With `strict`, Renovate can remove many updates and give no message. With `binarySource=global`, Renovate can also propose updates that it cannot apply, because the right tool versions are not installed.

**Limits of the strict filter.** `language-constraints-and-upgrading.md` gives these limits:

- Renovate cannot guess what you want for language updates. Examples: skip a non-LTS Node.js release, add a new major to `engines`, or drop an EOL major.
- Some projects wait months to change their language constraints. During that time, they cannot get new library releases that dropped the old language version.
- A library can declare a narrower range than the project, for example `^18.12.0 || ^20.9.0` against `^18.0.0 || ^20.0.0`. Strictly, it is not compatible, and Renovate holds back its updates.
- If Renovate cannot update the language constraint, or the owner of the project ignores that update, Renovate makes no pull requests for the held updates. In the example of the documentation, 8 of 10 dependencies are then out of date without a sign.
- Renovate trusts the constraints of a library, also if its own dependencies have narrower constraints. npm does not detect this, also not during the lock file update. Poetry can detect it during the lock file update, and Renovate then reports an artifact update error.

**Constraints in the configuration.** The `constraints` object sets language and tool constraints, for example `{"node": "^18.0.0 || >=20.0.0"}`. The documentation gives three reasons for it:

- The package manager has no constraint declaration.
- The project declares no constraints.
- You want other constraints than the project declares.

Renovate does not make pull requests to update these values, so you must update them manually. For this reason, the documentation calls manual constraints undesirable.

Other rules for `constraints`:

- Renovate uses the constraints mainly for the tools that update artifacts. Section 4.10 gives the order of the sources.
- With `binarySource=global`, the tool constraints have no effect.
- To override detected constraints, the administrator sets `force.constraints` in the global configuration. `force` is global-only.
- The documentation states that the datasource filter supports only `python` as a configured constraint for now.
- The default is `{ ghActionsLock: 'v0.5.1' }`, and the option is mergeable.

Section 4.13 gives the constraints that each ecosystem detects. Examples are `engines` and `devEngines` (Node.js), `requires-python` (PDM and uv), the `go` and `toolchain` directives (Go), `config.platform.php` (Composer) and `global.json` (.NET).

### Range strategy for each ecosystem

**Values.** `rangeStrategy` has the default `auto`. `configuration-options.md` gives these values:

| Value | Behavior |
| --- | --- |
| `auto` | The manager decides. See the next table. |
| `pin` | Changes a range into an exact version, for example `^1.0.0` to `1.1.0`. |
| `bump` | Changes the range also if the new version is inside it, for example `^1.0.0` to `^1.1.0`. The documentation limits this to caret (`^`) and tilde (`~`) ranges. |
| `replace` | Replaces the range only if the new version is outside it. Else it changes nothing. |
| `widen` | Widens the range, for example `^1.0.0` to `^1.0.0 \|\| ^2.0.0`. |
| `update-lockfile` | Updates the lock file for an update inside the range. For an update outside the range, it acts as `replace`. The documentation lists `bundler`, `cargo`, `composer`, `gleam`, `npm`, `yarn`, `pnpm`, `terraform`, `poetry` and `uv`. |
| `in-range-only` | Acts as `update-lockfile`, but it discards the updates outside the range. The documentation recommends that you do not use it, because you can stay many releases behind without a sign. |

By default, Renovate does not narrow a range. With `^1.0.0` and the latest version `1.2.0`, Renovate changes nothing, because `1.2.0` is inside the range. Section 4.4 maps `in-range-only` to `update-lockfile` for the manager. Section 2.12 gives the lookup filter of `in-range-only`.

**Resolution of `auto`.** The table gives the result of `auto` for the managers of Section 4.13. Section 4.4 gives the general order.

| Manager | Result of `auto` |
| --- | --- |
| `npm`, `bun`, `deno` | `widen` for `peerDependencies`. `widen` for a range with more than one part, for example `^1.0.0 \|\| ^2.0.0`. Else `update-lockfile`. A configured `bump` on such a range also becomes `widen`. |
| `composer` | `widen` for a range with ` \|\| ` and for a package of type `typo3-cms-extension`. Else `update-lockfile`. A configured `bump` on a ` \|\| ` range becomes `widen`. |
| `cargo` | `widen` if the value contains `<`. Else `update-lockfile`. |
| `bundler`, `poetry` | `update-lockfile`. These managers export `updateLockedDependency` and no `getRangeStrategy`. Table B.3-2 shows this for all managers. |
| `nuget` | The `defaultConfig` sets `bump`, so `auto` does not apply unless a rule sets it. With `auto`, the result is `replace`. |
| `gomod`, `maven`, `gradle`, `pep621`, `pip_requirements`, `pipenv`, `bazel-module` | `replace`. These managers export neither function. |

The npm documentation describes `auto` in four steps. Renovate widens `peerDependencies` and a range that ends with an "or" part. It replaces the range for an update outside it. It updates the lock file for an update inside the range. The code result `update-lockfile` gives the last two steps.

For the `go` directive of `go.mod`, the `go-mod-directive` versioning supports only `bump` and `replace`. With `replace`, it keeps the value while the new version matches `^<value>`. Thus a Go 1.x value changes only with `bump` (Section 4.13).

**Presets for range strategies.** These presets set `rangeStrategy`:

| Preset | Rules |
| --- | --- |
| `:pinVersions` | `rangeStrategy: pin` for all dependencies. |
| `:pinDependencies` | `pin` for `depType=dependencies`. |
| `:pinDevDependencies` | `pin` for `devDependencies`, `dev-dependencies` and `dev`. `config:best-practices` extends it. |
| `:pinAllExceptPeerDependencies` | `pin` for all, then `auto` for `engines`, `devEngines.*` and `peerDependencies`. `config:js-app` extends it. |
| `:pinOnlyDevDependencies` | `replace` for all, `pin` for the development types, and `widen` for `peerDependencies`. `config:js-lib` extends it. |
| `:preserveSemverRanges` | `replace` for all dependencies. |

### Pinned versions and ranges

**Source and scope.** `dependency-pinning.md` gives the trade-offs for JavaScript and npm. The page gives 2018-01-19 as the date of its last update. Its answer to the main question is "It is your choice".

**Terms.** A range such as `^1.1.0` allows each version from 1.1.0 to below 2. A range such as `~1.1.0` allows each version from 1.1.0 to below 1.2. A pinned version such as `1.1.0` allows only that version.

**Trade-offs.** The page gives these points:

| Topic | Ranges | Pinned versions |
| --- | --- | --- |
| New releases | Each `npm install` without a lock file gets the latest version in the range, also security fixes. | Each new version comes as a pull request. |
| Tilde or caret | Most projects do not backport fixes to older minor releases. Thus a tilde range can miss fixes. | Not applicable. |
| Libraries | A library with pinned dependencies causes duplicate packages in the `node_modules` of its users. Thus libraries keep ranges for `dependencies`. | Two libraries with pins of the same package give duplicates, also with Renovate in both projects. |
| A bad release that tests detect | The base branch breaks. You must find the cause, and pin the dependency manually. | Only the update pull request fails. You do not merge it, and you wait for a fix. |
| A bad release that tests do not detect | The release goes to production. You must find the cause, and pin the dependency manually. | You can read the changelog before the merge. After a merge, you revert one commit. |
| Volume | Fewer pull requests. | More pull requests ("noise"). |

**Less noise.** The page gives four methods to reduce the volume of pull requests:

- Automerge the dependencies that cannot break production or that tests cover fully. Examples are lint packages and a database driver such as `pg` with full test coverage.
- Set `automergeType` to `branch`. Renovate then tests a branch and pushes the commit to `main` if the tests pass. It opens a pull request only if the tests fail. Section 2.21 gives the automerge types.
- Use a schedule, for example weekends or 00:00 to 05:00. npm allows the unpublish of a version for 72 hours, and a pin to a deleted version breaks the build.
- Group related packages, for example all `babel` packages.

**Lock files.** The page gives these facts about lock files:

- A lock file pins the full dependency tree, also the subdependencies. It works with ranges and with pins.
- If the lock file is out of sync with `package.json`, it no longer guarantees a lock, and `package.json` becomes the source of truth.
- With a range and a lock file, a bad release inside the range only waits. A later `yarn upgrade` or a lock file refresh shows the break, often with many other changes.
- With a range and a lock file, you do not know when a direct dependency changes. Fixes inside the range can stay locked back.
- With a pin, Renovate proposes the bad release in its own pull request. You see the break and the version.

**Indirect dependencies.** The page quotes the argument that a pin protects only the direct dependencies, and that a lock file is better. The page answers with these points:

- A pin gives more security, but at the cost of more pull requests.
- A false sense of security is also a cost.
- You choose your direct dependencies, and they take responsibility for their own dependencies.

**Recommendations.** The page recommends these choices:

1. Pin all dependency types in applications that other packages do not `require()`.
2. Keep ranges for `dependencies` in browser libraries and libraries for the browser and Node.js. Pin `devDependencies` if you want.
3. Consider pins for all dependencies in Node.js-only libraries, except for micro libraries in disk-sensitive environments.
4. Use a lock file.

If the volume of pull requests becomes a problem, add rules for schedules, groups or automerge of safe updates.

**Lock file maintenance.** `lockFileMaintenance` refreshes the lock file. Its default is `enabled: false`, with the schedule `before 4am on monday` and `recreateWhen: always`. The `pip-compile` manager sets `enabled: true` in its `defaultConfig`. `config:best-practices` extends `:maintainLockFilesWeekly`. Section 2.13 gives the update type `lockFileMaintenance`, and Section 4.13 gives the commands of each tool.

Sources: renovate/docs/usage/language-constraints-and-upgrading.md, renovate/docs/usage/dependency-pinning.md, renovate/docs/usage/configuration-options.md (`constraints`, `constraintsFiltering`, `constraintsVersioning`, `rangeStrategy`, `lockFileMaintenance`), renovate/lib/modules/manager/gomod/readme.md, renovate/lib/config/options/index.ts:L607-L614 (`constraintsFiltering`), renovate/lib/config/options/index.ts:L671-L679 (`force`), renovate/lib/config/options/index.ts:L2232-L2248 (`rangeStrategy`), renovate/lib/config/options/index.ts:L2990-L3008 (`lockFileMaintenance`), renovate/lib/config/options/index.ts:L3239-L3245 (`constraints`), renovate/lib/modules/datasource/common.ts:L220-L473, renovate/lib/workers/repository/process/fetch.ts:L30-L56, renovate/lib/modules/manager/index.ts:L84-L110, renovate/lib/modules/manager/npm/range.ts:L6-L29, renovate/lib/modules/manager/composer/range.ts:L6-L24, renovate/lib/modules/manager/cargo/range.ts:L4-L15, renovate/lib/modules/manager/nuget/index.ts:L27-L32, renovate/lib/modules/manager/bun/index.ts:L5, renovate/lib/modules/manager/deno/index.ts:L6, renovate/lib/modules/manager/bundler/index.ts:L7-L22, renovate/lib/modules/manager/poetry/index.ts:L14, renovate/lib/modules/versioning/go-mod-directive/index.ts:L10-L37, renovate/lib/modules/manager/pip-compile/index.ts, renovate/lib/config/presets/internal/default.preset.ts:L396-L481, renovate/lib/config/presets/internal/config.preset.ts:L4-L25

---

[Contents](README.md) | Previous: [Section 3](03-configuration-model.md) | Next: [Section 5](05-self-hosted-operation.md)
