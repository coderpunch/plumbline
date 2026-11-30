#!/bin/bash
# Script test of the release guard (Plumbline spec Section 5.3.6, Section 13.1.2,
# ADR-035; test DT-01): .github/scripts/publish-image.sh must refuse to push an
# image with the label plumbline.h3x.cat/stub, and must push an image without it.
# It builds the real stub job image and the real job image as OCI layouts with
# docker buildx, as the release workflow does, and publishes them to a local
# registry (registry:2.8.3, no network to the internet needed after the pulls).
#
# Usage: images/test/release_test.sh
# Needs docker with buildx, a builder that can export OCI layouts (the
# containerd image store, or a docker-container builder in BUILDX_BUILDER), Go
# (for tools/imagecheck) and crane on PATH or the Go module proxy to install it.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
readonly REGISTRY_IMAGE=docker.io/library/registry:2.8.3@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373
readonly CRANE_MODULE=github.com/google/go-containerregistry/cmd/crane@v0.22.1

work="$(mktemp -d)"
registry=""
cleanup() {
  [ -n "$registry" ] && docker rm -f "$registry" > /dev/null 2>&1
  rm -rf "$work"
}
trap cleanup EXIT

failures=0
tests=0
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

# Tools: imagecheck from this tree, crane pinned (checksum-verified by the Go
# module proxy and sum.golang.org).
mkdir -p "$work/bin"
(cd "$repo" && go build -o "$work/bin/imagecheck" ./tools/imagecheck)
if ! command -v crane > /dev/null; then
  GOBIN="$work/bin" go install "$CRANE_MODULE"
fi
export PATH="$work/bin:$PATH"

registry="plumbline-release-test-$$"
docker run -d --rm --name "$registry" -p 127.0.0.1::5000 "$REGISTRY_IMAGE" > /dev/null
port="$(docker port "$registry" 5000/tcp | head -n1 | sed 's/.*://')"
readonly REG="localhost:$port"
for _ in $(seq 1 50); do
  crane catalog "$REG" > /dev/null 2>&1 && break
  sleep 0.2
done

version="$(sed -n 's|^FROM ghcr.io/renovatebot/renovate:\([0-9.]*\)@sha256:[0-9a-f]\{64\}$|\1|p' "$repo/images/job/Dockerfile")"
[ -n "$version" ] || { echo "release_test.sh: no pinned FROM line in images/job/Dockerfile"; exit 1; }

build() { # $1 layout dir, rest: docker buildx build arguments
  local dest="$1"; shift
  docker buildx build --quiet --provenance=false --sbom=false \
    --output "type=oci,dest=$dest,tar=false" "$@" > /dev/null
}
catalog() { crane catalog "$REG" 2>/dev/null | sort | tr '\n' ' '; }
publish() { # $1 layout, $2 ref, rest: imagecheck flags; sets out, err, rc
  rc=0
  out="$("$repo/.github/scripts/publish-image.sh" "$@" 2> "$work/stderr")" || rc=$?
  err="$(cat "$work/stderr")"
}

job_flags=(-platforms linux/amd64
  -label "plumbline.h3x.cat/renovate-version=$version"
  -label "org.opencontainers.image.version=$version"
  -label plumbline.h3x.cat/job-protocol=1
  -label org.opencontainers.image.licenses=AGPL-3.0-only)

# 1. The real stub job image (images/job-stub/Dockerfile) is refused, nothing reaches the registry.
start "stub job image refused"
build "$work/stub" --platform linux/amd64 -f "$repo/images/job-stub/Dockerfile" "$repo/images"
publish "$work/stub" "$REG/coderpunch/plumbline-job:$version" "${job_flags[@]}" -label plumbline.h3x.cat/release=0.0.0
[ "$rc" -eq 1 ] || fail "exit $rc, want 1"
[ -z "$out" ] || fail "stdout is $out"
[[ "$err" == *'has the label plumbline.h3x.cat/stub="true"'* ]] || fail "stderr has no stub refusal: $err"
[[ "$err" == *"nothing is pushed"* ]] || fail "stderr: $err"
[ -z "$(catalog)" ] || fail "the registry has repositories: $(catalog)"

# 2. The stub label in one platform of a multi-platform index is refused.
start "stub label in a multi-platform index refused"
mkdir -p "$work/ctx"
printf 'FROM scratch\nLABEL org.opencontainers.image.version="9.9.9"\n' > "$work/ctx/Dockerfile.ok"
printf 'FROM scratch\nLABEL org.opencontainers.image.version="9.9.9" plumbline.h3x.cat/stub="true"\n' > "$work/ctx/Dockerfile.stub"
build "$work/multi-stub" --platform linux/amd64,linux/arm64 -f "$work/ctx/Dockerfile.stub" "$work/ctx"
publish "$work/multi-stub" "$REG/coderpunch/plumbline:9.9.9" -platforms linux/amd64,linux/arm64
[ "$rc" -eq 1 ] || fail "exit $rc, want 1"
[[ "$err" == *"plumbline.h3x.cat/stub"* ]] || fail "stderr has no stub refusal: $err"
[ -z "$(catalog)" ] || fail "the registry has repositories: $(catalog)"

# 3. A wrong platform set is refused before the push.
start "missing platform refused"
build "$work/multi-ok" --platform linux/amd64,linux/arm64 -f "$work/ctx/Dockerfile.ok" "$work/ctx"
publish "$work/multi-ok" "$REG/coderpunch/plumbline:9.9.9" -platforms linux/amd64,linux/arm64,linux/riscv64
[ "$rc" -eq 1 ] || fail "exit $rc, want 1"
[ -z "$(catalog)" ] || fail "the registry has repositories: $(catalog)"

# 4. A multi-platform image without the stub label is pushed; the pushed digest is the checked one.
start "multi-platform image pushed"
publish "$work/multi-ok" "$REG/coderpunch/plumbline:9.9.9" -platforms linux/amd64,linux/arm64 \
  -label org.opencontainers.image.version=9.9.9
[ "$rc" -eq 0 ] || fail "exit $rc: $err"
want="$(imagecheck -layout "$work/multi-ok")"
[ "$out" = "$REG/coderpunch/plumbline@$want" ] || fail "stdout $out, want $REG/coderpunch/plumbline@$want"
[ "$(crane digest "$REG/coderpunch/plumbline:9.9.9" 2>/dev/null)" = "$want" ] || fail "the registry digest is not $want"

# 5. The real job image (images/job/Dockerfile) is pushed with its labels.
start "real job image pushed"
build "$work/job" --platform linux/amd64 --build-arg PLUMBLINE_RELEASE=9.9.9 -f "$repo/images/job/Dockerfile" "$repo/images"
publish "$work/job" "$REG/coderpunch/plumbline-job:$version" "${job_flags[@]}" -label plumbline.h3x.cat/release=9.9.9
[ "$rc" -eq 0 ] || fail "exit $rc: $err"
want="$(imagecheck -layout "$work/job")"
[ "$out" = "$REG/coderpunch/plumbline-job@$want" ] || fail "stdout $out, want $REG/coderpunch/plumbline-job@$want"
labels="$(crane config "$REG/coderpunch/plumbline-job:$version" 2>/dev/null)"
[[ "$labels" == *'"plumbline.h3x.cat/release":"9.9.9"'* ]] || fail "the pushed configuration has no release label"
[[ "$labels" != *'plumbline.h3x.cat/stub'* ]] || fail "the pushed configuration has the stub label"

# 6. A release label that is not the release version is refused (the tag of the stub is the real tag).
start "wrong release label refused"
publish "$work/job" "$REG/coderpunch/plumbline-job:$version-x" "${job_flags[@]}" -label plumbline.h3x.cat/release=1.0.0
[ "$rc" -eq 1 ] || fail "exit $rc, want 1"
crane digest "$REG/coderpunch/plumbline-job:$version-x" > /dev/null 2>&1 && fail "the tag $version-x was pushed"

echo "release_test.sh: $tests tests, $failures failures"
[ "$failures" -eq 0 ]
