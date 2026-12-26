#!/bin/bash
# DT-01 run-time CA checks of the job image (Plumbline spec Section 13.2.13
# DT-01 and the index row "Run-time CA of the job" of Section 13.2.15, M1 part:
# the job API client and the depot-kv client; Section 5.3.3, Section 11.8.4,
# Section 11.8.5; ADR-027, FR-OPS-016).
#
# Usage: images/test/dt01_tls.sh IMAGE
#
# The test makes a throwaway CA and a leaf certificate, and starts on an
# internal Docker network (no route to the internet) a TLS test server for the
# job API (Node.js of the image) and a Valkey with TLS only (the depot-kv
# image). It runs the image as the job Pod does (read-only root, the wrapper
# under renovate-entrypoint.sh, user 12021) with a fake job Secret in
# /plumbline/job. A probe replaces only the CLI: it runs the depot-kv client
# of the CLI (dist/util/cache/package/impl/redis.js, rediss://) with the node
# flags of the CLI. The wrapper itself makes the CA bundle and does the curl
# calls of the job API (GET repo-cache, PUT stats/log).
#
#   1. ca.crt is the test CA: curl and the depot-kv client complete the handshake.
#   2. ca.crt is another CA: both fail certificate verification.
#   3. no ca.crt: the wrapper stops with exit 80 before any connection.
#   4. without the wrapper, curl and node in the image fail: the image trust
#      store has no CA of a deployment.
set -euo pipefail

if [ "$#" -ne 1 ]; then echo "usage: dt01_tls.sh IMAGE" >&2; exit 2; fi
image="$1"
readonly VALKEY_IMAGE=docker.io/valkey/valkey:9.0.8@sha256:80def298b278d20a574e6b68d34e244c785f4600c7902fccd5f22c55743d5420
readonly NODE=/usr/local/renovate/node
# The OpenSSL verification codes of Node.js for a server certificate of an unknown CA.
readonly CERT_ERRORS='UNABLE_TO_VERIFY_LEAF_SIGNATURE|SELF_SIGNED_CERT_IN_CHAIN|UNABLE_TO_GET_ISSUER_CERT_LOCALLY'

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

work="$(mktemp -d)"
id="dt01-$$"
net="plumbline-$id"
cleanup() {
  docker rm -f "$id-jobapi" "$id-kv" > /dev/null 2>&1 || true
  docker network rm "$net" > /dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# ---------------------------------------------------------------- throwaway PKI
# The keys exist only in $work for this run; nothing prints them.
pki="$work/pki"
mkdir -p "$pki"
mkca() { # $1 name
  openssl req -x509 -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
    -subj "/CN=plumbline DT-01 test CA $1" \
    -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
    -keyout "$pki/$1.key" -out "$pki/$1.crt" 2> /dev/null
}
mkca test
mkca other
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=jobapi" \
  -keyout "$pki/tls.key" -out "$pki/tls.csr" 2> /dev/null
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:jobapi,DNS:depot-kv\n' > "$pki/leaf.ext"
openssl x509 -req -in "$pki/tls.csr" -CA "$pki/test.crt" -CAkey "$pki/test.key" -CAcreateserial \
  -days 1 -extfile "$pki/leaf.ext" -out "$pki/tls.crt" 2> /dev/null
mkdir -p "$work/tls"
cp "$pki/tls.crt" "$pki/tls.key" "$work/tls/"
cp "$pki/test.crt" "$work/tls/ca.crt"
# The servers run as other users than the host user.
chmod 0755 "$work" "$work/tls"
chmod 0644 "$work/tls/"*
kv_password="$(openssl rand -hex 16)"

# ---------------------------------------------------------------- servers
docker network create --internal "$net" > /dev/null

mkdir -p "$work/server"
cat > "$work/server/server.mjs" <<'JS'
// TLS test server for the job API paths of the wrapper (Spec 7.5). It logs one
// line for each request that passed the TLS handshake.
import fs from "node:fs";
import https from "node:https";
const srv = https.createServer(
  { cert: fs.readFileSync("/tls/tls.crt"), key: fs.readFileSync("/tls/tls.key") },
  (req, res) => {
    let n = 0;
    req.on("data", (c) => { n += c.length; });
    req.on("end", () => {
      console.log(`REQ ${req.method} ${req.url} ${n}`);
      res.statusCode = req.method === "GET" ? 404 : 204;
      res.end();
    });
  });
srv.on("tlsClientError", (err) => console.log(`TLSERR ${err.code || err.message}`));
srv.listen(8444, () => console.log("LISTEN"));
JS
chmod 0755 "$work/server"; chmod 0644 "$work/server/server.mjs"
docker run -d --name "$id-jobapi" --network "$net" --network-alias jobapi \
  -v "$work/tls:/tls:ro" -v "$work/server:/srv:ro" --entrypoint "$NODE" "$image" /srv/server.mjs > /dev/null
docker run -d --name "$id-kv" --network "$net" --network-alias depot-kv \
  -v "$work/tls:/tls:ro" "$VALKEY_IMAGE" valkey-server --port 0 --tls-port 6379 \
  --tls-cert-file /tls/tls.crt --tls-key-file /tls/tls.key --tls-ca-cert-file /tls/ca.crt \
  --tls-auth-clients no --save "" --appendonly no \
  --user default off --user plb-job-dt01 on ">$kv_password" "~dt01-*" "+@all" > /dev/null
ready() { # $1 container, $2 log text
  for _ in $(seq 1 100); do
    docker logs "$1" 2>&1 | grep -q "$2" && return 0
    sleep 0.1
  done
  echo "dt01_tls.sh: $1 did not start:"; docker logs "$1" 2>&1 | tail -n 20
  exit 1
}
ready "$id-jobapi" LISTEN
ready "$id-kv" "Ready to accept connections"

# ---------------------------------------------------------------- probe in place of the CLI
mkdir -p "$work/probe"
cat > "$work/probe/renovate" <<'SH'
#!/bin/bash
# DT-01 probe in the place of /usr/local/sbin/renovate. The wrapper has made the
# CA bundle and exported the CA names before it starts the CLI.
rc=0
# The node flags of the CLI (renovate/tools/docker/bin/renovate: --use-openssl-ca,
# which reads SSL_CERT_FILE), and the node default store with NODE_EXTRA_CA_CERTS.
# With another CA, the wrapper itself removes RENOVATE_REDIS_URL. The probe tries the client all the same.
echo "PROBE url: ${RENOVATE_REDIS_URL:+set}"
export RENOVATE_REDIS_URL="$(sed -n 's/^RENOVATE_REDIS_URL=//p' /plumbline/job/env)"
/usr/local/renovate/node --use-openssl-ca /probe/kv.mjs use-openssl-ca || rc=1
/usr/local/renovate/node /probe/kv.mjs node-default-ca || rc=1
mkdir -p "$(dirname "$LOG_FILE")"
echo '{"level":30,"msg":"DT-01 probe ended"}' >> "$LOG_FILE"
exit "$rc"
SH
cat > "$work/probe/kv.mjs" <<'JS'
// The depot-kv client of the CLI (renovate lib/util/cache/package/impl/redis.ts)
// against RENOVATE_REDIS_URL (rediss://): connect, write, read.
import { createRequire, syncBuiltinESMExports } from "node:module";
const mode = process.argv[2];
// Record the socket errors of the client (it retries and keeps them to itself).
const errors = new Set();
const tls = createRequire(import.meta.url)("node:tls");
const connect = tls.connect;
tls.connect = (...args) => {
  const socket = connect(...args);
  socket.on("error", (e) => errors.add(e.code ?? e.message));
  return socket;
};
syncBuiltinESMExports();
const timer = setTimeout(() => {
  console.log(`PROBE kv ${mode}: no connection in 10 s: ${[...errors].join(",")}`);
  process.exit(3);
}, 10000);
const { PackageCacheRedis } = await import("/usr/local/renovate/dist/util/cache/package/impl/redis.js");
try {
  const cache = await PackageCacheRedis.create(process.env.RENOVATE_REDIS_URL, "dt01-");
  await cache.writeRaw("ns", "key", "value", 60);
  const got = String(await cache.readRaw("ns", "key"));
  await cache.destroy();
  clearTimeout(timer);
  console.log(got === "value" ? `PROBE kv ${mode}: tls ok` : `PROBE kv ${mode}: read ${got}`);
  process.exit(got === "value" ? 0 : 1);
} catch (e) {
  console.log(`PROBE kv ${mode}: failed ${e.code ?? ""} ${e.message}`);
  process.exit(1);
}
JS
chmod 0755 "$work/probe" "$work/probe/renovate"; chmod 0644 "$work/probe/kv.mjs"

# ---------------------------------------------------------------- fake job Secret
secret() { # $1 directory, $2 CA file or "none"
  mkdir -p "$1"
  cat > "$1/env" <<EOF
LOG_LEVEL=debug
LOG_FILE=/tmp/plumbline/log.ndjson
RENOVATE_CONFIG_FILE=/plumbline/job/config.json
RENOVATE_REDIS_URL=rediss://plb-job-dt01:$kv_password@depot-kv:6379
PLUMBLINE_JOB_ID=0f8fad5b-d9cb-469f-a165-70867728950e
PLUMBLINE_REPO_CACHE_FILE=/tmp/renovate/cache/renovate/repository/github/coderpunch/plumbline-sandbox-a.json
PLUMBLINE_REPORT_FILE=/tmp/plumbline/report.json
PLUMBLINE_LOG_MAX_BYTES=1048576
PLUMBLINE_REPORT_MAX_BYTES=1048576
PLUMBLINE_CACHE_MAX_BYTES=1048576
PLUMBLINE_CACHE_RESTORE_TIMEOUT=30
PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=3
EOF
  echo '{"platform":"github"}' > "$1/config.json"
  openssl rand -hex 32 > "$1/job-token"
  printf '%s' https://jobapi:8444 > "$1/job-api"
  : > "$1/redact"
  [ "$2" = none ] || cp "$2" "$1/ca.crt"
  # Mode 0444 as in the job Secret volume (Spec 5.2.2).
  chmod 0755 "$1"; chmod 0444 "$1"/*
}

run_job() { # $1 Secret directory; sets rc and out
  rc=0
  out="$(docker run --rm --network "$net" --read-only \
    --tmpfs /tmp:exec,mode=1777 --tmpfs /opt/containerbase:mode=1777 \
    --security-opt no-new-privileges --cap-drop ALL \
    -e PLUMBLINE_JOB_DIR=/plumbline/job -v "$1:/plumbline/job:ro" \
    -v "$work/probe/renovate:/usr/local/sbin/renovate:ro" -v "$work/probe:/probe:ro" \
    --entrypoint /usr/local/sbin/renovate-entrypoint.sh "$image" /usr/local/sbin/plumbline-job 2>&1)" || rc=$?
  # DT01_VERBOSE=1 prints the job output (it has no secret: the test values are throwaway).
  if [ -n "${DT01_VERBOSE:-}" ]; then while IFS= read -r l; do echo "    | $l"; done <<< "$out"; fi
}
api_log() { docker logs "$id-jobapi" 2>&1; }
api_since() { # requests after the line count $1
  api_log | tail -n "+$(( $1 + 1 ))"
}
show() { echo "$out" | grep -E 'PROBE|plumbline|failed|error' | head -n 20 | sed 's/^/    /'; }

# 1. The test CA in ca.crt.
start "ca.crt is the test CA: curl of the wrapper and the depot-kv client complete the TLS handshake"
secret "$work/job-ok" "$pki/test.crt"
before="$(api_log | wc -l)"
run_job "$work/job-ok"
[ "$rc" -eq 0 ] || { fail "exit code $rc, want 0"; show; }
grep -q 'PROBE kv use-openssl-ca: tls ok' <<< "$out" || { fail "the depot-kv client with --use-openssl-ca did not connect"; show; }
grep -q 'PROBE kv node-default-ca: tls ok' <<< "$out" || { fail "the depot-kv client with NODE_EXTRA_CA_CERTS did not connect"; show; }
reqs="$(api_since "$before")"
grep -q '^REQ GET /job/v1/repo-cache ' <<< "$reqs" || fail "no GET /job/v1/repo-cache over TLS"
grep -q '^REQ PUT /job/v1/stats ' <<< "$reqs" || fail "no PUT /job/v1/stats over TLS"
grep -q '^REQ PUT /job/v1/log ' <<< "$reqs" || fail "no PUT /job/v1/log over TLS"
grep -q '^TLSERR' <<< "$reqs" && fail "the job API saw a TLS error: $(grep '^TLSERR' <<< "$reqs" | head -n1)"
grep -q 'failed with HTTP' <<< "$out" && fail "the wrapper reports a failed job API call"
grep -q 'depot-kv not reachable' <<< "$out" && fail "the wrapper found depot-kv not reachable"
grep -q 'PROBE url: set' <<< "$out" || fail "the CLI did not get RENOVATE_REDIS_URL"

# 2. Another CA in ca.crt: the handshake must fail for both clients.
start "ca.crt is another CA: curl and the depot-kv client fail the certificate check"
secret "$work/job-other" "$pki/other.crt"
before="$(api_log | wc -l)"
run_job "$work/job-other"
reqs="$(api_since "$before")"
grep -q '^REQ ' <<< "$reqs" && fail "the job API got a request: $(grep '^REQ ' <<< "$reqs" | head -n1)"
grep -q '^TLSERR' <<< "$reqs" || fail "the job API saw no failed handshake"
grep -q 'curl: (60) SSL certificate problem' <<< "$out" || { fail "the wrapper curl did not fail the certificate check"; show; }
grep -q 'repository cache GET failed with HTTP 000' <<< "$out" || { fail "the wrapper did not report the failed GET"; show; }
grep -q 'upload /job/v1/stats failed with HTTP 000' <<< "$out" || fail "the stats upload did not fail"
grep -q 'depot-kv not reachable' <<< "$out" || fail "the wrapper accepted the certificate of depot-kv"
grep -q 'PROBE url: set' <<< "$out" && fail "the CLI got RENOVATE_REDIS_URL"
for mode in use-openssl-ca node-default-ca; do
  grep -q "PROBE kv $mode: tls ok" <<< "$out" && fail "the depot-kv client ($mode) connected"
  grep -qE "PROBE kv $mode: no connection in 10 s: .*($CERT_ERRORS)" <<< "$out" \
    || { fail "the depot-kv client ($mode) did not fail the certificate check"; show; }
done
[ "$rc" -ne 0 ] || fail "exit code 0, want the failure of the probe"

# 3. No ca.crt: the wrapper refuses the job input (Spec 5.3.3, exit 80).
start "no ca.crt: the wrapper stops before any connection"
secret "$work/job-none" none
before="$(api_log | wc -l)"
run_job "$work/job-none"
[ "$rc" -eq 80 ] || fail "exit code $rc, want 80"
grep -q 'job input is not readable' <<< "$out" || fail "no input refusal line"
grep -q '^REQ \|^TLSERR' <<< "$(api_since "$before")" && fail "the job API got a connection"
grep -q 'PROBE' <<< "$out" && fail "the CLI ran"

# 4. The image alone trusts no CA of a deployment (ADR-027).
start "without the wrapper, curl and node of the image do not trust the test CA"
rc=0
out="$(docker run --rm --network "$net" --entrypoint curl "$image" -sS -o /dev/null https://jobapi:8444/ 2>&1)" || rc=$?
[ "$rc" -eq 60 ] || fail "curl exit code $rc, want 60 (certificate verification): $out"
for flags in "--use-openssl-ca" ""; do
  rc=0
  # shellcheck disable=SC2086 # $flags is one optional flag
  out="$(docker run --rm --network "$net" --entrypoint "$NODE" "$image" $flags -e '
    const tls = require("node:tls");
    const s = tls.connect({ host: "jobapi", port: 8444, servername: "jobapi" }, () => { console.log("connected"); process.exit(0); });
    s.on("error", (e) => { console.log(e.code); process.exit(1); });' 2>&1)" || rc=$?
  if ! { [ "$rc" -eq 1 ] && [[ "$out" =~ ^($CERT_ERRORS)$ ]]; }; then
    fail "node ${flags:-(default store)}: exit $rc, output $out, want a certificate verification error"
  fi
done

echo "dt01_tls.sh ($image): $tests tests, $failures failures"
[ "$failures" -eq 0 ]
