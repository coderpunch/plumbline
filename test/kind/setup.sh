#!/usr/bin/env bash
# Creates the kind cluster of the kind tests and installs Plumbline into it
# (test/kind/README.md). Idempotent: a second run reuses the cluster, the
# keys and the passwords, rebuilds the images and upgrades the releases.
#
# Environment:
#   KT_CLUSTER       kind cluster name (default plumbline-kt)
#   KT_WORK          work directory for keys, passwords and image archives
#                    (default ${TMPDIR:-/tmp}/plumbline-kind); the Go tests read it
#   KT_SERVER_IMAGE  dockerfile (default): build the server image with the root
#                    Dockerfile; local: build the binary on the host and use
#                    test/kind/images/server-local.Dockerfile
#   KT_NODE_IMAGE    kind node image (default: the default of the kind binary)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HERE="$ROOT/test/kind"
CLUSTER="${KT_CLUSTER:-plumbline-kt}"
WORK="${KT_WORK:-${TMPDIR:-/tmp}/plumbline-kind}"
SERVER_IMAGE_MODE="${KT_SERVER_IMAGE:-dockerfile}"
CTX="kind-$CLUSTER"
KUBECTL=(kubectl --context "$CTX")
HELM=(helm --kube-context "$CTX")

JOB_REPO=ghcr.io/coderpunch/plumbline-job
# The tag of the stub is the pinned CLI version: its label
# plumbline.h3x.cat/renovate-version, which Renovate updates with the FROM line
# (Spec 5.3.6, renovate.json5).
JOB_TAG="$(sed -n 's/.*plumbline\.h3x\.cat\/renovate-version="\([0-9][0-9.]*\)".*/\1/p' "$ROOT/images/job-stub/Dockerfile")"
SERVER_REPO=ghcr.io/coderpunch/plumbline
SERVER_TAG=0.0.0-kt
FAKES_IMAGE=kt.local/plumbline-fakes:dev
PG_IMAGE=docker.io/library/postgres:18
# The pinned Valkey image of depot-kv: the VALKEY_IMAGE line of
# images/test/dt01_tls.sh, which the Valkey tests of internal/depot/kvtest
# also use (Spec 13.1.2, M2 Q-16).
VALKEY_IMAGE="$(sed -n 's/^readonly VALKEY_IMAGE=\(.*\)$/\1/p' "$ROOT/images/test/dt01_tls.sh")"
VALKEY_REF="${VALKEY_IMAGE%@*}"   # docker.io/valkey/valkey:<tag>
VALKEY_TAG="${VALKEY_REF##*:}"

log() { printf '[setup] %s\n' "$*" >&2; }
[ -n "$JOB_TAG" ] || { log "images/job-stub/Dockerfile has no label plumbline.h3x.cat/renovate-version"; exit 1; }
[[ "$VALKEY_IMAGE" == *:*@sha256:* ]] || { log "images/test/dt01_tls.sh has no VALKEY_IMAGE <repo>:<tag>@sha256:<digest>"; exit 1; }
for tool in kind kubectl helm docker go openssl python3; do
  command -v "$tool" >/dev/null || { log "missing tool: $tool"; exit 1; }
done
mkdir -p "$WORK/pki" "$WORK/images" "$WORK/registry"
chmod 700 "$WORK"

# --- 1. Cluster ---------------------------------------------------------------
if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  log "creating the kind cluster $CLUSTER"
  args=(create cluster --name "$CLUSTER" --config "$HERE/cluster.yaml" --wait 180s)
  [ -n "${KT_NODE_IMAGE:-}" ] && args+=(--image "$KT_NODE_IMAGE")
  kind "${args[@]}"
fi
kind export kubeconfig --name "$CLUSTER" >/dev/null
# M4: a cluster of an older setup.sh lacks the host ports of the Web UI
# services (cluster.yaml).
if ! docker port "$CLUSTER-control-plane" 30843/tcp >/dev/null 2>&1; then
  log "the cluster $CLUSTER has no host port 38843 (M4): run test/kind/teardown.sh, then setup.sh"
  exit 1
fi
# Spec 13.1.2: one control-plane node and three worker nodes for jobs
# (cluster.yaml). The workers have the label of a Kata node (Spec 5.12.1):
# the dispatcher counts them, and the RuntimeClass kata-ci selects them.
NODE="$("${KUBECTL[@]}" get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')"
mapfile -t WORKERS < <("${KUBECTL[@]}" get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
if [ "${#WORKERS[@]}" -ne 3 ]; then
  log "the cluster $CLUSTER has ${#WORKERS[@]} worker nodes, not 3: run test/kind/teardown.sh, then setup.sh"
  exit 1
fi
for w in "${WORKERS[@]}"; do
  "${KUBECTL[@]}" label node "$w" h3xinfra.io/kata-ci=true --overwrite >/dev/null
done
# The control-plane node is the node without Kata: the infrastructure and the
# Plumbline roles run there with a node selector (cluster.yaml).
"${KUBECTL[@]}" taint node "$NODE" node-role.kubernetes.io/control-plane:NoSchedule- >/dev/null 2>&1 || true

# --- 2. Keys, certificates and passwords (kept in $WORK) -----------------------
pki="$WORK/pki"
rand() { openssl rand -hex 32; }
[ -f "$pki/ca.key" ] || {
  log "creating the test CA"
  openssl ecparam -name prime256v1 -genkey -noout -out "$pki/ca.key"
  openssl req -x509 -new -key "$pki/ca.key" -sha256 -days 30 -subj "/CN=plumbline-kt test CA" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -out "$pki/ca.crt" 2>/dev/null
}
cert() { # $1 name, $2 SAN list
  [ -f "$pki/$1.crt" ] && return 0
  openssl ecparam -name prime256v1 -genkey -noout -out "$pki/$1.key"
  openssl req -new -key "$pki/$1.key" -subj "/CN=$1" -out "$pki/$1.csr" 2>/dev/null
  printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\nkeyUsage=critical,digitalSignature\n' "$2" > "$pki/$1.ext"
  openssl x509 -req -in "$pki/$1.csr" -CA "$pki/ca.crt" -CAkey "$pki/ca.key" -CAcreateserial \
    -days 30 -sha256 -extfile "$pki/$1.ext" -out "$pki/$1.crt" 2>/dev/null
}
cert pg "DNS:plumbline-pg-rw.plumbline-system.svc,DNS:plumbline-pg-rw.plumbline-system.svc.cluster.local,DNS:localhost,IP:127.0.0.1"
cert job-api "DNS:plumbline-api.plumbline.svc,DNS:plumbline-api.plumbline.svc.cluster.local"
cert fakes "DNS:fake-github.kt-infra.svc,DNS:fake-github.kt-infra.svc.cluster.local,DNS:ghcr.io,DNS:localhost,IP:127.0.0.1"
# M2: depot-kv (Spec 6.2) and depot-http with the Pod name of each replica
# under the headless Service, the TLS server name of the replica clients
# (Spec 6.6, Spec 11.8; deploy/apps-values.yaml has 2 replicas).
cert depot-kv "DNS:depot-kv.plumbline.svc,DNS:depot-kv.plumbline.svc.cluster.local"
cert depot-http "DNS:depot-http.plumbline.svc,DNS:depot-http.plumbline.svc.cluster.local,DNS:depot-http-0.depot-http-headless.plumbline.svc,DNS:depot-http-1.depot-http-headless.plumbline.svc,DNS:depot-http-0.depot-http-headless.plumbline.svc.cluster.local,DNS:depot-http-1.depot-http-headless.plumbline.svc.cluster.local"
# M4 (KT-05, ST-06): the UI fakes (fakes/ui.go) under the host names that the
# browser maps to 127.0.0.1, and the HTTPS listener of plumbline-api
# (ui.publicUrl https://plumbline-api.plumbline.svc:38843).
cert ui-fakes "DNS:fake-oidc.kt-infra.svc,DNS:fake-github-web.kt-infra.svc,DNS:fake-gateway.kt-infra.svc,DNS:localhost,IP:127.0.0.1"
cert api-https "DNS:plumbline-api.plumbline.svc,DNS:plumbline-api.plumbline.svc.cluster.local,DNS:localhost,IP:127.0.0.1"
[ -f "$pki/app.pem" ] || openssl genrsa -traditional -out "$pki/app.pem" 2048 2>/dev/null
for p in pg-superuser pg-migrate pg-controller pg-api pg-webhook api-server-secret api-session-key api-encryption-key \
  kv-admin-password depot-http-admin-token ui-oidc-client-secret ui-github-client-secret; do
  [ -f "$pki/$p" ] || rand > "$pki/$p"
done
chmod 600 "$pki"/*

# --- 3. Images ---------------------------------------------------------------
log "building the stub job image $JOB_REPO:$JOB_TAG"
docker build -q -f "$ROOT/images/job-stub/Dockerfile" -t "$JOB_REPO:$JOB_TAG" "$ROOT/images" >/dev/null

log "building the server image ($SERVER_IMAGE_MODE)"
case "$SERVER_IMAGE_MODE" in
  dockerfile)
    docker build -q --build-arg VERSION="$SERVER_TAG" --build-arg REVISION="$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)" \
      -t "$SERVER_REPO:$SERVER_TAG" "$ROOT" >/dev/null ;;
  local)
    ctx="$WORK/images/server"; mkdir -p "$ctx"
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
      -ldflags="-s -w -X main.version=$SERVER_TAG -X main.revision=kind-local" -o "$ctx/plumbline" ./cmd/plumbline)
    docker build -q -f "$HERE/images/server-local.Dockerfile" -t "$SERVER_REPO:$SERVER_TAG" "$ctx" >/dev/null ;;
  *) log "KT_SERVER_IMAGE must be dockerfile or local"; exit 1 ;;
esac

log "building the fake services image"
ctx="$WORK/images/fakes"; mkdir -p "$ctx"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$ctx/fakes" ./test/kind/fakes)
docker build -q -f "$HERE/images/fakes.Dockerfile" -t "$FAKES_IMAGE" "$ctx" >/dev/null

docker image inspect "$PG_IMAGE" >/dev/null 2>&1 || docker pull -q "$PG_IMAGE" >/dev/null
# The Valkey image by its digest (CI pulls it before), with the tag as the
# name for the archive below.
docker image inspect "$VALKEY_IMAGE" >/dev/null 2>&1 || docker pull -q "$VALKEY_IMAGE" >/dev/null
docker tag "${VALKEY_REF%:*}@${VALKEY_IMAGE##*@}" "$VALKEY_REF"

# Each image goes into the node from an archive with the linux/amd64
# content only: a pulled multi-platform image has an index whose other
# platforms are not in the docker store, and `kind load docker-image` then
# fails in `ctr import`. (Older docker without `save --platform`: plain save.)
# The job image goes into each node (job and check Pods run on the workers);
# the other images only into the control-plane node, where their Pods run.
ALL_NODES="$(IFS=,; echo "$NODE,${WORKERS[*]}")"
load() { # $1 image, $2 comma-separated nodes
  docker save --platform linux/amd64 "$1" -o "$WORK/images/load.tar" 2>/dev/null \
    || docker save "$1" -o "$WORK/images/load.tar"
  kind load image-archive "$WORK/images/load.tar" --name "$CLUSTER" --nodes "$2" >/dev/null
}
load "$JOB_REPO:$JOB_TAG" "$ALL_NODES"
for img in "$SERVER_REPO:$SERVER_TAG" "$FAKES_IMAGE" "$PG_IMAGE" "$VALKEY_REF"; do
  load "$img" "$NODE"
done
rm -f "$WORK/images/load.tar"
# The digest of each image as the nodes store it, and the reference
# <repo>@<digest> in each node, so that the kubelet finds a Pod image
# <repo>:<tag>@<digest> without a pull.
node_digest() { # $1 node, $2 repo:tag
  docker exec "$1" ctr -n k8s.io images ls "name==$2" | awk 'NR == 2 {print $3}'
}
pin() { # $1 repo:tag, $2 comma-separated nodes; prints the digest
  local d n nodes; d="$(node_digest "$NODE" "$1")"
  [ -n "$d" ] || { log "image $1 is not in the node $NODE"; exit 1; }
  IFS=, read -r -a nodes <<<"$2"
  for n in "${nodes[@]}"; do
    [ "$(node_digest "$n" "$1")" = "$d" ] || { log "image $1 has another digest in the node $n"; exit 1; }
    docker exec "$n" ctr -n k8s.io images tag --force "$1" "${1%:*}@$d" >/dev/null
  done
  printf '%s' "$d"
}
SERVER_DIGEST="$(pin "$SERVER_REPO:$SERVER_TAG" "$NODE")"
JOB_DIGEST="$(pin "$JOB_REPO:$JOB_TAG" "$ALL_NODES")"
VALKEY_DIGEST="$(pin "$VALKEY_REF" "$NODE")"

# The fake registry serves the index, the manifests and the image
# configurations of the job image as the node stores them, so the image
# check (Spec 5.3.2) reads the digest that the kubelet runs.
rm -rf "$WORK/registry" && mkdir -p "$WORK/registry"
blob() { # $1 digest -> file in $WORK/registry
  docker exec "$NODE" ctr -n k8s.io content get "$1" > "$WORK/registry/${1#sha256:}"
}
blob "$JOB_DIGEST"
python3 -I - "$WORK/registry" "$JOB_DIGEST" <<'PY' | while read -r d; do blob "$d"; done
import json, sys
out, top = sys.argv[1], sys.argv[2]
doc = json.load(open(out + "/" + top.split(":", 1)[1]))
for m in doc.get("manifests", []):  # only the manifest that the check reads
    p = m.get("platform") or {}
    if p.get("os") == "linux" and p.get("architecture") == "amd64":
        print(m["digest"])
if "config" in doc:
    print(doc["config"]["digest"])
PY
for f in "$WORK/registry"/*; do # the configurations of the manifests of an index
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["config"]["digest"]) if "config" in d and "layers" in d else None' "$f"
done | while read -r d; do
  if [ -n "$d" ] && [ ! -f "$WORK/registry/${d#sha256:}" ]; then blob "$d"; fi
done
log "job image digest $JOB_DIGEST, server image digest $SERVER_DIGEST"

# --- 4. Infrastructure ---------------------------------------------------------
apply_secret() { # namespace name args...
  local ns="$1" name="$2"; shift 2
  "${KUBECTL[@]}" -n "$ns" create secret generic "$name" "$@" --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null
}
apply_cm() {
  local ns="$1" name="$2"; shift 2
  "${KUBECTL[@]}" -n "$ns" create configmap "$name" "$@" --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null
}
inputs="$(cat "$HERE/deploy/fake-github.json" "$pki/app.pem" "$pki/fakes.crt" "$pki/ui-fakes.crt" "$pki/ui-oidc-client-secret" \
  "$pki/ui-github-client-secret" "$WORK/registry"/* | sha256sum | cut -c1-16)"
sed "s/@FAKES_INPUTS@/$inputs/" "$HERE/deploy/infra.yaml" | "${KUBECTL[@]}" apply -f - >/dev/null

pw() { cat "$pki/$1"; }
cat > "$WORK/init.sql" <<SQL
-- Spec 3.1.1: the four login roles; plumbline_migrate owns the database.
CREATE ROLE plumbline_migrate LOGIN PASSWORD '$(pw pg-migrate)' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
CREATE ROLE plumbline_controller LOGIN PASSWORD '$(pw pg-controller)' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
CREATE ROLE plumbline_api LOGIN PASSWORD '$(pw pg-api)' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
CREATE ROLE plumbline_webhook LOGIN PASSWORD '$(pw pg-webhook)' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
CREATE DATABASE plumbline OWNER plumbline_migrate;
SQL
chmod 600 "$WORK/init.sql"
apply_secret plumbline-system kt-pg-init --from-file=init.sql="$WORK/init.sql" --from-literal=superuser-password="$(pw pg-superuser)"
apply_secret plumbline-system kt-pg-tls --from-file=tls.crt="$pki/pg.crt" --from-file=tls.key="$pki/pg.key"

pghost=plumbline-pg-rw.plumbline-system.svc
pgpass() { for r in "$@"; do printf '%s:5432:plumbline:plumbline_%s:%s\n' "$pghost" "$r" "$(pw "pg-$r")"; done; }
for ns in plumbline-system plumbline; do
  apply_cm "$ns" plumbline-ca --from-file=ca.crt="$pki/ca.crt"
done
apply_secret plumbline-system plumbline-pgpass-controller --from-literal=pgpass="$(pgpass controller migrate)"
apply_secret plumbline-system plumbline-github-app --from-file=private-key.pem="$pki/app.pem"
# KT-04/KT-03: the tenant secret that the stub prints (deploy/config.yaml.tmpl, kt/live).
apply_secret plumbline-system plumbline-tenant-kt \
  --from-literal=renovate-secrets.json='{"KT_TENANT_SECRET":"kt-tenant-secret-0f3a9c1e77"}'
apply_secret plumbline plumbline-pgpass-api --from-literal=pgpass="$(pgpass api)"
apply_secret plumbline plumbline-api-secrets --from-literal=server-secret="$(pw api-server-secret)" \
  --from-literal=session-key="$(pw api-session-key)" --from-literal=encryption-key="$(pw api-encryption-key)"
apply_secret plumbline plumbline-job-api-tls --from-file=tls.crt="$pki/job-api.crt" --from-file=tls.key="$pki/job-api.key"
# M2: the depot Secrets (Spec 10.9.4, Spec 12.4.4). The ACL file of
# depot-kv has the default user off and the admin line of Spec 6.2 with the
# SHA-256 of the admin password; the controller reads the plain password.
printf 'user default off\nuser plumbline-admin on #%s ~plb:* resetchannels -@all +acl|setuser +acl|deluser +acl|users +info +ping +client|setinfo +scan +unlink +eval\n' \
  "$(printf '%s' "$(pw kv-admin-password)" | sha256sum | cut -c1-64)" > "$WORK/users.acl"
chmod 600 "$WORK/users.acl"
apply_secret plumbline plumbline-depot-kv-acl --from-file=users.acl="$WORK/users.acl"
apply_secret plumbline plumbline-depot-kv-tls --from-file=tls.crt="$pki/depot-kv.crt" --from-file=tls.key="$pki/depot-kv.key" \
  --from-file=ca.crt="$pki/ca.crt"
apply_secret plumbline-system plumbline-depot-kv-admin --from-literal=admin-password="$(pw kv-admin-password)"
apply_secret plumbline plumbline-depot-http-tls --from-file=tls.crt="$pki/depot-http.crt" --from-file=tls.key="$pki/depot-http.key"
apply_secret plumbline plumbline-depot-http-admin --from-literal=admin-token="$(pw depot-http-admin-token)"
# M4: the UI Secrets. The client secrets are the same in the fakes and in
# plumbline-api; the release plumbline-gw gets the api Secrets too (the same
# database, M4 Q-93).
apply_secret kt-infra kt-ui-fakes-tls --from-file=tls.crt="$pki/ui-fakes.crt" --from-file=tls.key="$pki/ui-fakes.key"
apply_secret kt-infra kt-ui-clients --from-file=oidc-client-secret="$pki/ui-oidc-client-secret" \
  --from-file=github-client-secret="$pki/ui-github-client-secret"
apply_secret plumbline plumbline-ui-oidc --from-file=client-secret="$pki/ui-oidc-client-secret"
apply_secret plumbline plumbline-ui-github --from-file=client-secret="$pki/ui-github-client-secret"
apply_secret plumbline plumbline-api-https-tls --from-file=tls.crt="$pki/api-https.crt" --from-file=tls.key="$pki/api-https.key"
apply_cm plumbline-gw plumbline-ca --from-file=ca.crt="$pki/ca.crt"
apply_secret plumbline-gw plumbline-pgpass-api --from-literal=pgpass="$(pgpass api)"
apply_secret plumbline-gw plumbline-api-secrets --from-literal=server-secret="$(pw api-server-secret)" \
  --from-literal=session-key="$(pw api-session-key)" --from-literal=encryption-key="$(pw api-encryption-key)"
apply_secret plumbline-gw plumbline-job-api-tls --from-file=tls.crt="$pki/job-api.crt" --from-file=tls.key="$pki/job-api.key"
apply_secret plumbline-gw plumbline-depot-http-admin --from-literal=admin-token="$(pw depot-http-admin-token)"
apply_cm kt-infra kt-fake-github --from-file=config.json="$HERE/deploy/fake-github.json"
apply_cm kt-infra kt-fake-registry --from-file="$WORK/registry"
apply_secret kt-infra kt-fake-app --from-file=private-key.pem="$pki/app.pem"
apply_secret kt-infra kt-fakes-tls --from-file=tls.crt="$pki/fakes.crt" --from-file=tls.key="$pki/fakes.key"

# The cluster DNS answers ghcr.io with the fake registry Service, for the
# image check of the controller. The kubelet pulls through the node DNS and
# does not see it (the images are in the node already).
corefile="$("${KUBECTL[@]}" -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
if ! grep -q 'ghcr.kt-infra' <<<"$corefile"; then
  log "adding the ghcr.io rewrite to CoreDNS"
  corefile="$(sed 's/^\( *\)ready$/\1ready\n\1rewrite name exact ghcr.io ghcr.kt-infra.svc.cluster.local/' <<<"$corefile")"
  "${KUBECTL[@]}" -n kube-system create configmap coredns --from-literal=Corefile="$corefile" --dry-run=client -o yaml \
    | "${KUBECTL[@]}" apply -f - >/dev/null
  "${KUBECTL[@]}" -n kube-system rollout restart deployment coredns >/dev/null
fi
"${KUBECTL[@]}" -n kube-system rollout status deployment coredns --timeout=120s >/dev/null
"${KUBECTL[@]}" -n plumbline-system rollout status statefulset plumbline-pg --timeout=180s >/dev/null
"${KUBECTL[@]}" -n kt-infra rollout status deployment fakes --timeout=120s >/dev/null

# --- 5. Charts -----------------------------------------------------------------
sed "s|@JOB_IMAGE@|$JOB_REPO:$JOB_TAG@$JOB_DIGEST|" "$HERE/deploy/config.yaml.tmpl" > "$WORK/config.yaml"
{ echo "config:"; sed 's/^/  /' "$WORK/config.yaml"; } > "$WORK/config-values.yaml"
image=(--set "image.tag=$SERVER_TAG@$SERVER_DIGEST")

log "installing plumbline-job-namespace"
"${HELM[@]}" upgrade --install plumbline-jobs "$ROOT/charts/plumbline-job-namespace" -n plumbline-jobs \
  -f "$HERE/deploy/jobns-values.yaml" --wait --timeout 3m >/dev/null
log "installing plumbline (controller) in plumbline-system"
"${HELM[@]}" upgrade --install plumbline "$ROOT/charts/plumbline" -n plumbline-system \
  -f "$HERE/deploy/controller-values.yaml" -f "$WORK/config-values.yaml" "${image[@]}" --wait --timeout 5m >/dev/null
log "installing plumbline (api, depot-kv, depot-http) in plumbline"
"${HELM[@]}" upgrade --install plumbline "$ROOT/charts/plumbline" -n plumbline \
  -f "$HERE/deploy/apps-values.yaml" -f "$WORK/config-values.yaml" "${image[@]}" \
  --set "depotKv.image.tag=$VALKEY_TAG@$VALKEY_DIGEST" --wait --timeout 5m >/dev/null

# M4 (M4 Q-93): the api-only release plumbline-gw with the mode gateway. Its
# configuration is config.yaml.tmpl up to the marker line # @UI@, then
# deploy/ui-gateway.yaml, in a ConfigMap of its own (config.existingConfigMap
# with the SHA-256 of the file as config.checksum, Spec 10.9.4).
{ sed '/^# @UI@/,$d' "$WORK/config.yaml"; cat "$HERE/deploy/ui-gateway.yaml"; } > "$WORK/config-gw.yaml"
apply_cm plumbline-gw plumbline-gw-config --from-file=config.yaml="$WORK/config-gw.yaml"
log "installing plumbline (api, mode gateway) in plumbline-gw"
"${HELM[@]}" upgrade --install plumbline "$ROOT/charts/plumbline" -n plumbline-gw \
  -f "$HERE/deploy/gateway-values.yaml" "${image[@]}" --set config.existingConfigMap=plumbline-gw-config \
  --set "config.checksum=$(sha256sum "$WORK/config-gw.yaml" | cut -c1-64)" --wait --timeout 5m >/dev/null

cat > "$WORK/env" <<EOF
KT_CLUSTER=$CLUSTER
KT_CONTEXT=$CTX
KT_JOB_IMAGE=$JOB_REPO:$JOB_TAG@$JOB_DIGEST
KT_SERVER_IMAGE_REF=$SERVER_REPO:$SERVER_TAG@$SERVER_DIGEST
KT_VALKEY_IMAGE_REF=$VALKEY_REF@$VALKEY_DIGEST
EOF
log "ready: KT_WORK=$WORK go test -tags kind ./test/kind/"
