# Appendix A. Option catalogue

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 10](10-coderpunch-environment.md) | Next: [Appendix B](appendix-b-modules.md)

## A.1 Scope and method

This appendix lists all configuration options of Renovate OSS. A script generated it from `renovate/lib/config/options/index.ts` at commit `317eb0752dd7`.
The script reads the file as text. It does not run Renovate code.

The counts are:

| Set | Count | How the script counted it |
| --- | --- | --- |
| Static options in the `options` array | 379 | Parsed array entries. A `grep` for `^    name: '` gives 380, but one entry (`minimumConfidence`) is inside a block comment. |
| Static options with `globalOnly: true` | 113 | Same set as the `not.anyOf` list of the published `renovate-schema.json` 45.3.2. |
| Static options for repository, inherited and preset configuration | 266 | Static options without `globalOnly`. |
| Manager options from `loadManagerOptions()` | 122 | 120 managers plus 2 custom managers (`jsonata`, `regex`). Each has a `defaultConfig`. |
| Total | 501 | 379 + 122. |

A check compared the parsed `default`, `type` and `description` of the 266 repository options with the published schema 45.3.2. There was no difference.
The schema does not contain the global-only options. For those options, the parsed source is the only input.

The columns are:

| Column | Meaning |
| --- | --- |
| L | Line of the option object in `lib/config/options/index.ts`. |
| Type | `type`, and `subType` for arrays. |
| Default | The `default` value, compact JSON, cut at 34 characters (`…`). A mark ¹ shows an implicit default. `getDefault()` gives it when `default` is absent: `true` for `boolean`, `[]` for `array`, `null` for other types. `getConfig()` applies it only to options that the top level allows (`lib/config/defaults.ts:L10-L33`). A dash (—) shows a nested option without an explicit default. |
| Where | The objects that allow the option. The table of location codes below gives the codes. |
| Stage | The `stage` field: `global`, `inherit`, `repository`, `package`, `branch` or `pr`. A dash shows no stage. |
| Env | The environment variable that `getEnvName()` gives. `none` means `env: false`. |
| CLI | `yes` if the CLI parser adds a flag. The flag is `--` and the name in kebab case. `no` means `cli: false`. |
| Merge | `yes` if `mergeable: true`. |
| Allowed | `allowedValues`. A long list shows its size and its source constant. |
| Flags | Short codes for other fields. The table of flag codes below gives the codes. |
| Description | The first sentence of the upstream `description`, word for word. The script changes double quotes inside it to single quotes. The script cuts long text (`…`). |

The location codes are:

| Code | Object |
| --- | --- |
| `T` | The top level of a configuration. |
| `P` | A `packageRules` entry. |
| `M` | A manager object, for example `npm`. |
| `U` | An update-type object, for example `major`. |
| `V` | The `vulnerabilityAlerts` object. |
| `G` | The `group` object. |
| `A` | Any object. |
| a name in code | A named parent from `parents`, for example `hostRules`. |
| `unscoped` | The option declares no `scopes` and no `parents`. The validator accepts it in any object. |

The flag codes are:

| Code | Field |
| --- | --- |
| `exp` | `experimental: true`. |
| `dep` | The option has a `deprecationMsg`. |
| `adv` | `advancedUse: true`. |
| `inh` | `inheritConfigSupport: true`. The inherited configuration can set the option. |
| `tpl` | `supportsTemplating: true`. |
| `pat` | `patternMatch: true`. The values are regex or glob patterns. |
| `str` | `allowString: true`. Renovate accepts a string and changes it to a one-item array. |
| `free` | `freeChoice: true`. The validator does not check the child keys. |
| `trust` | `requiresCheckAtTrustBoundary: true`. |
| `null` | `nullable: true`. |
| `neg` | `allowNegative: true`. |
| `re` | `format: regex`. |
| `plat:` | `supportedPlatforms`. |
| `mgr:` | `supportedManagers`. |
| `in:` | `parents` of a global-only option. |

NOTE: The env parser reads the variable of each option that has a derived name, also of a nested option. It sets the value at the top level of the global configuration (`lib/workers/global/config/parse/env.ts:L245-L331`). For an option that is valid only inside a parent object, the variable thus has no useful effect. (Inference.)

Sources: renovate/lib/config/options/index.ts, renovate/lib/config/options/env.ts:L6-L18, renovate/lib/workers/global/config/parse/cli.ts:L13-L22, renovate/lib/config/defaults.ts:L10-L33, renovate/lib/config/options/scopes.ts:L24-L56, renovate/lib/config/types.ts:L677-L874, https://docs.renovatebot.com/renovate-schema.json (version 45.3.2, accessed 2026-11-28).

## A.2 Global-only options

These 113 options have `globalOnly: true`. Only the global self-hosted configuration can set them. Options with the flag `inh` can also come from the inherited configuration (Section 3.5).

| Name | L | Type | Default | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `allowCustomCrateGitRegistries` | 1296 | boolean | `false` | — | `RENOVATE_ALLOW_CUSTOM_CRATE_GIT_REGISTRIES` | yes |  |  |  | "Set this to `true` to allow cloning custom Cargo `git` registries." |
| `allowCustomJuliaRegistries` | 1304 | boolean | `false` | — | `RENOVATE_ALLOW_CUSTOM_JULIA_REGISTRIES` | yes |  |  |  | "Set this to `true` to allow cloning Julia registries other than General." |
| `allowedCommands` | 212 | array<string> | `[]` | — | `RENOVATE_ALLOWED_COMMANDS` | yes |  |  | pat | "A list of regular expressions that decide which commands are allowed in post-upgrade tasks." |
| `allowedEnv` | 135 | array<string> | `[]` | — | `RENOVATE_ALLOWED_ENV` | yes | yes |  | pat | "List of allowed patterns for environment variable names in repository env config." |
| `allowedHeaders` | 97 | array<string> | `["X-*"]` | — | `RENOVATE_ALLOWED_HEADERS` | yes |  |  | pat | "List of allowed patterns for header names in repository hostRules config." |
| `allowedUnsafeExecutions` | 3787 | array<string> | `[]` | repository | `RENOVATE_ALLOWED_UNSAFE_EXECUTIONS` | yes |  | `bazelModDeps`, `goGenerate`, `gradleWrapper`, `mise`, `pixi` |  | "List of possibly unsafe executions which are permitted to run." |
| `allowInternal` | 3326 | boolean | — | repository | none | no |  |  | adv inh in:hostRules | "Whether requests to this host may reach internal addresses when `internalHostAccess=block`." |
| `allowPlugins` | 1272 | boolean | `false` | — | `RENOVATE_ALLOW_PLUGINS` | yes |  |  |  | "Set this to `true` if repositories are allowed to run install plugins." |
| `allowScripts` | 1280 | boolean | `false` | — | `RENOVATE_ALLOW_SCRIPTS` | yes |  |  |  | "Set this to `true` if repositories are allowed to run install scripts." |
| `allowShellExecutorForPostUpgradeCommands` | 1288 | boolean | `false` | — | `RENOVATE_ALLOW_SHELL_EXECUTOR_FOR_POST_UPGRADE_COMMANDS` | yes |  |  |  | "Whether to run commands for `postUpgradeTasks` inside a shell." |
| `autodiscover` | 1412 | boolean | `false` | global | `RENOVATE_AUTODISCOVER` | yes |  |  |  | "Autodiscover all repositories." |
| `autodiscoverFilter` | 1420 | array<string> | `null` | global | `RENOVATE_AUTODISCOVER_FILTER` | yes |  |  | pat str | "Filter the list of autodiscovered repositories." |
| `autodiscoverNamespaces` | 1431 | array<string> | `null` | global | `RENOVATE_AUTODISCOVER_NAMESPACES` | yes |  |  | plat:forgejo,gitea,gitlab | "Filter the list of autodiscovered repositories by namespaces." |
| `autodiscoverProjects` | 1442 | array<string> | `null` | global | `RENOVATE_AUTODISCOVER_PROJECTS` | yes |  |  | pat plat:bitbucket | "Filter the list of autodiscovered repositories by project names." |
| `autodiscoverRepoOrder` | 107 | string | `null` | — | `RENOVATE_AUTODISCOVER_REPO_ORDER` | yes |  | `asc`, `desc` | plat:forgejo,gitea,gitlab | "The order method for autodiscover server side repository search." |
| `autodiscoverRepoSort` | 117 | string | `null` | — | `RENOVATE_AUTODISCOVER_REPO_SORT` | yes |  | `alpha`, `created`, `created_at`, `updated`, … (7 values) | plat:forgejo,gitea,gitlab | "The sort method for autodiscover server side repository search." |
| `autodiscoverTopics` | 1454 | array<string> | `null` | global | `RENOVATE_AUTODISCOVER_TOPICS` | yes |  |  | plat:forgejo,gitea,github,gitlab | "Filter the list of autodiscovered repositories by topics." |
| `baseDir` | 747 | string | `null`¹ | global | `RENOVATE_BASE_DIR` | yes |  |  |  | "The base directory for Renovate to store local files, including repository files and cache." |
| `bbUseDevelopmentBranch` | 2693 | boolean | `false` | — | `RENOVATE_BB_USE_DEVELOPMENT_BRANCH` | yes |  |  | inh plat:bitbucket | "Use the repository's [development branch](https://support.atlassian.com/bitbucket-cloud/docs/branch-a-reposit…" |
| `binarySource` | 723 | string | `"install"` | — | `RENOVATE_BINARY_SOURCE` | yes |  | `global`, `docker`, `install`, `hermit` |  | "Controls how third-party tools like npm or Gradle are called: directly, via Docker sidecar containers, or via…" |
| `cacheDir` | 755 | string | `null`¹ | — | `RENOVATE_CACHE_DIR` | yes |  |  |  | "The directory where Renovate stores its cache." |
| `cacheHardTtlMinutes` | 3470 | integer | `10080` | repository | `RENOVATE_CACHE_HARD_TTL_MINUTES` | yes |  |  |  | "Maximum duration in minutes to keep datasource cache entries." |
| `cachePrivatePackages` | 4026 | boolean | `false` | — | `RENOVATE_CACHE_PRIVATE_PACKAGES` | yes |  |  |  | "Cache private packages in the datasource cache." |
| `cacheTtlOverride` | 3479 | object | `{}` | repository | `RENOVATE_CACHE_TTL_OVERRIDE` | yes |  |  | exp adv | "An object that contains cache namespace TTL override values." |
| `checkedBranches` | 3900 | array<string> | `[]` | — | `RENOVATE_CHECKED_BRANCHES` | yes |  |  | exp | "A list of branch names to mark for creation or rebasing as if it was selected in the Dependency Dashboard iss…" |
| `configFileNames` | 375 | array<string> | `null` | — | `RENOVATE_CONFIG_FILE_NAMES` | yes |  |  | inh | "List of filenames where repository config will be stored." |
| `configValidationError` | 4034 | boolean | `false` | — | `RENOVATE_CONFIG_VALIDATION_ERROR` | yes |  |  | inh | "If enabled, config validation errors will be reported as errors instead of warnings, and Renovate will exit w…" |
| `containerbaseDir` | 762 | string | `null`¹ | — | `RENOVATE_CONTAINERBASE_DIR` | yes |  |  |  | "The directory where Renovate stores its containerbase cache." |
| `customEnvVariables` | 769 | object | `{}` | — | `RENOVATE_CUSTOM_ENV_VARIABLES` | yes |  |  |  | "Custom environment variables for child processes and sidecar Docker containers." |
| `deleteAdditionalConfigFile` | 4003 | boolean | `false` | — | `RENOVATE_DELETE_ADDITIONAL_CONFIG_FILE` | yes |  |  |  | "If set to `true`, Renovate tries to delete the additional self-hosted config file after reading it." |
| `deleteConfigFile` | 3995 | boolean | `false` | — | `RENOVATE_DELETE_CONFIG_FILE` | yes |  |  |  | "If set to `true`, Renovate tries to delete the self-hosted config file after reading it." |
| `detectGlobalManagerConfig` | 146 | boolean | `false` | — | `RENOVATE_DETECT_GLOBAL_MANAGER_CONFIG` | yes |  |  |  | "If `true`, Renovate tries to detect global manager configuration from the file system." |
| `detectHostRulesFromEnv` | 154 | boolean | `false` | — | `RENOVATE_DETECT_HOST_RULES_FROM_ENV` | yes |  |  |  | "If `true`, Renovate tries to detect host rules from environment variables." |
| `dockerChildPrefix` | 805 | string | `"renovate_"` | — | `RENOVATE_DOCKER_CHILD_PREFIX` | yes |  |  | dep | "Change this value to add a prefix to the Renovate Docker sidecar container names and labels." |
| `dockerCliOptions` | 815 | string | `null`¹ | — | `RENOVATE_DOCKER_CLI_OPTIONS` | yes |  |  | dep | "Pass CLI flags to `docker run` command when `binarySource=docker`." |
| `dockerMaxPages` | 3987 | integer | `20` | — | `RENOVATE_DOCKER_MAX_PAGES` | yes |  |  |  | "By default, Renovate fetches up to 20 pages of Docker tags from registries." |
| `dockerSidecarImage` | 824 | string | `"ghcr.io/renovatebot/base-image:1…` | — | `RENOVATE_DOCKER_SIDECAR_IMAGE` | yes |  |  | dep | "Change this value to override the default Renovate sidecar image." |
| `dockerUser` | 834 | string | `"12021"` | — | `RENOVATE_DOCKER_USER` | yes |  |  | dep | "Set the `UID` and `GID` for Docker-based binaries if you use `binarySource=docker`." |
| `dryRun` | 706 | string | `null` | — | `RENOVATE_DRY_RUN` | yes |  | `extract`, `lookup`, `full` |  | "If enabled, perform a dry run by logging messages instead of creating/updating/deleting branches and PRs." |
| `encryptedWarning` | 969 | string | `null`¹ | — | `RENOVATE_ENCRYPTED_WARNING` | yes |  |  | adv | "Warning text to use if encrypted config is found." |
| `endpoint` | 1337 | string | `null` | — | `RENOVATE_ENDPOINT` | yes |  |  |  | "Custom endpoint to use." |
| `executionTimeout` | 1594 | integer | `15` | — | `RENOVATE_EXECUTION_TIMEOUT` | yes |  |  |  | "Default execution timeout in minutes for child processes Renovate creates." |
| `exitCodeForErrors` | 1602 | boolean | `false` | — | `RENOVATE_EXIT_CODE_FOR_ERRORS` | yes |  |  | exp | "Exit with an error-specific exit code when a repository run ends in a known error state." |
| `exposeAllEnv` | 1263 | boolean | `false` | — | `RENOVATE_EXPOSE_ALL_ENV` | yes |  |  | adv | "Set this to `true` to allow passing of all environment variables to package managers." |
| `force` | 670 | object | `null`¹ | package | `RENOVATE_FORCE` | no | yes |  |  | "Any configuration set in this object will force override existing settings." |
| `forceCli` | 680 | boolean | `true` | global | `RENOVATE_FORCE_CLI` | yes |  |  |  | "Decides if CLI configuration options are moved to the `force` config section." |
| `forkCreation` | 923 | boolean | `true` | repository | `RENOVATE_FORK_CREATION` | yes |  |  | exp plat:github | "Whether to create forks as needed at runtime when running in 'fork mode'." |
| `forkOrg` | 943 | string | `null`¹ | repository | `RENOVATE_FORK_ORG` | yes |  |  | exp plat:github | "The preferred organization to create or find forked repositories, when in fork mode." |
| `forkToken` | 934 | string | `null`¹ | repository | `RENOVATE_FORK_TOKEN` | yes |  |  | exp plat:github | "Set a personal access token here to enable 'fork mode'." |
| `githubTokenWarn` | 953 | boolean | `true` | — | `RENOVATE_GITHUB_TOKEN_WARN` | yes |  |  |  | "Display warnings about GitHub token not being set." |
| `gitNoVerify` | 3805 | array<string> | `["commit","push"]` | global | `RENOVATE_GIT_NO_VERIFY` | yes |  | `commit`, `push` | str | "Which Git commands will be run with the `--no-verify` option." |
| `gitPrivateKey` | 1510 | string | `null`¹ | global | `RENOVATE_GIT_PRIVATE_KEY` | no |  |  |  | "PGP key to use for signing Git commits." |
| `gitPrivateKeyPassphrase` | 1518 | string | `null`¹ | global | `RENOVATE_GIT_PRIVATE_KEY_PASSPHRASE` | no |  |  |  | "Passphrase for the `gitPrivateKey`" |
| `gitTimeout` | 1536 | integer | `0` | — | `RENOVATE_GIT_TIMEOUT` | yes |  |  |  | "Configure the timeout with a number of milliseconds to wait for a Git task." |
| `gitUrl` | 3825 | string | `"default"` | repository | `RENOVATE_GIT_URL` | yes |  | `default`, `ssh`, `endpoint` | plat:bitbucket-server,forgejo,gerrit,gitea,github,gitlab,scm-manager | "Overrides the default resolution for Git remote, e.g. to switch GitLab from HTTPS to SSH-based." |
| `globalExtends` | 565 | array<string> | `[]`¹ | — | `RENOVATE_GLOBAL_EXTENDS` | yes |  |  |  | "Configuration presets to use or extend for a self-hosted config." |
| `goEnvFromHostRules` | 960 | boolean | `false` | — | `RENOVATE_GO_ENV_FROM_HOST_RULES` | yes |  |  | exp | "Derive `GOPROXY`, `GONOPROXY` and `GONOSUMDB` from host rules when they are not set in the environment." |
| `httpCacheTtlDays` | 3968 | integer | `90` | repository | `RENOVATE_HTTP_CACHE_TTL_DAYS` | yes |  |  |  | "Maximum duration in days to keep HTTP cache entries." |
| `ignorePrAuthor` | 3779 | boolean | `false` | — | `RENOVATE_IGNORE_PR_AUTHOR` | yes |  |  |  | "Set to `true` to fetch the entire list of PRs instead of only those authored by the Renovate user." |
| `includeMirrors` | 914 | boolean | `false` | — | `RENOVATE_INCLUDE_MIRRORS` | yes |  |  | plat:gitlab | "Whether to process repositories that are mirrors." |
| `inheritConfig` | 976 | boolean | `false` | — | `RENOVATE_INHERIT_CONFIG` | yes |  |  |  | "If `true`, Renovate will inherit configuration from the `inheritConfigFileName` file in `inheritConfigRepoNam…" |
| `inheritConfigFileName` | 993 | string | `"org-inherited-config.json"` | — | `RENOVATE_INHERIT_CONFIG_FILE_NAME` | yes |  |  |  | "Renovate will look for this config file name in the `inheritConfigRepoName`." |
| `inheritConfigRepoName` | 984 | string | `"{{parentOrg}}/renovate-config"` | — | `RENOVATE_INHERIT_CONFIG_REPO_NAME` | yes |  |  | tpl | "Renovate will look in this repo for the `inheritConfigFileName`." |
| `inheritConfigStrict` | 1001 | boolean | `false` | — | `RENOVATE_INHERIT_CONFIG_STRICT` | yes |  |  |  | "If `true`, any `inheritedConfig` fetch error will result in an aborted run." |
| `inheritConfigTrusted` | 1009 | boolean | `false` | — | `RENOVATE_INHERIT_CONFIG_TRUSTED` | yes |  |  | exp adv | "If `true`, `hostRules` in inherited config may grant access to internal hosts." |
| `internalHostAccess` | 183 | string | `"warn"` | — | `RENOVATE_INTERNAL_HOST_ACCESS` | yes |  | `allow`, `warn`, `block` | exp adv | "Whether Renovate may make HTTP requests to internal hosts, such as loopback, private-range and link-local add…" |
| `logContext` | 863 | string | `null` | global | `RENOVATE_LOG_CONTEXT` | yes |  |  |  | "Add a global or per-repo log context to each log entry." |
| `mergeConfidenceDatasources` | 172 | array<string> | `["go","maven","npm","nuget","pack…` | global | `RENOVATE_MERGE_CONFIDENCE_DATASOURCES` | yes |  | 7 values (`supportedDatasources`) |  | "If set, Renovate will query the merge-confidence JSON API only for datasources that are part of this list." |
| `mergeConfidenceEndpoint` | 162 | string | `"https://developer.mend.io/"` | global | `RENOVATE_MERGE_CONFIDENCE_ENDPOINT` | yes |  |  | adv | "If set, Renovate will query this API for Merge Confidence data." |
| `migratePresets` | 539 | object | `{}` | — | `RENOVATE_MIGRATE_PRESETS` | yes |  |  |  | "Define presets here which have been removed or renamed and should be migrated automatically." |
| `onboarding` | 872 | boolean | `true`¹ | repository | `RENOVATE_ONBOARDING` | yes |  |  | inh | "Require a Configuration PR first." |
| `onboardingAutoCloseAge` | 355 | integer | `null` | — | `RENOVATE_ONBOARDING_AUTO_CLOSE_AGE` | no |  |  | inh | "Maximum number of days after which Renovate will stop trying to onboard the repository, and will close any ex…" |
| `onboardingBranch` | 345 | string | `"renovate/configure"` | — | `RENOVATE_ONBOARDING_BRANCH` | no |  |  | inh | "Change this value to override the default onboarding branch name." |
| `onboardingCommitMessage` | 365 | string | `null` | — | `RENOVATE_ONBOARDING_COMMIT_MESSAGE` | no |  |  | inh | "Change this value to override the default onboarding commit message." |
| `onboardingConfig` | 880 | object | `{"$schema":"https://docs.renovate…` | repository | `RENOVATE_ONBOARDING_CONFIG` | yes | yes |  | inh | "Configuration to use for onboarding PRs." |
| `onboardingConfigFileName` | 384 | string | `"renovate.json"` | — | `RENOVATE_ONBOARDING_CONFIG_FILE_NAME` | no |  |  | inh | "Change this value to override the default onboarding config file name." |
| `onboardingNoDeps` | 394 | string | `"auto"` | — | `RENOVATE_ONBOARDING_NO_DEPS` | yes |  | `auto`, `enabled`, `disabled` | inh | "Onboard the repository even if no dependencies are found." |
| `onboardingPrTitle` | 403 | string | `"Configure Renovate"` | — | `RENOVATE_ONBOARDING_PR_TITLE` | no |  |  | inh | "Change this value to override the default onboarding PR title." |
| `onboardingRebaseCheckbox` | 893 | boolean | `false` | — | `RENOVATE_ONBOARDING_REBASE_CHECKBOX` | yes |  |  | exp plat:forgejo,gitea,github,gitlab | "Set to enable rebase/retry markdown checkbox for onboarding PRs." |
| `optimizeForDisabled` | 1030 | boolean | `false` | repository | `RENOVATE_OPTIMIZE_FOR_DISABLED` | yes |  |  |  | "Set to `true` to perform a check for disabled config prior to cloning." |
| `password` | 1364 | string | `null`¹ | repository | `RENOVATE_PASSWORD` | yes |  |  | plat:azure,bitbucket,bitbucket-server | "Password for authentication." |
| `persistRepoData` | 1255 | boolean | `false` | — | `RENOVATE_PERSIST_REPO_DATA` | yes |  |  |  | "If set to `true`: keep repository data between runs instead of deleting the data." |
| `platform` | 1329 | string | `"github"` | — | `RENOVATE_PLATFORM` | yes |  | 11 values (`PLATFORM_HOST_TYPES`) |  | "Platform type of repository." |
| `prCacheSyncMaxPages` | 3976 | integer | `100` | — | `RENOVATE_PR_CACHE_SYNC_MAX_PAGES` | yes |  |  | exp plat:github | "Maximum number of pages to fetch when syncing the pull request cache." |
| `prCommitsPerRunLimit` | 1464 | integer | `0` | global | `RENOVATE_PR_COMMITS_PER_RUN_LIMIT` | yes |  |  |  | "Set the maximum number of commits per Renovate run." |
| `presetCachePersistence` | 558 | boolean | `false` | — | `RENOVATE_PRESET_CACHE_PERSISTENCE` | yes |  |  |  | "Cache resolved presets in package cache." |
| `privateKey` | 1173 | string | `null`¹ | repository | `RENOVATE_PRIVATE_KEY` | yes |  |  |  | "Server-side private key." |
| `privateKeyOld` | 1181 | string | `null`¹ | repository | `RENOVATE_PRIVATE_KEY_OLD` | yes |  |  |  | "Secondary or old private key to try." |
| `privateKeyPath` | 1189 | string | `null`¹ | repository | `RENOVATE_PRIVATE_KEY_PATH` | yes |  |  |  | "Path to the Server-side private key." |
| `privateKeyPathOld` | 1196 | string | `null`¹ | repository | `RENOVATE_PRIVATE_KEY_PATH_OLD` | yes |  |  |  | "Path to the Server-side old private key." |
| `processEnv` | 2576 | object | `{}` | global | `RENOVATE_PROCESS_ENV` | yes |  |  |  | "Environment variables to be used in global config only." |
| `productLinks` | 425 | object | `{"documentation":"https://docs.re…` | — | `RENOVATE_PRODUCT_LINKS` | yes | yes |  |  | "Links which are used in PRs, issues and comments." |
| `rebaseAllOpenBranches` | 3911 | boolean | `false` | — | `RENOVATE_REBASE_ALL_OPEN_BRANCHES` | yes |  |  | exp | "Rebase all open branches at once, as if the rebase-all-open-PRs checkbox was selected in the Dependency Dashb…" |
| `redisPrefix` | 740 | string | `null`¹ | global | `RENOVATE_REDIS_PREFIX` | yes |  |  |  | "Key prefix for redis cache entries." |
| `redisUrl` | 732 | string | `null`¹ | global | `RENOVATE_REDIS_URL` | yes |  |  |  | "If set, this Redis URL will be used for caching instead of the file system." |
| `reportFormatting` | 660 | boolean | `false` | — | `RENOVATE_REPORT_FORMATTING` | no |  |  | exp | "If set to `true`, Renovate will format the report JSON with Prettier before writing." |
| `reportPath` | 651 | string | `null` | — | `RENOVATE_REPORT_PATH` | yes |  |  | exp | "Path to where the file should be written." |
| `reportType` | 642 | string | `null` | — | `RENOVATE_REPORT_TYPE` | yes |  | `logging`, `file`, `s3` | exp | "Set how, or if, reports should be generated." |
| `repositories` | 1473 | array<string> | `[]`¹ | global | `RENOVATE_REPOSITORIES` | no |  |  |  | "List of Repositories, or an object that contains a `repository`, and any Global or Repo config to target that…" |
| `repositoryCache` | 615 | string | `"disabled"` | repository | `RENOVATE_REPOSITORY_CACHE` | yes |  | `disabled`, `enabled`, `reset` |  | "This option decides if Renovate uses a JSON cache to speed up extractions." |
| `repositoryCacheForceLocal` | 634 | boolean | `false` | — | `RENOVATE_REPOSITORY_CACHE_FORCE_LOCAL` | yes |  |  |  | "If set to `true`, Renovate will persist repository cache locally after uploading to S3." |
| `repositoryCacheType` | 625 | string | `"local"` | repository | `RENOVATE_REPOSITORY_CACHE_TYPE` | yes |  |  |  | "Set the type of renovate repository cache if `repositoryCache` is enabled." |
| `requireConfig` | 1019 | string | `"required"` | repository | `RENOVATE_REQUIRE_CONFIG` | yes |  | `required`, `optional`, `ignored` | inh | "Controls Renovate's behavior regarding repository config files such as `renovate.json`." |
| `s3Endpoint` | 4011 | string | `null`¹ | — | `RENOVATE_S3_ENDPOINT` | yes |  |  |  | "If set, Renovate will use this string as the `endpoint` when creating the AWS S3 client instance." |
| `s3PathStyle` | 4018 | boolean | `false` | — | `RENOVATE_S3_PATH_STYLE` | yes |  |  |  | "If set, Renovate will enable `forcePathStyle` when creating the AWS S3 client instance." |
| `secrets` | 441 | object | `{}` | — | `RENOVATE_SECRETS` | yes | yes |  |  | "Object which holds secret name/value pairs." |
| `token` | 1344 | string | `null`¹ | repository | `RENOVATE_TOKEN` | yes |  |  |  | "Repository Auth Token." |
| `unicodeEmoji` | 3587 | boolean | `true` | — | `RENOVATE_UNICODE_EMOJI` | yes |  |  |  | "Enable or disable Unicode emoji." |
| `useCloudMetadataServices` | 194 | boolean | `true` | — | `RENOVATE_USE_CLOUD_METADATA_SERVICES` | no |  |  |  | "If `false`, Renovate does not try to access cloud metadata services." |
| `userAgent` | 203 | string | `"Renovate/{{renovateVersion}} (ht…` | — | `RENOVATE_USER_AGENT` | yes |  |  | tpl | "Sets the `user-agent` header to be sent with HTTP requests." |
| `username` | 1351 | string | `null`¹ | repository | `RENOVATE_USERNAME` | yes |  |  | plat:azure,bitbucket,bitbucket-server,scm-manager | "Username for authentication." |
| `variables` | 452 | object | `{}` | — | `RENOVATE_VARIABLES` | yes | yes |  |  | "Object which holds variable name/value pairs." |
| `writeDiscoveredRepos` | 3844 | string | `null`¹ | — | `RENOVATE_WRITE_DISCOVERED_REPOS` | yes |  |  |  | "Writes discovered repositories to a JSON file and then exit." |

Sources: renovate/lib/config/options/index.ts, renovate/lib/config/options/env.ts:L6-L18.

## A.3 Repository options

These 266 options do not have `globalOnly`. Repository configuration, inherited configuration, presets and the global configuration can set them. The tables group the options by the objects that allow them. The group comes from `scopes` and `parents`. Inside each group, the order is alphabetical.

### A.3.1 Valid in any object (`scopes: ["any"]`) (5)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `description` | 573 | array<string> | `[]`¹ | A | repository | none | no | yes |  | str | "Plain text description for a config or preset." |
| `encrypted` | 1203 | object | `null` | A | repository | `RENOVATE_ENCRYPTED` | yes |  |  |  | "An object containing configuration encrypted with project key." |
| `extends` | 506 | array<string> | `[]`¹ | A | package | `RENOVATE_EXTENDS` | no |  |  | str | "Configuration presets to use or extend." |
| `ignorePresets` | 528 | array<string> | `[]`¹ | A | package | `RENOVATE_IGNORE_PRESETS` | no |  |  | str | "A list of presets to ignore, including any that are nested inside an `extends` array." |
| `overrideDescription` | 585 | array<string> | `[]`¹ | A | repository | none | no |  |  | str | "Description which replaces the descriptions of any presets which this config extends." |

### A.3.2 Top level only (22)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `azureWorkItemType` | 1720 | string | `"Issue"` | T | — | `RENOVATE_AZURE_WORK_ITEM_TYPE` | yes |  |  | plat:azure | "The work item type Renovate uses for its issues (e.g. the Dependency Dashboard) on Azure DevOps." |
| `baseBranchPatterns` | 1483 | array<string> | `[]`¹ | T | package | `RENOVATE_BASE_BRANCH_PATTERNS` | yes |  |  | pat | "List of one or more custom base branches defined as exact strings and/or via regex expressions." |
| `cloneSubmodules` | 3762 | boolean | `false` | T | — | `RENOVATE_CLONE_SUBMODULES` | yes |  |  |  | "Set to `true` to initialize submodules during repository clone." |
| `cloneSubmodulesFilter` | 3770 | array<string> | `["*"]` | T | — | `RENOVATE_CLONE_SUBMODULES_FILTER` | yes |  |  |  | "List of submodules names or patterns to clone when cloneSubmodules=true." |
| `confidential` | 3165 | boolean | `false` | T | — | `RENOVATE_CONFIDENTIAL` | yes |  |  | plat:gitlab | "If enabled, issues created by Renovate are set as confidential." |
| `configMigration` | 413 | boolean | `false` | T | repository | `RENOVATE_CONFIG_MIGRATION` | yes |  |  | exp | "Enable this to get config migration PRs when needed." |
| `configWarningReuseIssue` | 1163 | boolean | `false` | T | — | `RENOVATE_CONFIG_WARNING_REUSE_ISSUE` | yes |  |  |  | "Set this to `true` to make Renovate reuse/reopen an existing closed Config Warning issue, instead of opening…" |
| `customManagers` | 3601 | array<object> | `[]` | T | package | `RENOVATE_CUSTOM_MANAGERS` | yes | yes |  |  | "Custom managers using regex matching." |
| `dependencyDashboard` | 1040 | object | `{"enabled":false,"autoclose":fals…` | T | — | `RENOVATE_DEPENDENCY_DASHBOARD` | yes | yes |  |  | "Configuration for the 'Dependency Dashboard' issue." |
| `enabledManagers` | 1544 | array<string> | `[]`¹ | T | repository | `RENOVATE_ENABLED_MANAGERS` | yes |  | 124 values (`AllManagersListLiteral + CustomManagersListLiteral + custom.<customType>`) |  | "A list of package managers to enable." |
| `env` | 780 | object | `{}` | T | — | `RENOVATE_ENV` | yes |  |  | trust | "Environment variables that Renovate uses when executing package manager commands." |
| `forkProcessing` | 904 | string | `"auto"` | T | repository | `RENOVATE_FORK_PROCESSING` | yes |  | `auto`, `enabled`, `disabled` |  | "Whether to process forked repositories." |
| `gitAuthor` | 1502 | string | `null`¹ | T | — | `RENOVATE_GIT_AUTHOR` | yes |  |  | tpl | "Author to use for Git commits." |
| `gitIgnoredAuthors` | 1526 | array<string> | `[]`¹ | T | repository | `RENOVATE_GIT_IGNORED_AUTHORS` | yes |  |  | pat | "Git author emails ignored by Renovate." |
| `hostRules` | 3265 | array<object> | `[]`¹ | T | repository | `RENOVATE_HOST_RULES` | yes | yes |  | trust | "Host rules/configuration including credentials." |
| `logLevelRemap` | 3932 | array<object> | `[]`¹ | T | repository | none | no | yes |  |  | "Remap log levels to different levels." |
| `npmToken` | 1389 | string | `null`¹ | T | branch | `RENOVATE_NPM_TOKEN` | yes |  |  |  | "npm token used to authenticate with the default registry." |
| `osvVulnerabilityAlerts` | 2800 | boolean | `false` | T | — | `RENOVATE_OSV_VULNERABILITY_ALERTS` | yes |  |  | exp | "Use vulnerability alerts from `osv.dev`." |
| `printConfig` | 715 | boolean | `false` | T | — | `RENOVATE_PRINT_CONFIG` | yes |  |  |  | "If enabled, Renovate logs the fully resolved config for each repository, plus the fully resolved presets." |
| `pruneStaleBranches` | 3580 | boolean | `true` | T | — | `RENOVATE_PRUNE_STALE_BRANCHES` | yes |  |  |  | "Set to `false` to disable pruning stale branches." |
| `useBaseBranchConfig` | 1493 | string | `"none"` | T | — | `RENOVATE_USE_BASE_BRANCH_CONFIG` | yes |  | `merge`, `merge-if-present`, `none` |  | "Whether to read configuration from base branches instead of only the default branch." |
| `vulnerabilityAlerts` | 2768 | object | `{"groupName":null,"schedule":[],"…` | T | — | none | no | yes |  | plat:github | "Config to apply when a PR is needed due to a vulnerability in the existing package version." |

### A.3.3 Per-update options (`sharedScopes` or a superset) (104)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `additionalBranchPrefix` | 2828 | string | `""` | T P M U V G | — | `RENOVATE_ADDITIONAL_BRANCH_PREFIX` | no |  |  | tpl | "Additional string value to be appended to `branchPrefix`." |
| `additionalReviewers` | 3181 | array<string> | `[]`¹ | T P M U V G | — | `RENOVATE_ADDITIONAL_REVIEWERS` | yes | yes |  |  | "Additional reviewers for Pull Requests (in contrast to `reviewers`, this option adds to the existing reviewer…" |
| `addLabels` | 3075 | array<string> | `[]`¹ | T P M U V G | — | `RENOVATE_ADD_LABELS` | yes | yes |  | tpl | "Labels to add to Pull Request." |
| `assignAutomerge` | 3116 | boolean | `false` | T P M U V G | — | `RENOVATE_ASSIGN_AUTOMERGE` | yes |  |  |  | "Assign reviewers and assignees even if the PR is to be automerged." |
| `assignees` | 3084 | array<string> | `[]`¹ | T P M U V G | — | `RENOVATE_ASSIGNEES` | yes |  |  |  | "Assignees for Pull Request (either username or email address depending on the platform)." |
| `assigneesFromCodeOwners` | 3092 | boolean | `false` | T P M U V G | — | `RENOVATE_ASSIGNEES_FROM_CODE_OWNERS` | yes |  |  |  | "Determine assignees based on configured code owners and changes in PR." |
| `assigneesSampleSize` | 3109 | integer | `null` | T P M U V G | — | `RENOVATE_ASSIGNEES_SAMPLE_SIZE` | yes |  |  |  | "Take a random sample of given size from `assignees`." |
| `autoApprove` | 1729 | boolean | `false` | T P M U V G | — | `RENOVATE_AUTO_APPROVE` | yes |  |  | plat:azure,gerrit,gitlab | "Set to `true` to automatically approve PRs." |
| `automerge` | 2703 | boolean | `false` | T P M U V G | — | `RENOVATE_AUTOMERGE` | yes |  |  |  | "Whether to automerge branches/PRs automatically, without human intervention." |
| `automergeComment` | 2736 | string | `"automergeComment"` | T P M U V G | — | `RENOVATE_AUTOMERGE_COMMENT` | yes |  |  |  | "PR comment to add to trigger automerge." |
| `automergeLabel` | 2744 | string | `"automerge"` | T P M U V G | — | `RENOVATE_AUTOMERGE_LABEL` | yes |  |  |  | "Label to add to the PR to trigger automerge." |
| `automergeSchedule` | 1234 | array<string> | `["at any time"]` | T P M U V G | — | none | yes |  |  | str | "Limit automerge to these times of day or week." |
| `automergeStrategy` | 2719 | string | `"auto"` | T P M U V G | — | `RENOVATE_AUTOMERGE_STRATEGY` | yes |  | `auto`, `fast-forward`, `merge-commit`, `rebase`, `rebase-merge`, `squash` | plat:azure,bitbucket,forgejo,gitea,github | "The merge strategy to use when automerging PRs." |
| `automergeType` | 2711 | string | `"pr"` | T P M U V G | — | `RENOVATE_AUTOMERGE_TYPE` | yes |  | `branch`, `pr`, `pr-comment`, `label` |  | "How to automerge, if enabled." |
| `autoReplaceGlobalMatch` | 1984 | boolean | `true` | T P M U V G | — | `RENOVATE_AUTO_REPLACE_GLOBAL_MATCH` | yes |  |  |  | "Control whether replacement regular expressions are global matches or only the first match." |
| `azureWorkItemId` | 1711 | integer | `0` | T P M U V G | — | `RENOVATE_AZURE_WORK_ITEM_ID` | yes |  |  | plat:azure | "The id of an existing work item on Azure Boards to link to each PR." |
| `bbAutoResolvePrTasks` | 2676 | boolean | `false` | T P M U V G | — | `RENOVATE_BB_AUTO_RESOLVE_PR_TASKS` | yes |  |  | plat:bitbucket | "The PR tasks will be automatically completed after the PR is raised." |
| `bbUseDefaultReviewers` | 2685 | boolean | `true` | T P M U V G | — | `RENOVATE_BB_USE_DEFAULT_REVIEWERS` | yes |  |  | plat:bitbucket,bitbucket-server | "Use the default reviewers (Bitbucket only)." |
| `branchConcurrentLimit` | 2625 | integer | `null` | T P M U V G | — | `RENOVATE_BRANCH_CONCURRENT_LIMIT` | yes |  |  |  | "Limit to a maximum of x concurrent branches." |
| `branchName` | 2817 | string | `"{{{branchPrefix}}}{{{additionalB…` | T P M U V G | — | `RENOVATE_BRANCH_NAME` | no |  |  | dep tpl | "Branch name template." |
| `branchNameStrict` | 3893 | boolean | `false` | T P M U V G | — | `RENOVATE_BRANCH_NAME_STRICT` | yes |  |  |  | "Whether to be strict about the use of special characters within the branch name." |
| `branchPrefix` | 2249 | string | `"renovate/"` | T P M U V G | branch | `RENOVATE_BRANCH_PREFIX` | yes |  |  | tpl | "Prefix to use for all branch names." |
| `branchPrefixOld` | 2258 | string | `"renovate/"` | T P M U V G | branch | `RENOVATE_BRANCH_PREFIX_OLD` | yes |  |  |  | "Old branchPrefix value to check for existing PRs." |
| `branchTopic` | 2837 | string | `"{{{depNameSanitized}}}-{{{newMaj…` | T P M U V G | — | `RENOVATE_BRANCH_TOPIC` | no |  |  | tpl | "Branch topic." |
| `bumpVersion` | 2266 | string | `null`¹ | T P M U V G | — | `RENOVATE_BUMP_VERSION` | yes |  | `major`, `minor`, `patch`, `prerelease` | mgr:5 managers | "Bump the version in the package file being updated." |
| `bumpVersions` | 222 | array<object> | `[]` | T P M U V G | — | none | no |  |  | exp | "A list of bumpVersion config options to bump generic version numbers." |
| `commitBody` | 2859 | string | `null`¹ | T P M U V G | — | `RENOVATE_COMMIT_BODY` | no |  |  | tpl | "Commit message body template." |
| `commitBodyTable` | 2868 | boolean | `false` | T P M U V G | — | `RENOVATE_COMMIT_BODY_TABLE` | yes |  |  |  | "If enabled, append a table in the commit message body describing all updates in the commit." |
| `commitHourlyLimit` | 2602 | integer | `0` | T P M U V G | — | `RENOVATE_COMMIT_HOURLY_LIMIT` | yes |  |  |  | "Rate limit commits to maximum x per hour." |
| `commitMessage` | 2847 | string | `"{{{commitMessagePrefix}}} {{{com…` | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE` | no |  |  | dep tpl | "Message to use for commit messages and pull request titles." |
| `commitMessageAction` | 2898 | string | `"Update"` | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_ACTION` | no |  |  | adv tpl | "Action verb to use in commit messages and PR titles." |
| `commitMessageExtra` | 2919 | string | `"to {{#if isPinDigest}}{{{newDige…` | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_EXTRA` | no |  |  | adv tpl | "Extra description used after the commit message topic - typically the version." |
| `commitMessageLowerCase` | 2416 | string | `"auto"` | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_LOWER_CASE` | yes |  | `auto`, `never` |  | "Lowercase PR- and commit titles." |
| `commitMessagePrefix` | 2888 | string | `null`¹ | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_PREFIX` | no |  |  | adv tpl | "Prefix to add to start of commit messages and PR titles." |
| `commitMessageSuffix` | 2931 | string | `null`¹ | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_SUFFIX` | no |  |  | adv tpl | "Suffix to add to end of commit messages and PR titles." |
| `commitMessageTopic` | 2908 | string | `"dependency {{depName}}"` | T P M U V G | — | `RENOVATE_COMMIT_MESSAGE_TOPIC` | no |  |  | adv tpl | "The upgrade topic/noun used in commit messages and PR titles." |
| `commitTrailers` | 2876 | array<string> | `null` | T P M U V G | — | `RENOVATE_COMMIT_TRAILERS` | no | yes |  | tpl | "Structured git trailers (`Key: value` lines) to add in the final block of the commit message." |
| `composerIgnorePlatformReqs` | 844 | array<string> | `[]` | T P M U V G | — | `RENOVATE_COMPOSER_IGNORE_PLATFORM_REQS` | yes |  |  |  | "Configure use of `--ignore-platform-reqs` or `--ignore-platform-req` for the Composer package manager." |
| `constraints` | 3238 | object | `{"ghActionsLock":"v0.5.1"}` | T P M U V G | — | `RENOVATE_CONSTRAINTS` | no | yes |  | free mgr:9 managers | "Configuration object to define language or manager version constraints." |
| `dependencyDashboardApproval` | 1145 | boolean | `false` | T P M U V G | — | `RENOVATE_DEPENDENCY_DASHBOARD_APPROVAL` | yes |  |  |  | "Controls if updates need manual approval from the Dependency Dashboard issue before PRs are created." |
| `dependencyDashboardCategory` | 1153 | string | `null` | T P M U V G | — | none | no |  |  |  | "The category to group branches on the Dependency Dashboard issue." |
| `draftPR` | 689 | boolean | `false` | T P M U V G | — | `RENOVATE_DRAFT_P_R` | yes |  |  | plat:azure,bitbucket,forgejo,gitea,github,gitlab,scm-manager | "If set to `true` then Renovate creates draft PRs, instead of normal status PRs." |
| `excludeCommitPaths` | 1583 | array<string> | `[]` | T P M U V G | — | `RENOVATE_EXCLUDE_COMMIT_PATHS` | yes |  |  | adv pat | "A file matching any of these glob patterns will not be committed, even if the file has been updated." |
| `expandCodeOwnersGroups` | 3100 | boolean | `false` | T P M U V G | — | `RENOVATE_EXPAND_CODE_OWNERS_GROUPS` | yes |  |  | plat:gitlab | "Expand the configured code owner groups into a full list of group members." |
| `filterUnavailableUsers` | 3148 | boolean | `false` | T P M U V G | — | `RENOVATE_FILTER_UNAVAILABLE_USERS` | yes |  |  | plat:gitlab | "Filter reviewers and assignees based on their availability." |
| `forkModeDisallowMaintainerEdits` | 3156 | boolean | `false` | T P M U V G | — | `RENOVATE_FORK_MODE_DISALLOW_MAINTAINER_EDITS` | yes |  |  | plat:github | "Disallow maintainers to push to Renovate pull requests when running in fork mode." |
| `gitLabIgnoreApprovals` | 3594 | boolean | `false` | T P M U V G | — | `RENOVATE_GIT_LAB_IGNORE_APPROVALS` | yes |  |  |  | "Ignore approval rules for MRs created by Renovate, which is useful for automerge." |
| `goGetDirs` | 853 | array<string> | `["./..."]` | T P M U V G | — | `RENOVATE_GO_GET_DIRS` | yes |  |  | mgr:gomod | "Directory pattern to run `go get` on." |
| `group` | 3040 | object | `{"branchTopic":"{{{groupSlug}}}",…` | T P M U V G | — | none | no | yes |  | adv | "Config if `groupName` is enabled." |
| `groupName` | 3021 | string | `null` | T P M U V G | — | `RENOVATE_GROUP_NAME` | yes |  |  | tpl | "Human understandable name for the dependency group." |
| `groupSingleUpdates` | 3054 | boolean | `false` | T P M U V G | — | none | no |  |  |  | "Apply group settings even when the group contains only one update." |
| `groupSlug` | 3029 | string | `null` | T P M U V G | — | none | no |  |  | tpl | "Slug to use for group (e.g. in branch name)." |
| `hashedBranchLength` | 3011 | integer | `null` | T P M U V G | — | `RENOVATE_HASHED_BRANCH_LENGTH` | no |  |  |  | "If enabled, branch names will use a hashing function to ensure each branch has that length." |
| `ignorePlugins` | 1312 | boolean | `false` | T P M U V G | — | `RENOVATE_IGNORE_PLUGINS` | yes |  |  |  | "Set this to `true` if `allowPlugins=true` but you wish to skip running plugins when updating lock files." |
| `ignoreReviewers` | 3124 | array<string> | `[]`¹ | T P M U V G | — | `RENOVATE_IGNORE_REVIEWERS` | yes |  |  |  | "Reviewers to be ignored in PR reviewers presence (either username or email address depending on the platform)." |
| `ignoreScripts` | 1320 | boolean | `true` | T P M U V G | — | `RENOVATE_IGNORE_SCRIPTS` | yes |  |  | mgr:4 managers | "Set this to `false` if `allowScripts=true` and you wish to run scripts when updating lock files." |
| `ignoreTests` | 2752 | boolean | `false` | T P M U V G | — | `RENOVATE_IGNORE_TESTS` | yes |  |  |  | "Set to `true` to enable automerging without tests." |
| `internalChecksAsSuccess` | 2549 | boolean | `false` | T P M U V G | — | `RENOVATE_INTERNAL_CHECKS_AS_SUCCESS` | yes |  |  |  | "Whether to consider passing internal checks such as `minimumReleaseAge` when determining branch status." |
| `keepUpdatedLabel` | 2425 | string | `null`¹ | T P M U V G | — | `RENOVATE_KEEP_UPDATED_LABEL` | yes |  |  | plat:azure,forgejo,gerrit,gitea,github,gitlab | "If set, users can add this label to PRs to request they be kept updated with the base branch." |
| `labels` | 3065 | array<string> | `[]`¹ | T P M U V G `dependencyDashboard` | — | `RENOVATE_LABELS` | yes |  |  | tpl | "Labels to set in Pull Request, or on the Dependency Dashboard issue when used in `dependencyDashboard`." |
| `milestone` | 3960 | integer | `null` | T P M U V G | — | `RENOVATE_MILESTONE` | yes |  |  | plat:github | "The number of a milestone." |
| `minimumGroupSize` | 550 | integer | `1` | T P M U V G | — | `RENOVATE_MINIMUM_GROUP_SIZE` | yes |  |  |  | "The minimum number of updates which must be in a group for branches to be created." |
| `mode` | 89 | string | `"full"` | T P M U V G | — | `RENOVATE_MODE` | yes |  | `full`, `silent` |  | "Mode of operation." |
| `npmrc` | 1372 | string | `null`¹ | T P M U V G | branch | `RENOVATE_NPMRC` | yes |  |  |  | "String copy of `.npmrc` file." |
| `platformAutomerge` | 3850 | boolean | `true` | T P M U V G | — | `RENOVATE_PLATFORM_AUTOMERGE` | yes |  |  | plat:azure,bitbucket-server,forgejo,gitea,github,gitlab | "Controls if platform-native auto-merge is used." |
| `platformCommit` | 3883 | string | `"auto"` | T P M U V G | — | `RENOVATE_PLATFORM_COMMIT` | yes |  | `auto`, `disabled`, `enabled` | plat:github | "Use platform API to perform commits instead of using Git directly." |
| `postUpdateOptions` | 3204 | array<string> | `[]` | T P M U V G | — | none | no | yes | `bundlerConservative`, `composerWithAll`, `composerNoMinimalChanges`, `dotnetWorkloadRestore`, … (20 values) |  | "Enable post-update options to be run after package/artifact updating." |
| `postUpgradeTasks` | 259 | object | `{"commands":[],"fileFilters":[],"…` | T P M U V G | — | `RENOVATE_POST_UPGRADE_TASKS` | yes |  |  |  | "Post-upgrade tasks that are executed before a commit is made by Renovate." |
| `prBodyColumns` | 3537 | array<string> | `["Package","Type","Update","Chang…` | T P M U V G | — | `RENOVATE_PR_BODY_COLUMNS` | yes |  |  |  | "List of columns to use in PR bodies." |
| `prBodyDefinitions` | 3492 | object | `{"Package":"{{{depNameLinked}}}{{…` | T P M U V G | — | `RENOVATE_PR_BODY_DEFINITIONS` | yes | yes |  | free | "Table column definitions to use in PR tables." |
| `prBodyHeadingDefinitions` | 3522 | object | `{"Age":"[Age](https://docs.renova…` | T P M U V G | — | `RENOVATE_PR_BODY_HEADING_DEFINITIONS` | yes | yes |  | free | "Table header definitions to use in PR tables." |
| `prBodyNotes` | 3545 | array<string> | `[]` | T P M U V G | — | `RENOVATE_PR_BODY_NOTES` | yes | yes |  | tpl str | "List of extra notes or templates to include in the Pull Request body." |
| `prBodyTemplate` | 2940 | string | `"{{{header}}}{{{table}}}{{{warnin…` | T P M U V G | — | `RENOVATE_PR_BODY_TEMPLATE` | no |  |  | tpl | "Pull Request body template." |
| `prConcurrentLimit` | 2617 | integer | `10` | T P M U V G | — | `RENOVATE_PR_CONCURRENT_LIMIT` | yes |  |  |  | "Limit to a maximum of x concurrent branches/PRs." |
| `prCreation` | 2587 | string | `"immediate"` | T P M U V G | — | `RENOVATE_PR_CREATION` | yes |  | `immediate`, `not-pending`, `status-success`, `approval` |  | "When to create the PR for a branch." |
| `prFooter` | 2980 | string | `"This PR has been generated by [M…` | T P M U V G | — | `RENOVATE_PR_FOOTER` | yes |  |  | tpl | "Text added here will be placed last in the PR body, with a divider separator before it." |
| `prHeader` | 2973 | string | `null`¹ | T P M U V G | — | `RENOVATE_PR_HEADER` | yes |  |  | tpl | "Text added here will be placed first in the PR body." |
| `prHourlyLimit` | 2609 | integer | `2` | T P M U V G | — | `RENOVATE_PR_HOURLY_LIMIT` | yes |  |  |  | "Rate limit PRs to maximum x created per hour." |
| `prNotPendingHours` | 2595 | integer | `25` | T P M U V G | — | `RENOVATE_PR_NOT_PENDING_HOURS` | yes |  |  |  | "Timeout in hours for when `prCreation=not-pending`." |
| `prTitle` | 2951 | string | `null` | T P M U V G | — | `RENOVATE_PR_TITLE` | no |  |  | dep tpl | "Pull Request title template." |
| `prTitleStrict` | 2963 | boolean | `false` | T P M U V G | — | `RENOVATE_PR_TITLE_STRICT` | no |  |  | exp | "Whether to bypass appending extra context to the Pull Request title." |
| `pruneBranchAfterAutomerge` | 2809 | boolean | `true` | T P M U V G | — | `RENOVATE_PRUNE_BRANCH_AFTER_AUTOMERGE` | yes |  |  |  | "Set to `true` to enable branch pruning after automerging." |
| `rebaseLabel` | 2470 | string | `"rebase"` | T P M U V G | — | `RENOVATE_REBASE_LABEL` | yes |  |  |  | "Label to request a rebase from Renovate." |
| `rebaseWhen` | 2456 | string | `"auto"` | T P M U V G | — | `RENOVATE_REBASE_WHEN` | yes |  | `auto`, `never`, `conflicted`, `behind-base-branch`, `automerging` |  | "Controls when Renovate rebases an existing branch." |
| `recreateWhen` | 2448 | string | `"auto"` | T P M U V G | — | `RENOVATE_RECREATE_WHEN` | yes |  | `auto`, `always`, `never` |  | "Recreate PRs even if same ones were closed previously." |
| `registryAliases` | 1611 | object | `{}` | T P M U V G | — | `RENOVATE_REGISTRY_ALIASES` | yes | yes |  | mgr:23 managers | "Aliases for registries." |
| `replacementApproach` | 2034 | string | `"replace"` | T P M U V G | branch | `RENOVATE_REPLACEMENT_APPROACH` | yes |  | `replace`, `alias` | mgr:npm | "Select whether to perform a direct replacement or alias replacement." |
| `reviewers` | 3132 | array<string> | `[]`¹ | T P M U V G | — | `RENOVATE_REVIEWERS` | yes |  |  |  | "Requested reviewers for Pull Requests (either username or email address depending on the platform)." |
| `reviewersFromCodeOwners` | 3140 | boolean | `false` | T P M U V G | — | `RENOVATE_REVIEWERS_FROM_CODE_OWNERS` | yes |  |  |  | "Determine reviewers based on configured code owners and changes in PR." |
| `reviewersSampleSize` | 3174 | integer | `null` | T P M U V G | — | `RENOVATE_REVIEWERS_SAMPLE_SIZE` | yes |  |  |  | "Take a random sample of given size from `reviewers`." |
| `schedule` | 1223 | array<string> | `["at any time"]` | T P M U V G | — | none | yes |  |  | str | "Limit branch creation to these times of day or week." |
| `semanticCommits` | 2391 | string | `"auto"` | T P M U V G | — | `RENOVATE_SEMANTIC_COMMITS` | yes |  | `auto`, `enabled`, `disabled` |  | "Enable Semantic Commit prefixes for commits and PR titles." |
| `semanticCommitScope` | 2407 | string | `"deps"` | T P M U V G | — | `RENOVATE_SEMANTIC_COMMIT_SCOPE` | yes |  |  | tpl null | "Commit scope to use if Semantic Commits are enabled." |
| `semanticCommitType` | 2399 | string | `"chore"` | T P M U V G | — | `RENOVATE_SEMANTIC_COMMIT_TYPE` | yes |  |  | tpl | "Commit type to use if Semantic Commits is enabled." |
| `skipArtifactsUpdate` | 1396 | boolean | `false` | T P M U V G | — | `RENOVATE_SKIP_ARTIFACTS_UPDATE` | yes |  |  |  | "Skip Renovate's automatic artifact updating." |
| `skipInstalls` | 1403 | boolean | `null` | T P M U V G | — | `RENOVATE_SKIP_INSTALLS` | yes |  |  | mgr:npm | "Skip installing modules/dependencies if lock file updating is possible without a full install." |
| `statusCheckNames` | 463 | object | `{"artifactError":"renovate/artifa…` | T P M U V G | — | `RENOVATE_STATUS_CHECK_NAMES` | yes | yes |  | adv | "Custom strings to use as status check names." |
| `statusCheckWhen` | 484 | object | `{"artifactError":"failed","config…` | T P M U V G | — | `RENOVATE_STATUS_CHECK_WHEN` | yes | yes |  | adv | "Control when each Renovate status check is set on branches." |
| `stopUpdatingLabel` | 2477 | string | `"stop-updating"` | T P M U V G | — | `RENOVATE_STOP_UPDATING_LABEL` | yes |  |  | plat:azure,forgejo,gerrit,gitea,github,gitlab | "Label to make Renovate stop updating a PR." |
| `suppressNotifications` | 3557 | array<string> | `[]` | T P M U V G | — | none | no | yes | `artifactErrors`, `branchAutomergeFailure`, `configErrorIssue`, `dependencyLookupWarnings`, … (9 values) |  | "Options to suppress various types of warnings and other notifications." |
| `timezone` | 1216 | string | `null`¹ | T P M U V G | — | `RENOVATE_TIMEZONE` | yes |  |  |  | "Must conform to [IANA Time Zone](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones) format." |
| `toolSettings` | 4043 | object | `null`¹ | T P M U V G | — | `RENOVATE_TOOL_SETTINGS` | no | yes |  |  | "Tool specific configuration." |
| `updateNotScheduled` | 1245 | boolean | `true` | T P M U V G | branch | `RENOVATE_UPDATE_NOT_SCHEDULED` | yes |  |  |  | "Whether to update branches when not scheduled." |
| `userStrings` | 3865 | object | `{"ignoreTopic":"Renovate Ignore N…` | T P M U V G | — | `RENOVATE_USER_STRINGS` | yes |  |  | free | "User-facing strings for the Renovate comment when a PR is closed." |

NOTE: Without `timezone`, the OSS code uses the process local zone (luxon local). The documentation says UTC (`scheduling.md` L17 and L81). The official image `ghcr.io/renovatebot/renovate` 45.3.2 sets no `TZ` variable (`Env`: `PATH`, `BASH_ENV`, `ENV`, `LANG`, `LC_ALL`). Thus, the effective zone in the official image is the image default. (Inference: UTC, unless `TZ` or `/etc/localtime` sets another zone.) See Section 2.18.

### A.3.4 Lookup options (`lookupScopes` or a superset) (37)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `abandonmentThreshold` | 2541 | string | `null` | T P M V | — | `RENOVATE_ABANDONMENT_THRESHOLD` | yes |  |  |  | "Flags packages that have not been updated within this period as abandoned." |
| `constraintsFiltering` | 606 | string | `"none"` | T P M V | — | `RENOVATE_CONSTRAINTS_FILTERING` | no |  | `none`, `strict` |  | "Perform release filtering based on language constraints." |
| `constraintsVersioning` | 4095 | object | `{}` | T P M V | — | none | no | yes |  | free | "Override the versioning scheme used when filtering releases by specific constraint names." |
| `customDatasources` | 792 | object | `{}` | T P M V | — | `RENOVATE_CUSTOM_DATASOURCES` | yes | yes |  | exp | "Defines custom datasources for usage by managers." |
| `defaultRegistryUrls` | 1647 | array<string> | `null` | T P M V | branch | none | no |  |  |  | "List of registry URLs to use as the default for a datasource." |
| `digest` | 2324 | object | `{"branchTopic":"{{{depNameSanitiz…` | T P M V | package | `RENOVATE_DIGEST` | no | yes |  |  | "Configuration to apply when updating a digest (no change in tag/version)." |
| `extractVersion` | 1682 | string | `null`¹ | T P M V | — | none | no |  |  | re | "A regex (`re2`) to extract a version from a datasource's raw version string." |
| `followTag` | 2202 | string | `null`¹ | T P M V | package | none | no |  |  | adv | "If defined, packages will follow this release tag exactly." |
| `ignoreDeprecated` | 2193 | boolean | `true` | T P M V | package | `RENOVATE_IGNORE_DEPRECATED` | yes |  |  |  | "Avoid upgrading from a non-deprecated version to a deprecated one." |
| `ignoreDeps` | 1738 | array<string> | `[]`¹ | T P M V | package | `RENOVATE_IGNORE_DEPS` | yes | yes |  |  | "Dependencies to ignore." |
| `ignoreUnstable` | 2185 | boolean | `true` | T P M V | package | `RENOVATE_IGNORE_UNSTABLE` | yes |  |  |  | "Ignore versions with unstable SemVer." |
| `internalChecksFilter` | 2568 | string | `"strict"` | T P M V U | — | `RENOVATE_INTERNAL_CHECKS_FILTER` | yes |  | `strict`, `flexible`, `none` |  | "When and how to filter based on internal checks." |
| `lockFileMaintenance` | 2989 | object | `{"enabled":false,"recreateWhen":"…` | T P M V | branch | `RENOVATE_LOCK_FILE_MAINTENANCE` | no | yes |  |  | "Configuration for lock file maintenance." |
| `major` | 2275 | object | `{}` | T P M V | package | `RENOVATE_MAJOR` | no | yes |  |  | "Configuration to apply when an update type is `major`." |
| `maxMajorIncrement` | 2212 | integer | `500` | T P M V | package | none | no |  |  |  | "Limit the maximum major version increment allowed." |
| `minimumReleaseAge` | 2492 | string | `null` | T P M V U | — | `RENOVATE_MINIMUM_RELEASE_AGE` | yes |  |  |  | "Time required before a new release is considered stable." |
| `minimumReleaseAgeBehaviour` | 2499 | string | `"timestamp-required"` | T P M V U | — | `RENOVATE_MINIMUM_RELEASE_AGE_BEHAVIOUR` | yes |  | `timestamp-required`, `timestamp-optional` |  | "When set in conjunction with `minimumReleaseAge`, controls whether the `releaseTimestamp` for a dependency up…" |
| `minimumReleaseAgeBuffer` | 2508 | string | `"30 minutes"` | T P M V U | — | `RENOVATE_MINIMUM_RELEASE_AGE_BUFFER` | yes |  |  | null | "Extra time added to `minimumReleaseAge` before an update is considered stable." |
| `minor` | 2285 | object | `{}` | T P M V | package | `RENOVATE_MINOR` | no | yes |  |  | "Configuration to apply when an update type is `minor`." |
| `packageRules` | 1757 | array | `[]`¹ | T P M U V | package | `RENOVATE_PACKAGE_RULES` | yes | yes |  |  | "Rules for matching packages." |
| `patch` | 2295 | object | `{}` | T P M V | package | `RENOVATE_PATCH` | no | yes |  |  | "Configuration to apply when an update type is `patch`." |
| `pin` | 2305 | object | `{"rebaseWhen":"behind-base-branch…` | T P M V | package | `RENOVATE_PIN` | no | yes |  |  | "Configuration to apply when an update type is `pin`." |
| `pinDigest` | 2339 | object | `{"groupName":"Pin Dependencies","…` | T P M V | package | `RENOVATE_PIN_DIGEST` | no | yes |  |  | "Configuration to apply when pinning a digest (no change in tag/version)." |
| `pinDigests` | 2143 | boolean | `false` | T P M V | — | `RENOVATE_PIN_DIGESTS` | yes |  |  |  | "Whether to add digests to Dockerfile source images." |
| `rangeStrategy` | 2231 | string | `"auto"` | T P M V | — | none | no |  | `auto`, `pin`, `bump`, `replace`, … (7 values) |  | "Determines how to modify or update existing ranges." |
| `registryUrls` | 1670 | array<string> | `null` | T P M V | branch | none | no |  |  |  | "List of URLs to try for dependency lookup." |
| `replacement` | 2372 | object | `{"branchTopic":"{{{depNameSanitiz…` | T P M V | package | `RENOVATE_REPLACEMENT` | no | yes |  |  | "Configuration to apply when replacing a dependency." |
| `respectLatest` | 2223 | boolean | `true` | T P M V | package | `RENOVATE_RESPECT_LATEST` | yes |  |  |  | "Ignore versions newer than npm 'latest' version." |
| `rollback` | 2358 | object | `{"branchTopic":"{{{depNameSanitiz…` | T P M V | package | `RENOVATE_ROLLBACK` | no | yes |  |  | "Configuration to apply when rolling back a version." |
| `rollbackPrs` | 2440 | boolean | `false` | T P M V | — | `RENOVATE_ROLLBACK_PRS` | yes |  |  |  | "Create PRs to roll back versions if the current version is not found in the registry." |
| `separateMajorMinor` | 2150 | boolean | `true` | T P M V | — | `RENOVATE_SEPARATE_MAJOR_MINOR` | yes |  |  |  | "If set to `false`, Renovate will upgrade dependencies to their latest release only." |
| `separateMinorPatch` | 2177 | boolean | `false` | T P M V | — | `RENOVATE_SEPARATE_MINOR_PATCH` | yes |  |  |  | "If set to `true`, Renovate will separate `minor` and `patch` updates into separate branches." |
| `separateMultipleMajor` | 2158 | boolean | `false` | T P M V | package | `RENOVATE_SEPARATE_MULTIPLE_MAJOR` | yes |  |  |  | "If set to `true`, PRs will be raised separately for each available `major` upgrade version." |
| `separateMultipleMinor` | 2167 | boolean | `false` | T P M V | package | `RENOVATE_SEPARATE_MULTIPLE_MINOR` | yes |  |  | exp | "If set to `true`, Renovate creates separate PRs for each `minor` stream." |
| `updatePinnedDependencies` | 3817 | boolean | `true` | T P M V | — | `RENOVATE_UPDATE_PINNED_DEPENDENCIES` | yes |  |  |  | "Whether to update pinned (single version) dependencies or not." |
| `versionCompatibility` | 1692 | string | `null`¹ | T P M V | — | none | no |  |  | re | "A regex (`re2`) with named capture groups to show how version and compatibility are split from a raw version…" |
| `versioning` | 1702 | string | `null`¹ | T P M V | — | none | no |  | 58 values (`AllVersioningsListLiteral`) |  | "Versioning to use for filtering and comparisons." |

### A.3.5 Other scope combinations (8)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `enabled` | 597 | boolean | `true` | T P M U `dependencyDashboard` `hostRules` `vulnerabilityAlerts` | package | `RENOVATE_ENABLED` | yes |  |  |  | "Enable or disable corresponding functionality." |
| `ignorePaths` | 1571 | array<string> | `["**/node_modules/**","**/bower_c…` | T M | repository | `RENOVATE_IGNORE_PATHS` | yes |  |  | pat | "Skip any package file whose path matches one of these." |
| `includePaths` | 1561 | array<string> | `[]` | T M | repository | `RENOVATE_INCLUDE_PATHS` | yes |  |  | pat | "Include package files only within these defined paths." |
| `managerFilePatterns` | 3190 | array<string> | — | M `customManagers` | repository | none | no | yes |  | pat str | "RegEx (`re2`) and glob patterns for matching manager files." |
| `minimumReleaseAgePackageManager` | 2517 | string | `null` | T M | — | `RENOVATE_MINIMUM_RELEASE_AGE_PACKAGE_MANAGER` | yes |  |  | exp | "Lower bound for the minimum release age which Renovate passes to package managers if `minimumReleaseAgePackag…" |
| `minimumReleaseAgePackageManagerSync` | 2529 | boolean | `false` | T M | — | `RENOVATE_MINIMUM_RELEASE_AGE_PACKAGE_MANAGER_SYNC` | yes |  |  | exp | "Opt early into the new `minimumReleaseAge` behavior: Renovate uses the minimum release age of the package man…" |
| `npmrcMerge` | 1380 | boolean | `false` | T M | branch | `RENOVATE_NPMRC_MERGE` | yes |  |  |  | "Whether to merge `config.npmrc` with repo `.npmrc` content if both are found." |
| `updateInternalDeps` | 1747 | boolean | `false` | T M | package | `RENOVATE_UPDATE_INTERNAL_DEPS` | yes |  |  | mgr:npm | "Whether to update internal dep versions in a monorepo." |

### A.3.6 Inside `packageRules` (also top level) (1)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `fetchChangeLogs` | 3753 | string | `"pr"` | T `packageRules` | — | `RENOVATE_FETCH_CHANGE_LOGS` | no |  | `off`, `branch`, `pr` |  | "Controls if and when changelogs/release notes are fetched." |

### A.3.7 Inside `bumpVersions` (4)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `bumpType` | 234 | string | — | `bumpVersions` | — | `RENOVATE_BUMP_TYPE` | yes |  | `major`, `minor`, `patch`, `prerelease`, `sync` | tpl | "The semver level to use when bumping versions." |
| `filePatterns` | 243 | array<string> | — | `bumpVersions` | — | `RENOVATE_FILE_PATTERNS` | yes |  |  | tpl | "A list of patterns to match files that contain the version string." |
| `matchStrings` | 3642 | array<string> | — | `bumpVersions` `customManagers` | — | none | no |  |  | tpl | "Queries to use." |
| `name` | 252 | string | — | `bumpVersions` | — | `RENOVATE_NAME` | yes |  |  |  | "A name for the bumpVersion config." |

### A.3.8 Inside `customDatasources` (3)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `defaultRegistryUrlTemplate` | 1659 | string | `""` | `customDatasources` | — | none | no |  |  | tpl | "Template for generating a `defaultRegistryUrl` for custom datasource." |
| `format` | 325 | string | `"json"` | `customDatasources` | — | none | no |  | 5 values (`CustomDatasourceFormats`) |  | "Format of the custom datasource." |
| `transformTemplates` | 2759 | array<string> | `[]` | `customDatasources` | — | `RENOVATE_TRANSFORM_TEMPLATES` | yes |  |  | tpl | "List of jsonata transformation rules." |

### A.3.9 Inside `customManagers` (12)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `autoReplaceStringTemplate` | 3743 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional `extractVersion` for extracted dependencies." |
| `currentValueTemplate` | 3703 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional `currentValue` for extracted dependencies." |
| `customType` | 3612 | string | — | `customManagers` | — | none | no |  | `jsonata`, `regex` |  | "Custom manager to use." |
| `datasourceTemplate` | 3683 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional datasource for extracted dependencies." |
| `depNameTemplate` | 3663 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional depName for extracted dependencies." |
| `depTypeTemplate` | 3693 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional `depType` for extracted dependencies." |
| `extractVersionTemplate` | 3733 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional `extractVersion` for extracted dependencies." |
| `fileFormat` | 3622 | string | — | `customManagers` | — | none | no |  | `json`, `toml`, `yaml` |  | "It specifies the syntax of the package file being managed by the custom JSONata manager." |
| `matchStringsStrategy` | 3653 | string | `"any"` | `customManagers` | — | none | no |  | `any`, `recursive`, `combination` |  | "Strategy how to interpret matchStrings." |
| `packageNameTemplate` | 3673 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional packageName for extracted dependencies, else defaults to `depName` value." |
| `registryUrlTemplate` | 3723 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional registry URL for extracted dependencies." |
| `versioningTemplate` | 3713 | string | — | `customManagers` | — | none | no |  |  | tpl | "Optional versioning for extracted dependencies." |

### A.3.10 Inside `dependencyDashboard` (8)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `autoclose` | 1059 | boolean | `false` | `dependencyDashboard` | — | none | no |  |  |  | "Set to `true` to let Renovate close the Dependency Dashboard issue if there are no more updates." |
| `customize` | 1132 | object | `{}` | `dependencyDashboard` | — | none | no |  |  | free | "Customize sections in the Dependency Dashboard issue." |
| `footer` | 1090 | string | — | `dependencyDashboard` | — | none | no |  |  | tpl | "Any text added here will be placed last in the Dependency Dashboard issue body, with a divider separator befo…" |
| `header` | 1078 | string | `"This issue lists Renovate update…` | `dependencyDashboard` | — | none | no |  |  | tpl | "Any text added here will be placed first in the Dependency Dashboard issue body." |
| `osvVulnerabilitySummary` | 1100 | string | `"none"` | `dependencyDashboard` | — | none | no |  | `none`, `all`, `unresolved` | exp | "Control if the Dependency Dashboard issue lists CVEs supplied by [osv.dev](https://osv.dev)." |
| `pinned` | 1112 | boolean | `false` | `dependencyDashboard` | — | none | no |  |  | plat:github | "Controls whether the Dependency Dashboard should be pinned." |
| `reportAbandonment` | 1122 | boolean | `true` | `dependencyDashboard` | — | none | no |  |  |  | "Controls whether abandoned packages are reported in the Dependency Dashboard issue." |
| `title` | 1069 | string | `"Dependency Dashboard"` | `dependencyDashboard` | — | none | no |  |  |  | "Title for the Dependency Dashboard issue." |

### A.3.11 Inside `hostRules` (18)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `abortIgnoreStatusCodes` | 3350 | array<number> | — | `hostRules` | repository | none | no |  |  |  | "A list of HTTP status codes safe to ignore even when `abortOnError=true`." |
| `abortOnError` | 3339 | boolean | `false` | `hostRules` | repository | none | no |  |  |  | "If enabled, Renovate aborts its run when HTTP request errors occur." |
| `artifactAuth` | 3426 | array<string> | `null` | `hostRules` | repository | none | no |  | `composer` | exp | "A list of package managers to enable artifact auth." |
| `authType` | 3391 | string | `"Bearer"` | `hostRules` | repository | none | no |  |  |  | "Authentication type for HTTP header." |
| `concurrentRequestLimit` | 3371 | integer | `null` | `hostRules` | repository | none | no |  |  |  | "Limit concurrent requests per host." |
| `enableHttp2` | 3361 | boolean | `false` | `hostRules` | repository | none | no |  |  |  | "Enable got HTTP/2 support." |
| `headers` | 3413 | object | — | `hostRules` | — | none | no |  |  | adv | "Put fields to be forwarded to the HTTP request headers in the headers config option." |
| `hostType` | 3276 | string | — | `hostRules` | repository | none | no |  |  |  | "hostType for a package rule." |
| `httpsCertificate` | 3460 | string | `null` | `hostRules` | repository | none | no |  |  |  | "The certificate chains in PEM format." |
| `httpsCertificateAuthority` | 3440 | string | `null` | `hostRules` | repository | none | no |  |  |  | "The overriding trusted CA certificate." |
| `httpsPrivateKey` | 3450 | string | `null` | `hostRules` | repository | none | no |  |  |  | "The private key in PEM format." |
| `insecureRegistry` | 3315 | boolean | `false` | `hostRules` | repository | none | no |  |  | adv | "Explicitly turn on insecure Docker registry access (HTTP)." |
| `keepAlive` | 3402 | boolean | `false` | `hostRules` | repository | none | no |  |  | adv | "Enable HTTP keep-alive for hosts." |
| `matchHost` | 3287 | string | — | `hostRules` | repository | none | no |  |  |  | "A domain name, host name or base URL to match against." |
| `maxRequestsPerSecond` | 3381 | integer | `0` | `hostRules` | repository | none | no |  |  |  | "Limit requests rate per host." |
| `maxRetryAfter` | 3921 | integer | `60` | `hostRules` | package | none | no |  |  |  | "Maximum retry-after header value to wait for before retrying a failed request." |
| `readOnly` | 3296 | boolean | — | `hostRules` | repository | none | no |  |  |  | "Match against requests that only read data and do not mutate anything." |
| `timeout` | 3306 | integer | — | `hostRules` | repository | none | no |  |  |  | "Timeout (in milliseconds) for queries to external endpoints." |

### A.3.12 Inside `logLevelRemap` (2)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `matchMessage` | 3943 | string | — | `logLevelRemap` | — | none | no |  |  |  | "Regex/minimatch expression to match against log message." |
| `newLogLevel` | 3951 | string | — | `logLevelRemap` | — | none | no |  | `trace`, `debug`, `info`, `warn`, `error`, `fatal` |  | "New log level to use if matchMessage matches." |

### A.3.13 Inside `packageRules` (31)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `allowedVersions` | 2121 | string | — | `packageRules` | package | none | no |  |  | tpl | "A version range or regex pattern capturing allowed versions for dependencies." |
| `changelogUrl` | 2132 | string | — | `packageRules` | pr | none | no |  |  | tpl | "Set a custom URL for the changelog." |
| `matchBaseBranches` | 1811 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "List of strings containing exact matches (e.g. `['main']`) and/or regex expressions (e.g. `['/^release/.*/']`…" |
| `matchCategories` | 1782 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "List of categories to match (for example: `['python']`)." |
| `matchConfidence` | 2045 | array<string> | — | `packageRules` | package | none | no | yes | `low`, `neutral`, `high`, `very high` | str | "Merge confidence levels to match against (`low`, `neutral`, `high`, `very high`)." |
| `matchCurrentAge` | 1771 | string | — | `packageRules` | package | none | no | yes |  |  | "Matches the current age of the package derived from its release timestamp." |
| `matchCurrentValue` | 1902 | string | — | `packageRules` | package | none | no | yes |  | pat | "A regex or glob pattern to match against the raw `currentValue` string of a dependency." |
| `matchCurrentVersion` | 1914 | string | — | `packageRules` | package | none | no | yes |  |  | "A version, or range of versions, to match against the current version of a package." |
| `matchDatasources` | 1845 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "List of datasources to match (e.g. `['orb']`)." |
| `matchDepNames` | 1888 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "Dep names to match." |
| `matchDepTypes` | 1860 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "List of depTypes to match (e.g. [`peerDependencies`])." |
| `matchFileNames` | 2096 | array<string> | — | `packageRules` | repository | none | no |  |  | pat | "List of patterns to match against package and lock file paths." |
| `matchIsBreaking` | 2086 | boolean | — | `packageRules` | package | none | no |  |  |  | "Matches only if the update is considered breaking (e.g. major, or minor for 0.x in ecosystems like Cargo) whe…" |
| `matchJsonata` | 2108 | array<string> | — | `packageRules` | package | none | no | yes |  |  | "A JSONata expression to match against the full config object." |
| `matchManagers` | 1825 | array<string> | — | `packageRules` | package | none | no | yes | 122 values (`AllManagersListLiteral + custom.<customType>`) | pat str | "List of package managers to match (e.g. `['pipenv']`)." |
| `matchNewValue` | 1925 | string | — | `packageRules` | package | none | no | yes |  | pat | "A regex or glob pattern to match against the raw `newValue` string of a dependency." |
| `matchPackageNames` | 1874 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "Package names to match." |
| `matchRegistryUrls` | 1970 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "A list of URLs (or URL patterns) to match against registryUrls." |
| `matchRepositories` | 1797 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "List of repositories to match (e.g. `['**/*-archived']`)." |
| `matchSourceUrls` | 1956 | array<string> | — | `packageRules` | package | none | no | yes |  | pat str | "A list of exact match URLs (or URL patterns) to match sourceUrl against." |
| `matchUpdateTypes` | 2059 | array<string> | — | `packageRules` | package | none | no | yes | `major`, `minor`, `patch`, `pin`, … (11 values) | pat str | "Update types to match against (`major`, `minor`, `pin`, `pinDigest`, etc)." |
| `overrideDatasource` | 2644 | string | — | `packageRules` | package | none | no |  |  | adv | "Override the datasource value." |
| `overrideDepName` | 2654 | string | — | `packageRules` | package | none | no |  |  | adv tpl | "Override the depName value." |
| `overridePackageName` | 2665 | string | — | `packageRules` | package | none | no |  |  | adv tpl | "Override the packageName value." |
| `prPriority` | 2633 | integer | `0` | `packageRules` | — | none | no |  |  | neg | "Set sorting priority for PR creation." |
| `replacementName` | 1992 | string | — | `packageRules` | package | none | no |  |  |  | "The name of the new dependency that replaces the old deprecated dependency." |
| `replacementNameTemplate` | 2002 | string | `"{{{packageName}}}"` | `packageRules` | package | none | no |  |  | tpl | "Controls what the replacement package name." |
| `replacementVersion` | 2013 | string | — | `packageRules` | package | none | no |  |  |  | "The version of the new dependency that replaces the old deprecated dependency." |
| `replacementVersionTemplate` | 2023 | string | — | `packageRules` | package | none | no |  |  | tpl | "Template field for the version of the new dependency that replaces the old deprecated dependency." |
| `sourceDirectory` | 1946 | string | — | `packageRules` | — | none | no |  |  | tpl | "The source directory in which the package is present at its source." |
| `sourceUrl` | 1937 | string | — | `packageRules` | — | none | no |  |  | tpl | "The source URL of the package." |

### A.3.14 Inside `postUpgradeTasks` (6)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `commands` | 273 | array<string> | `[]` | `postUpgradeTasks` | — | `RENOVATE_COMMANDS` | no |  |  | tpl | "A list of post-upgrade commands that are executed before a commit is made by Renovate." |
| `dataFileTemplate` | 294 | string | — | `postUpgradeTasks` | — | none | no |  |  | tpl | "A template to create post-upgrade command data file from." |
| `executionMode` | 335 | string | `"update"` | `postUpgradeTasks` | — | `RENOVATE_EXECUTION_MODE` | no |  | `update`, `branch` |  | "Controls when the post upgrade tasks run: on every update, or once per upgrade branch." |
| `fileFilters` | 303 | array<string> | `["**/*"]` | `postUpgradeTasks` | — | `RENOVATE_FILE_FILTERS` | no |  |  |  | "Files that match the glob pattern will be committed after running a post-upgrade task." |
| `installTools` | 313 | object | `{}` | `postUpgradeTasks` | — | `RENOVATE_INSTALL_TOOLS` | no |  |  | free | "Install tools before executing commands" |
| `workingDirTemplate` | 284 | string | — | `postUpgradeTasks` | — | none | no |  |  | tpl | "A template describing the working directory in which post-upgrade tasks should be executed." |

### A.3.15 Inside `toolSettings` (4)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `jvmMaxMemory` | 4053 | integer | `512` | `toolSettings` | — | none | no |  |  | mgr:gradle-wrapper | "Maximum JVM memory in MB to use for updates that use a Java VM, like the Gradle Wrapper, defaults to 512." |
| `jvmMemory` | 4064 | integer | — | `toolSettings` | — | none | no |  |  | mgr:gradle-wrapper | "Initial JVM memory in MB to use for updates that use a Java VM, like the Gradle Wrapper, defaults to `jvmMaxM…" |
| `nodeMaxMemory` | 4074 | integer | — | `toolSettings` | — | none | no |  |  | mgr:npm | "Maximum memory in MiB for Node child processes invoked by Renovate." |
| `pnpmMinimumReleaseAgeExcludeSecurityUpdates` | 4084 | boolean | `false` | `toolSettings` | — | none | no |  |  | mgr:npm | "Whether security updates add their versions to the `minimumReleaseAgeExclude` setting of the `pnpm-workspace.…" |

### A.3.16 Inside `vulnerabilityAlerts` (1)

| Name | L | Type | Default | Where | Stage | Env | CLI | Merge | Allowed | Flags | Description |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `vulnerabilityFixStrategy` | 2791 | string | `"lowest"` | `vulnerabilityAlerts` | — | `RENOVATE_VULNERABILITY_FIX_STRATEGY` | yes |  | `lowest`, `highest` |  | "Strategy to use when fixing vulnerabilities." |

Sources: renovate/lib/config/options/index.ts, renovate/lib/config/options/scopes.ts:L24-L56, renovate/lib/workers/repository/update/branch/schedule.ts:L157-L168, renovate/docs/usage/key-concepts/scheduling.md:L17, renovate/docs/usage/key-concepts/scheduling.md:L81.

## A.4 Manager options

`loadManagerOptions()` adds one option for each manager that has a `defaultConfig`. There are 122 such options. All of them have the same fields:

- `type: object`, `stage: package`, `mergeable: true`, `cli: false`, `scopes: ["repo"]`, `autogenerated: manager`.
- `default` is the `defaultConfig` of the manager. The description is `Configuration object for the <displayName> manager`.
- The derived environment variable is `RENOVATE_` and the upper-case name, for example `RENOVATE_NPM`. A name with a hyphen keeps the hyphen, for example `RENOVATE_ANSIBLE-GALAXY`. (Inference from `getEnvName()`.)

The generated file `lib/manager-default-configs.generated.ts` is not in the clone. Thus, the table takes the defaults from the published schema 45.3.2. The script verified that the set of names is the same as the manager directories in the clone.

| Name | Display name | Keys in `default` | Default `enabled` |
| --- | --- | --- | --- |
| `ansible` | Ansible | `managerFilePatterns` | `true`¹ |
| `ansible-galaxy` | Ansible Galaxy | `managerFilePatterns` | `true`¹ |
| `ant` | Apache Ant | `managerFilePatterns` | `true`¹ |
| `apm` | APM | `managerFilePatterns` | `true`¹ |
| `argocd` | Argo CD | `managerFilePatterns` | `true`¹ |
| `asdf` | asdf | `managerFilePatterns` | `true`¹ |
| `azure-pipelines` | Azure Pipelines | `enabled`, `managerFilePatterns` | `false` |
| `batect` | Batect | `managerFilePatterns` | `true`¹ |
| `batect-wrapper` | Batect Wrapper | `managerFilePatterns`, `versioning` | `true`¹ |
| `bazel` | Bazel | `managerFilePatterns` | `true`¹ |
| `bazel-module` | Bazel Module | `managerFilePatterns` | `true`¹ |
| `bazelisk` | Bazelisk | `managerFilePatterns`, `pinDigests`, `versioning` | `true`¹ |
| `bicep` | Bicep | `managerFilePatterns` | `true`¹ |
| `bitbucket-pipelines` | Bitbucket Pipelines | `managerFilePatterns` | `true`¹ |
| `bitrise` | Bitrise | `managerFilePatterns` | `true`¹ |
| `buildkite` | Buildkite | `commitMessageExtra`, `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `buildpacks` | Buildpacks | `commitMessageTopic`, `managerFilePatterns`, `pinDigests` | `true`¹ |
| `bun` | Bun | `digest`, `managerFilePatterns`, `prBodyDefinitions` | `true`¹ |
| `bun-version` | Bun Version | `managerFilePatterns`, `versioning` | `true`¹ |
| `bundler` | Bundler | `managerFilePatterns`, `versioning` | `true`¹ |
| `cake` | Cake | `managerFilePatterns` | `true`¹ |
| `cargo` | Cargo | `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `cdnurl` | CDN URL | `managerFilePatterns`, `versioning` | `true`¹ |
| `circleci` | CircleCI | `managerFilePatterns` | `true`¹ |
| `cloudbuild` | Cloud Build | `managerFilePatterns` | `true`¹ |
| `cocoapods` | CocoaPods | `managerFilePatterns`, `versioning` | `true`¹ |
| `composer` | Composer | `managerFilePatterns`, `versioning` | `true`¹ |
| `conan` | Conan | `datasource`, `managerFilePatterns`, `versioning` | `true`¹ |
| `copier` | Copier | `managerFilePatterns`, `versioning` | `true`¹ |
| `cpanfile` | cpanfile | `managerFilePatterns` | `true`¹ |
| `crossplane` | Crossplane | `managerFilePatterns` | `true`¹ |
| `crow` | Crow | `managerFilePatterns` | `true`¹ |
| `deno` | Deno | `digest`, `managerFilePatterns`, `prBodyDefinitions` | `true`¹ |
| `deps-edn` | deps.edn | `managerFilePatterns`, `versioning` | `true`¹ |
| `devbox` | Devbox | `managerFilePatterns` | `true`¹ |
| `devcontainer` | Devcontainer | `managerFilePatterns` | `true`¹ |
| `docker-compose` | Docker Compose | `managerFilePatterns` | `true`¹ |
| `dockerfile` | Dockerfile | `managerFilePatterns` | `true`¹ |
| `droneci` | Droneci | `managerFilePatterns` | `true`¹ |
| `fleet` | Rancher Fleet | `managerFilePatterns` | `true`¹ |
| `flux` | Flux | `managerFilePatterns` | `true`¹ |
| `fvm` | FVM | `managerFilePatterns`, `versioning` | `true`¹ |
| `gemspec` | gemspec | `managerFilePatterns`, `versioning` | `true`¹ |
| `git-submodules` | Git Submodules | `enabled`, `managerFilePatterns`, `versioning` | `false` |
| `github-actions` | GitHub Actions | `managerFilePatterns` | `true`¹ |
| `gitlabci` | GitLab CI/CD | `managerFilePatterns` | `true`¹ |
| `gitlabci-include` | GitLab CI/CD include | `managerFilePatterns` | `true`¹ |
| `glasskube` | Glasskube | `managerFilePatterns` | `true`¹ |
| `gleam` | Gleam | `managerFilePatterns`, `versioning` | `true`¹ |
| `gomod` | Go Modules | `managerFilePatterns`, `pinDigests` | `true`¹ |
| `gradle` | Gradle | `managerFilePatterns`, `timeout`, `versioning` | `true`¹ |
| `gradle-wrapper` | Gradle Wrapper | `managerFilePatterns`, `versioning` | `true`¹ |
| `haskell-cabal` | Haskell Cabal | `managerFilePatterns`, `pinDigests` | `true`¹ |
| `helm-requirements` | Helm v2 Chart Dependencies | `commitMessageTopic`, `managerFilePatterns`, `registryAliases` | `true`¹ |
| `helm-values` | Helm Values | `commitMessageTopic`, `managerFilePatterns`, `pinDigests` | `true`¹ |
| `helmfile` | Helmfile | `commitMessageTopic`, `managerFilePatterns`, `registryAliases` | `true`¹ |
| `helmsman` | Helmsman | `managerFilePatterns` | `true`¹ |
| `helmv3` | Helm v3 | `commitMessageTopic`, `managerFilePatterns`, `registryAliases` | `true`¹ |
| `hermit` | Hermit | `excludeCommitPaths`, `managerFilePatterns`, `versioning` | `true`¹ |
| `homeassistant-manifest` | Home Assistant Manifest | `managerFilePatterns` | `true`¹ |
| `homebrew` | Homebrew | `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `html` | HTML | `digest`, `managerFilePatterns`, `pinDigests`, `versioning` | `true`¹ |
| `jenkins` | Jenkins | `managerFilePatterns` | `true`¹ |
| `jsonata` | JSONata | `pinDigests` | `true`¹ |
| `jsonnet-bundler` | jsonnet-bundler | `datasource`, `managerFilePatterns` | `true`¹ |
| `julia` | Julia | `managerFilePatterns` | `true`¹ |
| `kotlin-script` | Kotlin Script | `managerFilePatterns` | `true`¹ |
| `kubernetes` | Kubernetes | `managerFilePatterns` | `true`¹ |
| `kustomize` | Kustomize | `managerFilePatterns`, `pinDigests` | `true`¹ |
| `leiningen` | Leiningen | `managerFilePatterns`, `versioning` | `true`¹ |
| `maven` | Maven | `managerFilePatterns` | `true`¹ |
| `maven-wrapper` | Maven Wrapper | `managerFilePatterns` | `true`¹ |
| `meteor` | Meteor | `managerFilePatterns` | `true`¹ |
| `mint` | Mint | `managerFilePatterns` | `true`¹ |
| `mise` | mise-en-place | `managerFilePatterns`, `pinDigests` | `true`¹ |
| `mix` | Mix | `managerFilePatterns` | `true`¹ |
| `nix` | Nix | `commitMessageExtra`, `commitMessageTopic`, `enabled`, `managerFilePatterns` | `false` |
| `nodenv` | nodenv | `managerFilePatterns`, `versioning` | `true`¹ |
| `npm` | npm | `digest`, `managerFilePatterns`, `prBodyDefinitions` | `true`¹ |
| `nuget` | NuGet | `managerFilePatterns`, `packageRules`, `rangeStrategy` | `true`¹ |
| `nvm` | nvm | `managerFilePatterns`, `pinDigests`, `versioning` | `true`¹ |
| `ocb` | OpenTelemetry Collector Builder (ocb) | `managerFilePatterns` | `true`¹ |
| `osgi` | OSGi | `managerFilePatterns` | `true`¹ |
| `paket` | Paket | `managerFilePatterns`, `versioning` | `true`¹ |
| `pep621` | PEP 621 | `managerFilePatterns` | `true`¹ |
| `pep723` | PEP 723 | `managerFilePatterns` | `true`¹ |
| `pip-compile` | pip-compile | `lockFileMaintenance`, `managerFilePatterns` | `true`¹ |
| `pip_requirements` | pip Requirements | `managerFilePatterns` | `true`¹ |
| `pip_setup` | pip setup.py | `managerFilePatterns` | `true`¹ |
| `pipenv` | Pipenv | `managerFilePatterns` | `true`¹ |
| `pixi` | Pixi | `managerFilePatterns` | `true`¹ |
| `poetry` | Poetry | `managerFilePatterns` | `true`¹ |
| `pre-commit` | pre-commit | `commitMessageTopic`, `enabled`, `managerFilePatterns`, `prBodyNotes` | `false` |
| `proto` | proto | `managerFilePatterns` | `true`¹ |
| `pub` | pub | `managerFilePatterns` | `true`¹ |
| `puppet` | Puppet | `managerFilePatterns` | `true`¹ |
| `pyenv` | pyenv | `managerFilePatterns`, `pinDigests`, `versioning` | `true`¹ |
| `quadlet` | Quadlet | `managerFilePatterns` | `true`¹ |
| `regex` | Regex | `pinDigests` | `true`¹ |
| `renovate-config` | Renovate Config | `managerFilePatterns` | `true`¹ |
| `ruby-version` | .ruby-version | `managerFilePatterns`, `versioning` | `true`¹ |
| `runtime-version` | runtime.txt | `managerFilePatterns`, `pinDigests` | `true`¹ |
| `rust-toolchain` | Rust Toolchain | `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `sbt` | sbt | `managerFilePatterns`, `versioning` | `true`¹ |
| `scalafmt` | Scalafmt | `managerFilePatterns` | `true`¹ |
| `setup-cfg` | Setuptools (setup.cfg) | `managerFilePatterns`, `versioning` | `true`¹ |
| `smithy` | Smithy | `managerFilePatterns` | `true`¹ |
| `sveltos` | Sveltos | `managerFilePatterns` | `true`¹ |
| `swift` | Swift Package Manager | `managerFilePatterns`, `pinDigests`, `versioning` | `true`¹ |
| `tekton` | Tekton | `managerFilePatterns` | `true`¹ |
| `terraform` | Terraform | `commitMessageTopic`, `managerFilePatterns`, `pinDigests` | `true`¹ |
| `terraform-version` | .terraform-version | `extractVersion`, `managerFilePatterns`, `versioning` | `true`¹ |
| `terragrunt` | Terragrunt | `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `terragrunt-version` | .terragrunt-version | `extractVersion`, `managerFilePatterns`, `versioning` | `true`¹ |
| `tflint-plugin` | TFLint Plugins | `commitMessageTopic`, `extractVersion`, `managerFilePatterns` | `true`¹ |
| `travis` | Travis CI | `major`, `managerFilePatterns`, `versioning` | `true`¹ |
| `typst` | Typst package | `managerFilePatterns` | `true`¹ |
| `unity3d` | Unity3d | `managerFilePatterns` | `true`¹ |
| `velaci` | Vela | `managerFilePatterns` | `true`¹ |
| `vendir` | vendir | `commitMessageTopic`, `managerFilePatterns` | `true`¹ |
| `woodpecker` | Woodpecker | `managerFilePatterns` | `true`¹ |
| `xcodegen` | XcodeGen | `managerFilePatterns`, `pinDigests` | `true`¹ |

¹ `enabled` is not in the `defaultConfig`. The implicit top-level default `enabled: true` applies.

Sources: renovate/lib/config/options/index.ts:L4115-L4133, renovate/tools/generate-imports.mjs:L174-L200, renovate/lib/modules/manager/ (directory list), https://docs.renovatebot.com/renovate-schema.json (version 45.3.2, accessed 2026-11-28).

---

[Contents](README.md) | Previous: [Section 10](10-coderpunch-environment.md) | Next: [Appendix B](appendix-b-modules.md)
