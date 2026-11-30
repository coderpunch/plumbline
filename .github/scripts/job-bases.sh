#!/bin/bash
# The two base images of the job image (Plumbline spec Section 5.3.1, EE-071,
# Section 11.10.1). It reads the pinned FROM line of images/job/Dockerfile (the
# slim image) and of images/job/Dockerfile.full (the full image), checks that
# both are pinned by digest and name the same CLI version X.Y.Z (the full one
# with the tag X.Y.Z-full), and prints the GitHub output lines:
#   renovate=X.Y.Z
#   base=ghcr.io/renovatebot/renovate@sha256:...       (slim, for cosign)
#   from=ghcr.io/renovatebot/renovate:X.Y.Z@sha256:...  (the FROM text)
#   full_base=ghcr.io/renovatebot/renovate@sha256:...
#   full_from=ghcr.io/renovatebot/renovate:X.Y.Z-full@sha256:...
# Usage: job-bases.sh [DOCKERFILE [FULL_PIN_FILE]]
# images/test/release_test.sh tests this script.
set -euo pipefail

dockerfile="${1:-images/job/Dockerfile}"
full="${2:-images/job/Dockerfile.full}"

pin() { # $1 file, $2 tag suffix; sets name, version, digest
  local lines re
  lines="$(grep -E '^FROM ' "$1" || true)"
  if [ "$(grep -c . <<< "$lines")" -ne 1 ]; then
    echo "job-bases.sh: $1 must have exactly one FROM line (Section 11.10.1)" >&2
    exit 1
  fi
  re="^FROM (ghcr\\.io/renovatebot/renovate):([0-9]+\\.[0-9]+\\.[0-9]+)$2@(sha256:[0-9a-f]{64})\$"
  if ! [[ "$lines" =~ $re ]]; then
    echo "job-bases.sh: $1 has no FROM line ghcr.io/renovatebot/renovate:X.Y.Z$2@sha256:<digest> (Section 11.10.1)" >&2
    exit 1
  fi
  name="${BASH_REMATCH[1]}" version="${BASH_REMATCH[2]}" digest="${BASH_REMATCH[3]}"
}

pin "$dockerfile" ""
slim_version="$version" slim_digest="$digest"
pin "$full" "-full"
if [ "$version" != "$slim_version" ]; then
  echo "job-bases.sh: $full pins the CLI $version, $dockerfile pins $slim_version; both must name one version (Section 5.3.2)" >&2
  exit 1
fi
echo "renovate=$slim_version"
echo "base=$name@$slim_digest"
echo "from=$name:$slim_version@$slim_digest"
echo "full_base=$name@$digest"
echo "full_from=$name:$version-full@$digest"
