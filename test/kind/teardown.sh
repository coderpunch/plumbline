#!/usr/bin/env bash
# Deletes the kind cluster of the kind tests and the work directory of
# setup.sh (keys, passwords and image archives).
set -euo pipefail
CLUSTER="${KT_CLUSTER:-plumbline-kt}"
WORK="${KT_WORK:-${TMPDIR:-/tmp}/plumbline-kind}"
kind delete cluster --name "$CLUSTER"
rm -rf "$WORK"
