# 5. Self-hosted operation, security, caching and observability of the OSS CLI

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Section 4](04-modules.md) | Next: [Section 6](06-mend-renovate-ce.md)

This section specifies how a self-hosted administrator gets, configures, secures and monitors the open source Renovate CLI. The self-hosted administrator is the person who runs the Renovate process and owns its global configuration. Section 2 specifies the run lifecycle. Section 3 specifies the general configuration model. Section 4 specifies platforms, managers and datasources.

The facts in this section come from the `renovatebot/renovate` clone at commit `317eb0752dd7` (2026-11-28 02:21Z). In that clone, `package.json` has the placeholder version `0.0.0-semantic-release`. CI sets the real version at release time. The latest GitHub release on 2026-11-28 was `45.3.2`.

## 5.1 Distributions and run modes

**Purpose.** Renovate OSS is a CLI that processes a list of repositories and then exits. `running.md` lists a built-in job queue and webhook support as differences of Mend CE and EE. Thus the self-hosted administrator must start the OSS CLI on a schedule. The documentation recommends one run each hour.

**Distributions.**

| Distribution | Artifact | Tools for lock files | Notes |
| --- | --- | --- | --- |
| npm package | `renovate` on npm. Binaries `renovate` (`dist/renovate.js`) and `renovate-config-validator` (`dist/config-validator.js`). | You install them. Renovate does not contain `npm`, `pnpm`, `yarn`, `gradle` or `poetry`. | Node.js engine `^24.22.3 \|\| ^26.13.1`. It works on all platforms that Renovate supports. |
| Default image ("slim") | `ghcr.io/renovatebot/renovate`, `docker.io/renovate/renovate` | `binarySource=install`: Renovate installs tools at run time through Containerbase. | Needs outbound network access at run time. The documentation recommends this image for most users. |
| Full image | Same repositories, tags with `full` | `binarySource=global`: only the tools in the image. The image sets `RENOVATE_BINARY_SOURCE=global`. | One version of each tool, usually the latest. Size: several gigabytes. Not all managers have a tool in it. |
| GitHub Action | `renovatebot/github-action` | As the image it runs. | Runs the image in a container. See the table "GitHub Action inputs". |
| GitLab runner | `gitlab.com/renovate-bot/renovate-runner` | As the image it runs. | CI templates for GitLab pipeline schedules, for `gitlab.com` and self-managed GitLab. |
| Mend Renovate CE and EE | Proprietary images | `running.md` states that Mend builds them like the full image. | See Section 6 and Section 7. |

The images support `linux/amd64` and `linux/arm64`. The documentation states that the `arm64` image can still have bugs. You cannot run the images in a Windows or macOS container. You can run the npm package on Windows if all tools are installed. On Windows, set `core.autocrlf = input` in the Git configuration.

**Image build chain.** Each image comes from a chain of base images. The chain is `docker.io/library/ubuntu`, then `ghcr.io/containerbase/ubuntu`, then `ghcr.io/containerbase/base`, then `ghcr.io/renovatebot/base-image`. At the clone commit, the Dockerfile uses `ghcr.io/renovatebot/base-image:14.1.1` for the default image and `14.1.1-full` for the full image. A new tool must first get support in `containerbase/base`. Then the change must reach `renovatebot/base-image` and the two Renovate images.

**Image tags.** The bake file `tools/docker/bake.hcl` sets these tags for each release. `<v>` is the full version, `<maj>` the major and `<maj>.<min>` the major and minor:

| Variant | Tags on `ghcr.io/renovatebot/renovate` and `renovate/renovate` |
| --- | --- |
| Default | `latest`, `<v>`, `<maj>`, `<maj>.<min>` |
| Full | `full`, `<v>-full`, `<maj>-full`, `<maj>.<min>-full` |
| Channel build | `<channel>` and `<channel>-full` replace `latest` and `full`, for example `next` and `next-full`. A prerelease also gets `<v>` and `<v>-full`. It gets no `<maj>` and no `<maj>.<min>` tags. |

`tools/utils/docker.ts` sets the `<maj>` and `<maj>.<min>` values only for a version without a prerelease part.

On 2026-11-28, the GHCR image indexes of `latest`, `45` and `45.3.2` listed the same platform manifests. The indexes of `full` and `45.3.2-full` also listed the same manifests. Each index had an `amd64` image, an `arm64` image and two attestation manifests. On the same day, the Docker Hub API listed the tags `latest`, `45`, `45.3`, `45.3.2`, `full`, `45-full`, `45.3-full` and `45.3.2-full`.

**Image run-time contract.** The image configuration of `45.3.2` had these values:

| Field | Value |
| --- | --- |
| User | `12021` (the `ubuntu` user; a numeric ID for OpenShift) |
| `WorkingDir` | `/usr/src/app` |
| Entrypoint | `/usr/local/sbin/renovate-entrypoint.sh` |
| Command | `renovate` |
| Default configuration file | `/usr/src/app/config.js` (mount it as a volume) |
| Directories in the image | `/tmp/renovate/cache/renovate/repository` and `/runner/cache/renovate/repository`, mode 777 |
| License label | `org.opencontainers.image.licenses=AGPL-3.0-only` |
| `Env` | `PATH`, `BASH_ENV`, `ENV`, `LANG=C.UTF-8` and `LC_ALL=C.UTF-8`. There is no `TZ` variable. |

Schedule time zone: without `timezone`, the OSS code uses the local time zone of the process (luxon local). The documentation says that the default is UTC. The official image sets no `TZ` variable. (Inference: in that image, the effective zone is UTC, unless `TZ` or `/etc/localtime` sets another zone.) See Section 2.18.

The entrypoint adds `renovate` before the arguments if the first argument starts with `-` or is not a command. The `renovate` wrapper runs `containerbase-cli init tool all` if `/tmp/containerbase` does not exist. Then it starts Node.js with `--use-openssl-ca` and the values in `RENOVATE_NODE_ARGS`. The release job signs each pushed image digest with `cosign sign`. It also attests the GHCR and Docker Hub digests with `actions/attest`. A failed signature or attestation does not stop the release.

**GitHub Action inputs.** On 2026-11-28, the latest version of `renovatebot/github-action` was `v48.0.0` (2026-11-27). Its `action.yml` declares these inputs:

| Input | Default | Meaning |
| --- | --- | --- |
| `token` | none | Platform token. Alternative: the `RENOVATE_TOKEN` environment variable. |
| `configurationFile` | none | Configuration file. Alternative: `RENOVATE_CONFIG_FILE`. |
| `renovate-version` | `45` | Image tag. |
| `renovate-image` | `ghcr.io/renovatebot/renovate` | Image name. |
| `env-regex` | `^(?:RENOVATE_\\w+\|LOG_LEVEL\|GITHUB_COM_TOKEN\|NODE_OPTIONS\|NO_COLOR\|(?:HTTPS?\|NO)_PROXY\|(?:https?\|no)_proxy)$` | The environment variables that the action passes into the container. |
| `additional-env-list` | none | More variable names to pass. |
| `mount-docker-socket`, `docker-socket-host-path` | `/var/run/docker.sock` for the path | Mounts the Docker socket. |
| `docker-cmd-file`, `docker-network`, `docker-user` | none | Container overrides. |
| `docker-volumes` | `/tmp:/tmp` | Volume mounts. |

The action runs on `node24`.

**GitLab runner template.** The template `templates/renovate.gitlab-ci.yml` sets these variables:

- `RENOVATE_BASE_DIR=$CI_PROJECT_DIR/renovate`
- `RENOVATE_ENDPOINT=$CI_API_V4_URL`
- `RENOVATE_PLATFORM=gitlab`
- `RENOVATE_ONBOARDING_CONFIG` with `extends: ["config:recommended"]`
- `RENOVATE_OPTIMIZE_FOR_DISABLED=true`
- `RENOVATE_REPOSITORY_CACHE=enabled`
- `RENOVATE_USER_AGENT` with the `renovate-runner` project URL
- `LOG_FILE=renovate-log.ndjson` and `LOG_FILE_LEVEL=debug`
- `CI_RENOVATE_IMAGE=ghcr.io/renovatebot/renovate:45`
- `TERM=ansi` and `FORCE_COLOR=3` for colored output

The job runs only for pipeline schedules. It keeps `renovate/cache/renovate/repository/` in the GitLab CI cache. It stores the log file as an artifact for 1 day. `RENOVATE_EXTRA_FLAGS` gives the repository list or the autodiscover flags.

**Run modes.**

| Mode | How to select it | Behavior |
| --- | --- | --- |
| Normal run | `dryRun` is `null` (default) | Renovate creates, updates and deletes branches and pull requests. |
| Extract only | `dryRun=extract` | Renovate scans package files and reports the dependencies. |
| Lookup | `dryRun=lookup` | Renovate also finds the available updates. |
| Full dry run | `dryRun=full` | Renovate logs the branch and pull request actions. It does not do them. |
| Discovery only | `writeDiscoveredRepos=<file>` | Renovate writes the discovered repository list as JSON and exits. |
| One-off rebase | `checkedBranches`, `rebaseAllOpenBranches` (CLI) | Renovate acts as if you selected the boxes in the Dependency Dashboard. |

The environment parser changes `RENOVATE_DRY_RUN=true` to `full` and `false` to `null`. It logs a warning for each change.

**Exit codes.** With `exitCodeForErrors=true` (experimental), the codes `3` to `8` tell the error group of the first repository that ended in an error state. The `Repository finished` log message always contains the code. Section 2.7 and Section 2.25 give the full table.

**Failure modes.** Section 3.3.1 gives the failures of the configuration file. If the Git version is too old, initialization fails with `Init: git version needs upgrading`. In a Containerbase image, Renovate checks that the image version is compatible with the bundled `@containerbase/base` package. A failed check stops initialization. `RENOVATE_X_IGNORE_CONTAINERBASE_VERSION` skips this check.

Sources: `renovate/docs/usage/getting-started/running.md`, `renovate/docs/usage/docker-build-process.md`, `renovate/docs/usage/examples/self-hosting.md`, `renovate/package.json:L4-L8`, `renovate/package.json:L145-L146`, `renovate/tools/docker/Dockerfile:L8-L121`, `renovate/tools/docker/bake.hcl:L62-L109`, `renovate/tools/utils/docker.ts:L32-L42`, `renovate/tools/docker/bin/renovate-entrypoint.sh`, `renovate/tools/docker/bin/renovate`, `renovate/tools/semantic-release-plugin.ts:L74-L127`, `renovate/.github/workflows/build.yml:L1043-L1080`, `renovate/docs/usage/self-hosted-configuration.md` (`dryRun`, `exitCodeForErrors`, `writeDiscoveredRepos`), `renovate/docs/usage/configuration-options.md` (`timezone`), `renovate/lib/workers/repository/update/branch/schedule.ts:L157-L161`, `renovate/lib/workers/global/config/parse/env.ts:L291-L301`, `renovate/lib/workers/global/initialize.ts:L65-L94`. https://github.com/renovatebot/github-action/blob/main/action.yml and `gh release list -R renovatebot/github-action` (accessed 2026-11-28). https://gitlab.com/renovate-bot/renovate-runner/-/blob/main/templates/renovate.gitlab-ci.yml (accessed 2026-11-28). Registry manifests and configuration blobs at `ghcr.io/v2/renovatebot/renovate` and `registry-1.docker.io/v2/renovate/renovate`, and `https://hub.docker.com/v2/repositories/renovate/renovate/tags/<tag>` (accessed 2026-11-28).

## 5.2 Global configuration sources and start-up

**Purpose.** The global configuration (also "admin configuration") holds the options that only the self-hosted administrator can set. It can also hold repository options. Section 3.2 and Section 3.3 own the sources, the precedence, the file formats and the rules for environment variable and CLI names. This subsection gives only the operational summary.

**Sources.** `parseConfigs()` reads five sources: the defaults, the configuration file, the additional configuration file, the environment and the CLI. A later source in this list overrides an earlier one. Presets in `globalExtends` go under the file, environment and CLI values. Section 3.2.2 gives the full assembly order.

| Source | Selection |
| --- | --- |
| Configuration file | `RENOVATE_CONFIG_FILE`, else `config.js` in the current directory. Section 3.3.1 gives the formats. |
| Additional configuration file | `RENOVATE_ADDITIONAL_CONFIG_FILE`. It has a higher priority than the configuration file. |
| Environment | `RENOVATE_<NAME>` for each option, or `RENOVATE_CONFIG` with a JSON5 string. `ENV_PREFIX` replaces the `RENOVATE_` prefix. Section 3.3.2 gives the rules. |
| CLI | `--<kebab-case-name>`. An option with `cli: false` has no flag. Section 3.3.3 gives the rules. |

Two parse steps are important for operation:

- If `forceCli` is `true` (default), Renovate copies the CLI options into `force`, but not `token` and `hostRules`. The documentation states that these values then win over repository settings and `packageRules`.
- If `autodiscover` is `false`, Renovate sets `forkProcessing=enabled` and `onboardingNoDeps=enabled`, unless the value is `disabled`.

**Directories.** `globalInitialize()` sets `TMPDIR` to `RENOVATE_TMPDIR` or to the temporary directory of the operating system. Then it sets the directories:

| Option | Default | Content |
| --- | --- | --- |
| `baseDir` | `$TMPDIR/renovate`, for example `/tmp/renovate` | All local files. Clones go to `repos/<platform>/<repository>/`. |
| `cacheDir` | `<baseDir>/cache` | The file package cache, the repository cache files and the package manager caches. |
| `containerbaseDir` | `<cacheDir>/containerbase` | Tool downloads. Renovate sets it only if `binarySource` is `docker` or `install`. |

`persistRepoData=true` keeps the clones between runs. Renovate can then do a `git fetch` instead of a `git clone`.

**Initialization order.** Section 2.5 gives the order of `globalInitialize()`. For operation, these facts are important. The Git and Containerbase version checks come before the platform initialization (5.1). Renovate registers the global `hostRules` in the `admin` trust tier (5.4). It initializes the package cache (5.7) after the directories. The initialization of Merge Confidence (5.12) is the last step.

Sources: `renovate/docs/usage/getting-started/running.md`, `renovate/docs/usage/config-overview.md`, `renovate/docs/usage/self-hosted-configuration.md` (`forceCli`, `baseDir`, `cacheDir`, `containerbaseDir`, `persistRepoData`), `renovate/lib/workers/global/config/parse/index.ts:L101-L293`, `renovate/lib/workers/global/index.ts:L101`, `renovate/lib/workers/global/initialize.ts:L23-L140`.

## 5.3 Platform authentication

**Purpose.** Renovate needs one platform identity for each run. The documentation recommends a dedicated bot account, for example `@renovate-bot`. Do not share this account with other bots, because the bots can then undo each other's changes. Configure `gitAuthor` with the same identity as the bot account.

**Inputs.** Give the platform credential as `token` (`RENOVATE_TOKEN`, `--token`), or as `username` and `password` where the platform needs them. Set `platform` (default `github`) and `endpoint` for a self-hosted server.

| Platform (`platform`) | Credential | Minimum permissions in the documentation | Notes |
| --- | --- | --- | --- |
| `github` (PAT) | Classic or fine-grained personal access token in `token` | Classic: `repo`, and `workflow` to update GitHub Actions files. Fine-grained: `Members` read (organization), and `Commit statuses`, `Contents`, `Issues`, `Pull requests`, `Workflows` read and write, `Dependabot alerts` read. | For GitHub Enterprise Server, set `endpoint` to `https://<host>/api/v3/`. |
| `github` (GitHub App) | Installation token (`ghs_...`) in `token` | Repository: Administration read; Checks, Commit statuses, Contents, Issues, Merge queues, Pull requests, Workflows read and write; Dependabot alerts, Metadata read. Organization: Members read. | The token expires after 1 hour. A token that does not start with `ghs_` must have the prefix `x-access-token:`. One token covers one organization. |
| `gitlab` | Personal, project or group access token | Scope `api` for real runs, `read_api` for dry runs. Role Developer or higher; Maintainer if only maintainers can merge. | A group access token must have an expiry date. The `renovate-runner` README gives the scopes `read_user`, `api` and `write_repository`. |
| `azure` | PAT, or a Microsoft Entra ID bearer token (JWT) | `Code` read and write; `Work Items` read and write | Renovate detects a JWT from the token format. |
| `bitbucket` (Cloud) | API token in `password`, Atlassian e-mail address in `username` | Repository, pull request read and write; user and workspace read | Membership check of reviewers needs a workspace group. |
| `bitbucket-server` | HTTP access token in `token` | No permission list. The local test steps of the README give the bot write access to the project. | Set `username` if it is not `@renovate-bot`. A project or repository HTTP access token works only as `token`. With MySQL or MariaDB, set `unicodeEmoji=false`. |
| `gitea`, `forgejo` | PAT in `token` | `repo` read and write; `user` read; `issue` read and write and `organization` read from version `1.20.0` | Add `read:packages` for packages. The account must have a full name and an e-mail address. |
| `gerrit` | HTTP access token in `password` | The account must be able to give Code-Review +2 to its own changes for automerge. | - |
| `codecommit` | IAM access key in `username`, secret in `password`, session token in `token`, or the `AWS_*` variables | An IAM policy with 15 `codecommit:` actions, for example `codecommit:GitPull`, `codecommit:GitPush` and `codecommit:CreatePullRequest`. | An IAM role needs the AWS CLI and the Git credential helper. |
| `scm-manager` | API key in `RENOVATE_TOKEN` | Read, pull, push and create pull requests on each repository. | The user must have a name and an e-mail address. Install the Review Plugin 3.11.0 or later. The README calls the platform experimental. |

The documentation of `username` states that it is necessary only for `bitbucket` with `username` and `password`. In other cases, Renovate uses the token to find its user name. For a GitHub App, the user name is `<app-slug>[bot]`. The `gitAuthor` of a GitHub App must contain the user ID and the user name with the `users.noreply.` domain. The GitHub README states that Renovate detects both values if they are absent. Without `gitAuthor`, `setGitAuthor()` uses `Renovate <renovate@whitesourcesoftware.com>`. On github.com, Renovate logs a warning for this default address. The warning states that a Mend-owned account uses this address. Mend turns on "Vigilant Mode" for that account. Thus GitHub marks unsigned commits with this address as `Unverified`.

**Token for github.com.** If the platform is not github.com, set `RENOVATE_GITHUB_COM_TOKEN` to a github.com PAT. Any account works, and read-only access is enough. Renovate uses it for changelogs and for some tools, to get a higher API rate limit. The environment parser adds this host rule: `{ hostType: 'github', matchHost: 'github.com', token }`. The old name `GITHUB_COM_TOKEN` still works and takes precedence. It is deprecated. Without such a token, the github.com rate limit can make lookups unreliable. Renovate can then close and open pull requests again. `githubTokenWarn=false` stops the warning about the absent token.

**GitHub Packages credentials.** The GitHub platform README states this behavior. If `RENOVATE_X_GITHUB_HOST_RULES` has a value and the endpoint is github.com, Renovate adds host rules with the platform token. The rules are for `ghcr.io`, `npm.pkg.github.com` and `maven`, `nuget` and `rubygems` on `pkg.github.com`. The code in `lib/modules/platform/github/index.ts` agrees. But `private-packages.md` describes the same rules as automatic. The README states that the maintainers moved the feature back to experimental, because it did not work correctly with GitHub App tokens.

Sources: `renovate/docs/usage/getting-started/running.md`, `renovate/lib/modules/platform/github/readme.md`, `renovate/lib/modules/platform/gitlab/readme.md`, `renovate/lib/modules/platform/azure/readme.md`, `renovate/lib/modules/platform/bitbucket/readme.md`, `renovate/lib/modules/platform/bitbucket-server/readme.md`, `renovate/lib/modules/platform/gitea/readme.md`, `renovate/lib/modules/platform/forgejo/readme.md`, `renovate/lib/modules/platform/gerrit/readme.md`, `renovate/lib/modules/platform/codecommit/readme.md`, `renovate/lib/modules/platform/scm-manager/readme.md`, `renovate/docs/usage/getting-started/private-packages.md`, `renovate/lib/workers/global/config/parse/env.ts:L333-L341`, `renovate/lib/modules/platform/github/index.ts:L330-L361`, `renovate/lib/modules/platform/github/utils.ts:L8-L24`, `renovate/lib/util/git/index.ts:L375`. https://gitlab.com/renovate-bot/renovate-runner/-/blob/main/README.md (accessed 2026-11-28).

## 5.4 Private registries, `hostRules` and encrypted values

**Purpose.** Renovate needs more credentials than the platform token in four cases. The cases are private presets, version lookups, changelog lookups, and package manager commands that update lock files or checksums. `hostRules` holds these credentials. Renovate does its own HTTP lookups and adds the authentication headers. It does not use the package managers for lookups.

**Host rule fields.**

| Field | Type, default | Meaning |
| --- | --- | --- |
| `matchHost` | string | A domain, a host name or a base URL. |
| `hostType` | string | A platform name or a datasource name. |
| `readOnly` | boolean | Matches only requests that do not change data. |
| `token` | string | Bearer token, unless `authType` changes the type. |
| `username`, `password` | string | Basic authentication. |
| `authType` | string, `Bearer` | Authorization type. `Token-Only` sends the token alone. |
| `headers` | object | Extra request headers. `allowedHeaders` filters them for rules that are not from the administrator. |
| `timeout` | integer (ms) | Request timeout. Without it, a request times out after 60000 ms. |
| `concurrentRequestLimit` | integer, `null` | Maximum parallel requests to the host. |
| `maxRequestsPerSecond` | integer, `0` | Maximum request rate. |
| `maxRetryAfter` | integer (s), `60` | Longest `Retry-After` delay that Renovate waits for. |
| `abortOnError`, `abortIgnoreStatusCodes` | boolean `false`; number array | Stop the repository run on an HTTP error, except for the listed codes. |
| `enabled` | boolean, `true` | `false` blocks all requests to the host. |
| `enableHttp2` | boolean, `false` | HTTP/2. Renovate ignores it if a proxy is active. |
| `keepAlive` | boolean, `false` | HTTP keep-alive agents. |
| `insecureRegistry` | boolean, `false` | Docker registry over HTTP. |
| `artifactAuth` | array, `null` | Managers that get the credentials for artifact updates. Allowed value: `composer`. Experimental. |
| `httpsCertificateAuthority`, `httpsCertificate`, `httpsPrivateKey` | string (PEM), `null` | TLS trust and client certificate. |
| `allowInternal` | boolean | Grant or veto of internal addresses. Only global configuration and trusted inherited configuration can set it. See 5.8. |

**Match rules for `matchHost`.** The documentation gives three forms:

- A URL with a path, for example `https://registry.company.com/nested/path/`, matches only URLs with that prefix.
- A URL with a protocol and no path, for example `https://registry.company.com`, matches that host and no subdomain.
- A name without a protocol, for example `company.com`, matches the host and all its subdomains.

In the code, `matchesHost()` compares a URL `matchHost` as a prefix of the request URL, without user information. A URL `matchHost` that ends with `/` also matches the same path without the `/`. The code compares a bare name with the host name, or with the host name suffix `.<matchHost>`. The documentation states that a `matchHost` with a port or a path but no scheme, for example `domain.com:9118`, counts as `https://domain.com:9118`.

**Order of evaluation.** `hostRules.find()` does these steps for each request:

1. It sorts all rules by rank, then by the length of `matchHost`. Rank 3: `matchHost` and (`hostType` or `readOnly`). Rank 2: `matchHost` only. Rank 1: `hostType` only. Rank 0: neither.
2. It keeps each rule whose `hostType`, `matchHost` and `readOnly` all match. A rule that matches `readOnly` can have any `hostType`.
3. It merges the kept rules in sort order. Thus the most specific rule wins for each field.
4. It resolves `headers` for each trust tier: `untrusted` (repository configuration and its presets), then `inherit`, then `admin`. The administrator headers come last and win.
5. It resolves `enabled` from the `admin` tier first, then `inherit`, then `untrusted`.
6. It computes the internal host grant from the `admin` and `inherit` tiers only. An administrator `allowInternal: false` is a veto.

If the result has no `token`, `username` or `password`, `findMatchingRule()` falls back to the platform host type of the same family. For example, a `github-tags` request uses a `github` rule. It also uses a `github` rule for the github.com API and the GitHub endpoint host. A `go-proxy` request takes only the authentication fields of a `go` rule.

`applyHostRule()` then selects the authentication. It uses the first case that applies:

1. The request has `noAuth`: no authentication.
2. The request already has an authorization header, a `password` or a `token`: Renovate keeps it.
3. The rule has a `password`: Basic authentication with `username` and `password`.
4. The rule has a `token`: Bearer authentication, or the `authType` of the rule.

**Credentials for package manager commands.** Package managers do not read `hostRules`. Renovate converts the rules for each manager. Examples from the documentation:

| Manager | How Renovate passes credentials |
| --- | --- |
| `bundler` | Environment variables for rules with `hostType=rubygems`. |
| `composer` | `COMPOSER_AUTH` with tokens for `github.com`, `gitlab.com` and `hostType=packagist` rules. |
| `gomod` | `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_0` and `GIT_CONFIG_VALUE_0` with a `url.https://x-access-token:<token>@github.com/.insteadOf` rewrite. |
| `poetry` | `POETRY_HTTP_BASIC_<SOURCE>_USERNAME` and `POETRY_HTTP_BASIC_<SOURCE>_PASSWORD`. |
| `pip-compile` | Environment variables for `--index-url` and `--extra-index-url` in the `.in` file. It needs the `keyring` and `keyrings.envvars` Python packages outside Containerbase. |
| `pipenv` | `USERNAME` and `PASSWORD` variables, if the `Pipfile` source uses them. |
| `npm` | A host rule, or `npmrc` (`npmrcMerge` merges it with the repository `.npmrc`), or `npmToken`. |

The documentation states that it does not give the full list. The code is the only full source.

**Host rules from environment variables.** With `detectHostRulesFromEnv=true`, Renovate makes host rules from environment variables. A name has an optional `RENOVATE_` prefix, a datasource name or `GITHUB`, `_`, the host, `_`, and a field name. The field names are `TOKEN`, `USERNAME`, `PASSWORD`, `HTTPSPRIVATEKEY`, `HTTPSCERTIFICATE` and `HTTPSCERTIFICATEAUTHORITY`. A hyphen becomes `__` and a period becomes `_`. For example, `NPM_REGISTRY_NPMJS_ORG_TOKEN=abc123` gives a `npm` rule for `registry.npmjs.org`. The host part is optional. Renovate ignores names with the prefixes `npm_config_`, `npm_lifecycle_` and `npm_package_`.

**Secrets and variables.** Section 3.13.1 gives the syntax. For operation, these facts are important. The administrator defines `secrets` and `variables` in the global configuration or in a `repositories[]` entry. Both options are global-only, so a repository cannot define its own secrets. Renovate redacts secret values in logs. It does not redact `variables`.

**Encrypted values (older method).** Section 3.13.2 owns this topic: the `encrypted` format, the decryption steps, the scope check, the errors, `encryptedWarning`, `RENOVATE_X_ENCRYPTED_STRICT` and the PGP library. The run-time tasks of the administrator are these:

- Put the PGP private key in `privateKey` (or `privateKeyPath`). Put the old key in `privateKeyOld` during a key rotation. Renovate accepts a base64-encoded private key.
- With GnuPG 2.4 or later, disable the AEAD preferences of the key. Do not give the key a passphrase.
- Do not put encrypted values in the administrator configuration. `private-packages.md` states that they do not work there.
- To prepare a migration away from encryption, set `encryptedWarning`. Users then see the warning text, for example on the Dependency Dashboard.
- For the PGP runtime switches (`RENOVATE_X_PGP_RUNTIME`, `RENOVATE_X_USE_OPENPGP`) and `RENOVATE_X_ENCRYPTED_STRICT`, see Section 5.6.

The documentation states that Renovate logs a warning for encrypted values that are not PGP. The code at the snapshot commit has only PGP decryption (see Section 3.13.2). Mend-hosted Renovate does not read encrypted values from repository files. See Section 8.12.

**Container registries.** `docker.md` gives these credential forms for the `docker` host type:

| Registry | `username` | `password` or other |
| --- | --- | --- |
| Docker Hub (`matchHost: docker.io`) | Account name | Password or token |
| AWS ECR | AWS access key ID | Secret access key |
| AWS ECR, alternative | `AWS` | Output of `aws ecr get-login-password` |
| Google Artifact Registry or GCR, service account | `_json_key` | Full service account JSON. Artifact Registry also accepts `_json_key_base64` with base64 JSON. |
| Google, short-lived token | `oauth2accesstoken` | Access token, for example from `google-github-actions/auth` |
| Google, Application Default Credentials (self-hosted only) | none | No credentials. Renovate gets them through `google-auth-library`. |

Sources: `renovate/docs/usage/getting-started/private-packages.md`, `renovate/docs/usage/configuration-options.md` (`hostRules`, `hostRules.matchHost`), `renovate/docs/usage/environment-variable-handling.md`, `renovate/docs/usage/self-hosted-configuration.md` (`detectHostRulesFromEnv`, `privateKey`, `privateKeyOld`, `secrets`, `variables`, `encryptedWarning`), `renovate/docs/usage/self-hosted-experimental.md`, `renovate/docs/usage/docker.md` (registry authentication), `renovate/lib/config/options/index.ts:L3276-L3460`, `renovate/lib/config/options/index.ts:L3921`, `renovate/lib/util/host-rules.ts:L649-L870`, `renovate/lib/util/http/host-rules.ts:L33-L280`, `renovate/lib/util/http/http.ts:L234`, `renovate/lib/config/secrets.ts:L12-L18`, `renovate/lib/config/decrypt.ts:L60-L200`.

## 5.5 Key global-only options

**Purpose.** At the clone commit, 113 options in `lib/config/options/index.ts` carry `globalOnly: true`. If a repository configuration sets one of them, the validator adds the warning "The "<key>" option is a global option reserved only for Renovate's global configuration...". It does not validate the value further. (Inference: the value has no effect, because the code reads global-only options from `GlobalConfig`.) Some options also accept values from inherited configuration (`inheritConfigSupport`). Appendix A lists all options. The tables below give the options that control operation and security. The environment variable of each option is `RENOVATE_` and the option name in upper snake case (Section 3.3.2).

**Command execution and child process environment.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `allowedCommands` | string array, `[]` | Regular expressions. A `postUpgradeTasks` command runs only if one pattern matches the compiled command. With `[]`, no command runs. The code calls `regEx(pattern).test()`, so only `^` and `$` anchor a pattern. The old name is `allowedPostUpgradeCommands`. |
| `allowShellExecutorForPostUpgradeCommands` | boolean, `false` | Runs `postUpgradeTasks` commands in a shell. The documentation warns that an allowlist cannot reliably block shell features. |
| `allowedUnsafeExecutions` | string array, `[]` | Allows implicit commands: `bazelModDeps`, `goGenerate`, `gradleWrapper`, `mise`, `pixi`. Without `gradleWrapper`, Renovate does not run `./gradlew`. |
| `allowScripts` | boolean, `false` | Allows install scripts of package managers. A script runs only if the repository also sets `ignoreScripts=false` (default `true`). The `npm`, `yarn`, `pnpm`, `bun`, `composer` and `copier` code reads it. |
| `allowPlugins` | boolean, `false` | Allows Composer plugins. The repository can still set `ignorePlugins=true`. |
| `allowCustomCrateGitRegistries` | boolean, `false` | Allows clones of Cargo `git` registries other than crates.io. |
| `allowCustomJuliaRegistries` | boolean, `false` | Allows clones of Julia registries other than General. |
| `allowedEnv` | string array, `[]` | Names (exact, glob or regex) that a repository can set in `env`. It does not limit the administrator. A violation always stops the repository run. |
| `customEnvVariables` | object, `{}` | Variables for every child process and sidecar. Sources do not agree about overrides. See 5.9. |
| `exposeAllEnv` | boolean, `false` | Passes the whole Renovate environment to child processes. It also allows variable substitution in `.npmrc`. |
| `processEnv` | object, `{}` | Sets Renovate's own environment from the configuration file. Values must be strings. Not available through CLI or environment. |
| `executionTimeout` | integer (minutes), `15` | Default timeout of child processes. |
| `gitTimeout` | integer (ms), `0` | Time after the last output on `stdout` or `stderr` before Renovate sends `SIGINT` to Git. With `0`, the code sets no Git timeout. The Cargo and Julia registry clones then use `executionTimeout` for their lock. |
| `binarySource` | string, `install` | `global`, `install`, `hermit` or `docker`. `install` falls back to `global` outside Containerbase. `docker` is deprecated. Section 4.10 owns this option and the `docker*` sidecar options. |

**Directories, cache and storage.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `baseDir`, `cacheDir`, `containerbaseDir` | string | See 5.2. |
| `persistRepoData` | boolean, `false` | Keeps clones between runs. |
| `repositoryCache` | string, `disabled` | `enabled` reads and writes the repository cache. `reset` writes a new cache and ignores the old one. |
| `repositoryCacheType` | string, `local` | `local`, or an S3 URI, for example `s3://bucket-name/dir/`. |
| `repositoryCacheForceLocal` | boolean, `false` | Also writes the S3 repository cache to the local cache directory. |
| `s3Endpoint`, `s3PathStyle` | string; boolean `false` | S3 client endpoint and `forcePathStyle`. |
| `redisUrl`, `redisPrefix` | string | Redis package cache, and a key prefix. |
| `cacheHardTtlMinutes` | integer, `7 * 24 * 60` (10080) | Hard TTL of package cache entries. See 5.7. |
| `cacheTtlOverride` | object, `{}` | Soft TTL in minutes for each namespace. Experimental. |
| `cachePrivatePackages` | boolean, `false` | Also caches lookup results that are private. |
| `httpCacheTtlDays` | integer, `90` | Lifetime of HTTP cache entries in the repository cache. `0` deletes them. |
| `presetCachePersistence` | boolean, `false` | Stores resolved presets in the package cache for 15 minutes. `cacheTtlOverride` can change this time. The documentation warns that private presets can leak between repositories. |

**Repository discovery.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `repositories` | array | Repository names or objects with `repository` and per-repository options. Environment: comma-separated `RENOVATE_REPOSITORIES`. |
| `autodiscover` | boolean, `false` | Runs on every repository that the account can access. |
| `autodiscoverFilter` | string array | Glob (case-insensitive) or regex on `owner/repository`. The results of each filter add up. |
| `autodiscoverNamespaces` | string array | Platform-side filter by group or organization. On Gitea and Forgejo, `autodiscoverTopics` takes precedence. |
| `autodiscoverProjects` | string array | Filter by project name (Bitbucket). |
| `autodiscoverTopics` | string array | The documentation states that all listed topics apply. In the code, GitHub keeps a repository with any listed topic. Gitea and Forgejo share one implementation. It sends one query for each topic and joins the results. GitLab sends one `topic` query parameter with a comma-separated list. |
| `autodiscoverRepoSort`, `autodiscoverRepoOrder` | string, `null` | Server-side sort for `forgejo`, `gitea` and `gitlab`. |
| `includeMirrors` | boolean, `false` | Includes mirror repositories in autodiscovery. GitLab only. |
| `optimizeForDisabled` | boolean, `false` | Reads the configuration file before the clone. Skips the repository if it has `"enabled": false`. |
| `requireConfig` | string, `required` | `required`, `optional` or `ignored`. |

**Configuration pull request (`onboarding`).** Renovate opens a pull request with the title "Configure Renovate" in a repository without configuration. The documentation calls it the "onboarding" pull request.

| Option | Type, default | Semantics |
| --- | --- | --- |
| `onboarding` | boolean, `true` | Creates a configuration pull request first. |
| `onboardingBranch` | string, `renovate/configure` | Independent of `branchPrefix`. A change can open new configuration pull requests. |
| `onboardingConfig` | object, `{ $schema, extends: ['config:recommended'] }` | Content of the proposed file. Renovate merges it with the default. Set `extends: []` to remove the preset. |
| `onboardingConfigFileName` | string, `renovate.json` | File name in the configuration pull request. |
| `onboardingPrTitle` | string, `Configure Renovate` | A change can open new configuration pull requests. |
| `onboardingCommitMessage` | string, `null` | Commit message. |
| `onboardingNoDeps` | string, `auto` | `auto` gives `disabled` with autodiscover and `enabled` without it. |
| `onboardingAutoCloseAge` | integer (days), `null` | After this age, Renovate stops and closes the configuration pull request. |
| `onboardingRebaseCheckbox` | boolean, `false` | Adds a rebase box to the configuration pull request. Experimental. |
| `configFileNames` | string array, `null` | Extra file names. Renovate checks them before the built-in list. |

**Platform, Git and commits.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `platform` | string, `github` | One of `azure`, `bitbucket`, `bitbucket-server`, `codecommit`, `forgejo`, `gerrit`, `gitea`, `github`, `gitlab`, `local`, `scm-manager`. |
| `endpoint` | string, `null` | API base URL. Renovate adds a slash at the end. |
| `token`, `username`, `password` | string | Platform credentials. |
| `gitUrl` | string, `default` | `default` (platform HTTPS URL), `ssh` (platform SSH URL), `endpoint` (URL from `endpoint`). |
| `gitNoVerify` | string array, `['commit', 'push']` | Git commands that get `--no-verify`. |
| `gitPrivateKey`, `gitPrivateKeyPassphrase` | string | PGP or SSH key for commit signatures. The passphrase works for SSH keys only. Renovate configures the key in the clone before the first commit. |
| `forkToken`, `forkOrg`, `forkCreation` | string; string; boolean `true` | Fork mode: Renovate pushes branches to a fork and opens pull requests on the parent. Experimental. GitHub only. |
| `ignorePrAuthor` | boolean, `false` | Reads all pull requests, not only those of the bot. Use it after a change of the bot account. |
| `prCommitsPerRunLimit` | integer, `0` (no limit) | Maximum commits in one run. |
| `prCacheSyncMaxPages` | integer, `100` | Pages for the pull request cache sync. Experimental. |
| `dockerMaxPages` | integer, `20` | Maximum pages of Docker tags. |
| `bbUseDevelopmentBranch` | boolean, `false` | Uses the Bitbucket development branch. |
| `unicodeEmoji` | boolean, `true` | Replaces emoji short codes with Unicode. |
| `userAgent` | string, `Renovate/{{renovateVersion}} (https://github.com/renovatebot/renovate)` | `user-agent` header of each request. |

`gitAuthor` and `platformCommit` are repository-level options, not global-only. `forkProcessing` is also a repository option, but the global parser changes it when `autodiscover` is `false` (see 5.2).

`platformCommit` (`auto` (default), `enabled`, `disabled`) applies only to a GitHub App. With it, Renovate makes commits through the GitHub API instead of `git`. GitHub can then sign the commits. GitHub sets the author, and Renovate ignores `gitAuthor`. `gitPrivateKey` is the alternative for other credentials. Before the first commit in a clone, Renovate imports a PGP key with `gpg`. Then it sets `user.signingkey`, `commit.gpgsign true` and `gpg.format` in the local Git configuration. For PGP with Gerrit, it also sets `push.gpgSign if-asked`. A PGP key must not have a passphrase in a headless environment.

**Presets, inheritance and detection.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `globalExtends` | string array | Presets that Renovate resolves at start-up as global configuration. They can contain global-only options. Renovate fetches them before platform initialization, with the administrator `hostRules`, `internalHostAccess`, `platform` and `endpoint`. A private preset thus needs a host rule. |
| `migratePresets` | object, `{}` | Replaces or removes (empty string) preset names. |
| `inheritConfig` | boolean, `false` | Reads `inheritConfigFileName` from `inheritConfigRepoName` before each repository. |
| `inheritConfigRepoName` | string, `{{parentOrg}}/renovate-config` | Repository on the same platform. |
| `inheritConfigFileName` | string, `org-inherited-config.json` | Path in that repository. |
| `inheritConfigStrict` | boolean, `false` | A file that does not exist stops the run with a configuration error. |
| `inheritConfigTrusted` | boolean, `false` | Treats `hostRules` of inherited configuration as the `inherit` trust tier. Experimental. |
| `detectGlobalManagerConfig` | boolean, `false` | Imports `~/.npmrc` into `npmrc` with `npmrcMerge=true`. |
| `detectHostRulesFromEnv` | boolean, `false` | See 5.4. |
| `goEnvFromHostRules` | boolean, `false` | Derives `GOPROXY`, `GONOPROXY` and `GONOSUMDB` from host rules. Experimental. |

**HTTP, network and Merge Confidence.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `allowedHeaders` | string array, `['X-*']` | Header names that repository and preset `hostRules` can set. A value replaces the default. |
| `internalHostAccess` | string, `warn` | `allow`, `warn` or `block`. Experimental. See 5.8. |
| `useCloudMetadataServices` | boolean, `true` | `false` sets `AWS_EC2_METADATA_DISABLED=true` and `METADATA_SERVER_DETECTION=none`. Set it as an environment variable only. |
| `mergeConfidenceEndpoint` | string, `https://developer.mend.io/` | Merge Confidence API base URL. See 5.12. |
| `mergeConfidenceDatasources` | string array, `go`, `maven`, `npm`, `nuget`, `packagist`, `pypi`, `rubygems` | Datasources that Renovate queries. |

**Run control and reports.**

| Option | Type, default | Semantics |
| --- | --- | --- |
| `force` | object | Configuration that overrides the repository. Renovate converts it into a package rule that matches all packages. |
| `forceCli` | boolean, `true` | Moves CLI options into `force`. |
| `configValidationError` | boolean, `false` | Configuration validation problems become errors and a non-zero exit code. |
| `reportType`, `reportPath`, `reportFormatting` | string `null`; string; boolean `false` | Run report: `logging` (INFO log), `file` (path) or `s3` (S3 URI). Experimental. |
| `logContext` | string, `null` | Context ID in each JSON log record. Without it, Renovate uses a random ID. |
| `productLinks` | object | Documentation, help and home page URLs in messages. |
| `deleteConfigFile`, `deleteAdditionalConfigFile` | boolean, `false` | Delete the global configuration files after Renovate reads them. |

Sources: `renovate/docs/usage/self-hosted-configuration.md`, `renovate/lib/config/options/index.ts` (the option object of each table row), `renovate/lib/config/validation.ts:L325-L345`, `renovate/lib/workers/repository/update/branch/execute-post-upgrade-commands.ts:L74-L222`, `renovate/lib/modules/manager/npm/post-update/npm.ts:L254`, `renovate/lib/modules/manager/npm/post-update/pnpm.ts:L352-L358`, `renovate/lib/modules/manager/composer/utils.ts:L46-L50`, `renovate/lib/modules/manager/gradle/artifacts.ts:L37-L42`, `renovate/lib/workers/global/initialize.ts:L111-L119`, `renovate/lib/modules/platform/github/index.ts:L403-L409`, `renovate/lib/modules/platform/gitlab/index.ts:L208-L209`, `renovate/lib/modules/platform/gitea/index.ts:L395-L410`, `renovate/lib/modules/platform/forgejo/index.ts:L4`, `renovate/lib/util/git/config.ts:L43-L46`, `renovate/lib/modules/datasource/crate/index.ts:L464-L465`, `renovate/docs/usage/configuration-options.md` (`platformCommit`). A parse of `index.ts` with `spec/tools/05-selfhosted/opts.py` gave the option count. A `grep -c 'globalOnly: true'` gave the same count.

## 5.6 Experimental environment variables

**Purpose.** Experimental variables work around problems of other services, or test new behavior. They do not follow Semantic Versioning. Any version can remove them or change them. Renovate does not parse them as normal configuration.

| Variable | Value | Effect | Default |
| --- | --- | --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | URL | Exports OpenTelemetry traces to the endpoint. | unset |
| `RENOVATE_PAGINATE_ALL` | any | Paginates all GitHub requests. Without it, Renovate stops after 10 pages. | unset |
| `RENOVATE_X_DOCKER_HUB_DISABLE_LABEL_LOOKUP` | any | Skips labels (for example `sourceUrl`) from manifest annotations on `https://index.docker.io`. Changelogs and label-based rules then do not work. | unset |
| `RENOVATE_X_DOCKER_HUB_TAGS_DISABLE` | any | Uses the Docker registry API instead of the Docker Hub API for tags. | unset |
| `RENOVATE_X_DOCKER_PAGINATION_ALLOW_CROSS_ORIGIN` | any | Follows `next` links to another origin. This disables a security control. | unset |
| `RENOVATE_X_ENCRYPTED_STRICT` | `"true"` | An `encrypted` object without `privateKey` gives a configuration error issue. | unset |
| `RENOVATE_X_EXEC_GPID_HANDLE` | any | Stops the whole process group of a stopped child process. | unset |
| `RENOVATE_X_GITLAB_AUTO_APPROVE_TOKEN` | token | Token for GitLab approvals when `autoApprove` is on. | unset |
| `RENOVATE_X_GITLAB_AUTO_MERGEABLE_CHECK_ATTEMPS` | integer | Attempts to check that a GitLab pull request can merge. Delay: `RENOVATE_X_GITLAB_MERGE_REQUEST_DELAY * attempt * attempt` ms. | `5` (maximum 13.75 s) |
| `RENOVATE_X_GITLAB_BRANCH_STATUS_CHECK_ATTEMPTS` | integer | Attempts to check the branch status. | `2` |
| `RENOVATE_X_GITLAB_BRANCH_STATUS_DELAY` | ms | Time for GitLab to create a pipeline. | `1000` |
| `RENOVATE_X_GITLAB_MERGE_REQUEST_DELAY` | ms | Delay before automerge. | `250` |
| `RENOVATE_X_GITLAB_SKIP_STATUS_WITHOUT_PIPELINE` | `true` | Skips the status check if a commit has no pipeline. | unset |
| `RENOVATE_X_HARD_EXIT` | any | Calls `process.exit()` after the work. | unset |
| `RENOVATE_X_IGNORE_CONTAINERBASE_VERSION` | any | Skips the Containerbase version check. Set it in the process environment, not in `customEnvVariables`. | unset |
| `RENOVATE_X_IGNORE_RE2` | any | Uses Node.js `RegExp` instead of `RE2`. | unset |
| `RENOVATE_X_NUGET_DOWNLOAD_NUPKGS` | any | Downloads `nupkg` files for metadata. | unset |
| `RENOVATE_X_NUGET_PAGINATION_ALLOW_CROSS_ORIGIN` | any | Follows NuGet `next` links to another origin. This disables a security control. | unset |
| `RENOVATE_X_PGP_RUNTIME` | `js-java`, `wasm-java`, `wasm-dotnet` | PGP runtime for decryption. | `wasm-java` |
| `RENOVATE_X_PLATFORM_VERSION` | version string | Server version of Bitbucket Server, Forgejo or GitLab. Renovate skips the API check. | unset |
| `RENOVATE_X_REBASE_PAGINATION_LINKS` | any | Rewrites GitHub Enterprise Server pagination links to `endpoint`. | unset |
| `RENOVATE_X_SQLITE_BUSY_TIMEOUT` | ms | SQLite busy timeout. | `5000` |
| `RENOVATE_X_SQLITE_PACKAGE_CACHE` | any | Uses SQLite for the package cache. Redis takes precedence. | unset |
| `RENOVATE_X_STATIC_REPO_CONFIG_FILE` | path | JSON configuration that Renovate applies before the repository file. An invalid or absent file stops the scan. | unset |
| `RENOVATE_X_SUPPRESS_PRE_COMMIT_WARNING` | any | Removes the pre-commit warning from pull request bodies. | unset |
| `RENOVATE_X_USE_OPENPGP` | `true` | Uses `openpgp` for decryption. Not with `RENOVATE_X_PGP_RUNTIME`. | unset |
| `RENOVATE_X_YARN_PROXY` | any | Configures a global Yarn proxy from the proxy variables. | unset |

The code reads more variables that `self-hosted-experimental.md` does not list:

| Variable | Effect in the code | Documentation |
| --- | --- | --- |
| `RENOVATE_X_GITHUB_HOST_RULES` | Adds GitHub Packages host rules on github.com (5.3). | GitHub platform README |
| `RENOVATE_X_CLEAR_HOOKS` | Allows an unsafe `hooksPath` in `simple-git` and sets `core.hooksPath=/dev/null` in the clone. | Not documented. |
| `RENOVATE_X_DISABLE_HTTP_MEMCACHE` | Turns off the in-memory HTTP response cache. | Not documented. |
| `RENOVATE_TMPDIR` | Sets `TMPDIR` and thus the default `baseDir`. | Not documented. |
| `RENOVATE_TRACING_CONSOLE_EXPORTER`, `RENOVATE_TRACING_FILE_EXPORTER_PATH` | Trace exporters (5.11). | `opentelemetry.md` |

Nine retired experimental variables now map to options, for example `RENOVATE_X_S3_ENDPOINT` to `s3Endpoint`. Section 3.3.2 (Table 3-1) lists them.

Sources: `renovate/docs/usage/self-hosted-experimental.md`, `renovate/docs/usage/config-overview.md`, `renovate/lib/workers/global/config/parse/env.ts:L161-L190`, `renovate/lib/modules/platform/github/index.ts:L330-L361`, `renovate/lib/util/git/config.ts:L29-L31`, `renovate/lib/util/git/index.ts:L519-L521`, `renovate/lib/util/http/http.ts:L256`, `renovate/lib/workers/global/initialize.ts:L25`, `renovate/lib/util/http/github.ts:L494-L513`, `renovate/lib/util/cache/package/impl/sqlite.ts:L27-L28`.

## 5.7 Cache

**Purpose.** Renovate has three cache layers. The package cache keeps lookup results across repositories and runs. The repository cache keeps the state of one repository across runs. The memory cache keeps results inside one run.

**Package cache back end.** `lib/util/cache/package/backend.ts` selects one back end at start-up, in this order:

1. If `redisUrl` has a value, Renovate uses Redis.
2. Else, if `RENOVATE_X_SQLITE_PACKAGE_CACHE` and `cacheDir` have values, Renovate uses SQLite.
3. Else, if `cacheDir` has a value, Renovate uses the file back end.

`cacheDir` always has a value after start-up (5.2). Thus the file back end is the default. If no back end is active, `get` returns nothing and `set` does nothing.

| Back end | Storage | Key | Expiry | Clean-up at the end of a run |
| --- | --- | --- | --- | --- |
| File | `cacache` store at `<cacheDir>/renovate/renovate-cache-v1` | `<namespace>-<key>` | `expiry` metadata on each entry | Deletes expired entries and entries without expiry metadata. Then `cacache.verify` collects unreferenced content. |
| SQLite | `<cacheDir>/renovate/renovate-cache-sqlite/db.sqlite`, WAL mode | primary key (`namespace`, `key`) | `expiry` column in Unix seconds | Deletes rows with `expiry <= unixepoch()`. |
| Redis | Redis or Redis Cluster | `<redisPrefix><namespace>-<key>` | `SET ... EX <seconds>` | None. Redis expires the keys. |

The Redis URL forms are `redis://`, `rediss://` (TLS), `redis+cluster://` and `rediss+cluster://`. The client uses RESP 2, a ping each 30000 ms, and a reconnect delay of `min(retries * 100, 3000)` ms. A connection error gives one warning, and the client connects again. Each value is an envelope: an 8-byte header with the magic bytes `0x11 0x91`, a format version and the time of storage, then brotli-compressed JSON. A `set` with a TTL of 0 or less deletes the entry.

**Namespaces.** The code declares 108 static namespaces. One of them is `_test-namespace`. 88 have the form `datasource-<id>`. Others are `changelog-<platform>-release`, `changelog-<platform>-notes@v2`, `github-releases-datasource-v2`, `github-tags-datasource-v2`, `github-branches-datasource-v1`, `merge-confidence`, `preset`, `terraform-provider-hash` and `url-sha256`. Each datasource also has `datasource-releases-<id>` for release lists. `self-hosted-configuration.md` states that release lists go to `datasource-{datasource}`. The code uses `datasource-releases-<id>` for `getReleases()` results. (Inference: the documentation is out of date on this point.)

**TTLs.**

| Cached data | Soft TTL | Code location |
| --- | --- | --- |
| Release lists from `getReleases()` | 15 minutes, or the `cacheTtlOverride` value | `lib/modules/datasource/index.ts:L169` |
| Results of `withCache()` | `ttlMinutes`, default 30 | `lib/util/cache/package/with-cache.ts:L69` |
| HTTP responses in a package HTTP cache provider | `softTtlMinutes`, default 15 | `lib/util/http/cache/package-http-cache-provider.ts` |
| Presets with `presetCachePersistence=true` | 15 minutes | `lib/config/presets/index.ts:L168-L173` |
| Merge Confidence results | 60 minutes | `lib/util/merge-confidence/index.ts:L214` |
| HTTP cache in the repository cache | `httpCacheTtlDays`, default 90 days | `lib/util/cache/repository/http-cache.ts` |

`cacheTtlOverride` selects a value in this order: an exact namespace match first, then the longest glob or regex pattern that matches. The hard TTL is `max(soft TTL, cacheHardTtlMinutes)`. `withCache()` uses the hard TTL only with `fallback: true`. In that case, if the upstream call fails after the soft TTL, Renovate returns the stale value until the hard TTL ends. Without `fallback`, the hard TTL equals the soft TTL.

**Private data.** `getReleases()` caches a result only if the datasource supports the `isPrivate` flag and the result is not private. `cachePrivatePackages=true` forces the cache for all results. `withCache()` also skips results that are not public, unless `cachePrivatePackages=true`. Renovate hashes user information and query strings of URLs in cache keys, and it strips credentials from metadata URLs before it caches a result.

**Repository cache.** With `repositoryCache=enabled`, Renovate loads the cache of the repository at initialization and saves it at the end. The content includes extraction results, branch state and the configuration file name. It also includes the HTTP cache (`httpCache`, `httpCacheHead`), pull request comment hashes and the state of the configuration pull request.

| Type | Location |
| --- | --- |
| `local` | `<cacheDir>/renovate/repository/<platform>/<repository>.json` |
| `s3://bucket/dir/` | Object `<dir><platform>/<repository>/cache.json`, `ContentType: application/json`. Renovate adds a slash at the end of `dir` if it is absent. |

Each record has `revision` (13 at the clone commit), `repository`, `fingerprint`, `payload` (compressed base64) and `hash`. Renovate ignores the stored payload if the fingerprint does not match. It does not write the cache if the hash did not change. A type other than `local` or `s3` gives a warning, and Renovate uses `local`. The S3 client uses the AWS SDK v3 default credential chain, `s3Endpoint` and `s3PathStyle`. The documentation states that S3 holds only the repository cache. Use Redis to keep the package cache remotely.

**Memory cache.** In each run, `memCache` keeps package cache reads and GET responses (unless `RENOVATE_X_DISABLE_HTTP_MEMCACHE` has a value). Requests with an HTTP cache provider share one in-flight request instead.

Sources: `renovate/lib/util/cache/package/backend.ts:L17-L41`, `renovate/lib/util/cache/package/index.ts`, `renovate/lib/util/cache/package/impl/file.ts:L15-L148`, `renovate/lib/util/cache/package/impl/sqlite.ts:L14-L140`, `renovate/lib/util/cache/package/impl/redis.ts:L187-L270`, `renovate/lib/util/cache/package/impl/base.ts:L53-L78`, `renovate/lib/util/cache/package/codec.ts`, `renovate/lib/util/cache/package/ttl.ts`, `renovate/lib/util/cache/package/with-cache.ts`, `renovate/lib/util/cache/package/namespaces.ts`, `renovate/lib/modules/datasource/index.ts:L111-L174`, `renovate/lib/util/cache/repository/init.ts`, `renovate/lib/util/cache/repository/impl/cache-factory.ts`, `renovate/lib/util/cache/repository/impl/base.ts`, `renovate/lib/util/cache/repository/impl/s3.ts`, `renovate/lib/util/cache/repository/common.ts:L4-L13`, `renovate/lib/util/cache/memory/index.ts`, `renovate/docs/usage/self-hosted-configuration.md` (`cacheHardTtlMinutes`, `cacheTtlOverride`, `redisUrl`, `repositoryCacheType`).

## 5.8 HTTP layer, rate limits, proxy and internal hosts

**Purpose.** All datasource, platform and preset requests go through `lib/util/http`. It applies host rules, authentication, the host guard, caches, queues, throttles and retries.

**Request order.** `HttpBase.request()` does these steps for each request:

```mermaid
flowchart LR
  A["Resolve URL"] --> B["Merge options and user-agent"]
  B --> C["Find host rule and apply auth"]
  C --> D{"enabled is false?"}
  D -- yes --> X["Error HOST_DISABLED"]
  D -- no --> E["Host guard: DNS lookup and redirect hooks"]
  E --> F["Memory cache or HTTP cache provider"]
  F --> G["Retry-After wrapper"]
  G --> H["Per-host queue"]
  H --> I["Per-host throttle"]
  I --> J["got request, default timeout 60000 ms"]
```

A GET or HEAD request is `readOnly` unless the caller sets the value. On an error, Renovate does these checks in this order. With `abortOnError`, the error becomes an `ExternalHostError`, unless the status is in `abortIgnoreStatusCodes`. Else, Renovate returns a stale response from the HTTP cache provider if one exists. Else, it gives the error to the caller.

**Concurrency limits.** Renovate keeps one `p-queue` for each host (host name and port). The limit comes from `getConcurrentRequestsLimit()`:

| Default rule (first match wins) | Limit |
| --- | --- |
| `registry.npmjs.org` | 999 |
| `repology.org` | 1 |
| `packages.typst.org` | 1 |
| `*` | 16 |

The code starts with the host rule `concurrentRequestLimit`. Then it checks the default rules in order. It skips a default rule that has a limit equal to or higher than the host rule value. The first other default rule that matches sets the limit. (Inference: `*` always matches. Thus a host rule cannot raise the limit above 16. A host rule on `registry.npmjs.org` lowers 999 to 16 or less.)

**Throttle.** Renovate keeps one `p-throttle` (1 request for each interval) for each host. A host rule `maxRequestsPerSecond` gives an interval of `ceil(1000 / value)` ms. These defaults apply if they give a longer interval:

| Default rule | Interval |
| --- | --- |
| `rubygems.org` | 125 ms |
| `https://crates.io/api/` | 1000 ms |
| `https://plugins.gradle.org` | 50 ms |
| `repology.org` | 2000 ms |

Other hosts have no throttle unless a host rule sets one.

**Retries.** Two retry mechanisms apply:

- `got` retries with a limit of 2 (0 in tests). `maxRetryAfter` is 0, so `got` does not wait for `Retry-After` itself.
- `wrapWithRetry()` handles a 4xx response with a `Retry-After` header (seconds or an HTTP date). It retries at most 2 times. If the delay is more than `maxRetryAfter` (default 60 s), it does not retry. The delay applies to all later requests to the same host.

The GitHub client logs "Rate limit exceeded for api.github.com, as no hostRules set for this host. Please set a GITHUB_COM_TOKEN" if github.com limits a request without credentials.

**Proxy.** `lib/proxy.ts` runs before the configuration parse. For each of `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, it copies the lowercase value to the uppercase name if only the lowercase name has a value. Then it copies the uppercase value to the lowercase name. If `HTTP_PROXY` or `HTTPS_PROXY` has a value, it starts `global-agent` with an empty variable namespace. It adds the proxy passwords to the redaction list. `enableHttp2` has no effect with a proxy. To exclude a domain and its subdomains, write `NO_PROXY=*.example.org`. `ROARR_LOG=true` prints the proxy debug log.

`examples/self-hosting.md` states that Renovate "prefers the lowercase variant". The code gives the uppercase value precedence if both names have a value. (Inference: the documentation does not match the code.)

**TLS trust.** For Node.js, set `NODE_EXTRA_CA_CERTS`. For Git and npm, add the certificate to the system trust store. For the image, build a derived image. In its Dockerfile, run `update-ca-certificates` as root. Then set `USER 12021` and `SSL_CERT_FILE`. A host rule can also set `httpsCertificateAuthority`.

**Internal host guard.** `internalHostAccess` controls requests to internal addresses. The guard checks the URL, each redirect and the DNS answer:

| Value | Request to an internal host |
| --- | --- |
| `warn` (default) | Allowed. Renovate logs a warning for a request that the `block` mode refuses. The code logs it one time for each host and host type in each repository run. |
| `block` | Refused, unless the host is the platform `endpoint` (same origin) or an administrator host rule grants it. A trusted inherited rule can also grant it. |
| `allow` | Allowed without a log. The documentation calls it a temporary escape hatch that a future major version will remove. |

The documentation states that the default will become `block` in a future major version. Internal ranges in the code are `0.0.0.0/8`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `224.0.0.0/4`, `::`, `::1`, `fc00::/7` and `fe80::/10`. A string that is not an IP address counts as internal.

Cloud metadata endpoints are always blocked, whatever the configuration: `169.254.169.254`, `fd00:ec2::254`, `169.254.170.2`, `169.254.170.23`, `100.100.100.200`, `metadata.google.internal` and `metadata.packet.net`.

Grants for internal hosts:

- Implicit grant: an administrator host rule whose `matchHost` names the host. The rule does not need credentials. This grant is enough for lookups, for example `registryUrls` and `customDatasources`.
- Explicit grant: `allowInternal: true` on a rule with a `hostType` or a URL-prefix `matchHost`. A request whose response becomes configuration needs this grant. Examples are HTTP presets and `npm:` presets.
- Veto: `allowInternal: false` on an administrator rule. Inherited configuration cannot override it.

Renovate ignores `allowInternal` from repository configuration. With a proxy, the guard resolves the name before the request, but the proxy resolves the name again. Thus a DNS answer that changes between the two lookups can defeat the check. Split-horizon DNS can also defeat it. With a proxy, if Renovate cannot resolve the name, it lets the request go. The documentation recommends egress controls on the proxy.

On a redirect to another origin, the guard removes the `authorization`, `cookie` and `private-token` headers. It also removes the `headers` of the host rules of the first host.

Sources: `renovate/lib/util/http/http.ts:L91-L360`, `renovate/lib/util/http/rate-limits.ts`, `renovate/lib/util/http/queue.ts`, `renovate/lib/util/http/throttle.ts`, `renovate/lib/util/http/retry-after.ts`, `renovate/lib/util/http/status.ts`, `renovate/lib/util/http/github.ts:L187`, `renovate/lib/util/http/host-guard.ts:L28-L86`, `renovate/lib/util/host-rules.ts:L222-L260`, `renovate/lib/proxy.ts`, `renovate/lib/renovate.ts:L9-L20`, `renovate/docs/usage/examples/self-hosting.md` (proxy, TLS), `renovate/docs/usage/self-hosted-configuration.md` (`hostRules`, `internalHostAccess`).

## 5.9 Child process environment

**Purpose.** Renovate runs package managers and Git as child processes. It passes only an allowlist of variables, to protect secrets against insider and outsider attacks (see 5.14).

**Behavior.** `getChildProcessEnv()` builds the environment in this order:

1. If `exposeAllEnv=true`, it passes the whole `process.env` and `CI=true`, and stops.
2. It copies the variables in `basicEnvVars` that exist, and the extra names that a manager asks for.
3. It copies the Containerbase variables `URL_REPLACE_<n>_FROM` and `URL_REPLACE_<n>_TO`.
4. It sets `CI=true`.

The documentation gives the full precedence for a child process. A later item overrides an earlier item:

1. Manager defaults (`extraEnv`).
2. The parent environment, after the `basicEnvVars` filter.
3. `customEnvVariables` of the administrator.
4. The repository `env`. `allowedEnv` limits it.
5. Values that Renovate forces for each command.

The sources do not agree about the override of `customEnvVariables` by a repository:

- The option list of `environment-variable-handling.md` states that users cannot override `customEnvVariables` in their repository configuration. The precedence chart on the same page puts the repository `env` above `customEnvVariables`.
- The `allowedEnv` documentation in `self-hosted-configuration.md` states that a repository can override an administrator variable only if `allowedEnv` allows its name.

`basicEnvVars` at the clone commit:

| Group | Variables |
| --- | --- |
| Proxy | `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `http_proxy`, `https_proxy`, `no_proxy` |
| System | `HOME`, `PATH`, `LC_ALL`, `LANG` |
| Docker | `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH` |
| Certificates | `SSL_CERT_DIR`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `GIT_SSL_CAPATH`, `GIT_SSL_CAINFO` |
| Windows | `PROGRAMFILES`, `PROGRAMFILES(X86)`, `APPDATA`, `LOCALAPPDATA`, `PROCESSOR_ARCHITECTURE`, `PATHEXT` |
| Corepack | `COREPACK_DEFAULT_TO_LATEST`, `COREPACK_ENABLE_NETWORK`, `COREPACK_ENABLE_STRICT`, `COREPACK_ENABLE_PROJECT_SPEC`, `COREPACK_ENABLE_UNSAFE_CUSTOM_URLS`, `COREPACK_HOME`, `COREPACK_INTEGRITY_KEYS`, `COREPACK_NPM_REGISTRY`, `COREPACK_NPM_TOKEN`, `COREPACK_NPM_USERNAME`, `COREPACK_NPM_PASSWORD`, `COREPACK_ROOT` |
| pnpm | `PNPM_WORKERS`, `PNPM_MAX_WORKERS` |

The preset `global:safeEnv` sets `allowedEnv` to `BUN_CONFIG_MAX_HTTP_REQUESTS`, `GO*`, `GRADLE_OPTS`, `RUSTC_BOOTSTRAP`, `PNPM_WORKERS` and `PNPM_MAX_WORKERS`. The documentation states that Mend-hosted Renovate uses this preset.

**AWS services.** Datasources that call AWS use the AWS SDK for JavaScript. It reads `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_PROFILE`, `~/.aws/config` and `~/.aws/credentials`. `processEnv` can set these values from the configuration file.

Sources: `renovate/lib/util/exec/env.ts`, `renovate/docs/usage/environment-variable-handling.md`, `renovate/lib/config/presets/internal/global.preset.ts`, `renovate/docs/usage/calling-aws-services.md`, `renovate/docs/usage/self-hosted-configuration.md` (`processEnv`, `customEnvVariables`, `exposeAllEnv`, `allowedEnv`).

## 5.10 Logging and redaction

**Purpose.** Renovate logs through Bunyan. It reads the log variables before the configuration parse, so they are environment variables only.

| Variable | Values | Default | Effect |
| --- | --- | --- | --- |
| `LOG_LEVEL` | `trace`, `debug`, `info`, `warn`, `error`, `fatal` | `info` | Level of `stdout`. An invalid value gives a fatal log and exit code 1. |
| `LOG_FORMAT` | `json` or other | pretty text | `json` writes Bunyan JSON to `stdout`. |
| `LOG_FILE` | path | unset | Also writes to this file, in append mode with synchronous writes. Renovate creates the directory. |
| `LOG_FILE_LEVEL` | as `LOG_LEVEL` | `debug` | Level of the log file. |
| `LOG_FILE_FORMAT` | `pretty` or other | JSON | `pretty` writes text to the file. |
| `LOG_CONTEXT` | string | random UUID | Context ID in each record. `logContext` in the configuration file or CLI can also set it. |

The logger looks for `RENOVATE_<NAME>` first, then `<NAME>`, for each of these variables. It converts the value to lowercase and removes spaces at the ends. (Inference: thus a `LOG_FILE` path with capital letters changes to lowercase.) JSON records use the Bunyan level numbers 10 (trace), 20 (debug), 30 (info), 40 (warn), 50 (error) and 60 (fatal). A separate "problems" stream collects all records at `warn` and above for the run report.

**Redaction.** Each stream goes through `withSanitizer()`. It does these steps on each record:

1. It replaces each field named `authorization`, `token`, `githubAppKey`, `npmToken`, `npmrc`, `privateKey`, `privateKeyOld`, `gitPrivateKey`, `forkToken`, `password`, `httpsCertificate`, `httpsPrivateKey` or `httpsCertificateAuthority` with `***********`. A `{{ secrets.NAME }}` template stays as it is.
2. It replaces each value in a `secrets` object with `***********`.
3. It replaces `content`, `contents`, `packageLockParsed` and `yarnLockParsed` with `[content]`, and buffers with `[content]`.
4. It replaces the user information of URLs with `**redacted**`, and the content of `data:` URIs.
5. It replaces each known secret string, and its base64 form, with `**redacted**`.

Renovate adds a known secret from the host rule fields `password`, `token`, `httpsPrivateKey`, `httpsCertificate` and `httpsCertificateAuthority` if the value is longer than 3 characters. It also adds the base64 of `username:password`. It also adds global `secrets`, decrypted values, the private keys and proxy passwords. For a GitHub App token, it also adds the value without `x-access-token:`. An `ExecError` log contains only the names of the child environment variables, not the values.

**Limits.** Redaction works only for values that Renovate knows as secrets. The documentation warns that `customEnvVariables` values can appear in logs. Put such values in `secrets` first. Then refer to them as `{{ secrets.NAME }}`. Treat the logs as sensitive data.

Sources: `renovate/lib/logger/index.ts`, `renovate/lib/logger/bunyan.ts`, `renovate/lib/logger/utils.ts:L92-L263`, `renovate/lib/logger/with-sanitizer.ts`, `renovate/lib/util/sanitize.ts:L7-L72`, `renovate/lib/util/host-rules.ts:L96-L103`, `renovate/lib/util/host-rules.ts:L268-L281`, `renovate/lib/proxy.ts:L12-L35`, `renovate/docs/usage/config-overview.md`, `renovate/docs/usage/examples/self-hosting.md` (logging), `renovate/docs/usage/environment-variable-handling.md`, `renovate/docs/usage/security-and-permissions.md`.

## 5.11 OpenTelemetry

**Purpose.** Renovate can export traces in OTLP. The documentation marks the feature as experimental but stable enough for production. Attribute names can change in a minor version. Renovate does not export OTLP metrics or logs.

**Activation.** `lib/renovate.ts` initializes OpenTelemetry first, before the logger. Tracing is active if `OTEL_EXPORTER_OTLP_ENDPOINT`, `RENOVATE_TRACING_FILE_EXPORTER_PATH` or `RENOVATE_TRACING_CONSOLE_EXPORTER` has a value. The table gives all variables that the instrumentation reads:

| Variable | Effect |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Batch export to the OTLP endpoint. |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, then `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc`, `http/protobuf` or `http/json`. The default is `http/json`, not the `http/protobuf` default of the specification. |
| `RENOVATE_TRACING_FILE_EXPORTER_PATH` | Batch export to an NDJSON file in OTLP JSON format. |
| `RENOVATE_TRACING_CONSOLE_EXPORTER` | Simple export to the console. |
| `OTEL_LOG_LEVEL` | Level of the OpenTelemetry diagnostic log. |
| `OTEL_SERVICE_NAME`, `OTEL_SERVICE_NAMESPACE`, `OTEL_SERVICE_VERSION` | Defaults `renovate`, `renovatebot.com` and the Renovate version. |
| `OTEL_NODE_RESOURCE_DETECTORS` | `all` (default), `none`, or a list of `aws`, `azure`, `gcp`, `github`, `env`. |
| `RENOVATE_USE_CLOUD_METADATA_SERVICES=false` | Without `OTEL_NODE_RESOURCE_DETECTORS`, only the `env` detector runs. |

Other variables of the OpenTelemetry SDK specification also apply after you set `OTEL_EXPORTER_OTLP_ENDPOINT`. The propagators are W3C Trace Context and W3C Baggage.

**Spans.** The instrumentation includes HTTP (`@opentelemetry/instrumentation-http`), Bunyan and Redis. Renovate adds spans for these items:

- The run, and the splits `init`, `extract`, `lookup` and `update`.
- Each command (`rawExec: ...`) and each Git operation.
- Each manager in `extract` and `lookup`, and each branch in `update`.
- Repository cache load and save, and package cache init and destroy.
- Some functions, for example `getReleases`.

The HTTP instrumentation marks two expected errors as OK: a 404 for GitHub branch protection, and a Docker `/v2/` 401 with `www-authenticate`. Renovate defines these custom attributes:

| Attribute | Meaning |
| --- | --- |
| `renovate.split` | The split of the run. |
| `renovate.datasource` | Datasource ID. |
| `renovate.registryUrl` | Registry URL. |
| `renovate.packageName` | Package name. |
| `vcs.git.operation.type`, `vcs.git.subcommand` | Git operation. |

The documentation suggests the collector `spanmetrics` connector to make metrics from the traces.

Sources: `renovate/docs/usage/opentelemetry.md`, `renovate/docs/usage/self-hosted-experimental.md`, `renovate/lib/instrumentation/index.ts:L55-L179`, `renovate/lib/instrumentation/utils.ts`, `renovate/lib/instrumentation/detectors.ts`, `renovate/lib/instrumentation/types.ts:L101-L132`, `renovate/lib/renovate.ts:L7-L30`.

## 5.12 Merge Confidence

**Purpose.** Merge Confidence gives four badges in pull requests: Age, Adoption, Passing and Confidence. Mend computes the data from Mend-hosted Renovate use. The algorithm is private. The levels are `low`, `neutral`, `high` and `very high`.

**Badges.** The badges are images on `https://developer.mend.io/api/mc/badges/<kind>/<datasource>/<package>/...?slim=true`. The kinds are `age`, `adoption`, `compatibility` (Passing) and `confidence`. A self-hosted administrator turns them on with the preset `mergeConfidence:all-badges` or `mergeConfidence:age-confidence-badges`. The presets add `prBodyColumns` for the datasources `go`, `maven`, `npm`, `nuget`, `packagist`, `pypi` and `rubygems`, for `patch`, `minor` and `major` updates. The documentation states that the badges are public and need no authentication. Renovate does not send the user or the repository with a badge request.

**Merge Confidence API.** The API is necessary for `matchConfidence` in `packageRules` and for the Merge Confidence status check. The documentation states that the API needs a Mend API key, and that it is in private beta. Keys are not available for free.

| Input | Details |
| --- | --- |
| Token | `hostRules` entry with `hostType: "merge-confidence"`. Renovate looks for a rule that matches the API base URL. |
| `mergeConfidenceEndpoint` (`RENOVATE_MERGE_CONFIDENCE_ENDPOINT`) | Base URL, default `https://developer.mend.io/`. An invalid URL gives a warning, and Renovate uses the default. |
| `mergeConfidenceDatasources` (`RENOVATE_MERGE_CONFIDENCE_DATASOURCES`) | Datasources to query. Default: the seven datasources above. |
| Old variables | `RENOVATE_X_MERGE_CONFIDENCE_API_BASE_URL` and `RENOVATE_X_MERGE_CONFIDENCE_SUPPORTED_DATASOURCES` map to the two options. |
| Mend EE | With `MEND_RNV_MC_TOKEN` (a static token or `auto`), set `mergeConfidenceEndpoint` on the server and the workers. If the token comes "as a matchConfidence packageRule" (the words of the documentation), set it on the workers only. The documentation calls this feature a private beta. See Section 7. |

**Behavior.**

1. At start-up, if a token exists, Renovate sends `GET <base>/api/mc/availability`.
2. For each update, Renovate returns nothing if there is no token or the datasource is not in the list.
3. It returns `high` for `pin` and `pinDigest`. It returns `neutral` for `digest`, `bump`, `lockFileMaintenance`, `lockfileUpdate`, `rollback` and `replacement`, and if a version is absent.
4. For `major`, `minor` and `patch`, it sends `GET <base>/api/mc/json/<datasource>/<package>/<current>/<new>`. In the package name, `/` becomes `%2f` and `:` becomes `%3A`.
5. It stores the result for 60 minutes. The cache key contains the SHA-256 hash of the token.

**Failure modes.** A timeout (`ETIMEDOUT`), a connection reset (`ECONNRESET`), a 403 or a 5xx response gives an `ExternalHostError`. The error log says `aborting run`. This applies to the availability check at start-up and to each lookup. Other errors give a warning and the value `neutral`.

**Edition differences.** The documentation states that Mend-hosted Renovate shows the badges automatically. It also states that Merge Confidence Workflows (Smart Merge Control) are available to Mend customers who pay. Open source projects with access to Mend Renovate Community (OSS) Cloud also get them. See Section 7 and Section 8.

Sources: `renovate/docs/usage/merge-confidence.md`, `renovate/docs/usage/security-and-permissions.md`, `renovate/docs/usage/configuration-options.md` (`packageRules.matchConfidence`, `statusCheckNames`), `renovate/docs/usage/self-hosted-configuration.md` (`mergeConfidenceEndpoint`, `mergeConfidenceDatasources`), `renovate/lib/util/merge-confidence/index.ts:L24-L301`, `renovate/lib/config/presets/internal/merge-confidence.preset.ts`, `renovate/lib/config/options/index.ts:L3510-L3519`, `renovate/lib/workers/global/config/parse/env.ts:L174-L181`.

## 5.13 Troubleshooting and known limitations

**Logs.** The documentation recommends `LOG_LEVEL=debug` to find the cause of a problem. It recommends `LOG_FORMAT=json` if a log service parses the output. Look for `WARN` and `ERROR` records (40 and 50 in JSON) first. Then read the `DEBUG` and `INFO` records before and after the problem.

**Configuration checks.** `renovate-config-validator` is in all distributions. Without arguments, it checks the default file locations and `RENOVATE_CONFIG_FILE`. It fails on any validation warning or error. `--strict` also fails if a migration is necessary. `--migrate` writes the migration back to JSON, JSONC and JSON5 files. The validator treats a file name argument as global configuration. Add `--no-global` to check a preset or a repository file. Section 3.8 gives the validation rules.

**Known limitations.**

| Area | Limitation |
| --- | --- |
| Schedules | A repository `schedule` does not start Renovate. Renovate must run during the schedule window. |
| Automerge | Renovate automerges at most one branch for each run. After an automerge, it restarts the repository run at most one time. |
| Automerge | Renovate automerges a branch only if the branch is up to date with the target branch. |
| Automerge | A busy base branch can reduce the number of automerges. |
| Mend-hosted schedule | `known-limitations.md:L26` states that the Mend Renovate app checks each active repository "roughly every three hours". It recommends a schedule window of three or four hours. See the note below and Section 8.6. |

NOTE: The sources do not agree on the frequency for active repositories (`new`, `activated`). `mend-hosted/job-scheduling.md:L12` gives "4-hourly", with footnote L17: hourly for Renovate Enterprise on GitHub and Azure DevOps. The status table of the same file (L28, L31) gives "Hourly". `known-limitations.md:L26` gives "roughly every three hours". Section 8.6 owns this topic and gives the owner's observations.

**Common operational faults.**

| Symptom | Cause in the sources |
| --- | --- |
| Pull requests close and open again; changelogs are absent | github.com rate limit without `RENOVATE_GITHUB_COM_TOKEN` (5.3). |
| `Post-upgrade command '<cmd>' has not been added to the allowed list in allowedCommands` | The command does not match `allowedCommands` (5.5). |
| ``hostRules header `<name>` is not allowed by this Renovate instance's `allowedHeaders`.`` (validation), or `Ignoring hostRules headers not permitted by this Renovate instance's` (registration) | A repository or preset rule sets a header outside `allowedHeaders` (5.4). The request-time check logs `Disallowed hostRules headers`. |
| `Found encrypted data but no privateKey` | Repository has `encrypted` values, and the instance has no `privateKey` (5.4). |
| `Init: containerbase image version check failed` | Image older than the bundled Containerbase package (5.1). |
| `merge confidence API token rejected - aborting run` | 403 from the Merge Confidence API (5.12). |

Sources: `renovate/docs/usage/troubleshooting.md`, `renovate/docs/usage/known-limitations.md`, `renovate/docs/usage/mend-hosted/job-scheduling.md:L10-L38`, `renovate/docs/usage/config-validation.md`, `renovate/docs/usage/getting-started/running.md`, `renovate/lib/workers/repository/update/branch/execute-post-upgrade-commands.ts:L222-L236`, `renovate/lib/util/http/host-rules.ts:L224-L242`, `renovate/lib/util/host-rules.ts:L143-L192`, `renovate/lib/config/validation.ts:L1089-L1100`, `renovate/lib/config/decrypt.ts:L195`, `renovate/lib/workers/global/initialize.ts:L79-L81`, `renovate/lib/util/merge-confidence/index.ts:L290-L293`.

## 5.14 Threat model

**Assets.** These assets need protection:

- The platform token and the github.com token.
- Registry credentials in `hostRules`, and the `secrets`.
- `privateKey`, `privateKeyOld` and `gitPrivateKey`.
- The environment of the Renovate process.
- The clones of private repositories, the caches and the logs.

**Actors and trust boundaries.**

| Actor | Controls | Trust |
| --- | --- | --- |
| Self-hosted administrator | Global configuration, `repositories[]` entries, `globalExtends` presets, the process environment, the image | Trusted. Host rules from here are in the `admin` tier. |
| Organization administrators | The inherited configuration repository (`inheritConfig`) | Treated as repository configuration, unless `inheritConfigTrusted=true` gives the `inherit` tier. The trust is transitive to the presets that the inherited configuration extends. |
| People with write access to a repository | `renovate.json`, presets that it extends, package files, build scripts, wrappers | Renovate does not accept global options from them. The documentation states that a self-hosted instance must trust the developers of the repositories that it processes. |
| Package authors and registries | Package content, install scripts, registry responses, redirects, pagination links | Not trusted. |

```mermaid
flowchart TB
  subgraph Admin["Administrator: trusted"]
    G["Global configuration and environment"]
  end
  subgraph Org["Organization: optional trust"]
    I["Inherited configuration"]
  end
  subgraph Repo["Repository: limited"]
    R["renovate.json and presets"]
    S["Scripts, wrappers, package files"]
  end
  subgraph Ext["External: untrusted"]
    P["Packages and registries"]
  end
  G -->|"allowlists"| X["Renovate process"]
  I -->|"inheritConfigSupport options"| X
  R -->|"repository options only"| X
  X -->|"child processes"| S
  X -->|"HTTP"| P
```

**What repository configuration can make Renovate run.** The documentation states that the child processes run with the same user and the same file access as Renovate. These paths can run code from the repository or from a dependency:

| Path | Control | Default |
| --- | --- | --- |
| `postUpgradeTasks.commands` | The compiled command must match `allowedCommands`. A shell runs only with `allowShellExecutorForPostUpgradeCommands=true`. | No command runs (`[]`). No shell. |
| `postUpgradeTasks.installTools` | Only Containerbase tool names. The code installs the tools only for a command that `allowedCommands` allows. The repository `constraints` select the versions. `binarySource=global` ignores the option. | No tools. |
| Package manager install scripts (`npm`, `yarn`, `pnpm`, `bun`, `composer`, `copier`) | `allowScripts=true` (global) and `ignoreScripts=false` (repository). | Scripts do not run. |
| The pnpm `pnpmfile` | With `allowScripts=true`, pnpm runs it also if `ignoreScripts=true`. With `allowScripts=false`, Renovate adds `--ignore-pnpmfile`. | It does not run. |
| Composer plugins | `allowPlugins=true` and not `ignorePlugins`. | Plugins do not run. |
| Gradle wrapper, `mise`, `pixi lock`, `bazel mod deps`, `go generate` | `allowedUnsafeExecutions`. | None allowed. |
| Clones of custom Cargo and Julia registries | `allowCustomCrateGitRegistries`, `allowCustomJuliaRegistries`. | Not allowed. |
| An allowed command that starts other code | No control in Renovate. For example, `make lint-fix` can run `npm install --foreground-scripts` and thus avoid `allowScripts`. | - |
| An allowed command that runs an updated dependency | No control. For example, a `make docs` task after an update of the documentation tool. | - |

The Renovate project does not issue CVEs for insider attacks of this type, except in exceptional cases.

**Secret exposure paths and controls.**

| Path | Control in Renovate | Residual risk |
| --- | --- | --- |
| Child process reads environment variables | `basicEnvVars` allowlist; only the administrator sets `customEnvVariables`; `allowedEnv` limits `env`; violations of `allowedEnv` always stop the repository run. | `exposeAllEnv=true` passes every variable. Allowed code can read credentials that Renovate converts for package managers, for example `COMPOSER_AUTH` and `GIT_CONFIG_*`. (Inference.) |
| Repository configuration defines secrets or global options | Renovate skips global-only options in repository configuration and logs a warning. `secrets` is global-only. Renovate refuses a secret or variable template in a field whose name starts with `branch`, `commit`, `group`, `pr` or `semantic`. | The documentation states that administrator secrets are available for templates in repository configuration. (Inference: a repository can put an administrator secret into its own host rule for a host that it controls.) |
| Repository host rule tries to override administrator settings | Trust tiers: administrator `headers` win; `enabled` resolves from the administrator first; Renovate ignores `allowInternal` from a repository; non-administrator headers must match `allowedHeaders`. | A repository rule can still carry its own credentials and the headers that `allowedHeaders` allows. |
| Credentials go to an attacker host | Host rules match by host or URL prefix. Docker and NuGet drop cross-origin `next` links. On a cross-origin redirect, the host guard removes the authorization headers and the host rule `headers`. | A broad `matchHost` (domain without protocol) also matches subdomains. Use a URL prefix to keep a rule narrow. |
| Server-side request forgery through `extends`, `registryUrls` or package files | `internalHostAccess`, explicit grants for configuration requests, permanent block of metadata endpoints. | The default is `warn`, which allows the requests. A proxy can resolve names differently. |
| Logs | Redaction of known fields and secrets (5.10). | Values that Renovate does not know as secrets, for example in `customEnvVariables` or tool output. |
| Shared caches | `cachePrivatePackages=false` and `presetCachePersistence=false` by default. | `presetCachePersistence=true` can leak private presets between repositories. The repository cache and S3 objects contain repository data. (Inference.) |
| Encrypted values replayed in another repository | Organization and repository scope inside each PGP value. | The older public key encryption has no scope. Renovate only warns about it. |
| Shared bot on GitLab | Use `autodiscoverFilter` with `autodiscover`. GitLab accepts invitations automatically. | A CI job token can reach other projects in its allowlist and public or internal resources. |
| GitLab OAuth token | Not applicable to the OSS CLI. | The documentation states that a GitLab OAuth token has the full scope of the user who authorizes it. |

**Recommendations in the documentation.**

- Check each repository before you add it: the ownership, the contribution history, and the open issues and pull requests.
- Give the Renovate process the least privilege. Do not keep unrelated secrets in its environment.
- Review `postUpgradeTasks` regularly. Keep `allowedCommands` narrow. (Inference: anchor each pattern with `^` and `$`, because the code does not add anchors.)
- Use security tools, for example code scans and vulnerability assessments, on the Renovate configuration and on the repositories.
- Use `{{ secrets.NAME }}` for each secret in `customEnvVariables`.
- Treat logs as sensitive data: encryption, access control, secure storage and transport.
- Keep Renovate up to date.
- Report a vulnerability through GitHub Security Advisories or `renovate-disclosure@mend.io`. Do not open a public GitHub issue.

**Privacy.** The documentation states that self-hosted Renovate does not send telemetry to Mend. The only exception is the Merge Confidence badges, which are public images. Lookups send package names to the registries, for example `https://registry.npmjs.org`. The OSS project has no certification. Mend has ISO 27001 and SOC 2 certifications.

Sources: `renovate/docs/usage/security-and-permissions.md`, `renovate/docs/usage/environment-variable-handling.md`, `renovate/docs/usage/gitlab-bot-security.md`, `renovate/docs/usage/self-hosted-configuration.md` (`allowedCommands`, `allowedUnsafeExecutions`, `allowedEnv`, `allowedHeaders`, `exposeAllEnv`, `inheritConfigTrusted`, `internalHostAccess`, `presetCachePersistence`, `privateKey`), `renovate/docs/usage/self-hosted-experimental.md`, `renovate/docs/usage/configuration-options.md` (`postUpgradeTasks.installTools`). Code: `renovate/lib/util/exec/env.ts`, `renovate/lib/config/validation.ts:L325-L345`, `renovate/lib/util/host-rules.ts:L38-L44`, `renovate/lib/util/host-rules.ts:L222-L260`, `renovate/lib/util/host-rules.ts:L800-L870`, `renovate/lib/workers/repository/update/branch/execute-post-upgrade-commands.ts:L165-L200`, `renovate/lib/config/decrypt.ts:L60-L135`, `renovate/lib/util/interpolator.ts:L71-L80`, `renovate/lib/util/http/host-guard.ts:L423-L489`.

## 5.15 Licensing, release process and cadence

**License.** The `license` file is the GNU Affero General Public License version 3. `package.json` declares `AGPL-3.0-only`. The images carry the label `org.opencontainers.image.licenses=AGPL-3.0-only`. Mend Renovate CE and EE use a EULA instead. See Section 9.

**Release process.** The `release` job of `.github/workflows/build.yml` runs `semantic-release` on a push to `main`, `next` or a `maint/` branch. It runs only in `renovatebot/renovate`, not for pull requests. The configuration `.releaserc.json` has these rules:

| Item | Value |
| --- | --- |
| Commit convention | `conventionalcommits` preset. `build` commits and `docs(readme.md)` commits give a patch version. |
| Tag format | `${version}`, without a `v` prefix |
| Branches | `main` (stable), `next` (prerelease channel), `maint/<n>.x` or `maint/<n>.<m>.x` (maintenance ranges) |
| Plugins | `commit-analyzer`, `release-notes-generator`, `@semantic-release/github` (assets `docs.tgz` and `mkdocs-site.tgz`), `tools/semantic-release-plugin.ts`, `@containerbase/semantic-release-pnpm` |

The local plugin builds the code, the documentation and the images for `linux/amd64,linux/arm64`. It pushes the default and full images, then signs them with `cosign`. The workflow attests the four image digests (GHCR and Docker Hub, default and full). The job cancels itself if a newer commit is on the branch. (Inference: thus a fast series of merges gives fewer releases than commits.) `running.md` states that Renovate OSS releases on every commit.

**Cadence.** The GitHub releases API gave these values on 2026-11-28:

| Measure | Value |
| --- | --- |
| Latest release | `45.3.2`, published 2026-11-27T17:44:49Z |
| Latest major | `45.0.0`, published 2026-11-26T15:57:24Z |
| Prereleases in the window | `45.0.0-next.1` (2026-11-10), `46.0.0-next.1` (2026-11-27) |
| GitHub releases from 2026-10-29 to 2026-11-27 (30 days) | 216, of which 214 stable and 2 prereleases |
| Days with at least one release in that window | 26 of 30 |
| Maximum releases on one day in that window | 20 |
| Oldest release in that window | `44.193.0` (2026-10-29T08:42:09Z) |

The release notes of `45.0.0` list these changes that are not backward compatible:

- Node.js `v24.22.3` or `v26.13.1` is necessary.
- The base image moved to `v14`.
- The `hostRules.dnsCache` option is gone.
- Configuration pull requests use `config:recommended` by default.
- In the pnpm part of the npm manager, Renovate no longer applies `minimumReleaseAgeExclude` to security updates by default.

The notes also state that the base image no longer contains the `docker` CLI. `binarySource=docker` still works if you install the CLI yourself.

Sources: `renovate/license`, `renovate/package.json:L140`, `renovate/.releaserc.json`, `renovate/.github/workflows/build.yml:L1-L35`, `renovate/.github/workflows/build.yml:L925-L1080`, `renovate/tools/semantic-release-plugin.ts`, `renovate/tools/utils/docker.ts:L100-L118`, `renovate/docs/usage/getting-started/running.md`. `gh release list -R renovatebot/renovate --limit 400` and `gh release view 45.0.0 -R renovatebot/renovate` (accessed 2026-11-28).

## 5.16 Project development, release policy and governance

This subsection specifies how the Renovate OSS project builds, tests, releases and governs its code. The facts come from `docs/development/`, from the project files at the root of the clone, and from some user pages. Section 5.15 gives the license, the release automation and the release cadence.

### 5.16.1 Repository and code layout

The repository `renovatebot/renovate` holds the code, the user documentation in `docs/usage/` and the developer documentation in `docs/development/`. `docs/development/readme.md` states that the developer pages are for developers and contributors.

These are the main parts of `lib/`:

| Path | Role |
| --- | --- |
| `lib/renovate.ts` | The entry point of the CLI (Section 2.2). `pnpm start` runs it from source. |
| `lib/config-validator.ts` | The entry point of `renovate-config-validator` (Section 3.8.3). |
| `lib/config/` | The configuration parse, the validation, the defaults and the preset resolution (Section 3). |
| `lib/constants/` | Shared constants, for example the error messages and the platform families. |
| `lib/data/` | Crowdsourced data files, for example `monorepo.json` and `replacements.json` (5.16.4). |
| `lib/instrumentation/` | The OpenTelemetry code (Section 5.11). |
| `lib/logger/` | The logger (Section 5.10). |
| `lib/modules/` | The four module kinds `datasource/`, `manager/`, `platform/` and `versioning/` (Section 4). Each kind has an `api.ts` barrel file. |
| `lib/types/` | Shared type files, for example `git.ts`, `host-rules.ts` and `skip-reason.ts`. |
| `lib/util/` | Shared utilities, for example HTTP, Git, caches, regex and templates. |
| `lib/workers/global/` | The top-level run control, the autodiscovery and the load of the configuration (Section 2.3). |
| `lib/workers/repository/` | The pipeline of one repository (Section 2.8). |

The root of the clone also has these directories:

- `data/`: static data files (5.16.4).
- `docs/`: the user and the developer documentation.
- `test/`: test helpers and the test groups `e2e/`, `docs/` and `other/`.
- `tools/`: build tools, the documentation generator, the schema generator and custom lint rules.
- `.devcontainer/`, `patches/` and `__mocks__/`.

Two developer files show the run as a diagram. `AGENTS.md` shows entry, global worker, init, extract, lookup, update and finalize. `docs/development/assets/renovate-flow.md` is a second chart. It gives the order "useBaseBranchConfig > Cli > ENV > file > default". Section 2 specifies the run from the code.

**Generated files.** The build makes all files that match `*.generated.ts`. `.gitignore` excludes them, and `AGENTS.md` tells you not to edit them. `tools/generate-imports.mjs` writes these files:

- `lib/data-files.generated.ts`
- `lib/manager-list.generated.ts`, `lib/manager-default-configs.generated.ts`
- `lib/datasource-list.generated.ts`, `lib/versioning-list.generated.ts`
- `lib/config-option-defaults.generated.ts`
- `lib/modules/manager/fingerprint.generated.ts`
- `tools/lint/rules/templatable-fields.generated.ts`

`tools/generate-schema.ts` makes `renovate-schema.json`, `renovate-inherited-schema.json` and `renovate-global-schema.json`. `.gitignore` also excludes these three files.

Sources: renovate/docs/development/readme.md, renovate/AGENTS.md:L17-L74, renovate/CLAUDE.md (a symbolic link to `AGENTS.md`), renovate/docs/development/assets/renovate-flow.md, renovate/tools/generate-imports.mjs:L33-L36, L114-L140, L171-L348, renovate/tools/generate-schema.ts, renovate/.gitignore, renovate/lib/data/readme.md.

### 5.16.2 Build, test and lint toolchain

`setup.md` gives these prerequisites:

| Tool | Version |
| --- | --- |
| Git | `>=2.45.1` |
| Node.js | `^24.22.3 \|\| ^26.13.1` |
| pnpm | `^11.0.0` |
| Python, only for the documentation | `>=3.11` |
| uv, only for the documentation | Not documented. |

`package.json` declares `engines.node` `^24.22.3 || ^26.13.1`, `engines.pnpm` `^11.0.0` and `packageManager` `pnpm@11.28.13`. `AGENTS.md` tells you to use `pnpm` for all commands, not `npm` or `npx`.

`setup.md` recommends Mise. `mise.toml` pins `node` 26.13.1, `pnpm` 11.28.13, `uv` 0.13.10 and `vale` 3.29.0. Its `postinstall` hook runs `pnpm install` and `uv sync`. `.nvmrc` holds `26.13.1`, and `.python-version` holds `3.15.1`.

If no prebuilt RE2 binary is available, the install builds RE2 from source. This needs Python and the native build tools, with `make` and a C/C++ compiler on Unix. `pnpm rebuild re2` repairs a RE2 build for another Node.js version. On Linux with little RAM, a full Oxlint check can run out of memory. `setup.md` then tells you to enable a 4 GiB swap file.

The project uses these tools:

| Tool | Role | Configuration file |
| --- | --- | --- |
| TypeScript | Language and type check | `tsconfig.json`: `strict: true`, `target: es2024`, `module: nodenext`, `lib: ["ES2025"]` |
| tsdown | Compiles the entry files of `lib/` to `dist/` | `tsdown.config.mts`: `format: esm`, `outDir: dist`, `unbundle: true`, `dts: true`, `sourcemap: true` |
| Vitest | Unit tests and coverage | `vitest.config.mts`: coverage provider `v8`, test shards through `TEST_SHARD`, CI reporters `default`, `github-actions` and `junit` |
| Oxlint | Lint with type-aware analysis | `.oxlintrc.json` |
| Biome | The rules `noUndeclaredDependencies` and `noParameterProperties`, and the import order. The Biome formatter is off. | `biome.json` |
| Prettier | Code and Markdown format | `.prettierrc.json` |
| knip | Finds unused, unlisted or unresolved dependencies | `knip.jsonc`. Each ignored dependency has a comment with the reason. |
| Vale | Prose check of the style guide | `.vale.ini`, `.vale/styles/Renovate/` |
| markdownlint, ls-lint | Markdown rules and file name rules | `.markdownlint-cli2.mjs`, `.ls-lint.yml` |
| Husky, lint-staged | Git hooks | `.husky/`, `.lintstagedrc.json` |
| MkDocs, Material for MkDocs | The documentation site, through uv | `pyproject.toml`, `tools/mkdocs/mkdocs.yml` |

`package.json` has 58 scripts. The author put the main script names in groups:

| Group | Script names |
| --- | --- |
| Build | `build`, `compile:ts`, `generate`, `create-json-schema` |
| Run | `start`, `debug` |
| Test | `test`, `check`, `vitest`, `test-e2e`, `schedule-test-shards` |
| Lint | `lint`, `lint-fix`, `type-check`, `knip`, `biome`, `oxlint`, `prettier`, `lint-prose` |
| Documentation | `build:docs`, `mkdocs`, `doc-fix`, `doc-fence-check` |
| Data and labels | `update-static-data`, `labels:check`, `labels:show-commands` |
| Images | `build:docker` |

**Test rules.** The documentation gives these rules:

- `pnpm test` runs the lint checks, a type check and then all Vitest unit tests. GitHub Actions runs the same tests on all pull requests.
- `pnpm check` runs lint and tests in parallel. It accepts a directory or a file, `--fix` and `--coverage-dir`. `AGENTS.md` names `pnpm check --all <paths>`, and `pnpm check --all` for a full check.
- `pnpm vitest <filter>` runs a subset of the tests. `-u` updates the snapshots.
- The project keeps 100% test coverage. A pull request without full coverage fails. Use `/* v8 ignore ... */` only if a test cannot prove anything.
- Test files have the suffix `.spec.ts` and sit next to the source.
- A refactor pull request ideally does not change or remove tests. It can add tests.

`codecov.yml` sets `comment: false`, `codecov.require_ci_to_pass: false` and `codecov.notify.wait_for_ci: false`.

**Environments.** `setup.md` describes these work environments:

- The Dev Container in `.devcontainer`, in GitHub Codespaces or VS Code.
- A local image from `.devcontainer/Dockerfile`.
- A Nix shell, Ubuntu or Windows.

**Test against a real repository.** `setup.md` gives these facts:

- A dedicated test account on GitHub or GitLab lowers the risk of accidents.
- The token is a personal access token with the `repo` scope, in `RENOVATE_TOKEN` or `--token=`.
- Without a token, `pnpm start` stops with `You must configure a GitHub personal access token`.
- `pnpm start <owner>/<repository>` on a test repository with an `.nvmrc` file (content `20.0.0`) gives a "Configure Renovate" pull request.
- `LOG_LEVEL=debug` gives the debug log. `pnpm debug` starts Renovate for the debugger of Chrome (`chrome://inspect`). VS Code can debug with a `config.js` file that has `token` and `repositories`.

Sources: renovate/docs/development/setup.md, renovate/package.json:L10, L145-L148, L349 (`scripts` names, `engines`, `packageManager`), renovate/mise.toml, renovate/.nvmrc, renovate/.python-version, renovate/pyproject.toml, renovate/tsconfig.json:L5-L22, renovate/tsdown.config.mts, renovate/vitest.config.mts:L12-L120, renovate/biome.json, renovate/knip.jsonc, renovate/.lintstagedrc.json, renovate/codecov.yml, renovate/AGENTS.md:L91-L106.

### 5.16.3 Code rules and schema validation with Zod

`best-practices.md` gives the code rules. These are the main rules:

- A branch name starts with a Conventional Commits prefix such as `feat/` or `fix/`. If the pull request closes an issue, the issue number comes next. A short description comes last, for example `fix/15431-gitea-automerge-strategy`.
- Prefer function declarations, and `interface` over `type`. Avoid TypeScript `enum`.
- Use named exports and ES module imports. Do not use default exports or `require`.
- Use `Http` from `lib/util/http`. It applies the host rules, the authentication and the caches.
- Use Luxon for dates and times, in UTC.
- Use `regEx()` from `lib/util/regex.ts` for all regular expressions. It uses RE2 when RE2 is available. Use named capture groups.
- For versions, use the versioning API instead of a hand-written regex. The lint rule `renovate/prefer-versioning-helpers` finds such regexes.
- Put an error object under the `err` key of the log metadata. `WARN`, `ERROR` and `FATAL` messages have a static `msg` text.
- In `async` functions, do not use `Promise.resolve` or `Promise.reject`. Do not put `await` in a position that runs only conditionally.
- Each spec file has one root `describe` with the file path. Use `it.each`. Do not use snapshot matchers.
- Use an inline `codeBlock` instead of a new fixture file where possible. Use the `Fixture` class for fixture files.
- On Windows, set `core.autocrlf = input`.

`zod.md` gives the schema rules:

- New managers and datasources must use Zod.
- Validate data from external APIs (`lib/modules/datasource/*`) and data from repository files (`lib/modules/manager/*`).
- Put the schemas in `schema.ts` and their tests in `schema.spec.ts`. A schema made at run time lowers the performance.
- Start a schema name with a capital letter, without the suffix `Schema`. An inferred type has the same name as its schema.
- Specify only the fields that Renovate needs.
- Prefer permissive schemas: `.catch()` for defaults, `LooseArray` and `LooseRecord` to drop bad entries, `Nullish` and `DeepNullish` to treat `null` as absent.
- Parse strings with the helpers `Json`, `Yaml` and `Toml`. Do renames at the top-level `.transform()`.
- `Result` and `AsyncResult` wrap a parse result. `Http.getJson()` with a schema throws on bad data. `Http.getJsonSafe()` returns a `Result`.

The helpers are in `lib/util/schema-utils/`. That module imports `z` from `zod/v4`. It also exports other parsers, for example `Json5`, `Jsonc`, `MultidocYaml` and `Ini`. The documentation names the `cdnjs` datasource and the `composer` manager as examples.

`setup.md` also gives a rule for new options. Add the option to `lib/config/options/index.ts`. Document it in `docs/usage/configuration-options.md`.

Sources: renovate/docs/development/best-practices.md, renovate/docs/development/zod.md, renovate/lib/util/schema-utils/index.ts:L5, L32-L360, renovate/docs/development/setup.md (Adding configuration options).

### 5.16.4 Static data and generated data

`static-data.md` states that some data is in the repository and in the package. The data changes rarely, or a parse in each run is not practical. The project keeps data in two directories:

| Directory | Files | How Renovate reads them |
| --- | --- | --- |
| `data/` | `debian-distro-info.json`, `ubuntu-distro-info.json`, `lambda-node-js-schedule.json`, `kubernetes-api.json5` | `tools/generate-imports.mjs` embeds all files of `data/` in `lib/data-files.generated.ts`, with the GitHub emoji short codes of `emojibase-data`. The `distro` and `lambda-node` versionings and the `kubernetes-api` datasource read them from there. |
| `lib/data/` | `abandonments.json`, `changelog-urls.json`, `java-version-lts.json`, `mise-registry.json`, `monorepo.json`, `node-js-schedule.json`, `replacements.json`, `source-urls.json` | The code imports them as JSON modules. Examples are the internal presets, the datasource metadata code, the `mise` manager and the `node` versioning. |

`tools/schemas/` has JSON schemas for `abandonments.json`, `changelog-urls.json`, `monorepo.json`, `replacements.json` and `source-urls.json`.

**Updates.** The workflow `update-data.yml` runs on Mondays at 06:00 UTC (`0 6 * * 1`) and on manual dispatch. It runs only in `renovatebot/renovate`. It runs `pnpm run update-static-data --commit` on the branch `chore/static-data-update`. Then it opens one pull request for each new branch, and links two or more of them as a stack with `gh stack`. You can also run `pnpm run update-static-data` by hand. The update sources are:

| Source | File |
| --- | --- |
| `debian-distro-info`, `ubuntu-distro-info` | `data/debian-distro-info.json`, `data/ubuntu-distro-info.json` |
| `java-lts-versions` | `lib/data/java-version-lts.json` |
| `lambda-node-schedule` | `data/lambda-node-js-schedule.json` |
| `mise-registry` | `lib/data/mise-registry.json`, from `mise registry --json` |
| `node-schedule` | `lib/data/node-js-schedule.json` |

People update the other files of `lib/data/` with pull requests. `lib/data/readme.md` gives these rules:

- `monorepo.json` accepts only packages that release together. Otherwise the groups give immortal pull requests. The groups are `repoGroups`, `orgGroups` and `patternGroups`.
- A `replacements.json` entry needs `matchDatasources`, `matchPackageNames`, `replacementName`, `matchCurrentVersion` and `replacementVersion`. You can omit `replacementVersion` if the new name continues the same version.
- `changelog-urls.json` and `source-urls.json` key the URLs by datasource and package name (Section 2.27).

`lib/data/readme.md` names the file `node-schedule.json`. The file in the clone is `node-js-schedule.json`.

Sources: renovate/docs/development/static-data.md, renovate/lib/data/readme.md, renovate/tools/generate-imports.mjs:L33-L36, L114-L140, renovate/tools/static-data/sources/distro-info.ts:L44-L49, renovate/tools/static-data/sources/java-lts-versions.ts:L12, renovate/tools/static-data/sources/lambda-node-schedule.ts:L21, renovate/tools/static-data/sources/mise-registry.ts:L23, renovate/tools/static-data/sources/node-schedule.ts:L11, renovate/.github/workflows/update-data.yml:L1-L89, renovate/tools/schemas/.

### 5.16.5 Contribution rules

**Pull requests.** `.github/contributing.md`, `AGENTS.md` and `setup.md` give these rules:

- Fork the repository. Work on a feature branch, and never commit to `main` of your fork. The `pre-commit` hook stops a commit on `main`.
- Open a discussion first if the requirements or the design are not clear. Do not start work on an issue before a maintainer replies to your request.
- Disclose all AI assistance in the pull request, with its extent. Trivial tab completion is an exception.
- Sign the Renovate CLA. `AGENTS.md` tells agents to open a draft pull request until the CLA is signed.
- Follow `.github/pull_request_template.md`. The parts of the template follow this list.
- Do not force push after you open the pull request. These are the exceptions:
  - Large changes that need a full review.
  - An update from the target branch that is more work than a new pull request.
  - `gh stack` branches in the upstream repository.
- Do not merge `main` into the branch periodically. The project uses a merge queue. The maintainers squash each pull request.
- Apply review suggestions as one batch. Resolve the conversation instead of a "Done" comment. Use the re-request review function.

The parts of the pull request template are:

- "Changes" and "Context".
- "AI assistance disclosure".
- "Documentation".
- "How I have tested my work".
- "Reproduction".

The `commit-msg` hook stops a commit message with an issue close keyword, for example `closes #123`. It also stops a `BREAKING CHANGE` footer, because this footer starts a major release. A Slack channel for development questions is available on request to `renovate@mend.io`.

**Presets.** `creating-editing-renovate-presets.md` gives these rules for `lib/config/presets/internal`:

- Do not add a preset for a problem that upstream can fix. A preset must help a large number of users.
- `group:monorepos` groups only dependencies that must update together. `group:recommended` holds related dependencies, outside monorepos, that usually update together.
- Other `group:*` presets are opt-in. `config:recommended` extends only `group:monorepos` and `group:recommended`.
- A replacement preset proposes the replacement only from a compatible `matchCurrentVersion`. If no compatible replacement exists, an incompatible one is acceptable.
- A replacement preset pins the first recommended version of the new name. If possible, this version is functionally identical to the last version of the old name.
- To remove a preset, add its name to `removedPresets` in `lib/config/presets/common.ts` with the value `null`. To rename a preset, set the new name as the value. Renamed monorepos go to `renamedMonorepos`.

**New package managers.** `new-package-manager-template.md` is a questionnaire. Section 4 specifies the manager interface. The questionnaire has these parts:

- "Basics".
- "Detecting package files".
- "Parsing and Extraction".
- "Versioning" and "Lookup".
- "Artifacts" and "Other".

**Text for users.** `style-guide.md` applies to the documentation, to the log messages, and to the text that Renovate writes in issues and pull requests:

- Use American English, one sentence on each line, and no contractions or possessives.
- Write `1.` for each item of a numbered list. Do not put punctuation at the end of a list item.
- Follow the plain language guidelines.
- Write "the Mend Renovate app" for the GitHub application, and "Renovate" for the product.

Vale checks some of these rules in CI. It reads the Markdown files and the code comments. `pnpm lint-prose` runs Vale. Vale is not part of `pnpm lint`.

Sources: renovate/.github/contributing.md:L19-L192, renovate/AGENTS.md:L76-L106, renovate/.husky/pre-commit, renovate/.husky/commit-msg, renovate/.github/pull_request_template.md, renovate/docs/development/setup.md, renovate/docs/development/creating-editing-renovate-presets.md, renovate/docs/development/new-package-manager-template.md, renovate/docs/development/style-guide.md, renovate/docs/usage/contributing-to-renovate.md.

### 5.16.6 Major releases and Node.js support

**When.** `major-release.md` gives no fixed schedule. A major release comes for one of these reasons:

- The necessary minor or major version of Node.js changes.
- Several incompatible changes accumulate.
- A change needs wider visibility, for example a change of `config:best-practices`.

**Procedure.** The maintainers do these steps:

1. They collect the content from the milestones and from the issues and pull requests with the `breaking` label.
2. They open a `renovate-$MAJOR` channel on the Renovate Developers Slack, and draft the release notes in a GitHub discussion or issue.
3. They create the branch `next-major` from `main`. It has no branch protection. They open a pull request from `next-major` to `main` with the label `ci:fulltest`.
4. They rebase each pull request with the `breaking` label, change its base to `next-major`, and merge it there. They merge changes with a high conflict risk last.
5. When `main` is quiet and CI passes, they push the commits of `next-major` to `main` as separate commits. This push bypasses the branch protection, but it is not a force push. Each commit then gets its own changelog entry. Users with the Maintain role can do this push.
6. After the release, they put the draft notes before the notes of semantic-release, and post a maintainer announcement.

The post-release checklist has these items:

- Close the milestone.
- Watch the discussions for bugs of the new release.
- Move the GitHub Action, the GitLab CI configuration (`renovate-runner`) and the Helm charts to the new major.
- Update the documentation for the new version.
- Copy `renovate-schema.json`, `renovate-inherited-schema.json` and `renovate-global-schema.json` from `docs.tgz` of the last release of the old major to Schema Store.
- Merge `main` into `next` with `git merge --no-ff`.

Later, usually when the Mend Developer Platform runs the new major, the maintainers deprecate the old majors on npm. The example is `npm deprecate renovate@"<44.0.0" "Renovate versions older than the latest major version are unsupported"`.

**Node.js versions.** `bump-node-major.md` gives this policy:

- A minor release adds a new LTS version, approximately 1 to 2 weeks before it becomes an official LTS.
- A major release removes an LTS version when upstream support ends, when Renovate needs newer features, or when the maintenance load is too high.
- The pull request that adds a version changes `package.json` `engines.node`, `setup.md` and the GitHub Actions workflows.
- The pull request that removes a version changes `engines.node`. It has the label `breaking` and a title of the form `feat!: require node v...`.

At the pinned commit, `engines.node` is `^24.22.3 || ^26.13.1`. Section 5.15 gives the incompatible changes of `45.0.0`. The `commit-msg` hook stops a `BREAKING CHANGE` footer in a normal commit, and its message points to `major-release.md`.

`triage-guide.md` says that the project does not use milestones or project boards. `major-release.md` uses milestones. The two pages do not agree.

Sources: renovate/docs/development/major-release.md, renovate/docs/development/bump-node-major.md, renovate/docs/development/triage-guide.md, renovate/package.json (`engines`), renovate/.husky/commit-msg.

### 5.16.7 Security policy

`SECURITY.md` gives these rules:

- Report a security bug through GitHub Security Advisories of `renovatebot/renovate`. To discuss a finding first, send an e-mail to `renovate-disclosure@mend.io`.
- Give the maintainers time to investigate before you report the bug elsewhere.
- Do not create GitHub issues for security problems.
- Read the Terms of Service of the Mend Developer Platform before you reproduce a problem on Mend-hosted infrastructure. Such a test can need advance, express written consent.
- If you have a timeline for publication, tell the maintainers early.
- The project publishes a GHSA approximately one month after the patch. This time lets Mend customers and other users apply the patch.
- In the past, the project did not request CVE IDs. It will request a CVE ID for all future advisories at publication.

`SECURITY.md` does not list supported versions. The npm deprecation message of 5.16.6 states that versions older than the latest major are unsupported. `triage-guide.md` applies `auto:retry-latest` to reports from an older major. Section 5.14 gives the threat model.

Sources: renovate/SECURITY.md, renovate/AGENTS.md:L89, renovate/docs/development/major-release.md, renovate/docs/development/triage-guide.md.

### 5.16.8 Issues, discussions and triage

**Entry point.** Users start with GitHub Discussions. Only maintainers create issues. The sources give these details:

- `bug-handling.md` and `CODE_OF_CONDUCT.md`: only maintainers create issues. `triage-guide.md` adds "other approved users".
- `AGENTS.md`: only repository administrators create issues. Other users who create an issue get a block.
- The issue form `administration-only.yml` is for administrators only. `config.yml` disables blank issues and links to the discussions.
- The discussion templates are `request-help.yml`, `suggest-an-idea.yml` and `mend-hosted-request.yml`.

**Bug reports.** `bug-handling.md` gives these rules:

- A bug is behavior that is not as intended or documented. An absent feature is not automatically a bug.
- The maintainers create an issue only when it is actionable. They often need a minimal reproduction, logs or both.
- A bug discussion ends in one of three ways. It becomes an issue, or it closes as "behaving as designed", or it closes as a feature request.
- Open source has no SLAs. Mend.io customers tell their support contact.

**Triage.** `triage-guide.md` gives this workflow for a bug report:

1. Close obvious spam.
2. Convert a configuration question to an "Ask a question" discussion.
3. Close a duplicate with the `duplicate` label.
4. If the version is not the current major, apply `auto:retry-latest`. A bot then asks for a retry with a newer version.
5. If the relevant logs are absent, apply `auto:logs`.

For a feature request, step 5 changes: the triagist judges if the feature suits Renovate. If there is doubt, the core maintainers decide. A triagist can do these actions:

- Apply labels.
- Close, reopen and assign issues and pull requests.
- Mark duplicates and request reviews.
- Lock and unlock discussions.
- Convert single issues to discussions. The guide forbids a bulk conversion.

The label `status:requirements` means that the work needs more information or design first.

**Labels.** `issue-labeling.md` gives these label groups:

| Group | Labels |
| --- | --- |
| Status | `status:requirements`, `status:blocked`, `status:in-progress` |
| Type (one on each issue) | `type:bug`, `type:docs`, `type:feature`, `type:refactor`, and `breaking` for a major version |
| Bucket (zero or more, usually one) | 13 `bucket:*` labels, for example `bucket:ecosystem-depth`, `bucket:security-supply-chain`, `bucket:bug-fix`, `bucket:docs` |
| Motivation | `mend:customer-request`, `competitive` |
| Flags across groups | `lifecycle`, `rough-edge` |
| Audience (exactly one) | `audience:user`, `audience:operator`, `audience:mend-hosted`, `audience:maintainer` |
| Priority | `priority-1-critical`, `priority-2-high`, `priority-3-medium`, `priority-4-low` |
| Area | `platform:*`, `core:*`, `manager:*`, `datasource:*`, `versioning:*`, `worker:*`, `self-hosted` |
| New modules | `new datasource`, `new package manager`, `new platform`, `new versioning` |
| Maintenance | `duplicate`, `good first issue`, `help wanted`, and `auto:*` labels |

`audience:operator` applies to global-only keys and to the bot instance. `audience:user` applies to repository configuration. When a maintainer adds an `auto:*` label, the label action posts a fixed comment. `.github/label-actions.yml` defines comments for 45 labels, and 43 of them start with `auto:`. `issue-labeling.md` describes 10 `auto:*` labels. One of them, `auto:needs-details`, has no entry in `.github/label-actions.yml`.

The workflow `find-issues-with-missing-labels.yml` runs each week (`0 0 * * 0`). It lists issues without the necessary labels in a new issue. `pnpm labels:check` compares the module labels with the modules. `pnpm labels:show-commands` prints `gh label create` commands for absent labels.

**Reproductions.** `minimal-reproductions.md` gives these rules:

- A minimal reproduction has the fewest files, dependencies and configuration that still show the problem.
- Start from `renovatebot/minimal-reproduction-template`, or remove parts from a fork.
- Use a public repository on github.com. Use GitLab or Bitbucket only if the problem needs that platform.
- The `readme.md` explains the current and the expected behavior and links the discussion.
- The maintainers give priority to issues with a minimal reproduction. `help-us-help-you.md` adds that they fork reproductions into the `renovate-reproductions` organization.

**Conduct.** `help-us-help-you.md` and `CODE_OF_CONDUCT.md` give these rules:

- Be polite. Do not post a thumbs-down emoji, except in a poll. Do not post "any update?" comments.
- Do not spam other issues. Use the "Subscribe" button.
- Give adequate descriptions. Filter the logs before you share them.
- The project answers rudeness with automated comments, temporary blocks and permanent bans. To ask for an unblock, send a short e-mail to `renovate@mend.io`. Then wait 1 to 2 business days.

`CODE_OF_CONDUCT.md` says that the core contributors and the maintainers focus on these kinds of work:

- Work that helps many users.
- Fixes of regressions.
- Work that a Mend.io customer needs.
- Work that a third party sponsors after independent validation.
- Work that the maintainers need or want.

For more help, the page names two options: become a Mend.io customer, or hire a contributor for consultancy.

Sources: renovate/docs/development/bug-handling.md, renovate/docs/development/triage-guide.md, renovate/docs/development/issue-labeling.md, renovate/docs/development/minimal-reproductions.md, renovate/docs/development/help-us-help-you.md, renovate/CODE_OF_CONDUCT.md, renovate/AGENTS.md:L76-L89, renovate/.github/ISSUE_TEMPLATE/administration-only.yml, renovate/.github/ISSUE_TEMPLATE/config.yml, renovate/.github/DISCUSSION_TEMPLATE/, renovate/.github/label-actions.yml, renovate/.github/workflows/find-issues-with-missing-labels.yml:L1-L29.

### 5.16.9 Documentation site

The site `https://docs.renovatebot.com` comes from this repository. Most pages are in `docs/usage/`. The tools are MkDocs and Material for MkDocs. The documentation gives these facts:

- A commit to `main` starts the publication. If a documentation change is not live within a day, ping the maintainers on the pull request.
- The repository `renovatebot/renovatebot.github.io` has `renovatebot/renovate` as a Git submodule. Renovate automerges the submodule update after the tests pass. A GitHub Actions workflow on `main` builds the site and pushes it to GitHub Pages.
- `uv sync` installs the Python dependencies of `pyproject.toml`: `mkdocs-material==9.8.2` and `mkdocs-awesome-pages-plugin==2.10.1`.
- `pnpm build:docs` generates the pages with `tools/generate-docs.ts`. `pnpm mkdocs serve` shows a local preview.
- `pnpm mkdocs build` runs `uv run mkdocs build --strict` in `tools/mkdocs`. It sets `RENOVATE_VERSION` and `MKDOCS_INCLUDE_ANNOUNCEMENT`. The options are `--version`, `--no-build`, `--no-strict` and `--no-announcement`.
- The build uses `gh` to fetch issues and needs `GITHUB_TOKEN`. `SKIP_GITHUB_ISSUES=true` skips the fetch.
- Section 5.15 gives the release assets `docs.tgz` and `mkdocs-site.tgz`.

**Code blocks.** `pnpm run doc-fence-check` validates `json`, `jsonc`, `js` and `javascript` blocks. A block must parse, need no migration, and be valid Renovate configuration without warnings. These rules apply:

- `json` and `jsonc` blocks are repository configuration by default.
- `js` and `javascript` blocks are global configuration. The check reads them only in `docs/` and in `readme.md` files under `lib/`.
- `{configType=none}` and `{configType=global}` change the type. `{ignoreConfigWarnings=true}` accepts warnings.
- `<!-- schema-validation-disable-next-block -->` skips the configuration checks only. `<!-- doc-fence-check-disable-next-block -->` skips all checks.

Sources: renovate/docs/development/docs-site.md, renovate/docs/development/setup.md (Documentation), renovate/docs/usage/getting-started/use-cases.md (Example of automerging internal dependencies), renovate/docs/usage/about-us.md (About these docs), renovate/pyproject.toml, renovate/tools/mkdocs.ts:L17-L47, renovate/tools/generate-docs.ts.

### 5.16.10 Project information

**People.** `about-us.md` gives these facts:

- Mend staff created Renovate and continue to work on it. More than 1000 outside contributors helped.
- The maintainers are `@viceice`, `@secustor` and `@jamietanna`. `@rarkins` created Renovate and maintained it to August 2025.
- For paid help, become a Mend.io customer, for example of Renovate Enterprise. Or hire a contributor: `@secustor` offers consultancy. Mend.io staff do not offer it.

**Community tools.** `community-tools.md` lists these tools. The Renovate team does not support them officially.

| Tool | Facts |
| --- | --- |
| Renovate Operator (`mogenius/renovate-operator`) | A Kubernetes operator around the CLI. It has CRD schedules with cron syntax and parallel runs with a concurrency limit. It also has autodiscovery, a web dashboard and a webhook API. It gives Prometheus metrics and health checks. |
| `renovate-pretty-log` | A local view of debug logs: a TUI with search and filters, and a single-page HTML export. A Renovate maintainer maintains it. |
| Renovate Config Debugger (`https://renovate.secustor.dev/`) | Runs the configuration pipeline of Renovate in the browser. It shows each stage, the preset tree and the source of each value. It can simulate an update and extract dependencies. A CLI, an MCP server and an image are also available. |

**Lists of pages.** `reading-list.md` gives lists for beginners, intermediate users and advanced users. It also gives lists for self-hosted operation and for private packages. A new user keeps `config:recommended` and the Dependency Dashboard, and creates custom configuration only when necessary (Section 3.18).

**Brand.** `logo-brand-guidelines.md` gives these rules:

- Do not pretend to be the real Renovate application or a Renovate developer. An example is a self-hosted bot with the name @realrenovatebot.
- You can use the name for the official application, or as a short name for your own instance when the context is clear.
- You can use the logo in a readme icon or badge, or as the avatar of a self-hosted bot with a different name.
- Do not use the banner images. The project keeps the rights to the logo, the name and the brand.

**User stories.** Two user stories give field reports:

| Story | Facts |
| --- | --- |
| Swissquote | Start in November 2019 with the now deprecated `renovate/pro` image. 30 repositories gave 700 pull requests in the first month. Groups for `minor` and `patch` and weekend schedules for third-party updates reduced this to 400 in the second month and 200 in the third month. A custom Node.js scheduler runs one Docker container for each repository, ten in parallel. It sends metrics to InfluxDB for Grafana. In November 2023: 857 of approximately 2000 active repositories, and 11000 merged pull requests. |
| AUR packages | A regex custom manager reads `pkgver=... # renovate: datasource=... depName=...` lines in `PKGBUILD` files, with `extractVersionTemplate` `^v?(?<version>.*)$`. Renovate cannot update the checksums and `.SRCINFO` (issue #16923). A GitHub Actions workflow does that and publishes to the AUR. |

Sources: renovate/docs/usage/about-us.md, renovate/docs/usage/community-tools.md, renovate/docs/usage/reading-list.md, renovate/docs/usage/logo-brand-guidelines.md, renovate/docs/usage/user-stories/swissquote.md, renovate/docs/usage/user-stories/maintaining-aur-packages-with-renovate.md.

---

[Contents](README.md) | Previous: [Section 4](04-modules.md) | Next: [Section 6](06-mend-renovate-ce.md)
