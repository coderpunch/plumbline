#!/bin/bash
# The one push path of the release workflow (Plumbline spec Section 5.3.6,
# Section 10.9.1, Section 13.1.2, ADR-035; test DT-01). It runs the release
# guard tools/imagecheck on an OCI image layout and pushes that same layout
# only if the guard accepts it. The guard refuses each image with the label
# plumbline.h3x.cat/stub: the stub job image is never pushed to a registry.
#
# Usage: publish-image.sh LAYOUT_DIR REFERENCE [imagecheck flags ...]
#   for example: publish-image.sh "$RUNNER_TEMP/job" ghcr.io/coderpunch/plumbline-job:45.3.2 \
#                  -platforms linux/amd64 -label plumbline.h3x.cat/job-protocol=1
# Needs imagecheck (go build ./tools/imagecheck) and crane on PATH, and a
# registry login in the Docker configuration. It prints REFERENCE@DIGEST.
# images/test/release_test.sh tests this script against a local registry.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: publish-image.sh LAYOUT_DIR REFERENCE [imagecheck flags ...]" >&2
  exit 2
fi
layout="$1"
ref="$2"
shift 2

case "$ref" in
  *@*) echo "publish-image.sh: $ref has a digest; give a tag" >&2; exit 2 ;;
  */*:*) ;;
  *) echo "publish-image.sh: $ref has no tag" >&2; exit 2 ;;
esac

# The guard first. A refusal (exit 1) or an unreadable layout (exit 2) stops
# the script before any registry request.
if ! digest="$(imagecheck -layout "$layout" "$@")"; then
  echo "publish-image.sh: imagecheck refused $layout; nothing is pushed to $ref" >&2
  exit 1
fi

# crane pushes the single entry of index.json; its digest is the one that
# imagecheck checked. A different digest means that the push is not the
# checked artifact.
pushed="$(crane push "$layout" "$ref")"
if [ "$pushed" != "${ref%:*}@$digest" ]; then
  echo "publish-image.sh: crane pushed $pushed, but imagecheck checked $digest" >&2
  exit 1
fi
echo "$pushed"
