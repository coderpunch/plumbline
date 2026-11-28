# Appendix B. Module catalogue

Part of the [Renovate product family specification](README.md).

[Contents](README.md) | Previous: [Appendix A](appendix-a-options.md) | Next: [Appendix C](appendix-c-mend-env-vars.md)

This appendix lists all modules of the Renovate CLI in the clone at commit `317eb0752dd7` (2026-11-28 02:21Z).
A script generated the tables from the source files. The script reads the files as text and does not run Renovate code.
Section 4 specifies the module interfaces. This appendix gives the values of each module.

NOTE: The script is `spec/tools/04-modules/catalogue.py`. The renderer is `spec/tools/04-modules/render_appendix.py`. The raw data is `spec/data/04-modules/catalogue.json`.

NOTE: On 2026-11-28, separate scripts in `spec/tools/verify-04-modules/` parsed the source files again. They found the same counts. They compared these parts with the source and found no difference:

- All rows of Tables B.2, B.3-1, B.5 and B.6. For Table B.3-1, the scripts compared the literal patterns. A hand check covered the computed patterns of `flux`, `hermit` and `mise`.
- All capability columns of Table B.3-2. For the datasource column, the scripts checked 47 managers. A hand check covered 8 other managers.
- All columns of Table B.4 except "Default registry URLs". A hand check covered 22 rows of that column.

## B.1 Counts and verification

The script counted the registrations in each `api.ts` file. It also counted the subdirectories of each module directory.

| Module type | Registered in `api.ts` | Subdirectories | Difference | Published list on docs.renovatebot.com |
| --- | --- | --- | --- | --- |
| Platform | 11 | 12 | `utils` is a helper directory, not a platform. | 11 |
| Manager | 120 (+2 custom: `regex`, `jsonata`) | 121 | `custom` holds the 2 custom managers. | 122 (120 + `regex` + `jsonata`) |
| Datasource | 85 | 85 | None. `custom` is a registered datasource. | 85 |
| Versioning | 58 | 58 | None. | 58 |

The published counts come from the link lists on the module index pages, accessed 2026-11-28. They agree with the clone.

Sources: renovate/lib/modules/platform/api.ts, renovate/lib/modules/manager/api.ts, renovate/lib/modules/manager/custom/api.ts, renovate/lib/modules/datasource/api.ts, renovate/lib/modules/versioning/api.ts, https://docs.renovatebot.com/modules/platform/, https://docs.renovatebot.com/modules/manager/, https://docs.renovatebot.com/modules/datasource/, https://docs.renovatebot.com/modules/versioning/ (accessed 2026-11-28)

## B.2 Platforms

The table shows the optional `Platform` members that each platform module exports. All platforms export the mandatory members. Section 4.2 gives the full interface. Section 4.3 gives the feature matrix.

| Platform `id` | Optional members that the module exports |
| --- | --- |
| `azure` | `reattemptPlatformAutomerge`, `applyRepoConfig` |
| `bitbucket` | (none) |
| `bitbucket-server` | `getBranchForceRebase`, `refreshPr`, `reattemptPlatformAutomerge`, `expandGroupMembers`, `extractRulesFromCodeOwnersLines` |
| `codecommit` | `experimental` |
| `forgejo` | `getIssue` |
| `gerrit` | `experimental` |
| `gitea` | `getIssue` |
| `github` | `getIssue`, `getVulnerabilityAlerts`, `getBranchForceRebase`, `isBranchMergeQueueEnabled`, `isPrInMergeQueue`, `reattemptPlatformAutomerge`, `cancelPlatformAutomerge`, `tryReuseAutoclosedPr` |
| `gitlab` | `getIssue`, `getBranchForceRebase`, `isBranchMergeQueueEnabled`, `isPrInMergeQueue`, `reattemptPlatformAutomerge`, `filterUnavailableUsers`, `expandGroupMembers`, `extractRulesFromCodeOwnersLines`, `labelCharLimit` |
| `local` | `experimental` |
| `scm-manager` | `experimental` |

Sources: renovate/lib/modules/platform/types.ts:L247, renovate/lib/modules/platform/*/index.ts

## B.3 Managers

The clone registers 120 managers in `lib/modules/manager/api.ts` and 2 custom managers in `lib/modules/manager/custom/api.ts`.
Table B.3-1 gives the file match data. Table B.3-2 gives the capabilities.

These rules apply to the tables:

- "Enabled" is `no` if the `defaultConfig` of the manager sets `enabled: false`.
- "(empty)" in `managerFilePatterns` means `[]`. The manager finds no files until you configure patterns.
- A pattern between two `/` characters is a regular expression. Other patterns are globs.
- "-" in "Display name" or "Categories" means that the module does not export `displayName` or `categories`.

Table B.3-1. Managers: name, categories and default file patterns

| Manager | Display name | Categories | Enabled | Default `managerFilePatterns` |
| --- | --- | --- | --- | --- |
| `ant` | Apache Ant | `java` | yes | `**/build.xml` |
| `ansible` | - | `ansible`, `iac` | yes | `/(^\|/)tasks/[^/]+\.ya?ml$/` |
| `ansible-galaxy` | - | `ansible`, `iac` | yes | `/(^\|/)(galaxy\|requirements)(\.ansible)?\.ya?ml$/` |
| `apm` | APM | - | yes | `/(^\|/)apm\.ya?ml$/` |
| `argocd` | Argo CD | `kubernetes`, `cd` | yes | (empty) |
| `asdf` | asdf | - | yes | `/(^\|/)\.tool-versions$/` |
| `azure-pipelines` | - | `ci` | no | `/(^\|/).azuredevops/.+\.ya?ml$/`<br>`/azure.*pipelines?.*\.ya?ml$/` |
| `batect` | - | `batect` | yes | `/(^\|/)batect(-bundle)?\.ya?ml$/` |
| `batect-wrapper` | - | `batect` | yes | `/(^\|/)batect$/` |
| `bazel` | - | `bazel` | yes | `/(^\|/)WORKSPACE(\|\.bazel\|\.bzlmod)$/`<br>`/\.WORKSPACE\.bazel$/`<br>`/\.bzl$/` |
| `bazel-module` | - | `bazel` | yes | `/(^\|/\|\.)MODULE\.bazel$/` |
| `bazelisk` | - | `bazel` | yes | `/(^\|/)\.bazelversion$/` |
| `bicep` | - | `iac` | yes | `/\.bicep$/` |
| `bitbucket-pipelines` | - | `ci` | yes | `**/*-pipelines.yml` |
| `bitrise` | - | `ci` | yes | `/(^\|/)bitrise\.ya?ml$/` |
| `buildkite` | - | `ci` | yes | `/buildkite\.ya?ml/`<br>`/\.buildkite/.+\.ya?ml$/` |
| `buildpacks` | - | `docker`, `ci`, `cd` | yes | `/(^\|/)project\.toml$/` |
| `bun` | - | `js` | yes | `/(^\|/)bun\.lockb?$/`<br>`/(^\|/)package\.json$/` |
| `bun-version` | - | `js` | yes | `/(^\|/)\.bun-version$/` |
| `bundler` | - | `ruby` | yes | `/(^\|/)Gemfile$/` |
| `cake` | - | `dotnet` | yes | `/\.cake$/` |
| `cargo` | - | `rust` | yes | `/(^\|/)Cargo\.toml$/` |
| `cdnurl` | CDN URL | `cd` | yes | (empty) |
| `circleci` | CircleCI | `ci` | yes | `/(^\|/)\.circleci/.+\.ya?ml$/` |
| `cloudbuild` | Cloud Build | `ci` | yes | `/(^\|/)cloudbuild\.ya?ml/` |
| `cocoapods` | CocoaPods | `swift` | yes | `/(^\|/)Podfile$/` |
| `composer` | - | `php` | yes | `/(^\|/)([\w-]*)composer\.json$/` |
| `conan` | - | `c` | yes | `/(^\|/)conanfile\.(txt\|py)$/` |
| `copier` | - | `python` | yes | `/(^\|/)\.copier-answers(\..+)?\.ya?ml/` |
| `cpanfile` | cpanfile | `perl` | yes | `/(^\|/)cpanfile$/` |
| `crossplane` | - | `kubernetes`, `iac` | yes | (empty) |
| `crow` | - | `ci` | yes | `/^\.crow(?:/[^/]+)?\.ya?ml$/` |
| `deno` | - | `js` | yes | `/(^\|/)deno\.lock$/`<br>`/(^\|/)deno\.(json\|jsonc)$/` |
| `deps-edn` | deps.edn | `java` | yes | `/(^\|/)(?:deps\|bb)\.edn$/` |
| `devbox` | - | - | yes | `/(^\|/)devbox\.json$/` |
| `devcontainer` | - | `docker` | yes | `/^.devcontainer/devcontainer.json$/`<br>`/^.devcontainer.json$/`<br>`/^.devcontainer/[^/]+/devcontainer.json$/` |
| `docker-compose` | - | `docker` | yes | `/(^\|/)(?:docker-)?compose[^/]*\.ya?ml$/` |
| `dockerfile` | - | `docker` | yes | `/(^\|/\|\.)([Dd]ocker\|[Cc]ontainer)file$/`<br>`/(^\|/)([Dd]ocker\|[Cc]ontainer)file[^/]*$/` |
| `droneci` | - | `ci` | yes | `/(^\|/)\.drone\.yml$/` |
| `fleet` | Rancher Fleet | `cd`, `kubernetes` | yes | `/(^\|/)fleet\.ya?ml/` |
| `flux` | - | `cd`, `kubernetes` | yes | `/(?:^\|/)gotk-components\.ya?ml$/` (see note) |
| `fvm` | FVM | `dart` | yes | `/(^\|/)\.fvm/fvm_config\.json$/`<br>`/(^\|/)\.fvmrc$/` |
| `gemspec` | gemspec | `ruby` | yes | `/\.gemspec$/` |
| `git-submodules` | - | - | no | `/(^\|/)\.gitmodules$/` |
| `github-actions` | GitHub Actions | `ci` | yes | `/(^\|/)(workflow-templates\|\.(?:github\|gitea\|forgejo)/(?:workflows\|actions))/.+\.ya?ml$/`<br>`/(^\|/)action\.ya?ml$/` |
| `gitlabci` | GitLab CI/CD | `ci` | yes | `/\.gitlab-ci\.ya?ml$/` |
| `gitlabci-include` | GitLab CI/CD include | `ci` | yes | `/\.gitlab-ci\.ya?ml$/` |
| `glasskube` | - | `kubernetes`, `cd` | yes | (empty) |
| `gleam` | - | `elixir` | yes | `/(^\|/)gleam.toml$/` |
| `gomod` | Go Modules | `golang` | yes | `/(^\|/)go\.mod$/` |
| `gradle` | - | `java` | yes | `/\.gradle(\.kts)?$/`<br>`/(^\|/)gradle\.properties$/`<br>`/(^\|/)gradle/.+\.toml$/`<br>`/(^\|/)buildSrc/.+\.kt$/`<br>`/\.versions\.toml$/`<br>`/(^\|/)versions.props$/`<br>`/(^\|/)versions.lock$/` |
| `gradle-wrapper` | - | `java` | yes | `/(^\|/)gradle/wrapper/gradle-wrapper\.properties$/` |
| `haskell-cabal` | - | `haskell` | yes | `/\.cabal$/` |
| `helm-requirements` | Helm v2 Chart Dependencies | `helm`, `kubernetes` | yes | `/(^\|/)requirements\.ya?ml$/` |
| `helm-values` | - | `helm`, `kubernetes` | yes | `/(^\|/)values\.ya?ml$/` |
| `helmfile` | - | `cd`, `helm`, `kubernetes` | yes | `/(^\|/)helmfile\.ya?ml(?:\.gotmpl)?$/`<br>`/(^\|/)helmfile\.d/.+\.ya?ml(?:\.gotmpl)?$/` |
| `helmsman` | - | `cd`, `helm`, `kubernetes` | yes | (empty) |
| `helmv3` | Helm v3 | `helm`, `kubernetes` | yes | `/(^\|/)Chart\.ya?ml$/` |
| `hermit` | - | - | yes | `/(^\|/)bin/hermit$/` (see note) |
| `homeassistant-manifest` | Home Assistant Manifest | `python` | yes | `/(^\|/)manifest\.json$/` |
| `homebrew` | - | - | yes | `/^Formula/\w*/?[^/]+[.]rb$/` |
| `html` | HTML | `cd` | yes | `/\.html?$/` |
| `jenkins` | - | `ci` | yes | `/(^\|/)plugins\.(txt\|ya?ml)$/` |
| `jsonnet-bundler` | jsonnet-bundler | `kubernetes` | yes | `/(^\|/)jsonnetfile\.json$/` |
| `julia` | Julia | `julia` | yes | `/(^\|/)(Julia)?Project\.toml$/` |
| `kotlin-script` | - | `java` | yes | `/^.+\.main\.kts$/` |
| `kubernetes` | - | `kubernetes` | yes | (empty) |
| `kustomize` | - | `kubernetes` | yes | `/(^\|/)kustomization\.ya?ml$/` |
| `leiningen` | - | `java` | yes | `/(^\|/)project\.clj$/` |
| `maven` | - | `java` | yes | `/(^\|/\|\.)pom\.xml$/`<br>`/(^\|/)pom\.template\.xml$/`<br>`/^(((\.mvn)\|(\.m2))/)?settings\.xml$/`<br>`/(^\|/)\.mvn/extensions\.xml$/` |
| `maven-wrapper` | - | `java` | yes | `/(^\|\/).mvn/wrapper/maven-wrapper.properties$/`<br>`/(^\|\/)mvnw(.cmd)?$/` |
| `meteor` | - | `js` | yes | `/(^\|/)package\.js$/` |
| `mint` | - | `swift` | yes | `/(^\|/)Mintfile$/` |
| `mise` | mise-en-place | - | yes | `**/.mise{,.*}.toml`<br>`**/mise{,.*}.toml`<br>`**/mise/config{,.*}.toml`<br>`**/.mise/config{,.*}.toml`<br>`**/.config/mise{,.*}.toml`<br>`**/.config/mise/mise{,.*}.toml`<br>`**/.config/mise/config{,.*}.toml`<br>`**/.config/mise/conf.d/*.toml`<br>`**/.rtx{,.*}.toml` (see note) |
| `mix` | - | `elixir` | yes | `/(^\|/)mix\.exs$/` |
| `nix` | - | - | no | `/(^\|/)flake\.nix$/` |
| `nodenv` | nodenv | `js`, `node` | yes | `/(^\|/)\.node-version$/` |
| `npm` | npm | `js` | yes | `/(^\|/)package\.json$/`<br>`/(^\|/)pnpm-workspace\.yaml$/`<br>`/(^\|/)\.yarnrc\.yml$/` |
| `nuget` | NuGet | `dotnet` | yes | `/\.(?:cs\|fs\|vb\|sql)proj$/`<br>`/\.(?:props\|targets)$/`<br>`/(^\|/)dotnet-tools\.json$/`<br>`/(^\|/)global\.json$/` |
| `nvm` | nvm | `js`, `node` | yes | `/(^\|/)\.nvmrc$/` |
| `ocb` | OpenTelemetry Collector Builder (ocb) | `golang` | yes | (empty) |
| `osgi` | OSGi | `java` | yes | `/(^\|/)src/main/features/.+\.json$/` |
| `paket` | - | `dotnet` | yes | `/(^\|/)paket\.dependencies$/` |
| `pep621` | PEP 621 | `python` | yes | `/(^\|/)pyproject\.toml$/` |
| `pep723` | PEP 723 | `python` | yes | (empty) |
| `pip-compile` | pip-compile | `python` | yes | (empty) |
| `pip_requirements` | pip Requirements | `python` | yes | `/(^\|/)[\w-]*requirements([-._]\w+)?\.(txt\|pip)$/` |
| `pip_setup` | pip setup.py | `python` | yes | `/(^\|/)setup\.py$/` |
| `pipenv` | - | `python` | yes | `/(^\|/)Pipfile$/` |
| `pixi` | - | `python` | yes | `/(^\|/)pyproject\.toml$/`<br>`/(^\|/)pixi\.toml$/` |
| `poetry` | - | `python` | yes | `/(^\|/)pyproject\.toml$/` |
| `pre-commit` | pre-commit | - | no | `/(^\|/)\.pre-commit-config\.ya?ml$/` |
| `proto` | proto | - | yes | `**/.prototools` |
| `pub` | pub | `dart` | yes | `/(^\|/)pubspec\.ya?ml$/` |
| `puppet` | - | `iac`, `ruby` | yes | `/(^\|/)Puppetfile$/` |
| `pyenv` | pyenv | `python` | yes | `/(^\|/)\.python-version$/` |
| `quadlet` | - | `docker` | yes | `/.+\.container$/`<br>`/.+\.image$/`<br>`/.+\.volume$/` |
| `renovate-config` | - | - | yes | (computed, see note) |
| `ruby-version` | .ruby-version | `ruby` | yes | `/(^\|/)\.ruby-version$/` |
| `runtime-version` | runtime.txt | `python` | yes | `/(^\|/)runtime.txt$/` |
| `rust-toolchain` | Rust Toolchain | `rust` | yes | `/(^\|/)rust-toolchain(\.toml)?$/` |
| `sbt` | sbt | `java` | yes | `/\.sbt$/`<br>`/project/[^/]*\.scala$/`<br>`/project/build\.properties$/`<br>`/(^\|/)repositories$/` |
| `scalafmt` | - | `java` | yes | `/(^\|/)\.scalafmt.conf$/` |
| `setup-cfg` | Setuptools (setup.cfg) | `python` | yes | `/(^\|/)setup\.cfg$/` |
| `smithy` | Smithy | `java` | yes | `/(^\|/)smithy-build\.json$/` |
| `sveltos` | - | `kubernetes`, `cd` | yes | (empty) |
| `swift` | Swift Package Manager | `swift` | yes | `/(^\|/)Package\.swift/` |
| `tekton` | - | `ci`, `cd` | yes | (empty) |
| `terraform` | - | `iac`, `terraform` | yes | `**/*.tf`<br>`**/*.tofu` |
| `terraform-version` | .terraform-version | `terraform` | yes | `/(^\|/)\.terraform-version$/` |
| `terragrunt` | - | `iac`, `terraform` | yes | `/(^\|/)terragrunt\.hcl$/` |
| `terragrunt-version` | .terragrunt-version | `terraform` | yes | `/(^\|/)\.terragrunt-version$/` |
| `tflint-plugin` | TFLint Plugins | `terraform` | yes | `/\.tflint\.hcl$/` |
| `travis` | Travis CI | `ci` | yes | `/^\.travis\.ya?ml$/` |
| `typst` | Typst package | - | yes | `/\.typ$/` |
| `unity3d` | - | `dotnet` | yes | `**/ProjectSettings/ProjectVersion.txt` |
| `velaci` | Vela | `ci` | yes | `/(^\|/)\.vela\.ya?ml$/` |
| `vendir` | vendir | `helm`, `kubernetes` | yes | `/(^\|/)vendir\.yml$/` |
| `woodpecker` | - | `ci` | yes | `/^\.woodpecker(?:/[^/]+)?\.ya?ml$/` |
| `xcodegen` | XcodeGen | `swift` | yes | `**/project.yml` |
| `regex` (custom) | Regex | `custom` | yes | (set in each `customManagers` entry) |
| `jsonata` (custom) | JSONata | `custom` | yes | (set in each `customManagers` entry) |

Notes for Table B.3-1:

- `flux`: Computed from `systemManifestFileNameRegex` in `lib/modules/manager/flux/common.ts`.
- `hermit`: Read from `lib/modules/manager/hermit/default-config.ts`.
- `mise`: Computed as `**/<location>` for each entry of `configFileLocations` in `lib/modules/manager/mise/config-files.ts`.
- `renovate-config`: Computed: all names from `getConfigFileNames()` in `lib/config/app-strings.ts`, except `package.json`. Section 3 gives these file names.

Table B.3-2. Managers: datasources and capabilities

Column key: "Extract" is `file` for `extractPackageFile` and `all` for `extractAllPackageFiles`. "LFM" is `supportsLockFileMaintenance`, with `lockFileNames` in parentheses. "Art" is `updateArtifacts`. "Dep" is `updateDependency`. "Lock" is `updateLockedDependency`. "PkgVer" is `bumpPackageVersion`. "Range" is `getRangeStrategy`.

| Manager | Supported datasources | Extract | LFM | Art | Dep | Lock | PkgVer | Range |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `ant` | `maven` | file+all | no | no | yes | no | no | no |
| `ansible` | `docker` | file | no | no | no | no | no | no |
| `ansible-galaxy` | `galaxy-collection`, `git-tags`, `github-tags` | file | no | no | no | no | no | no |
| `apm` | `github-tags`, `gitlab-tags`, `git-tags`, `github-digest`, `git-refs` | file | yes (`apm.lock.yaml`) | yes | no | no | no | no |
| `argocd` | `docker`, `git-tags`, `helm` | file | no | no | no | no | no | no |
| `asdf` | `dart-version`, `docker`, `dotnet-version`, `flutter-version`, `github-releases`, `github-tags`, `hexpm-bob`, `java-version`, `node-version`, `npm`, `pypi`, `ruby-version`, `rust-version` | file | no | no | no | no | no | no |
| `azure-pipelines` | `azure-pipelines-tasks`, `git-tags` | file | no | no | no | no | no | no |
| `batect` | `docker`, `git-tags` | file+all | no | no | no | no | no | no |
| `batect-wrapper` | `github-releases` | file | no | yes | no | no | no | no |
| `bazel` | `docker`, `github-releases`, `github-tags`, `go` | file | no | yes | no | no | no | no |
| `bazel-module` | `bazel`, `crate`, `docker`, `github-tags`, `maven` | file | yes (`MODULE.bazel.lock`) | yes | no | no | no | no |
| `bazelisk` | `github-releases` | file | yes (`MODULE.bazel.lock`) | yes | no | no | no | no |
| `bicep` | `azure-bicep-resource` | file | no | no | no | no | no | no |
| `bitbucket-pipelines` | `docker` | file | no | no | no | no | no | no |
| `bitrise` | `bitrise`, `git-tags` | file | no | no | no | no | no | no |
| `buildkite` | `github-tags`, `bitbucket-tags` | file | no | no | no | no | no | no |
| `buildpacks` | `docker`, `buildpacks-registry` | file | no | no | no | no | no | no |
| `bun` | `github-tags`, `npm` | all | yes (`bun.lockb`, `bun.lock`) | yes | yes | no | no | yes |
| `bun-version` | `npm` | file | no | no | no | no | no | no |
| `bundler` | `rubygems`, `ruby-version` | file | yes (`Gemfile.lock`) | yes | no | yes | no | no |
| `cake` | `nuget` | file | no | no | no | no | no | no |
| `cargo` | `crate`, `github-tags`, `gitlab-tags`, `git-refs`, `git-tags` | file | yes (`Cargo.lock`) | yes | no | yes | yes | yes |
| `cdnurl` | `cdnjs` | file | no | no | no | no | no | no |
| `circleci` | `docker`, `orb` | file | no | no | no | no | no | yes |
| `cloudbuild` | `docker` | file | no | no | no | no | no | no |
| `cocoapods` | `git-tags`, `github-tags`, `gitlab-tags`, `pod` | file | no | yes | no | no | no | no |
| `composer` | `bitbucket-tags`, `git-tags`, `packagist` | file | yes (`composer.lock`) | yes | no | yes | no | yes |
| `conan` | `conan` | file | yes (`conan.lock`) | yes | no | no | no | yes |
| `copier` | `git-tags` | file | no | yes | yes | no | no | no |
| `cpanfile` | `cpan`, `github-tags` | file | no | no | no | no | no | no |
| `crossplane` | `docker` | file | no | no | no | no | no | no |
| `crow` | `docker` | file | no | no | no | no | no | no |
| `deno` | `npm`, `jsr`, `deno` | all | yes (`deno.lock`) | yes | yes | no | no | yes |
| `deps-edn` | `clojure` | file | no | no | no | no | no | no |
| `devbox` | `devbox` | file | yes (`devbox.lock`) | yes | no | no | no | no |
| `devcontainer` | `docker`, `golang-version`, `node-version`, `python-version`, `ruby-version` | file | no | no | no | no | no | no |
| `docker-compose` | `docker` | file | no | no | no | no | no | no |
| `dockerfile` | `apk`, `deb`, `docker` | file | no | no | no | no | no | no |
| `droneci` | `docker` | file | no | no | no | no | no | no |
| `fleet` | `git-tags`, `helm`, `docker` | file | no | no | no | no | no | no |
| `flux` | `github-releases`, `git-refs`, `github-tags`, `gitlab-tags`, `git-tags`, `bitbucket-tags`, `helm`, `docker` | file+all | no | yes | no | no | no | no |
| `fvm` | `flutter-version` | file | no | no | no | no | no | no |
| `gemspec` | `rubygems` | file | no | yes | no | yes | no | no |
| `git-submodules` | `git-refs` | file | no | yes | yes | no | no | no |
| `github-actions` | `gitea-tags`, `github-digest`, `github-runners`, `github-tags`, `rust-version` | file | no | no | no | no | no | no |
| `gitlabci` | `docker`, `gitlab-tags` | file+all | no | no | no | no | no | no |
| `gitlabci-include` | `gitlab-tags` | file | no | no | no | no | no | no |
| `glasskube` | `glasskube-packages` | file+all | no | no | no | no | no | no |
| `gleam` | `hex` | file | yes (`manifest.toml`) | yes | no | no | no | yes |
| `gomod` | `go`, `golang-version` | file | no | yes | yes | no | no | no |
| `gradle` | `maven` | all | yes (`gradle.lockfile`) | yes | yes | no | no | no |
| `gradle-wrapper` | `gradle-version` | file | no | yes | no | no | no | no |
| `haskell-cabal` | `hackage` | file | no | no | no | no | no | yes |
| `helm-requirements` | `helm` | file | no | no | no | no | no | no |
| `helm-values` | `docker` | file | no | no | no | no | no | no |
| `helmfile` | `helm`, `docker` | file | yes (`helmfile.lock`) | yes | no | no | no | no |
| `helmsman` | `helm`, `docker` | file | no | no | no | no | no | no |
| `helmv3` | `docker`, `helm` | file | yes (`Chart.lock`) | yes | no | no | yes | no |
| `hermit` | `hermit` | file | no | yes | yes | no | no | no |
| `homeassistant-manifest` | `pypi`, `git-tags` | file | no | no | no | no | no | no |
| `homebrew` | `github-tags`, `github-releases`, `npm` | file | no | no | yes | no | no | no |
| `html` | `cdnjs` | file | no | no | no | no | no | no |
| `jenkins` | `jenkins-plugins` | file | no | no | no | no | no | no |
| `jsonnet-bundler` | `git-tags` | file | yes (`jsonnetfile.lock.json`) | yes | no | no | no | no |
| `julia` | `julia` | file | no | no | no | no | yes | yes |
| `kotlin-script` | `maven` | file | no | no | no | no | no | no |
| `kubernetes` | `docker`, `kubernetes-api` | file | no | no | no | no | no | no |
| `kustomize` | `docker`, `git-tags`, `github-tags`, `helm` | file | no | yes | no | no | no | no |
| `leiningen` | `clojure` | file | no | no | no | no | no | no |
| `maven` | `maven`, `docker` | all | no | no | yes | no | yes | no |
| `maven-wrapper` | `maven` | file | no | yes | no | no | no | no |
| `meteor` | `npm` | file | no | no | no | no | no | no |
| `mint` | `git-tags` | file | no | no | no | no | no | no |
| `mise` | `bitbucket-tags`, `conda`, `crate`, `dart-version`, `docker`, `dotnet-version`, `flutter-version`, `git-refs`, `git-tags`, `github-digest`, `github-releases`, `github-tags`, `gitlab-releases`, `gitlab-tags`, `go`, `hexpm-bob`, `java-version`, `node-version`, `npm`, `nuget`, `pypi`, `ruby-version`, `rubygems`, `rust-version` (see note) | file | yes (`mise.lock`) | yes | no | yes | no | no |
| `mix` | `github-tags`, `git-tags`, `hex` | file | yes (`mix.lock`) | yes | no | no | no | yes |
| `nix` | `git-refs` | file | yes (`flake.lock`) | yes | no | no | no | yes |
| `nodenv` | `node-version` | file | no | no | no | no | no | no |
| `npm` | `github-tags`, `npm`, `node-version` | all | yes (`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`) | yes | yes | yes | yes | yes |
| `nuget` | `docker`, `dotnet-version`, `nuget` | file | yes (`packages.lock.json`) | yes | no | no | yes | no |
| `nvm` | `node-version` | file | no | no | no | no | no | no |
| `ocb` | `go` | file | no | no | no | no | yes | no |
| `osgi` | `maven` | file | no | no | no | no | no | no |
| `paket` | `nuget` | file | yes (`paket.lock`) | yes | no | yes | no | yes |
| `pep621` | `pypi` | file | yes (`pdm.lock`, `uv.lock`) | yes | no | no | yes | no |
| `pep723` | `pypi` | file | no | no | no | no | no | no |
| `pip-compile` | `pypi`, `git-tags` | file+all | yes (`requirements.txt`) | yes | no | no | no | no |
| `pip_requirements` | `pypi`, `git-tags` | file | no | yes | no | no | no | no |
| `pip_setup` | `pypi` | file | no | no | no | no | no | no |
| `pipenv` | `pypi` | file | yes (`Pipfile.lock`) | yes | no | no | no | no |
| `pixi` | `pypi`, `conda` | file | yes (`pixi.lock`) | yes | no | no | no | no |
| `poetry` | `pypi`, `github-tags`, `github-releases`, `gitlab-tags`, `git-refs`, `git-tags` | file | yes (`poetry.lock`) | yes | no | yes | yes | no |
| `pre-commit` | `forgejo-tags`, `github-tags`, `gitlab-tags` | file | no | no | no | no | no | no |
| `proto` | `github-releases`, `github-tags`, `node-version`, `npm`, `ruby-version`, `rust-version` | file | no | no | no | no | no | no |
| `pub` | `dart`, `dart-version`, `flutter-version` | file | yes (`pubspec.lock`) | yes | no | no | no | no |
| `puppet` | `puppet-forge`, `github-tags`, `git-tags` | file | no | no | no | no | no | no |
| `pyenv` | `docker` | file | no | no | no | no | no | no |
| `quadlet` | `docker` | file | no | no | no | no | no | no |
| `renovate-config` | `dart-version`, `dotnet-version`, `gitea-tags`, `github-releases`, `github-tags`, `gitlab-tags`, `gradle-version`, `java-version`, `npm`, `nuget`, `pypi`, `rubygems`, `rust-version` (see note) | file | no | no | no | no | no | no |
| `ruby-version` | `ruby-version` | file | no | no | no | no | no | no |
| `runtime-version` | `docker` | file | no | no | no | no | no | no |
| `rust-toolchain` | `rust-version` | file | no | no | no | no | no | no |
| `sbt` | `maven`, `sbt-package`, `sbt-plugin`, `github-releases` | file+all | no | no | no | no | yes | no |
| `scalafmt` | `github-releases` | file | no | no | no | no | no | no |
| `setup-cfg` | `pypi` | file | no | no | no | no | no | no |
| `smithy` | `maven` | file | no | no | no | no | no | no |
| `sveltos` | `docker`, `helm` | file | no | no | no | no | no | no |
| `swift` | `git-tags`, `github-tags`, `gitlab-tags`, `swift-package-registry` | file+all | no | yes | no | no | no | yes |
| `tekton` | `docker`, `git-tags` | file | no | no | no | no | no | no |
| `terraform` | `bitbucket-tags`, `docker`, `git-tags`, `github-tags`, `github-releases`, `helm`, `terraform-module`, `terraform-provider` | file | yes (`.terraform.lock.hcl`) | yes | no | yes | no | no |
| `terraform-version` | `github-releases` | file | no | no | no | no | no | no |
| `terragrunt` | `git-tags`, `github-tags`, `gitlab-tags`, `bitbucket-tags`, `gitea-tags`, `terraform-module` | file | yes (`.terraform.lock.hcl`) | yes | no | no | no | no |
| `terragrunt-version` | `github-releases` | file | no | no | no | no | no | no |
| `tflint-plugin` | `github-releases` | file | no | no | no | no | no | no |
| `travis` | `node-version` | file | no | no | no | no | no | no |
| `typst` | `typst` | file | no | no | no | no | no | no |
| `unity3d` | `unity3d` | file | no | no | no | no | no | no |
| `velaci` | `docker` | file | no | no | no | no | no | no |
| `vendir` | `helm`, `docker` | file | yes (`vendir.lock.yml`) | yes | no | no | no | no |
| `woodpecker` | `docker` | file | no | no | no | no | no | no |
| `xcodegen` | `git-tags`, `github-tags`, `gitlab-tags` | file | no | no | no | no | no | no |
| `regex` (custom) | `*` | file | no | no | no | no | no | no |
| `jsonata` (custom) | `*` | file | no | no | no | no | no | no |

Notes for Table B.3-2:

- `mise`: Computed: union of the `backendDatasources` lists, the asdf list and `remoteReferenceDatasources` in `lib/modules/manager/mise/index.ts`.
- `renovate-config`: Computed: `github-tags`, `gitlab-tags`, `gitea-tags` and the datasource of each tool in `allToolConfig` (`lib/util/exec/containerbase.ts`).
- `bazel`: The column shows `supportedDatasources` of `lib/modules/manager/bazel/index.ts`. The rule files also set other datasources. `rules/maven.ts` sets `maven` for `maven_install`. `rules/http.ts` sets `gitlab-tags` and `gitlab-releases` for `gitlab.com` archive URLs.
- The extract phase calls `extractAllPackageFiles` if the manager exports it. Else it calls `extractPackageFile` for each file. See Section 4.5.

Summary counts for the 120 registered managers:

| Property | Count |
| --- | --- |
| `supportsLockFileMaintenance = true` | 30 |
| Exports `updateArtifacts` | 44 |
| Exports `extractAllPackageFiles` | 13 |
| Exports `updateDependency` | 11 |
| Exports `updateLockedDependency` | 9 |
| Exports `bumpPackageVersion` | 10 |
| Exports `getRangeStrategy` | 14 |
| Default `managerFilePatterns` is `[]` | 11 |
| `enabled: false` in `defaultConfig` | 4 |
| No `categories` export | 12 |

Sources: renovate/lib/modules/manager/api.ts, renovate/lib/modules/manager/*/index.ts, renovate/lib/modules/manager/custom/regex/index.ts:L19, renovate/lib/modules/manager/custom/jsonata/index.ts:L12, renovate/lib/workers/repository/extract/manager-files.ts:L61

## B.4 Datasources

The clone registers 85 datasources in `lib/modules/datasource/api.ts`. The values come from the class of each datasource and its parent classes.

These rules apply to the table:

- "Default registry URLs" is the return value of `getDefaultRegistryUrls()`. "-" means that the class does not override it. The base class returns `undefined`.
- "Strategy" is `registryStrategy`. The base class default is `first`.
- "Timestamp" is `releaseTimestampSupport`. "Source URL" is `sourceUrlSupport`.
- "Digest" is `yes` if the class or a parent class has a `getDigest()` method. The lookup uses `'getDigest' in datasource` for this test.
- "Custom registry" is the return value of `supportsCustomRegistry()`. The base class returns `true`.
- "Default versioning" is `defaultVersioning`. If the class does not set it, Renovate uses `semver-coerced`. The table shows this case as `semver-coerced` (fallback).
- "Cache" is `caching`. If it is `yes`, the datasource index caches the result.

| Datasource `id` | Default registry URLs | Strategy | Timestamp | Source URL | Digest | Custom registry | Default versioning | Cache |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `apk` | `https://dl-cdn.alpinelinux.org/alpine?branch=latest-stable&components=main&arch=x86_64` | `merge` | yes | `none` | no | yes | `apk` | no |
| `artifactory` | - | `merge` | yes | `none` | no | yes | `semver-coerced` (fallback) | no |
| `aws-eks-addon` | - | `first` | no | `none` | no | yes | `aws-eks-addon` | no |
| `aws-machine-image` | - | `first` | yes | `none` | yes | yes | `aws-machine-image` | no |
| `aws-rds` | - | `first` | no | `none` | no | yes | `semver-coerced` (fallback) | no |
| `azure-bicep-resource` | - | `first` | no | `none` | no | yes | `azure-rest-api` | no |
| `azure-pipelines-tasks` | - | `first` | no | `none` | no | no | `loose` | no |
| `azure-tags` | - | `first` | no | `none` | no | yes | `semver-coerced` (fallback) | no |
| `bazel` | `https://raw.githubusercontent.com/bazelbuild/bazel-central-registry/main` | `hunt` | no | `none` | no | yes | `bazel-module` | no |
| `bitbucket-server-tags` | - | `first` | no | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `bitbucket-tags` | `https://bitbucket.org` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `bitrise` | `https://github.com/bitrise-io/bitrise-steplib.git` | `first` | yes | `release` | no | yes | `semver-coerced` (fallback) | no |
| `buildpacks-registry` | `https://registry.buildpacks.io` | `first` | yes | `release` | no | no | `semver-coerced` (fallback) | no |
| `cdnjs` | `https://api.cdnjs.com/` | `first` | no | `package` | yes | no | `semver-coerced` (fallback) | no |
| `clojure` | `https://clojars.org/repo`<br>`https://repo.maven.apache.org/maven2` | `merge` | yes | `package` | no | yes | `maven` | yes |
| `conan` | `https://center2.conan.io/` | `merge` | no | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `conda` | `https://api.anaconda.org/package/` | `hunt` | yes | `package` | no | yes | `semver-coerced` (fallback) | no |
| `cpan` | `https://fastapi.metacpan.org/` | `first` | yes | `none` | no | no | `perl` | no |
| `crate` | `sparse+https://index.crates.io/` | `first` | yes | `package` | no | yes | `cargo` | no |
| `custom` | - | `first` | no | `none` | yes | yes | `semver-coerced` (fallback) | no |
| `dart` | `https://pub.dartlang.org/` | `first` | yes | `package` | no | yes | `npm` | no |
| `dart-version` | `https://storage.googleapis.com` | `first` | no | `package` | no | no | `semver-coerced` (fallback) | yes |
| `deb` | `https://deb.debian.org/debian?suite=stable&components=main,contrib,non-free&binaryArch=amd64` | `merge` | no | `none` | no | yes | `deb` | no |
| `deno` | `https://apiland.deno.dev` | `first` | yes | `release` | no | yes | `semver` | no |
| `devbox` | `https://www.nixsearch.com/v2/` | `first` | yes | `none` | no | yes | `devbox` | no |
| `docker` | `https://index.docker.io` | `first` | yes | `package` | yes | yes | `docker` | no |
| `dotnet-version` | `https://dotnetcli.blob.core.windows.net/dotnet/release-metadata/releases-index.json` | `first` | yes | `package` | no | no | `semver-coerced` (fallback) | no |
| `elm-package` | `https://package.elm-lang.org` | `first` | yes | `package` | no | no | `elm` | no |
| `endoflife-date` | `https://endoflife.date/api` | `first` | yes | `none` | no | yes | `loose` | no |
| `flutter-version` | `https://storage.googleapis.com` | `first` | yes | `package` | no | no | `semver` | yes |
| `forgejo-releases` | `https://code.forgejo.org` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `forgejo-tags` | `https://code.forgejo.org` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `galaxy` | `https://galaxy.ansible.com/` | `first` | yes | `package` | no | no | `pep440` | no |
| `galaxy-collection` | `https://galaxy.ansible.com/api/` | `hunt` | yes | `release` | no | yes | `pep440` | no |
| `git-refs` | - | `first` | no | `package` | yes | no | `semver-coerced` (fallback) | no |
| `git-tags` | - | `first` | no | `package` | yes | no | `semver-coerced` (fallback) | no |
| `gitea-releases` | `https://gitea.com` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `gitea-tags` | `https://gitea.com` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `github-digest` | `https://github.com` | `hunt` | yes | `package` | yes | yes | `exact` | no |
| `github-release-attachments` | `https://github.com` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `github-releases` | `https://github.com` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `github-runners` | - | `first` | yes | `package` | no | yes | `docker` | no |
| `github-tags` | `https://github.com` | `hunt` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `gitlab-packages` | `https://gitlab.com` | `first` | yes | `none` | no | yes | `semver-coerced` (fallback) | no |
| `gitlab-releases` | `https://gitlab.com` | `first` | yes | `package` | no | yes | `semver-coerced` (fallback) | no |
| `gitlab-tags` | `https://gitlab.com` | `first` | yes | `package` | yes | yes | `semver-coerced` (fallback) | no |
| `glasskube-packages` | `https://packages.dl.glasskube.dev/packages` | `first` | no | `none` | no | yes | `glasskube` | no |
| `go` | - | `first` | yes | `package` | yes | no | `semver` | no |
| `golang-version` | `https://raw.githubusercontent.com/golang/website` | `first` | yes | `package` | no | yes | `semver` | no |
| `gradle-version` | `https://services.gradle.org/versions/all` | `merge` | yes | `package` | no | yes | `gradle` | no |
| `hackage` | `https://hackage.haskell.org/` | `first` | no | `none` | no | no | `pvp` | no |
| `helm` | `https://charts.helm.sh/stable` | `first` | yes | `package` | no | yes | `helm` | no |
| `hermit` | `https://github.com/cashapp/hermit-packages` | `first` | no | `release` | no | yes | `hermit` | no |
| `hex` | `https://hex.pm` | `first` | yes | `package` | no | yes | `hex` | no |
| `hexpm-bob` | `https://builds.hex.pm` | `first` | yes | `package` | no | yes | `semver` | no |
| `java-version` | `https://mise-java.jdx.dev/` if `packageName` contains `oracle-graalvm`, else `https://api.adoptium.net/` | `first` | no | `none` | no | only if `packageName` contains `oracle-graalvm` | `semver-coerced` (fallback) | no |
| `jenkins-plugins` | `https://updates.jenkins.io` | `hunt` | yes | `package` | no | yes | `semver-coerced` (fallback) | no |
| `jsr` | `https://jsr.io/` | `first` | yes | `none` | no | no | `semver` | no |
| `julia` | `General` | `hunt` | yes | `package` | no | yes | `julia` | no |
| `julia-general-metadata` | `https://juliaregistries.github.io/GeneralMetadata.jl/` | `first` | yes | `package` | no | no | `julia` | no |
| `kubernetes-api` | - | `first` | no | `none` | no | yes | `kubernetes-api` | no |
| `maven` | `https://repo.maven.apache.org/maven2` | `merge` | yes | `package` | no | yes | `maven` | yes |
| `nextcloud` | - | `first` | no | `none` | no | yes | `semver` | no |
| `node-version` | `https://nodejs.org/dist` | `first` | yes | `package` | no | yes | `node` | no |
| `npm` | `https://registry.npmjs.org` | `first` | yes | `release` | no | yes | `npm` | no |
| `nuget` | `https://api.nuget.org/v3/index.json` | `merge` | yes | `package` | no | yes | `nuget` | no |
| `orb` | `https://circleci.com/` | `hunt` | yes | `none` | no | yes | `semver-coerced` (fallback) | no |
| `packagist` | `https://repo.packagist.org` | `hunt` | yes | `package` | no | yes | `composer` | no |
| `pod` | `https://cdn.cocoapods.org` | `hunt` | no | `none` | no | yes | `semver-coerced` (fallback) | no |
| `puppet-forge` | `https://forgeapi.puppet.com` | `first` | yes | `none` | no | yes | `semver-coerced` (fallback) | no |
| `pypi` | environment variable `PIP_INDEX_URL`, else `https://pypi.org/pypi/` | `merge` | yes | `release` | no | yes | `pep440` | yes |
| `python-version` | `https://www.python.org/api/v2/downloads/release` | `first` | no | `none` | no | no | `python` | no |
| `repology` | `https://repology.org/` | `hunt` | no | `none` | no | yes | `semver-coerced` (fallback) | no |
| `rpm` | - | `merge` | no | `none` | no | yes | `semver-coerced` (fallback) | no |
| `ruby-version` | `https://www.ruby-lang.org/` | `first` | yes | `package` | no | no | `ruby` | no |
| `rubygems` | `https://rubygems.org` | `hunt` | yes | `release` | no | yes | `ruby` | no |
| `rust-version` | `https://static.rust-lang.org` | `first` | yes | `package` | no | no | `rust-release-channel` | no |
| `sbt-package` | `https://repo.maven.apache.org/maven2` | `hunt` | yes | `package` | no | yes | `ivy` | yes |
| `sbt-plugin` | `https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases`<br>`https://repo.maven.apache.org/maven2` | `merge` | no | `package` | no | yes | `ivy` | no |
| `swift-package-registry` | (empty) | `hunt` | no | `none` | no | yes | `swift` | no |
| `terraform-module` | `https://registry.terraform.io` | `first` | yes | `package` | no | yes | `hashicorp` | no |
| `terraform-provider` | `https://registry.terraform.io`<br>`https://releases.hashicorp.com` | `hunt` | yes | `package` | no | yes | `hashicorp` | no |
| `typst` | `https://packages.typst.org/preview/index.json` | `first` | no | `none` | no | no | `semver-coerced` | no |
| `unity3d` | `https://services.api.unity.com/unity/editor/release/v1/releases?stream=LTS` | `merge` | yes | `none` | no | yes | `unity3d` | no |
| `unity3d-packages` | `https://packages.unity.com` | `first` | no | `none` | no | yes | `unity3d-packages` | no |

Notes for Table B.4:

- `pypi`: the class reads `PIP_INDEX_URL` one time, when the class loads (`static readonly defaultURL`).
- `unity3d`: the default is the `lts` entry of `Unity3dDatasource.streams`.
- `java-version`: both functions depend on `packageName`.
- `custom`: the registry URL comes from `customDatasources.<name>.defaultRegistryUrlTemplate`. See Section 4.8.
- `swift-package-registry` returns an empty list.

Summary counts for the 85 datasources:

| Property | Count |
| --- | --- |
| `registryStrategy` `first` / `hunt` / `merge` | 58 / 15 / 12 |
| `releaseTimestampSupport = true` | 57 |
| `sourceUrlSupport` `package` / `release` / `none` | 46 / 8 / 31 |
| Digest support (`getDigest`) | 19 |
| `supportsCustomRegistry()` returns `false` | 19 |
| `caching = true` | 6 |
| `postprocessRelease()` present | 4 (`clojure`, `crate`, `maven`, `sbt-package`) |

Sources: renovate/lib/modules/datasource/api.ts, renovate/lib/modules/datasource/datasource.ts:L59-L79, renovate/lib/modules/datasource/common.ts:L48, renovate/lib/modules/datasource/index.ts:L610, renovate/lib/modules/datasource/*/index.ts

## B.5 Versioning schemes

The clone registers 58 versioning schemes in `lib/modules/versioning/api.ts`.

These rules apply to the table:

- "Ranges" is `supportsRanges`. "Range strategies" is `supportedRangeStrategies`. "-" means that the module does not export the value.
- "Configurable" is `yes` if `api` is a `VersioningApiConstructor`. You select such a scheme with `<id>:<config>`, for example `regex:<pattern>`.

| Versioning `id` | Display name | Ranges | Range strategies | Configurable |
| --- | --- | --- | --- | --- |
| `apk` | Alpine Package Keeper (APK) | yes | `bump`, `pin`, `replace` | no |
| `aws-eks-addon` | aws-eks-addon | no | - | no |
| `aws-machine-image` | aws-machine-image | no | - | no |
| `azure-rest-api` | azure-rest-api | no | - | no |
| `bazel-module` | Bazel Module | no | - | no |
| `cargo` | Cargo | yes | `bump`, `replace` | no |
| `composer` | Composer | yes | `bump`, `widen`, `replace`, `update-lockfile` | no |
| `conan` | conan | yes | `auto`, `bump`, `widen`, `replace` | no |
| `conda` | conda | yes | `bump`, `widen`, `replace` | no |
| `deb` | Deb version | no | - | no |
| `debian` | Debian | yes | `replace` | no |
| `deno` | deno | yes | `bump`, `pin`, `replace` | no |
| `devbox` | devbox | no | - | no |
| `docker` | Docker | no | - | no |
| `elm` | Elm | yes | `bump`, `widen`, `replace` | no |
| `exact` | Exact | no | - | no |
| `git` | git | no | - | no |
| `github-actions` | GitHub Actions | yes | `pin`, `replace` | no |
| `glasskube` | glasskube | no | - | no |
| `go-mod-directive` | Go Modules Directive | yes | `bump`, `replace` | no |
| `gomod` | Go Modules | no | - | no |
| `gradle` | Gradle | yes | `bump` | no |
| `hashicorp` | Hashicorp | yes | `bump`, `widen`, `replace` | no |
| `helm` | helm | yes | `bump`, `widen`, `replace`, `widen` (the code lists `widen` two times) | no |
| `hermit` | Hermit | no | - | yes |
| `hex` | Hex | yes | `bump`, `widen`, `replace`, `update-lockfile` | no |
| `ivy` | Ivy | yes | `bump`, `widen`, `replace` | no |
| `julia` | Julia | yes | `bump`, `pin`, `replace`, `widen` | no |
| `kubernetes-api` | Kubernetes API | no | - | no |
| `lambda-node` | Lambda Node.js Runtime | no | - | no |
| `loose` | Loose | no | - | no |
| `maven` | Maven | yes | `bump`, `widen`, `pin`, `replace` | no |
| `nixpkgs` | Nixpkgs | no | - | yes |
| `node` | Node.js | no | - | no |
| `npm` | npm | yes | `bump`, `widen`, `replace` | no |
| `nuget` | NuGet | yes | `bump` | no |
| `paket` | Paket | yes | `bump`, `widen`, `replace`, `update-lockfile` | no |
| `pep440` | PEP440 | yes | `bump`, `widen`, `replace` | no |
| `perl` | Perl | no | - | no |
| `poetry` | Poetry | yes | `bump`, `widen`, `replace` | no |
| `pvp` | Package Versioning Policy (Haskell) | yes | `widen` | no |
| `python` | Python | no | - | no |
| `redhat` | Red Hat | no | - | no |
| `regex` | Regular Expression | no | - | yes |
| `rez` | rez | yes | `bump`, `widen`, `replace` | no |
| `rpm` | RPM version | no | - | no |
| `ruby` | Ruby | yes | `bump`, `widen`, `replace` | no |
| `rust-release-channel` | Rust Release Channel | yes | `pin`, `replace` | no |
| `same-major` | Same Major Versioning | no | - | no |
| `semver` | Semantic | no | - | no |
| `semver-coerced` | Coerced Semantic Versioning | no | - | no |
| `semver-extended` | Semver Extended | yes | `bump`, `pin`, `replace`, `widen` | no |
| `semver-partial` | Partial Semantic Versioning | yes | `pin`, `replace` | no |
| `swift` | Swift | yes | `bump`, `widen`, `replace` | no |
| `ubuntu` | Ubuntu | no | - | no |
| `unity3d` | Unity3D | no | - | no |
| `unity3d-packages` | Unity3D Packages | no | - | no |
| `vcpkg` | vcpkg | no | - | no |

Summary: 29 schemes set `supportsRanges = true`. 3 schemes are configurable: `hermit`, `nixpkgs`, `regex`.

Sources: renovate/lib/modules/versioning/api.ts, renovate/lib/modules/versioning/*/index.ts, renovate/lib/modules/versioning/schema.ts:L11

## B.6 Containerbase tools with dynamic install

`allToolConfig` in `lib/util/exec/containerbase.ts` has 48 tools. Renovate can install these tools at run time with `binarySource=install`. Renovate looks up the version of each tool with the datasource in the table.

| Tool | Datasource | Package name | Versioning | `extractVersion` |
| --- | --- | --- | --- | --- |
| `apm` | `github-releases` | `microsoft/apm` | `semver` | `^v(?<version>.*)$` |
| `bazelisk` | `github-releases` | `bazelbuild/bazelisk` | `semver` | - |
| `bun` | `github-releases` | `oven-sh/bun` | `npm` | `^bun-v(?<version>.*)$` |
| `bundler` | `rubygems` | `bundler` | `ruby` | - |
| `cocoapods` | `rubygems` | `cocoapods` | `ruby` | - |
| `composer` | `github-releases` | `containerbase/composer-prebuild` | `composer` | - |
| `conan` | `pypi` | `conan` | `pep440` | - |
| `copier` | `pypi` | `copier` | `pep440` | - |
| `corepack` | `npm` | `corepack` | `npm` | - |
| `deno` | `github-releases` | `denoland/deno` | `deno` | - |
| `devbox` | `github-releases` | `jetify-com/devbox` | `semver` | - |
| `dotnet` | `dotnet-version` | `dotnet-sdk` | `semver` | - |
| `erlang` | `github-releases` | `containerbase/erlang-prebuild` | `semver-extended` | - |
| `elixir` | `github-releases` | `elixir-lang/elixir` | `semver-extended` | - |
| `flux` | `github-releases` | `fluxcd/flux2` | `semver` | - |
| `gh` | `github-releases` | `cli/cli` | `semver` | - |
| `gleam` | `github-releases` | `gleam-lang/gleam` | `semver` | - |
| `golang` | `github-releases` | `containerbase/golang-prebuild` | `npm` | - |
| `gradle` | `gradle-version` | `gradle` | `gradle` | - |
| `hashin` | `pypi` | `hashin` | `pep440` | - |
| `helm` | `github-releases` | `helm/helm` | `semver` | - |
| `helmfile` | `github-releases` | `helmfile/helmfile` | `semver` | - |
| `java` | `java-version` | `java?system=true` | `npm` | - |
| `jb` | `github-releases` | `containerbase/jb-prebuild` | `semver-extended` | - |
| `kustomize` | `github-releases` | `kubernetes-sigs/kustomize` | `semver` | `^kustomize/v(?<version>.*)$` |
| `maven` | `github-releases` | `containerbase/maven-prebuild` | `maven` | - |
| `mise` | `github-releases` | `jdx/mise` | `npm` | - |
| `nix` | `github-releases` | `containerbase/nix-prebuild` | `semver` | - |
| `node` | `github-releases` | `containerbase/node-prebuild` | `node` | - |
| `npm` | `npm` | `npm` | `npm` | - |
| `paket` | `nuget` | `paket` | `paket` | - |
| `pdm` | `github-releases` | `pdm-project/pdm` | `semver` | - |
| `php` | `github-releases` | `containerbase/php-prebuild` | `composer` | - |
| `pip-tools` | `pypi` | `pip-tools` | `pep440` | - |
| `pipenv` | `pypi` | `pipenv` | `pep440` | - |
| `pnpm` | `npm` | `pnpm` | `npm` | - |
| `pixi` | `github-releases` | `prefix-dev/pixi` | `conda` | `^v(?<version>.*)$` |
| `poetry` | `pypi` | `poetry` | `pep440` | - |
| `python` | `github-releases` | `containerbase/python-prebuild` | `python` | - |
| `renovate` | `npm` | `renovate` | `npm` | - |
| `ruby` | `github-releases` | `containerbase/ruby-prebuild` | `ruby` | - |
| `rust` | `rust-version` | `rust` | `rust-release-channel` | - |
| `uv` | `pypi` | `uv` | `pep440` | - |
| `yarn` | `npm` | `yarn` | `npm` | - |
| `yarn-slim` | `npm` | `yarn` | `npm` | - |
| `dart` | `dart-version` | `dart` | `npm` | - |
| `flutter` | `github-releases` | `containerbase/flutter-prebuild` | `npm` | - |
| `vendir` | `github-releases` | `carvel-dev/vendir` | `semver` | - |

Sources: renovate/lib/util/exec/containerbase.ts:L28-L273

---

[Contents](README.md) | Previous: [Appendix A](appendix-a-options.md) | Next: [Appendix C](appendix-c-mend-env-vars.md)
