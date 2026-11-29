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

Generated code that derives from these files: the generators of Section 2.7
and the conformance tests of Section 7.11 read only these copies. Each
generated file keeps a source notice that names the file of
`third_party/mend/` (Section 11.10.3).

The license text of `LICENSE` at that commit:

```text
Mend Renovate is proprietary software, however the docs and examples in this repository are licensed under MIT license.

Copyright 2020 Mend Ltd

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## Renovate CLI

No entry for the server image: the server never imports, links or bundles
Renovate code (Section 11.10.3). The job image `ghcr.io/coderpunch/plumbline-job`
redistributes the AGPL-3.0 Renovate CLI without changes. It starts
`FROM ghcr.io/renovatebot/renovate`, keeps the upstream license files and the
label `org.opencontainers.image.licenses=AGPL-3.0-only`, and points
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
