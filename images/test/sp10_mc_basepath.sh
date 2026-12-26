#!/bin/bash
# SP-10 base path of the Merge Confidence endpoint (Plumbline spec Section
# 13.2 SP-10, Section 6.12 "Paths", Section 7.8; FR-SUB-010; M5 plan MC-7 =
# M5T-12, M5 Q-98).
#
# Usage: images/test/sp10_mc_basepath.sh IMAGE
#
# The test makes a throwaway CA and a leaf certificate and starts, on an
# internal Docker network (no route to the internet), one HTTPS test server
# (Node.js of the image) under the name mchost. It serves an npm registry
# with the scoped package @sp10/pkg (versions 1.0.0 and 1.1.0), the two
# Merge Confidence paths below the base path /mc/, and, under the name
# jobapi, the job API paths of the wrapper (the uploads get 204). It runs the
# image as the job Pod does (read-only root, the wrapper under
# renovate-entrypoint.sh, user 12021) with a job Secret in /plumbline/job
# whose ca.crt is the test CA (the run-time CA rule of Section 5.3). The
# config.json has the three items that the controller writes with Merge
# Confidence on (Section 5.4.3): mergeConfidenceEndpoint
# https://mchost:8443/mc/, mergeConfidenceDatasources [npm] and the
# merge-confidence host rule with the placeholder token.
#
#   1. Base path. The real CLI (platform local, dryRun lookup) looks up
#      @sp10/pkg 1.0.0 of a small git repository whose packageRules have
#      matchConfidence (the CLI asks for a level only then). The test server
#      must get GET /mc/api/mc/availability and GET
#      /mc/api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0, each with Authorization:
#      Bearer plumbline-mc-placeholder, so url-join keeps the base path and
#      the CLI escapes "/" as %2f (Section 6.12 "CLI facts").
#   2. Closed port. The same run with mergeConfidenceEndpoint on a port where
#      nothing listens. The test records the error kind of the CLI
#      (ECONNREFUSED, ETIMEDOUT or another) and the outcome (the run completed
#      with neutral, or "aborting run"), as SP-19 records its results. Section
#      7.8 expects ECONNREFUSED and no abort; the record is the evidence
#      (IT-25 has no CLI, M5 Q-98).
#
# The last line is the result to record (Spec 13.2 "Record the result"):
#   sp10_mc_basepath.sh (IMAGE, CLI <version>): PASS|FAIL, base path <ok|missing>, closed port <kind|none> <completed|aborted>
# PASS needs phase 1 and a phase-2 run that ends with the error line of the
# failed request to the closed port; the error kind (err.code of that line)
# and the outcome of phase 2 are recorded, not judged.
set -euo pipefail

if [ "$#" -ne 1 ]; then echo "usage: sp10_mc_basepath.sh IMAGE" >&2; exit 2; fi
image="$1"
readonly NODE=/usr/local/renovate/node
readonly PLACEHOLDER=plumbline-mc-placeholder
readonly LOOKUP_PATH='/mc/api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0'

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

version="$(docker image inspect --format '{{ index .Config.Labels "plumbline.h3x.cat/renovate-version" }}' "$image" 2> /dev/null || true)"
[ -n "$version" ] && [ "$version" != "<no value>" ] || version=unknown

work="$(mktemp -d)"
id="sp10-$$"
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
  -subj "/CN=plumbline SP-10 test CA" \
  -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
  -keyout "$pki/ca.key" -out "$pki/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=mchost" \
  -keyout "$pki/tls.key" -out "$pki/tls.csr" 2> /dev/null
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:mchost,DNS:jobapi\n' > "$pki/leaf.ext"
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
// SP-10 test host. Host mchost: the npm registry of @sp10/pkg under /npm/
// and the Merge Confidence paths under /mc/ (one line "MC <raw path> <auth>"
// for each request, the Authorization header as the CLI sent it: the
// placeholder is not secret). Host jobapi: the job API paths of the wrapper
// (GET 404, PUT 204).
import fs from "node:fs";
import https from "node:https";
const packument = {
  name: "@sp10/pkg",
  "dist-tags": { latest: "1.1.0" },
  versions: {
    "1.0.0": { name: "@sp10/pkg", version: "1.0.0" },
    "1.1.0": { name: "@sp10/pkg", version: "1.1.0" },
  },
  time: { "1.0.0": "2020-01-01T00:00:00.000Z", "1.1.0": "2020-02-01T00:00:00.000Z" },
};
const srv = https.createServer(
  { cert: fs.readFileSync("/tls/tls.crt"), key: fs.readFileSync("/tls/tls.key") },
  (req, res) => {
    const host = (req.headers.host || "").split(":")[0];
    req.resume();
    req.on("end", () => {
      if (host === "mchost") {
        if (req.url.startsWith("/mc")) {
          console.log(`MC ${req.method} ${req.url} ${req.headers.authorization || "-"}`);
          res.setHeader("content-type", "application/json");
          res.end(req.url.startsWith("/mc/api/mc/json/") ? '{"confidence":"high"}' : "{}");
          return;
        }
        console.log(`NPM ${req.method} ${req.url}`);
        if (req.method === "GET" && /^\/npm\/@sp10(%2f|%2F|\/)pkg$/.test(req.url)) {
          res.setHeader("content-type", "application/json");
          res.end(JSON.stringify(packument));
          return;
        }
        res.statusCode = 404;
        res.end();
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
docker run -d --name "$id-host" --network "$net" --network-alias mchost --network-alias jobapi \
  -v "$work/tls:/tls:ro" -v "$work/server:/srv:ro" --entrypoint "$NODE" "$image" /srv/server.mjs > /dev/null
for _ in $(seq 1 100); do
  docker logs "$id-host" 2>&1 | grep -q LISTEN && break
  sleep 0.1
done
docker logs "$id-host" 2>&1 | grep -q LISTEN || { echo "sp10_mc_basepath.sh: the test host did not start:"; docker logs "$id-host" 2>&1 | tail -n 20; exit 1; }

# ---------------------------------------------------------------- job Secret and repository
job="$work/job"
mkdir -p "$job"
write_config() { # $1 endpoint
  chmod 0644 "$job/config.json" 2> /dev/null || true
  cat > "$job/config.json" <<JSON
{
  "platform": "local",
  "dryRun": "lookup",
  "onboarding": false,
  "requireConfig": "optional",
  "mergeConfidenceEndpoint": "$1",
  "mergeConfidenceDatasources": ["npm"],
  "hostRules": [
    { "hostType": "merge-confidence", "matchHost": "$1", "token": "$PLACEHOLDER" }
  ]
}
JSON
  chmod 0444 "$job/config.json"
}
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
chmod 0755 "$job"; chmod 0444 "$job"/*

repo="$work/repo"
mkdir -p "$repo"
cat > "$repo/renovate.json" <<'JSON'
{
  "packageRules": [
    { "matchDatasources": ["npm"], "registryUrls": ["https://mchost:8443/npm/"] },
    { "matchConfidence": ["high", "very high"], "groupName": "sp10 confident" }
  ]
}
JSON
cat > "$repo/package.json" <<'JSON'
{ "name": "sp10-repo", "version": "0.0.0", "private": true, "dependencies": { "@sp10/pkg": "1.0.0" } }
JSON
git -C "$repo" init -q -b main
git -C "$repo" -c user.name=sp10 -c user.email=sp10@example.invalid add -A
git -C "$repo" -c user.name=sp10 -c user.email=sp10@example.invalid commit -q -m "SP-10 test repository"
own 12021:12021

run_job() { # sets rc and out
  rc=0
  out="$(docker run --rm --network "$net" --read-only \
    --tmpfs /tmp:exec,mode=1777 \
    --security-opt no-new-privileges --cap-drop ALL \
    -e PLUMBLINE_JOB_DIR=/plumbline/job -e PLUMBLINE_MODE=job -v "$job:/plumbline/job:ro" \
    -v "$repo:/repo" -w /repo \
    --entrypoint /usr/local/sbin/renovate-entrypoint.sh "$image" /usr/local/sbin/plumbline-job 2>&1)" || rc=$?
  # SP10_VERBOSE=1 prints the job output (no secret: the test values are throwaway).
  if [ -n "${SP10_VERBOSE:-}" ]; then while IFS= read -r l; do echo "    | $l"; done <<< "$out"; fi
}
show() { echo "$out" | grep -iE 'error|fail|warn|confidence' | head -n 20 | sed 's/^/    /'; }
# closed_kind reads the JSON log lines of the CLI on stdin and prints
# "<kind> <message>" of the first failed request to the closed Merge
# Confidence endpoint: a line of apiErrorHandler of the CLI
# (lib/util/merge-confidence/index.ts), or a line whose err has a network
# code and the port 9443 or the host mchost:9443. The kind is
# http-<statusCode> for an HTTP answer (err.response.statusCode: such an
# error has a code too, ERR_NON_2XX_3XX_RESPONSE), else err.code
# (ECONNREFUSED, ETIMEDOUT, ECONNRESET, ...), else other. It prints nothing
# without such a line.
closed_kind() {
  python3 -c '
import json, sys
MSGS = ("error fetching merge confidence data",
        "merge confidence API request failed - aborting run",
        "merge confidence API token rejected - aborting run",
        "merge confidence API failure: 5xx - aborting run")
NET = ("ECONNREFUSED", "ETIMEDOUT", "ECONNRESET")
for line in sys.stdin:
    try:
        rec = json.loads(line)
    except ValueError:
        continue
    if not isinstance(rec, dict):
        continue
    err = rec.get("err")
    err = err if isinstance(err, dict) else {}
    msg = str(rec.get("msg", ""))
    code = err.get("code")
    closed = str(err.get("port")) == "9443" or "mchost:9443" in json.dumps(err)
    if msg not in MSGS and not (code in NET and closed):
        continue
    response = err.get("response")
    status = response.get("statusCode") if isinstance(response, dict) else err.get("statusCode")
    if isinstance(status, int) and status > 0:
        kind = "http-%d" % status
    elif isinstance(code, str) and code:
        kind = code
    else:
        kind = "other"
    print(kind, msg)
    break
'
}

# 1. The base path.
start "the CLI keeps the base path /mc/ and sends the placeholder"
write_config "https://mchost:8443/mc/"
run_job
[ "$rc" -eq 0 ] || { fail "exit code $rc, want 0"; show; }
log="$(docker logs "$id-host" 2>&1)"
grep -q '^TLSERR' <<< "$log" && fail "the test host saw a TLS error: $(grep '^TLSERR' <<< "$log" | head -n1)"
basepath=ok
grep -qF "MC GET /mc/api/mc/availability Bearer $PLACEHOLDER" <<< "$log" || {
  basepath=missing
  fail "no GET /mc/api/mc/availability with the placeholder"
}
grep -qF "MC GET $LOOKUP_PATH Bearer $PLACEHOLDER" <<< "$log" || {
  basepath=missing
  fail "no GET $LOOKUP_PATH with the placeholder"
}
other="$(grep '^MC ' <<< "$log" | grep -vF " /mc/api/mc/availability " | grep -vF " $LOOKUP_PATH " || true)"
[ -z "$other" ] || fail "other Merge Confidence requests: $other"
grep -q '^NPM GET /npm/@sp10' <<< "$log" || fail "the CLI did not look up @sp10/pkg at the test registry"

# 2. The closed port: nothing listens on mchost:9443.
start "closed port: the CLI error kind and the outcome are recorded"
write_config "https://mchost:9443/mc/"
run_job
closed_rc="$rc"
# The evidence that the CLI dialled the closed endpoint is the error line of
# the failed request, not any line that names Merge Confidence: with
# LOG_LEVEL=debug the CLI logs "Merge confidence token found for <base>"
# before any request. closed_kind prints the error kind of the first such
# line and its message.
kind=none
evidence="$(closed_kind <<< "$out")"
if [ -n "$evidence" ]; then
  kind="${evidence%% *}"
  echo "    closed port evidence: $evidence"
else
  fail "the closed port was not reached: no failed Merge Confidence request to mchost:9443 in the job output"
fi
outcome=completed
if grep -q 'aborting run' <<< "$out" || [ "$closed_rc" -ne 0 ]; then
  outcome=aborted
fi
echo "    closed port: error kind $kind, exit code $closed_rc, $outcome"

result=PASS
[ "$failures" -eq 0 ] || result=FAIL
echo "sp10_mc_basepath.sh: $tests tests, $failures failures"
echo "sp10_mc_basepath.sh ($image, CLI $version): $result, base path $basepath, closed port $kind $outcome"
[ "$failures" -eq 0 ]
