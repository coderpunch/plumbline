#!/bin/bash
# Shell test of the job wrapper images/job/plumbline-job.sh (Plumbline spec
# Sections 5.3.3, 5.3.4 and 5.16.5; KT-03 runs the same checks in kind). It
# runs the real wrapper with a fake renovate CLI, a fake validator, a fake
# curl and a temporary job directory, and checks the CA bundle, the exported
# names, the DAD wait, the uploads, the dry-run cache rule (Section 6.2), the
# mode validate and the exit codes.
#
# It changes /usr/local/sbin, /plumbline and /tmp. Thus it runs only in the
# disposable container of run.sh.
set -u

if [ "${PLUMBLINE_WRAPPER_TEST_IN_CONTAINER:-}" != 1 ]; then
  echo "wrapper_test.sh: run it with images/job/test/run.sh" >&2
  exit 2
fi

readonly WRAPPER=/src/job/plumbline-job.sh
readonly JOB=/plumbline/job
readonly WORK=/work
readonly CACHE_FILE=/tmp/renovate/cache/renovate/repository/github/coderpunch/h3xinfra-apps.json
readonly SYSTEM_BUNDLE=/etc/ssl/certs/ca-certificates.crt
readonly JOB_TOKEN=ghs_testjobtoken0123456789
readonly API_TOKEN=jobapitoken-0123456789abcdef
readonly SHORT=short7x

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
check() { # $1 description, rest: command
  local d="$1"; shift
  "$@" || fail "$d"
}

# ---------------------------------------------------------------- fakes
mkdir -p /fakebin
cat > /fakebin/curl <<'FAKE'
#!/bin/bash
# fake curl: records each call in /work/calls/NNN and answers from /work.
# With /work/curl.real, a GET is the real curl (a test server on 127.0.0.1). The test ca.crt
# is no valid PEM, so the real curl gets the system bundle.
if [ -f /work/curl.real ] && ! printf '%s\n' "$@" | grep -qx -- -T; then
  exec /usr/bin/curl --cacert /etc/ssl/certs/ca-certificates.crt "$@"
fi
out="" upload="" maxtime="" retry="" url="" headers=()
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -w) shift 2 ;;
    -T) upload="$2"; shift 2 ;;
    --max-time) maxtime="$2"; shift 2 ;;
    --retry) retry="$2"; shift 2 ;;
    --proto) shift 2 ;;
    -H) if [[ "$2" == @* ]]; then
          while IFS= read -r h || [ -n "$h" ]; do headers+=("$h"); done < "${2#@}"
        else headers+=("$2"); fi
        shift 2 ;;
    -sS|--retry-connrefused|--compressed) shift ;;
    -*) echo "fake curl: unknown option $1" >&2; exit 2 ;;
    *) url="$1"; shift ;;
  esac
done
path="/${url#https://*/}"
key="${path//\//_}"
method=GET
[ -n "$upload" ] && method=PUT
n=$(cat /work/calls.n 2>/dev/null || echo 0)
echo $((n + 1)) > /work/calls.n
{
  echo "method=$method"
  echo "url=$url"
  echo "maxtime=$maxtime"
  echo "retry=$retry"
  echo "SSL_CERT_FILE=${SSL_CERT_FILE:-}"
  echo "CURL_CA_BUNDLE=${CURL_CA_BUNDLE:-}"
  for h in "${headers[@]}"; do echo "header=$h"; done
} > "/work/calls/$(printf %03d "$n")"
[ -f /work/curl.sleep ] && sleep 30
# /work/sleep<key>: a PUT to that path hangs, so that a test can send SIGTERM during it.
if [ "$method" = PUT ] && [ -f "/work/sleep$key" ]; then touch /work/curl.hanging; sleep 30; fi
if [ "$method" = PUT ]; then
  cp "$upload" "/work/uploads/$key.gz"
  code=204
else
  code=404
  if [ -f /work/cache.response ]; then cp /work/cache.response "$out"; code=200; fi
fi
[ -f "/work/code$key" ] && code="$(cat "/work/code$key")"
# /work/codes<key>: one answer per PUT, the last line repeats.
if [ "$method" = PUT ] && [ -f "/work/codes$key" ]; then
  code="$(head -n 1 "/work/codes$key")"
  [ "$(wc -l < "/work/codes$key")" -gt 1 ] && sed -i 1d "/work/codes$key"
fi
printf '%s' "$code"
FAKE

cat > /fakebin/gzip <<'FAKE'
#!/bin/bash
# fake gzip: each run for a file over 1 MB adds a line to /work/gzip.runs. With /work/gzip.slow,
# each of these runs waits 2 s, so that a test can send SIGTERM to the process group during it
# (Section 5.3.3 step 7). The count shows a run that the signal stopped and the wrapper made again.
for a; do f="$a"; done
if [ "$(stat -c %s "$f" 2>/dev/null || echo 0)" -gt 1000000 ]; then
  echo "$*" >> /work/gzip.runs
  if [ -f /work/gzip.slow ]; then touch /work/gzip.started; sleep 2; fi
fi
exec /bin/gzip "$@"
FAKE

cat > /fakebin/sha256sum <<'FAKE'
#!/bin/bash
# fake sha256sum: with /work/sha.slow, a hash of the repository cache file after the CLI start
# waits 2 s, so that a test can send SIGTERM to the process group during it (Section 5.3.3 step 7).
for a; do f="$a"; done
if [ -f /work/sha.slow ] && [ -f /work/renovate.started ] && [ "$f" = "$CACHE_FILE" ]; then
  touch /work/sha.started; sleep 2
fi
exec /usr/bin/sha256sum "$@"
FAKE
sed -i "s|\$CACHE_FILE|$CACHE_FILE|g" /fakebin/sha256sum

cat > /usr/local/sbin/renovate <<'FAKE'
#!/bin/bash
# fake renovate CLI: records its environment and writes a log, a report and
# a changed repository cache, as /work/behavior says.
FAKE_EXIT=0 FAKE_SLEEP=0 FAKE_FINISHED=1 FAKE_CACHE=keep FAKE_LOG_BYTES=0 FAKE_REPORT_BYTES=0 FAKE_KILL=0
. /work/behavior
env | sort > /work/renovate.env
date +%s%3N > /work/renovate.started # the start time in ms (the DAD tests)
mkdir -p "$(dirname "$LOG_FILE")" /tmp/plumbline
echo "{\"level\":20,\"msg\":\"token ghs_testjobtoken0123456789 and short7x\"}" >> "$LOG_FILE"
if [ "$FAKE_LOG_BYTES" -gt 0 ]; then head -c "$FAKE_LOG_BYTES" /dev/zero | tr '\0' 'x' >> "$LOG_FILE"; echo >> "$LOG_FILE"; fi
[ -f /work/log.extra ] && cat /work/log.extra >> "$LOG_FILE"
echo '{"problems":[],"note":"jobapitoken-0123456789abcdef"}' > /tmp/plumbline/report.json
[ -f /work/report.extra ] && cat /work/report.extra >> /tmp/plumbline/report.json
if [ "$FAKE_REPORT_BYTES" -gt 0 ]; then head -c "$FAKE_REPORT_BYTES" /dev/zero | tr '\0' 'y' >> /tmp/plumbline/report.json; fi
if [ "$FAKE_CACHE" = change ]; then
  mkdir -p "$(dirname "$CACHE_FILE")"
  echo '{"revision":13,"repository":"coderpunch/h3xinfra-apps","payload":"new"}' > "$CACHE_FILE"
elif [ "$FAKE_CACHE" = big ]; then # over 1 MB: the fake gzip can be slow for it
  mkdir -p "$(dirname "$CACHE_FILE")"
  { printf '{"revision":13,"payload":"'; head -c 2000000 /dev/zero | tr '\0' 'c'; printf '"}\n'; } > "$CACHE_FILE"
fi
[ "$FAKE_KILL" = 1 ] && kill -KILL $$
if [ "$FAKE_SLEEP" -gt 0 ]; then sleep "$FAKE_SLEEP"; fi
[ "$FAKE_FINISHED" = 1 ] && echo '{"level":30,"msg":"Repository finished","result":"done"}' >> "$LOG_FILE"
exit "$FAKE_EXIT"
FAKE
sed -i "s|\$CACHE_FILE|$CACHE_FILE|g" /usr/local/sbin/renovate

cat > /fakebin/renovate-config-validator <<'FAKE'
#!/bin/bash
# fake validator: records its arguments and environment.
echo "$*" > /work/validator.args
env | sort > /work/validator.env
cat /work/validator.msg
exit "$(cat /work/validator.code)"
FAKE
chmod 0755 /fakebin/curl /fakebin/gzip /fakebin/sha256sum /fakebin/renovate-config-validator /usr/local/sbin/renovate

# ---------------------------------------------------------------- job input
CA_PEM='-----BEGIN CERTIFICATE-----
MIIBtestinternalCAofthedeployment
-----END CERTIFICATE-----'

write_env() { # the env key of a job of Section 5.2.4
  cat > "$JOB/env" <<EOF
LOG_LEVEL=info
LOG_FORMAT=json
LOG_FILE=/tmp/plumbline/log.ndjson
LOG_FILE_LEVEL=debug
LOG_CONTEXT=0f8fad5b-d9cb-469f-a165-70867728950e
RENOVATE_CONFIG_FILE=/plumbline/job/config.json
RENOVATE_REDIS_URL=rediss://plb-job-x:kvpassword0123456789@127.0.0.1:6390
URL_REPLACE_0_FROM=https://github.com/
URL_REPLACE_0_TO=https://depot-http.plumbline.svc:8443/m/github.com/
OSV_OFFLINE_DATABASE_URL=https://depot-http.plumbline.svc:8443/m/osv-offline.zip
RENOVATE_X_IGNORE_RE2=true
RENOVATE_NODE_OPTIONS=--max-old-space-size=3000
RENOVATE_NODE_ARGS=--report-on-fatalerror
PIP_INDEX_URL=https://pypi.example/simple
PLUMBLINE_JOB_ID=0f8fad5b-d9cb-469f-a165-70867728950e
PLUMBLINE_REPO_CACHE_FILE=$CACHE_FILE
PLUMBLINE_REPORT_FILE=/tmp/plumbline/report.json
PLUMBLINE_LOG_MAX_BYTES=134217728
PLUMBLINE_REPORT_MAX_BYTES=16777216
PLUMBLINE_CACHE_MAX_BYTES=33554432
PLUMBLINE_CACHE_RESTORE_TIMEOUT=45
PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=5
PLUMBLINE_DISK_WARN_THRESHOLD=70
PLUMBLINE_DISK_FILTERS=/dev/** ^overlay$
EOF
}

reset() { # $1 test name
  current="$1"
  tests=$((tests + 1))
  rm -rf "$WORK" /tmp/plumbline /tmp/home /tmp/renovate /tmp/plumbline-ca-bundle.crt "$JOB"
  mkdir -p "$WORK/calls" "$WORK/uploads" "$JOB"
  : > "$WORK/behavior"
  write_env
  echo '{"platform":"github","token":"ghs_testjobtoken0123456789"}' > "$JOB/config.json"
  printf '%s' "$API_TOKEN" > "$JOB/job-token"
  printf '%s' 'https://plumbline-api.plumbline.svc:8444' > "$JOB/job-api"
  printf '%s\n' "$CA_PEM" > "$JOB/ca.crt"
  printf '%s\n%s\n%s\n' "$JOB_TOKEN" "$SHORT" "$API_TOKEN" > "$JOB/redact"
  echo 'Config validated successfully' > "$WORK/validator.msg"
  echo 0 > "$WORK/validator.code"
  rm -f /dev/termination-log
}

run_wrapper() { # env assignments, then the wrapper; sets rc and keeps stdout in /work/stdout
  env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin PLUMBLINE_JOB_DIR="$JOB" "$@" \
    bash "$WRAPPER" > "$WORK/stdout" 2> "$WORK/stderr"
  rc=$?
}

call() { cat "$WORK/calls/$(printf %03d "$1")" 2>/dev/null; }
ncalls() { cat "$WORK/calls.n" 2>/dev/null || echo 0; }
renv() { grep -q "^$1\$" "$WORK/renovate.env"; }
renv_has() { grep -q "^$1=" "$WORK/renovate.env"; }
uploaded() { [ -f "$WORK/uploads/_job_v1_$1.gz" ]; }
upload_text() { gzip -dc "$WORK/uploads/_job_v1_$1.gz"; }
put_order() { local i out=""; for ((i = 0; i < $(ncalls); i++)); do
  out="$out $(call "$i" | sed -n 's|^url=https://[^/]*||p')"; done; echo "${out# }"; }
expect_rc() { [ "$rc" -eq "$1" ] || fail "exit code $rc, want $1 ($(tail -c 300 "$WORK/stdout"))"; }

# ---------------------------------------------------------------- tests

reset "job mode: exit 0, CA bundle, exported names, uploads"
echo "FAKE_CACHE=change" > "$WORK/behavior"
run_wrapper
expect_rc 0
expected_bundle="$WORK/bundle.expected"
{ cat "$SYSTEM_BUNDLE"; printf '\n'; cat "$JOB/ca.crt"; } > "$expected_bundle"
check "the CA bundle is the system bundle, a line feed and ca.crt" cmp -s /tmp/plumbline-ca-bundle.crt "$expected_bundle"
for n in SSL_CERT_FILE CURL_CA_BUNDLE GIT_SSL_CAINFO REQUESTS_CA_BUNDLE; do
  check "$n is the bundle" renv "$n=/tmp/plumbline-ca-bundle.crt"
done
check "NODE_EXTRA_CA_CERTS is ca.crt" renv "NODE_EXTRA_CA_CERTS=$JOB/ca.crt"
check "HOME is /tmp/home" renv "HOME=/tmp/home"
check "/tmp/home exists" test -d /tmp/home
for n in LOG_LEVEL=info LOG_FORMAT=json LOG_FILE=/tmp/plumbline/log.ndjson LOG_FILE_LEVEL=debug \
  RENOVATE_CONFIG_FILE=/plumbline/job/config.json URL_REPLACE_0_FROM=https://github.com/ \
  RENOVATE_X_IGNORE_RE2=true RENOVATE_NODE_ARGS=--report-on-fatalerror PIP_INDEX_URL=https://pypi.example/simple \
  RENOVATE_NODE_OPTIONS=--max-old-space-size=3000 NODE_OPTIONS=--max-old-space-size=3000; do
  check "the CLI has $n" renv "$n"
done
for n in PLUMBLINE_JOB_ID PLUMBLINE_REPO_CACHE_FILE PLUMBLINE_REPORT_FILE PLUMBLINE_LOG_MAX_BYTES PLUMBLINE_DISK_FILTERS; do
  renv_has "$n" && fail "the wrapper setting $n is exported"
done
renv_has RENOVATE_REDIS_URL && fail "RENOVATE_REDIS_URL stays although depot-kv is not reachable"
grep -q 'depot-kv not reachable, file cache in use' "$WORK/stdout" || fail "no line for the depot-kv check"
first="$(call 0)"
check "the first connection is the repository cache GET" grep -q '^method=GET' <<< "$first"
check "the first connection has SSL_CERT_FILE" grep -q '^SSL_CERT_FILE=/tmp/plumbline-ca-bundle.crt$' <<< "$first"
check "the first connection has CURL_CA_BUNDLE" grep -q '^CURL_CA_BUNDLE=/tmp/plumbline-ca-bundle.crt$' <<< "$first"
# Section 6.2 step 1: the timeout is depot.state.restoreTimeout (45 s in this env file).
check "the GET has --max-time of PLUMBLINE_CACHE_RESTORE_TIMEOUT" grep -q '^maxtime=45$' <<< "$first"
check "the GET has the job API token" grep -q "^header=Authorization: Bearer $API_TOKEN\$" <<< "$first"
order="$(put_order)"
[ "$order" = "/job/v1/repo-cache /job/v1/stats /job/v1/log /job/v1/report /job/v1/repo-cache" ] || fail "call order: $order"
for ((i = 1; i < $(ncalls); i++)); do
  c="$(call "$i")"
  # Section 5.3.3: each try ends at the shared upload deadline, 300 s after the start of step 7.
  mt="$(sed -n 's/^maxtime=//p' <<< "$c")"
  { [ -n "$mt" ] && [ "$mt" -le 300 ] && [ "$mt" -ge 290 ]; } || fail "upload $i has --max-time '$mt', not the time to the deadline"
  # The wrapper makes the new tries itself (Section 5.3.3), not curl.
  grep -q '^retry=$' <<< "$c" || fail "upload $i uses the curl --retry"
  grep -q '^header=Content-Encoding: gzip$' <<< "$c" || fail "upload $i has no gzip encoding"
  grep -q "^header=Authorization: Bearer $API_TOKEN\$" <<< "$c" || fail "upload $i has no token"
done
log="$(upload_text log)"
check "the log is redacted" grep -q 'token \*\*redacted\*\* and short7x' <<< "$log"
grep -q "$JOB_TOKEN" <<< "$log" && fail "the job token is in the uploaded log"
check "the report is redacted" grep -q '"note":"\*\*redacted\*\*"' <<< "$(upload_text report)"
sha_log="$(gzip -dc "$WORK/uploads/_job_v1_log.gz" | sha256sum | cut -d' ' -f1)"
check "the log upload has the SHA-256 of the decoded body" grep -q "^header=Plumbline-Content-SHA256: $sha_log\$" <<< "$(call 2)"
stats="$(upload_text stats)"
check "stats has exitCode 0 and sigterm false" grep -q '^{"exitCode":0,"sigterm":false,"disks":\[{"source":' <<< "$stats"
check "stats has /opt/containerbase" grep -q '"target":"/opt/containerbase"' <<< "$stats"
check "stats is JSON" /usr/local/renovate/node -e 'JSON.parse(require("fs").readFileSync(0, "utf8"))' <<< "$stats"
check "the changed cache goes up" uploaded repo-cache
grep -q '"msg":"plumbline-job"' "$WORK/stdout" && fail "a wrapper line has the wrong shape"

reset "job mode: an unchanged repository cache does not go up"
cache='{"revision":13,"repository":"coderpunch/h3xinfra-apps","payload":"old"}'
echo "$cache" > "$WORK/cache.response"
run_wrapper
expect_rc 0
check "the restored cache is at the local path" grep -qF "$cache" "$CACHE_FILE"
uploaded repo-cache && fail "an unchanged cache went up"
check "the wrapper logs the unchanged cache" grep -q 'repository cache did not change; no upload' "$WORK/stdout"

# Dry run (Section 6.2, Section 12.9.3; SP-17 checks the CLI on h3xinfra): a job of a pool with
# dryRun: full has the key in config.json. The CLI does not save the repository cache; it logs
# "DRY-RUN: Would save repository cache." instead. The wrapper has no dry-run branch: step 5 of
# Section 6.2 skips the upload because the file did not change, or because no file exists.
dry_run_job() { # config.json of a dryRun: full job (Section 5.4.1) and the dry-run line of the CLI
  echo '{"platform":"github","token":"ghs_testjobtoken0123456789","dryRun":"full"}' > "$JOB/config.json"
  echo '{"level":20,"msg":"DRY-RUN: Would save repository cache."}' > "$WORK/log.extra"
}

reset "job mode: dry run with a restored repository cache sends no cache upload (Section 6.2)"
dry_run_job
cache='{"revision":13,"repository":"coderpunch/h3xinfra-apps","payload":"restored"}'
echo "$cache" > "$WORK/cache.response"
run_wrapper
expect_rc 0
check "the CLI reads the config.json of the job" renv "RENOVATE_CONFIG_FILE=/plumbline/job/config.json"
check "config.json keeps dryRun full" grep -q '"dryRun":"full"' "$JOB/config.json"
check "the restored cache is at the local path" grep -qF "$cache" "$CACHE_FILE"
uploaded repo-cache && fail "a dry run uploaded the repository cache"
check "the wrapper logs the unchanged cache" grep -q 'repository cache did not change; no upload' "$WORK/stdout"
check "the log of the dry run goes up" grep -q 'DRY-RUN: Would save repository cache.' <<< "$(upload_text log)"
check "the report goes up" uploaded report
check "stats go up" uploaded stats
[ "$(put_order)" = "/job/v1/repo-cache /job/v1/stats /job/v1/log /job/v1/report" ] || fail "call order: $(put_order)"

reset "job mode: dry run without a stored repository cache sends no cache upload (Section 6.2)"
dry_run_job
run_wrapper
expect_rc 0
check "the cache GET was made" grep -q '^method=GET' <<< "$(call 0)"
[ -e "$CACHE_FILE" ] && fail "a repository cache file exists after a dry run without a stored copy"
uploaded repo-cache && fail "a dry run without a stored copy uploaded a repository cache"
grep -q 'repository cache GET failed' "$WORK/stdout" && fail "a 404 of the cache GET is logged as a failure"
check "the log of the dry run goes up" grep -q 'DRY-RUN: Would save repository cache.' <<< "$(upload_text log)"
[ "$(put_order)" = "/job/v1/repo-cache /job/v1/stats /job/v1/log /job/v1/report" ] || fail "call order: $(put_order)"

reset "job mode: the exit code of the CLI; no cache upload without Repository finished"
printf 'FAKE_EXIT=3\nFAKE_FINISHED=0\nFAKE_CACHE=change\n' > "$WORK/behavior"
run_wrapper
expect_rc 3
uploaded repo-cache && fail "the cache went up after exit 3 without Repository finished"
check "the log goes up" uploaded log
check "stats has exitCode 3" grep -q '"exitCode":3,' <<< "$(upload_text stats)"

reset "job mode: exit 3 with Repository finished uploads the cache"
printf 'FAKE_EXIT=3\nFAKE_CACHE=change\n' > "$WORK/behavior"
run_wrapper
expect_rc 3
check "the cache goes up after a Repository finished line" uploaded repo-cache

reset "job mode: 128 + N when a signal stops the CLI"
printf 'FAKE_KILL=1\n' > "$WORK/behavior"
run_wrapper
expect_rc 137

reset "job mode: a failed upload is logged and the run continues"
echo 400 > "$WORK/code_job_v1_log"
run_wrapper
expect_rc 0
check "the failure is logged" grep -q 'upload /job/v1/log failed with HTTP 400 after 1 tries' "$WORK/stdout"
check "the report still goes up" uploaded report
[ "$(put_order | grep -o /job/v1/log | wc -l)" -eq 1 ] || fail "a 400 answer got a new try"

reset "job mode: 5xx, 429 and 408 get a new try after 2 s, 4 s and 8 s (Section 5.3.3)"
printf '503\n429\n408\n204\n' > "$WORK/codes_job_v1_log"
t0="$(date +%s)"
run_wrapper
expect_rc 0
[ "$(put_order | grep -o /job/v1/log | wc -l)" -eq 4 ] || fail "the log upload has not 4 tries: $(put_order)"
[ $(($(date +%s) - t0)) -ge 14 ] || fail "the pauses are shorter than 2 + 4 + 8 s"
grep -q 'upload /job/v1/log failed' "$WORK/stdout" && fail "a failure is logged after a good try"

reset "job mode: the repository cache has at most PLUMBLINE_CACHE_UPLOAD_ATTEMPTS tries (Section 6.2 step 6)"
sed -i 's/^PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=.*/PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=2/' "$JOB/env"
echo "FAKE_CACHE=change" > "$WORK/behavior"
echo 503 > "$WORK/codes_job_v1_repo-cache"
run_wrapper
expect_rc 0
[ "$(put_order | grep -o '/job/v1/repo-cache' | wc -l)" -eq 3 ] || fail "not 1 GET and 2 cache uploads: $(put_order)"
check "the failure is logged" grep -q 'upload /job/v1/repo-cache failed with HTTP 503 after 2 tries' "$WORK/stdout"

reset "job mode: the upload deadline (Section 5.3.3, fake clock)"
if out="$(bash /src/job/test/upload_test.sh "$WRAPPER" 2>&1)"; then :; else fail "upload_test.sh: $out"; fi

reset "job mode: size caps"
sed -i 's/^PLUMBLINE_LOG_MAX_BYTES=.*/PLUMBLINE_LOG_MAX_BYTES=1000/; s/^PLUMBLINE_REPORT_MAX_BYTES=.*/PLUMBLINE_REPORT_MAX_BYTES=1000/' "$JOB/env"
printf 'FAKE_LOG_BYTES=5000\nFAKE_REPORT_BYTES=5000\n' > "$WORK/behavior"
run_wrapper
expect_rc 0
# The last 1000 bytes start inside the line of 5000 x; the kept end starts after its line feed.
check "a large log keeps its end from the first whole line" \
  test "$(upload_text log)" = '{"level":30,"msg":"Repository finished","result":"done"}'
check "a cut log has Plumbline-Truncated" grep -q '^header=Plumbline-Truncated: true$' <<< "$(call 2)"
uploaded report && fail "a report over the cap went up"
check "the skipped report is logged" grep -q 'upload /job/v1/report skipped: over the size cap' "$WORK/stdout"

reset "job mode: a cut inside a secret value uploads no part of it (Section 5.3.3 step 7, Section 5.11.3)"
sed -i 's/^PLUMBLINE_LOG_MAX_BYTES=.*/PLUMBLINE_LOG_MAX_BYTES=1000/' "$JOB/env"
printf 'FAKE_FINISHED=0\n' > "$WORK/behavior"
# The token has 26 bytes. The last 1000 bytes of the log start 10 bytes into it:
# 16 bytes of the token, '"}', a line feed, 980 bytes of z and a line feed.
filler="$(head -c 980 /dev/zero | tr '\0' 'z')"
printf '{"msg":"a tool printed %s"}\n%s\n' "$JOB_TOKEN" "$filler" > "$WORK/log.extra"
run_wrapper
expect_rc 0
log="$(upload_text log)"
check "the cut log is the whole lines after the cut" test "$log" = "$filler"
grep -q 'token0123456789' <<< "$log" && fail "a part of the job token is in the uploaded log"
check "a cut log has Plumbline-Truncated" grep -q '^header=Plumbline-Truncated: true$' <<< "$(call 2)"

reset "job mode: the redaction of 8-byte values keeps a cut log at or under the cap"
sed -i 's/^PLUMBLINE_LOG_MAX_BYTES=.*/PLUMBLINE_LOG_MAX_BYTES=1000/' "$JOB/env"
printf 'FAKE_FINISHED=0\n' > "$WORK/behavior"
printf 'secret08\n' >> "$JOB/redact"
line="$(printf 'secret08%.0s' $(seq 10))"
redacted_line="$(printf '**redacted**%.0s' $(seq 10))"
for _ in $(seq 40); do echo "$line"; done > "$WORK/log.extra"
run_wrapper
expect_rc 0
upload_text log > "$WORK/log.up"
check "the redacted log is at or under the cap" test "$(wc -c < "$WORK/log.up")" -le 1000
check "the redacted log keeps whole lines to the end" test "$(sort -u "$WORK/log.up")" = "$redacted_line"
check "the redacted log is not empty" test "$(wc -l < "$WORK/log.up")" -ge 1
grep -q 'secret08' "$WORK/log.up" && fail "an 8-byte value is in the uploaded log"
check "a cut log has Plumbline-Truncated" grep -q '^header=Plumbline-Truncated: true$' <<< "$(call 2)"

reset "job mode: a redact value that is a part of a longer value leaves no part of the longer one"
# Spec 11.3.2 rule 10: the redact list has the secrets in key order, so the shorter value can come first.
printf 'tok-12345678\ntok-12345678-second-part-secret\n' >> "$JOB/redact"
echo '{"msg":"a tool printed tok-12345678-second-part-secret and tok-12345678"}' > "$WORK/log.extra"
run_wrapper
expect_rc 0
log="$(upload_text log)"
check "both values are redacted" grep -q 'printed \*\*redacted\*\* and \*\*redacted\*\*"' <<< "$log"
grep -q 'second-part-secret' <<< "$log" && fail "a part of the longer value is in the uploaded log"

reset "job mode: a report that the redaction makes larger than the cap does not go up"
sed -i 's/^PLUMBLINE_REPORT_MAX_BYTES=.*/PLUMBLINE_REPORT_MAX_BYTES=1000/' "$JOB/env"
printf 'secret08\n' >> "$JOB/redact"
printf 'secret08%.0s' $(seq 100) > "$WORK/report.extra"
run_wrapper
expect_rc 0
check "the report is at or under the cap before the redaction" test "$(wc -c < /tmp/plumbline/report.json)" -le 1000
uploaded report && fail "a report over the cap after the redaction went up"
check "the skipped report is logged" grep -q 'upload /job/v1/report skipped: over the size cap' "$WORK/stdout"

reset "job mode: a cut log without a whole line does not go up"
sed -i 's/^PLUMBLINE_LOG_MAX_BYTES=.*/PLUMBLINE_LOG_MAX_BYTES=1000/' "$JOB/env"
printf 'FAKE_FINISHED=0\n' > "$WORK/behavior"
head -c 5000 /dev/zero | tr '\0' 'q' > "$WORK/log.extra"
run_wrapper
expect_rc 0
uploaded log && fail "a cut log without a whole line went up"
check "the skipped log is logged" grep -q 'upload /job/v1/log skipped: no whole line in the kept end' "$WORK/stdout"

# Step 3 with a fake depot-kv: TLS with a certificate of ca.crt, or of another CA, and the answers
# of Valkey. "full" is the answer at maxclients, "silent" accepts TCP and never answers.
kv_certs() { # /work/kv: ca.crt and a certificate for 127.0.0.1
  mkdir -p "$WORK/kv"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj "/CN=test CA" \
    -keyout "$WORK/kv/ca.key" -out "$WORK/kv/ca.crt" 2>/dev/null
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=depot-kv" \
    -keyout "$WORK/kv/tls.key" -out "$WORK/kv/tls.csr" 2>/dev/null
  openssl x509 -req -in "$WORK/kv/tls.csr" -CA "$WORK/kv/ca.crt" -CAkey "$WORK/kv/ca.key" -days 1 \
    -extfile <(echo "subjectAltName=IP:127.0.0.1") -out "$WORK/kv/tls.crt" 2>/dev/null
}
kv_run() { # $1 mode of the fake depot-kv; runs the wrapper with it
  kv_certs
  [ "$1" = other-ca ] || cp "$WORK/kv/ca.crt" "$JOB/ca.crt"
  /usr/local/renovate/node -e '
    const fs = require("fs"), [mode, dir] = process.argv.slice(1);
    const want = "AUTH plb-job-x kvpassword0123456789\r\nPING\r\n";
    const serve = (s) => {
      s.on("error", () => {});
      if (mode === "full") return s.end("-ERR max number of clients reached\r\n");
      let got = "";
      s.on("data", (d) => {
        got += d;
        if (got.length < want.length) return;
        if (got !== want) return s.end("-ERR unknown command\r\n");
        if (mode === "wrongpass") return s.write("-WRONGPASS invalid username-password pair or user is disabled.\r\n-NOAUTH Authentication required.\r\n");
        s.write("+OK\r\n");
        setTimeout(() => s.write("+PONG\r\n"), 100); // two packets
      });
    };
    const server = mode === "silent" ? require("net").createServer(() => {}) :
      require("tls").createServer({ key: fs.readFileSync(dir + "/tls.key"), cert: fs.readFileSync(dir + "/tls.crt") }, serve);
    server.on("tlsClientError", () => {});
    server.listen(6390, "127.0.0.1", () => fs.writeFileSync(dir + "/ready", ""));' "$1" "$WORK/kv" &
  local listener=$! t0
  for _ in $(seq 100); do [ -f "$WORK/kv/ready" ] && break; sleep 0.1; done
  t0=$(date +%s)
  run_wrapper
  took=$(($(date +%s) - t0))
  kill "$listener" 2>/dev/null; wait "$listener" 2>/dev/null
}

reset "job mode: depot-kv answers: RENOVATE_REDIS_URL stays"
kv_run ok
expect_rc 0
check "the CLI has RENOVATE_REDIS_URL" renv "RENOVATE_REDIS_URL=rediss://plb-job-x:kvpassword0123456789@127.0.0.1:6390"
grep -q 'depot-kv not reachable' "$WORK/stdout" && fail "a line for a depot-kv that answers"

for mode in full wrongpass silent other-ca; do
  reset "job mode: depot-kv accepts TCP but does not serve the job ($mode): file cache"
  kv_run "$mode"
  expect_rc 0
  renv_has RENOVATE_REDIS_URL && fail "RENOVATE_REDIS_URL stays"
  check "the wrapper logs the check" grep -q 'depot-kv not reachable, file cache in use' "$WORK/stdout"
  grep -q 'kvpassword' "$WORK/stdout" "$WORK/stderr" && fail "the password is in the output"
  [ "$took" -le 8 ] || fail "the check took $took s"
done

reset "job mode: without PLUMBLINE_REPO_CACHE_FILE no cache GET and no cache upload"
sed -i '/^PLUMBLINE_REPO_CACHE_FILE=/d' "$JOB/env"
echo "FAKE_CACHE=change" > "$WORK/behavior"
run_wrapper
expect_rc 0
order="$(put_order)"
[ "$order" = "/job/v1/stats /job/v1/log /job/v1/report" ] || fail "call order: $order"

reset "job mode: SIGTERM during the CLI gives 143, the partial log and no cache"
printf 'FAKE_SLEEP=30\nFAKE_CACHE=change\n' > "$WORK/behavior"
setsid env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin PLUMBLINE_JOB_DIR="$JOB" \
  bash "$WRAPPER" > "$WORK/stdout" 2>&1 &
wpid=$!
for _ in $(seq 100); do [ -f "$WORK/renovate.started" ] && break; sleep 0.1; done
sleep 0.2
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
check "stats has sigterm true" grep -q '"sigterm":true' <<< "$(upload_text stats)"
check "the partial log goes up" uploaded log
uploaded repo-cache && fail "the cache went up after SIGTERM"

# dumb-init sends SIGTERM to the whole process group (Section 5.3.3), so also to the helpers
# of step 7. They must not stop: a cut gzip stream gets 400 and no new try, and a stopped
# redaction skips the log. The uploads go on until 20 s after the signal.
start_group() { # starts the wrapper as the leader of its own process group; sets wpid
  setsid env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin PLUMBLINE_JOB_DIR="$JOB" \
    bash "$WRAPPER" > "$WORK/stdout" 2>&1 &
  wpid=$!
}

reset "job mode: SIGTERM of the group during the gzip of the log keeps a whole log (Section 5.3.3 step 7)"
printf 'FAKE_LOG_BYTES=2000000\n' > "$WORK/behavior"
touch "$WORK/gzip.slow"
start_group
for _ in $(seq 400); do [ -f "$WORK/gzip.started" ] && break; sleep 0.05; done
check "the gzip of the log started" test -f "$WORK/gzip.started"
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
check "the log goes up" uploaded log
check "the log is a whole gzip stream" gzip -t "$WORK/uploads/_job_v1_log.gz"
check "the log is whole" test "$(upload_text log | wc -c)" -gt 2000000
check "the report goes up after the signal" uploaded report
grep -q 'upload /job/v1/log' "$WORK/stdout" && fail "a warning for the log upload: $(grep 'upload /job/v1/log' "$WORK/stdout")"
# The signal must not stop the gzip: a stopped gzip that the wrapper made again would pass the
# checks above, so the count of the compressions of the log must be 1.
check "the signal did not stop the gzip of the log (1 compression, not a second one)" \
  test "$(grep -c -- '-c' "$WORK/gzip.runs" 2>/dev/null)" -eq 1

reset "job mode: SIGTERM of the group during the redaction of the log keeps the redacted log (Section 5.3.3 step 7)"
printf 'FAKE_LOG_BYTES=60000000\n' > "$WORK/behavior"
start_group
node_seen=0
for _ in $(seq 1200); do
  for p in /proc/[0-9]*; do
    # argv[0] of the redaction; a read with a builtin, so the search does not find itself
    if { IFS= read -r -d '' a0 < "$p/cmdline"; } 2>/dev/null && [ "$a0" = /usr/local/renovate/node ]; then node_seen=1; break; fi
  done
  [ "$node_seen" -eq 1 ] && break
  sleep 0.05
done
check "the redaction of the log started" test "$node_seen" -eq 1
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
check "the log goes up" uploaded log
check "the log is a whole gzip stream" gzip -t "$WORK/uploads/_job_v1_log.gz"
check "the uploaded log is redacted" grep -q 'token \*\*redacted\*\* and short7x' <<< "$(upload_text log | head -c 300)"
grep -q 'the redaction failed' "$WORK/stdout" && fail "the redaction stopped at the SIGTERM of the group"

# The cache goes up never after SIGTERM (Section 5.3.3 step 7, Section 6.2 step 4, Section 7.5).
# A SIGTERM that comes during the cache step stops it: no new try and no try after the signal.
cache_puts() { grep -l '^method=PUT' "$WORK"/calls/* 2>/dev/null | xargs -r grep -l '^url=.*/job/v1/repo-cache$' | wc -l; }

reset "job mode: SIGTERM during the preparation of the repository cache sends no cache PUT (Section 5.3.3 step 7)"
printf 'FAKE_CACHE=big\n' > "$WORK/behavior"
touch "$WORK/gzip.slow"
start_group
for _ in $(seq 400); do [ -f "$WORK/gzip.started" ] && break; sleep 0.05; done
check "the gzip of the cache started" test -f "$WORK/gzip.started"
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
[ "$(cache_puts)" -eq 0 ] || fail "$(cache_puts) cache PUTs after SIGTERM: $(put_order)"
check "the wrapper logs the stopped cache upload" grep -q 'upload /job/v1/repo-cache stopped: SIGTERM after 0 tries' "$WORK/stdout"

reset "job mode: SIGTERM during the hash of the repository cache sends no cache PUT (Section 5.3.3 step 7)"
echo '{"revision":12,"repository":"coderpunch/h3xinfra-apps","payload":"old"}' > "$WORK/cache.response"
printf 'FAKE_CACHE=change\n' > "$WORK/behavior"
touch "$WORK/sha.slow"
start_group
for _ in $(seq 400); do [ -f "$WORK/sha.started" ] && break; sleep 0.05; done
check "the hash of the cache started" test -f "$WORK/sha.started"
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
[ "$(cache_puts)" -eq 0 ] || fail "$(cache_puts) cache PUTs after SIGTERM: $(put_order)"
check "the wrapper logs the stopped cache upload" grep -q 'upload /job/v1/repo-cache stopped: SIGTERM' "$WORK/stdout"

reset "job mode: SIGTERM during a cache PUT gives no new try (Section 5.3.3 step 7)"
printf 'FAKE_CACHE=change\n' > "$WORK/behavior"
touch "$WORK/sleep_job_v1_repo-cache"
start_group
for _ in $(seq 400); do [ -f "$WORK/curl.hanging" ] && break; sleep 0.05; done
check "the cache PUT started" test -f "$WORK/curl.hanging"
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
[ "$(cache_puts)" -eq 1 ] || fail "$(cache_puts) cache PUTs, want only the one that the signal stopped: $(put_order)"
check "the wrapper logs the stopped cache upload" grep -q 'upload /job/v1/repo-cache stopped: SIGTERM after 1 tries' "$WORK/stdout"

reset "job mode: a SIGTERM between the check of step 5 and the CLI start stops the CLI (Section 5.3.3 step 5)"
# dumb-init sends the SIGTERM of the group once. If it comes after the check of step 5 and before
# the fork, the CLI does not get it. The window is a few builtins wide, so the test runs the
# commands of step 5 after the check with term=1: the state after such a SIGTERM. The CLI and its
# child (the launcher starts Node.js as a child; here sleep 37) must stop at once, not at the
# SIGKILL at the end of the grace period.
printf 'FAKE_SLEEP=37\n' > "$WORK/behavior"
step5="$(sed -n '/^# 5\. Run the CLI/,/^# 6\. Measure/p' "$WRAPPER" | sed '1,/SIGTERM before the CLI start/d; $d')"
trapline="$(grep -m1 "^trap '" "$WRAPPER")"
check "the test found the commands of step 5" grep -q '/usr/local/sbin/renovate &' <<< "$step5"
t0="$(date +%s%3N)"
setsid env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin LOG_FILE=/tmp/plumbline/log.ndjson bash -c \
  "$trapline"$'\nterm=1 term_at=$SECONDS\n'"$step5"$'\necho "$rc" > /work/step5.rc' > "$WORK/stdout" 2>&1 &
wpid=$!
wait "$wpid"
t1="$(date +%s%3N)"
check "the CLI stops at once" test "$((t1 - t0))" -lt 10000
check "the CLI ends with 143" test "$(cat "$WORK/step5.rc" 2>/dev/null)" = 143
orphan=0
for p in /proc/[0-9]*; do
  if { { IFS= read -r -d '' a0 && IFS= read -r -d '' a1; } < "$p/cmdline"; } 2>/dev/null && [ "$a0" = sleep ] && [ "$a1" = 37 ]; then
    orphan=1; kill "${p#/proc/}" 2>/dev/null
  fi
done
[ "$orphan" -eq 0 ] || fail "the child of the CLI runs on after the CLI stopped"

reset "job mode: the repository cache GET ends at PLUMBLINE_CACHE_RESTORE_TIMEOUT with its new tries (Section 5.3.3 step 4, Section 6.2)"
# A server that takes the connection and never answers. curl applies --max-time to each of
# its tries; the GET with all its tries must end at the restore timeout, and the run starts cold.
sed -i 's/^PLUMBLINE_CACHE_RESTORE_TIMEOUT=.*/PLUMBLINE_CACHE_RESTORE_TIMEOUT=2/' "$JOB/env"
/usr/local/renovate/node -e 'require("net").createServer(() => {}).listen(6391, "127.0.0.1")' &
listener=$!
for _ in $(seq 50); do (: > /dev/tcp/127.0.0.1/6391) 2>/dev/null && break; sleep 0.1; done
printf '%s' 'https://127.0.0.1:6391' > "$JOB/job-api"
touch "$WORK/curl.real"
t0="$(date +%s%3N)"
run_wrapper
kill "$listener" 2>/dev/null; wait "$listener" 2>/dev/null
expect_rc 0
started="$(cat "$WORK/renovate.started" 2>/dev/null || echo 0)"
check "the CLI starts within the restore timeout of 2 s" test "$((started - t0))" -lt 4000
check "the wrapper warns that the run starts cold" \
  grep -q 'repository cache GET failed with HTTP 000; the run starts cold' "$WORK/stdout"

reset "job mode: SIGTERM before the CLI start gives 143 and no upload"
touch "$WORK/curl.sleep"
setsid env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin PLUMBLINE_JOB_DIR="$JOB" \
  bash "$WRAPPER" > "$WORK/stdout" 2>&1 &
wpid=$!
for _ in $(seq 100); do [ -f "$WORK/calls/000" ] && break; sleep 0.1; done
sleep 0.2
kill -TERM -- "-$wpid"
wait "$wpid"
rc=$?
expect_rc 143
[ -f "$WORK/renovate.started" ] && fail "the CLI started after SIGTERM"
[ "$(ncalls)" -eq 1 ] || fail "$(ncalls) calls, want only the cache GET"
check "the wrapper logs the early SIGTERM" grep -q 'SIGTERM before the CLI start' "$WORK/stdout"

# IPv6 DAD (Section 5.3.3 step 2, KT-03): the wrapper waits until no address
# of /proc/net/if_inet6 has the flag IFA_F_TENTATIVE (0x40), at most 10 s,
# then warns and goes on. The wrapper keeps its fixed path (Section 5.3.4).
# Design choice: the test does not make a tentative address in the kernel
# (a kernel with ipv6.disable=1 has no /proc/net/if_inet6, and the base image
# has no ip tool). It writes the file in the kernel format instead: the
# wrapper reads it with a redirection of its own shell, so it runs as PID 1
# of a new PID and mount namespace, where /proc/1/net is /work/procnet.
write_inet6() { # $1 flags of the two addresses of eth0 (2 hex digits); lo is permanent (0x80)
  { printf '00000000000000000000000000000001 01 80 10 80       lo\n'
    printf 'fe80000000000000a8bbccfffedd0001 02 40 20 %s     eth0\n' "$1"
    printf '20010db8000000000000000000000001 02 40 00 %s     eth0\n' "$1"; } > /work/procnet/.new
  mv /work/procnet/.new /work/procnet/if_inet6
}
run_wrapper_dad() { # sets rc, t0 (ms) and started (ms, the CLI start)
  t0="$(date +%s%3N)"
  unshare --pid --fork --mount --mount-proc bash -c \
    'mount --bind /work/procnet /proc/1/net && exec env -i PATH=/fakebin:/usr/local/sbin:/usr/bin:/bin PLUMBLINE_JOB_DIR="$1" bash "$2"' \
    _ "$JOB" "$WRAPPER" > "$WORK/stdout" 2> "$WORK/stderr"
  rc=$?
  started="$(cat "$WORK/renovate.started" 2>/dev/null || echo 0)"
}
dad_warning='"level":40,"msg":"an IPv6 address is still tentative after 10 s"'

reset "DAD: no tentative address, no wait"
mkdir -p /work/procnet
write_inet6 80
run_wrapper_dad
expect_rc 0
check "the CLI starts within 3 s" test "$((started - t0))" -lt 3000
grep -qF "$dad_warning" "$WORK/stdout" && fail "a DAD warning without a tentative address"

reset "DAD: the wrapper waits until the tentative addresses are ready"
mkdir -p /work/procnet
write_inet6 40
( sleep 1; date +%s%3N > /work/dad.ready; write_inet6 80 ) &
run_wrapper_dad
wait
expect_rc 0
check "the CLI starts after DAD ends" test "$started" -ge "$(cat /work/dad.ready)"
check "the CLI starts within 5 s" test "$((started - t0))" -lt 5000
grep -qF "$dad_warning" "$WORK/stdout" && fail "a DAD warning, although DAD ended after 1 s"

reset "DAD: still tentative after 10 s gives a warning and the CLI runs"
mkdir -p /work/procnet
write_inet6 40
run_wrapper_dad
expect_rc 0
check "the wrapper warns after 10 s" grep -qF "$dad_warning" "$WORK/stdout"
check "the wait is at least 10 s" test "$((started - t0))" -ge 10000
check "the wait is not much more than 10 s" test "$((started - t0))" -lt 13000
check "the CLI ran" uploaded log

# Exit code 80: the job input is not usable (Section 5.3.3).
bad_input() { # $1 name, $2 command that breaks the input, rest: env of the wrapper
  local name="$1" breaker="$2"; shift 2
  reset "exit 80: $name"
  eval "$breaker"
  run_wrapper "$@"
  expect_rc 80
  [ -f "$WORK/renovate.started" ] && fail "the CLI started"
  [ "$(ncalls)" -eq 0 ] || fail "the wrapper made $(ncalls) calls"
}
bad_input "a line without =" 'echo "NOEQUALS" >> "$JOB/env"'
bad_input "SSL_CERT_FILE is not on the allowlist" 'echo "SSL_CERT_FILE=/evil.crt" >> "$JOB/env"'
bad_input "NODE_EXTRA_CA_CERTS is not on the allowlist" 'echo "NODE_EXTRA_CA_CERTS=/evil.crt" >> "$JOB/env"'
bad_input "an unknown PLUMBLINE name" 'echo "PLUMBLINE_JOB_DIR=/elsewhere" >> "$JOB/env"'
bad_input "a name of a server" 'echo "GITHUB_APP_PRIVATE_KEY=x" >> "$JOB/env"'
bad_input "the env file is absent" 'rm "$JOB/env"'
bad_input "ca.crt is absent" 'rm "$JOB/ca.crt"'
bad_input "job-token is absent" 'rm "$JOB/job-token"'
bad_input "PLUMBLINE_JOB_ID is absent" 'sed -i "/^PLUMBLINE_JOB_ID=/d" "$JOB/env"'
bad_input "LOG_FILE is absent" 'sed -i "/^LOG_FILE=/d" "$JOB/env"'
bad_input "PLUMBLINE_MODE is not job or validate" ':' PLUMBLINE_MODE=bogus
bad_input "PLUMBLINE_CACHE_RESTORE_TIMEOUT is absent" 'sed -i "/^PLUMBLINE_CACHE_RESTORE_TIMEOUT=/d" "$JOB/env"'
bad_input "PLUMBLINE_CACHE_UPLOAD_ATTEMPTS is 0" 'sed -i "s/^PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=.*/PLUMBLINE_CACHE_UPLOAD_ATTEMPTS=0/" "$JOB/env"'

reset "mode job by name"
run_wrapper PLUMBLINE_MODE=job
expect_rc 0

# Mode validate (Section 5.16.5).
reset "validate: exit 1 with the message"
rm "$JOB/env" "$JOB/job-token" "$JOB/job-api" "$JOB/ca.crt" "$JOB/redact"
{ head -c 5000 /dev/zero | tr '\0' 'a'; echo; echo 'ERROR: Config validation failed: hostRules'; } > "$WORK/validator.msg"
echo 1 > "$WORK/validator.code"
run_wrapper PLUMBLINE_MODE=validate
expect_rc 1
check "the output is on stdout" grep -q 'ERROR: Config validation failed: hostRules' "$WORK/stdout"
check "the termination message is the last 4096 bytes" test "$(wc -c < /dev/termination-log)" -eq 4096
check "the termination message has the end" grep -q 'Config validation failed: hostRules' /dev/termination-log
check "the validator runs with --strict" grep -qx -- '--strict' "$WORK/validator.args"
check "RENOVATE_CONFIG_FILE is config.json" grep -qx "RENOVATE_CONFIG_FILE=$JOB/config.json" "$WORK/validator.env"
check "LOG_LEVEL is info" grep -qx 'LOG_LEVEL=info' "$WORK/validator.env"
check "HOME is /tmp/home" grep -qx 'HOME=/tmp/home' "$WORK/validator.env"
[ "$(ncalls)" -eq 0 ] || fail "validate made $(ncalls) calls"
[ -f "$WORK/renovate.started" ] && fail "validate started the CLI"

reset "validate: exit 0"
run_wrapper PLUMBLINE_MODE=validate
expect_rc 0
check "the message is the validator output" grep -qx 'Config validated successfully' /dev/termination-log

reset "validate: another exit code passes through"
echo 99 > "$WORK/validator.code"
run_wrapper PLUMBLINE_MODE=validate
expect_rc 99

reset "validate: exit 80 without config.json"
rm "$JOB/config.json"
run_wrapper PLUMBLINE_MODE=validate
expect_rc 80

echo "wrapper_test.sh: $tests tests, $failures failures"
[ "$failures" -eq 0 ]
