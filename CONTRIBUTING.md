# How to contribute to plumbline

This repository holds the specification of Plumbline. It has no code yet.
[README.md](README.md) describes the project.

## Writing rules

Write all documentation in ASD-STE100 Simplified Technical English. The
style guide of the `coderpunch` organization gives the rules and the
glossary:
[docs/style/STYLE.md](https://github.com/coderpunch/h3xinfra/blob/main/docs/style/STYLE.md).
Do not copy its rules into this repository. Link to them.

Run the checker of the style guide on each file that you change. The
checker `ste_check.py` is in `docs/style/` of the `h3xinfra` repository:

```bash
python3 <h3xinfra>/docs/style/ste_check.py docs/specification/<file>.md
```

Run the structure check of this repository after each change. It must
report no problem:

```bash
python3 tools/spec_check.py
```

## Rules for the specification

- Keep the IDs stable: FR, NFR, EE, U, ADR, OD, Q and the test IDs. Other
  files and tests cite them.
- Keep the headings and their numbers stable. Other files cite
  "Section N.M".
- Give each fact a source. End each subsection with its "Sources:" line.
- Record a new decision as an ADR in
  [appendix-b-decisions.md](docs/specification/appendix-b-decisions.md).
- Use "must" for a requirement and "can" for an option.

[docs/specification/README.md](docs/specification/README.md) gives the
conventions and the ID schemes.

## Web UI modules

The TypeScript modules of the Web UI are in `web/ui`. The repository also
holds their compiled output in `internal/ui/static/js`. After a change to a
module, compile the modules and commit the output:

```bash
npm ci --ignore-scripts --prefix web/ui && npm run --prefix web/ui build
```

The CI job `ui` compiles the modules again. It fails when
`git diff --exit-code -- internal/ui/static/js` finds a difference, or when
that directory has an untracked file.

## Branches and pull requests

1. Make a branch from `main`. Name it `<topic>/<short-name>`, for example
   `docs/depot-ttl-table`.
2. Open a pull request to `main`.
3. Merge the pull request with a squash merge.

The repository has no CI and no ruleset yet.
