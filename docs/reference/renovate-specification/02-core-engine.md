# 2. Core engine and run lifecycle

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 1](01-overview.md) | Next: [Section 3](03-configuration-model.md)

This section specifies how the open source Renovate CLI runs, from the process start to the process end. It covers the global worker, the repository worker, the branch worker and the pull request worker. Section 3 specifies the configuration model. Section 4 specifies the modules. Section 5 specifies the self-hosted operation, the caches and the observability.

## 2.1 Scope, version and design rules

The code base is the `main` branch of `renovatebot/renovate` at commit `317eb0752dd7` (2026-11-28 02:21Z). This commit is one commit after the tag `45.3.2`. GitHub published `45.3.2` on 2026-11-27 at 17:44Z. The package file declares the Node.js range `^24.22.3 || ^26.13.1`.

The developer documentation gives these design rules:

| Rule | Meaning in the run |
| --- | --- |
| Stateless | The repository is the source of truth: branches, issues and pull requests. You can stop the process at any time. |
| Sequential | Renovate processes repositories one after another. It processes the branches of one repository one after another. |
| Cascade | Specific configuration overrides general configuration: update type, then package, then manager, then repository, then global. |
| One commit per branch | Renovate force-pushes one new commit when a branch must change. |
| Edit detection | If another author made the last commit of a branch, Renovate treats the branch as edited and does not push to it. |
| Branch per dependency | By default, each dependency and major version gets its own branch, for example `renovate/webpack-1.x`. |
| Closed pull request blocks | A closed pull request with the same branch name and title stops a new pull request for the same update. |

NOTE: The documentation calls the operation "synchronous". In the code, the repository loop and the branch loop are sequential. Extraction and lookups run in parallel inside one repository (see 2.11 and 2.12).

Sources: renovate/package.json:L146, renovate/docs/development/design-decisions.md, renovate/docs/development/branches-commits.md, `gh release list -R renovatebot/renovate` and `gh api repos/renovatebot/renovate/compare/45.3.2...317eb07` (accessed 2026-11-28).

## 2.2 Process entry

Purpose: the entry file starts the instrumentation, the logger and the global worker. It sets the exit code.

Inputs: `process.argv`, the process environment.

Outputs: the process exit code.

The entry file `lib/renovate.ts` does these steps in this order:

1. It loads OpenTelemetry (`otel.init()`) before all other modules, so that the instrumentation can wrap them.
2. It loads the logger. It registers an `unhandledRejection` handler. The handler logs the error and sets `process.exitCode` to 1 if no exit code is set.
3. It starts the proxy bootstrap (`lib/proxy.ts`).
4. It calls `parseEarlyFlags()`. The flags `-v`, `--version` and `--help` print their output and end the process.
5. It calls `start()` of the global worker inside the span `run`. The return value becomes `process.exitCode`.
6. It shuts down OpenTelemetry.
7. If the environment variable `RENOVATE_X_HARD_EXIT` has a value, it calls `process.exit(process.exitCode)`. Otherwise Node.js ends after the event loop is empty.

Sources: renovate/lib/renovate.ts:L6-L36, renovate/lib/workers/global/config/parse/cli.ts:L70, renovate/lib/workers/global/config/parse/cli.ts:L118-L123.

## 2.3 Global worker

Purpose: the global worker resolves the global configuration and initializes the shared services. It finds the repositories and runs the repository worker for each of them.

Inputs: the environment, the CLI arguments, the configuration files.

Outputs: the exit code, the run report, the side effects of each repository run.

`start()` does these steps in this order:

1. It logs `Renovate started` with the version. It logs the state of the RE2 regular expression engine. `RENOVATE_X_IGNORE_RE2` makes Renovate ignore RE2.
2. It adds the values of `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `COREPACK_NPM_TOKEN` and `COREPACK_NPM_PASSWORD` to the global log redaction list.
3. In the span `config`, it runs these steps:
   1. `parseConfigs()` merges the global configuration (see 2.4).
   2. `setHttpGlobalConfig()` applies the HTTP settings, so that the platform requests of the next step obey `allowedHeaders` and `internalHostAccess`.
   3. `globalInitialize()` initializes the services (see 2.5).
   4. `setHttpGlobalConfig()` runs again, because the platform can change `platform` and `endpoint`.
   5. `validatePresets()` resolves the presets. A failure throws `config-presets-invalid`.
   6. `setGlobalLogLevelRemaps()` applies `logLevelRemap`.
   7. `checkEnv()` compares the Node.js version with the engine range. A mismatch logs an error, but the run continues.
   8. `validateConfigSecretsAndVariables()` checks `secrets` and `variables`. An invalid value throws and ends the run.
4. In the span `discover`, `autodiscoverRepositories()` makes the repository list (see 2.6).
5. If `writeDiscoveredRepos` has a file name, Renovate writes the list as JSON to that file and returns 0. No repository runs.
6. The repository loop runs (see 2.7).
7. `finalizeReport()` and `exportStats()` write the run report.
8. In all cases, `globalFinalize()` runs last. It deletes the vulnerability data files, cleans the package cache and resets the log level remaps.

```mermaid
flowchart TD
  A["lib/renovate.ts: otel, logger, proxy, early flags"] --> B["start()"]
  B --> C["parseConfigs: defaults, globalExtends, file, additional file, env, CLI"]
  C --> D["globalInitialize: versions, hostRules, platform, directories, caches"]
  D --> E["validatePresets, checkEnv, secrets check"]
  E --> F["autodiscoverRepositories"]
  F --> G{"writeDiscoveredRepos?"}
  G -- yes --> H["write JSON, exit 0"]
  G -- no --> I["for each repository: renovateRepository()"]
  I --> J["finalizeReport, exportStats, globalFinalize"]
  J --> K["exit code"]
```

Sources: renovate/lib/workers/global/index.ts:L145-L301, renovate/lib/workers/global/initialize.ts:L142-L146.

## 2.4 Global configuration resolution

Purpose: build one global configuration object from all administrator sources.

Section 3.2.1 and Section 3.2.2 own the sources, the precedence and the assembly steps of `parseConfigs(env, argv)`. Section 3.3 owns the file, environment and CLI inputs, the rules for their names and their failure modes. This section gives only a summary. The order of the sources, from the lowest to the highest priority, is:

1. The option defaults (`lib/config/defaults.ts`).
2. The resolved `globalExtends` presets.
3. The configuration file: `RENOVATE_CONFIG_FILE`, else `config.js` in the current directory.
4. The additional configuration file: `RENOVATE_ADDITIONAL_CONFIG_FILE`.
5. The environment: `RENOVATE_CONFIG` (a JSON5 object), then one variable for each option.
6. The CLI: one flag for each option, and the positional `[repositories...]`.

These rules of the global parse have an effect on the run lifecycle:

- If `RENOVATE_CONFIG_FILE` or `RENOVATE_ADDITIONAL_CONFIG_FILE` names a file that does not exist, the process ends with exit code 1 before `start()` completes (see 2.7).
- If a configuration file or `RENOVATE_CONFIG` does not parse, the process also ends with exit code 1.
- A boolean option without a `default` gets `true`. Thus `onboarding` is `true` by default (see 2.10).
- If `autodiscover` is false, `parseConfigs()` sets `forkProcessing` to `enabled` unless its value is `disabled` (see 2.9). It does the same for `onboardingNoDeps` (see 2.10).

Sources: renovate/lib/workers/global/config/parse/index.ts:L101-L293, renovate/lib/workers/global/config/parse/file.ts:L12-L53, renovate/lib/workers/global/config/parse/additional-config-file.ts:L12-L56, renovate/lib/workers/global/config/parse/env.ts:L372-L395, renovate/lib/config/defaults.ts:L10-L22.

## 2.5 Global initialization

Purpose: prepare the services that all repositories share.

`globalInitialize()` does these steps in this order:

1. It connects the containerbase and `osv-offline` libraries to the Renovate logger.
2. It sets the HTTP rate limits.
3. It checks the Git version. A Git version that is too old throws `Init: git version needs upgrading`.
4. In a containerbase image, it checks the image version. `RENOVATE_X_IGNORE_CONTAINERBASE_VERSION` skips this check.
5. It registers the global `hostRules` as trusted rules.
6. It initializes the platform (`initPlatform`). Section 4 specifies the platforms.
7. It creates the directories (Section 5.2).
8. It initializes the package cache (Section 5).
9. It sets the global commit limit from `prCommitsPerRunLimit` (see 2.19).
10. It applies the emoji settings.
11. It registers the global `hostRules` again, because the platform initialization can change them.
12. If `useCloudMetadataServices` is false (default `true`), it sets `AWS_EC2_METADATA_DISABLED=true` and `METADATA_SERVER_DETECTION=none`.
13. It initializes Merge Confidence.

Section 5.2 gives the directories (`TMPDIR`, `baseDir`, `cacheDir` and `containerbaseDir`) and their defaults. `getRepositoryConfig()` puts the clone of each repository in `<baseDir>/repos/<platform>/<repository>`. With `platform=local`, the clone is the current directory (see 2.7).

A thrown error with a message that starts with `Init: ` causes the log entry `Initialization error` at level fatal.

Sources: renovate/lib/workers/global/initialize.ts:L23-L140, renovate/lib/workers/global/index.ts:L61-L105, renovate/lib/workers/global/index.ts:L263-L276, renovate/lib/config/options/index.ts:L195 (`useCloudMetadataServices`).

## 2.6 Repository discovery

Purpose: make the list of repositories for the run.

`autodiscoverRepositories()` applies these rules in this order:

1. If `platform` is `local`, a non-empty `repositories` list is an error (`repositories list not supported when platform=local`). Otherwise the list becomes `['local']`.
2. If `autodiscover` is false, Renovate uses `repositories` as it is. An empty list logs a warning.
3. If `autodiscover` is true, Renovate calls `platform.getRepos()` with `autodiscoverTopics`, `autodiscoverRepoSort`, `autodiscoverRepoOrder`, `includeMirrors`, `autodiscoverNamespaces` and `autodiscoverProjects`.
4. An empty result is a soft failure. Renovate keeps the configuration and logs a debug message.
5. Renovate applies `autodiscoverFilter` (see the rules below). An empty result is a soft failure.
6. If `repositories` also has entries, Renovate compares the names in lower case. An entry that matches a discovered repository replaces it, so that its object form keeps its settings. An entry that does not match logs a warning. Renovate does not add it.

Rules of `autodiscoverFilter` (`matchRegexOrGlobList`):

- A string value becomes a list with one entry.
- A pattern of the form `/.../` or `/.../i` is a regular expression. A `!` before it negates it.
- Other patterns are `minimatch` globs with `dot: true` and `nocase: true`. `minimatch` also negates a glob that starts with `!`.
- The pattern `*` matches all repositories.
- A repository passes if one or more positive patterns match and all negative patterns match. A negative pattern matches if the repository does not match the pattern after the `!`. If there are no positive patterns, only the negative patterns apply.

| Option | Type | Default | Platforms |
| --- | --- | --- | --- |
| `autodiscover` | boolean | `false` | all |
| `autodiscoverFilter` | string or array | `null` | all |
| `autodiscoverNamespaces` | array | `null` | `forgejo`, `gitea`, `gitlab` |
| `autodiscoverProjects` | array | `null` | `bitbucket` |
| `autodiscoverTopics` | array | `null` | `forgejo`, `gitea`, `github`, `gitlab` |
| `autodiscoverRepoSort` | string | `null` | `forgejo`, `gitea`, `gitlab` |
| `autodiscoverRepoOrder` | `asc`, `desc` | `null` | `forgejo`, `gitea`, `gitlab` |
| `includeMirrors` | boolean | `false` | `gitlab` |
| `writeDiscoveredRepos` | string | `null` (no `default`) | all |

All options in the table are global-only.

Sources: renovate/lib/workers/global/autodiscover.ts:L15-L114, renovate/lib/util/string-match.ts:L11-L60, renovate/lib/config/options/index.ts:L108, L118, L915, L1413-L1464, L3845.

## 2.7 Repository loop, global limits and process end

Purpose: run each repository in turn and compute the exit code.

For each entry of `repositories`, the loop does these steps:

1. If the global commit limit is reached, it logs `Max commits created for this run.` and stops the loop.
2. `getRepositoryConfig()` copies the global configuration and adds `repository`. For an object entry, it promotes the keys of `GlobalConfig.OPTIONS` into the configuration. It keeps the other keys as `repositoryEntryConfig` for the repository merge (see 2.9).
3. It sets `parentOrg` and `topLevelOrg` from the repository name. It creates `localDir`.
4. If the repository configuration has `hostRules`, it clears all host rules and adds these rules as trusted rules.
5. It clears the HTTP queue and the throttle, because host rules can change the concurrency.
6. It calls `renovateRepository()` in the span `repository`.
7. If `exitCodeForErrors` is true and no repository set an exit code before, it keeps the exit code of this result.

The process exit code comes from the first rule in this table that applies:

| Exit code | Condition |
| --- | --- |
| 1 | `RENOVATE_CONFIG_FILE`, `RENOVATE_ADDITIONAL_CONFIG_FILE` or `RENOVATE_CONFIG` is not usable (the process ends before `start()` completes). |
| 2 | `parseConfigs()` threw an exception, so no configuration exists. |
| 3 to 8 | `exitCodeForErrors=true` and a repository ended in a known error group (see 2.25). |
| 1 | The logger recorded one or more entries at level `error` or `fatal`. |
| 0 | All other cases, also `writeDiscoveredRepos`. |

`exitCodeForErrors` is experimental and global-only. Its default is `false`.

NOTE: A repository that is disabled, archived or a fork does not change the exit code, because its result belongs to the repository errors group.

Sources: renovate/lib/workers/global/index.ts:L61-L117, L203-L301, renovate/lib/workers/repository/result.ts:L74-L90, renovate/lib/config/options/index.ts:L1603-L1610.

## 2.8 Repository worker

Purpose: the repository worker runs all stages for one repository. It returns a result.

Inputs: the repository configuration from 2.7.

Outputs: a `ProcessResult` with `res`, `status`, `enabled`, `onboarded` and `exitCode`. The side effects are branches, commits, pull requests, comments, issues and the repository cache.

`renovateRepository(repoConfig, canRetry = true)` does these steps in this order:

1. Init stage, span `init`:
   1. `GlobalConfig.set()` applies the secrets and variables and stores the global values.
   2. It removes containers that remain from a previous run, clears the HTTP queue and the throttle, and creates `localDir`.
   3. `initRepo()` runs (see 2.9).
   4. If `initRepo()` throws, `handleError()` maps the error to a result code (see 2.25). For `disabled-by-config`, `fork` and `disabled-no-config`, Renovate also prunes all its branches (`pruneStaleBranches(config, [])`). The worker then skips all other stages.
2. Extract and lookup stage: `extractDependencies()` runs (see 2.11 and 2.12) if one of these conditions is true:
   - The repository is onboarded.
   - The onboarding cache is not valid.
   - A user requested an update of the onboarding pull request.

   Otherwise the result is empty. The branch list holds only the onboarding branch, so that `pruneStaleBranches()` keeps it.
3. If `semanticCommits` is `auto`, Renovate detects the commit style from the Git history (see 2.26).
4. If `dryRun` is `extract` or `lookup`, the worker stops here.
5. Write stage:
   - Onboarded repository: `updateRepo()` runs the branch worker for all branches (see 2.16).
   - Repository that is not onboarded: `ensureOnboardingPr()` runs (see 2.10).
6. If extraction ran, `setBranchCache()` writes the branch state to the repository cache.
7. If the write stage returned `automerged` and `canRetry` is true, the worker calls itself again with `canRetry = false` and returns the result of that second run. The base branch changed, so the old extraction is not valid. The first run skips steps 8 to 11, and the second run does them. The second run does not restart again.
8. If the result is not `automerged`, `configMigration()` runs, then `ensureDependencyDashboard()` (see 2.23). After a second `automerged` result, Renovate logs `Automerged but already retried once` and skips these two calls.
9. `finalizeRepo()` runs (see 2.24).
10. An error in steps 2 to 9 goes to `handleError()`. The rule of step 1.4 for `pruneStaleBranches()` also applies.
11. Clean-up: if `persistRepoData` is false (default), Renovate deletes the clone. It always deletes the private cache directory. It logs the timing splits and the statistics, and the entry `Repository finished`.

```mermaid
flowchart TD
  S["renovateRepository()"] --> I["initRepo: platform.initRepo, caches, config merge, onboarding check, vulnerability alerts"]
  I -->|error| E["handleError: result code, prune if disabled or fork"]
  I --> X{"onboarded, onboarding cache not valid, or update requested?"}
  X -- yes --> EX["extract: base branches, managers, package files"]
  X -- no --> EMPTY["empty result"]
  EX --> L["lookup: datasources, filters, internal checks, buckets"]
  L --> BR["flatten, branchify, sort branches"]
  BR --> D{"dryRun extract or lookup?"}
  EMPTY --> D
  D -- yes --> C["clean-up"]
  D -- no --> O{"onboarded?"}
  O -- no --> OP["ensureOnboardingPr"]
  O -- yes --> W["writeUpdates: processBranch per branch"]
  W -->|branch automerged| R["restart one time"]
  R --> S
  W --> M["configMigration, ensureDependencyDashboard"]
  OP --> F
  M --> F["finalizeRepo: prune, save cache, statistics"]
  F --> C
  E --> C
```

NOTE: The user page `how-renovate-works.md` gives a short form of this flow. It gives this module order for one dependency:

1. The platform module clones the repository.
2. The manager module finds the package files by name and extracts the dependencies. Each dependency has a datasource.
3. The datasource module gets the versions.
4. The versioning module validates and sorts the versions.

The diagram of that page shows the vulnerability check in the extract stage and the migration check in the finalize stage. In the code, `initRepo()` adds the vulnerability alerts of the platform (see 2.9). If `osvVulnerabilityAlerts` is true, `lookup()` adds the OSV data before and after `fetchUpdates()`. `configMigration()` runs before `finalizeRepo()` (step 8).

Sources: renovate/lib/workers/repository/index.ts:L55-L264, renovate/lib/workers/repository/init/index.ts:L72, renovate/lib/workers/repository/process/extract-update.ts:L352-L379, renovate/docs/usage/key-concepts/how-renovate-works.md.

## 2.9 Repository initialization

Purpose: the init stage connects to the repository. It resolves the effective repository configuration.

`initRepo()` does these steps in this order:

1. It clears the package file store, the memory cache, the repository cache and the private cache directory. It resets the `once` logger and the mutexes.
2. `initApis()` runs:
   1. `platform.initRepo()` returns repository facts, for example `defaultBranch` and `isFork` (Section 4).
   2. If `optimizeForDisabled` is true, Renovate reads the default configuration file through the API. `enabled: false` throws `disabled-by-config`. If the global `extends` has `:disableRenovate`, the repository file must re-enable Renovate. Otherwise Renovate throws `disabled-by-config`.
   3. If the repository is a fork and `forkProcessing` is not `enabled`, the default configuration file must exist and set `forkProcessing: "enabled"` (or the old `includeForks`). Otherwise Renovate throws `fork`.
3. It initializes the repository cache and the private cache directory. It sets the `.npmrc` for the npm datasource.
4. `getRepoConfig()` runs:
   1. It sets `baseBranch` to `defaultBranch`.
   2. `mergeInheritedConfig()` merges the inherited configuration if `inheritConfig` is true (see Section 3.5).
   3. `checkOnboardingBranch()` runs (see 2.10).
   4. `mergeRenovateConfig()` merges the repository configuration.
5. It calls `platform.applyRepoConfig()` if the platform has it. It applies the repository `logLevelRemap`.
6. `checkIfConfigured()`: `enabled: false` throws `disabled-by-config`. A fork without `forkProcessing: "enabled"` throws `fork`.
7. It logs a warning if the platform does not support `filterUnavailableUsers` or `expandCodeOwnersGroups`.
8. It applies the secrets and variables. It sets the Git author.
9. `detectVulnerabilityAlerts()` adds package rules for platform vulnerability alerts (see 2.12).
10. If `printConfig` is true, it logs the resolved configuration and host rules.
11. It clones the Git submodules if `cloneSubmodules` is true.

Section 3.2.3 owns the repository configuration layers and the steps of `mergeRenovateConfig()`. Section 3.4.1 owns the configuration file names and the search order. In short, the global configuration is the lowest layer. The inherited configuration, the `repositories[]` entry and the repository file come on top, in this order. `mergeRenovateConfig()` reads the repository file unless `requireConfig` is `ignored`. With `mode=silent` and no file, it uses `onboardingConfig` as the repository configuration. An invalid file throws `config-validation` (see 2.25).

Sources: renovate/lib/workers/repository/init/index.ts:L20-L82, renovate/lib/workers/repository/init/apis.ts:L19-L111, renovate/lib/workers/repository/init/config.ts:L7-L16, renovate/lib/workers/repository/configured.ts:L7-L14, renovate/lib/workers/repository/init/merge.ts:L65-L189, L494-L736, renovate/lib/config/options/index.ts:L1020-L1039.

## 2.10 Onboarding

Purpose: get a configuration file into a new repository through a pull request before Renovate creates update pull requests.

Inputs: the repository files, the closed and open pull requests of the onboarding branch, the onboarding cache.

Outputs: `repoIsOnboarded`, the onboarding branch `renovate/configure`, the onboarding pull request, or an error that disables the repository.

`isOnboarded()` applies these rules in this order. The first rule that applies gives the result:

| Step | Condition | Result |
| --- | --- | --- |
| 1 | `mode` is `silent` | onboarded |
| 2 | `requireConfig` is `optional` and `onboarding` is `false` | onboarded |
| 3 | `requireConfig` is `ignored` | onboarded |
| 4 | `onboarding` is true, no closed onboarding pull request exists, and the onboarding cache has the current SHA of the default branch | not onboarded |
| 5 | The cached configuration file name still gives a file (not in fork mode) | onboarded |
| 6 | A configuration file exists in the file list | onboarded. Renovate closes the issue `Action required: Add a Renovate config`. |
| 7 | `package.json` has a `renovate` key | onboarded, and the same issue closes |
| 8 | `requireConfig` is `required` and `onboarding` is `false` | throws `disabled-no-config` |
| 9 | No closed onboarding pull request exists | not onboarded |
| 10 | A closed onboarding pull request exists and `requireConfig` is `optional` | onboarded |
| 11 | A closed onboarding pull request exists | throws `disabled-closed-onboarding`. Renovate comments `Renovate is disabled` on that pull request, unless `suppressNotifications` has `onboardingClose` or the pull request is older than `onboardingAutoCloseAge` days. |

Renovate finds a closed onboarding pull request by the branch `onboardingBranch` and the title `onboardingPrTitle`. It also tries the title `<semanticCommitType>: <onboardingPrTitle>`, by default `chore: Configure Renovate`.

If the repository is not onboarded, `checkOnboardingBranch()` does these steps:

1. `checkIfConfigured()` runs (see 2.9).
2. If the onboarding pull request exists:
   - If no other author changed the onboarding branch, Renovate rebases it when the onboarding configuration changed. It compares a SHA-256 hash of the file. The pull request body stores this hash in the comment `<!--renovate-config-hash:...-->`.
   - If `onboardingRebaseCheckbox` is true, the checkbox in the body requests an update. If the platform does not support the checkbox, or the body has no checkbox, every run requests an update. The platforms with the checkbox are `forgejo`, `gitea`, `github` and `gitlab`.
   - If the hash comment exists, the onboarding cache is valid and no update request exists, Renovate skips the rest of the work for this run.
3. If no onboarding pull request exists:
   - Renovate merges `onboardingConfig` into the configuration and runs a full extraction.
   - If no package file exists and `onboardingNoDeps` is not `enabled`, it throws `no-package-files`.
   - Otherwise it creates the onboarding branch with the configuration file.
4. If `dryRun` is not set and the branch is not conflicted, Renovate merges the onboarding branch into the local default branch. Thus the extraction and the "What to Expect" list use the onboarding configuration.
5. It writes the onboarding cache: the SHAs of the default and onboarding branches, the conflict state and the `isModified` state.

`ensureOnboardingPr()` then does these steps:

1. If `onboardingRebaseCheckbox` is true and no update request exists, it returns `onboarding`.
2. If the pull request exists and is older than `onboardingAutoCloseAge` days, Renovate closes it, adds a comment and throws `disabled-closed-onboarding`.
3. If the onboarding branch is conflicted, Renovate adds the comment `Branch Conflicted` and stops updates of the body.
4. If the onboarding cache is valid, it returns `onboarding` and does not change the body.
5. It builds the body. The sections are: package files, configuration, base branches, the list of expected pull requests, warnings and errors. If the body is longer than `platform.maxBodyLength()`, it uses a summary form.
6. It creates or updates the pull request. An open pull request keeps its title, because a new title is the documented way to request a new onboarding pull request.

| Option | Type | Default | Scope |
| --- | --- | --- | --- |
| `onboarding` | boolean | `true` (boolean without default) | global-only, inherit |
| `requireConfig` | `required`, `optional`, `ignored` | `required` | global-only, inherit |
| `onboardingBranch` | string | `renovate/configure` | global-only, inherit |
| `onboardingPrTitle` | string | `Configure Renovate` | global-only, inherit |
| `onboardingConfigFileName` | string | `renovate.json` | global-only, inherit |
| `onboardingConfig` | object | `{"$schema": "https://docs.renovatebot.com/renovate-schema.json", "extends": ["config:recommended"]}` | global-only, inherit |
| `onboardingAutoCloseAge` | integer (days) | `null` | global-only, inherit |
| `onboardingNoDeps` | `auto`, `enabled`, `disabled` | `auto` | global-only, inherit |
| `onboardingRebaseCheckbox` | boolean | `false` | global-only, experimental, `forgejo`, `gitea`, `github`, `gitlab` |

"Inherit" means that the option has `inheritConfigSupport: true`: the inherited configuration can set it. `getInheritedOrGlobal()` reads the inherited value first, then the global value.

The Dependency Dashboard does not run while a repository is not onboarded.

Sources: renovate/lib/workers/repository/onboarding/branch/check.ts:L52-L210, renovate/lib/workers/repository/onboarding/branch/index.ts:L29-L192, renovate/lib/workers/repository/onboarding/pr/index.ts:L41-L337, renovate/lib/workers/repository/onboarding/common.ts, renovate/lib/config/options/index.ts:L346-L412, L873-L903, L1020-L1029.

## 2.11 Extraction

Purpose: find the package files and their dependencies on each base branch.

Inputs: the resolved configuration, the file list of the clone.

Outputs: `packageFiles`, a map from the manager name to a list of package files with their `deps`.

Base branches:

1. Without `baseBranchPatterns`, Renovate uses the default branch only. With `platform=local`, Renovate also ignores `baseBranchPatterns`.
2. With `baseBranchPatterns`, Renovate expands each pattern in order. A `/.../` pattern matches against all branch names. `$default` gives the default branch. Other values are branch names. Renovate removes duplicates.
3. "Multi-base" mode applies if there are two or more patterns, or if the only pattern starts with `/`. In this mode, Renovate adds `<baseBranch>-` to `branchPrefix`, for example `renovate/release-1.x-lodash-4.x`.
4. If `useBaseBranchConfig` is `merge` or `merge-if-present`, Renovate reads the configuration file of each base branch that is not the default branch. It merges that file over the default branch configuration. With `merge`, a file that is not there throws `config-validation`. With `merge-if-present`, a file that is not there gives the default branch configuration. The same applies if the repository uses `package.json` for its configuration. `baseBranchPatterns` always comes from the default branch.
5. A base branch that does not exist logs a warning, and Renovate skips it.
6. Renovate runs the extraction for all base branches first, then the lookup for all base branches.

The extraction cache (repository cache key `scan.<baseBranch>`) is valid only if all these conditions are true:

- The cache revision is `EXTRACT_CACHE_REVISION` (value 1).
- The SHA of the base branch is the same.
- The hash of the extraction configuration is the same.
- The fingerprint of each manager that matched a file is the same.
- The cached package files have no URLs with credentials.

If the cache is not valid, `extractAllDependencies()` runs:

1. It gets the manager list. A non-empty `enabledManagers` limits the list. A custom manager matches as `<type>` or `custom.<type>`.
2. For each manager, it makes the manager configuration and filters the file list:
   1. `includePaths`: a file passes if it is equal to a path or matches it as a glob. An empty list passes all files.
   2. `ignorePaths`: a file fails if its path contains the value as a substring or matches it as a glob.
   3. `managerFilePatterns`: a file must match one pattern (regular expression `/.../` or glob).
3. For a custom manager type, Renovate tries each entry of `customManagers` with that `customType`.
4. All managers extract in parallel. A manager with `extractAllPackageFiles` gets all its files in one call. Other managers read and parse each file in turn.
5. `processSupersedesManagers()` removes results that another manager supersedes.
6. Renovate copies `packageName` to `depName` (or the other way) if one of them is not there, and trims `depName`.
7. If a manager of `enabledManagers` finds nothing, Renovate logs a debug message.

Renovate moves the credentials of registry URLs into host rules for this run. It does not cache an extraction result with credentials in URLs. If `dryRun` is `extract` and Renovate does not use `baseBranchPatterns`, it logs the package files and returns before the lookup. With `baseBranchPatterns`, the code has no early return, so the lookup also runs. The repository worker then stops after the lookup (see 2.8, step 4).

Sources: renovate/lib/workers/repository/process/index.ts:L44-L330, renovate/lib/workers/repository/process/extract-update.ts:L42-L269, renovate/lib/workers/repository/extract/index.ts:L19-L125, renovate/lib/workers/repository/extract/file-match.ts:L7-L72, renovate/lib/workers/repository/extract/manager-files.ts:L20-L93, renovate/lib/modules/manager/index.ts:L146-L156, renovate/docs/usage/configuration-options.md (`useBaseBranchConfig`).

## 2.12 Lookup

Purpose: find the available updates for each dependency.

Inputs: the package files from 2.11 and the configuration.

Outputs: each dependency gets `updates[]`, `warnings[]`, an optional `skipReason`, and data from the datasource, for example `sourceUrl` and `changelogUrl`.

Concurrency: all managers run in parallel. Inside one manager, Renovate processes 5 package files at the same time. Inside one package file, it looks up 5 dependencies at the same time (`p.all` with `concurrency: 5`).

`lookup()` in `fetch.ts` checks each dependency first:

1. A dependency with a `skipReason` stops here. Two exceptions continue: `unknown-registry` without `registryUrls` (a package rule can give a registry), and `lockfile-only` (a vulnerability alert can apply).
2. No `packageName` gives `invalid-name`.
3. `isInternal` without `updateInternalDeps` gives `internal-package`.
4. Renovate merges the package file configuration and the dependency, applies the datasource defaults and the default versioning, and applies `packageRules` (stage `pre-lookup`).
5. A name in `ignoreDeps` gives `ignored`. `enabled: false` gives `disabled`, except for a vulnerability alert on a dependency that only the manager disabled.
6. No `datasource` stops the lookup without an update.

`lookupUpdates()` then does these steps in this order:

1. Invalid `currentValue` type gives `invalid-value`. An unknown datasource gives `invalid-config` and a warning.
2. The compared value is `lockedVersion` for a lock-file-only dependency, else `currentValue`. `versionCompatibility` can change it.
3. If the value is a single version and `updatePinnedDependencies` is false, the result is `is-pinned`.
4. Renovate gets the versions from the datasource. It computes the most recent timestamp and the abandonment state and applies the datasource filters. A lookup error adds a warning and returns no update.
5. It keeps only values that the versioning accepts as versions. It applies `packageRules` again (stage `source-url`).
6. `followTag` keeps only the tagged version, and the current version if the tagged version is greater. If the tag does not exist, Renovate adds a warning and returns no update.
7. With `rangeStrategy=in-range-only` or `rollbackPrs=true`, Renovate keeps the versions that match the current range. If none match and `rollbackPrs` is true, it adds a `rollback` update.
8. It resolves the range strategy and the current version. It gets the timestamp of the current version and applies `packageRules` with `matchCurrentAge` (stage `current-timestamp`).
9. If the range strategy is `pin` and the value is a range, it adds a `pin` update. It then treats the strategy as `replace`.
10. `filterVersions()` keeps the candidate versions (rules below).
11. It keeps only versions that are compatible with the current value. It applies the vulnerability fix filter.
12. It puts the candidates into buckets (see 2.13). For each bucket, `filterInternalChecks()` selects one version (see 2.14), and `generateUpdate()` makes the update.
13. It removes an update whose `newValue` equals the compared value, unless a locked version exists. It removes an update to a lower version, unless it is a `rollback`, and logs `Unexpected downgrade detected: skipping`.
14. It adds a `replacement` update from the replacement rules or from the datasource.
15. If the datasource supports digests, it adds a `digest` update or a `pinDigest` update and resolves the new digests.
16. It removes updates that change nothing.

`filterVersions()` applies these rules in this order:

1. Keep versions greater than the current version.
2. If `ignoreDeprecated` is true (default) and the current version is not deprecated, remove deprecated versions.
3. If `maxMajorIncrement` is greater than 0 (default 500), remove versions more than that number of majors above the current major.
4. If `allowedVersions` is set, keep versions that match it. Renovate tries a `/.../` regular expression, then a range of the versioning, then an npm semver range. Other values throw `config-validation`.
5. If `followTag` is set, stop here.
6. If `respectLatest` is true (default) and the current version is not above the `latest` tag, remove versions above `latest`.
7. If `ignoreUnstable` is true (default) and the current version is stable, keep only stable versions. If the current version is unstable, keep stable versions and unstable versions of the same major. If the versioning does not set `allowUnstableMajorUpgrades`, the unstable versions must also have the same minor and patch.

Vulnerability alerts:

- In the init stage, `detectVulnerabilityAlerts()` reads the alerts of the platform if `vulnerabilityAlerts.enabled` is not false. For each alert, it adds a package rule with `matchCurrentVersion`, `isVulnerabilityAlert: true` and `force` set to the `vulnerabilityAlerts` object.
- If `osvVulnerabilityAlerts` is true (default `false`, experimental), Renovate reads `osv.dev` data. It does this before and after the lookup.
- A dependency that uses a malicious version loses its skip reason, so that it gets updates. An update to a malicious version logs a warning.

Failure modes: an `ExternalHostError` ends the repository with `external-host-error` under two conditions. The repository is onboarded, and `onlyThisDependencyAffected` is not true. Otherwise the dependency gets a `Lookup Error` warning. If a dependency lookup fails in a group branch, Renovate does not change that branch in this run. It also does not run `pruneStaleBranches()`.

Sources: renovate/lib/workers/repository/process/fetch.ts:L58-L262, renovate/lib/util/promises.ts:L39-L53, renovate/lib/workers/repository/process/lookup/index.ts:L83-L704, renovate/lib/workers/repository/process/lookup/filter.ts:L54-L194, renovate/lib/workers/repository/process/extract-update.ts:L352-L438, renovate/lib/workers/repository/init/vulnerability.ts:L50-L173, renovate/lib/workers/repository/process/write.ts:L185-L194, renovate/lib/config/options/index.ts:L2186-L2231.

## 2.13 Update types and buckets

Purpose: classify each update. The type selects the type-specific configuration object, the branch name and the sort order.

`classifyRelease()` compares the current version and the new version. If the versioning has `isSame()`, it uses that. Otherwise a different `getMajor()` gives `major`, a different `getMinor()` gives `minor`, and all other cases give `patch`.

`getBucket()` puts each candidate into one bucket. Each bucket gives one update:

| Condition | Bucket |
| --- | --- |
| `separateMajorMinor=false` | `latest` |
| major, `separateMultipleMajor=true` | `v<newMajor>` |
| major | `major` |
| minor, `separateMultipleMinor=true` | `v<newMajor>.<newMinor>` |
| minor, `separateMinorPatch=true` | `minor` |
| patch, `separateMinorPatch=true` | `patch` |
| other minor and patch | `non-major` |

Defaults: `separateMajorMinor=true`, `separateMultipleMajor=false`, `separateMultipleMinor=false` (experimental), `separateMinorPatch=false`.

| Update type | Trigger in the code | Type object default | Documented `minimumReleaseAge` support |
| --- | --- | --- | --- |
| `major` | `classifyRelease()` | `{}` | yes, if the release has a timestamp |
| `minor` | `classifyRelease()` | `{}` | yes, if the release has a timestamp |
| `patch` | `classifyRelease()` | `{}` | yes, if the release has a timestamp |
| `pin` | Range strategy `pin` and a value that is not a single version | group `Pin Dependencies`, slug `pin-dependencies`, `rebaseWhen: behind-base-branch` | no |
| `digest` | `currentDigest` exists and the datasource supports digests. With `digestOneAndOnly`, only if no other update exists. Also a gomod change between two pseudo-versions. | `branchTopic: {{{depNameSanitized}}}-digest` | depends on the manager and datasource |
| `pinDigest` | `pinDigests=true` (default `false`), no `currentDigest`, digest not managed externally, no `pin` update | group `Pin Dependencies` | depends on the manager and datasource |
| `lockFileMaintenance` | `lockFileMaintenance.enabled=true` (default `false`) and the manager supports it. One update for each package file. | `recreateWhen: always`, `branchTopic: lock-file-maintenance`, `schedule: ["before 4am on monday"]` | no. The branch check still applies (see 2.14). |
| `rollback` | `rollbackPrs=true` (default `false`) and no version matches the current value | `branchTopic: {{{depNameSanitized}}}-rollback`, `semanticCommitType: fix` | no |
| `replacement` | Replacement rules (`replacementName`, `replacementVersion`) or a datasource replacement | `branchTopic: {{{depNameSanitized}}}-replacement`, `commitMessageAction: Replace` | no |
| `bump` | Not a value of `updateType`. `matchUpdateTypes: ["bump"]` matches if `isBump` is true: range strategy `bump` and the new version satisfies the current range. | none | no |
| `lockfileUpdate` | Allowed in `matchUpdateTypes`. No code in `lib/` assigns this `updateType`. Lock-file-only updates set `isLockfileUpdate=true` and keep `major`, `minor` or `patch`. (Inference from a code search: a rule with only `matchUpdateTypes: ["lockfileUpdate"]` matches no update at this commit.) | none | no |

The last column comes from the table in `docs/usage/key-concepts/minimum-release-age.md` (L591-L603). Section 2.14 gives the code behavior.

For each update, `flattenUpdates()` sets a flag `is<Type>`, for example `isMajor`, from `updateType`. Templates use these flags.

`generateUpdate()` sets `isBreaking` from the versioning `isBreaking()`. Without that function, only a `major` update sets `isBreaking`.

Sources: renovate/lib/workers/repository/process/lookup/update-type.ts:L11-L39, renovate/lib/workers/repository/process/lookup/bucket.ts:L13-L118, renovate/lib/workers/repository/process/lookup/generate.ts:L12-L121, renovate/lib/workers/repository/process/lookup/index.ts:L286-L301, L378-L397, L473-L492, L571-L640, renovate/lib/util/package-rules/update-types.ts:L9-L26, renovate/lib/config/types.ts:L544-L555, renovate/lib/config/options/index.ts:L2144-L2185, L2276-L2390, L2990-L3011, renovate/lib/workers/repository/updates/flatten.ts:L180-L189, renovate/docs/usage/key-concepts/minimum-release-age.md:L577-L603.

## 2.14 Internal checks and the pending state

Purpose: hold back versions that are too new (`minimumReleaseAge`) and show this state on the branch.

Effective minimum age (`calculateMinimumReleaseAgeMs()`):

1. Take the larger value of `minimumReleaseAge` and `minimumReleaseAgeExtracted`. The extracted value is the age that the package manager configuration sets. Security updates ignore it.
2. If the result is 0, there is no check.
3. Otherwise add `minimumReleaseAgeBuffer`. Its default is `30 minutes`.

`checkMinimumReleaseAge()` marks a version as not old enough if its age is less than the effective minimum age. A version without a `releaseTimestamp` is not old enough if `minimumReleaseAgeBehaviour` is `timestamp-required` (default). With `timestamp-optional`, it passes, and Renovate logs a warning.

The documentation marks these update types as not supported: `pin`, `lockFileMaintenance`, `lockfileUpdate`, `rollback`, `bump` and `replacement`. `isMinimumReleaseAgeApplicable()` in `filter-checks.ts` (L28-L45) lists the same types. At this commit, only its spec file calls it. In the code, `filterInternalChecks()` checks only the candidates of a bucket (major, minor and patch releases). The branch check `computeInternalChecksStatus()` (item 4 below) checks every update of the branch and has no update type filter. A lock file maintenance update has no release timestamp. Thus, with `timestamp-required`, the `renovate/stability-days` check of that branch stays `yellow` while `minimumReleaseAge` has a value. The documentation confirms this behavior (`minimum-release-age.md` L695-L697).

`filterInternalChecks()` selects the version for each bucket:

| `internalChecksFilter` | Rule |
| --- | --- |
| `none` | Take the highest version. Ignore the checks. |
| `strict` (default) | Try versions from the highest to the lowest. Take the first version that passes `minimumReleaseAge` and `minimumConfidence`. If no version passes, take the highest version. Set `pendingChecks=true`. |
| `flexible` | Same as `strict`, but `pendingChecks` stays false. Thus Renovate creates the branch with the highest version, also if it does not pass. |

For each candidate, Renovate merges the configuration of its update type and applies `packageRules` (stage `update-type`). The datasource can reject a candidate in `postprocessRelease()`. Versions that did not pass become `pendingVersions`. The pull request table shows them as `displayPending`.

The `minimumConfidence` check runs only for an active confidence level. The option definition of `minimumConfidence` is in a comment block with the text "Undocumented experimental feature" (`lib/config/options/index.ts` L2557-L2567). Section 5.12 specifies Merge Confidence.

The `pending` state has these effects:

1. `generateBranchConfig()`: if only some updates of a branch have `pendingChecks`, it removes these updates from the branch.
2. `processBranch()` for a new branch: `pendingChecks` gives the result `pending`. Renovate does not create the branch. Only a Dependency Dashboard `unpend` check or `checkedBranches` overrides this.
3. `processBranch()` for a branch that exists: `pendingChecks` gives `pending`, and Renovate does not change the branch. A rebase request does not override this. In that case, Renovate adds a comment with the topic `⚠️ Rebase not applied` to the pull request.
4. `computeInternalChecksStatus()` computes `stabilityStatus`. It is `yellow` if one update is not old enough, else `green`. If the branch is new, the status is `yellow` and `prCreation` is `not-pending` or `status-success`, the result is `pending`.
5. `setStability()` sets the status check `renovate/stability-days` (`statusCheckNames.minimumReleaseAge`). `statusCheckWhen.minimumReleaseAge` controls it: `always` (default), `failed` (only if not `green`) or `never`.
6. The platform branch status does not count an internal check that passes, unless `internalChecksAsSuccess` is true (default `false`). Thus a branch whose only check is a Renovate check does not automerge.

Default status check names: `artifactError` is `renovate/artifacts`, `configValidation` is `renovate/config-validation`, `mergeConfidence` is `renovate/merge-confidence`, `minimumReleaseAge` is `renovate/stability-days`. The `statusCheckWhen` defaults are `failed` for `artifactError` and `always` for the others.

For lock file maintenance with `minimumReleaseAgePackageManagerSync`, if the package manager enforces the age itself, Renovate skips its own check. The `vulnerabilityAlerts` object sets `minimumReleaseAge: null` by default.

Sources: renovate/lib/util/minimum-release-age.ts:L53-L70, L246-L275, renovate/lib/workers/repository/process/lookup/filter-checks.ts:L28-L267, renovate/lib/workers/repository/updates/generate.ts:L237-L244, renovate/lib/workers/repository/update/branch/index.ts:L83-L86, L156-L164, L251-L282, L352-L372, renovate/lib/workers/repository/update/branch/status-checks.ts:L84-L129, L193-L351, renovate/lib/config/options/index.ts:L464-L504, L2493-L2516, L2550-L2575, renovate/docs/usage/configuration-options.md (`internalChecksFilter`, `internalChecksAsSuccess`), renovate/docs/usage/key-concepts/minimum-release-age.md:L577-L603, L688-L698.

## 2.15 Flatten, branchify, groups and branch names

Purpose: turn the updates of all dependencies into branch configurations.

`flattenUpdates()` builds the configuration of each update in this order:

1. The manager configuration (`getManagerConfig`).
2. The package file. Renovate adds `parentDir` and `packageFileDir`.
3. The dependency.
4. The update from the lookup.
5. The datasource defaults.
6. `packageRules` (stage `datasource-merge`).
7. The object of the update type, for example `major` or `digest`.
8. `packageRules` again (stage `update-type-merge`).
9. The manager-scoped options `minimumReleaseAgePackageManager` and `minimumReleaseAgePackageManagerSync`.
10. For a vulnerability alert: `vulnerabilityAlerts.prConcurrentLimit` and `vulnerabilityAlerts.branchConcurrentLimit`.
11. `applyUpdateConfig()`: `depNameSanitized`, `newNameSanitized`, the `sourceRepo*` fields and the branch name.

Renovate adds one `lockFileMaintenance` update for each package file if the manager supports it and the option is enabled. It also adds lock file remediations for vulnerabilities if the manager has `updateLockedDependency`. At the end, it removes updates with `enabled: false` or a `skipReason`.

Branch name:

1. The default template of `branchName` is `{{{branchPrefix}}}{{{additionalBranchPrefix}}}{{{branchTopic}}}`. The default `branchPrefix` is `renovate/`.
2. The default `branchTopic` starts with `{{{depNameSanitized}}}-{{{newMajor}}}`. Then it adds `.{{{newMinor}}}` for a patch with `separateMinorPatch` or a minor with `separateMultipleMinor`. Then it adds `.x`, and `-lockfile` for a lock file update. An example is `renovate/lodash-4.x`.
3. For a group (`groupName` set, not a `replacement`), the `group` object gives `branchTopic: {{{groupSlug}}}`. `groupSlug` defaults to the slug of `groupName` in lower case. Renovate adds a prefix: `major-` (major with `separateMajorMinor`), `major-<N>-` (also with `separateMultipleMajor`), `minor-<N>.<M>-` (with `separateMultipleMinor`), `patch-` (with `separateMinorPatch`) or `lock-file-maintenance-`.
4. If `hashedBranchLength` has a value, the name is `branchPrefix` and the start of a hash of the compiled `additionalBranchPrefix` and `branchTopic`. The hash part has `hashedBranchLength` minus the length of `branchPrefix` characters, but 6 or more.
5. Renovate cleans the name. It removes or replaces invalid Git characters, dots and dashes at the start or the end, white space and double dashes. `branchNameStrict` also replaces all special characters.

`branchifyUpgrades()` collects the updates by branch name. Two updates of one branch can change the same package file, dependency and current value to different new values. In this case, Renovate keeps the first and logs `Ignoring upgrade collision`.

`generateBranchConfig()` makes one branch configuration:

- It uses the group settings if the branch has a group name and more than one dependency name or more than one new version. A group with one update uses them only if `groupSingleUpdates` is true.
- The branch takes the configuration of its first update, after a sort by file position and `depName`.
- `automerge` is true only if all updates have `automerge: true`.
- `labels` and `addLabels` are the union of all updates.
- `updateType` is `major` if one update is `major`.
- `minimumGroupSize` is the highest value of the updates.
- `dependencyDashboardApproval` is true if one update has it. `dependencyDashboardPrApproval` is true if one update has `prCreation: approval`.
- It compiles `commitMessage` and `prTitle` (see 2.26). A secret in either throws `config-secrets-exposed`.
- It sets `recreateClosed` (see 2.22).

`sortBranches()` gives the order of the branch loop:

1. Vulnerability alerts first.
2. Higher `prPriority` first (default 0).
3. Update type in this order: `pin`, `digest`, `patch`, `minor`, `major`, `lockFileMaintenance`.
4. `prTitle` in natural sort order.

Sources: renovate/lib/workers/repository/updates/flatten.ts:L26-L310, renovate/lib/workers/repository/updates/branch-name.ts:L13-L159, renovate/lib/workers/repository/updates/branchify.ts:L21-L138, renovate/lib/workers/repository/updates/generate.ts:L232-L620, renovate/lib/workers/repository/process/sort.ts:L4-L42, renovate/lib/config/options/index.ts:L2250-L2265, L2818-L2846, L3012-L3053.

## 2.16 Branch worker

Purpose: the branch worker decides if Renovate creates, updates, rebases, automerges or skips one branch. Then it calls the pull request worker.

Inputs: one `BranchConfig`, the limit counters, the Dependency Dashboard checks.

Outputs: a `ProcessBranchResult` with `result`, `prNo`, `prBlockedBy`, `commitSha` and `updatesVerified`.

Before the loop, `writeUpdates()` computes the counters (see 2.19). It skips branches with `skippedForLookupFailure` and sets their result to `error`. Then it calls `processBranch()` for each branch in the sort order. If a branch returns `automerged` with `automergeType` `branch` or `pr`, `writeUpdates()` stops and returns `automerged`. With `pr-comment` or `label`, the loop continues.

`processBranch()` does these steps in this order. "Dashboard check" means that the branch is checked on the Dependency Dashboard or in `checkedBranches`:

1. It checks if the branch exists. If not, and `branchPrefixOld` differs, it looks for the old branch name.
2. New branch and fewer updates than `minimumGroupSize`, without a dashboard check: result `minimum-group-size-not-met`.
3. If a pull request is open, `rebaseCheck()` looks for a rebase request (see 2.17).
4. If no pull request is open, or `automerge` is true, `prAlreadyExisted()` looks for a closed pull request with the same branch name and title. It does not look if `recreateClosed` is true.
   - A merged pull request: Renovate sets `automerge` to false and `automergedPreviously` to true.
   - A closed pull request, no open pull request, no dashboard check: `handleClosedPr()` adds an "ignore" comment and deletes the branch. Result `already-existed`.
5. New branch with `pendingChecks` and no `unpend`: result `pending`.
6. New branch with `mode=silent` or `dependencyDashboardApproval`, without a dashboard check: result `needs-approval`.
7. New branch and the branch limit is reached, without a dashboard check: result `branch-limit-reached`.
8. The per-run commit limit is reached, without a rebase request, a dashboard check or a vulnerability alert: result `commit-per-run-limit-reached`.
9. The hourly commit limit is reached, with the same exceptions: result `commit-hourly-limit-reached`.
10. For a branch that exists:
    1. A pull request with `stopUpdatingLabel` (default `stop-updating`), without a dashboard check or a checked rebase box: result `no-work`.
    2. `pendingChecks` without `unpend`: result `pending` (see 2.14).
    3. If the pull request is not open, Renovate throws `repository-changed`.
    4. If another author changed the branch, or a user changed the target branch, Renovate adds the comment "Edited/Blocked Notification". Without a dashboard check or a rebase request, the result is `pr-edited`.
    5. A changed branch without a pull request and without a dashboard check needs a closed pull request with the same SHA (or no SHA). Otherwise the result is `pr-edited`.
11. The schedule check runs (see 2.18). It can give `not-scheduled` or `update-not-scheduled`.
12. `computeInternalChecksStatus()` runs (see 2.14). It can give `pending`.
13. `decideBranchReuse()` and `shouldReuseExistingBranch()` decide if Renovate keeps the branch commit (see 2.17). `skip-update` gives `no-work`.
14. Unless Renovate reuses the branch and the commit fingerprint matches the cache, it computes the files:
    1. It checks out the base branch and updates the package files.
    2. It updates the lock files and other artifacts, the npm additional files and the GitHub Actions lock file.
    3. If Renovate reused the branch but a file must change, it starts `processBranch()` again with a forced rebase.
    4. It gets the changelogs if `fetchChangeLogs` is `branch` (see 2.27).
    5. It runs `postUpgradeTasks`, but only if a package file or an artifact changed. First it runs the tasks with `executionMode: update` for each update, then each different set of tasks with `executionMode: branch` one time. A command must match `allowedCommands` (Section 5).
    6. It applies `bumpVersion` to the package file or artifact.
    7. If an artifact failed and the newest version is less than 2 hours old, a new branch throws `lockfile-error`. This error ends the repository run. An older version, a version without a release timestamp, or a branch that exists continues with the error.
    8. It computes the conflict state. It commits with force if the user requested a rebase, the branch is new or the branch is conflicted.
    9. It compiles the commit body and trailers and commits all changed files as one commit (see 2.17).
    10. It checks out the base branch again and sets the artifact status check.
15. If a pull request exists, a new commit exists and `usePlatformAutomerge` is true, Renovate calls `reattemptPlatformAutomerge()` where the platform supports it.
16. No new commit and no branch: result `no-work`. Renovate logs a warning if an artifact failed.
17. It sets the status checks for stability and Merge Confidence.
18. New commit, no pull request, `prCreation` not `immediate`, no artifact error and no user rebase: result `pending`.
19. If there is no new commit, or `ignoreTests` is true, and no artifact error exists, `tryBranchAutomerge()` runs (see 2.21).
20. `ensurePr()` runs (see 2.20). Without a pull request, `prBlockedBy` gives the result:

    | `prBlockedBy` | Result |
    | --- | --- |
    | `NeedsApproval` | `needs-pr-approval` |
    | `AwaitingTests` | `pending` |
    | `BranchAutomerge` | `done` |
    | `RateLimited` | `pr-limit-reached` (vulnerability alert: `error`, because the map has no entry) |
    | `Error` | `error` |

21. With a pull request, Renovate sets the status checks again, because GitLab "merge request pipelines" can start only after the pull request exists. It adds or removes the artifact comments. If no artifact error exists, `automerge` is true, and there is no new commit or `ignoreTests` is true, `checkAutoMerge()` runs.
22. Final result: `automerged`, `pr-created` (new branch) or `done`.

`handleBranchError()` maps errors. These errors end the repository run: HTTP 404 (`repository-changed`), `rate-limit-exceeded`, `repository-changed`, bad credentials, `integration-unauthorized`, `lockfile-error`, disk space, `Resource not accessible by integration`, authentication failure, `fatal: bad revision`, `config-validation` and `temporary-error`. `pr-already-in-merge-queue` gives `done`. All other errors give `error`, and the loop continues.

Sources: renovate/lib/workers/repository/process/write.ts:L149-L272, renovate/lib/workers/repository/update/branch/index.ts:L73-L844, renovate/lib/workers/repository/update/branch/check-existing.ts:L11-L146, renovate/lib/workers/repository/update/branch/handle-existing.ts:L13-L95, renovate/lib/workers/repository/update/branch/pr-blocked-by.ts:L4-L31, renovate/lib/workers/repository/update/branch/errors.ts:L31-L123, renovate/lib/workers/repository/update/branch/execute-post-upgrade-commands.ts:L379-L426, renovate/lib/workers/types.ts:L143-L168.

## 2.17 Rebase, branch reuse and commits

Purpose: decide when Renovate makes a new commit on a branch that exists.

Renovate does not run `git rebase`. A "rebase" means: Renovate applies all updates again to the head of the base branch and force-pushes one new commit.

A user can request a rebase in these ways (`rebaseCheck()`):

- The pull request title starts with `rebase!`.
- The pull request has `rebaseLabel` (default `rebase`). Renovate removes the label.
- The rebase checkbox in the pull request body is checked (`<!-- rebase-check -->`).
- The Dependency Dashboard has a `rebase` check, or "rebase all open" (`rebase-all-open-prs`, or `rebaseAllOpenBranches` in the global configuration).

`decideBranchReuse()` applies these rules in this order:

| Step | Condition | Action |
| --- | --- | --- |
| 1 | Forced rebase (a second call of `processBranch()`) | new commit from the base branch |
| 2 | User rebase request | new commit |
| 3 | `checkedBranches` entry (`global-config`) | new commit |
| 4 | Dashboard "approve all pending", "all rate-limited" or "all awaiting schedule" | keep the configured `reuseExistingBranch` |
| 5 | Branch exists, `rebaseWhen=never`, no `keepUpdatedLabel` on the pull request, no dashboard check | no update (`no-work`) |
| 6 | Pull request target branch is not the configured base branch | new commit on the new base |
| 7 | Commit fingerprint does not match the cache | new commit |
| 8 | All other cases | `shouldReuseExistingBranch()` decides |

`shouldReuseExistingBranch()` first resolves `rebaseWhen=auto` and `rebaseWhen=automerging`. The first rule that applies gives the value:

1. The pull request has `keepUpdatedLabel`: `behind-base-branch`.
2. The base branch has a merge queue (GitHub) or merge train (GitLab): `conflicted`.
3. `automerge` is true: `behind-base-branch`.
4. The value is `automerging`: `never`.
5. The platform requires branches that are up to date (`getBranchForceRebase`, on `bitbucket-server`, `github`, `gitlab`): `behind-base-branch`.
6. All other cases: `conflicted`.

Then it applies these rules:

1. With `behind-base-branch` or `keepUpdatedLabel`: if the branch is behind the base branch and not changed by another author, Renovate makes a new commit. If another author changed it, Renovate keeps it.
2. If the branch is conflicted and not changed by another author, Renovate makes a new commit. Exception: with `rebaseWhen=never` and no `keepUpdatedLabel`, Renovate keeps the branch.
3. If one package file has the range strategy `update-lockfile` and another strategy in the same branch, Renovate makes a new commit.
4. In all other cases, Renovate keeps the branch. It still computes the files from the branch content. If a file must change, it starts again with a new commit from the base branch.

| `rebaseWhen` | Rule (default `auto`) |
| --- | --- |
| `auto` | Resolved as given above. |
| `automerging` | Resolved as given above. Without automerge, Renovate does not rebase. |
| `never` | No update of the branch unless a user requests it. |
| `conflicted` | New commit only if the branch is conflicted. |
| `behind-base-branch` | New commit when the branch is one or more commits behind the base branch. |

A newer version of a dependency also gives a new commit, because the files change. The branch keeps one commit.

Commit rules (`commitFilesToBranch()`):

- Renovate commits the changed package files and artifacts, without the paths in `excludeCommitPaths`.
- No changed file gives no commit.
- A secret in the branch name, the commit message or the trailers throws `config-secrets-exposed`.
- `dryRun` logs the commit and does not push.
- `platformCommit` selects a commit through the platform API instead of `git push` (Section 4).

Sources: renovate/lib/workers/repository/update/branch/check-existing.ts:L98-L146, renovate/lib/workers/repository/update/branch/reuse.ts:L37-L250, renovate/lib/workers/repository/update/branch/commit.ts:L13-L91, renovate/lib/workers/repository/update/pr/body/controls.ts, renovate/docs/usage/updating-rebasing.md, renovate/docs/usage/configuration-options.md (`rebaseWhen`, `keepUpdatedLabel`), renovate/lib/config/options/index.ts:L2426-L2491.

## 2.18 Schedules

Purpose: limit the times when Renovate creates branches (`schedule`) and automerges (`automergeSchedule`).

The schedule does not start Renovate. The administrator starts runs, for example with `cron`. The schedule only tells a run what it can do.

`isScheduledNow(config, key)` applies these rules:

1. A value that is empty, `''` or `at any time` matches at all times. The default of `schedule` and `automergeSchedule` is `["at any time"]`.
2. A single string becomes a list, and Renovate logs a warning.
3. `hasValidSchedule()` checks each entry. If one entry is not valid, Renovate logs a warning and treats the whole schedule as "always".
4. If `timezone` is set and valid, Renovate converts the current time to it. An invalid time zone logs a warning and gives "always".
5. Without `timezone`, the code uses the local time zone of the process (luxon `DateTime.local()`, and `croner` without a `timezone` option). The documentation says that the default is UTC (`scheduling.md` L17 and L81). The official image `ghcr.io/renovatebot/renovate` 45.3.2 sets no `TZ` variable. Its `Env` has only `PATH`, `BASH_ENV`, `ENV`, `LANG` and `LC_ALL`. Thus the effective zone in the official image is the image default. (Inference: UTC, unless `TZ` or `/etc/localtime` sets another zone.)
6. The schedule matches if one or more entries match (OR).

Rules for a cron entry (library `croner`):

- The text must start with `*`, and the minute field must match every minute. The documentation also says that the entry must have five fields.
- `domAndDow: true` applies: if an entry limits both the day of the month and the day of the week, both must match. For example `* * 1-7 * 4` is the first Thursday of a month.
- Renovate looks for the next cron time after one millisecond before the current minute. The entry matches if that time is the current minute.

Rules for a "later" text entry (library `@breejs/later`, deprecated):

- `every month` and `monthly` become `before 5am on the first day of the month`.
- `fixShortHours()` normalizes short hour forms.
- The text must parse, must not set minutes, and must set months, days of the week or a time of day.

Where Renovate checks the schedules:

| Check | Place | Effect when out of schedule |
| --- | --- | --- |
| `schedule` | `processBranch()`, step 11 | New branch: `not-scheduled`. Branch exists and `updateNotScheduled=false` and no rebase request: `update-not-scheduled`. No pull request and no branch automerge: `not-scheduled`. Otherwise Renovate updates the branch and pull request. |
| `automergeSchedule` | `tryBranchAutomerge()` | `off schedule`. Result `not-scheduled`, but a user rebase request forces a pull request. |
| `automergeSchedule` | `checkAutoMerge()` | No merge (`prAutomergeBlockReason: off schedule`). |

A dashboard check bypasses the `schedule` check. `updateNotScheduled` defaults to `true`. The pull request body shows both schedules and the time zone, or `(UTC)` if no time zone is set. The code writes the fixed text `(UTC)`. It does not read the process time zone.

WARNING: With `platformAutomerge=true`, the platform merges the pull request when its checks pass. Renovate cannot enforce `automergeSchedule` in that case.

Sources: renovate/lib/workers/repository/update/branch/schedule.ts:L10-L217, renovate/lib/workers/repository/update/branch/index.ts:L319-L350, renovate/lib/workers/repository/update/branch/automerge.ts:L29-L31, renovate/lib/workers/repository/update/pr/automerge.ts:L49-L55, renovate/lib/workers/repository/update/pr/body/config-description.ts:L8-L54, renovate/docs/usage/key-concepts/scheduling.md:L15-L18, L79-L112, renovate/docs/usage/configuration-options.md (`schedule`, `automergeSchedule`, `timezone`, `updateNotScheduled`), renovate/lib/config/options/index.ts:L1217-L1253, image configuration of `ghcr.io/renovatebot/renovate:45.3.2` (spec/data/05-selfhosted/cfg-45.3.2.json).

## 2.19 Limits

Purpose: limit the rate of pull requests, branches and commits.

At the start of `writeUpdates()`, Renovate computes the counters:

| Counter | Value at the start |
| --- | --- |
| `ConcurrentPRs` | Open pull requests of the branches in this run, without vulnerability alerts and without the onboarding branch |
| `VulnerabilityConcurrentPRs` | The same, for vulnerability alert branches |
| `Branches` | Branches of this run that exist, without vulnerability alerts |
| `VulnerabilityBranches` | The same, for vulnerability alert branches |
| `HourlyPRs` | Pull requests of `platform.getPrList()` with a source branch that starts with `branchPrefix` and is not the onboarding branch. The creation time must be after the start of the current UTC hour. |
| `HourlyCommits` | Branches of this run whose last commit is after the start of the current UTC hour. The repository cache gives the time, else the SCM. |

During the run, Renovate adds 1 to `ConcurrentPRs` (or `VulnerabilityConcurrentPRs`) and `HourlyPRs` for each new pull request. It adds 1 to `Branches` (or `VulnerabilityBranches`) for each new branch. Each `git push` of a branch commit adds 1 to `HourlyCommits` and to the global `Commits` limit. A branch automerge push and a platform-native commit add 1 to `Commits` only.

`calcLimit()` gets the limit of a branch from its updates. It takes the lowest value. If one update has `0` or `null`, the branch has no limit. For `branchConcurrentLimit`, an update without a number uses its `prConcurrentLimit`.

| Option | Default | Window | Checked in | Bypass |
| --- | --- | --- | --- | --- |
| `prHourlyLimit` | `2` | Current UTC clock hour (`:00` to `:59`) | `isLimitReached('Branches')` for a new branch, and `isLimitReached('ConcurrentPRs')` before `createPr` | Dashboard check. Vulnerability alerts skip this limit. |
| `prConcurrentLimit` | `10` | Open pull requests | `ensurePr()` before `createPr` | Dashboard check. Vulnerability alerts use their own counter. |
| `branchConcurrentLimit` | `null` (uses `prConcurrentLimit`) | Branches that exist | `processBranch()`, new branches only | Dashboard check. Vulnerability alerts use their own counter. |
| `commitHourlyLimit` | `0` (no limit) | Current UTC clock hour | `processBranch()`, before Renovate computes the files | Rebase request, dashboard check, vulnerability alert |
| `prCommitsPerRunLimit` | `0` (no limit), global-only | One process run, all repositories | The repository loop (2.7) and `processBranch()` | Rebase request, dashboard check, vulnerability alert |

`0` means "no limit" for all options in the table. The `vulnerabilityAlerts` object sets `prConcurrentLimit: 0` by default.

NOTE: `isLimitReached('Branches')` and `isLimitReached('ConcurrentPRs')` both check `prHourlyLimit` first. Thus `prHourlyLimit` can also stop the creation of a new branch, before Renovate creates a pull request.

A branch that a limit blocks shows in the "Rate-Limited" section of the Dependency Dashboard. The `unlimit` check or "Create all rate-limited PRs at once" bypasses the limits for that branch.

Sources: renovate/lib/workers/global/limits.ts:L11-L259, renovate/lib/workers/repository/process/limits.ts:L13-L144, renovate/lib/workers/repository/process/write.ts:L163-L183, L246-L255, renovate/lib/workers/repository/update/branch/index.ts:L190-L227, renovate/lib/workers/repository/update/pr/index.ts:L564-L588, renovate/lib/util/git/index.ts:L1278, L1576-L1577, renovate/lib/modules/platform/github/index.ts:L2634, renovate/lib/workers/repository/updates/flatten.ts:L80-L100, renovate/lib/config/options/index.ts:L1465-L1471, L2603-L2632, L2769-L2786, renovate/docs/usage/configuration-options.md (`prHourlyLimit`, `prConcurrentLimit`, `branchConcurrentLimit`, `commitHourlyLimit`).

## 2.20 Pull request worker

Purpose: create or update the pull request of a branch, or report why Renovate did not create it.

Inputs: the branch configuration after the commit.

Outputs: `{type: 'with-pr', pr}` or `{type: 'without-pr', prBlockedBy}`.

`ensurePr()` does these steps in this order:

1. It computes a fingerprint of the configuration that the body uses.
2. It gets the open pull request of the branch. If none exists, `tryReuseAutoclosedPr()` can reopen one (GitHub only). The title of the closed pull request must end with ` - autoclosed`. Its close time must be 7 days ago or less.
3. Pull request cache: Renovate returns the pull request without other work if all these conditions are true:
   - The pull request exists, and its rebase box is not checked.
   - The cached body fingerprint matches.
   - The cache shows no edit in the last 24 hours.
   - `autoApprove` is false.
4. An artifact error or a dashboard `approvePr` or `unpend` check sets `forcePr`.
5. If no pull request exists, these rules apply in this order:
   1. Branch automerge applies if `automerge=true`, `automergeType` starts with `branch` and `forcePr` is false. If the branch status stays `yellow` for `prNotPendingHours` (default 25) or more after the last commit, Renovate sets `forcePr`. This timeout check runs only if `stabilityStatus` is not `yellow`. Renovate creates a pull request only if `forcePr` is set or the status is `red`. Otherwise it returns `BranchAutomerge`.
   2. `prCreation=status-success`: a status that is not `green` returns `AwaitingTests`.
   3. `prCreation=approval` without a dashboard approval returns `NeedsApproval`.
   4. `prCreation=not-pending` without `forcePr`: a `yellow` status returns `AwaitingTests` while the branch waits for checks. Without a dashboard check, the branch waits if `stabilityStatus` is set and not `yellow`, or if less than `prNotPendingHours` passed since the last commit.
6. It gets the changelogs for updates with `fetchChangeLogs=pr` (default). It removes release notes that appear two times. Without a `github.com` token, the body gets a note. See 2.27.
7. It builds the labels and the body. The default `prBodyTemplate` is `{{{header}}}{{{table}}}{{{warnings}}}{{{notes}}}{{{changelogs}}}{{{configDescription}}}{{{controls}}}{{{footer}}}`. The body has a debug data block with `createdInVer`, `updatedInVer` and `targetBranch`. A new pull request also gets `labels` in this block.
8. Pull request that exists:
   - If `automerge` is true, the status is `red` and the pull request has no assignee, Renovate adds assignees and reviewers.
   - Renovate compares the target branch, the title (without emoji), the body hash and the labels. If all are the same and `autoApprove` is false, it returns the pull request.
   - Otherwise it calls `platform.updatePr()` with the new title, body, labels and target branch.
9. New pull request:
   - Without a dashboard check, a reached `prConcurrentLimit` or `prHourlyLimit` returns `RateLimited`.
   - `platform.createPr()` runs with `draftPR`, `milestone`, the labels and the platform options (`usePlatformAutomerge`, `automergeStrategy`, `autoApprove` and others).
   - If the platform reports that a pull request already exists, the result is `Error`. A bad gateway response makes Renovate delete the branch.
   - If branch automerge failed, Renovate adds the comment "Branch automerge failure", unless `suppressNotifications` has `branchAutomergeFailure`.
   - Renovate adds assignees and reviewers, but not for an automerge pull request whose status is not `red`, unless `assignAutomerge` is true.
10. `dryRun` logs the action and does not create or update.

Labels: `prepareLabels()` takes the union of `labels` and `addLabels`. It compiles the templates, cuts each label to `platform.labelCharLimit()` characters (50 if the platform does not set it) and sorts the list. On a pull request that exists, Renovate changes the labels only if all these conditions are true:

- The debug data of the body has `labels`. A pull request from before this feature has none.
- The configured labels differ from the labels in the debug data.
- The current labels equal the labels in the debug data, so no user changed them.

Participants: `addParticipants()` adds `assignees` and `reviewers`. With `assigneesFromCodeOwners` or `reviewersFromCodeOwners`, it adds the code owners. `assigneesSampleSize` limits the assignees. Renovate also adds `additionalReviewers`.

| `prCreation` | Rule (default `immediate`) |
| --- | --- |
| `immediate` | Create the pull request in the same run as the branch. |
| `not-pending` | Wait until the checks are not `yellow`, or until `prNotPendingHours` passed. |
| `status-success` | Create the pull request only if the branch status is `green`. |
| `approval` | Create the branch in the same run. Create the pull request after a dashboard approval. |

NOTE: The documentation warns that a branch without external checks has the status `pending`. With `prCreation=not-pending`, a rebase restarts the `prNotPendingHours` timer. The documentation also says that Renovate disables `prNotPendingHours` if `minimumReleaseAge` is not zero.

Sources: renovate/lib/workers/repository/update/pr/index.ts:L61-L673, renovate/lib/workers/repository/update/pr/pr-reuse.ts:L7-L62, renovate/lib/workers/repository/update/pr/pr-fingerprint.ts:L87-L107, renovate/lib/workers/repository/update/pr/body/index.ts, renovate/lib/workers/repository/update/pr/labels.ts:L21-L99, renovate/lib/workers/repository/update/pr/participants.ts, renovate/lib/workers/repository/changelog/index.ts, renovate/lib/config/options/index.ts:L2588-L2601, L2941-L2950, L3754-L3761, renovate/docs/usage/configuration-options.md (`prCreation`, `prNotPendingHours`).

## 2.21 Automerge

Purpose: merge updates without a human, when the checks pass.

`automerge` defaults to `false`. A branch automerges only if all its updates have `automerge: true`. If a merged pull request with the same branch and title exists, Renovate disables automerge for the branch.

| `automergeType` | What Renovate does | Platform automerge |
| --- | --- | --- |
| `pr` (default) | Creates a pull request. In a later run without a new commit, `checkAutoMerge()` merges it with `platform.mergePr()` and `automergeStrategy`. | Yes, if `platformAutomerge=true` |
| `branch` | Does not create a pull request. `tryBranchAutomerge()` merges the branch into the base branch and pushes. Renovate creates a pull request only as a fall-back. | Yes, for the fall-back pull request |
| `pr-comment` | Adds `automergeComment` (default `automergeComment`) as a comment, for a merge bot. Before that, a rebase request removes the old comment. | No |
| `label` | Adds `automergeLabel` (default `automerge`) to the pull request, for a merge bot or a platform rule. | No |

`tryBranchAutomerge()` applies these rules in this order:

1. Not `automerge` with `automergeType=branch`: `no automerge`.
2. Out of `automergeSchedule`: `off schedule`.
3. A pull request exists: `automerge aborted - PR exists`.
4. The branch status (with `internalChecksAsSuccess`; `ignoreTests=true` gives `green`) is `green`: Renovate checks out the base branch and calls `mergeAndPush()`. The push is a fast-forward merge (`git merge --ff-only`). After success, Renovate deletes the branch. The result is `automerged`.
5. Errors: "unrelated histories", "Not possible to fast-forward" or "behind" gives `stale`. A merge queue gives `automerge aborted - merge queue`. A protected branch gives `not ready` (status checks) or `failed`.
6. Status `red`: `branch status error`.

A `stale` result with `rebaseWhen` `conflicted` or `never`, and the results `automerge aborted - merge queue`, `automerge aborted - PR exists`, `branch status error` and `failed`, set `forcePr`. Thus Renovate creates a pull request.

`checkAutoMerge()` for a pull request applies these rules in this order:

1. Out of `automergeSchedule`: no merge.
2. Merge queue and the pull request is already in it: no merge (`InMergeQueue`).
3. The branch is conflicted: no merge.
4. The platform reports `cannotMergeReason` and `ignoreTests` is false: no merge.
5. The branch status is not `green`: no merge.
6. Another author changed the branch: no merge.
7. `pr-comment`: add the comment. `label`: add the label. The result counts as `automerged`, but the branch stays.
8. Otherwise `platform.mergePr()` runs. With a merge queue, the pull request goes into the queue, and Renovate does not delete the branch. This result is not `automerged` (`InMergeQueue`), because the base branch did not change yet. Without a merge queue, Renovate deletes the branch if `pruneBranchAfterAutomerge` is true (default).

Interaction with `platformAutomerge` (default `true`):

- `getPlatformPrOptions()` sets `usePlatformAutomerge` to true only if `automerge` is true, `automergeType` is `pr` or `branch`, and `platformAutomerge` is true.
- Renovate passes this flag to `createPr()` and `updatePr()`. The platform then enables its native automerge on the pull request.
- After each new commit on a branch with a pull request, Renovate calls `reattemptPlatformAutomerge()` (see 2.16, step 15). The platform modules `azure`, `bitbucket-server`, `github` and `gitlab` have this function.
- `platformAutomerge` is available for `azure`, `bitbucket-server`, `forgejo`, `gitea`, `github` and `gitlab`. On other platforms, Renovate automerge applies.
- Renovate also runs its own `checkAutoMerge()`. Thus the merge can come from the platform or from Renovate. (Inference from the code paths.)
- The platform can merge a branch that is behind the base branch. Thus `rebaseWhen=auto` does not guarantee an up-to-date merge.

WARNING: With `platformAutomerge=true`, the platform can merge a pull request with failed or absent tests if the branch protection does not require status checks. On GitHub, select one or more required status checks.

A branch automerge and a pull request merge through `checkAutoMerge()` both give the branch result `automerged`. A pull request that goes into a merge queue does not give this result. For `automergeType` `branch` and `pr`, `writeUpdates()` stops the branch loop, and the repository worker runs one more time, because the base branch changed. For `pr-comment` and `label`, the loop continues, because a merge bot merges later.

Sources: renovate/lib/workers/repository/update/branch/automerge.ts:L10-L112, renovate/lib/workers/repository/update/pr/automerge.ts:L16-L208, renovate/lib/workers/repository/update/pr/index.ts:L61-L81, renovate/lib/workers/repository/update/branch/index.ts:L576-L599, L640-L694, L796-L810, renovate/lib/workers/repository/process/write.ts:L238-L245, renovate/lib/workers/repository/index.ts:L164-L170, renovate/lib/util/git/index.ts:L1260-L1278, renovate/lib/config/options/index.ts:L2704-L2759, L2810-L2815, L3851-L3863, renovate/docs/usage/configuration-options.md (`automerge`, `automergeType`, `automergeSchedule`, `platformAutomerge`).

## 2.22 Branch and pull request states

Purpose: list the states that a Renovate branch and its pull request can have, and the events that change them.

Renovate finds its pull requests through the platform API. It matches the branch name and the pull request title. It does not store a separate state.

`recreateClosed` decides if a closed pull request blocks a new one. `generateBranchConfig()` sets it from `recreateWhen` (default `auto`):

| `recreateWhen` | `recreateClosed` |
| --- | --- |
| `always` | true for all branches |
| `auto` | true only for "immortal" branches (see the list below). Else false. |
| `never` | false for all branches |

With `recreateWhen=auto`, these branches are immortal:

- Lock file maintenance branches.
- A group with one update and `groupSingleUpdates=true`.
- A branch whose updates go to different versions. The title then has no version.
- A digest branch with different new values.

The pull request body shows `👻 Immortal` if `recreateClosed` is true. Otherwise it shows `🔕 Ignore`.

| State or event | Condition | Renovate action | Branch result | Dashboard section |
| --- | --- | --- | --- | --- |
| Create | New update, all checks pass | Create the branch, the commit and the pull request | `pr-created` | "Open" |
| Update | New version, or a file must change | New commit from the base branch | `done` | "Open" |
| Rebase | Behind or conflicted, as given in 2.17 | New commit from the base branch | `done` | "Open" |
| Manual rebase | `rebase!` title, `rebaseLabel`, checkbox, dashboard `rebase` | New commit, also if another author changed the branch | `done` | "Open" |
| Edited | Another author made the last commit, no rebase request | Comment "Edited/Blocked Notification", no push | `pr-edited` | "PR Edited (Blocked)" |
| Closed by user | Closed pull request with the same branch and title, `recreateClosed=false` | Comment with the ignore text, delete branch | `already-existed` | "PR Closed (Blocked)" |
| Immortal | `recreateClosed=true` | No check for a closed pull request, so Renovate creates it again | `pr-created` | "Open" |
| Merged before | A merged pull request has the same branch and title | Disable automerge for the branch | as other rows | none |
| Autoclose | Branch not in the branch list of this run, not changed by another author | Add ` - autoclosed` to the title, close the pull request, delete the branch | none | none |
| Abandoned | Branch not in the branch list, changed by another author | Add ` - abandoned` to the title, comment "Autoclosing Skipped", keep the branch | none | none |
| Reopen | GitHub, closed for 7 days or less, title ends with ` - autoclosed` | Reopen the pull request | as other rows | "Open" |
| Blocked by limits | 2.19 | No branch or no pull request | `branch-limit-reached`, `pr-limit-reached`, `commit-hourly-limit-reached`, `commit-per-run-limit-reached` | "Rate-Limited" |
| Out of schedule | 2.18 | No branch, or no update | `not-scheduled`, `update-not-scheduled` | "Awaiting Schedule" (only `not-scheduled`) |
| Needs approval | `dependencyDashboardApproval` or `mode=silent` | No branch | `needs-approval` | "Pending Approval" |
| Needs pull request approval | `prCreation=approval` | Branch, no pull request | `needs-pr-approval` | "PR Creation Approval Required" |
| Internal checks | `pendingChecks`, or `prCreation` waits for checks | No branch, or branch without pull request | `pending` | "Pending Status Checks" |
| Branch automerge waits | `prBlockedBy=BranchAutomerge` | Branch, no pull request | `done` | "Pending Branch Automerge" |
| Automerged | 2.21 | Merge, delete branch | `automerged` | none |
| Stop label | `stopUpdatingLabel` on the pull request | No change | `no-work` | "Open" |
| Group too small | Fewer updates than `minimumGroupSize` | No branch | `minimum-group-size-not-met` | "Group Size Not Met" |
| Error | 2.16 | No change | `error` | "Errored" |

Rules of `pruneStaleBranches()`:

1. Renovate does not prune if `branchList` does not exist or a lookup failed in this run. It also does not prune if `defaultBranch` has no value or `branchPrefix` is empty.
2. Stale branches start with `branchPrefix` and are not in the branch list of this run. Renovate never prunes `<branchPrefix>reconfigure` or `<branchPrefix>lock-file-maintenance`.
3. If `pruneStaleBranches` is false (default `true`), Renovate does nothing.
4. In multi-base mode, Renovate gets the base branch from the branch name.
5. Renovate gets the open pull request again without cache. If the refresh fails, Renovate skips the branch. If the pull request is no longer open, Renovate does not change it. Renovate then treats the branch as a branch without a pull request (rule 6).
6. A branch without a pull request: Renovate deletes it, unless another author changed it.

Sources: renovate/docs/usage/key-concepts/pull-requests.md, renovate/lib/workers/repository/updates/generate.ts:L257-L407, renovate/lib/workers/repository/update/pr/body/config-description.ts:L42-L52, renovate/lib/workers/repository/finalize/prune.ts:L16-L233, renovate/lib/workers/repository/update/pr/pr-reuse.ts:L7-L62, renovate/lib/workers/repository/dependency-dashboard.ts:L507-L635, renovate/lib/config/options/index.ts:L2449-L2455, L3581-L3586.

## 2.23 Dependency Dashboard

Purpose: show the state of all updates in one issue, and let users approve, force or rebase updates through checkboxes.

`dependencyDashboard` is an object. Its default is `enabled: false`, `autoclose: false`, `title: "Dependency Dashboard"`, `osvVulnerabilitySummary: "none"`, `reportAbandonment: true`, `pinned: false`, `customize: {}` and a default `header`. The preset `:dependencyDashboard` sets `enabled: true`. `config:recommended` extends `:dependencyDashboard`.

Read (start of `extractDependencies()`):

1. With `mode=silent`, Renovate ignores the checkboxes.
2. Renovate reads the issue only if `dependencyDashboard.enabled` is true, or the configuration has `"dependencyDashboardApproval":true` or `"prCreation":"approval"` somewhere.
3. It finds the issue by its title. It parses the checked boxes.
4. Each name in the global `checkedBranches` gets the check `global-config`. `rebaseAllOpenBranches` acts as the "rebase all open" box.

| Marker in the issue | Section | Effect |
| --- | --- | --- |
| `approve-branch=<name>` | "Pending Approval" | Create the branch. Bypass the gates (see below). |
| `approveGroup-branch=<name>` | "Group Size Not Met" | Bypass `minimumGroupSize`. |
| `unschedule-branch=<name>` | "Awaiting Schedule" | Bypass `schedule`. |
| `unlimit-branch=<name>` | "Rate-Limited" | Bypass the branch, pull request and commit limits. |
| `retry-branch=<name>` | "Errored" | Process the branch again. |
| `approvePr-branch=<name>` | "PR Creation Approval Required", "Pending Branch Automerge" | Set `forcePr`: create the pull request, also instead of branch automerge. |
| `rebase-branch=<name>` | "PR Edited (Blocked)", "Open" | New commit from the base branch. Renovate discards the edits of other authors. |
| `unpend-branch=<name>` | "Pending Status Checks" | Bypass `pendingChecks` and set `forcePr`. |
| `other-branch=<name>` | "Other Branches" | Bypass the gates (see below), the limit check and the `not-pending` wait. |
| `recreate-branch=<name>` | "PR Closed (Blocked)" | Bypass the block of a closed pull request. |
| `approve-all-pending-prs` | "Pending Approval" | Check all boxes of the section. |
| `create-all-awaiting-schedule-prs` | "Awaiting Schedule" | Check all boxes of the section. |
| `create-all-rate-limited-prs` | "Rate-Limited" | Check all boxes of the section. |
| `rebase-all-open-prs` | "Open" | Rebase all open pull requests. |
| `create-config-migration-pr` | "Config Migration Needed" | Create the configuration migration pull request. |

Each marker is an HTML comment, for example ` - [ ] <!-- approve-branch=renovate/lodash-4.x -->`.

Any check of a branch bypasses these gates in `processBranch()`:

- The block of a closed pull request.
- `minimumGroupSize`.
- `dependencyDashboardApproval` and `mode=silent`.
- The branch limit and the commit limits.
- `stopUpdatingLabel`.
- The edited state.
- The schedule.

Only `unpend` and `global-config` bypass `pendingChecks`. Only `approvePr` and `unpend` set `forcePr` in `ensurePr()`. A pull request creation with any check bypasses `prConcurrentLimit` and `prHourlyLimit`. In `mode=silent`, Renovate does not read the issue, so only `checkedBranches` can give a check.

Write (`ensureDependencyDashboard()`, after the branch loop):

1. With `mode=silent`, Renovate does nothing.
2. If the dashboard is not enabled and no update needs approval, Renovate closes the issue.
3. If the repository is not onboarded, Renovate does nothing.
4. If `autoclose` is true and there are no branches, deprecations or replacements, Renovate closes the issue.
5. It builds the body. The parts come in this order:
   1. `header`.
   2. The notice about configuration migration.
   3. "Repository Problems" and "Deprecations / Replacements".
   4. The abandoned packages, if `reportAbandonment` is true.
   5. "Pending Approval", "Group Size Not Met", "Awaiting Schedule", "Rate-Limited" and "Errored".
   6. "PR Creation Approval Required", "PR Edited (Blocked)", "Pending Status Checks" and "Pending Branch Automerge".
   7. The dependency warnings.
   8. "Other Branches", "Open" and "PR Closed (Blocked)".
   9. The vulnerability section.
   10. The detected dependencies.
   11. The footer.
6. The detected dependencies get the space that remains below `platform.maxBodyLength()`.
7. If the body did not change, Renovate does not write. Otherwise it reads the issue again without cache and keeps boxes that a user checked during the run.
8. `platform.ensureIssue()` writes the issue with the templated `labels`, `confidential` and `pinned`. It can reuse an old issue with the title `Update Dependencies (Renovate Bot)`.

`dependencyDashboardApproval` defaults to `false`. The preset `:dependencyDashboardApproval` sets it to `true`.

WARNING: The documentation says not to use `prCreation=approval` together with `dependencyDashboardApproval=true`.

Sources: renovate/lib/workers/repository/dependency-dashboard.ts:L31-L222, L359-L711, renovate/lib/workers/repository/types.ts:L6-L24, renovate/lib/workers/repository/update/branch/index.ts:L81-L321, renovate/lib/workers/repository/update/branch/reuse.ts:L44-L83, renovate/lib/workers/repository/update/pr/index.ts:L183-L220, renovate/lib/config/options/index.ts:L1041-L1160, L3901-L3920, renovate/lib/config/presets/internal/default.preset.ts:L130-L141, renovate/lib/config/presets/internal/config.preset.ts:L26-L47, renovate/docs/usage/key-concepts/dashboard.md, renovate/docs/usage/configuration-options.md (`prCreation`).

## 2.24 Finalize

Purpose: the finalize stage cleans up, saves the cache and reports the repository statistics.

`finalizeRepo()` does these steps in this order:

1. `checkReconfigureBranch()` checks the configuration on the branch `<branchPrefix>reconfigure` if it exists. It reports the result as a branch status with the name `statusCheckNames.configValidation`. It does nothing with `platform=local`.
2. `pruneStaleBranches()` closes or deletes the stale branches (see 2.22).
3. `repositoryCache.saveCache()` saves the repository cache (Section 5).
4. Renovate closes the issues `Action Required: Fix Renovate Configuration` and `Action Required: Add missing credentials`.
5. It deletes the Renovate Git refs and clears the package file store.
6. It gets the pull request list. If one merged pull request is not the onboarding pull request, Renovate sets `repoIsActivated`.
7. `runBranchSummary()` logs the base branches, the branches with a SHA and the inactive branches from the cache.
8. `runRenovateRepoStats()` logs the pull request counts (`total`, `open`, `closed`, `merged`) and `lastPRMergedAt`. It does not count the onboarding pull request.
9. It adds the repository metadata to the run report.

Before `finalizeRepo()`, `setBranchCache()` writes one cache entry for each branch. An entry has the branch name, the SHAs, `prNo`, `isModified`, `pristine`, `automerge`, `prBlockedBy`, `result`, `commitFingerprint` and the update list without URL credentials.

Sources: renovate/lib/workers/repository/finalize/index.ts:L17-L56, renovate/lib/workers/repository/finalize/repository-statistics.ts:L29-L192, renovate/lib/workers/repository/cache.ts:L31-L164, renovate/lib/workers/repository/reconfigure/index.ts:L25-L46.

## 2.25 Repository results and errors

Purpose: map the end state of a repository run to a result code, a status and an exit code.

`handleError()` maps an error to a result code. Some errors also delete `config.branchList`. A code comment gives the reason: Renovate must not clean up branches after these errors.

| Group | Result codes | Exit code (`exitCodeForErrors`) | Status |
| --- | --- | --- | --- |
| Success | `done`, `automerged`, `onboarding` | 0 | from the repository state |
| Repository errors | `forbidden`, `archived`, `blocked`, `cannot-fork`, `disabled`, `disabled-closed-onboarding`, `disabled-by-config`, `disabled-no-config`, `empty`, `fork-missing`, `fork-mode-forked`, `fork`, `mirror`, `not-found`, `no-package-files`, `pending-deletion`, `renamed`, `uninitiated` | 0 | `disabled` |
| System errors | `disk-space`, `out-of-memory` | 3 | from the repository state |
| Platform errors | `authentication-error`, `bad-credentials`, `gpg-failed`, `integration-unauthorized`, `platform-not-found`, `rate-limit-exceeded`, `platform-unknown-error` | 4 | from the repository state |
| Configuration errors | `config-validation`, `config-presets-invalid`, `config-secrets-exposed`, `config-secrets-invalid`, `config-variables-invalid`, `config-git-url-unavailable`, `config-inherit-not-found`, `config-inherit-parse-error` | 5 | `onboarded` for `config-validation` and `config-secrets-exposed` |
| Temporary errors | `repository-changed`, `temporary-error`, `no-vulnerability-alerts` | 6 | from the repository state |
| Other errors | `external-host-error`, `lockfile-error`, `missing-api-credentials` | 7 | `onboarded` for `missing-api-credentials` |
| Unknown | `unknown-error` | 8 | from the repository state |

`processResult()` gives the status in this order:

1. A repository error gives `disabled` and `enabled: false`.
2. `repoIsActivated` gives `activated`: the repository has one or more merged Renovate pull requests.
3. `config-secrets-exposed`, `config-validation`, `missing-api-credentials`, or an onboarded repository, gives `onboarded`.
4. `repoIsOnboarded === false` gives `onboarding`.
5. All other cases give `unknown`.

Special mappings in `handleError()`:

- `config-validation` also creates or updates the issue `Action Required: Fix Renovate Configuration` (`raiseConfigWarningIssue`).
- `missing-api-credentials` also creates the issue about absent credentials.
- An `ExternalHostError` gives `external-host-error`.
- A message with `No space left on device` gives `disk-space`.
- Git messages with `The requested URL returned error: 5`, `remote end hung up unexpectedly` or `access denied or repository not exported` give `external-host-error`.
- `fatal: not a git repository` gives `temporary-error`.
- All other errors log `Repository has unknown error` and give `unknown-error`. The loop continues with the next repository.

Sources: renovate/lib/workers/repository/error.ts:L47-L241, renovate/lib/workers/repository/result.ts:L20-L130, renovate/lib/constants/error-messages.ts:L1-L133, renovate/lib/workers/repository/finalize/index.ts:L28-L40.

## 2.26 Commit messages, pull request titles and semantic commits

Purpose: build the commit message, the commit trailers and the pull request title of one branch. Section 3.17 gives the default templates of the related options.

Inputs: the updates of the branch (see 2.15), the Git log of the clone, the repository cache.

Outputs: `commitMessage`, `prTitle` and `commitTrailers` of the branch, and the `semanticCommits` value of the repository.

**Detection.** If `semanticCommits` is `auto` (default), `detectSemanticCommits()` decides the value in these steps:

1. If the repository cache has a `semanticCommits` value, Renovate uses it.
2. `getCommitMessages()` reads the subjects of the last 20 commits without merge commits (`git log -n 20 --no-merges`, format `%s`).
3. Each subject that matches `^(?:\w*)(?:\((?:.*)\))?!?: (?:.*)$` adds 1 to a score. Each other subject subtracts 1.
4. A score above 0 gives `enabled`. A score of 0 or less gives `disabled`. Renovate writes the result to the repository cache.

Renovate calls the detection in two places. `flattenUpdates()` writes the result to each update. The repository worker writes it to the repository configuration after the extraction (see 2.8, step 3).

The user documentation states three more points:

- Renovate reads the commit messages "in the base branch". The code reads the log of the current checkout and does not name a branch.
- The algorithm is "inspired by" the `conventional-commits-detector` package. The code returns only `enabled` or `disabled`. It does not select one convention.
- Renovate knows only the Conventional Commits style, with the Angular style.

**Semantic settings of a branch.** `generateBranchConfig()` merges the settings of all updates of one branch:

- If one update has `semanticCommits: enabled`, the branch gets `enabled`.
- Then the branch gets the `semanticCommitType` with the highest priority of the updates with `enabled`. The priority list from low to high is `chore, ci, build, fix, feat`. If no such update has a type from this list, the branch keeps the type of its first update.

**Commit message.** `compileCommitMessage()` does these steps in this order:

1. If `semanticCommits` is `enabled` and `commitMessagePrefix` is empty, Renovate makes the prefix `<semanticCommitType>(<semanticCommitScope>):`. Without a scope, the prefix is `<semanticCommitType>:`. Renovate compiles the scope as a template.
2. In that case, if the type has no upper-case letter and does not start with `:`, Renovate sets `toLowerCase`.
3. It compiles `commitMessage` three times, for nested templates. It removes the credentials from URLs.
4. A secret in the result throws `config-secrets-exposed`.
5. It trims the text and changes each run of white space to one space. Thus, a line break in `commitMessage` becomes a space.
6. It changes `to vv<digit>` to `to v<digit>`.
7. If step 2 set `toLowerCase` and `commitMessageLowerCase` is not `never`, it changes the first line to lower case.

A configured `commitMessagePrefix` disables the semantic prefix. The documentation gives the same rule.

**Commit body and trailers.** These steps add text after the subject:

- `generateBranchConfig()` adds a Markdown table with one row for each update with `commitBodyTable: true`. The columns are `datasource`, `package`, `from` and `to`. Renovate removes duplicate rows. An update without a datasource, a package name, a current version or a new version gives no row.
- Before the commit, the branch worker compiles `commitBody` with the `logJSON` and `releases` of the first update. Renovate adds the result after two line breaks and removes the credentials from URLs.
- Then it compiles `commitTrailers`. It drops each trailer that does not match `^[A-Za-z0-9-]+: [^\r\n]+$` and logs a warning. The trailers become the last block of the commit message.

**Pull request title.** `compilePrTitle()` does these steps in this order:

1. If `prTitle` has a value, Renovate compiles it three times, trims it and changes each run of white space to one space. A secret throws `config-secrets-exposed`. With `toLowerCase`, and `commitMessageLowerCase` not `never`, the full title becomes lower case.
2. If `prTitle` is empty (default `null`), the title is the first line of the commit message.
3. If `prTitleStrict` is `false` (default), Renovate adds ` ({{baseBranch}})` if `hasBaseBranches` is true. Renovate sets it if `isMultiBaseBranch()` is true: more than one `baseBranchPatterns` entry, or one entry that starts with `/` (a regex).
4. If `prTitleStrict` is `false` and the branch is a group, Renovate looks for a version in the compiled `commitMessageExtra`. Without a version, it adds ` (major)`, ` (minor)` or ` (patch)`. ` (major)` needs `separateMajorMinor`. ` (minor)` and ` (patch)` need `separateMinorPatch`.
5. It compiles the title one more time and removes the credentials from URLs.

**Configuration file commits.** The commits on `onboardingBranch` and on the migration branch use `createConfigFileCommitMessage()`. This function uses the semantic form if `commitMessagePrefix` is empty and `semanticCommits` is `enabled`. With a prefix, the first letter of the subject becomes lower case. Without a prefix, it becomes upper case. The templates of `commitBody` and `commitTrailers` can read only `gitAuthor` in these commits.

**Presets.** These presets change the semantic settings:

| Preset | Content |
| --- | --- |
| `:semanticCommits` | `semanticCommits: enabled` |
| `:semanticCommitsDisabled` | `semanticCommits: disabled` |
| `:semanticCommitType(<type>)` | `semanticCommitType: <type>` |
| `:semanticCommitTypeAll(<type>)` | A package rule with `matchFileNames: ["**/*"]` and `semanticCommitType: <type>` |
| `:semanticCommitScope(<scope>)` | `semanticCommitScope: <scope>` |
| `:semanticCommitScopeDisabled` | `semanticCommitScope: null`. The prefix becomes `chore:` instead of `chore(deps):`. |
| `:semanticPrefixChore`, `:semanticPrefixFix` | Extends `:semanticCommitType(chore)` or `:semanticCommitType(fix)` |
| `:semanticPrefixFixDepsChoreOthers` | Type `chore` for all packages, and `fix` for production dependency types. `config:recommended` extends it (Section 3.10.4). |

`:semanticPrefixFixDepsChoreOthers` sets `fix` for these dependency types:

- `dependencies` and `require`, for all managers.
- With the `maven` datasource: `compile`, `provided`, `runtime`, `system`, `import`, `parent` and `parent-root`.
- `pep621` and `poetry`: `project.dependencies` and `project.optional-dependencies`. `poetry` also: `dependencies` and `extras`.
- `npm`: `optionalDependencies` and `peerDependencies`. `cargo`: `workspace.dependencies`. `pep723`: `project.dependencies`.
- `gomod`: `replace`. `cpanfile` and `gemspec`: `runtime`. `mix`: `prod`. `pipenv`: `packages`.
- `setup-cfg`: `extra` and `install`. `conan`: `requires`. `julia`: `deps`.

A last rule sets `chore` again for lock file updates (`matchJsonata: ["isLockfileUpdate = true"]`). The user page lists only the first two groups, and its Maven list does not have `parent-root`.

Sources: renovate/lib/util/git/semantic.ts:L8-L48, renovate/lib/util/git/index.ts:L761-L777, renovate/lib/workers/repository/updates/flatten.ts:L293-L298, renovate/lib/workers/repository/index.ts:L131-L133, renovate/lib/workers/repository/updates/generate.ts:L56-L182, L206-L227, L230, L436-L468, L609, renovate/lib/workers/repository/process/index.ts:L172-L175, L209-L218, renovate/lib/workers/repository/update/branch/index.ts:L538-L546, renovate/lib/workers/repository/model/commit-body.ts:L10-L43, renovate/lib/util/git/commit-trailers.ts:L5, L18-L51, renovate/lib/workers/repository/model/commit-message.ts:L20-L82, renovate/lib/workers/repository/model/commit-message-factory.ts:L15-L52, renovate/lib/workers/repository/model/commit-config-file.ts:L14-L77, renovate/lib/workers/repository/onboarding/branch/commit-message.ts:L6-L18, renovate/lib/workers/repository/config-migration/branch/commit-message.ts:L15-L33, renovate/lib/config/presets/internal/default.preset.ts:L524-L659, renovate/lib/config/presets/internal/config.preset.ts:L26-L47, renovate/docs/usage/semantic-commits.md, renovate/docs/usage/configuration-options.md (`semanticCommits`, `semanticCommitType`, `semanticCommitScope`).

## 2.27 Changelogs and release notes

Purpose: get the release notes of each update for the pull request body or the commit body.

Inputs: `sourceUrl`, `sourceDirectory`, `currentVersion`, `newVersion`, `releases` and `fetchChangeLogs` of each update. The host rules give the tokens.

Outputs: `logJSON` on each update, with `project`, `versions` and `hasReleaseNotes`, or `error: MissingGithubToken`.

**Stages.** `fetchChangeLogs` (default `pr`, also valid in `packageRules`) selects the stage:

| Value | Stage |
| --- | --- |
| `off` | No fetch. |
| `branch` | The branch worker fetches after the artifact update and before `postUpgradeTasks` (see 2.16, step 14.4). The `commitBody` template can then use the data. The documentation says that this value makes Renovate slower. |
| `pr` | `ensurePr()` fetches before it builds the body (see 2.20, step 6). |

`embedChangelogs()` takes only the updates with the value of the stage. It fetches for 10 updates in parallel. An update that already has `logJSON` gets no second fetch.

**Source URL.** The datasource gives `sourceUrl`. `addMetaData()` can change it with two data files of Renovate:

- `lib/data/source-urls.json` sets `sourceUrl` for a datasource and a package name in lower case.
- `lib/data/changelog-urls.json` sets `changelogUrl` in the same way.

An entry in these files replaces the datasource value. If `sourceUrl` is still empty, Renovate uses a GitHub `changelogUrl`, then a GitHub or GitLab `homepage`. The `changelogUrl` option only adds a `[changelog](<url>)` link to the package name and to the `References` column. It does not start a fetch.

**Content from the datasource.** Some datasources give `changelogContent`, for example `azure-pipelines-tasks`, `nextcloud`, `nuget` (v3) and `unity3d-packages`. Custom datasources can also give it. Renovate then uses this text as the notes of the new version. The URL is `changelogUrl`. There is no fetch.

**Platform of the source.** `getChangeLogJSON()` returns no result if `sourceUrl`, `currentVersion` or `newVersion` is absent, or if the two versions are equal. Then `detectPlatform(sourceUrl)` selects the source:

1. A host that ends with `.visualstudio.com` gives `azure`.
2. Known hosts give their platform:
   - `dev.azure.com`: `azure`.
   - `bitbucket.org` and `bitbucket.com`: `bitbucket`.
   - `codeberg.org` and `codefloe.com`: `forgejo`.
   - `gitea.com`: `gitea`. `github.com`: `github`. `gitlab.com`: `gitlab`.
3. For other hosts, Renovate looks for a platform name as part of the host name. `bitbucket` gives `bitbucket-server`. Then `forgejo`, `gitea`, `github` and `gitlab` give their own platform, in this order.
4. Else, the `hostType` of the host rule for the URL selects the platform.

Renovate has the six changelog sources of the table below. An unknown platform, or `azure`, gives no changelog and an `info` log. The `fetchChangeLogs` documentation lists only Bitbucket Cloud, Bitbucket Server, GitHub and GitLab.

| Source | Changelog file | Release list | Compare URL |
| --- | --- | --- | --- |
| `github` | yes | GraphQL releases query | `<base><repo>/compare/<prev>...<next>` |
| `gitlab` | yes | yes | `<base><repo>/compare/<prev>...<next>` |
| `gitea`, `forgejo` | yes | yes | `<base><repo>/compare/<prev>...<next>` |
| `bitbucket` | yes | no | `<base><repo>/branches/compare/<next>%0D<prev>` |
| `bitbucket-server` | yes | no | `<base>projects/<key>/repos/<slug>/compare/commits?sourceBranch=<next>&targetBranch=<prev>` |

**Checks of a source.** The GitHub source skips `https://github.com/DefinitelyTyped/DefinitelyTyped`. It looks for a `github` host rule token. For `github.com`, it uses the API URL. The host `github.com`, or a host that ends with `.github.com`, without a token gives these results:

- `githubTokenWarn=true` (default, global only): a warning, and `error: MissingGithubToken`. The pull request body then gets a note about the absent github.com credentials.
- `githubTokenWarn=false`: a `debug` log and no changelog.

Other GitHub hosts without a token always give a `debug` log and no changelog.

The repository path must have two segments. GitLab accepts two or more segments.

**Versions.** Renovate takes `releases` of the update. If the update has no `releases`, `getInRangeReleases()` gets them again from the datasource. This function keeps a release if all these conditions are true:

- The release is compatible with the current version, and it is not newer than the new version.
- The release is stable, or it is an unstable release with the same major, minor and patch numbers as the current or the new version.
- The release is equal to or newer than the current version.

If only one release remains, the function adds the nearest older release. Then Renovate removes versions that the versioning calls equal, for example `3.7.12` and `v3.7.12`. Fewer than two versions give no changelog.

For each version in the range from the current version (exclusive) to the new version (inclusive), newest first, Renovate makes one entry. It finds the Git tag of the version in these steps:

1. It gets all tags of the repository through the tags datasource of the platform.
2. If tags match `^(<packageName>|<depName>|release)[@_-]v?<version>`, it uses only these tags.
3. It removes that prefix and keeps the tags that the versioning calls equal to the version.
4. For several tags, it takes the tag with the most dots.

Without a tag, it uses `gitRef`. With two references, the entry gets a compare URL. The package cache keeps the entry 55 minutes (namespace `changelog-<platform>-release`).

**Notes of one version.** `addReleaseNotes()` tries these sources in this order:

1. The changelog file of the repository.
2. The release list of the platform.
3. The compare URL only.

The package cache keeps the result (namespace `changelog-<platform>-notes@v2`). The time depends on the release date:

| Age of the release | Cache time |
| --- | --- |
| Less than 7 days, or no valid date | 55 minutes |
| Less than 6 months | 1435 minutes |
| 6 months or more | 14495 minutes |

With `fetchChangeLogs=pr`, Renovate stops the fetch when the length of the fetched notes reaches `platform.maxBodyLength()`. The older versions then get only the compare URL.

**Changelog file.** The `changelog-filename-regex` package finds the file names. With `sourceDirectory`, each source looks in that directory. If that directory has no changelog file, only the GitHub source then looks at all files of the tree. Renovate prefers `.md`, `.markdown` and `.mkd`, then `.txt` and `.text`, then other files. The GitHub source reads the tree of the default branch. Renovate skips the file for `facebook/react-native` and `react/react-native`.

Renovate splits the file at headings, from level 1 to level 7. A level needs two or more sections. A section matches in one of two ways:

- A word of the heading contains the version.
- For monorepos: the heading contains a date `yyyy-mm-dd`, and a line of the body contains the package name and the version. Renovate ignores URLs and Markdown link definitions in this check.

**Release list.** Renovate looks for a release in this order:

1. A tag that ends with the version and matches `(^|/)(<names>)[@_/-]v?<version>`. The names are `packageName` and `depName`. For a name with a host, for example an OCI chart, the names also include the name without the host and its last path segment.
2. A tag equal to `<version>`, `v<version>`, `<gitRef>` or `v<gitRef>`.
3. A tag that gives the version through `extractVersion`.

**Clean-up.** Renovate changes CRLF to LF. It removes `semantic-release` anchors, compare headings and compare links. Outside code blocks, it changes `#` to `###`, `##` to `####`, and `###` and `####` to `#####`. Then it adds links to issues and commits. For notes from the release list, it does not add links if the base URL is `https://gitlab.com/`.

**Pull request body.** `ensurePr()` processes each update one time. For notes of a repository (not per dependency), it shows the notes of one repository and source directory only one time. It also removes a second update with the same `notesSourceUrl` and logs `Removing duplicate release notes`. The template gives:

- A `### Release Notes` heading.
- One `<details>` block for each update. The summary is `<repository>` or `<repository> (<depName>)`.
- For each version: a heading ``### [`v<version>`](<url>)``, with `: <name>` if the release has a name.
- A `[Compare Source](<url>)` line if a compare URL exists, then the body of the notes.

Then Renovate sanitizes the Markdown and changes emoji to short codes.

**Errors.** A changelog fetch never stops the update. On an error, Renovate returns no changelog. An `ExternalHostError` gives a `warn` log. Other errors give an `error` log. A code comment states that a logged error alone causes an exit code other than 0 (see 2.2).

**Causes of an absent changelog.** `changelogs.md` gives these causes:

1. The datasource does not give a source URL. For example, the registry does not have this data, or a self-hosted registry gives less metadata.
2. The package has no source URL, for example an npm package without `repository`, or an image without the necessary `LABEL` entry.
3. Renovate cannot get access to the source repository.
4. Renovate does not find the changelog file names or the release names.
5. The changelog heading does not contain the version. For a monorepo, no line of the body contains the package name and the version.

For private packages, Renovate must get access to the package and to the source repository, and the registry must return the source URL. Section 5.3 gives the github.com token for other platforms.

Sources: renovate/lib/workers/repository/changelog/index.ts:L6-L57, renovate/lib/workers/repository/update/pr/changelog/index.ts:L14-L70, renovate/lib/workers/repository/update/pr/changelog/api.ts:L1-L17, renovate/lib/workers/repository/update/pr/changelog/source.ts:L39-L400, renovate/lib/workers/repository/update/pr/changelog/releases.ts:L33-L107, renovate/lib/workers/repository/update/pr/changelog/release-notes.ts:L37-L598, renovate/lib/workers/repository/update/pr/changelog/common.ts:L37-L52, renovate/lib/workers/repository/update/pr/changelog/github/source.ts:L48-L200, renovate/lib/workers/repository/update/pr/changelog/gitlab/source.ts:L24-L77, renovate/lib/workers/repository/update/pr/changelog/gitea/source.ts:L32-L57, renovate/lib/workers/repository/update/pr/changelog/forgejo/source.ts, renovate/lib/workers/repository/update/pr/changelog/bitbucket/source.ts:L22-L68, renovate/lib/workers/repository/update/pr/changelog/bitbucket-server/source.ts:L43-L119, renovate/lib/workers/repository/update/pr/changelog/hbs-template.ts, renovate/lib/workers/repository/update/pr/body/changelogs.ts:L8-L29, renovate/lib/workers/repository/update/pr/body/index.ts:L20-L75, renovate/lib/workers/repository/update/pr/index.ts:L309-L400, renovate/lib/workers/repository/update/branch/index.ts:L461-L464, renovate/lib/util/common.ts:L22-L72, renovate/lib/constants/platforms.ts:L75-L165, renovate/lib/modules/datasource/metadata.ts:L132-L176, renovate/lib/modules/datasource/metadata-manual.ts, renovate/lib/workers/repository/process/lookup/index.ts:L670-L673, renovate/lib/modules/datasource/custom/schema.ts:L13-L14, renovate/lib/modules/datasource/azure-pipelines-tasks/index.ts, renovate/lib/modules/datasource/nextcloud/index.ts, renovate/lib/modules/datasource/nuget/v3.ts, renovate/lib/modules/datasource/unity3d-packages/index.ts, renovate/lib/config/options/index.ts:L954-L959, L2133-L2142, L3754-L3761, renovate/docs/usage/key-concepts/changelogs.md, renovate/docs/usage/configuration-options.md (`fetchChangeLogs`).

---

[Contents](README.md) | Previous: [Section 1](01-overview.md) | Next: [Section 3](03-configuration-model.md)
