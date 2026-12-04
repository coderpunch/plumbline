#!/bin/bash
# DT-01 image build checks of the job image and the stub job image (Plumbline
# spec Section 13.2.13 DT-01; Section 5.3.1, Section 5.3.6, Section 10.9.1,
# Section 11.10, Section 13.1.2; ADR-007, ADR-018, ADR-027, ADR-035).
#
# Usage: images/test/dt01_image.sh IMAGE job|stub RELEASE
#   IMAGE    a local image, built from images/job/Dockerfile (job) or
#            images/job-stub/Dockerfile (stub); its tag must be the CLI version
#   RELEASE  the expected label plumbline.h3x.cat/release (0.0.0 for the stub)
#
# Checks: the pinned base digest and the CLI version of the specification, the
# image layers on top of that digest, the files that the image adds (only the
# wrapper, and the fake CLI of the stub: no CA of a deployment), the wrapper
# content and mode, the variables, the labels, the user 12021, the platform
# and the upstream license files. The CA handshake checks are in dt01_tls.sh;
# the attestation is checked by the release workflow after the push.
set -euo pipefail

if [ "$#" -ne 3 ] || { [ "$2" != job ] && [ "$2" != stub ]; }; then
  echo "usage: dt01_image.sh IMAGE job|stub RELEASE" >&2
  exit 2
fi
image="$1" kind="$2" release="$3"
here="$(cd "$(dirname "$0")" && pwd)"
images="$(cd "$here/.." && pwd)"
repo="$(cd "$images/.." && pwd)"
dockerfile_dir=job
[ "$kind" = stub ] && dockerfile_dir=job-stub
dockerfile="$images/$dockerfile_dir/Dockerfile"

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); }
label() { docker image inspect --format "{{ index .Config.Labels \"$2\" }}" "$1"; }
run_in() { # $1 image, rest: command; as root, no network, no entrypoint
  local img="$1"; shift
  docker run --rm --network none --user 0 --entrypoint "$1" "$img" "${@:2}"
}
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

docker image inspect "$image" > /dev/null || { echo "dt01_image.sh: no local image $image" >&2; exit 2; }

# --- base digest (Spec 5.3.1, Spec 11.10.1 "Base of the job image")
start "base digest pinned"
from="$(grep -E '^FROM ' "$dockerfile")"
[ "$(grep -cE '^FROM ' "$dockerfile")" -eq 1 ] || fail "$dockerfile has more than one FROM line"
re='^FROM (ghcr\.io/renovatebot/renovate):([0-9]+\.[0-9]+\.[0-9]+)@(sha256:[0-9a-f]{64})$'
if [[ "$from" =~ $re ]]; then
  base_repo="${BASH_REMATCH[1]}" version="${BASH_REMATCH[2]}" base_digest="${BASH_REMATCH[3]}"
else
  fail "the FROM line is not <renovate image>:<version>@sha256:<digest>: $from"
  echo "dt01_image.sh: $tests tests, $failures failures"; exit 1
fi
base="$base_repo@$base_digest"

# The specification pins the CLI version in the Dockerfile of Section 5.3.1; it
# gives the digest as <index digest>, which this file fills.
start "base version equals the specification"
spec_from="$(grep -E '^FROM ghcr\.io/renovatebot/renovate:' "$repo/docs/specification/05-execution.md" | head -n1)"
spec_version="$(sed -E 's|^FROM ghcr\.io/renovatebot/renovate:([0-9.]+)@.*|\1|' <<< "$spec_from")"
[ "$spec_version" = "$version" ] || fail "the Dockerfile pins $version, Section 5.3.1 pins $spec_version"

start "job and stub Dockerfiles pin the same base"
other=job-stub; [ "$kind" = stub ] && other=job
[ "$(grep -E '^FROM ' "$images/$other/Dockerfile")" = "$from" ] || fail "images/$other/Dockerfile has another FROM line"

start "base digest is an index digest"
docker image inspect "$base" > /dev/null 2>&1 || docker pull --quiet "$base" > /dev/null
docker image inspect --format '{{json .RepoDigests}}' "$base" | grep -q "$base_digest" \
  || fail "the local base image has no repository digest $base_digest"

start "image layers start with the base layers"
docker image inspect --format '{{range .RootFS.Layers}}{{println .}}{{end}}' "$base" | sed '/^$/d' > "$work/base.layers"
docker image inspect --format '{{range .RootFS.Layers}}{{println .}}{{end}}' "$image" | sed '/^$/d' > "$work/image.layers"
n="$(wc -l < "$work/base.layers")"
if ! { [ "$n" -gt 0 ] && [ "$(head -n "$n" "$work/image.layers")" = "$(cat "$work/base.layers")" ]; }; then
  fail "the layers of $image do not start with the layers of $base"
fi

# --- platform (Spec 10.9.1: linux/amd64 only)
start "platform linux/amd64"
[ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" = linux/amd64 ] || fail "the platform is not linux/amd64"

# --- labels (Spec 5.3.1, Spec 5.3.2 check 3, Spec 10.9.1, Spec 13.1.2, D-1)
start "label renovate-version equals the version, the inherited version and the tag"
tag="${image##*:}"
[ "$(label "$image" plumbline.h3x.cat/renovate-version)" = "$version" ] || fail "plumbline.h3x.cat/renovate-version is not $version"
[ "$(label "$image" org.opencontainers.image.version)" = "$version" ] || fail "org.opencontainers.image.version is not $version"
[ "$tag" = "$version" ] || fail "the tag $tag is not $version"

start "labels job-protocol, release and dockerfile"
[ "$(label "$image" plumbline.h3x.cat/job-protocol)" = 1 ] || fail "plumbline.h3x.cat/job-protocol is not 1"
[ "$(label "$image" plumbline.h3x.cat/release)" = "$release" ] || fail "plumbline.h3x.cat/release is not $release"
[ "$(label "$image" plumbline.h3x.cat/dockerfile)" = "https://github.com/coderpunch/plumbline/blob/main/images/$dockerfile_dir/Dockerfile" ] \
  || fail "plumbline.h3x.cat/dockerfile does not name images/$dockerfile_dir/Dockerfile"

start "label stub"
if [ "$kind" = stub ]; then
  [ "$(label "$image" plumbline.h3x.cat/stub)" = true ] || fail "the stub has no label plumbline.h3x.cat/stub=true"
  [ "$release" = 0.0.0 ] || fail "the stub release must be 0.0.0 (Section 13.1.2), the call gives $release"
  [ "${image%:*}" = ghcr.io/coderpunch/plumbline-job ] || fail "the stub is not named ghcr.io/coderpunch/plumbline-job"
else
  docker image inspect --format '{{json .Config.Labels}}' "$image" | grep -q '"plumbline.h3x.cat/stub"' \
    && fail "the job image has the label plumbline.h3x.cat/stub"
fi

# Spec 5.3.1 rules, Spec 11.10.3 rule 5: the upstream labels stay unchanged.
start "upstream labels kept"
docker image inspect --format '{{range $k, $v := .Config.Labels}}{{$k}}={{$v}}{{println}}{{end}}' "$base" | sed '/^$/d' > "$work/base.labels"
docker image inspect --format '{{range $k, $v := .Config.Labels}}{{$k}}={{$v}}{{println}}{{end}}' "$image" | sed '/^$/d' > "$work/image.labels"
missing="$(comm -23 "$work/base.labels" "$work/image.labels")"
[ -z "$missing" ] || fail "upstream labels changed or lost: $missing"
[ "$(label "$image" org.opencontainers.image.licenses)" = AGPL-3.0-only ] || fail "org.opencontainers.image.licenses is not AGPL-3.0-only"
[ "$(label "$image" org.opencontainers.image.source)" = https://github.com/renovatebot/renovate ] || fail "org.opencontainers.image.source is not the upstream source"

# --- variables (Spec 5.3.1, Spec 10.9.1, ADR-027): the image adds only
# RENOVATE_X_EXEC_GPID_HANDLE=true; the five CA names are set by the wrapper at run time.
start "variables"
docker image inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$base" | sed '/^$/d' | sort > "$work/base.env"
docker image inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$image" | sed '/^$/d' | sort > "$work/image.env"
added="$(comm -13 "$work/base.env" "$work/image.env")"
removed="$(comm -23 "$work/base.env" "$work/image.env")"
[ "$added" = RENOVATE_X_EXEC_GPID_HANDLE=true ] || fail "the image adds the variables [$added], want only RENOVATE_X_EXEC_GPID_HANDLE=true"
[ -z "$removed" ] || fail "the image removes or changes the variables [$removed]"
grep -qE '^(SSL_CERT_FILE|CURL_CA_BUNDLE|GIT_SSL_CAINFO|REQUESTS_CA_BUNDLE|NODE_EXTRA_CA_CERTS|NODE_TLS_REJECT_UNAUTHORIZED)=' "$work/image.env" \
  && fail "the image sets a CA or TLS variable"

# --- user 12021 (Spec 5.3.1, Spec 10.9.1)
start "user 12021"
[ "$(docker image inspect --format '{{.Config.User}}' "$image")" = 12021 ] || fail "USER is not 12021"
[ "$(docker run --rm --network none --entrypoint id "$image" -u)" = 12021 ] || fail "the process does not run as 12021"

# --- entrypoint stays the upstream one (the Pod command names the wrapper, Spec 5.2.2)
start "entrypoint and command unchanged"
for f in Entrypoint Cmd; do
  [ "$(docker image inspect --format "{{json .Config.$f}}" "$image")" = "$(docker image inspect --format "{{json .Config.$f}}" "$base")" ] \
    || fail "$f differs from the base image"
done

# --- the wrapper (Spec 5.3.1: /usr/local/sbin/plumbline-job, mode 0555)
start "wrapper at /usr/local/sbin/plumbline-job"
[ "$(run_in "$image" stat -c '%a %u %g %F' /usr/local/sbin/plumbline-job)" = "555 0 0 regular file" ] \
  || fail "/usr/local/sbin/plumbline-job is not a regular file root:root 0555"
[ "$(run_in "$image" cat /usr/local/sbin/plumbline-job | sha256sum)" = "$(sha256sum < "$images/job/plumbline-job.sh")" ] \
  || fail "/usr/local/sbin/plumbline-job is not images/job/plumbline-job.sh"

# --- the added files: only the wrapper (and the fake CLI of the stub). Thus the
# image holds no CA of a deployment (ADR-027) and keeps the upstream files.
start "added files and no CA of a deployment"
expected=/usr/local/sbin/plumbline-job
if [ "$kind" = stub ]; then
  expected="$expected
/usr/local/sbin/plumbline-stub.js
/usr/local/sbin/renovate
/usr/local/sbin/renovate-config-validator"
  for f in plumbline-stub.js:stub.js renovate:renovate renovate-config-validator:renovate-config-validator; do
    [ "$(run_in "$image" cat "/usr/local/sbin/${f%%:*}" | sha256sum)" = "$(sha256sum < "$images/job-stub/${f#*:}")" ] \
      || fail "/usr/local/sbin/${f%%:*} is not images/job-stub/${f#*:}"
  done
fi
list='find / -xdev \( -path /proc -o -path /sys -o -path /dev \) -prune -o -printf "%p\t%y\t%m\t%U\t%G\t%s\t%l\n" | grep -vE "^/etc/(hostname|hosts|resolv\.conf)\s"'
# sort on the host: a sort in the container writes temporary files into /tmp.
run_in "$base" bash -c "$list" | sort > "$work/base.files"
run_in "$image" bash -c "$list" | sort > "$work/image.files"
changed="$({ diff "$work/base.files" "$work/image.files" || true; } | sed -n 's/^[<>] \([^\t]*\)\t.*/\1/p' | sort -u)"
[ "$changed" = "$(sort <<< "$expected")" ] || fail "the image changes other files than [$(tr '\n' ' ' <<< "$expected")]: $(tr '\n' ' ' <<< "$changed")"
ca='find /etc/ssl /usr/share/ca-certificates /usr/local/share/ca-certificates /etc/ca-certificates -type f -exec sha256sum {} + 2>/dev/null | sort; true'
[ "$(run_in "$image" bash -c "$ca")" = "$(run_in "$base" bash -c "$ca")" ] || fail "the trust store differs from the base image"

# --- license files (Spec 11.10.3 rule 5: the upstream license files stay)
start "upstream license files"
lic=/usr/local/renovate/license
[ "$(run_in "$image" sha256sum "$lic")" = "$(run_in "$base" sha256sum "$lic")" ] || fail "$lic differs from the base image"
run_in "$image" head -n 5 "$lic" | grep -q 'GNU AFFERO GENERAL PUBLIC LICENSE' || fail "$lic is not the AGPL text"
[ "$(run_in "$image" bash -c 'ls /usr/share/doc/*/copyright | wc -l')" -gt 0 ] || fail "the Debian copyright files are absent"

echo "dt01_image.sh ($kind $image): $tests tests, $failures failures"
[ "$failures" -eq 0 ]
