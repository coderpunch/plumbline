#!/bin/bash
# /usr/local/sbin/plumbline-job: the wrapper of one Plumbline job (Plumbline spec Section 5.3).
# It runs as user 12021 under dumb-init (renovate-entrypoint.sh -> docker-entrypoint.sh).
set -u

readonly JOB_DIR="${PLUMBLINE_JOB_DIR:?PLUMBLINE_JOB_DIR is not set}"
readonly WORK=/tmp/plumbline
readonly EXPORT_RE='^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$'
readonly SETTING_RE='^PLUMBLINE_(JOB_ID|REPO_CACHE_FILE|REPORT_FILE|LOG_MAX_BYTES|REPORT_MAX_BYTES|CACHE_MAX_BYTES|CACHE_RESTORE_TIMEOUT|CACHE_UPLOAD_ATTEMPTS|DISK_WARN_THRESHOLD|DISK_FILTERS)$'

# One JSON line on stdout in the bunyan shape of the CLI (30 info, 40 warn, 50 error).
say() { printf '{"name":"plumbline-job","level":%d,"msg":"%s","time":"%s"}\n' "$1" "$2" "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)"; }

# dumb-init sends SIGTERM to the process group. The trap only records it and its time, at every step.
term=0 term_at=0
trap 'if [ "$term" -eq 0 ]; then term_at=$SECONDS; fi; term=1' TERM

# 0. HOME on the writable work disk (the root file system is read-only). Then the mode.
export HOME=/tmp/home
mkdir -p "$HOME" "$WORK"
readonly MODE="${PLUMBLINE_MODE:-job}"
if [ "$MODE" = validate ]; then
  # Configuration check (Section 5.16): no env file, no token, no network, no upload.
  [ -r "$JOB_DIR/config.json" ] || { say 50 "job input is not readable"; exit 80; }
  RENOVATE_CONFIG_FILE="$JOB_DIR/config.json" LOG_LEVEL=info \
    renovate-config-validator --strict > "$WORK/validate.out" 2>&1
  rc=$?
  cat "$WORK/validate.out"
  { tail -c 4096 "$WORK/validate.out" > /dev/termination-log; } 2>/dev/null
  [ "$term" -eq 1 ] && exit 143
  exit "$rc"
elif [ "$MODE" != job ]; then
  say 50 "PLUMBLINE_MODE is not job or validate"; exit 80
fi

# 1. Read the job input. Export only allowlisted names.
if [ ! -r "$JOB_DIR/env" ] || [ ! -r "$JOB_DIR/config.json" ] || [ ! -r "$JOB_DIR/job-token" ] || \
   [ ! -r "$JOB_DIR/job-api" ] || [ ! -r "$JOB_DIR/ca.crt" ]; then
  say 50 "job input is not readable"; exit 80
fi
while IFS= read -r line || [ -n "$line" ]; do
  [ -z "$line" ] && continue
  case "$line" in *=*) ;; *) say 50 "job env line has no ="; exit 80 ;; esac
  name="${line%%=*}"
  value="${line#*=}"
  if [[ "$name" =~ $EXPORT_RE ]]; then
    export "$name=$value"
  elif [[ "$name" =~ $SETTING_RE ]]; then
    printf -v "$name" '%s' "$value"
  else
    say 50 "job env name is not allowed"; exit 80
  fi
done < "$JOB_DIR/env"
for v in PLUMBLINE_JOB_ID PLUMBLINE_REPORT_FILE PLUMBLINE_LOG_MAX_BYTES \
         PLUMBLINE_REPORT_MAX_BYTES PLUMBLINE_CACHE_MAX_BYTES LOG_FILE; do
  [ -n "${!v:-}" ] || { say 50 "job setting $v is absent"; exit 80; }
done
JOB_API="$(cat "$JOB_DIR/job-api")"
readonly JOB_API
auth() { printf 'Authorization: Bearer %s\n' "$(cat "$JOB_DIR/job-token")"; }
mkdir -p "$WORK"

# 1b. CA bundle, before the first connection (ADR-027): the public CAs of the image
#     plus the internal CA of the deployment from the job Secret. The env file cannot
#     set these five names, because they are not on the allowlist.
readonly CA_BUNDLE=/tmp/plumbline-ca-bundle.crt
{ cat /etc/ssl/certs/ca-certificates.crt; printf '\n'; cat "$JOB_DIR/ca.crt"; } > "$CA_BUNDLE" \
  || { say 50 "CA bundle is not written"; exit 80; }
export SSL_CERT_FILE="$CA_BUNDLE" CURL_CA_BUNDLE="$CA_BUNDLE"
export GIT_SSL_CAINFO="$CA_BUNDLE" REQUESTS_CA_BUNDLE="$CA_BUNDLE"
export NODE_EXTRA_CA_CERTS="$JOB_DIR/ca.crt"

# 2. Wait for the end of IPv6 DAD (IFA_F_TENTATIVE = 0x40), at most 10 s.
dad_wait() {
  local i addr idx plen scope flags dev busy
  [ -r /proc/net/if_inet6 ] || return 0
  for ((i = 0; i < 100; i++)); do
    busy=0
    while read -r addr idx plen scope flags dev; do
      if (( 0x$flags & 0x40 )); then busy=1; fi
    done < /proc/net/if_inet6
    [ "$busy" -eq 0 ] && return 0
    sleep 0.1
  done
  say 40 "an IPv6 address is still tentative after 10 s"
}
dad_wait

# 3. Check depot-kv: TLS, the login of this job and one PING, in 2 s. Without the right answer,
#    the CLI uses its file cache (Section 6.8): with the URL, it would try to connect for ever.
#    A server that refuses the client still accepts the TCP connection, so TCP alone says nothing.
kv_answers() {
  timeout --foreground 10 /usr/local/renovate/node -e '
    const url = new URL(process.env.RENOVATE_REDIS_URL);
    const [user, password] = [url.username, url.password].map(decodeURIComponent);
    setTimeout(() => process.exit(1), 2000);
    let answer = "";
    const socket = require("tls").connect({ host: url.hostname, port: url.port }, () =>
      socket.write(`AUTH ${user} ${password}\r\nPING\r\n`));
    socket.on("data", (d) => { if ((answer += d) === "+OK\r\n+PONG\r\n") process.exit(0); });
    socket.on("error", () => process.exit(1)).on("close", () => process.exit(1));' 2>/dev/null
}
if [ -n "${RENOVATE_REDIS_URL:-}" ] && ! kv_answers; then
  unset RENOVATE_REDIS_URL
  say 40 "plumbline: depot-kv not reachable, file cache in use"
fi

# 4. Get the repository cache, if the pool uses depot-state. HTTP 404 means that no cache exists.
# depot.state.restoreTimeout and depot.state.uploadAttempts (Section 6.2 steps 1 and 6)
# come with the cache file; the image has no own default.
restored_sha=""
if [ -n "${PLUMBLINE_REPO_CACHE_FILE:-}" ]; then
  [[ "${PLUMBLINE_CACHE_RESTORE_TIMEOUT:-}" =~ ^[0-9]+(\.[0-9]+)?$ ]] && \
    [[ "${PLUMBLINE_CACHE_UPLOAD_ATTEMPTS:-}" =~ ^[1-9][0-9]*$ ]] || \
    { say 50 "job settings of the repository cache are absent or not valid"; exit 80; }
  # The time limit is for the GET with its new tries: curl applies --max-time to each try.
  code="$(timeout --foreground "$PLUMBLINE_CACHE_RESTORE_TIMEOUT" \
    curl -sS --proto '=https' --max-time "$PLUMBLINE_CACHE_RESTORE_TIMEOUT" --retry 2 --retry-connrefused --compressed \
    -H @<(auth) -o "$WORK/cache.in" -w '%{http_code}' "$JOB_API/job/v1/repo-cache")" || code=000
  case "$code" in
    200) mkdir -p "$(dirname "$PLUMBLINE_REPO_CACHE_FILE")" && mv "$WORK/cache.in" "$PLUMBLINE_REPO_CACHE_FILE"
         restored_sha="$(sha256sum "$PLUMBLINE_REPO_CACHE_FILE" | cut -d' ' -f1)" ;;
    404) rm -f "$WORK/cache.in" ;;
    *)   rm -f "$WORK/cache.in"; say 40 "repository cache GET failed with HTTP $code; the run starts cold" ;;
  esac
fi

# 5. Run the CLI, unless SIGTERM came first. The CLI also gets the SIGTERM of the group.
#    RENOVATE_NODE_OPTIONS replaces NODE_OPTIONS for the CLI only (EE-070).
if [ "$term" -eq 1 ]; then say 40 "SIGTERM before the CLI start"; exit 143; fi
if [ -n "${RENOVATE_NODE_OPTIONS:-}" ]; then
  NODE_OPTIONS="$RENOVATE_NODE_OPTIONS" /usr/local/sbin/renovate &
else
  /usr/local/sbin/renovate &
fi
pid=$!
# A SIGTERM after the check above and before the fork reached the group before the CLI existed.
# Send it again to the whole group: the launcher runs Node.js as its child. The trap records it again.
if [ "$term" -eq 1 ]; then kill -TERM 0 2>/dev/null; fi
rc=0
wait "$pid" || rc=$?
while [ "$rc" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
  rc=0
  wait "$pid" || rc=$?
done

# 6. Measure the two work disks and warn above the threshold (EE-068, U-52).
#    A filter that starts with ^ is a regular expression; other filters are globs.
read -ra filters <<< "${PLUMBLINE_DISK_FILTERS:-}"
disks=""
while read -r src tgt size used pcent; do
  pct="${pcent%\%}"
  disks="${disks:+$disks,}{\"source\":\"$src\",\"target\":\"$tgt\",\"sizeBytes\":$size,\"usedBytes\":$used,\"usedPercent\":$pct}"
  match=0
  for f in "${filters[@]}"; do
    if [[ "$f" == ^* ]]; then [[ "$src" =~ $f ]] && match=1; else [[ "$src" == $f ]] && match=1; fi
  done
  if [ "$match" -eq 1 ] && [ "${PLUMBLINE_DISK_WARN_THRESHOLD:-0}" -gt 0 ] && [ "$pct" -gt "$PLUMBLINE_DISK_WARN_THRESHOLD" ]; then
    say 40 "disk use of $tgt is $pct percent, over $PLUMBLINE_DISK_WARN_THRESHOLD percent"
  fi
done < <(df --output=source,target,size,used,pcent -B1 /tmp /opt/containerbase | tail -n +2)
sig=false; [ "$term" -eq 1 ] && sig=true
printf '{"exitCode":%d,"sigterm":%s,"disks":[%s]}\n' "$rc" "$sig" "$disks" > "$WORK/stats.json"

# 7. Upload the results with size caps. The job API applies the same caps. The uploads share one
#    deadline: 300 s after the start of this step, or 20 s after SIGTERM if that is earlier.
readonly UPLOAD_END=$((SECONDS + 300))
upload_left() { # sets left to the seconds until the shared deadline of the uploads (no subshell)
  local end="$UPLOAD_END"
  if [ "$term" -eq 1 ] && [ $((term_at + 20)) -lt "$end" ]; then end=$((term_at + 20)); fi
  left=$((end - SECONDS))
}
# dumb-init sends SIGTERM to the whole process group, and a helper that it stops leaves a cut
# file (a cut gzip stream gets HTTP 400 and no new try). So the helpers that make the body run
# in a subshell that ignores SIGTERM, and Node.js, which resets that at its start, in its own
# session. wait returns at the signal, so the trap records its time at once.
shielded() { # $@ a function or a command; returns its exit code
  local pid rc=0
  ( trap '' TERM; "$@" ) &
  pid=$!
  wait "$pid" || rc=$?
  while [ "$rc" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
    rc=0
    wait "$pid" || rc=$?
  done
  return "$rc"
}
# redact replaces each line of the Secret key redact with **redacted**, the text of the CLI.
# Node.js is the runtime of the CLI in the image (renovate/tools/docker/Dockerfile:L99-L102).
redact() { # $1 file, changed in place
  [ -s "$JOB_DIR/redact" ] || return 0
  setsid -w /usr/local/renovate/node -e '
    const fs = require("fs");
    // Longest first: a value that is a part of a longer value must not cut the longer one.
    const values = fs.readFileSync(process.argv[1], "utf8").split("\n").filter((v) => v.length >= 8)
      .sort((a, b) => b.length - a.length);
    let text = fs.readFileSync(process.argv[2], "utf8");
    for (const v of values) text = text.split(v).join("**redacted**");
    fs.writeFileSync(process.argv[2], text);' "$JOB_DIR/redact" "$1"
}
prepare() { # $1 API path, $2 file, $3 cap in bytes, $4 options. It writes put.gz and put.sha.
             # Exit 0: ready; 3: ready and cut (Plumbline-Truncated); 4: skipped, with a warning;
             # 5: a helper failed.
  local path="$1" file="$2" cap="$3" opts="$4" size trunc=0
  size="$(stat -c %s "$file")" || return 5
  # A cut can fall inside a line and inside a redact value. No value holds a line feed,
  # so the kept end starts after the first line feed: it holds no part of a cut value.
  if [ "$size" -gt "$cap" ]; then
    if [[ "$opts" != *" tail "* ]]; then say 40 "upload $path skipped: over the size cap"; return 4; fi
    tail -c "$cap" "$file" | tail -n +2 > "$WORK/put.raw"
    [ "${PIPESTATUS[*]}" = "0 0" ] || return 5
    trunc=1
  else
    cp "$file" "$WORK/put.raw" || return 5
  fi
  if [[ "$opts" == *" redact "* ]] && ! redact "$WORK/put.raw"; then
    say 40 "upload $path skipped: the redaction failed"; return 4
  fi
  # **redacted** is longer than a value of 8 to 11 bytes: the redacted text can pass the cap.
  size="$(stat -c %s "$WORK/put.raw")" || return 5
  if [ "$size" -gt "$cap" ]; then
    if [[ "$opts" != *" tail "* ]]; then say 40 "upload $path skipped: over the size cap"; return 4; fi
    tail -c "$cap" "$WORK/put.raw" | tail -n +2 > "$WORK/put.cut"
    [ "${PIPESTATUS[*]}" = "0 0" ] && mv "$WORK/put.cut" "$WORK/put.raw" || return 5
    trunc=1
  fi
  if [ ! -s "$WORK/put.raw" ]; then say 40 "upload $path skipped: no whole line in the kept end"; return 4; fi
  sha256sum "$WORK/put.raw" | cut -d' ' -f1 > "$WORK/put.sha"
  [ "${PIPESTATUS[*]}" = "0 0" ] || return 5
  gzip -c "$WORK/put.raw" > "$WORK/put.gz" && gzip -t "$WORK/put.gz" || return 5
  return $((trunc * 3))
}
put() { # $1 API path, $2 file, $3 cap in bytes, $4 options: "tail" keeps the end of a large file, "redact",
         # "noterm" makes no try after SIGTERM; $5 tries (default 0: no limit but the deadline). Only
         # a timeout, a connection error and 408/429/5xx get a new try, after 2 s, 4 s, 8 s, then each 15 s.
  local path="$1" file="$2" cap="$3" opts=" ${4:-} " tries="${5:-0}" sha left try=0 pause=2 code=000 prep made=0 extra=()
  [ -s "$file" ] || return 0
  # A failed preparation (a helper that failed or was stopped) runs again once.
  while prep=0; shielded prepare "$path" "$file" "$cap" "$opts" || prep=$?; [ "$prep" -ne 0 ] && [ "$prep" -ne 3 ]; do
    made=$((made + 1))
    upload_left
    if [ "$prep" -eq 4 ] || [ "$made" -ge 2 ] || [ "$left" -le 0 ]; then
      rm -f "$WORK/put.raw" "$WORK/put.cut" "$WORK/put.sha" "$WORK/put.gz"
      [ "$prep" -eq 4 ] || say 40 "upload $path skipped: the preparation of the file failed"
      return 0
    fi
  done
  [ "$prep" -eq 3 ] && extra=(-H 'Plumbline-Truncated: true')
  read -r sha < "$WORK/put.sha"
  while upload_left; [ "$left" -gt 0 ]; do
    if [[ "$opts" == *" noterm "* ]] && [ "$term" -eq 1 ]; then code=sigterm; break; fi
    try=$((try + 1))
    code="$(curl -sS --proto '=https' --max-time "$left" \
      -H @<(auth) -H 'Content-Type: application/octet-stream' -H 'Content-Encoding: gzip' \
      -H "Plumbline-Content-SHA256: $sha" "${extra[@]}" \
      -T "$WORK/put.gz" -o /dev/null -w '%{http_code}' "$JOB_API$path")" || code=000
    case "$code" in 2??) break ;; 000|408|429|5??) ;; *) break ;; esac
    { [ "$tries" -eq 0 ] || [ "$try" -lt "$tries" ]; } && upload_left && [ "$left" -gt "$pause" ] || break
    sleep "$pause"
    pause=$((pause < 8 ? pause * 2 : 15))
  done
  rm -f "$WORK/put.raw" "$WORK/put.sha" "$WORK/put.gz"
  case "$code" in
    2??) ;;
    sigterm) say 40 "upload $path stopped: SIGTERM after $try tries" ;;
    *) say 40 "upload $path failed with HTTP $code after $try tries" ;;
  esac
}
put /job/v1/stats "$WORK/stats.json" 65536
put /job/v1/log "$LOG_FILE" "$PLUMBLINE_LOG_MAX_BYTES" "tail redact"
put /job/v1/report "$PLUMBLINE_REPORT_FILE" "$PLUMBLINE_REPORT_MAX_BYTES" redact
# The cache never goes up after SIGTERM: the hash runs shielded (a stopped hash would look like a
# change), and put with noterm makes no try after the signal, also no new try after a stopped curl.
cache_sha() { sha256sum "$PLUMBLINE_REPO_CACHE_FILE" | cut -d' ' -f1 > "$WORK/cache.sha"; [ "${PIPESTATUS[*]}" = "0 0" ]; }
if [ -n "${PLUMBLINE_REPO_CACHE_FILE:-}" ] && [ -s "$PLUMBLINE_REPO_CACHE_FILE" ] && [ "$term" -eq 0 ] && \
   { [ "$rc" -eq 0 ] || grep -q '"msg":"Repository finished"' "$LOG_FILE" 2>/dev/null; }; then
  if ! shielded cache_sha || ! read -r now < "$WORK/cache.sha"; then
    say 40 "upload /job/v1/repo-cache skipped: the hash of the file failed"
  elif [ "$now" = "$restored_sha" ]; then
    say 30 "repository cache did not change; no upload"
  else
    put /job/v1/repo-cache "$PLUMBLINE_REPO_CACHE_FILE" "$PLUMBLINE_CACHE_MAX_BYTES" noterm "$PLUMBLINE_CACHE_UPLOAD_ATTEMPTS"
  fi
fi

# 8. Exit with the code of the CLI, or with 143 after SIGTERM.
[ "$term" -eq 1 ] && exit 143
exit "$rc"
