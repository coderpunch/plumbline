#!/bin/bash
# Builds the job image from images/job/Dockerfile as an OCI layout for
# linux/amd64 (Plumbline spec Section 5.3.1, ADR-007). Without FULL_BASE it is
# the default (slim) image. With FULL_BASE, the same Dockerfile builds the
# full image (EE-071): docker buildx replaces the pinned slim base of the FROM
# line with FULL_BASE (--build-context), so the Dockerfile stays the block of
# Section 5.3.1 and the labels are the same.
# Usage: build-job-image.sh LAYOUT_DIR RELEASE [FULL_BASE]
#   FULL_BASE is the full_from line of job-bases.sh, or another image for a test.
# Run it from the repository root. images/test/release_test.sh tests it.
set -euo pipefail

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "usage: build-job-image.sh LAYOUT_DIR RELEASE [FULL_BASE]" >&2
  exit 2
fi
dest="$1" release="$2" full="${3:-}"
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
args=()
if [ -n "$full" ]; then
  from="$("$here/job-bases.sh" "$repo/images/job/Dockerfile" "$repo/images/job/Dockerfile.full" | sed -n 's/^from=//p')"
  args=(--build-context "$from=docker-image://$full")
fi
docker buildx build --platform linux/amd64 \
  --provenance=false --sbom=false \
  --build-arg PLUMBLINE_RELEASE="$release" \
  "${args[@]}" \
  -f "$repo/images/job/Dockerfile" \
  --output "type=oci,dest=$dest,tar=false" "$repo/images"
