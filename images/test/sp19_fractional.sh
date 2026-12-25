#!/bin/bash
# SP-19 fractional maxRequestsPerSecond (Plumbline spec Section 13.2 SP-19,
# Section 6.7 "the release constant", ADR-036, FR-GOV-002, NFR-RATE-003;
# M2 plan RG-11 = M2T-07, M2 Q-48).
#
# Usage: images/test/sp19_fractional.sh IMAGE
#
# The test makes a throwaway CA and a leaf certificate and starts, on an
# internal Docker network (no route to the internet), one HTTPS test server
# (Node.js of the image). It serves two names: testhost, the custom datasource
# of the test repository, and jobapi, the job API paths of the wrapper (the
# uploads get 204). It runs the image as the job Pod does (read-only root, the
# wrapper under renovate-entrypoint.sh, user 12021) with a job Secret in
# /plumbline/job whose ca.crt is the test CA, so the CA reaches the CLI through
# the run-time CA rule of Section 5.3 (wrapper step 1b), not through a flag of
# this test. The run keeps the tools of the image in /opt/containerbase (see
# run_job).
#
#   1. The configuration check of Section 5.16 (the wrapper in
#      PLUMBLINE_MODE=validate: renovate-config-validator --strict) passes for
#      a config.json with the host rule {matchHost: testhost,
#      maxRequestsPerSecond: 0.25}.
#   2. The real CLI (platform local, dryRun lookup) looks up three packages of
#      a small git repository whose customDatasources point to
#      https://testhost:8443. The lookups succeed over TLS, and every two
#      requests to testhost are 4000 ms or more apart, by the time stamps of
#      the test host (the CLI interval is Math.ceil(1000 / 0.25) ms,
#      renovate/lib/util/http/rate-limits.ts:L98-L105).
#
# The last line is the result to record (Spec 13.2 "Record the result"):
#   sp19_fractional.sh (IMAGE, CLI <version>): PASS|FAIL, <n> requests, min gap <ms> ms
# A pass for a CLI pin lets the release constant
# config.FractionalRequestsPerSecond turn on (Section 6.7); until then
# Plumbline writes integers only.
set -euo pipefail

if [ "$#" -ne 1 ]; then echo "usage: sp19_fractional.sh IMAGE" >&2; exit 2; fi
image="$1"
readonly NODE=/usr/local/renovate/node
readonly MIN_GAP_MS=4000
readonly PACKAGES="sp19-alpha sp19-beta sp19-gamma"

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

version="$(docker image inspect --format '{{ index .Config.Labels "plumbline.h3x.cat/renovate-version" }}' "$image" 2> /dev/null || true)"
[ -n "$version" ] && [ "$version" != "<no value>" ] || version=unknown

work="$(mktemp -d)"
id="sp19-$$"
net="plumbline-$id"
# own UID:GID gives the test repository to that owner. A CI runner user may
# not chown, so a root container of the image does it.
own() {
  docker run --rm --network none --user 0 --entrypoint chown \
    -v "$work/repo:/repo" "$image" -R "$1" /repo
}
cleanup() {
  docker rm -f "$id-host" > /dev/null 2>&1 || true
  docker network rm "$net" > /dev/null 2>&1 || true
  # The files of user 12021 go back to the runner user, who removes them.
  if [ -d "$work/repo" ]; then own "$(id -u):$(id -g)" > /dev/null 2>&1 || true; fi
  rm -rf "$work"
}
trap cleanup EXIT
chmod 0755 "$work"

# ---------------------------------------------------------------- throwaway PKI
# The keys exist only in $work for this run; nothing prints them.
pki="$work/pki"
mkdir -p "$pki"
openssl req -x509 -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj "/CN=plumbline SP-19 test CA" \
  -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
  -keyout "$pki/ca.key" -out "$pki/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=testhost" \
  -keyout "$pki/tls.key" -out "$pki/tls.csr" 2> /dev/null
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:testhost,DNS:jobapi\n' > "$pki/leaf.ext"
openssl x509 -req -in "$pki/tls.csr" -CA "$pki/ca.crt" -CAkey "$pki/ca.key" -CAcreateserial \
  -days 1 -extfile "$pki/leaf.ext" -out "$pki/tls.crt" 2> /dev/null
mkdir -p "$work/tls"
cp "$pki/tls.crt" "$pki/tls.key" "$work/tls/"
chmod 0755 "$work/tls"
chmod 0644 "$work/tls/"*

# ---------------------------------------------------------------- test host
docker network create --internal "$net" > /dev/null
mkdir -p "$work/server"
cat > "$work/server/server.mjs" <<'JS'
// SP-19 test host. Host testhost: the custom datasource (format json, Renovate
// lib/modules/datasource/custom); one line "DS <epoch ms> <path>" for each
// request, taken when the request arrives. Host jobapi: the job API paths of
// the wrapper (GET 404, PUT 204).
import fs from "node:fs";
import https from "node:https";
const srv = https.createServer(
  { cert: fs.readFileSync("/tls/tls.crt"), key: fs.readFileSync("/tls/tls.key") },
  (req, res) => {
    const at = Date.now();
    const host = (req.headers.host || "").split(":")[0];
    req.resume();
    req.on("end", () => {
      if (host === "testhost") {
        console.log(`DS ${at} ${req.method} ${req.url}`);
        const m = /^\/([a-z0-9-]+)\.json$/.exec(req.url);
        if (req.method !== "GET" || !m) { res.statusCode = 404; res.end(); return; }
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify({ releases: [{ version: "1.0.0" }, { version: "1.1.0" }, { version: "2.0.0" }] }));
        return;
      }
      console.log(`API ${req.method} ${req.url}`);
      res.statusCode = req.method === "GET" ? 404 : 204;
      res.end();
    });
  });
srv.on("tlsClientError", (err) => console.log(`TLSERR ${err.code || err.message}`));
srv.listen(8443, () => console.log("LISTEN"));
JS
chmod 0755 "$work/server"; chmod 0644 "$work/server/server.mjs"
docker run -d --name "$id-host" --network "$net" --network-alias testhost --network-alias jobapi \
  -v "$work/tls:/tls:ro" -v "$work/server:/srv:ro" --entrypoint "$NODE" "$image" /srv/server.mjs > /dev/null
for _ in $(seq 1 100); do
  docker logs "$id-host" 2>&1 | grep -q LISTEN && break
  sleep 0.1
done
docker logs "$id-host" 2>&1 | grep -q LISTEN || { echo "sp19_fractional.sh: the test host did not start:"; docker logs "$id-host" 2>&1 | tail -n 20; exit 1; }

# ---------------------------------------------------------------- job Secret and repository
job="$work/job"
mkdir -p "$job"
# The host rule as Plumbline would write it with the release constant on
# (Section 6.7: perJobRate); the rest is the minimum for platform local.
cat > "$job/config.json" <<'JSON'
{
  "platform": "local",
  "dryRun": "lookup",
  "onboarding": false,
  "requireConfig": "optional",
  "hostRules": [
    { "matchHost": "testhost", "maxRequestsPerSecond": 0.25 }
  ]
}
JSON
cat > "$job/env" <<'EOF'
LOG_LEVEL=debug
LOG_FORMAT=json
LOG_FILE=/tmp/plumbline/log.ndjson
LOG_FILE_LEVEL=debug
RENOVATE_CONFIG_FILE=/plumbline/job/config.json
PLUMBLINE_JOB_ID=0f8fad5b-d9cb-469f-a165-70867728950e
PLUMBLINE_REPORT_FILE=/tmp/plumbline/report.json
PLUMBLINE_LOG_MAX_BYTES=8388608
PLUMBLINE_REPORT_MAX_BYTES=1048576
PLUMBLINE_CACHE_MAX_BYTES=1048576
EOF
openssl rand -hex 32 > "$job/job-token"
printf '%s' https://jobapi:8443 > "$job/job-api"
: > "$job/redact"
cp "$pki/ca.crt" "$job/ca.crt"
# Mode 0444 as in the job Secret volume (Spec 5.2.2).
chmod 0755 "$job"; chmod 0444 "$job"/*

repo="$work/repo"
mkdir -p "$repo"
cat > "$repo/renovate.json" <<'JSON'
{
  "customDatasources": {
    "sp19": {
      "defaultRegistryUrlTemplate": "https://testhost:8443/{{packageName}}.json",
      "format": "json"
    }
  },
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^deps\\.txt$/"],
      "matchStrings": ["(?<depName>[a-z0-9-]+)==(?<currentValue>\\S+)"],
      "datasourceTemplate": "custom.sp19",
      "versioningTemplate": "semver"
    }
  ]
}
JSON
for p in $PACKAGES; do echo "$p==1.0.0"; done > "$repo/deps.txt"
git -C "$repo" init -q -b main
git -C "$repo" -c user.name=sp19 -c user.email=sp19@example.invalid add -A
git -C "$repo" -c user.name=sp19 -c user.email=sp19@example.invalid commit -q -m "SP-19 test repository"
# The CLI runs as user 12021 and git refuses a repository of another owner.
own 12021:12021

run_job() { # $1 mode (job or validate); sets rc and out
  rc=0
  # No emptyDir on /opt/containerbase here, unlike the job Pod and DT-01: the
  # empty volume hides /opt/containerbase/bin, and with it git, which the
  # platform local needs ("spawn git EACCES", "git version needs upgrading";
  # the empty volume is the question of T12, Spec 5.2.2). SP-19 tests the host
  # rule only.
  out="$(docker run --rm --network "$net" --read-only \
    --tmpfs /tmp:exec,mode=1777 \
    --security-opt no-new-privileges --cap-drop ALL \
    -e PLUMBLINE_JOB_DIR=/plumbline/job -e PLUMBLINE_MODE="$1" -v "$job:/plumbline/job:ro" \
    -v "$repo:/repo" -w /repo \
    --entrypoint /usr/local/sbin/renovate-entrypoint.sh "$image" /usr/local/sbin/plumbline-job 2>&1)" || rc=$?
  # SP19_VERBOSE=1 prints the job output (it has no secret: the test values are throwaway).
  if [ -n "${SP19_VERBOSE:-}" ]; then while IFS= read -r l; do echo "    | $l"; done <<< "$out"; fi
}
show() { echo "$out" | grep -iE 'error|fail|warn' | head -n 20 | sed 's/^/    /'; }

# 1. The configuration check.
start "the configuration check passes with maxRequestsPerSecond 0.25"
run_job validate
[ "$rc" -eq 0 ] || { fail "renovate-config-validator --strict: exit code $rc, want 0"; show; }

# 2. The CLI run.
start "the CLI keeps 4000 ms or more between two requests to testhost"
run_job job
[ "$rc" -eq 0 ] || { fail "exit code $rc, want 0"; show; }
log="$(docker logs "$id-host" 2>&1)"
grep -q '^TLSERR' <<< "$log" && fail "the test host saw a TLS error: $(grep '^TLSERR' <<< "$log" | head -n1)"
mapfile -t stamps < <(sed -n 's/^DS \([0-9]*\) GET .*/\1/p' <<< "$log" | sort -n)
requests="${#stamps[@]}"
for p in $PACKAGES; do
  grep -q "^DS [0-9]* GET /$p.json$" <<< "$log" || fail "no request for $p"
done
min_gap=none
for ((i = 1; i < requests; i++)); do
  gap=$((stamps[i] - stamps[i - 1]))
  if [ "$min_gap" = none ] || [ "$gap" -lt "$min_gap" ]; then min_gap="$gap"; fi
done
if [ "$requests" -lt 2 ]; then
  fail "$requests requests to testhost, want 2 or more"
elif [ "$min_gap" -lt "$MIN_GAP_MS" ]; then
  fail "two requests to testhost are $min_gap ms apart, want $MIN_GAP_MS ms or more (stamps ${stamps[*]})"
fi
grep -q 'API PUT /job/v1/stats' <<< "$log" || fail "the wrapper did not reach the job API (no PUT /job/v1/stats)"

result=PASS
[ "$failures" -eq 0 ] || result=FAIL
echo "sp19_fractional.sh: $tests tests, $failures failures"
echo "sp19_fractional.sh ($image, CLI $version): $result, $requests requests, min gap ${min_gap} ms"
[ "$failures" -eq 0 ]
