#!/bin/bash
# Test of renovate.json5, the Renovate rules of the job image pin (Plumbline
# spec Section 5.3.6, ADR-007):
#   - "The Renovate rule that updates the base digest also updates the label
#     plumbline.h3x.cat/renovate-version and the tag.": Renovate itself (the
#     pinned CLI, offline, --dry-run=extract) finds every pin of the CLI
#     version in the repository: the FROM lines of images/job/Dockerfile,
#     images/job/Dockerfile.full and images/job-stub/Dockerfile, the labels of
#     both Dockerfiles, and the Dockerfile of Section 5.3.1 that DT-01 compares.
#     A FROM line or a label of a pin that Renovate does not find fails.
#   - "One image build for each Renovate version, through a normal Renovate
#     pull request": all these pins have one groupName, so one pull request
#     moves them together (job-bases.sh refuses two versions).
#   - "Renovate never automerges the job image digest.": automerge is false for
#     each pin and each update type, also below an inherited preset that
#     automerges (Renovate applies the package rules of this file last).
#   - test/kind/setup.sh takes the stub tag from the label, not from a copy of
#     the version.
# Usage: images/test/renovate_config_test.sh (needs Docker; no network after
# the pull of the pinned base image).
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
bases="$("$repo/.github/scripts/job-bases.sh" "$repo/images/job/Dockerfile" "$repo/images/job/Dockerfile.full")"
version="$(sed -n 's/^renovate=//p' <<< "$bases")"
image="$(sed -n 's/^from=//p' <<< "$bases")"

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); }
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
chmod 755 "$work"

docker image inspect "$image" > /dev/null 2>&1 || docker pull --quiet "$image" > /dev/null
# The pinned CLI as user 12021, without network, on a read-only copy of the
# repository; its own presets are built in.
cli() {
  docker run --rm --network none -v "$repo:/repo:ro" -v "$work:/work:ro" -w /repo \
    -e LOG_LEVEL=debug -e LOG_FORMAT=json "$@"
}

start "renovate.json5 is valid for the pinned CLI"
[ -f "$repo/renovate.json5" ] || fail "no renovate.json5 in the repository root"
if [ -f "$repo/renovate.json5" ] && ! out="$(cli --entrypoint renovate-config-validator "$image" --strict renovate.json5 2>&1)"; then
  fail "renovate-config-validator --strict: $out"
fi

# Each line of a repository file that pins the CLI version: the FROM line of
# the upstream image and the label plumbline.h3x.cat/renovate-version.
git -C "$repo" grep --untracked -cE \
  '^(FROM ghcr\.io/renovatebot/renovate:[0-9]|(LABEL)?[[:space:]]*plumbline\.h3x\.cat/renovate-version="[0-9])' \
  > "$work/literals.txt" || true
chmod 644 "$work/literals.txt"

start "Renovate extracts the dependencies"
if ! cli "$image" renovate --platform=local --dry-run=extract > "$work/extract.log" 2>&1; then
  fail "renovate --dry-run=extract failed: $(tail -n 5 "$work/extract.log")"
fi
chmod 644 "$work/extract.log"

# The checks of the extracted pins and of the package rules run with the
# package rule code of the pinned CLI (applyPackageRules).
start "every pin is a Renovate dependency of one group, never automerged"
cat > "$work/check.mjs" <<'EOF'
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';
import { applyPackageRules } from '/usr/local/renovate/dist/util/package-rules/index.js';
const require = createRequire('/usr/local/renovate/package.json');
const JSON5 = require('json5');
const version = process.argv[2];
const problems = [];
const repoConfig = JSON5.parse(readFileSync('/repo/renovate.json5', 'utf8'));
let extracted = null;
for (const line of readFileSync('/work/extract.log', 'utf8').split('\n')) {
  try {
    const m = JSON.parse(line);
    if (m.msg === 'Extracted dependencies') extracted = m.packageFiles;
  } catch { /* not a log line */ }
}
if (!extracted) {
  console.log('no "Extracted dependencies" line in the log');
  process.exit(1);
}
const deps = [];
for (const [manager, files] of Object.entries(extracted)) {
  for (const f of files) {
    for (const d of f.deps) {
      if (d.depName === 'ghcr.io/renovatebot/renovate') deps.push({ ...d, manager, packageFile: f.packageFile });
    }
  }
}
// The pins of Spec 5.3.6: [manager, file, label?, value, digest?]
const want = [
  ['dockerfile', 'images/job/Dockerfile', false, version, true],
  ['dockerfile', 'images/job/Dockerfile.full', false, `${version}-full`, true],
  ['dockerfile', 'images/job-stub/Dockerfile', false, version, true],
  ['regex', 'images/job/Dockerfile', true, version, false],
  ['regex', 'images/job-stub/Dockerfile', true, version, false],
  ['regex', 'docs/specification/05-execution.md', true, version, false],
  ['regex', 'docs/specification/05-execution.md', false, version, true],
];
for (const [manager, file, label, value, digest] of want) {
  const n = deps.filter((d) => d.manager === manager && d.packageFile === file &&
    (d.depType === 'label') === label && d.currentValue === value && !!d.currentDigest === digest).length;
  if (n !== 1) problems.push(`${manager} ${file}${label ? ' (label)' : ''}: ${n} dependencies with the value ${value}, want 1`);
}
// Each pin line of the repository is a dependency that Renovate updates.
for (const line of readFileSync('/work/literals.txt', 'utf8').split('\n').filter(Boolean)) {
  const i = line.lastIndexOf(':');
  const file = line.slice(0, i);
  const count = Number(line.slice(i + 1));
  const n = deps.filter((d) => d.packageFile === file).length;
  if (n !== count) problems.push(`${file}: ${count} lines pin the CLI, Renovate updates ${n}`);
}
// An inherited preset that automerges digests and all updates comes first.
const inherited = { automerge: true, packageRules: [
  { matchUpdateTypes: ['digest', 'pin', 'pinDigest', 'patch', 'minor', 'major'], automerge: true },
  { matchDatasources: ['docker'], automerge: true, groupName: 'all docker images' },
] };
const groups = new Set();
for (const d of deps) {
  for (const updateType of ['digest', 'patch', 'minor', 'major']) {
    const c = await applyPackageRules({
      ...inherited, ...repoConfig, ...d, updateType, groupSlug: undefined,
      packageRules: [...inherited.packageRules, ...(repoConfig.packageRules ?? [])],
    });
    const where = `${d.manager} ${d.packageFile}${d.depType === 'label' ? ' (label)' : ''} ${updateType}`;
    if (c.automerge !== false) problems.push(`${where}: automerge is ${c.automerge}, want false`);
    if (!c.groupName) problems.push(`${where}: no groupName`);
    groups.add(c.groupName);
    const wantPin = d.depType !== 'label';
    if (c.pinDigests !== wantPin) problems.push(`${where}: pinDigests is ${c.pinDigests}, want ${wantPin}`);
  }
}
if (groups.size !== 1) problems.push(`the pins are in ${groups.size} groups (${[...groups].join(', ')}), want 1`);
for (const p of problems) console.log(p);
process.exit(problems.length ? 1 : 0);
EOF
chmod 644 "$work/check.mjs"
if [ -f "$repo/renovate.json5" ] && ! out="$(cli --entrypoint node "$image" /work/check.mjs "$version" 2>&1)"; then
  # The package rule code logs one note about its logger; it is no problem.
  fail "$(grep -v "logger has not yet been initialized" <<< "$out")"
fi

start "test/kind/setup.sh takes the stub tag from the label"
if grep -nF "$version" "$repo/test/kind/setup.sh"; then
  fail "test/kind/setup.sh names the CLI version $version; Renovate does not update it"
fi

echo "renovate_config_test.sh: $tests tests, $failures failures"
[ "$failures" -eq 0 ]
