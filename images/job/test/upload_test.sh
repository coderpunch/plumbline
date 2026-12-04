#!/bin/bash
# Test of the uploads of the job wrapper (Plumbline spec Section 5.3.3, step 7): the shared
# upload deadline, the new tries and their pauses. It runs the functions of step 7 of the
# wrapper with a fake curl that answers from a list of HTTP codes. The fake sleep moves the
# bash clock SECONDS and does not wait. wrapper_test.sh runs it: upload_test.sh <wrapper>
set -u
script="$(realpath "$1")"
dir="$(mktemp -d)" && cd "$dir" || exit 1
trap 'rm -rf "$dir"' EXIT
fails=0
fail() { echo "FAIL: $*"; fails=$((fails + 1)); }
funcs="$(sed -n '/^# 7\. Upload the results/,/^put \/job\/v1\/stats/p' "$script" | sed '$d')"
case_run() { # $1 name, $2 codes (space list, last repeats), $3 tries arg, $4 term ("" or seconds before the step)
  local name="$1"
  (
    set -u
    tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
    WORK="$tmp"; JOB_DIR="$tmp"; JOB_API=https://api.test; : > "$tmp/job-token"; : > "$tmp/redact"
    echo '{"a":1}' > "$tmp/f"
    say() { echo "SAY $*" >> "$tmp/log"; }
    auth() { echo "Authorization: Bearer x"; }
    sleep() { echo "SLEEP $1" >> "$tmp/log"; SECONDS=$((SECONDS + $1)); }
    read -ra codes <<< "$2"
    echo 0 > "$tmp/n"
    curl() {
      local mt="" a
      while [ $# -gt 0 ]; do a="$1"; shift; [ "$a" = --max-time ] && mt="$1"; done
      local n; n="$(cat "$tmp/n")"; echo $((n + 1)) > "$tmp/n"
      local c="${codes[n]:-${codes[-1]}}"
      echo "CURL at=$SECONDS left_at=$left_at max=$mt code=$c" >> "$tmp/log"
      printf '%s' "$c"; [ "$c" = 000 ] && return 28; return 0
    }
    SECONDS=1000
    term=0 term_at=0
    if [ -n "$4" ]; then term=1 term_at=$((SECONDS - $4)); fi
    eval "$funcs"
    # SECONDS also moves with the real clock, so a real second can pass between the read of
    # upload_left and the read of the fake curl. The check uses the clock value that
    # upload_left read (left_at); the fake curl records both values.
    left_at=-1
    eval "real_$(declare -f upload_left)"
    upload_left() { left_at=$SECONDS; real_upload_left; }
    if [ -n "$3" ]; then put /job/v1/x "$tmp/f" 65536 "" "$3"; else put /job/v1/x "$tmp/f" 65536; fi
    cat "$tmp/log"
  ) > "out.$name"
}
check() { # $1 name, $2 want curl count, $3 want last say pattern ("" = no say), $4 max end second (relative)
  local calls; calls="$(grep -c '^CURL' "out.$1")"
  [ "$calls" -eq "$2" ] || fail "$1: $calls tries, want $2"
  if [ -n "$3" ]; then grep -q -- "^SAY 40 upload .*$3" "out.$1" || fail "$1: no warning '$3'"; else ! grep -q '^SAY' "out.$1" || fail "$1: a warning"; fi
  # no try starts after the deadline, and no try may run past it; max-time comes from the clock
  # read just before the try (no pause between, at most one real second of the clock)
  while read -r _ at lat max _; do
    at="${at#at=}"; lat="${lat#left_at=}"; max="${max#max=}"
    [ "$lat" -ge 0 ] && [ $((at - lat)) -le 1 ] || fail "$1: a try at $at with a max-time computed at $lat"
    [ $((lat - 1000 + max)) -le "$4" ] || fail "$1: a try at $lat with max-time $max passes the deadline $4"
  done < <(grep '^CURL' "out.$1")
}
case_run ok "200" "" ""; check ok 1 "" 300
case_run transient "503 000 429 408 200" "" ""; check transient 5 "" 300
grep -q 'SLEEP 2' out.transient && grep -q 'SLEEP 4' out.transient && grep -q 'SLEEP 8' out.transient && grep -q 'SLEEP 15' out.transient \
  || fail "transient: back-off is not 2, 4, 8, 15"
case_run refused "400" "" ""; check refused 1 "/job/v1/x failed with HTTP 400 after 1 tries" 300
case_run conflict "409" "" ""; check conflict 1 "failed with HTTP 409" 300
case_run digest "422" "" ""; check digest 1 "failed with HTTP 422" 300
case_run outage "000" "" ""; check outage "$(grep -c '^CURL' out.outage)" "failed with HTTP 000" 300
[ "$(grep -c '^CURL' out.outage)" -ge 20 ] || fail "outage: only $(grep -c '^CURL' out.outage) tries in 300 s"
case_run cache "503" 3 ""; check cache 3 "failed with HTTP 503 after 3 tries" 300
case_run sigterm "503" "" 0; check sigterm "$(grep -c '^CURL' out.sigterm)" "failed with HTTP 503" 20
case_run lateterm "503" "" 25; check lateterm 0 "failed with HTTP 000 after 0 tries" 0
[ "$fails" -eq 0 ] && echo "PASS upload_test" || { echo "$fails failures"; exit 1; }
