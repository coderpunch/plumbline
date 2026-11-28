# 3. Configuration model

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 2](02-core-engine.md) | Next: [Section 4](04-modules.md)

This section specifies how Renovate OSS builds the configuration for a run and for each repository.
It covers the configuration sources, their order, the file formats, migration, validation, presets, `packageRules`, templates, secrets and option metadata.
Appendix A lists all options.
Section 4 specifies the modules (managers, datasources, versioning) and the custom managers in detail.
Section 5 specifies the self-hosted operation of the CLI.

The facts in this section come from the Renovate OSS clone at commit `317eb0752dd7` (main, 2026-11-28 02:21Z).
The latest release at that time was 45.3.2 (2026-11-27 17:44Z).
The published `renovate-schema.json` has `x-renovate-version` 45.3.2.

## 3.1 Terms and object kinds

The configuration model has these object kinds:

| Kind | What it is | Who writes it | Main code |
| --- | --- | --- | --- |
| Default configuration | The `default` value of each option, or an implicit default. | Renovate source | `lib/config/defaults.ts` |
| Global configuration | The self-hosted configuration from a file, an additional file, environment variables and CLI flags. It can contain global-only options. | The owner of the Renovate instance | `lib/workers/global/config/parse/` |
| `repositories[]` entry | An object entry in the global `repositories` array. It changes the configuration for one repository. | The owner of the Renovate instance | `lib/workers/global/index.ts`, `lib/workers/repository/init/merge.ts` |
| Inherited configuration | A file in an organization repository, by default `org-inherited-config.json` in `{{parentOrg}}/renovate-config`. | The organization | `lib/workers/repository/init/inherited.ts` |
| Preset | A reusable configuration object that `extends` refers to. | Renovate (internal presets) or any author | `lib/config/presets/` |
| Repository configuration | The configuration file in the repository, for example `renovate.json`. | The repository maintainers | `lib/workers/repository/init/merge.ts` |
| `force` | An object that the global configuration sets. `mergeChildConfig()` puts its values on top of each merge result. | The owner of the Renovate instance | `lib/config/utils.ts:L59` |

These terms have one meaning in this specification:

| Term | Meaning |
| --- | --- |
| option | One entry of the `options` array in `lib/config/options/index.ts`, or one manager option that `loadManagerOptions()` adds. |
| global-only option | An option with `globalOnly: true`. |
| scope | A value of `scopes`: `repo`, `packageRule`, `manager`, `updateType`, `vulnerabilityAlert`, `group` or `any`. |
| parent | A value of `parents`: `.` (the top level) or the name of an object that can contain the option, for example `hostRules`. |
| stage | A value of `stage`: `global`, `inherit`, `repository`, `package`, `branch` or `pr`. |
| mergeable | `mergeable: true`. A merge combines the parent value and the child value. A merge of other options replaces the parent value. |
| preset | A configuration object that a string in `extends` names. |

The clone defines 501 options:

- 379 static options in the `options` array. 113 of them are global-only.
- 122 manager options. `loadManagerOptions()` adds one for each of the 120 managers and 2 custom managers.

Appendix A gives the full catalogue and the method of the count.

Sources: renovate/lib/config/options/index.ts:L88, renovate/lib/config/options/index.ts:L4115-L4156, renovate/docs/usage/config-overview.md, renovate/lib/config/types.ts:L31-L32, https://docs.renovatebot.com/renovate-schema.json (accessed 2026-11-28), https://github.com/renovatebot/renovate/releases (accessed 2026-11-28).

## 3.2 Configuration sources and precedence

### 3.2.1 Order of precedence

The documentation gives this order, from the lowest to the highest precedence:

1. Default configuration.
2. Global configuration: file, then additional file, then environment, then CLI.
3. Inherited configuration.
4. Resolved presets that the configuration refers to.
5. Repository configuration.

A source with a higher number overrides a source with a lower number.
For a mergeable option, the values merge instead (Section 3.6).
The code adds these details to the documented order:

| Rule | Behavior | Source |
| --- | --- | --- |
| `globalExtends` | `parseConfigs()` resolves these presets immediately. It merges the file, environment and CLI configuration on top of them. Thus, `globalExtends` has a lower precedence than the other global sources. | `lib/workers/global/config/parse/index.ts:L129-L137` |
| `extends` in global configuration | Renovate does not resolve these presets during the global parse. `mergeRenovateConfig()` puts them before the `extends` of the repository file. Renovate resolves them together with the repository presets. | `lib/workers/repository/init/merge.ts:L637-L643` |
| `repositories[]` entry | Renovate resolves the entry and its presets. It merges the result on top of the global and inherited configuration, before the repository file. If an entry exists, Renovate resolves the global `extends` together with the entry, not with the repository file. | `lib/workers/repository/init/merge.ts:L519-L643` |
| `RENOVATE_X_STATIC_REPO_CONFIG_FILE` | The repository file configuration overrides the static file. The `extends` of the static file come first. | `lib/workers/repository/init/merge.ts:L806-L887` |
| `force` | Each `mergeChildConfig()` call returns `{ ...config, ...config.force }`. Thus, `force` values win over all later merges. | `lib/config/utils.ts:L59` |
| `forceCli` | Default `true`. Renovate copies the CLI configuration, without `token` and `hostRules`, into `force`. | `lib/workers/global/config/parse/index.ts:L143-L152` |

The documentation says that global `extends` presets "will take _higher_ precedence" than the other global configuration, because Renovate resolves them later.
The repository can also use `ignorePresets` on them.

Sources: renovate/docs/usage/config-overview.md:L9-L22, renovate/docs/usage/config-overview.md:L297-L312, renovate/lib/workers/global/config/parse/index.ts:L101-L141, renovate/lib/workers/repository/init/merge.ts:L494-L737, renovate/lib/config/utils.ts:L7-L60, https://docs.renovatebot.com/config-overview/ (accessed 2026-11-28).

### 3.2.2 Global configuration assembly

`parseConfigs(env, argv)` builds the global configuration in this order:

1. Get the default configuration (`defaults.getConfig()`).
2. Read the file configuration. The file is `RENOVATE_CONFIG_FILE`, or `config.js` in the current directory.
3. Read the additional file configuration. Renovate reads it only if `RENOVATE_ADDITIONAL_CONFIG_FILE` has a value.
4. Parse the CLI flags and then the environment variables.
5. Merge the file and the additional file. If both have `extends`, the result has the file `extends` first.
6. Merge the environment configuration on top. Then merge the CLI configuration on top.
7. Apply the GitHub Codespaces settings (`codespaces.setConfig()`).
8. If `globalExtends` is not empty, resolve it as the owner of the instance. Merge the combined configuration on top. Remove `globalExtends`.
9. Merge the result on top of the default configuration.
10. If `forceCli` is `true`, copy the CLI configuration into `force`. Remove `token` and `hostRules` from the copy.
11. If `privateKey` has no value, read it from the file `privateKeyPath`. Do the same for `privateKeyOld` and `privateKeyPathOld`. Register the keys for decryption and for log redaction. Remove them from the configuration.
12. If `detectGlobalManagerConfig` is `true`, merge the global manager configuration on top.
13. If `detectHostRulesFromEnv` is `true`, append host rules from the environment.
14. Add a slash at the end of `endpoint`.
15. If `autodiscover` is not `true`, set `forkProcessing` to `enabled`, unless it is `disabled`.
16. Delete the configuration files if `deleteConfigFile` or `deleteAdditionalConfigFile` is `true`. This applies only to files that an environment variable names.
17. If `autodiscover` is not `true`, set `onboardingNoDeps` to `enabled`, unless it is `disabled`.
18. Apply `secrets` and `variables` to the global configuration. Keep both objects for the repository step.
19. Apply `customEnvVariables` to the child process environment.
20. Store `configFileNames` for the repository file search. Remove it from the configuration.

These steps are a description of the code, not instructions for the reader.
After this, the global worker initializes the platform, validates presets and checks `secrets` and `variables`.
An invalid `secrets` or `variables` object stops the run.

```mermaid
flowchart LR
  F["File config<br/>RENOVATE_CONFIG_FILE or config.js"] --> M1["merge"]
  AF["Additional file<br/>RENOVATE_ADDITIONAL_CONFIG_FILE"] --> M1
  M1 --> M2["merge"]
  E["Environment<br/>RENOVATE_*"] --> M2
  M2 --> M3["merge"]
  C["CLI flags"] --> M3
  M3 --> M4["merge on top of globalExtends"]
  GE["globalExtends presets"] --> M4
  M4 --> M5["merge on top of defaults"]
  D["Default configuration"] --> M5
  M5 --> G["Global configuration"]
```

Sources: renovate/lib/workers/global/config/parse/index.ts:L101-L293, renovate/lib/workers/global/index.ts:L160-L200, renovate/lib/config/secrets.ts:L47-L52.

### 3.2.3 Repository configuration assembly

For each repository, `getRepositoryConfig()` copies the global configuration and adds `repository`, `parentOrg` and `topLevelOrg`.
A `repositories[]` object entry can set keys of `GlobalConfig.OPTIONS` directly. The list has 60 keys. One of them, `localDir`, is an internal variable and not an option.
The other keys of the entry go to `repositoryEntryConfig`.
Then `filterConfig(config, 'repository')` removes options with the stage `global` or `inherit`.

`getRepoConfig()` then runs three steps:

1. `mergeInheritedConfig()` (Section 3.5).
2. `checkOnboardingBranch()` (see Section 2).
3. `mergeRenovateConfig()`.

`mergeRenovateConfig()` runs these steps:

1. Find and parse the repository configuration file, unless `requireConfig` is `ignored` (Section 3.4).
2. If there is no file and `mode` is `silent`, use the result of `getOnboardingConfig()` as the repository configuration.
3. If `RENOVATE_X_STATIC_REPO_CONFIG_FILE` has a value, merge the repository configuration on top of that file.
4. Resolve the presets of the global `extends` separately. Renovate uses the result only to know which values the owner of the instance supplied.
5. If there is a `repositories[]` entry, resolve it with its presets. Renovate migrates the result. It validates the result only if the presets or the migration changed the entry. It applies the `npmrc`, secrets, variables and host rules (trusted) of the entry. Then it merges the entry on top.
6. Put the global `extends` before the repository `extends`.
7. Report a parse error of the file, if there is one.
8. Renovate migrates, massages and validates the repository configuration (`migrateAndValidate()`). An error stops the repository with `CONFIG_VALIDATION`.
9. Decrypt `encrypted` values. Apply `npmrc`.
10. Log the "shallow" configuration. This resolves all presets except internal presets.
11. Resolve all presets. Decrypt again, because presets can contain `encrypted` values.
12. Migrate the resolved configuration.
13. Validate the resolved configuration (Section 3.8).
14. Apply `npmrc`, `secrets`, `variables` and `hostRules`.
15. Merge the resolved configuration on top of the current configuration. Resolve presets one more time.
16. Filter `env` through `allowedEnv` and set it as the user environment. Remove `env`.

```mermaid
flowchart TB
  G["Global configuration<br/>(filtered to stage repository)"] --> I["Inherited configuration<br/>merged on top"]
  I --> R["repositories[] entry<br/>merged on top"]
  R --> P["Presets: global extends (if there is no entry),<br/>then repository extends"]
  P --> F["Repository file<br/>merged on top of its presets"]
  F --> X["Result, with force on top"]
```

Sources: renovate/lib/workers/global/index.ts:L61-L104, renovate/lib/workers/repository/init/config.ts:L7-L16, renovate/lib/workers/repository/init/merge.ts:L494-L737, renovate/lib/config/global.ts:L13-L78, renovate/lib/config/index.ts:L69-L92.

## 3.3 Global configuration inputs

### 3.3.1 Configuration file

`fileParser.getConfig()` reads the file that `RENOVATE_CONFIG_FILE` names. If the variable has no value, it reads `config.js`.
`getParsedContent()` selects the parser from the file name:

| File name or extension | Parser |
| --- | --- |
| `.renovaterc` (base name) | `parseJson()` (JSONC, then JSON5 fallback) |
| `.yaml`, `.yml` | `parseSingleYaml()` |
| `.json`, `.json5`, `.jsonc` | `parseJson()` |
| `.js`, `.cjs`, `.mjs`, `.ts`, `.cts`, `.mts` | ESM `import()`. For `.js` and `.ts`, a CommonJS `require()` fallback. The export can be a function. Renovate calls it. |
| other | Error `Unsupported file type` |

The file parser has these failure modes:

| Condition | Result |
| --- | --- |
| `RENOVATE_CONFIG_FILE` has a value and the file does not exist. | Fatal log, exit code 1. |
| `config.js` does not exist and the variable has no value. | Renovate continues without file configuration. |
| `SyntaxError` or `TypeError` | Fatal log `Could not parse config file`, exit code 1. |
| `ReferenceError` | Fatal log about unresolved variables, exit code 1. |
| Unsupported file type | Fatal log, exit code 1. |
| Other error, and `RENOVATE_CONFIG_FILE` has a value | Fatal log `Error parsing config file`, exit code 1. |

If the file sets `processEnv`, Renovate exports each string value to `process.env`.
It removes `processEnv` from the configuration.
Each global source goes through `migrateAndValidateConfig()`.
This function logs migration and validation results as warnings. It does not stop the run.

The additional file (`RENOVATE_ADDITIONAL_CONFIG_FILE`) has no default name.
Its parser has the same failure modes and the same `processEnv` rule.
If the variable names a file that does not exist, Renovate logs a fatal error and exits with code 1.
Each parse error of the additional file is fatal (exit code 1), because the variable always has a value there.
The documentation tells you not to name it `config.js`.
The development documentation says that the two variables need an explicit file extension.

The file parser reads `RENOVATE_CONFIG_FILE` from the raw environment, not from the environment that `ENV_PREFIX` normalizes. (Inference from `parse/index.ts:L109` and `parse/file.ts:L13`.)

Sources: renovate/lib/workers/global/config/parse/file.ts:L12-L74, renovate/lib/workers/global/config/parse/util.ts:L15-L109, renovate/lib/workers/global/config/parse/additional-config-file.ts:L12-L76, renovate/docs/usage/config-overview.md:L59-L84, renovate/docs/development/configuration.md.

### 3.3.2 Environment variables

`getEnvName(option)` gives the name of the variable of an option:

1. If `env` is `false`, the option has no variable.
2. If `env` is a string, that string is the name. No option in the clone uses a custom name.
3. Else, Renovate puts `_` before each upper-case letter of the name, changes the name to upper case and adds the prefix `RENOVATE_`.

For example, `prHourlyLimit` gives `RENOVATE_PR_HOURLY_LIMIT`.
104 static options have `env: false`.

`prepareEnv()` changes the environment before the parse, in this order:

1. If `ENV_PREFIX` has a value, replace that prefix with `RENOVATE_` in each variable name.
2. Rename the variables of promoted experimental options. Table 3-1 lists them.
3. Rename the variables of renamed options. Table 3-2 lists them.
4. Change old values of migrated options. `RENOVATE_RECREATE_CLOSED=true` becomes `RENOVATE_RECREATE_WHEN=always`, and `false` becomes `auto`. `RENOVATE_DEPENDENCY_DASHBOARD=true` or `false` becomes a JSON object with `enabled`.
5. Move the variables of the old flat Dependency Dashboard options into `RENOVATE_DEPENDENCY_DASHBOARD`. Keys that `RENOVATE_DEPENDENCY_DASHBOARD` already sets win.

Table 3-1. Promoted experimental variables:

| Old variable | Option |
| --- | --- |
| `RENOVATE_X_AUTODISCOVER_REPO_SORT` | `autodiscoverRepoSort` |
| `RENOVATE_X_AUTODISCOVER_REPO_ORDER` | `autodiscoverRepoOrder` |
| `RENOVATE_X_DOCKER_MAX_PAGES` | `dockerMaxPages` |
| `RENOVATE_X_DELETE_CONFIG_FILE` | `deleteConfigFile` |
| `RENOVATE_X_S3_ENDPOINT` | `s3Endpoint` |
| `RENOVATE_X_S3_PATH_STYLE` | `s3PathStyle` |
| `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL` | `mergeConfidenceEndpoint` |
| `RENOVATE_X_MERGE_CONFIDENCE_SUPPORTED_DATASOURCES` | `mergeConfidenceDatasources` |
| `RENOVATE_X_REPO_CACHE_FORCE_LOCAL` | `repositoryCacheForceLocal` (a value that is not empty becomes `true`) |

Table 3-2. Renamed environment keys:

| Old option name | New option name |
| --- | --- |
| `aliases` | `registryAliases` |
| `azureAutoComplete` | `platformAutomerge` |
| `gitLabAutomerge` | `platformAutomerge` |
| `mergeConfidenceApiBaseUrl` | `mergeConfidenceEndpoint` |
| `mergeConfidenceSupportedDatasources` | `mergeConfidenceDatasources` |
| `allowedPostUpgradeCommands` | `allowedCommands` |
| `baseBranches` | `baseBranchPatterns` |

`RENOVATE_CONFIG` holds a full configuration as a JSON5 string.
Renovate parses it first, migrates it and validates it.
A parse error is fatal (exit code 1).
Each other variable then overrides the value from `RENOVATE_CONFIG`.
For a mergeable option, `mergeEnvValue()` appends arrays and shallow-merges objects.

The env parser skips a variable with an empty value. Thus, the empty-string rules of the table below apply only to CLI flags.
The env parser converts each other value with the coercion of the option type:

| Type | Conversion |
| --- | --- |
| `boolean` | `true` or an empty string gives `true`. `false` gives `false`. Other values are an error. |
| `integer` | `parseInt()`. |
| `string` | The text `\n` becomes a line break. |
| `array` | An empty string gives `[]`. Else JSON5. If JSON5 fails, a comma-separated list with trimmed items. |
| `array` with `subType: object` | JSON5 only. A value that is not an array goes to the debug log, and Renovate ignores it. |
| `object` | An empty string gives `{}`. Else JSON5. A JSON5 error stops the parse. |

The env parser also has these special cases:

- `dryRun`: `true` becomes `full`. `false` and `null` remove the option.
- `requireConfig`: `true` becomes `required`, `false` becomes `optional`.
- `platformCommit`: `true` becomes `enabled`, `false` becomes `disabled`.
- `GITHUB_COM_TOKEN` or `RENOVATE_GITHUB_COM_TOKEN` adds a host rule for `github.com` with `hostType: github`.
- A code comment calls these old variables deprecated: `BITBUCKET_TOKEN`, `BITBUCKET_USERNAME`, `BITBUCKET_PASSWORD`, `GITHUB_ENDPOINT`, `GITHUB_TOKEN`, `GITLAB_ENDPOINT`, `GITLAB_TOKEN`, `VSTS_ENDPOINT`, `VSTS_TOKEN`. The env parser does not read them. It deletes them only from its own copy of the environment, not from `process.env`. The GitHub Codespaces step reads `GITHUB_TOKEN`: if `CODESPACES` is `true` and `token` has no value, `GITHUB_TOKEN` becomes `token`.

The documentation lists logging variables that Renovate reads before the configuration parse: `LOG_CONTEXT`, `LOG_FILE`, `LOG_FILE_FORMAT`, `LOG_FILE_LEVEL`, `LOG_FORMAT`, `LOG_LEVEL`.
Section 5.10 specifies them.
Variables that start with `RENOVATE_X_` are experimental and are not regular options.

Sources: renovate/lib/config/options/env.ts:L6-L18, renovate/lib/workers/global/config/parse/env.ts:L13-L395, renovate/lib/workers/global/config/parse/coersions.ts:L5-L42, renovate/lib/workers/global/config/parse/codespaces.ts:L6-L14, renovate/docs/usage/config-overview.md:L86-L147, renovate/docs/usage/getting-started/running.md:L182-L183, https://docs.renovatebot.com/self-hosted-experimental/ (accessed 2026-11-28).

### 3.3.3 CLI flags

`getCliName(option)` gives `--` and the name in kebab case, for example `--pr-hourly-limit`.
An option with `cli: false` has no flag.
147 static options and all 122 manager options have `cli: false`.

The CLI parser uses `commander`.
Each flag takes `<type>`, but a boolean flag takes `[boolean]`.
The same coercions as for environment variables apply.
Positional arguments become `repositories`.
`-v` and `--version` print the version.

Before the parse, `migrateArgs()` rewrites old flags.
Examples: `--endpoints=` becomes `--host-rules=`, `--aliases` becomes `--registry-aliases`, and `--recreate-closed=true` becomes `--recreate-when=always`.
It removes flags that start with `--git-fs`.
The CLI parser changes `dryRun` (`true` to `full`, `false` and `null` to `null`). It changes `requireConfig` (`true` to `required`, `false` to `optional`).

The documentation tells you to give a value to each flag, also to a boolean flag, and to use the `=` form.

Sources: renovate/lib/workers/global/config/parse/cli.ts:L13-L200, renovate/docs/usage/config-overview.md:L149-L161.

## 3.4 Repository configuration files

### 3.4.1 File names and search order

`lib/config/app-strings.ts` defines six patterns. `braceExpand()` expands them to 14 file names.
`detectConfigFile()` checks them in this order and stops at the first file that exists:

| Order | File name |
| --- | --- |
| 1-3 | `renovate.json`, `renovate.jsonc`, `renovate.json5` |
| 4-6 | `.github/renovate.json`, `.github/renovate.jsonc`, `.github/renovate.json5` |
| 7-9 | `.gitlab/renovate.json`, `.gitlab/renovate.jsonc`, `.gitlab/renovate.json5` |
| 10 | `.renovaterc` |
| 11-13 | `.renovaterc.json`, `.renovaterc.jsonc`, `.renovaterc.json5` |
| 14 | `package.json` (only if it has a `renovate` key) |

The global or inherited option `configFileNames` adds file names before this list.
The repository search calls `getConfigFileNames()` without a platform. Thus, it checks both the `.github/` and the `.gitlab/` names on all platforms.
With a platform argument, the function removes the `.github/` or `.gitlab/` names of other platforms.
For a platform other than `github`, `gitlab` and `local`, it then adds `.<platform>/renovate.json`, `.jsonc` and `.json5` at the end.
Only the validation of `onboardingConfigFileName` calls it with a platform.

Other rules:

- A `renovate` key in `package.json` is deprecated. Renovate logs a warning. A string value becomes `{ "extends": [value] }`.
- Renovate reads the configuration only from the default branch. It does not read the configuration of each base branch. `useBaseBranchConfig` (default `none`) changes this.
- The repository cache stores the name of the file that Renovate found.
- `onboardingConfigFileName` (default `renovate.json`) sets the name of the configuration file that Renovate proposes for a new repository. If the name is not in the list, Renovate uses the first name of the list.

Sources: renovate/lib/config/app-strings.ts:L6-L47, renovate/lib/workers/repository/init/merge.ts:L65-L189, renovate/lib/workers/repository/onboarding/common.ts, renovate/lib/config/validation.ts:L1178-L1195, renovate/docs/usage/configuration-options.md:L22-L52, https://docs.renovatebot.com/configuration-options/ (accessed 2026-11-28).

### 3.4.2 JSON, JSONC and JSON5 forms

`parseFileConfig()` parses the repository file and the inherited file:

| File | Steps | Errors |
| --- | --- | --- |
| `.json5` | `JSON5.parse()`. | `Invalid JSON5 (parsing failed)` |
| all other names | 1. Remove comments, and remove commas before `}` and `]`. 2. `json-dup-key-validator` checks the syntax. 3. It checks for duplicate keys. 4. `parseJson()` parses the original text. | `Invalid JSON (parsing failed)`, `Duplicate keys in JSON` |

`parseJson()` selects the parser from the file name:

- `.jsonc`: a JSONC parser.
- `.json5`: JSON5.
- Other names: JSONC. If JSONC fails, JSON5, with a warning that a later release removes this fallback.

The documentation says that Renovate supports JSONC in `.json` files and in files without an extension, for example `.renovaterc`.
It recommends a `.jsonc` file for comments.
An empty file becomes `{}`.
A parse error becomes a `CONFIG_VALIDATION` error for the repository.

Sources: renovate/lib/config/parse.ts:L9-L84, renovate/lib/util/common.ts:L78-L119, renovate/lib/workers/repository/init/merge.ts:L158-L200, renovate/docs/usage/configuration-options.md:L44-L49.

## 3.5 Inherited configuration

The inherited configuration lets an organization set defaults for its repositories.
Renovate looks for it before each repository only if `inheritConfig` is `true`.

| Option | Type | Default | Meaning |
| --- | --- | --- | --- |
| `inheritConfig` | boolean | `false` | Turn on the inherited configuration. |
| `inheritConfigRepoName` | string, template | `{{parentOrg}}/renovate-config` | The repository with the file. |
| `inheritConfigFileName` | string | `org-inherited-config.json` | The file name. |
| `inheritConfigStrict` | boolean | `false` | If `true`, an error when Renovate gets the file stops the repository (`CONFIG_INHERIT_NOT_FOUND`). |
| `inheritConfigTrusted` | boolean, experimental | `false` | If `true`, Renovate trusts the host rules of the file (option `inherited` of `hostRules.add()`). Then `allowInternal` is valid in the file. |

`mergeInheritedConfig()` runs these steps:

1. Compile `inheritConfigRepoName` as a template with `topLevelOrg`, `parentOrg` and `repository`.
2. Get the raw file through `platform.getRawFile()`. If the file is not there, continue without it.
3. Parse the file with `parseFileConfig()`. A parse error stops the repository (`CONFIG_INHERIT_PARSE_ERROR`).
4. Validate the file as `inherit`. An error stops the repository with `CONFIG_VALIDATION`. The error names the inherited file, not the repository.
5. If the file sets `configFileNames`, store it for the repository file search.
6. Decrypt `encrypted` values.
7. Remove global-only options, but keep options with `inheritConfigSupport`.
8. If the file has `extends`, resolve the presets, validate again, decrypt again and remove global-only options again.
9. Apply the global `secrets` and `variables`.
10. Register the host rules.
11. Move the 11 inheritable options into `InheritConfig`. Merge the rest on top of the configuration.

These 13 options have `inheritConfigSupport: true`: `allowInternal`, `bbUseDevelopmentBranch`, `configFileNames`, `configValidationError`, `onboarding`, `onboardingAutoCloseAge`, `onboardingBranch`, `onboardingCommitMessage`, `onboardingConfig`, `onboardingConfigFileName`, `onboardingNoDeps`, `onboardingPrTitle`, `requireConfig`.
`InheritConfig.OPTIONS` holds 11 of them. It does not hold `allowInternal` and `configValidationError`.

`getInheritedOrGlobal(key)` returns the inherited value if the file sets it, else the global value.
One exception applies: an inherited `onboardingAutoCloseAge` cannot be higher than the global value.

The documentation adds these rules:

- The inherited configuration overrides the global configuration.
- The documentation says that a global-only setting in the inherited configuration "will result in an error" (`config-overview.md:L194`). The code does not agree. `validateConfig('inherit', ...)` gives a warning, and `removeGlobalConfig()` removes the key (Section 3.7.2).
- A repository cannot use `ignorePresets` for presets inside the inherited configuration, because Renovate resolves the inherited configuration first.
- `{{parentOrg}}` is the project on Azure DevOps and the workspace on Bitbucket.
- The documentation recommends shared presets in place of the inherited configuration where possible.

Sources: renovate/lib/workers/repository/init/inherited.ts:L29-L222, renovate/lib/config/inherit.ts, renovate/lib/util/common.ts:L125-L145, renovate/lib/config/index.ts:L52-L67, renovate/lib/config/options/index.ts:L976-L1017, renovate/docs/usage/config-overview.md:L162-L211.

## 3.6 Merge semantics and mergeability

`mergeChildConfig(parent, child)` is the merge function of the configuration model.
It runs these steps:

1. If `child` is empty, return `parent`.
2. Clone both objects. Spread `child` over `parent`. A key of `child` replaces the same key of `parent`.
3. If `isVulnerabilityAlert` is `true`, keep the highest `vulnerabilitySeverity` of the two objects.
4. For each mergeable option where both values are truthy, combine the values:
   - `constraints`: a shallow merge of the two objects.
   - an `array` option: the parent array, then the child array.
   - other types: a recursive `mergeChildConfig()` of the two values.
5. Return the result with `force` spread on top.

Consequences:

- A child array of a mergeable option adds to the parent array. An empty child array (`[]`) is truthy in JavaScript. Thus, it does not clear the parent array. (Inference from `utils.ts:L31-L35`.)
- A child value of a non-mergeable option replaces the parent value.
- The documentation says that options with `type=string` are never mergeable. But four string options have `mergeable: true`: `matchCurrentAge`, `matchCurrentValue`, `matchCurrentVersion`, `matchNewValue`. `applyPackageRules()` removes `match*` keys before it merges a rule. Thus, this flag has no effect there. (Inference.)

57 static options and all 122 manager options are mergeable.
The static mergeable options are:

```text
addLabels, additionalReviewers, allowedEnv, commitTrailers, constraints, constraintsVersioning
customDatasources, customManagers, dependencyDashboard, description, digest, force
group, hostRules, ignoreDeps, lockFileMaintenance, logLevelRemap, major
managerFilePatterns, matchBaseBranches, matchCategories, matchConfidence, matchCurrentAge, matchCurrentValue
matchCurrentVersion, matchDatasources, matchDepNames, matchDepTypes, matchJsonata, matchManagers
matchNewValue, matchPackageNames, matchRegistryUrls, matchRepositories, matchSourceUrls, matchUpdateTypes
minor, onboardingConfig, packageRules, patch, pin, pinDigest
postUpdateOptions, prBodyDefinitions, prBodyHeadingDefinitions, prBodyNotes, productLinks, registryAliases
replacement, rollback, secrets, statusCheckNames, statusCheckWhen, suppressNotifications
toolSettings, variables, vulnerabilityAlerts
```

Other merge rules:

- Presets: `resolveConfigPresets()` merges the presets of `extends` from left to right. Then it merges the configuration that contains `extends` on top. Thus, a later preset wins over an earlier one, and the raw configuration wins over all its presets.
- `description`: `resolveConfigPresets()` collects the descriptions of the presets. `overrideDescription` replaces them.
- `env`: `env` is not mergeable. A code comment in `merge.ts` says that a merge replaces `env` as a whole.
- `packageRules`: all rules that match apply in order. A later rule overrides an earlier rule for the same option (Section 3.11).

Sources: renovate/lib/config/utils.ts:L7-L60, renovate/lib/config/presets/index.ts:L236-L310, renovate/lib/util/package-rules/index.ts:L48-L158, renovate/docs/usage/configuration-options.md:L8-L20, renovate/docs/usage/config-overview.md:L21-L22, renovate/lib/workers/repository/init/merge.ts:L282.

## 3.7 Option metadata

### 3.7.1 Fields of an option

`RenovateOptionBase` and its subtypes define these fields:

| Field | Type | Effect |
| --- | --- | --- |
| `name` | string | The key in the configuration. |
| `description` | string | The text for the documentation and the schema. |
| `type` | `string`, `boolean`, `integer`, `array`, `object` | The value type. The validator and the coercions use it. |
| `subType` | `string`, `object`, `number` | The item type of an array. |
| `default` | any | The default value. See Section 3.7.4. |
| `globalOnly` | boolean | Only the global configuration can set the option. |
| `inheritConfigSupport` | boolean | The inherited configuration can also set the global-only option. |
| `stage` | stage | The last stage that keeps the option. `filterConfig()` removes the option before each later stage. See Section 3.7.3. |
| `scopes` | scope array | The kinds of objects that allow the option. |
| `parents` | parent array | The named objects that allow the option. |
| `mergeable` | boolean | See Section 3.6. |
| `allowedValues` | string array | The validator accepts only these values. |
| `suggestedValues` | string array | Values for editor completion in the schema. The list is not complete. |
| `allowString` | boolean | `massageConfig()` changes a string to a one-item array. |
| `cli` | boolean | `false` removes the CLI flag. |
| `env` | `false` or string | `false` removes the variable. A string sets a custom name. |
| `freeChoice` | boolean | The validator does not check the child keys of the object. |
| `patternMatch` | boolean | The values are regex or glob patterns. The validator checks them. |
| `supportsTemplating` | boolean | The value is a Handlebars template. The validator parses it. |
| `allowNegative` | boolean | An integer can be negative. |
| `nullable` | boolean | The value can be `null`, also if the default is not `null`. |
| `format` | `regex` | The value is a regular expression. |
| `experimental`, `experimentalDescription`, `experimentalIssues` | | The option is experimental. |
| `deprecationMsg` | string | The validator adds a deprecation warning. |
| `advancedUse` | boolean | The documentation marks the option for advanced use. |
| `requiresCheckAtTrustBoundary` | boolean | Renovate must check the option again after it resolves the full configuration and before it applies the value. A failure is a security error. `env` and `hostRules` have this flag. The type comment states this rule. In the clone, only the documentation generator reads the flag. |
| `supportedManagers`, `supportedPlatforms`, `supportedDatasources` | string array | The modules that support the option. Absent means all. |
| `requiredIf` | object array | Sibling conditions that make the option necessary. Only `fileFormat` uses it (if `customType` is `jsonata`). |
| `autogenerated` | `manager` | The option comes from `defaultConfig` of a manager. |

The flag counts in the static options are: 25 `experimental`, 7 with `deprecationMsg`, 53 `supportsTemplating`, 25 `patternMatch`, 13 `inheritConfigSupport`.

Sources: renovate/lib/config/types.ts:L677-L874, renovate/lib/config/massage.ts, renovate/lib/config/options/index.ts, renovate/lib/config/index.ts:L69-L92, renovate/tools/docs/config.ts:L143.

### 3.7.2 Global-only options and repository options

Global-only options control the instance: platform, authentication, autodiscovery, caches, the binary source, security allowlists and the defaults of the `onboarding*` options.
Section 5.5 specifies them.

The model enforces the separation in these places:

| Place | Behavior |
| --- | --- |
| `validateConfig('repo' or 'inherit', ...)` | A global-only key gives a warning (topic `Error`): `The "<key>" option is a global option reserved only for Renovate's global configuration and cannot be configured within a repository's config file.` |
| Exception in `isFalseGlobal()` | `token`, `username` and `password` inside `hostRules` are not global options there. |
| Exception for `inherit` | Options with `inheritConfigSupport` are valid in the inherited configuration. |
| `removeGlobalConfig()` | The inherited step removes global-only options, but keeps the inheritable ones. |
| `GlobalConfig.set()` | The repository worker moves the 60 keys of `GlobalConfig.OPTIONS` into a static store. One key, `localDir`, is an internal variable. `GlobalConfig.get()` reads the keys. A code comment says that the list does not hold all global-only options yet (#9603). |
| `filterConfig(config, 'repository')` | Removes options with the stage `global` or `inherit` from each repository configuration. |
| `extends` validation | A repository or inherited configuration cannot extend a `global:` preset. This is an error. |

The global validator also checks some values:

- An `onboardingConfigFileName` that is not a known file name gives a warning (topic `Error`).
- A `reportType` of `s3` or `file` without `reportPath` gives an error.
- A global-only value of the wrong type gives a warning, not an error.

Sources: renovate/lib/config/validation.ts:L337-L349, renovate/lib/config/validation.ts:L498-L508, renovate/lib/config/validation.ts:L1138-L1360, renovate/lib/config/validation-helpers/utils.ts:L69-L82, renovate/lib/config/global.ts:L11-L122, renovate/lib/config/index.ts:L52-L92.

### 3.7.3 Stages

The stage order is `global`, `inherit`, `repository`, `package`, `branch`, `pr`.
`filterConfig(input, targetStage)` removes each option whose stage comes before `targetStage`.
An option without a stage stays.

| Stage | Static options | Use |
| --- | --- | --- |
| `global` | 18 | Removed from the repository configuration (`filterConfig(..., 'repository')` in `getRepositoryConfig()`). |
| `inherit` | 0 | No option uses this stage. |
| `repository` | 51 | Removed from each update of a branch (`filterConfig(update, 'branch')` in `flatten.ts`). |
| `package` | 51 and all 122 manager options | Removed from each update of a branch. |
| `branch` | 10 | Kept in the updates of a branch. |
| `pr` | 1 (`changelogUrl`) | Kept. |
| none | 248 | Always kept. |

Sources: renovate/lib/config/index.ts:L69-L92, renovate/lib/workers/global/index.ts:L104, renovate/lib/workers/repository/updates/flatten.ts:L303, renovate/lib/config/types.ts:L31-L32.

### 3.7.4 Scopes, parents and defaults

`configScopes` has seven scopes.
`getAllowedParents()` expands them to parent objects:

| Scope | Parents |
| --- | --- |
| `repo` | `.` (the top level of a repository, global, inherited or preset configuration) |
| `packageRule` | `packageRules` |
| `manager` | each manager and custom manager object, for example `npm` |
| `updateType` | `major`, `minor`, `patch`, `pin`, `digest`, `pinDigest`, `lockFileMaintenance`, `rollback`, `replacement` |
| `vulnerabilityAlert` | `vulnerabilityAlerts` |
| `group` | `group` |
| `any` | `.`, all named parents, all managers and all update types |

Two scope sets are common:

- `sharedScopes`: `repo`, `packageRule`, `manager`, `updateType`, `vulnerabilityAlert`, `group`. Renovate reads these options wherever it applies configuration for one update. 104 static options use this set.
- `lookupScopes`: `repo`, `packageRule`, `manager`, `vulnerabilityAlert`. Renovate reads these options during the lookup of a dependency. Renovate does not know the update type and the group yet at that time. 32 static options have exactly this set: 23 use the constant, and 9 list the four scopes literally. 4 more options use `[...lookupScopes, 'updateType']`.

The named parents are `bumpVersions`, `customDatasources`, `customManagers`, `dependencyDashboard`, `group`, `hostRules`, `logLevelRemap`, `packageRules`, `postUpgradeTasks`, `toolSettings` and `vulnerabilityAlerts`.
The TypeScript type `ConfigurableOption` makes `scopes` or `parents` necessary for an option that is not global-only.
If an option has neither, the validator accepts it in any object. Issue #43020 tracks the removal of this case.

The validator uses the parents in two checks:

- If a parent does not allow a key, the validator gives a warning: `"<key>" can't be used <location>, as it can only be used <locations>.` The validator does not run this check for presets.
- A manager object or `env` inside another object gives an error. They are valid only at the top level, in `onboardingConfig` and in a `repositories[]` entry.

`getConfig()` in `defaults.ts` builds the default configuration.
It adds an option only if `getAllowedParents()` returns nothing or a list with `.`. The scopes `repo` and `any` add `.`.
If `default` is absent, `getDefault()` gives `true` for a boolean, `[]` for an array and `null` for other types.
For example, `onboarding` has no `default`. Thus, its default is `true`.

Renovate also publishes three JSON schemas, which a script generates from the options:

| Schema | Content |
| --- | --- |
| `renovate-schema.json` | Repository options. |
| `renovate-inherited-schema.json` | Repository options and inheritable options. |
| `renovate-global-schema.json` | All options: repository options and global-only options. |

Sources: renovate/lib/config/types.ts:L558-L676, renovate/lib/config/options/scopes.ts:L1-L119, renovate/lib/config/defaults.ts:L10-L33, renovate/lib/config/validation.ts:L311-L322, renovate/lib/config/validation.ts:L393-L417, renovate/tools/generate-schema.ts:L16-L28, renovate/tools/docs/schema.ts:L467-L505, renovate/docs/usage/json-schema.md, https://docs.renovatebot.com/json-schema/ (accessed 2026-11-28).

## 3.8 Validation

### 3.8.1 The validator

`validateConfig(configType, config, isPreset?, parentPath?, parentOptionName?)` returns `{ errors, warnings }`.
`configType` is `global`, `inherit` or `repo`.
Each message has a `topic` and a `message`.
The validator walks the object recursively. It runs these checks for each key, in this order:

| Order | Check | Result |
| --- | --- | --- |
| 1 | Key `__proto__` | Error, topic `Security`. |
| 2 | A manager object or `env` inside another object | Error. |
| 3 | A global-only key: `global` runs the global checks. Other types give a warning, with the exceptions of Section 3.7.2. | See Section 3.7.2. |
| 4 | `registryUrls` or `defaultRegistryUrls` at the top level | Warning. |
| 5 | Deprecated option (`deprecationMsg`, or `branchName`, `commitMessage`, `prTitle`) | Warning, topic `Deprecation`. |
| 6 | Template parse of a `supportsTemplating` option | Error `Invalid template in config path`. |
| 7 | Parent check (Section 3.7.4) | Warning. |
| 8 | Unknown key | Error `Invalid configuration option: <path>`. |
| 9 | `schedule`, `timezone` | Error for an invalid schedule or time zone. |
| 10 | Regex syntax of `allowedVersions`, `matchCurrentVersion`, `matchCurrentValue`, `matchNewValue` | Error. |
| 11 | Type checks for `boolean`, `integer`, `array`, `string`, `object` | Error. |
| 12 | `patternMatch` arrays: `*` or `**` with other patterns, regex syntax | Error. |
| 13 | `extends`: `global:` presets outside the global configuration, `group:` presets inside `packageRules`, the `:timezone()` argument, preset syntax | Error, or warning for `group:`. |
| 14 | `packageRules` content (Section 3.11.6) | Error or warning. |
| 15 | `customManagers` content (Section 3.14) | Error. |
| 16 | `match*` selectors outside a `packageRules` entry | Error. |
| 17 | `env` keys against `allowedEnv`, `env` values must be strings | Error. |
| 18 | `statusCheckNames`, `statusCheckWhen`, `customDatasources`, `installTools`, `constraints`, `constraintsVersioning` keys and values | Error. These findings are warnings: an unknown tool in `installTools`, an unknown constraint name and an invalid tool version in `constraints`. |
| 19 | `hostRules`: a `matchHost` with `://` must be a valid URL, an empty `matchHost` is not valid, `allowInternal` only from the owner, `headers` against `allowedHeaders` | Error. At the top level, `allowInternal` and `headers` errors have the topic `Security`. |
| 20 | JSONata syntax of `matchJsonata` | Error. |
| 21 | `allowedValues` | Error. |

The validator sorts the errors and the warnings by topic and then by message.
The validator ignores these keys: `$schema`, `headers`, `depType`, `npmToken`, `packageFile`, `forkToken`, `repository`, `vulnerabilityAlertsOnly`, `vulnerabilityAlert`, `isVulnerabilityAlert`, `vulnerabilityFixVersion`, `copyLocalLibs`, `prBody`, `minimumConfidence`.

Sources: renovate/lib/config/validation.ts:L98-L113, renovate/lib/config/validation.ts:L287-L1136, renovate/lib/config/validation-helpers/regex-glob-matchers.ts:L13-L42.

### 3.8.2 When validation runs

| Point | `configType` | Effect of an error | Source |
| --- | --- | --- | --- |
| Each global source (file, additional file, `RENOVATE_CONFIG`) | `global` | Renovate logs it as a warning and continues. | `parse/util.ts:L15-L42` |
| Inherited file and its resolved presets | `inherit` | The repository stops with `CONFIG_VALIDATION`. | `inherited.ts:L127-L134`, `L181-L194` |
| `repositories[]` entry after preset resolution | `repo` | Security findings stop the repository. Other errors stop it only if `configValidationError` is `true`. Renovate skips this check if the presets and the migration changed nothing. | `merge.ts:L597-L607` |
| Repository file (`migrateAndValidate()`) | `repo` | The repository stops with `CONFIG_VALIDATION`. The error names the file. If `repoIsOnboarded` is not `true`, the warnings go to `config.warnings`. | `migrate-validate.ts`, `merge.ts:L645-L658` |
| Fully resolved repository configuration | `repo` | Topic `Security` always stops the repository. Other errors stop it only if `configValidationError` is `true`. Renovate removes the values that the owner supplied before this check. | `merge.ts:L236-L277`, `L688-L699` |
| Static repository file (`RENOVATE_X_STATIC_REPO_CONFIG_FILE`) | `repo` | Renovate logs the result at `info` level. A read error is fatal. | `merge.ts:L806-L870` |

`configValidationError` is global-only and inheritable. Its default is `false`.
Section 2 specifies how Renovate reports a `CONFIG_VALIDATION` error in the repository.

Sources: renovate/lib/workers/repository/init/merge.ts:L215-L277, renovate/lib/workers/repository/init/merge.ts:L494-L737, renovate/lib/workers/repository/init/inherited.ts:L115-L200, renovate/lib/config/migrate-validate.ts, renovate/lib/config/options/index.ts:L4034-L4042.

### 3.8.3 `renovate-config-validator`

The npm package has a second binary, `renovate-config-validator` (`dist/config-validator.js`).

| Argument or option | Effect |
| --- | --- |
| `[config-files...]` | Validate these files. By default, the validator treats them as global configuration. |
| `--no-global` | Treat the named files as repository configuration. |
| `--strict` | Also fail if a file needs migration. |
| `--migrate` | Write the migrated configuration back to the file. Only `.json`, `.jsonc`, `.json5` and `.renovaterc` files. It keeps comments in JSON and JSONC, but loses them in JSON5. |
| `-v`, `--version` | Print the version. |

Without file arguments, the validator runs these steps:

1. Read the global configuration from the environment and `config.js`. It does not read CLI flags.
2. Validate each repository file name of Section 3.4.1, except `package.json`, as `repo`.
3. Validate `package.json` > `renovate` as `repo`, and each `package.json` > `renovate-config` entry as a `repo` preset.
4. Validate `RENOVATE_CONFIG_FILE` or `config.js` as `global`.

The exit code is 1 in these cases:

- A file does not exist.
- The validator cannot parse a file.
- A file has errors or warnings.

With `--strict`, it is also 1 if a migration is necessary and the validator did not apply it.
An unexpected error gives exit code 99.
If RE2 is not available, the validator warns that the regex check can be inaccurate.

Relative preset references fail only at run time. The validator accepts them in any file.
Renovate also validates a branch named `{{branchPrefix}}reconfigure`, by default `renovate/reconfigure`.
It sets a status check on the branch and comments on an open pull request of that branch.

Sources: renovate/package.json:L6-L9, renovate/lib/config-validator.ts, renovate/docs/usage/config-validation.md, renovate/docs/usage/config-presets.md (relative references), https://docs.renovatebot.com/config-validation/ (accessed 2026-11-28).

## 3.9 Configuration migration

### 3.9.1 Migration algorithm

`migrateConfig(config, parentKey?)` returns `{ isMigrated, migratedConfig }`.
It runs `MigrationsService.run()` and then generic rules.

`MigrationsService` has three lists. It applies at most one migration to each key:

| List | Count | Examples |
| --- | --- | --- |
| `removedProperties` | 20 | `deepExtract`, `gitFs`, `lazyGrouping`, `statusCheckVerify`, `supportPolicy`, `yarnMaintenanceBranchName` |
| `renamedProperties` | 25 | `regexManagers` to `customManagers`, `baseBranches` to `baseBranchPatterns`, `masterIssue` to `dependencyDashboard`, `aliases` to `registryAliases`, `versionScheme` to `versioning` |
| `customMigrations` | 58 | `ExtendsMigration`, `PackageRulesMigration`, `ScheduleMigration`, `FileMatchMigration`, `DependencyDashboardMigration`, `RecreateClosedMigration` |

After the service, `migrateConfig()` applies these generic rules to each key:

| Rule | Change |
| --- | --- |
| Old template fields | `{{baseDir}}` to `{{packageFileDir}}`, `{{lookupName}}` to `{{packageName}}`, `{{depNameShort}}` to `{{depName}}`, `{{semanticPrefix}}` at the start of a value to the `semanticCommitType` and `semanticCommitScope` template. |
| Old template names | `fromVersion` to `currentVersion`, `newValueMajor` and `newVersionMajor` to `newMajor`, `newValueMinor` and `newVersionMinor` to `newMinor`, `toVersion` to `newVersion`. |
| Boolean for an object option | `true` or `false` becomes `{ "enabled": <value> }`. |
| String for a boolean option | `"true"` and `"false"` become booleans. |
| One-item array for a string option | The item becomes the string. |
| Objects in arrays and nested objects | Migrated recursively. |
| Language objects | `docker`, `dotnet`, `golang`, `java`, `js`, `node`, `php`, `python`, `ruby`, `rust` become a `packageRules` entry with `matchCategories: [<language>]`. Renovate adds it at the start of `packageRules`. |
| Nested `packageRules` | Each sub-rule becomes a separate rule. `mergeChildConfig()` merges the parent rule into it. |
| `pip-compile.managerFilePatterns` | A pattern that ends in `.in` ends in `.txt`. |
| `gradle-lite` | `gradle-lite` in `matchManagers` becomes `gradle`. A `gradle-lite` object merges into the `gradle` object. |

`isMigrated` is `true` if the result differs from the input.
If the result differs, `migrateConfig()` runs again on the result.

Sources: renovate/lib/config/migration.ts:L35-L253, renovate/lib/config/migrations/migrations-service.ts:L70-L266, renovate/lib/config/migrations/custom/ (directory).

### 3.9.2 Where migration runs

Renovate migrates the configuration at these points:

- Each global source, in `migrateAndValidateConfig()`.
- Each preset, in `getPreset()`, before `massageConfig()`.
- The repository file, the `repositories[]` entry and the resolved repository configuration, in `mergeRenovateConfig()`.
- Each `packageRules` entry during validation.

The environment and CLI parsers have their own value migrations (Section 3.3).
`removedPresets` maps old preset names to new names, or to `null` for a removed preset. Examples: `config:base` to `config:recommended`, `:masterIssue` to `:dependencyDashboard`, and each `regexManagers:` preset to the `customManagers:` preset of the same name.
The global option `migratePresets` maps preset names to other names. `ExtendsMigration` applies it.

Sources: renovate/lib/workers/global/config/parse/util.ts:L15-L42, renovate/lib/config/presets/index.ts:L209-L218, renovate/lib/workers/repository/init/merge.ts:L583-L589, renovate/lib/workers/repository/init/merge.ts:L679-L684, renovate/lib/config/validation.ts:L588-L590, renovate/lib/config/presets/common.ts:L1-L53, renovate/lib/config/migrations/custom/extends-migration.ts:L32-L39.

### 3.9.3 Migration pull requests

`configMigration` (experimental, default `false`) controls migration pull requests.
The documentation gives these cases:

| Case | Behavior |
| --- | --- |
| No migration necessary | No action. |
| Necessary, `configMigration: true` | Renovate creates a migration pull request. The Dependency Dashboard links it. |
| Necessary, `configMigration: false` | The Dependency Dashboard shows a checkbox. A user selects it to get the pull request. |
| Necessary, and there is a closed migration pull request | The dashboard shows a checkbox. After a selection, Renovate deletes the old branch, creates a new pull request and links it. |

The `--migrate` option of the validator also applies migrations (Section 3.8.3).

Sources: renovate/lib/config/presets/index.ts:L114-L218, renovate/lib/config/presets/common.ts, renovate/lib/workers/global/config/parse/util.ts:L15-L42, renovate/docs/usage/config-migration.md, renovate/lib/config/options/index.ts:L413-L423, https://docs.renovatebot.com/config-migration/ (accessed 2026-11-28).

## 3.10 Presets

### 3.10.1 Preset reference syntax

`parsePreset(input)` reads a preset string from left to right:

1. A source prefix sets the source. Table 3-3 lists the prefixes.
2. A string that starts with `./`, `../` or `/` is a relative reference.
3. An `http://` or `https://` URL is an HTTP preset.
4. A string with `/` that does not start with `@` or `:` is a `local` preset.
5. Else the source is `npm`.
6. A `(...)` at the end holds parameters.
7. A name that starts with an internal group name and `:` is an internal preset. A name that starts with `:` is in the `default` group.

Table 3-3. Preset sources:

| Form | Source | Example | Resolves to |
| --- | --- | --- | --- |
| `github>owner/repo` | `github` | `github>abc/foo` | `default.json` in `https://github.com/abc/foo` |
| `gitlab>owner/repo` | `gitlab` | `gitlab>abc/foo:xyz` | `xyz.json` in `https://gitlab.com/abc/foo` |
| `gitea>owner/repo` | `gitea` | `gitea>abc/foo#1.2.3` | `default.json` at tag `1.2.3` on `https://gitea.com` |
| `forgejo>owner/repo` | `forgejo` | `forgejo>abc/foo` | `default.json` in `https://codeberg.org/abc/foo` |
| `local>owner/repo`, or `owner/repo` | `local` | `local>abc/foo//path/xyz` | `path/xyz.json` on the current platform and `endpoint` |
| `./x`, `../x`, `/x` | `relative` | `./system/registries` | A file in the same preset repository, at the same tag |
| `http(s)://...` | `http` | `https://my.server/default.json` | The response of the URL |
| `npm>@scope/name`, `@scope`, `@scope/name`, `name` | `npm` (deprecated) | `fastcore` | The `renovate-config` field of the npm package `renovate-config-fastcore` |
| `group:name`, `:name` | `internal` | `:dependencyDashboard` | A preset inside Renovate |

The clone has no `bitbucket>` prefix.
For Bitbucket, use `local>`: the `local` source uses the platform of the instance.

Other syntax rules:

| Part | Syntax | Rule |
| --- | --- | --- |
| Preset name | `:name` after the repository | The file `name.json`. A name with `.json`, `.json5` or `.jsonc` keeps its extension. |
| Sub-preset | `:file/sub` | The key `sub` in the file. |
| Path | `//path/name` | A file in a subdirectory. A path and a sub-preset cannot go together (`PRESET_PROHIBITED_SUBPRESET`). |
| Tag | `#tag` | A Git tag. Without a tag, Renovate uses the default branch. |
| Default file | no name | `default.json`. If it does not exist, `renovate.json` with a deprecation warning. |
| Parameters | `(a,b)` | See Section 3.10.3. |

The `local` source selects a resolver from `platform`:

| Platform | Resolver |
| --- | --- |
| `forgejo`, `gitea`, `github`, `gitlab` | The preset source of the same name, with `endpoint`. |
| `azure`, `bitbucket`, `bitbucket-server`, `gerrit` | `local/common.ts`, through the platform API. |
| `codecommit`, `local`, `scm-manager` | Not supported. The error says that the platform does not support local presets. |

Relative references work only inside presets from `github`, `gitlab`, `gitea`, `forgejo` and `local`.
Renovate rewrites them to absolute references with the source, repository and tag of the parent preset.
They cannot have a `#tag`, a sub-preset or a template in the path.
They are not valid in a repository file, an inherited file or `globalExtends` (`PRESET_RELATIVE_NO_PARENT`).

Sources: renovate/lib/config/presets/parse.ts:L1-L218, renovate/lib/config/presets/util.ts:L18-L93, renovate/lib/config/presets/local/index.ts:L17-L66, renovate/lib/config/presets/index.ts:L50-L58, renovate/docs/usage/config-presets.md, https://docs.renovatebot.com/config-presets/ (accessed 2026-11-28).

### 3.10.2 Preset resolution

`resolveConfigPresets(inputConfig, baseConfig?, ignorePresets?, existingPresets = [], mergeInternalPresets = true)` runs these steps:

1. Use the `ignorePresets` argument. If it is empty, use `inputConfig.ignorePresets`.
2. Compile each `extends` string as a template with an empty input (Section 3.12).
3. For each preset, from left to right:
   1. Skip it if it is in `existingPresets` (a cycle) or in `ignorePresets`.
   2. Get it with `getPreset()`.
   3. Resolve its own `extends` recursively.
   4. Merge it on top of the presets before it.
4. Merge `inputConfig` on top. Remove `extends` and `ignorePresets`.
5. If `overrideDescription` is not empty, replace `description` with it.
6. Resolve each nested object and each object in an array. `content` and `onboardingConfig` stay unresolved.

`getPreset(preset)` runs these steps:

1. Follow `removedPresets`. A `null` entry gives `{}`.
2. Parse the reference. A relative reference without a parent is an error.
3. Get the preset: an internal preset from `internal/index.ts`, or another preset from its source. Use the cache.
4. Apply the parameters.
5. Remove `description` if the preset has only `description` and `extends`, or only `description` and `matchPackageNames`.
6. Migrate and massage the preset.
7. For a repository-hosted source, rewrite relative references to absolute references.

Cache: by default, Renovate keeps presets in the memory cache. `initRepo()` creates a new memory cache for each repository.
If `presetCachePersistence` is `true`, it uses the package cache, namespace `preset`, with a TTL of 15 minutes.
A `cacheTtlOverride` entry for the namespace replaces the 15 minutes.
Renovate does not cache internal presets. It reads them from `internal/index.ts` each time.

Errors become `CONFIG_VALIDATION` errors with these messages:

| Internal error | `validationError` text |
| --- | --- |
| `PRESET_DEP_NOT_FOUND` | `Cannot find preset's package (<preset>)` |
| `PRESET_RENOVATE_CONFIG_NOT_FOUND` | `Preset package is missing a renovate-config entry (<preset>)` |
| `PRESET_NOT_FOUND` | `Preset name not found within published preset config (<preset>)` |
| `PRESET_INVALID` | `Preset is invalid (<preset>)` |
| `PRESET_PROHIBITED_SUBPRESET` | `Sub-presets cannot be combined with a custom path (<preset>)` |
| `PRESET_INVALID_JSON` | `Preset is invalid JSON (<preset>)` |
| `PRESET_RELATIVE_NO_PARENT` | `Relative preset reference cannot be resolved (<preset>). ...` |
| `HOST_BLOCKED` | `Preset host is blocked by this Renovate instance (<preset>). ...` |
| other | `Preset caused unexpected error (<preset>)` |

For a nested preset, the text adds a note to contact the preset author.
`ExternalHostError` and `PLATFORM_RATE_LIMIT_EXCEEDED` pass through without a change.

A preset from an internal host needs a grant from the owner of the instance.
The grant is a `hostRules` entry with `allowInternal: true`, scoped by `hostType` or by a URL-prefix `matchHost`.

Sources: renovate/lib/config/presets/index.ts:L60-L462, renovate/lib/config/presets/util.ts:L8-L16, renovate/lib/util/cache/package/index.ts:L38-L46, renovate/lib/util/cache/package/ttl.ts:L11-L18, renovate/docs/usage/config-presets.md (HTTP presets).

### 3.10.3 Preset parameters and templates

A reference can end with a parameter list, for example `:labels(dependencies,devops)`.
Renovate splits the list at commas and trims each value.
Then `replaceArgs()` replaces `{{arg0}}`, `{{arg1}}` and the other indexes in all strings of the preset.
`{{args}}` holds the full raw text between the parentheses.
Use `{{args}}` for a value with a comma.
Parameters are strings without quotes.

`resolveConfigPresets()` compiles each `extends` string as a Handlebars template before the parse.
The documentation example uses `local>renovate/presets#{{ env.GITLAB_REF }}`.
The input object is empty. Thus, the template can read `env`, `renovateVersion` and the global configuration, through the field filter of Section 3.12. `customEnvVariables` can add variables to `env`.

Sources: renovate/lib/config/presets/index.ts:L62-L112, renovate/lib/config/presets/index.ts:L184-L194, renovate/lib/config/presets/index.ts:L258-L263, renovate/lib/config/presets/parse.ts:L27-L48, renovate/docs/usage/config-presets.md (Preset Parameters, Templating presets).

### 3.10.4 Internal presets

`internal/index.ts` registers 16 groups.
`parsePreset()` also accepts the group names `compatibility` and `npm`. Only `removedPresets` maps them.
The author counted the presets of each group from the source text:

| Group | Prefix | Count | Content |
| --- | --- | --- | --- |
| `abandonments` | `abandonments:` | 1 | `recommended`: 1-year threshold, with overrides from `lib/data/abandonments.json`. |
| `config` | `config:` | 6 | `best-practices`, `js-app`, `js-lib`, `recommended`, `semverAllMonthly`, `semverAllWeekly`. |
| `customManagers` | `customManagers:` | 12 | Regex managers, for example `dockerfileVersions`, `githubActionsVersions`, `helmChartYamlAppVersions`. |
| `default` | `:` or `default:` | 94 | Small settings, for example `:dependencyDashboard`, `:semanticCommits`, `:automergeMinor`, `:timezone(<zone>)`, `:labels(<a>,<b>)`. |
| `docker` | `docker:` | 4 | `disable`, `disableMajor`, `enableMajor`, `pinDigests`. |
| `global` | `global:` | 1 | `safeEnv`: an `allowedEnv` list. Only the global configuration can extend it. |
| `group` | `group:` | 559 | 83 static groups, 475 generated `<name>Monorepo` groups and `monorepos`. |
| `helpers` | `helpers:` | 12 | For example `pinGitHubActionDigests`, `githubDigestChangelogs`. |
| `mergeConfidence` | `mergeConfidence:` | 2 | `age-confidence-badges`, `all-badges`. |
| `monorepo` | `monorepo:` | 475 | From `lib/data/monorepo.json`: `repoGroups` (446), `orgGroups` (9), `patternGroups` (21). One name occurs twice. |
| `packages` | `packages:` | 21 | Package lists, for example `eslint`, `jsTest`, `linters`. |
| `preview` | `preview:` | 3 | `buildkite`, `dockerCompose`, `dockerVersions`. |
| `replacements` | `replacements:` | 75 | 73 keys of `lib/data/replacements.json` (with `all`), and 2 generated presets. |
| `schedule` | `schedule:` | 20 | For example `daily`, `weekly`, `nonOfficeHours`, `automergeWeekly`. |
| `security` | `security:` | 7 | `gomodIndirectSecurityUpdates`, `only-security-updates`, `openssf-scorecard`, `php2shell`, `minimumReleaseAgeCrate`, `minimumReleaseAgeNpm`, `minimumReleaseAgePypi`. |
| `workarounds` | `workarounds:` | 25 | Versioning and package workarounds. `workarounds:all` extends them. |

`config:recommended` extends these presets: `:dependencyDashboard`, `:semanticPrefixFixDepsChoreOthers`, `:ignoreModulesAndTests`, `group:monorepos`, `group:recommended`, `mergeConfidence:age-confidence-badges`, `replacements:all`, `workarounds:all`, `security:php2shell`, `helpers:forgejoDigestChangelogs`, `helpers:giteaDigestChangelogs`, `helpers:githubDigestChangelogs`, `helpers:gitlabDigestChangelogs`, `helpers:goXPackagesChangelogLink`, `helpers:goXPackagesNameLink`, `helpers:renovateChangelog`.

`config:best-practices` extends `config:recommended`, `docker:pinDigests`, `helpers:pinGitHubActionDigests`, `:configMigration`, `:pinDevDependencies`, `abandonments:recommended`, `security:minimumReleaseAgeNpm` and `:maintainLockFilesWeekly`. Section 3.18 gives the content of these presets.

The default `onboardingConfig` is `{ "$schema": "https://docs.renovatebot.com/renovate-schema.json", "extends": ["config:recommended"] }`.
`getOnboardingConfig()` builds the configuration that Renovate proposes for a new repository. It first looks for an organization preset:

1. For each parent group, from the nearest to the furthest: `local><group>/renovate-config` (its `default.json`).
2. Then `local><org>/.<platform>:renovate-config`.

If it finds one, the proposed configuration extends only that preset.

Sources: renovate/lib/config/presets/internal/index.ts:L19-L81, renovate/lib/config/presets/internal/*.preset.ts, renovate/lib/data/monorepo.json, renovate/lib/data/replacements.json, renovate/lib/config/presets/parse.ts:L144-L163, renovate/lib/config/options/index.ts:L880-L892, renovate/lib/workers/repository/onboarding/branch/config.ts, renovate/docs/usage/key-concepts/presets.md.

### 3.10.5 `extends` and `globalExtends` in the global configuration

| Field | When Renovate resolves it | Precedence | `ignorePresets` in the repository |
| --- | --- | --- | --- |
| `globalExtends` | Immediately, during the global parse, with the host rules, `internalHostAccess` and `endpoint` of the owner. | Lower than the file, environment and CLI configuration. | Not possible. |
| `extends` | Later, together with the repository presets. | The documentation says higher than the other global configuration. | Possible. |

`globalExtends` is the place for presets with global-only options.
Renovate resolves it before the platform initialization. Thus, the platform `token` is not available.
A private `globalExtends` preset needs a `hostRules` entry with credentials.
The documentation tells you to use presets with care in the global configuration, because the repository users cannot see them.

Sources: renovate/lib/workers/global/config/parse/index.ts:L32-L99, renovate/docs/usage/self-hosted-configuration.md:L880-L895, renovate/docs/usage/config-overview.md:L297-L338.

## 3.11 `packageRules`

### 3.11.1 Structure

`packageRules` is a mergeable array of objects with the stage `package`.
It is valid at the top level and in `packageRules`, manager, update-type and `vulnerabilityAlerts` objects.
Each rule has two parts:

- Selectors: the `match*` keys. A rule must have at least one selector. Else the validator gives an error. The validator migrates the rule first. Thus, an old `exclude*` key also counts as a selector.
- Actions: the other keys. A rule without an action gives a validation warning.

The clone has no `exclude*` option. `PackageRulesMigration` changes the old `exclude*` options to negative patterns (`!`) in the related `match*` options.
`description` is a valid action key for documentation.

Sources: renovate/lib/config/options/index.ts:L1757-L1770, renovate/lib/config/validation.ts:L561-L635, renovate/lib/util/package-rules/index.ts:L160-L172.

### 3.11.2 Matchers and their order

`matchers.ts` registers 19 matchers.
`matchesRule()` runs them in this order and stops at the first `false`:

| Order | Option | Input field | Pattern support | Notes |
| --- | --- | --- | --- | --- |
| 1 | `matchConfidence` | `mergeConfidenceLevel` | values `low`, `neutral`, `high`, `very high` | First, because it can stop the run. Without an API token: error `MISSING_API_CREDENTIALS`. On `platform=local`: skipped (null). |
| 2 | `matchRepositories` | `repository` | regex or glob list | |
| 3 | `matchBaseBranches` | `baseBranch` | regex or glob list | |
| 4 | `matchCategories` | `categories` (array) | regex or glob list, any input | |
| 5 | `matchManagers` | `manager` | regex or glob list | A custom manager matches as `custom.<name>`, for example `custom.regex`. |
| 6 | `matchFileNames` | `packageFile`, then `lockFiles` | regex or glob list | Stage `repository`. |
| 7 | `matchDatasources` | `datasource` | regex or glob list | |
| 8 | `matchPackageNames` | `packageName` | regex or glob list | |
| 9 | `matchDepNames` | `depName` | regex or glob list | |
| 10 | `matchDepTypes` | `depType`, else `depTypes` | regex or glob list | |
| 11 | `matchCurrentValue` | `currentValue` | one regex or glob | |
| 12 | `matchCurrentVersion` | `lockedVersion`, `currentVersion`, `currentValue` | one regex, or a version or range | See Section 3.11.4. |
| 13 | `matchUpdateTypes` | `updateType`, and `bump` if `isBump` | regex or glob list, any input | |
| 14 | `matchIsBreaking` | `isBreaking` | boolean | |
| 15 | `matchSourceUrls` | `sourceUrl` | regex or glob list | |
| 16 | `matchRegistryUrls` | `registryUrls` (array) | regex or glob list, any input | |
| 17 | `matchNewValue` | `newValue` | one regex or glob | |
| 18 | `matchCurrentAge` | `currentVersionTimestamp` | a date range | See Section 3.11.4. |
| 19 | `matchJsonata` | the full input configuration | JSONata expressions | `true` if one expression gives a truthy result. An invalid expression gives a warning and counts as no match. |

Each matcher returns `null` if the rule does not set it. `matchesRule()` ignores `null`.
If the input field is absent, a set matcher returns `false`.

`matchUpdateTypes` accepts these values: `major`, `minor`, `patch`, `pin`, `pinDigest`, `digest`, `lockFileMaintenance`, `lockfileUpdate`, `rollback`, `bump`, `replacement`.
`matchManagers` accepts the names of the 120 managers and `custom.jsonata` and `custom.regex`.

Sources: renovate/lib/util/package-rules/matchers.ts:L25-L48, renovate/lib/util/package-rules/index.ts:L28-L46, renovate/lib/util/package-rules/*.ts, renovate/lib/config/options/index.ts:L1771-L2120.

### 3.11.3 Logic and string patterns

The match logic has these rules:

- AND across matchers. All set matchers of a rule must match.
- OR inside one matcher. If the list has positive patterns, at least one must match.
- Negation. A pattern that starts with `!` is negative. All negative patterns must pass. One negative match makes the matcher `false`.
- An empty list never matches.
- For a matcher with more than one input (for example categories), the matcher is `true` if one input matches. Thus, `"matchCategories": ["!docker"]` matches a manager with the categories `java` and `docker`.

`getRegexOrGlobPredicate()` selects the pattern type:

| Pattern | Type | Rules |
| --- | --- | --- |
| Starts with `/` or `!/`, ends with `/` or `/i` | Regex | Case-sensitive. `/i` makes it case-insensitive. Renovate uses RE2 syntax. |
| `*` | All | `matchRegexOrGlob()` returns `true`. The validator does not accept `*` or `**` together with other patterns. |
| Other strings | Glob | `minimatch` with `dot: true` and `nocase: true`. Thus, globs are always case-insensitive. An exact string is a glob too. |

To match a string that starts with `!`, use a regex, for example `/^!abc$/`.

Sources: renovate/lib/util/string-match.ts:L11-L106, renovate/docs/usage/string-pattern-matching.md, renovate/lib/config/validation-helpers/regex-glob-matchers.ts:L13-L30, https://docs.renovatebot.com/string-pattern-matching/ (accessed 2026-11-28).

### 3.11.4 Special matchers

`matchCurrentVersion` runs these steps:

1. If the value is a regex, test `lockedVersion`, else `currentVersion`, else `currentValue`.
2. If the value is a single version of the versioning scheme, test it against `currentValue` with `matchesCurrentValue()`. A dependency with a `lockedVersion` and no `currentValue` matches.
3. Else the value is a range. Renovate selects `currentValue` if it is a version, else `lockedVersion` or `currentVersion`. It tests that version with `versioning.matches()`.

`matchCurrentAge` takes an operator and an age: `>`, `>=`, `<` or `<=`, then an age that `toMs()` reads, for example `> 3 days`.
`> 3 days` means that the release is older than 3 days.
Renovate applies the rules again after the lookup if a rule uses `matchCurrentAge`.

`matchConfidence` needs a Merge Confidence API token. The documentation tells you to add a host rule for it.

Sources: renovate/lib/util/package-rules/current-version.ts, renovate/lib/util/package-rules/current-age.ts, renovate/lib/util/pretty-time.ts:L48-L85, renovate/lib/util/package-rules/merge-confidence.ts, renovate/lib/workers/repository/process/lookup/index.ts:L340-L356.

### 3.11.5 Application of rules

`applyPackageRules(inputConfig, stageName?)` runs these steps:

1. Remove `packageRules` from the work copy.
2. For each rule, in array order, test `matchesRule()`. Renovate tests all rules. It does not stop at the first match.
3. For a rule that matches:
   1. Remove all `match*` and `exclude*` keys.
   2. If the configuration has a `groupSlug` and the rule sets `groupName` without `groupSlug`, compute a new `groupSlug` from `groupName`.
   3. If the rule sets `force.enabled: false`, or the rule sets `enabled: false` and `force.enabled` of the configuration is not `true`, set `skipReason: package-rules` and `skipStage`.
   4. If the rule sets `enabled` or `force.enabled` to `true`, remove the skip reason. The exception is `unknown-registry`.
   5. Apply `overrideDatasource`, `overrideDepName` and `overridePackageName`. The last two are templates. Compile `sourceUrl` as a template.
   6. Merge the rule on top of the configuration with `mergeChildConfig()`.
4. If the skip reason is `unknown-registry` and the configuration now has registry URLs, remove the skip reason.
5. Put `packageRules` back.

Thus, a later rule overrides an earlier rule for the same non-mergeable option.
The documentation tells you to put the least important rules first and the most important rules last.

Renovate calls `applyPackageRules()` at several points. `StageName` names them:

| Stage name | Point |
| --- | --- |
| `pre-lookup` | Before the lookup of a dependency (`process/fetch.ts`). |
| `source-url` | After the lookup, with `sourceUrl` and `effectiveDatasource`. |
| `current-timestamp` | After the lookup, if a rule uses `matchCurrentAge`. |
| `update-type` | For each release candidate in `filter-checks.ts`. |
| `datasource-merge` | For each update, after the datasource defaults. |
| `update-type-merge` | For each update, after the update-type object (for example `major`). |
| `lock-file-maintenance-merge`, `lock-file-maintenance-merge-2` | For lock file maintenance. |

Sources: renovate/lib/util/package-rules/index.ts:L48-L172, renovate/lib/types/skip-reason.ts:L68-L82, renovate/lib/workers/repository/process/fetch.ts:L95-L101, renovate/lib/workers/repository/process/lookup/index.ts:L240-L248, renovate/lib/workers/repository/updates/flatten.ts:L185-L250, renovate/docs/usage/configuration-options.md:L3340-L3360.

### 3.11.6 Rule constraints

The validator and `massageConfig()` add these rules:

- A rule with `matchUpdateTypes` or `matchIsBreaking` cannot set an option that Renovate needs before the lookup. These options are `allowedVersions`, `extractVersion`, `followTag`, `ignoreDeps`, `ignoreUnstable`, `rangeStrategy`, `registryUrls`, `respectLatest`, `rollbackPrs`, `separateMajorMinor`, `separateMinorPatch`, `separateMultipleMajor`, `separateMultipleMinor`, `versioning`. This is an error.
- A rule with a `group:` preset in `extends` gives a warning.
- `massageConfig()` changes update-type keys inside a rule (`major`, `minor`, `patch`, `pin`, `digest`, `rollback`) into separate rules. Each new rule has the selectors of the parent and `matchUpdateTypes` with that type.
- `massageConfig()` removes rules that have only selectors.
- The validator resolves the presets of each rule before the selector check. If a rule extends a relative preset, the error for a rule without selectors becomes a warning.

Sources: renovate/lib/config/validation.ts:L583-L684, renovate/lib/config/massage.ts.

## 3.12 Templates

Renovate uses Handlebars for templates.
`compile(template, input, filterFields = true)` runs these steps:

1. Build the data: the keys of the `GlobalConfig` store (Section 3.7.2), `renovateVersion`, the input and `env`.
2. `env` comes from `getChildEnv({})`. It holds the `basicEnvVars` of the process (for example `HOME`, `PATH` and the proxy variables), `CI=true`, `customEnvVariables` and the user `env`. With `exposeAllEnv`, it holds all process variables.
3. If `filterFields` is `true`, wrap the data in a proxy. The proxy returns only allowed fields. For other fields it returns `undefined` and logs `Disallowed variable names in template` at `info` level.
4. Compile with `noEscape: true`. Thus, Handlebars does not escape HTML.

`safeCompile()` returns an empty string on an error.
`validate()` only parses the template. It does not check the field names.

The allowed fields are:

- 80 run-time fields (`allowedFields`), for example `depName`, `currentValue`, `newVersion`, `newMajor`, `isMajor`, `updateType`, `packageFile`, `parentDir`, `releases`, `upgrades`, `vulnerabilitySeverity`.
- 28 exposed options (`exposedConfigOptions`), for example `branchPrefix`, `commitMessageTopic`, `groupName`, `groupSlug`, `labels`, `prTitle`, `semanticCommitType`.
- `env`, always.
- All keys of `prBodyDefinitions`.

The documentation says that only the `commitBody` template can use `logJSON` and `releases`.

53 options have `supportsTemplating: true`:

```text
addLabels, additionalBranchPrefix, allowedVersions, autoReplaceStringTemplate, branchName, branchPrefix
branchTopic, bumpType, changelogUrl, commands, commitBody, commitMessage
commitMessageAction, commitMessageExtra, commitMessagePrefix, commitMessageSuffix, commitMessageTopic, commitTrailers
currentValueTemplate, dataFileTemplate, datasourceTemplate, defaultRegistryUrlTemplate, depNameTemplate, depTypeTemplate
extractVersionTemplate, filePatterns, footer, gitAuthor, groupName, groupSlug
header, inheritConfigRepoName, labels, matchStrings, overrideDepName, overridePackageName
packageNameTemplate, prBodyNotes, prBodyTemplate, prFooter, prHeader, prTitle
registryUrlTemplate, replacementNameTemplate, replacementVersionTemplate, semanticCommitScope, semanticCommitType, sourceDirectory
sourceUrl, transformTemplates, userAgent, versioningTemplate, workingDirTemplate
```

The three lists on the published templates page have the same number of items (53, 28 and 80).

Renovate registers 20 helpers. The Handlebars built-in helpers (for example `if`, `each`, `with`, `lookup`) are also available. The Renovate helpers are:

| Helper | Result |
| --- | --- |
| `encodeURIComponent`, `decodeURIComponent` | The JavaScript functions. |
| `encodeBase64`, `decodeBase64` | Base64 conversion. |
| `stringToPrettyJSON` | JSON text, indented with 2 spaces. |
| `toJSON` | `JSON.stringify()` of a value. |
| `toArray` | An array of the arguments. |
| `toObject` | An object of key and value pairs. An odd number of arguments is an error. |
| `replace` | Replace all regex matches (flag `g`). |
| `lowercase`, `uppercase` | Case conversion. |
| `containsString` | `true` if a string contains a substring. |
| `equals` | Strict equality. |
| `includes` | `true` if a string array contains a string. |
| `split` | Split a string at a separator. |
| `and`, `or` | Boolean logic over all arguments. |
| `lookupArray` | A property of each element of an array. |
| `distinct` | Remove duplicate elements (JSON comparison). |
| `add` | The sum of two numbers. Other inputs are an error. |

By default, templates can read only a subset of the environment variables.
`customEnvVariables` adds variables. `exposeAllEnv` gives access to all variables. The documentation warns about the security effect.

Sources: renovate/lib/util/template/index.ts:L21-L381, renovate/docs/usage/templates.md, https://docs.renovatebot.com/templates/ (accessed 2026-11-28).

## 3.13 Secrets, variables and encrypted values

### 3.13.1 `secrets` and `variables`

`secrets` and `variables` are global-only, mergeable objects with the default `{}`.
A `repositories[]` entry can also set them for one repository.

| Rule | Value |
| --- | --- |
| Name pattern | `[A-Za-z][A-Za-z0-9_]*` |
| Value type | string |
| Reference syntax | `{{ secrets.NAME }}` and `{{ variables.NAME }}`. Spaces inside the braces are optional. |
| Order of replacement | First `variables`, then `secrets`. |
| Keys that cannot use them | A key that starts with `branch`, `commit`, `group`, `pr` or `semantic`. This is a `CONFIG_VALIDATION` error (`Disallowed secrets substitution`). |
| Unknown name | `CONFIG_VALIDATION` error: `The following secrets name was not found in config: <name>`. |
| Objects that stay unchanged | `onboardingConfig`. |
| Log redaction | Renovate adds each secret value to the redaction list. It does not redact `variables`. |

Renovate validates the names and the value types at the start of the run.
An invalid object stops the run with `CONFIG_SECRETS_INVALID` or `CONFIG_VARIABLES_INVALID`.

Renovate applies the replacement at these points:

1. The global configuration, without the removal of the two objects.
2. The inherited configuration, with the global objects.
3. The `repositories[]` entry, with the global objects merged with the entry objects.
4. The resolved repository configuration, with the global objects merged with the repository objects.
5. The repository configuration in `initRepo()`.

Sources: renovate/lib/config/secrets.ts:L12-L92, renovate/lib/util/interpolator.ts:L17-L140, renovate/lib/workers/global/config/parse/index.ts:L263-L277, renovate/lib/workers/repository/init/merge.ts:L611-L622, renovate/lib/workers/repository/init/merge.ts:L706-L716, renovate/lib/workers/repository/init/index.ts:L68-L70, renovate/docs/usage/self-hosted-configuration.md:L1636-L1745.

### 3.13.2 Encrypted values (legacy)

The `encrypted` option is an object of strings. It is valid in any object.
Each key is an option name. Each value is a PGP message.
The plain text is JSON: `{"o": "<org>", "r": "<repository, optional>", "v": "<value>"}`.

`decryptConfig()` runs these steps for each `encrypted` object:

1. If `encryptedWarning` is a string, log it one time as a warning.
2. If there is no `privateKey`, see the last row of the table below.
3. Decrypt each value with `privateKey`. If that fails and `privateKeyOld` has a value, decrypt with `privateKeyOld`.
4. Check the scope. `o` must be present. If `r` is present, `<o>/<r>` must equal the repository (no case sensitivity). Else the repository must start with `<o>/`. `o` can hold a comma-separated list. Azure DevOps adds collection rules.
5. Set the option to the decrypted value. Renovate adds the value to the redaction list.

| Condition | Result |
| --- | --- |
| Decryption fails with all keys | `CONFIG_VALIDATION` error: `Failed to decrypt field <key>. Please re-encrypt and try again.` |
| Scope is not the repository | `validateDecryptedValue()` logs a warning and returns no value. Then the error above follows. |
| No `privateKey` | If `RENOVATE_X_ENCRYPTED_STRICT` is `true`, a `CONFIG_VALIDATION` error (`Encrypted config unsupported`). Else an error log. Renovate removes the `encrypted` object in both cases. |

The default PGP library is `bcpgp`. `RENOVATE_X_USE_OPENPGP=true` selects `openpgp`.
`privateKey`, `privateKeyOld`, `privateKeyPath` and `privateKeyPathOld` are global-only.
The documentation says that Renovate logs a warning for non-PGP encrypted values, but the code at the pinned commit has only PGP decryption.

Sources: renovate/lib/config/decrypt.ts:L30-L198, renovate/lib/config/decrypt/bcpgp.ts:L7-L52, renovate/lib/config/options/index.ts:L1203-L1212, renovate/lib/workers/global/config/parse/index.ts:L154-L172, renovate/docs/usage/configuration-options.md (encrypted), renovate/docs/usage/self-hosted-configuration.md:L1446-L1449, L1461-L1462, renovate/docs/usage/self-hosted-experimental.md:L52-L55.

### 3.13.3 Repository `env`

The `env` option is valid only at the top level.
Its values must be strings.
Each name must match the global `allowedEnv` patterns (default `[]`). Else validation gives an error. At the top level, the topic is `Security`, which always stops the repository.
`filterAllowedEnv()` removes the names that `allowedEnv` does not allow and logs a warning. It keeps the values that the owner supplied, also if `allowedEnv` does not list them.
Renovate uses `env` only for package manager commands. `env` values override `customEnvVariables` and `process.env`.

Sources: renovate/lib/config/options/index.ts:L780-L790, renovate/lib/config/validation.ts:L832-L858, renovate/lib/workers/repository/init/merge.ts:L733-L734, renovate/docs/usage/configuration-options.md (env).

## 3.14 Custom managers (basics)

`customManagers` is a top-level, mergeable array of objects with the default `[]`.
Each entry defines a manager from a regex or a JSONata query.
Section 4 specifies the behavior.

| Key | Rule |
| --- | --- |
| `customType` | Necessary. `regex` or `jsonata`. |
| `managerFilePatterns` | Necessary, not empty. Regex or glob patterns. |
| `matchStrings` | Necessary, not empty. Each item must be a valid regex (`regex`) or JSONata expression (`jsonata`). |
| `matchStringsStrategy` | `any` (default), `recursive` or `combination`. |
| `fileFormat` | `json`, `toml` or `yaml`. Necessary for `jsonata`. |
| `*Template` keys | `depNameTemplate`, `packageNameTemplate`, `datasourceTemplate`, `versioningTemplate`, `registryUrlTemplate`, `currentValueTemplate`, `extractVersionTemplate`, `autoReplaceStringTemplate`, `depTypeTemplate`. |
| `description` | Free text. |

A key outside this list is an error (`Custom Manager contains disallowed fields`).
A `regex` manager must get `datasource`, one of `currentValue` or `currentDigest`, and one of `depName` or `packageName`. A named group or a template can give each field.
In `matchManagers`, a custom manager has the name `custom.regex` or `custom.jsonata`. `enabledManagers` accepts these names and also `regex` and `jsonata`.

Sources: renovate/lib/config/validation.ts:L686-L756, renovate/lib/config/validation-helpers/utils.ts:L95-L170, renovate/lib/config/options/index.ts:L3601-L3665.

## 3.15 Edition differences

All editions use the OSS configuration model of this section.
The Mend editions add their own server settings and change some defaults.
This section gives only the points that touch the configuration model:

- Mend Renovate CE and EE: you configure the Renovate core on the worker, with `RENOVATE_*` variables or a `config.js` file at `/usr/src/app/config.js`. The CE chart value is `renovate.config`. The EE chart value is `renovateWorker.config`. See Section 6.13 and Section 7.17.
- Mend Renovate CE and EE: the documentation says that the client-level `autodiscover` option is off. `MEND_RNV_AUTODISCOVER_FILTER` filters the repositories on the server. See Section 6.6.
- Mend-hosted applications: the service sets some global options and defaults, for example silent mode for "All repositories" installs. See Section 8.8.
- Mend-hosted applications: with `MEND_HOSTED=true` and `RENOVATE_X_ENCRYPTED_STRICT=true`, the OSS error text for an `encrypted` object points to the Mend Developer Portal. See Section 3.13.2 and Section 8.12.

Sources: renovate-ce-ee/docs/configuration-options.md:L305-L308, renovate-ce-ee/docs/configuration-options.md:L542-L544, renovate-ce-ee/helm-charts/mend-renovate-ce/values.yaml:L224-L229, renovate-ce-ee/helm-charts/mend-renovate-ee/values.yaml:L550-L555, renovate-ce-ee/helm-charts/mend-renovate-ee/templates/_worker-pod.tpl:L234-L236, renovate/docs/usage/mend-hosted/hosted-apps-config.md:L51-L80, renovate/lib/config/decrypt.ts:L182-L193.

## 3.16 Limits and failure modes

| Area | Limit or failure | Result |
| --- | --- | --- |
| Global file | `RENOVATE_CONFIG_FILE` or `RENOVATE_ADDITIONAL_CONFIG_FILE` names a file that does not exist, or a parse error | Exit code 1. |
| `RENOVATE_CONFIG` | Not valid JSON5 | Exit code 1. |
| Environment value | Invalid boolean or object JSON | The parse stops with `<NAME> was invalid`. |
| `secrets`, `variables` | Invalid name or value type | The run stops. |
| Repository file | Invalid JSON, JSON5 or duplicate keys | `CONFIG_VALIDATION` for the repository. |
| Repository file | Validation error | `CONFIG_VALIDATION` for the repository. |
| Inherited file | Not found with `inheritConfigStrict` | `CONFIG_INHERIT_NOT_FOUND`. |
| Inherited file | Parse error | `CONFIG_INHERIT_PARSE_ERROR`. |
| Resolved configuration | Top-level `allowedEnv`, `allowedHeaders` or `allowInternal` violation (topic `Security`) | `CONFIG_VALIDATION`, always. |
| Resolved configuration | Other errors | `CONFIG_VALIDATION` only if `configValidationError` is `true`. |
| Presets | Fetch error | `CONFIG_VALIDATION` with the texts of Section 3.10.2. |
| Presets | Cycle | Renovate skips a preset that it saw before in the same chain. |
| Presets | Cache | The memory cache of one repository, or 15 minutes in the package cache. |
| Templates | Disallowed field | `undefined`, and an `info` log. |
| Secrets | Key prefix `branch`, `commit`, `group`, `pr`, `semantic` | `CONFIG_VALIDATION`. |
| `matchConfidence` | No Merge Confidence token | `MISSING_API_CREDENTIALS`. |
| Validator | RE2 is not available | Warning: the regex check can be inaccurate. |

Sources: renovate/lib/workers/global/config/parse/file.ts, renovate/lib/workers/global/config/parse/additional-config-file.ts, renovate/lib/workers/global/config/parse/env.ts, renovate/lib/workers/repository/init/merge.ts, renovate/lib/workers/repository/init/index.ts:L54, renovate/lib/config/validation.ts:L1035-L1104, renovate/lib/workers/repository/init/inherited.ts, renovate/lib/config/presets/index.ts, renovate/lib/util/template/index.ts, renovate/lib/util/interpolator.ts, renovate/lib/util/package-rules/merge-confidence.ts, renovate/lib/config-validator.ts.

## 3.17 Default templates of commit messages, titles and pull request bodies

Renovate builds the branch name, the commit message, the pull request title and the pull request body from options with templates. Section 2.15 gives the algorithm of the branch name. Section 2.26 gives the compile steps of the commit message and the title. This subsection gives the defaults.

| Option | Default | Note |
| --- | --- | --- |
| `branchName` | `{{{branchPrefix}}}{{{additionalBranchPrefix}}}{{{branchTopic}}}` | Deprecated for direct edits. Edit the three parts instead. |
| `branchPrefix` | `renovate/` | |
| `additionalBranchPrefix` | empty string | |
| `branchTopic` | See Section 2.15. | |
| `commitMessage` | `{{{commitMessagePrefix}}} {{{commitMessageAction}}} {{{commitMessageTopic}}} {{{commitMessageExtra}}} {{{commitMessageSuffix}}}` | Deprecated for direct edits. Edit the parts instead. |
| `commitMessagePrefix` | none | Renovate puts the semantic prefix here. |
| `commitMessageAction` | `Update` | |
| `commitMessageTopic` | `dependency {{depName}}` | |
| `commitMessageExtra` | See the block after the table. | |
| `commitMessageSuffix` | none | |
| `commitMessageLowerCase` | `auto` | `never` keeps the case. |
| `commitBody` | none | Renovate adds it after two line breaks. |
| `commitBodyTable` | `false` | |
| `commitTrailers` | `null` | Mergeable. |
| `prTitle` | `null` | Deprecated. `null` gives the first line of the commit message. |
| `prTitleStrict` | `false` | Experimental. |
| `prHeader` | none | |
| `prFooter` | `This PR has been generated by [Mend Renovate CLI](https://github.com/renovatebot/renovate).` | |
| `prBodyTemplate` | `{{{header}}}{{{table}}}{{{warnings}}}{{{notes}}}{{{changelogs}}}{{{configDescription}}}{{{controls}}}{{{footer}}}` | |
| `prBodyColumns` | `["Package", "Type", "Update", "Change", "Pending"]` | |
| `prBodyNotes` | `[]` | Mergeable. Each note is a template. |
| `semanticCommits` | `auto` | Section 2.26 gives the detection. |
| `semanticCommitType` | `chore` | |
| `semanticCommitScope` | `deps` | Can be `null`. |

The default of `commitMessageExtra` is:

```handlebars
to {{#if isPinDigest}}{{{newDigestShort}}}{{else}}{{#if isMajor}}{{prettyNewMajor}}{{else}}{{#if isSingleVersion}}{{prettyNewVersion}}{{else}}{{#if newValue}}{{{newValue}}}{{else}}{{{newDigestShort}}}{{/if}}{{/if}}{{/if}}{{/if}}
```

`prBodyDefinitions` gives the cell template of each column. `prBodyHeadingDefinitions` gives the heading text of a column. Both are mergeable.

| Column | Cell template (`prBodyDefinitions`) |
| --- | --- |
| `Package` | `{{{depNameLinked}}}`, and ` → {{{newNameLinked}}}` if `newName` differs from `depName` |
| `Type` | `{{{depType}}}` |
| `Update` | `{{{updateType}}}` |
| `Current value` | `{{{currentValue}}}` |
| `New value` | `{{{newValue}}}` |
| `Change` | ``` `{{{displayFrom}}}` → `{{{displayTo}}}` ``` |
| `Pending` | `{{{displayPending}}}` |
| `References` | `{{{references}}}` |
| `Package file` | `{{{packageFile}}}` |
| `Age`, `Adoption`, `Passing`, `Confidence` | A Merge Confidence badge from `https://developer.mend.io/api/mc/badges/<kind>/...`, only with `newVersion` |

The heading of the four badge columns is a link to `https://docs.renovatebot.com/merge-confidence/`. Section 5.12 specifies Merge Confidence.

The update type objects change some parts of the templates:

| Object | Template values |
| --- | --- |
| `group` | `branchTopic: {{{groupSlug}}}`, `commitMessageTopic: {{{groupName}}}` |
| `pin` | `groupName: Pin Dependencies`, `groupSlug: pin-dependencies`, `commitMessageAction: Pin`, and in `group`: `commitMessageTopic: dependencies`, `commitMessageExtra: ''`. Also `rebaseWhen: behind-base-branch`. |
| `pinDigest` | The same as `pin`, without `rebaseWhen`. |
| `digest` | `branchTopic: {{{depNameSanitized}}}-digest`, `commitMessageExtra: to {{newDigestShort}}`, `commitMessageTopic: {{{depName}}} digest` |
| `lockFileMaintenance` | `branchTopic: lock-file-maintenance`, `commitMessageAction: Lock file maintenance`, `commitMessageTopic: null`, `commitMessageExtra: null`, `prBodyDefinitions.Change: All locks refreshed` |
| `rollback` | `branchTopic: {{{depNameSanitized}}}-rollback`, `commitMessageAction: Roll back`, `semanticCommitType: fix` |
| `replacement` | `branchTopic: {{{depNameSanitized}}}-replacement`, `commitMessageAction: Replace`, `commitMessageExtra: with {{newName}} ...`, and one `prBodyNotes` entry about the replacement |
| `vulnerabilityAlerts` | `commitMessageSuffix: [SECURITY]`, `branchTopic: {{{datasource}}}-{{{depNameSanitized}}}-vulnerability` |

Appendix A gives the other values of these objects.

`getPrBody()` fills the parts of `prBodyTemplate`:

| Part | Content |
| --- | --- |
| `header` | The compiled `prHeader` and two line breaks, or nothing. |
| `table` | The text `This PR contains the following updates:` and a table of `prBodyColumns`. Renovate drops a column without values. |
| `warnings` | The warnings of the branch and the dependency warnings of the package files. |
| `notes` | The compiled `prBodyNotes` of all updates, without duplicates. Renovate adds fixed notes for updates with `gitRef`, for lock file maintenance and for pins. |
| `changelogs` | The release notes (Section 2.27). |
| `configDescription` | A `### Configuration` block: the schedules and the time zone, the automerge state, the rebase rule, and an "Immortal" or "Ignore" line. |
| `controls` | The rebase checkbox with `<!-- rebase-check -->`. |
| `footer` | A `---` line and the compiled `prFooter`. |

After the compile, Renovate trims the body and changes three or more line breaks to two. It adds a `<!--renovate-debug:<base64>-->` block. Then the platform changes the Markdown for its rules.

The user page `configuration-templates.md` gives this guidance:

- A change of `branchPrefix` after you closed some pull requests can give duplicate pull requests.
- Edit only the parts of `commitMessage`. The page tells you to avoid edits of `commitMessage` itself.
- `commitMessageTopic` is usually two or three words, for example `dependency react` or `Docker image ubuntu`.
- If `prTitle` must differ from `commitMessage`, raise a feature request.
- Change the body with `prHeader`, `prFooter` and `prBodyNotes`, or change the table with `prBodyDefinitions` and `prBodyColumns`. The page does not recommend a change of `prBodyTemplate`.

The page also has three statements that do not agree with the code:

- It says that the `Configure Renovate` pull request always uses `renovate/configure`. In the code, this is the default of the global-only option `onboardingBranch`.
- It says that a newline separates `commitBody` from the message. The code and the option description use two line breaks.
- It says that Renovate uses `commitMessageSuffix` for major groups and for base branches. In the code, these additions go to the title (Section 2.26). In the option defaults, only the `vulnerabilityAlerts` object sets `commitMessageSuffix`.

Sources: renovate/lib/config/options/index.ts:L346-L354, L2250-L2256, L2306-L2388, L2392-L2422, L2769-L2789, L2818-L2987, L2990-L3009, L3041-L3052, L3493-L3556, renovate/lib/workers/repository/update/pr/body/index.ts:L99-L143, renovate/lib/workers/repository/update/pr/body/header.ts, renovate/lib/workers/repository/update/pr/body/footer.ts, renovate/lib/workers/repository/update/pr/body/notes.ts:L7-L49, renovate/lib/workers/repository/update/pr/body/config-description.ts, renovate/lib/workers/repository/update/pr/body/controls.ts, renovate/lib/workers/repository/update/pr/body/updates-table.ts:L25-L90, renovate/lib/workers/repository/updates/generate.ts:L78-L182, renovate/lib/workers/repository/model/commit-body.ts:L10-L22, renovate/docs/usage/configuration-templates.md:L13-L22, L35-L38, L44-L45, L53-L59, L63-L64, L68-L74.

## 3.18 Documented use cases and recommended preset sets

`use-cases.md` gives these use cases:

| Use case | Documented behavior |
| --- | --- |
| Package file updates | Renovate scans the package files and looks for newer versions. It opens pull requests that change the package files and contain the changelogs, if they are available. By default, each dependency gets its own pull request, and major updates are separate. |
| Lock files | Renovate changes the package file. Then the package manager updates the lock file, for example with `npm install`. Renovate commits both files. Section 4 specifies the artifact updates. |
| Custom extraction | `customManagers` with file patterns, a pattern for the name and the version, and a datasource. See Section 3.14. |
| DevOps and infrastructure as code | CI files, Docker, Kubernetes and Terraform files. Tag updates keep the suffix, for example `14.17.4-alpine3.11` to `14.17.5-alpine3.11`. Renovate can also update and pin image digests. |
| Internal packages | Automerge for internal dependencies. The repository of the Renovate documentation site, `renovatebot/renovatebot.github.io`, uses the `git-submodules` manager, `automerge: true` and `automergeType: branch`. |
| Batched updates | `groupName` in `packageRules`. |
| Scheduled updates | `schedule`. |
| Updates on request | The Dependency Dashboard checkboxes, on Forgejo, Gitea, GitHub and GitLab. |
| Dashboard approval | A custom package rule selects the packages that need approval. The page does not name the option. (Inference: the rule sets `dependencyDashboardApproval`.) Renovate raises the update only after you select its checkbox. |
| Shared configuration | A dedicated repository with the company preset, as the default `extends` for new repositories. |

The page says "90+ types of package files" and "over 100 built-in presets". Section 4 and Section 3.10.4 give the counts at the pinned commit.

**Recommended sets.** The documentation recommends two `config:` presets:

- `reading-list.md` tells new users to keep `config:recommended` and the Dependency Dashboard. It also tells them to let Mend or another party host Renovate. `config:recommended` is also the default `onboardingConfig` (Section 3.10.4).
- `upgrade-best-practices.md` tells you to use `config:best-practices` instead of `config:recommended`. The preset description calls it a preset "for advanced users".

`config:best-practices` extends `config:recommended` and these presets:

| Preset | Content |
| --- | --- |
| `docker:pinDigests` | `pinDigests: true` for the `docker` datasource. `pinDigests: false` for the `argocd`, `devcontainer`, `helmv3` and `pyenv` managers. |
| `helpers:pinGitHubActionDigests` | `pinDigests: true` for the dependency types `action` and `workflow`. |
| `:configMigration` | `configMigration: true`. Renovate opens migration pull requests (Section 3.9.3). |
| `:pinDevDependencies` | `rangeStrategy: pin` for the dependency types `devDependencies`, `dev-dependencies` and `dev`. |
| `abandonments:recommended` | `abandonmentThreshold: 1 year` for all packages. Then one rule for each entry of `lib/data/abandonments.json`. The value `eternal` gives `null`. |
| `security:minimumReleaseAgeNpm` | `minimumReleaseAge: 3 days` with `internalChecksFilter: strict` for the `npm` datasource. `npm.minimumReleaseAgePackageManager: 3 days`. |
| `:maintainLockFilesWeekly` | `lockFileMaintenance` with `enabled: true` and `schedule:weekly`. `schedule:weekly` extends `schedule:earlyMondays`, which is `* 0-3 * * 1`. |

`security:minimumReleaseAgeNpm` also sets `minimumReleaseAge: null` for some update types. Each such rule adds a warning to `prBodyNotes`:

- `lockFileMaintenance`: the package manager does the change, so Renovate cannot check the age.
- `replacement` and `pin`: Renovate does not get the release age for these updates (issues #39400 and #40288).
- `bump`, `lockfileUpdate` and `rollback`: these updates have no release timestamp.

The other `config:` presets are:

| Preset | Content |
| --- | --- |
| `config:js-app` | `config:recommended` and `:pinAllExceptPeerDependencies`. `rangeStrategy: pin` for all packages, but `rangeStrategy: auto` for the dependency types `engines`, `devEngines.*` and `peerDependencies`. |
| `config:js-lib` | `config:recommended` and `:pinOnlyDevDependencies`: `replace` for all, `pin` for development types, `widen` for `peerDependencies`. |
| `config:semverAllWeekly`, `config:semverAllMonthly` | `:preserveSemverRanges`, `group:all`, a weekly or monthly schedule, lock file maintenance on the same schedule with `lockFileMaintenance.commitMessageAction: Update`, and `separateMajorMinor: false`. |

**Other recommendations.** `upgrade-best-practices.md` gives these rules:

- Run Renovate on every repository. Update often. Read the changelogs.
- Keep the Dependency Dashboard. The page says that it is on by default. `config:recommended` turns it on.
- If you automerge third-party dependencies, set `minimumReleaseAge` to `14 days`. The registries then have time to remove malicious versions.
- `:automergePatch` sets `automerge: true` for `patch`, `pin` and `lockFileMaintenance`, and `separateMinorPatch: true`.
- For a project far behind, take major updates one after another. `:separateMultipleMajorReleases` sets `separateMajorMinor: true` and `separateMultipleMajor: true`.
- On GitHub, use the merge queue. On GitLab 17.11 or later, with merge trains on, Renovate adds automerged merge requests to the merge train.
- For security updates on GitHub, follow the steps of the `vulnerabilityAlerts` documentation. The page also names the experimental `osvVulnerabilityAlerts` for direct dependencies.

Sources: renovate/docs/usage/getting-started/use-cases.md, renovate/docs/usage/upgrade-best-practices.md, renovate/docs/usage/reading-list.md, renovate/lib/config/presets/internal/config.preset.ts:L4-L75, renovate/lib/config/presets/internal/default.preset.ts:L71-L83, L126-L133, L355-L369, L396-L453, L477-L481, L665-L670, renovate/lib/config/presets/internal/docker.preset.ts:L36-L48, renovate/lib/config/presets/internal/helpers.preset.ts:L118-L126, renovate/lib/config/presets/internal/abandonments.preset.ts:L5-L39, renovate/lib/config/presets/internal/security.preset.ts:L56-L148, L188, renovate/lib/config/presets/internal/schedule.preset.ts:L4-L5, L63-L71, L95-L98.

---

[Contents](README.md) | Previous: [Section 2](02-core-engine.md) | Next: [Section 4](04-modules.md)
