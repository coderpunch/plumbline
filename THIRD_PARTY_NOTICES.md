# Third-party notices

Plumbline is MIT-licensed. This file lists the parts of Plumbline that come
from other sources, and their licenses (Plumbline specification Section
2.8.6, ADR-018). This file is a design rule, not legal advice.

## mogenius/renovate-operator

Source: https://github.com/mogenius/renovate-operator, commit `b8be46c`
(`b8be46cee3bb1cc5ad100a530d66407d25d26662`). License: MIT.

Plumbline copies these parts (Section 2.8.5). Each copied file starts with
the header of Section 2.8.5.

| mogenius source | Item | Plumbline path | Milestone |
| --- | --- | --- | --- |
| `src/internal/renovate/jobDefinitions.go:L356-L450` | Hardened Pod and container security context, and the per-field merge that keeps the defaults | `internal/jobpod/securitycontext.go` | M1 |
| `src/webhook/renovateCheckbox.go:L9-L60` | Checkbox change detection through the HTML comment markers of Renovate | `internal/platform/github/checkbox.go` | M1 |
| `src/webhook/gitlab.go:L13-L40`, `src/webhook/resolver.go:L170-L225` | GitLab payload types; the choice between token and HMAC headers; Standard Webhooks check | `internal/platform/gitlab`, `internal/webhook` (not yet copied) | M7 |
| `src/internal/parser/logParser.go` | Log parser for pull request activity and problems, fallback only | `internal/ingest` (not yet copied) | M3 |

The license text of `LICENSE` at that commit:

```text
MIT License

Copyright (c) 2025 mogenius

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Mend Renovate CE/EE documentation

Source: https://github.com/mend/renovate-ce-ee, commit `e0b0aba1cf7c`
(`e0b0aba1cf7ccf4e6b8b50278025d6fe73f5a82f`). License: MIT for the docs and
examples of that repository (its file `LICENSE`). Mend Renovate itself is
proprietary software; Plumbline contains no Mend code (ADR-001).

The directory `third_party/mend/` holds unchanged copies of these files
(Section 2.8.7). `third_party/mend/SOURCE` gives the SHA-256 of each file.

| File in `third_party/mend/` | Path in the source repository |
| --- | --- |
| `openapi-enterprise.yaml` | `docs/openapi-enterprise.yaml` |
| `packages.graphql` | `docs/graphql/packages.graphql` |
| `repository-packages.graphql` | `docs/graphql/repository-packages.graphql` |
| `package-api.md` | `docs/package-api.md` |
| `events.md` | `docs/events.md` |
| `LICENSE` | `LICENSE` |

The contract file `api/plumbline-v1.yaml` (version 1.3.0) holds copies of
two schemas of `openapi-enterprise.yaml`: `PostRunRepositoryInfo` and
`PostRunPullRequestSummary`. Each copy carries the member `x-source`, which
names the file and the schema (M3 Q-51; MIT license above).

Generated code that derives from these files: the generators of Section 2.7
and the conformance tests of Section 7.11 read only these copies. Each
generated file keeps a source notice that names the file of
`third_party/mend/` (Section 11.10.3). The generated files are
`internal/pkgapi/packagesgql/exec.go` (from `packages.graphql`) and
`internal/pkgapi/repositorygql/exec.go` (from `repository-packages.graphql`).
gqlgen copies the SDL text into each of them. The tool `tools/gqlnotice`
writes the notice block first in each file, in the same `go generate` step
as gqlgen (M5 Q-2).

The license text of `LICENSE` at that commit:

```text
Mend Renovate is proprietary software, however the docs and examples in this repository are licensed under MIT license.

Copyright 2020 Mend Ltd

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## Renovate CLI

Source: https://github.com/renovatebot/renovate, version 45.3.2, the image
`ghcr.io/renovatebot/renovate:45.3.2@sha256:d0358088501c7665688673c8932474b02517941703a16e970e8b4fcf235299cb`
(the base image of `images/job/Dockerfile`). License: AGPL-3.0-only (the
file `/usr/local/renovate/license` of the image, also
https://github.com/renovatebot/renovate/blob/45.3.2/license, and `"license"`
of its `package.json`).

The server never imports or links Renovate code (Section 11.10.3). It embeds
three files of generated Renovate data, used as data (ADR-018, Section 9.5,
Section 6.10):

| Plumbline path | Content | Made from |
| --- | --- | --- |
| `internal/config/renovate/global-schema-extract.json` | A minimal derived extract of `renovate-global-schema.json`: for each top-level option its JSON types, its enum and the root flag of `force`. No descriptions, defaults or nested definitions. The structure check of Section 9.5 reads it. | `/usr/local/renovate/renovate-global-schema.json` of the image above, which Renovate generates (`renovate/tools/generate-schema.ts`). The generator `tools/renovate-schema` makes the extract; the CI job `images` makes it again from the pinned image and fails on a difference. The member `notice` of the file names its source and license. |
| `internal/config/renovate/cli-names-extract.json` | Two name lists of the CLI: the datasource names (the keys of the datasource map) and the `RENOVATE_X_*` names that the env parser converts to configuration options. The datasource label of Section 10.4.1 and the refused names of Section 9.2 read it. | `/usr/local/renovate/dist/modules/datasource/api.js` and `/usr/local/renovate/dist/workers/global/config/parse/env.js` of the image above (`renovate/lib/modules/datasource/api.ts`, `renovate/lib/workers/global/config/parse/env.ts`). The same generator and CI job make it. The member `notice` of the file names its source and license. |
| `internal/depot/kvadmin/namespaces-extract.json` | The two namespace lists of the package cache of the CLI: `packageCacheNamespaces` and `cacheTtlOverrideNamespaces`. The key count `plumbline depot kv-keys` of Section 6.10 step 9 reads it. | `/usr/local/renovate/dist/util/cache/package/namespaces.js` of the image above (`renovate/lib/util/cache/package/namespaces.ts`). The same generator and CI job make it. The member `notice` of the file names its source and license. |

The test fixtures of `internal/conformance/cli/testdata/45.3.2/` (CT-07) also
come from that image: `options.json` (the name, type, allowed values and
parents of each option, dumped by `dump-options.mjs`) and the recorded
reports and logs of two dry runs. They are test data only; no image contains
them. `SOURCE` in that directory names the image and the SHA-256 of each
file.

The job image `ghcr.io/coderpunch/plumbline-job` redistributes the AGPL-3.0
Renovate CLI without changes. It starts `FROM ghcr.io/renovatebot/renovate`,
keeps the upstream license files and the label
`org.opencontainers.image.licenses=AGPL-3.0-only`, and points
`org.opencontainers.image.source` to the upstream source
(https://github.com/renovatebot/renovate).

## Owner prototype

No entry. The owner holds the copyright of the prototype
`h3xcat/renovate-orchestrator` (OD-1).

## Go dependencies

The license texts of the modules in `go.mod` come from a tool in CI: the job
`licenses` of `.github/workflows/ci.yml` runs `go-licenses report` and
`go-licenses save` (github.com/google/go-licenses/v2 v2.0.1) over
`./cmd/...` and `./internal/...`, and keeps the texts as the workflow
artifact `third-party-licenses`. A release attaches that artifact.

Modules that milestone M3 adds (Section 3.5.6, Section 7.6; M3 Q-58, Q-72).
The CI job above keeps their license texts:

| Module | Version | License | Used by |
| --- | --- | --- | --- |
| `github.com/minio/minio-go/v7` | v7.4.1 | Apache-2.0 | `internal/logstore` (the `s3` log store of the api role) |
| `github.com/andybalholm/brotli` | v1.3.0 | MIT | `internal/ingest` (the Brotli payload of the repository cache) |

The new indirect modules of `minio-go` (`klauspost/crc32`, `klauspost/cpuid/v2`,
`minio/crc64nvme`, `minio/md5-simd`, `rs/xid`, `tinylib/msgp`, `philhofer/fwd`,
`zeebo/xxh3`, `dustin/go-humanize`, `golang.org/x/crypto`, `gopkg.in/ini.v1`)
are in the same report.

Modules that milestone M4 adds (Section 8.5, ADR-002; M4 Q-7, Q-8). The CI
job above keeps their license texts:

| Module | Version | License | Used by |
| --- | --- | --- | --- |
| `github.com/coreos/go-oidc/v3` | v3.21.0 | Apache-2.0 | `internal/uiauth` (OIDC discovery and ID token checks of the sign-in modes `oidc` and `gateway`) |
| `github.com/go-jose/go-jose/v4` | v4.1.9 | Apache-2.0 (the subpackage `json`: BSD-3-Clause) | `internal/uiauth` (the JWKS key set of the gateway mode; also a module of `go-oidc`) |
| `golang.org/x/oauth2` | v0.37.0 | BSD-3-Clause | `internal/uiauth` (code exchange and PKCE of the sign-in modes `oidc` and `github`) |

Modules that milestone M5 adds (Section 2.7, Section 7.7, Section 7.9,
Section 4.11; ADR-002; M5 Q-1, Q-3, Q-5, Q-48). The CI job above keeps the
license texts of the modules that the binary links:

| Module | Version | License | Used by |
| --- | --- | --- | --- |
| `github.com/99designs/gqlgen` | v0.17.98 | MIT | `internal/pkgapi` (the GraphQL executor and the complexity limit of the Package API) |
| `github.com/vektah/gqlparser/v2` | v2.5.64 | MIT | `internal/pkgapi` (the depth check), `internal/conformance` (the schema comparison of CT-04 and CT-06); also a module of `gqlgen` |
| `github.com/agnivade/levenshtein` | v1.2.2 | MIT | A module of `gqlparser` (the "did you mean" hints of the validator) |
| `github.com/go-viper/mapstructure/v2` | v2.5.0 | MIT | A module of `gqlgen` (the package `graphql/handler/extension`, which `internal/pkgapi` uses for the complexity limit and the introspection switch) |
| `github.com/sosodev/duration` | v1.4.0 | MIT | A module of `gqlgen` (its `Duration` scalar in the package `graphql`) |
| `github.com/twmb/franz-go` | v1.22.4 | BSD-3-Clause | `internal/events` (the `kafka` sink) |
| `github.com/twmb/franz-go/pkg/kmsg` | v1.15.2 | BSD-3-Clause | A module of `franz-go` (the Kafka protocol messages) |
| `github.com/pierrec/lz4/v4` | v4.1.34 | BSD-3-Clause | A module of `franz-go` (the `lz4` compression codec) |
| `github.com/pandatix/go-cvss` | v0.6.4 | MIT | `internal/remediate` (the CVSS 3.0, 3.1 and 4.0 base severity of Section 4.11.5) |
| `github.com/youmark/pkcs8` | v0.0.0-20240726163527-a2c0da244d78 | MIT | `internal/events` (an encrypted PKCS#8 key of the `kafka` sink with `ssl.key.password`, M5 Q-48); the module has no release tag, so the pin is the pseudo-version of its newest commit |

The generator of `gqlgen` (`go tool gqlgen`, a `tool` directive of
`go.mod`) and its own modules (`urfave/cli/v3`, `goccy/go-yaml`,
`golang.org/x/tools`, `golang.org/x/mod`) are build tools. They make the
committed generated code and are not in the binary. The module
`hashicorp/golang-lru/v2` is in `go.sum` only: a test of `gqlgen` reaches
it, and the binary does not link it.
