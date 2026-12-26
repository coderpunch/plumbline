#!/bin/bash
# Check of the per-job ACL users of depot-kv with the Valkey client of the
# pinned CLI (Plumbline spec Section 6.3 "Per-job ACL user" and "Read-only
# rules", Section 6.2; support for the tests V1 and V3 of Section 13.2.3 and
# IT-12, ST-11). It sends the two ACL SETUSER lines of Section 6.3, as the
# spec writes them, with the admin user of Section 6.2 to the pinned Valkey
# image, and runs PackageCacheRedis of the CLI
# (dist/util/cache/package/impl/redis.js) in the job image:
#
#   1. read and write user: the connect (AUTH, PING) and GET, SET with EX and
#      DEL of its prefix work; Valkey denies no command of it except CLIENT
#      SETINFO, whose error the client ignores (ACL LOG has no other entry
#      with the reason command for it).
#   2. read and write user, other prefix: GET and SET get NOPERM (ST-11).
#   3. read-only user: GET works; SET and DEL get NOPERM, and the cache set of
#      the CLI only logs (it does not throw).
#
# Usage: images/test/kv_acl.sh IMAGE
#   IMAGE            the job image (or the CLI image of the pin)
#   KV_JOB_COMMANDS  optional, for test V1: a command list in place of the
#                    list of Section 6.3 ("get set del ping");
#                    the read-only user gets it without set and del.
#   VALKEY_IMAGE     optional: replaces the pin of images/test/dt01_tls.sh.
set -euo pipefail

if [ "$#" -ne 1 ]; then echo "usage: kv_acl.sh IMAGE" >&2; exit 2; fi
image="$1"
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
pin="$(sed -n 's/^readonly VALKEY_IMAGE=//p' "$here/dt01_tls.sh")"
valkey_image="${VALKEY_IMAGE:-$pin}"
spec="$root/docs/specification/06-depot.md"
readonly NODE=/usr/local/renovate/node

failures=0
tests=0
current=""
fail() { echo "FAIL [$current]: $*"; failures=$((failures + 1)); }
start() { current="$1"; tests=$((tests + 1)); echo "--- $current"; }

work="$(mktemp -d)"
id="kvacl-$$"
net="plumbline-$id"
cleanup() {
  docker rm -f "$id" > /dev/null 2>&1 || true
  docker network rm "$net" > /dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# ---------------------------------------------------------------- the rules of the spec
mapfile -t lines < <(grep '^ACL SETUSER plb-job-<jobId> ' "$spec")
[ "${#lines[@]}" -eq 2 ] || { echo "kv_acl.sh: Section 6.3 must have 2 ACL SETUSER lines, has ${#lines[@]}"; exit 1; }
rw_rule="${lines[0]#ACL SETUSER plb-job-<jobId> }"
ro_rule="${lines[1]#ACL SETUSER plb-job-<jobId> }"
grep -q ' ~plb:<domainId>:\* ' <<< "$rw_rule" || { echo "kv_acl.sh: the first line is not the read and write user"; exit 1; }
grep -q ' %R~plb:<domainId>:\* ' <<< "$ro_rule" || { echo "kv_acl.sh: the second line is not the read-only user"; exit 1; }
if [ -n "${KV_JOB_COMMANDS:-}" ]; then
  plus() { local c out=""; for c in "$@"; do out="$out +$c"; done; echo "${out# }"; }
  read -r -a cmds <<< "$KV_JOB_COMMANDS"
  ro_cmds=()
  for c in "${cmds[@]}"; do [ "$c" = set ] || [ "$c" = del ] || ro_cmds+=("$c"); done
  rw_rule="${rw_rule%%-@all *}-@all $(plus "${cmds[@]}")"
  ro_rule="${ro_rule%%-@all *}-@all $(plus "${ro_cmds[@]}")"
fi
admin_acl="$(sed -n 's/^user plumbline-admin on #<sha256 of the admin password> //p' "$spec")"
[ -n "$admin_acl" ] || { echo "kv_acl.sh: no admin ACL line in Section 6.2"; exit 1; }

# ---------------------------------------------------------------- throwaway PKI and server
# The keys and the passwords exist only in $work for this run.
tls="$work/tls"
mkdir -p "$tls"
openssl req -x509 -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj "/CN=plumbline kv_acl CA" -addext basicConstraints=critical,CA:TRUE \
  -addext keyUsage=critical,keyCertSign,cRLSign -keyout "$work/ca.key" -out "$tls/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=depot-kv" \
  -keyout "$tls/tls.key" -out "$work/tls.csr" 2> /dev/null
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:depot-kv,DNS:localhost,IP:127.0.0.1\n' > "$work/leaf.ext"
openssl x509 -req -in "$work/tls.csr" -CA "$tls/ca.crt" -CAkey "$work/ca.key" -CAcreateserial \
  -days 1 -extfile "$work/leaf.ext" -out "$tls/tls.crt" 2> /dev/null
sha() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
admin_pw="$(openssl rand -hex 32)"
log_pw="$(openssl rand -hex 32)"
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
# The two user lines of Section 6.2, and a user of this test that reads ACL LOG.
{
  echo "user default off"
  echo "user plumbline-admin on #$(sha "$admin_pw") $admin_acl"
  echo "user observer on #$(sha "$log_pw") resetchannels -@all +acl|log"
} > "$tls/users.acl"
# The configuration is the one of Section 6.2, with a smaller maxmemory and
# with the ACL log on, because this test reads it.
chmod 0755 "$work" "$tls"; chmod 0644 "$tls"/*
docker network create --internal "$net" > /dev/null
docker run -d --name "$id" --network "$net" --network-alias depot-kv -v "$tls:/tls:ro" \
  "$valkey_image" valkey-server /tls/valkey.conf > /dev/null
for _ in $(seq 1 100); do
  docker logs "$id" 2>&1 | grep -q "Ready to accept connections" && break
  sleep 0.1
done
docker logs "$id" 2>&1 | grep -q "Ready to accept connections" || { echo "kv_acl.sh: Valkey did not start"; docker logs "$id"; exit 1; }

# kv USER PASSWORD ARGS...: valkey-cli in the container; the password goes in
# through the environment of docker exec, never as an argument of valkey-cli.
kv() {
  local user="$1" pw="$2"; shift 2
  docker exec -i -e VALKEYCLI_AUTH="$pw" "$id" valkey-cli --tls --cacert /tls/ca.crt --user "$user" "$@"
}
# setuser NAME PASSWORD DOMAIN RULE: the ACL SETUSER of Section 6.3 by the admin user.
setuser() {
  local rule="${4//<sha256hex>/$(sha "$2")}"
  rule="${rule//<domainId>/$3}"
  local out
  # shellcheck disable=SC2086 # the rule is a list of words
  out="$(kv plumbline-admin "$admin_pw" ACL SETUSER "$1" $rule)"
  [ "$out" = OK ] || { echo "kv_acl.sh: ACL SETUSER $1: $out"; exit 1; }
}
uuid() { cat /proc/sys/kernel/random/uuid; }
rw_user="plb-job-$(uuid)"; rw_pw="$(openssl rand -hex 32)"
ro_user="plb-job-$(uuid)"; ro_pw="$(openssl rand -hex 32)"
other_user="plb-job-$(uuid)"; other_pw="$(openssl rand -hex 32)"
setuser "$rw_user" "$rw_pw" kt "$rw_rule"
setuser "$ro_user" "$ro_pw" kt "$ro_rule"
setuser "$other_user" "$other_pw" other "$rw_rule"
cat > "$work/env" <<EOF
LOG_LEVEL=debug
NODE_EXTRA_CA_CERTS=/tls/ca.crt
RW_URL=rediss://$rw_user:$rw_pw@depot-kv:6379
RO_URL=rediss://$ro_user:$ro_pw@depot-kv:6379
OTHER_URL=rediss://$other_user:$other_pw@depot-kv:6379
EOF

# ---------------------------------------------------------------- probe with the client of the CLI
mkdir -p "$work/probe"
cat > "$work/probe/kv.mjs" <<'JS'
// PackageCacheRedis of the CLI (renovate lib/util/cache/package/impl/redis.ts)
// with three job users. Each step prints ok:<value> or err:<message>.
const { PackageCacheRedis } = await import("/usr/local/renovate/dist/util/cache/package/impl/redis.js");
const timer = setTimeout(() => { console.log("RESULT timeout"); process.exit(3); }, 30000);
const results = {};
const step = async (name, fn) => {
  try {
    const v = await fn();
    results[name] = "ok:" + (v === undefined ? "" : typeof v === "string" ? v : Buffer.isBuffer(v) ? v.toString() : JSON.stringify(v));
  } catch (e) {
    results[name] = "err:" + (e?.message ?? String(e));
  }
};
const other = await PackageCacheRedis.create(process.env.OTHER_URL, "plb:other:");
await step("other-write", () => other.writeRaw("ns", "secret", "v", 60));
const rw = await PackageCacheRedis.create(process.env.RW_URL, "plb:kt:");
await step("rw-write", () => rw.writeRaw("ns", "k", "v", 60));
await step("rw-read", () => rw.readRaw("ns", "k"));
await step("rw-set", () => rw.set("ns", "obj", { a: 1 }, 10));
await step("rw-get", () => rw.get("ns", "obj"));
await step("rw-rm", () => rw.rm("ns", "obj"));
const cross = await PackageCacheRedis.create(process.env.RW_URL, "plb:other:");
await step("cross-read", () => cross.readRaw("ns", "secret"));
await step("cross-write", () => cross.writeRaw("ns", "secret", "false", 60));
const ro = await PackageCacheRedis.create(process.env.RO_URL, "plb:kt:");
await step("ro-read", () => ro.readRaw("ns", "k"));
await step("ro-write", () => ro.writeRaw("ns", "k", "x", 60));
await step("ro-rm", () => ro.rm("ns", "k"));
await step("ro-set", () => ro.set("ns", "obj2", { a: 2 }, 10));
await step("ro-read-after", () => ro.readRaw("ns", "k"));
for (const c of [other, rw, cross, ro]) await c.destroy();
clearTimeout(timer);
console.log("RESULT " + JSON.stringify(results));
process.exit(0);
JS
chmod 0755 "$work/probe"; chmod 0644 "$work/probe/kv.mjs" "$work/env"
out="$(docker run --rm --network "$net" --read-only --tmpfs /tmp:mode=1777 --env-file "$work/env" \
  -v "$work/probe:/probe:ro" -v "$tls:/tls:ro" --entrypoint "$NODE" "$image" /probe/kv.mjs 2>&1)" || true
result="$(sed -n 's/^RESULT //p' <<< "$out")"
if [ -z "$result" ] || [ "$result" = timeout ]; then
  echo "kv_acl.sh: the probe gave no result:"; echo "$out" | tail -n 20; exit 1
fi
get() { node_json="$result" python3 -c 'import json,os,sys; print(json.loads(os.environ["node_json"]).get(sys.argv[1], "missing"))' "$1"; }
want() { # $1 step, $2 regex
  local v; v="$(get "$1")"
  [[ "$v" =~ $2 ]] || fail "$1: $v, want $2"
}

start "read and write user: GET, SET with EX and DEL of its prefix"
want other-write '^ok:'
want rw-write '^ok:'
want rw-read '^ok:v$'
want rw-set '^ok:'
want rw-get '^ok:\{"a":1\}$'
want rw-rm '^ok:'

start "read and write user, other prefix: NOPERM (ST-11)"
want cross-read '^err:NOPERM'
want cross-write '^err:NOPERM'

start "read-only user: GET works, SET and DEL get NOPERM, the cache set only logs"
want ro-read '^ok:v$'
want ro-write '^err:NOPERM'
want ro-rm '^err:NOPERM'
want ro-set '^ok:$'
want ro-read-after '^ok:v$'

start "no command of the connect or of the read and write user is denied, except CLIENT SETINFO"
acllog="$(kv observer "$log_pw" ACL LOG 256)"
# One entry: count reason context object username ...: print reason, object, username.
entries="$(awk 'p { v[f]=$0; p=0; if (f=="username") print v["reason"], v["object"], v["username"]; next }
  /^(reason|object|username)$/ { f=$0; p=1 }' <<< "$acllog")"
setinfo=0
while read -r reason object user; do
  [ -n "$reason" ] || continue
  [ "$reason $object" != "command client|setinfo" ] || { setinfo=1; continue; }
  case "$reason $user" in
    "command $rw_user" | "command $other_user") fail "command $object of the read and write user denied" ;;
    "command $ro_user") [ "$object" = set ] || [ "$object" = del ] || fail "command $object of the read-only user denied" ;;
  esac
done <<< "$entries"
[ "$setinfo" = 1 ] || fail "ACL LOG has no denied CLIENT SETINFO: $entries"
grep -q "^command set $ro_user\$" <<< "$entries" || fail "ACL LOG has no denied SET of the read-only user: $entries"

echo "kv_acl.sh ($image, $valkey_image): $tests tests, $failures failures"
[ "$failures" -eq 0 ]
