#!/bin/bash
# The one chart push path of the release workflow (Plumbline spec Section
# 10.9.2 EE-245, Section 10.9.6, Section 12.2, Section 12.4). "The chart
# version equals the Plumbline version": the script refuses a chart whose
# Chart.yaml version or appVersion is not the release version, so the chart
# in the tree and the pushed chart cannot differ. Then it packages the chart
# and pushes it to the OCI repository with helm push.
#
# Usage: publish-chart.sh --check CHART_DIR VERSION
#        publish-chart.sh CHART_DIR VERSION OCI_REPOSITORY [helm push flags ...]
#   for example: publish-chart.sh charts/plumbline 0.2.0 oci://ghcr.io/coderpunch/charts
# --check only compares the versions. A push needs helm on PATH and a helm
# registry login. It prints REPOSITORY/NAME@DIGEST (without oci://).
# images/test/release_test.sh tests this script against a local registry.
set -euo pipefail

check=""
if [ "${1:-}" = "--check" ]; then
  check=1
  shift
fi
if { [ -n "$check" ] && [ "$#" -ne 2 ]; } || { [ -z "$check" ] && [ "$#" -lt 3 ]; }; then
  echo "usage: publish-chart.sh --check CHART_DIR VERSION | publish-chart.sh CHART_DIR VERSION OCI_REPOSITORY [helm push flags ...]" >&2
  exit 2
fi
chart="$1"
version="$2"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "publish-chart.sh: the release version $version is not X.Y.Z" >&2
  exit 2
fi
if [ ! -f "$chart/Chart.yaml" ]; then
  echo "publish-chart.sh: $chart has no Chart.yaml" >&2
  exit 2
fi

# helm show chart gives the normalized Chart.yaml: one key on each line, no quotes
# around a version.
meta="$(helm show chart "$chart")"
field() { sed -n "s/^$1: *['\"]\{0,1\}\([^'\"]*\)['\"]\{0,1\} *\$/\1/p" <<< "$meta"; }
name="$(field name)"
chart_version="$(field version)"
app_version="$(field appVersion)"
bad=""
[ "$chart_version" = "$version" ] || bad="version $chart_version"
[ "$app_version" = "$version" ] || bad="${bad:+$bad and }appVersion $app_version"
if [ -n "$bad" ]; then
  echo "publish-chart.sh: $chart/Chart.yaml has $bad, but the release version is $version (EE-245); nothing is pushed" >&2
  exit 1
fi
[ -n "$check" ] && exit 0

repo="$3"
shift 3
case "$repo" in
  oci://*) ;;
  *) echo "publish-chart.sh: $repo is not an oci:// repository" >&2; exit 2 ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
helm package "$chart" -d "$work" > /dev/null
# helm push writes "Pushed: REF" and "Digest: sha256:..." to stderr.
if ! log="$(helm push "$work/$name-$version.tgz" "$repo" "$@" 2>&1)"; then
  echo "publish-chart.sh: helm push of $name $version failed: $log" >&2
  exit 1
fi
digest="$(sed -n 's/^Digest: *\(sha256:[0-9a-f]\{64\}\)$/\1/p' <<< "$log")"
if [ -z "$digest" ]; then
  echo "publish-chart.sh: helm push of $name $version gave no digest: $log" >&2
  exit 1
fi
echo "${repo#oci://}/$name@$digest"
