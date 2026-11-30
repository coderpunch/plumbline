#!/usr/bin/env bash
# Records the CLI contract fixtures of CT-07 (Spec 13.2) for one pinned CLI
# version: the option list of the CLI and two dry runs of the sample
# repository (Spec 13.1.3 "Recorded reports and repository caches").
#
#   internal/conformance/cli/testdata/record.sh 45.3.2
#
# Run it at each CLI update (Spec 5.4.6, Spec 13.1.5) with the version of
# images/job/Dockerfile, then review global-options.txt by hand. The run
# "dry-run-full" needs the npm registry; set CA_BUNDLE to a PEM file when a
# TLS proxy sits in between. The run "host-error" has no network. The CLI
# gets no token, so the files hold no secret. The script replaces the
# repository name "local" of the platform local by REPO, the form
# "<org>/<repo>" of a GitHub job, and the container host name by "ct07".
set -euo pipefail

pin=${1:?usage: record.sh <cli version>}
here=$(cd "$(dirname "$0")" && pwd)
out="$here/$pin"
image="ghcr.io/renovatebot/renovate:$pin"
readonly REPO=coderpunch/plumbline-sandbox-ct07

mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
chmod 0777 "$work"

docker run --rm --network none --entrypoint node -v "$here/dump-options.mjs:/opt/dump.mjs:ro" "$image" /opt/dump.mjs \
  > "$out/options.json"

ca=()
if [ -n "${CA_BUNDLE:-}" ]; then
  ca=(-v "$CA_BUNDLE:/tmp/ca.crt:ro" -e NODE_EXTRA_CA_CERTS=/tmp/ca.crt)
fi

run() { # run <name> <network> <dryRun>
  local name=$1 network=$2 dry=$3
  mkdir -p "$work/$name" && chmod 0777 "$work/$name"
  printf '{"platform":"local","dryRun":"%s","onboarding":false,"requireConfig":"optional","reportType":"file","reportPath":"/out/report.json","baseDir":"/tmp/renovate","binarySource":"global"}\n' \
    "$dry" > "$work/$name.json"
  docker run --rm --network "$network" "${ca[@]}" \
    -v "$here/sample-repo:/usr/src/app:ro" -v "$work/$name:/out" -v "$work/$name.json:/cfg/config.json:ro" \
    -w /usr/src/app -e RENOVATE_CONFIG_FILE=/cfg/config.json -e LOG_LEVEL=info \
    -e LOG_FILE=/out/log.ndjson -e LOG_FILE_LEVEL=debug "$image" renovate > /dev/null || true
  mkdir -p "$out/$name"
  for f in report.json log.ndjson; do
    sed -e "s#\"local\":{#\"$REPO\":{#g" -e "s#\"repository\":\"local\"#\"repository\":\"$REPO\"#g" \
        -e 's#"hostname":"[^"]*"#"hostname":"ct07"#g' "$work/$name/$f" > "$out/$name/$f"
  done
}
run dry-run-full host full
run host-error none lookup

digest=$(docker inspect --format '{{index .RepoDigests 0}}' "$image")
{
  echo "CLI image: $digest"
  echo "Recorded: $(date -u +%Y-%m-%d) by internal/conformance/cli/testdata/record.sh $pin"
  echo "Repository name of the dry runs: $REPO (the platform local names it local)"
  echo
  echo "SHA-256 of each recorded file:"
  (cd "$out" && sha256sum options.json dry-run-full/report.json dry-run-full/log.ndjson host-error/report.json host-error/log.ndjson)
} > "$out/SOURCE"
echo "recorded $out; now review $out/global-options.txt"
