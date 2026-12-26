#!/bin/bash
# Check of the manual depot-kv purge of the runbook (Plumbline spec Section
# 10.10.16, step 2; support for test ET-19 of Section 13.2; Section 6.2,
# Section 6.5). It runs the shell part of the runbook command, as the spec
# writes it, against the pinned Valkey image with the configuration and the
# admin ACL line of Section 6.2:
#
#   1. The admin password goes in on stdin into VALKEYCLI_AUTH: it is not on a
#      command line, and valkey-cli prints no password warning.
#   2. Only the keys of the prefix plb:DOMAIN_ID: go, also the ones whose names
#      a shell cannot pass on (spaces, quotes, a line end, 1 MiB);
#      plb:DOMAIN_ID.cs<hex>: and plb:DOMAIN_IDx: stay.
#   3. The admin user needs no command outside its ACL line (ACL LOG is empty).
#
# Usage: images/test/kv_runbook.sh  (VALKEY_IMAGE in the environment replaces
# the pin of images/test/dt01_tls.sh)
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
pin="$(sed -n 's/^readonly VALKEY_IMAGE=//p' "$here/dt01_tls.sh")"
image="${VALKEY_IMAGE:-$pin}"
spec_ops="$root/docs/specification/10-operations.md"
spec_depot="$root/docs/specification/06-depot.md"

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

work="$(mktemp -d)"
id="kvrunbook-$$"
cleanup() {
  docker rm -f "$id" > /dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# ---------------------------------------------------------------- the runbook text
# The shell part of the bash block of Section 10.10.16: the text between
# "sh -c '" and the closing quote.
body="$(sed -n '/^### 10.10.16/,/^### 10.10.17/p' "$spec_ops" \
  | sed -n "/sh -c '\$/,/'\$/p" | sed -e "1d" -e "s/'\$//")"
if [ -z "$body" ] || ! grep -q 'VALKEYCLI_AUTH' <<< "$body"; then
  echo "kv_runbook.sh: no runbook command in Section 10.10.16"; exit 1
fi
admin_acl="$(sed -n 's/^user plumbline-admin on #<sha256 of the admin password> //p' "$spec_depot")"
[ -n "$admin_acl" ] || { echo "kv_runbook.sh: no admin ACL line in Section 6.2"; exit 1; }

# ---------------------------------------------------------------- throwaway PKI and server
# The keys and the passwords exist only in $work for this run.
tls="$work/tls"
mkdir -p "$tls"
openssl req -x509 -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj "/CN=plumbline kv_runbook CA" -addext basicConstraints=critical,CA:TRUE \
  -addext keyUsage=critical,keyCertSign,cRLSign -keyout "$work/ca.key" -out "$tls/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=depot-kv" \
  -keyout "$tls/tls.key" -out "$work/tls.csr" 2> /dev/null
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:depot-kv,DNS:localhost,IP:127.0.0.1\n' > "$work/leaf.ext"
openssl x509 -req -in "$work/tls.csr" -CA "$tls/ca.crt" -CAkey "$work/ca.key" -CAcreateserial \
  -days 1 -extfile "$work/leaf.ext" -out "$tls/tls.crt" 2> /dev/null
admin_pw="$(openssl rand -hex 32)"
seed_pw="$(openssl rand -hex 32)"
admin_hash="$(printf '%s' "$admin_pw" | sha256sum | cut -d' ' -f1)"
cat > "$tls/valkey.conf" <<EOF
port 0
tls-port 6379
tls-cert-file /tls/tls.crt
tls-key-file /tls/tls.key
tls-ca-cert-file /tls/ca.crt
tls-auth-clients no
save ""
maxmemory 64mb
maxmemory-policy allkeys-lru
maxmemory-eviction-tenacity 40
maxmemory-clients 128mb
maxclients 500
proto-max-bulk-len 16mb
acllog-max-len 128
rename-command HELLO ""
activedefrag yes
active-defrag-ignore-bytes 50mb
active-defrag-threshold-lower 5
active-defrag-threshold-upper 25
active-defrag-cycle-min 5
active-defrag-cycle-max 75
aclfile /tls/users.acl
EOF
# The two user lines of Section 6.2, and a user of this test that writes the
# keys and reads ACL LOG. The ACL log is on for this, unlike in Section 6.2.
{
  echo "user default off"
  echo "user plumbline-admin on #$admin_hash $admin_acl"
  echo "user seed on #$(printf '%s' "$seed_pw" | sha256sum | cut -d' ' -f1) ~plb:* resetchannels -@all +set +acl|log"
} > "$tls/users.acl"
chmod 0755 "$work" "$tls"; chmod 0644 "$tls"/*
docker run -d --name "$id" --network none -v "$tls:/tls:ro" "$image" valkey-server /tls/valkey.conf > /dev/null
for _ in $(seq 1 100); do
  docker logs "$id" 2>&1 | grep -q "Ready to accept connections" && break
  sleep 0.1
done
docker logs "$id" 2>&1 | grep -q "Ready to accept connections" || { echo "kv_runbook.sh: Valkey did not start"; docker logs "$id"; exit 1; }

# kv USER PASSWORD ARGS...: valkey-cli in the container; the password goes in
# through the environment of docker exec, never as an argument.
kv() {
  local user="$1" pw="$2"; shift 2
  docker exec -i -e VALKEYCLI_AUTH="$pw" "$id" valkey-cli --tls --cacert /tls/ca.crt --user "$user" "$@"
}
seed() { # $1 prefix, $2 count
  local i
  for i in $(seq 1 "$2"); do echo "SET ${1}datasource-npm:cache-provider-k$i v"; done | kv seed "$seed_pw" > /dev/null
}
seed "plb:rb:" 2500
seed "plb:rb.cs0123456789ab:" 3
seed "plb:rbx:" 3
count() { kv plumbline-admin "$admin_pw" --scan --pattern "$1" | wc -l; }
[ "$(count 'plb:rb:*')" -eq 2500 ] || { echo "kv_runbook.sh: the seed wrote $(count 'plb:rb:*') keys, want 2500"; exit 1; }
{
  printf '%s\n' 'SET "plb:rb:a b \" '"'"' \\ \n plb:rbx:x" v'
  echo "SET plb:rb:$(head -c 1048576 /dev/zero | tr '\0' k) v"
} | kv seed "$seed_pw" > /dev/null

# ---------------------------------------------------------------- the runbook command
start "runbook purge of plb:rb: with the password on stdin"
cmd="$(sed -e 's#CA_FILE#/tls/ca.crt#g' -e 's#DOMAIN_ID#rb#g' <<< "$body")"
grep -q "$admin_pw" <<< "$cmd" && fail "the password is in the command text"
rc=0
out="$(printf '%s\n' "$admin_pw" | docker exec -i "$id" sh -c "$cmd" 2>&1)" || rc=$?
[ "$rc" -eq 0 ] || fail "exit code $rc: $out"
[ "$out" = 2502 ] || fail "the command printed ${out:0:300}, want 2502 deleted keys"
grep -qi 'password' <<< "$out" && fail "valkey-cli printed a password warning: $out"
grep -q "$admin_pw" <<< "$out" && fail "the output holds the password"

start "only the keys of the prefix are gone"
[ "$(count 'plb:rb:*')" -eq 0 ] || fail "$(count 'plb:rb:*') keys of plb:rb: are left"
[ "$(count 'plb:rb.cs0123456789ab:*')" -eq 3 ] || fail "a key of plb:rb.cs0123456789ab: is gone"
[ "$(count 'plb:rbx:*')" -eq 3 ] || fail "a key of plb:rbx: is gone"

start "the admin user stayed inside its ACL line"
log="$(kv seed "$seed_pw" ACL LOG 2>&1)" || fail "ACL LOG failed: $log"
[ -z "$log" ] || fail "ACL LOG is not empty: $log"

echo "kv_runbook.sh ($image): $tests tests, $failures failures"
[ "$failures" -eq 0 ]
