{{/*
Helpers of the chart plumbline (Spec 10.9.4). A component is one of
controller, api, webhook, depotKv and depotHttp.
*/}}

{{/* Value of app.kubernetes.io/instance: releaseName, else the release name. */}}
{{- define "plumbline.instance" -}}
{{- default .Release.Name .Values.releaseName | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Name prefix of the Plumbline roles: fullnameOverride, else the release name (Spec 10.9.4). */}}
{{- define "plumbline.prefix" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 40 | trimSuffix "-" -}}
{{- end -}}

{{/*
Object name of a component. The depot names have no prefix (ADR-019).
Call: include "plumbline.fullname" (list $ "api")
*/}}
{{- define "plumbline.fullname" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- if eq $comp "depotKv" -}}depot-kv
{{- else if eq $comp "depotHttp" -}}depot-http
{{- else -}}{{ include "plumbline.prefix" $root }}-{{ $comp }}
{{- end -}}
{{- end -}}

{{/*
Value of app.kubernetes.io/name of a component. Design choice: the value is
fixed (plumbline-<role>, depot-kv, depot-http) and does not follow the name
prefix, because the job network policies and the admission rules select the
Pods by it (Spec 5.7.2, Spec 12.4.5).
*/}}
{{- define "plumbline.appName" -}}
{{- $comp := . -}}
{{- if eq $comp "depotKv" -}}depot-kv
{{- else if eq $comp "depotHttp" -}}depot-http
{{- else -}}plumbline-{{ $comp }}
{{- end -}}
{{- end -}}

{{/* The value of PLUMBLINE_ROLE of a component (Spec 9.3), also the label app.kubernetes.io/component. */}}
{{- define "plumbline.role" -}}
{{- if eq . "depotHttp" -}}depot-http{{- else if eq . "depotKv" -}}depot-kv{{- else -}}{{ . }}{{- end -}}
{{- end -}}

{{/* Selector labels of a component. Call: include "plumbline.selectorLabels" (list $ "api") */}}
{{- define "plumbline.selectorLabels" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
app.kubernetes.io/name: {{ include "plumbline.appName" $comp }}
app.kubernetes.io/instance: {{ include "plumbline.instance" $root }}
{{- end -}}

{{/*
All labels of a component. app.kubernetes.io/part-of: plumbline is the
selector of the ServiceMonitor plumbline (Spec 12.7.1).
*/}}
{{- define "plumbline.labels" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{ include "plumbline.selectorLabels" (list $root $comp) }}
app.kubernetes.io/component: {{ include "plumbline.role" $comp }}
app.kubernetes.io/part-of: plumbline
app.kubernetes.io/version: {{ $root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ $root.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" $root.Chart.Name $root.Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* Labels of an object that belongs to no component. */}}
{{- define "plumbline.commonLabels" -}}
app.kubernetes.io/instance: {{ include "plumbline.instance" . }}
app.kubernetes.io/part-of: plumbline
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* The Plumbline server image, with the digest check of Spec 10.9.1. */}}
{{- define "plumbline.image" -}}
{{- $tag := .Values.image.tag -}}
{{- if not (regexMatch "^[^@]+@sha256:[0-9a-f]{64}$" $tag) -}}
{{- fail "image.tag is required and must be <version>@sha256:<index digest> (Spec 10.9.1)" -}}
{{- end -}}
{{ .Values.image.repository }}:{{ $tag }}
{{- end -}}

{{/*
The CA ConfigMap of a component: <component>.caConfigMap, else caConfigMap.
The render fails if a rendered component has none (Spec 10.9.4).
*/}}
{{- define "plumbline.caConfigMap" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $v := default $root.Values.caConfigMap (index $root.Values $comp).caConfigMap -}}
{{- if not $v -}}
{{- fail (printf "%s.caConfigMap or caConfigMap is required: the ConfigMap with the internal CA ca.crt (Spec 10.9.4)" $comp) -}}
{{- end -}}
{{- $v -}}
{{- end -}}

{{/* The PriorityClass of a component: its own value, else priorityClassName. */}}
{{- define "plumbline.priorityClassName" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- default $root.Values.priorityClassName (index $root.Values $comp).priorityClassName -}}
{{- end -}}

{{/*
The configuration file: the value config without the chart keys
existingConfigMap and checksum (Spec 9.8), with depot.http.replicas from
depotHttp.replicas (Spec 9.2, ADR-027).
*/}}
{{- define "plumbline.configYaml" -}}
{{- include "plumbline.depotHttpChecks" . -}}
{{- $cfg := omit (deepCopy .Values.config) "existingConfigMap" "checksum" -}}
{{- $depot := get $cfg "depot" | default dict -}}
{{- $http := get $depot "http" | default dict -}}
{{- if and (hasKey $http "replicas") (ne (int (get $http "replicas")) (int .Values.depotHttp.replicas)) -}}
{{- fail "config.depot.http.replicas differs from depotHttp.replicas; set only depotHttp.replicas (Spec 10.9.4)" -}}
{{- end -}}
{{- $_ := set $http "replicas" (int .Values.depotHttp.replicas) -}}
{{- $_ := set $depot "http" $http -}}
{{- $_ := set $cfg "depot" $depot -}}
{{- toYaml $cfg -}}
{{- end -}}

{{/* Name of the configuration ConfigMap. */}}
{{- define "plumbline.configMapName" -}}
{{- default "plumbline-config" .Values.config.existingConfigMap -}}
{{- end -}}

{{/*
SHA-256 of the configuration file for the Pod annotation checksum/config
(Spec 12.2.6). With config.existingConfigMap the value config.checksum is
required.
*/}}
{{- define "plumbline.configChecksum" -}}
{{- if .Values.config.existingConfigMap -}}
{{- if not (regexMatch "^[0-9a-f]{64}$" (default "" .Values.config.checksum)) -}}
{{- fail "config.checksum (the SHA-256 of config.yaml) is required with config.existingConfigMap (Spec 10.9.4)" -}}
{{- end -}}
{{- .Values.config.checksum -}}
{{- else -}}
{{- /* The file in the ConfigMap ends with one line break (block scalar). */ -}}
{{- printf "%s\n" (include "plumbline.configYaml" .) | sha256sum -}}
{{- end -}}
{{- end -}}

{{/*
Affinity of a component: <component>.affinity plus, with preferNonKataNodes,
the preferred node affinity of Spec 12.4.3.
*/}}
{{- define "plumbline.affinity" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $aff := deepCopy ((index $root.Values $comp).affinity | default dict) -}}
{{- if $root.Values.preferNonKataNodes -}}
{{- $na := get $aff "nodeAffinity" | default dict -}}
{{- $pref := get $na "preferredDuringSchedulingIgnoredDuringExecution" | default list -}}
{{- $term := dict "weight" 100 "preference" (dict "matchExpressions" (list (dict "key" "h3xinfra.io/kata-ci" "operator" "NotIn" "values" (list "true")))) -}}
{{- $_ := set $na "preferredDuringSchedulingIgnoredDuringExecution" (append $pref $term) -}}
{{- $_ := set $aff "nodeAffinity" $na -}}
{{- end -}}
{{- if $aff -}}
{{- toYaml $aff -}}
{{- end -}}
{{- end -}}

{{/*
Pod fields that each Plumbline role shares (Spec 9.3, Spec 11.4.3):
no Service links, the node selector, the affinity and the PriorityClass.
*/}}
{{- define "plumbline.podCommon" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $vals := index $root.Values $comp -}}
enableServiceLinks: false
{{- with $vals.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with (include "plumbline.affinity" (list $root $comp)) }}
affinity:
  {{- . | nindent 2 }}
{{- end }}
{{- with (include "plumbline.priorityClassName" (list $root $comp)) }}
priorityClassName: {{ . }}
{{- end }}
{{- end -}}

{{/*
terminationGracePeriodSeconds of the Pods of webhook, api and controller
(Spec 9.2 server.shutdownGrace, Spec 10.1): the kubelet must not kill a
role before its drain ends. <component>.terminationGracePeriodSeconds wins
(for config.existingConfigMap, whose file the chart cannot read); else
ceil(config.server.shutdownGrace) + 10 s for Close and the lease release,
at least 30 s (the Kubernetes default). Helm has no duration parser: the
helper reads the Go duration units h, m, s, ms, us, µs and ns.
Design choice: a margin of 10 s.
*/}}
{{- define "plumbline.terminationGrace" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $vals := index $root.Values $comp -}}
{{- if $vals.terminationGracePeriodSeconds -}}
{{- $vals.terminationGracePeriodSeconds | int -}}
{{- else -}}
{{- $g := ((($root.Values.config).server).shutdownGrace) | default "20s" | toString -}}
{{- $unit := "([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(h|ms|us|µs|ns|m|s)" -}}
{{- if and (ne $g "0") (not (regexMatch (printf "^(%s)+$" $unit) $g)) -}}
{{- fail (printf "config.server.shutdownGrace %q is not a Go duration, for example 20s (Spec 9.2)" $g) -}}
{{- end -}}
{{- $scale := dict "h" 3600.0 "m" 60.0 "s" 1.0 "ms" 0.001 "us" 0.000001 "µs" 0.000001 "ns" 0.000000001 -}}
{{- $secs := 0.0 -}}
{{- range regexFindAll $unit $g -1 -}}
{{- $num := regexFind "^([0-9]+(\\.[0-9]*)?|\\.[0-9]+)" . -}}
{{- $u := trimPrefix $num . -}}
{{- $secs = addf $secs (mulf (float64 $num) (get $scale $u)) -}}
{{- end -}}
{{- max 30 (add (int (ceil $secs)) 10) -}}
{{- end -}}
{{- end -}}

{{/*
Topology spread of a role with two replicas: spread over the nodes
(Spec 12.4.3). Design choice: ScheduleAnyway, so a node loss does not
block a replica.
*/}}
{{- define "plumbline.spread" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: kubernetes.io/hostname
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        {{- include "plumbline.selectorLabels" (list $root $comp) | nindent 8 }}
{{- end -}}

{{/*
Pod security context of the Plumbline roles (Spec 11.4.3): the non-root user
of the server image (65532, Dockerfile).
*/}}
{{- define "plumbline.podSecurityContext" -}}
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  fsGroup: 65532
  seccompProfile:
    type: RuntimeDefault
{{- end -}}

{{/* Container security context of each container (Spec 11.4.3). */}}
{{- define "plumbline.containerSecurityContext" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  capabilities:
    drop: [ALL]
{{- end -}}

{{/* Pod annotations: checksum/config and <component>.podAnnotations. */}}
{{- define "plumbline.podAnnotations" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
checksum/config: {{ include "plumbline.configChecksum" $root }}
{{- with (index $root.Values $comp).podAnnotations }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/*
Environment of a Plumbline role (Spec 9.3): the role, the file path, the
libpq names for a role with a database, and <component>.env.
Call: include "plumbline.env" (list $ "api" "plumbline_api")
*/}}
{{- define "plumbline.env" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $pgUser := index . 2 -}}
{{- $vals := index $root.Values $comp -}}
- name: PLUMBLINE_ROLE
  value: {{ include "plumbline.role" $comp | quote }}
- name: PLUMBLINE_CONFIG_FILE
  value: /etc/plumbline/config/config.yaml
{{- if $pgUser }}
- name: PGHOST
  value: {{ $root.Values.postgres.host | quote }}
- name: PGPORT
  value: {{ $root.Values.postgres.port | toString | quote }}
- name: PGDATABASE
  value: {{ $root.Values.postgres.database | quote }}
- name: PGUSER
  value: {{ $pgUser | quote }}
- name: PGSSLMODE
  value: {{ $root.Values.postgres.sslMode | quote }}
- name: PGSSLROOTCERT
  value: /etc/plumbline/ca/ca.crt
{{- if $vals.secretMounts.pgpass }}
- name: PGPASSFILE
  value: /etc/plumbline/secrets/pg/pgpass
{{- end }}
{{- end }}
{{- if eq $comp "controller" }}
- name: PLUMBLINE_DISPATCH_ENABLED
  value: {{ $vals.dispatchEnabled | toString | quote }}
{{- end }}
{{- range $k, $v := $vals.env }}
{{- if or (eq $k "PLUMBLINE_ROLE") (eq $k "PLUMBLINE_CONFIG_FILE") (eq $k "PLUMBLINE_DISPATCH_ENABLED") (eq $k "PLUMBLINE_DEV_MODE") (eq $k "PGPASSWORD") (hasPrefix "PG" $k) }}
{{- fail (printf "%s.env must not set %s: the chart sets it, or it is not allowed (Spec 9.3)" $comp $k) }}
{{- end }}
{{- /* Spec 10.9.4 (ADR-038): with config.existingConfigMap, api.env and
webhook.env can set PLUMBLINE_HTTP_SERVER_DISABLED (true or false, Spec
9.8), because the chart cannot read server.httpDisabled there; the chart then
takes the ports and the probes from it (plumbline.httpDisabled). */}}
{{- $httpOffAllowed := and (eq $k "PLUMBLINE_HTTP_SERVER_DISABLED") ($root.Values.config).existingConfigMap (has $comp (list "api" "webhook")) }}
{{- if and $httpOffAllowed (not (has (toString $v) (list "true" "false"))) }}
{{- fail (printf "%s.env.%s must be true or false (Spec 9.8)" $comp $k) }}
{{- end }}
{{- if and (not $httpOffAllowed) (has $k (list "PLUMBLINE_SERVER_PORT" "PLUMBLINE_SERVER_HTTPS_PORT" "PLUMBLINE_SERVER_METRICS_PORT" "PLUMBLINE_SERVER_JOB_API_PORT" "PLUMBLINE_HTTP_SERVER_DISABLED")) }}
{{- fail (printf "%s.env must not set %s: the chart takes the ports, the probes and the network policy from config.server; set the key there (Spec 9.2, Spec 10.1.4). Only api.env and webhook.env with config.existingConfigMap can set PLUMBLINE_HTTP_SERVER_DISABLED (Spec 10.9.4)" $comp $k) }}
{{- end }}
{{- /* An environment value wins over the YAML file (Spec 9.1); the chart
derives the log-store volume and the replica rule (Spec 3.5, Spec 9.2
logStore.sharedVolume), the depot-http replicas (ADR-027), the depot-http
cache volume, size check and headless Service, and the Pod grace
(server.shutdownGrace) from these keys, so it refuses them in env. */}}
{{- if has $k (list "PLUMBLINE_LOG_STORE" "PLUMBLINE_LOG_HISTORY_DIR" "PLUMBLINE_LOG_STORE_SHARED_VOLUME") }}
{{- fail (printf "%s.env must not set %s: the chart takes the log-store volume and the replica rule from config.logStore; set the key there (Spec 3.5, Spec 9.2)" $comp $k) }}
{{- end }}
{{- if eq $k "PLUMBLINE_DEPOT_HTTP_REPLICAS" }}
{{- fail (printf "%s.env must not set %s: the chart sets depot.http.replicas from depotHttp.replicas; set depotHttp.replicas (Spec 10.9.4, ADR-027)" $comp $k) }}
{{- end }}
{{- if has $k (list "PLUMBLINE_DEPOT_HTTP_CACHE_DIR" "PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES" "PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE") }}
{{- fail (printf "%s.env must not set %s: the chart takes the cache volume, its size check and the headless Service of depot-http from config.depot.http; set the key there (Spec 9.2, Spec 10.9.4)" $comp $k) }}
{{- end }}
{{- if has $k (list "PLUMBLINE_DEPOT_HTTP_MIRROR_PORT" "PLUMBLINE_DEPOT_HTTP_ADMIN_PORT") }}
{{- fail (printf "%s.env must not set %s: the Services and the network policies of depot-http use the ports 8443 and 8445 (Spec 9.2, Spec 10.1.4, Spec 12.4.5)" $comp $k) }}
{{- end }}
{{- if eq $k "PLUMBLINE_SERVER_SHUTDOWN_GRACE" }}
{{- fail (printf "%s.env must not set %s: the chart takes terminationGracePeriodSeconds from config.server.shutdownGrace; set the key there (Spec 9.2)" $comp $k) }}
{{- end }}
- name: {{ $k }}
  value: {{ $v | toString | quote }}
{{- end }}
{{- end -}}

{{/*
Volume mounts and volumes that each Plumbline role shares: the
configuration file, the internal CA and a /tmp emptyDir.
Design choice: the configuration ConfigMap mounts at /etc/plumbline/config/
(PLUMBLINE_CONFIG_FILE=/etc/plumbline/config/config.yaml) and not at
/etc/plumbline/, because the Secret mounts lie under /etc/plumbline/ and a
mount inside a ConfigMap volume cannot make its mount point.
*/}}
{{- define "plumbline.commonMounts" -}}
- name: config
  mountPath: /etc/plumbline/config
  readOnly: true
- name: ca
  mountPath: /etc/plumbline/ca
  readOnly: true
- name: tmp
  mountPath: /tmp
{{- end -}}

{{- define "plumbline.commonVolumes" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
- name: config
  configMap:
    name: {{ include "plumbline.configMapName" $root }}
    items:
      - {key: config.yaml, path: config.yaml}
- name: ca
  configMap:
    name: {{ include "plumbline.caConfigMap" (list $root $comp) }}
    items:
      - {key: ca.crt, path: ca.crt}
- name: tmp
  emptyDir:
    sizeLimit: 64Mi
{{- end -}}

{{/*
One Secret volume. Design choice: defaultMode 0440 with the fsGroup of the
Pod, so only the role user reads the files; items name the keys of the
table of Spec 10.9.4.
optional (only the two api-secrets volumes) lets the Pod start when a key
is absent: the role then sees a missing file and judges it (Spec 9.2
api.serverSecretFile "An absent file turns the scheme off", CHK-03, CHK-04,
CHK-11). The other mounts stay required, so they fail fast.
Call: include "plumbline.secretVolume" (dict "name" "pgpass" "secret" "x" "items" (list "pgpass"))
*/}}
{{- define "plumbline.secretVolume" -}}
- name: {{ .name }}
  secret:
    secretName: {{ .secret }}
    defaultMode: 288
    {{- if .optional }}
    optional: true
    {{- end }}
    {{- with .items }}
    items:
      {{- range . }}
      - {key: {{ . }}, path: {{ . }}}
      {{- end }}
    {{- end }}
{{- end -}}

{{/*
Secret mounts of a component: the keys of secretMounts with their default
paths (Spec 10.9.4) and extraSecretMounts. No mount uses subPath. Each
entry of the spec table: value key, volume name, mount directory, keys.
Design choice: httpsTls (Spec 11.8.4, ADR-038) has no items: the key ca.crt
is optional, and an item whose key the Secret lacks stops the Pod; a
cert-manager Secret has tls.crt, tls.key and ca.crt.
*/}}
{{- define "plumbline.secretTable" -}}
controller:
  githubAppKey: {vol: github-app, dir: /etc/plumbline/secrets/github-app, keys: [private-key.pem]}
  pgpass: {vol: pgpass, dir: /etc/plumbline/secrets/pg, keys: [pgpass]}
  depotKvAdmin: {vol: depot-kv-admin, dir: /etc/plumbline/secrets/depot-kv, keys: [admin-password]}
api:
  pgpass: {vol: pgpass, dir: /etc/plumbline/secrets/pg, keys: [pgpass]}
  jobApiTls: {vol: job-api-tls, dir: /etc/plumbline/tls/job-api, keys: [tls.crt, tls.key]}
  depotHttpAdmin: {vol: depot-http-admin, dir: /etc/plumbline/secrets/depot-http, keys: [admin-token]}
  oidcClientSecret: {vol: oidc, dir: /etc/plumbline/secrets/oidc, keys: [client-secret]}
  githubOauth: {vol: github-oauth, dir: /etc/plumbline/secrets/github-oauth, keys: [client-secret]}
  s3: {vol: s3, dir: /etc/plumbline/secrets/s3, keys: [access-key-id, secret-access-key]}
  eventsHttp: {vol: events-http, dir: /etc/plumbline/secrets/events, keys: [http-hmac]}
  httpsTls: {vol: https-tls, dir: /etc/plumbline/tls/https, keys: []}
webhook:
  pgpass: {vol: pgpass, dir: /etc/plumbline/secrets/pg, keys: [pgpass]}
  webhookSecret: {vol: webhook-secret, dir: /etc/plumbline/secrets/webhook, keys: [secret]}
  httpsTls: {vol: https-tls, dir: /etc/plumbline/tls/https, keys: []}
depotHttp:
  tls: {vol: depot-http-tls, dir: /etc/plumbline/tls/depot-http, keys: [tls.crt, tls.key]}
  adminToken: {vol: depot-http-admin, dir: /etc/plumbline/secrets/depot-http, keys: [admin-token]}
  mergeConfidenceKey: {vol: mc-key, dir: /etc/plumbline/mc, keys: [key]}
{{- end -}}

{{- define "plumbline.secretMounts" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $vals := index $root.Values $comp -}}
{{- $table := index (include "plumbline.secretTable" $root | fromYaml) $comp -}}
{{- range $key, $e := $table }}
{{- if index $vals.secretMounts $key }}
- name: {{ $e.vol }}
  mountPath: {{ $e.dir }}
  readOnly: true
{{- end }}
{{- end }}
{{- if and (eq $comp "api") $vals.secretMounts.apiSecrets }}
- name: api-secrets-api
  mountPath: /etc/plumbline/secrets/api
  readOnly: true
- name: api-secrets-ui
  mountPath: /etc/plumbline/secrets/ui
  readOnly: true
{{- end }}
{{- if eq $comp "controller" }}
{{- range $tenant, $secret := $vals.secretMounts.tenants }}
- name: tenant-{{ $tenant }}
  mountPath: /etc/plumbline/secrets/tenants/{{ $tenant }}
  readOnly: true
{{- end }}
{{- end }}
{{- range $i, $m := $vals.extraSecretMounts }}
- name: extra-{{ $i }}
  mountPath: {{ $m.mountPath }}
  readOnly: true
{{- end }}
{{- end -}}

{{- define "plumbline.secretVolumes" -}}
{{- $root := index . 0 -}}
{{- $comp := index . 1 -}}
{{- $vals := index $root.Values $comp -}}
{{- $table := index (include "plumbline.secretTable" $root | fromYaml) $comp -}}
{{- range $key, $e := $table }}
{{- with index $vals.secretMounts $key }}
{{ include "plumbline.secretVolume" (dict "name" $e.vol "secret" . "items" $e.keys) }}
{{- end }}
{{- end }}
{{- if and (eq $comp "api") $vals.secretMounts.apiSecrets }}
{{ include "plumbline.secretVolume" (dict "name" "api-secrets-api" "secret" $vals.secretMounts.apiSecrets "items" (list "server-secret") "optional" true) }}
{{ include "plumbline.secretVolume" (dict "name" "api-secrets-ui" "secret" $vals.secretMounts.apiSecrets "items" (list "session-key" "encryption-key") "optional" true) }}
{{- end }}
{{- if eq $comp "controller" }}
{{- range $tenant, $secret := $vals.secretMounts.tenants }}
{{ include "plumbline.secretVolume" (dict "name" (printf "tenant-%s" $tenant) "secret" $secret) }}
{{- end }}
{{- end }}
{{- range $i, $m := $vals.extraSecretMounts }}
{{ include "plumbline.secretVolume" (dict "name" (printf "extra-%d" $i) "secret" $m.secret) }}
{{- end }}
{{- end -}}

{{/* Probes of Spec 10.1.4 (initial periods). Call: include "plumbline.probes" "http",
or with a scheme: include "plumbline.probes" (list "https" "HTTPS") */}}
{{- define "plumbline.probes" -}}
{{- $port := . -}}
{{- $scheme := "" -}}
{{- if kindIs "slice" . }}{{ $port = index . 0 }}{{ $scheme = index . 1 }}{{ end -}}
livenessProbe:
  httpGet: {path: /livez, port: {{ $port }}{{ with $scheme }}, scheme: {{ . }}{{ end }}}
  periodSeconds: 10
  timeoutSeconds: 2
  failureThreshold: 3
readinessProbe:
  httpGet: {path: /readyz, port: {{ $port }}{{ with $scheme }}, scheme: {{ . }}{{ end }}}
  periodSeconds: 5
  timeoutSeconds: 3
  failureThreshold: 2
{{- end -}}

{{/*
The HTTPS listener of plumbline-webhook and plumbline-api (Spec 11.8.1,
Spec 11.8.2): "true" when the env value PLUMBLINE_SERVER_HTTPS_CONFIG or
PLUMBLINE_SERVER_HTTPS_CONFIG_PATH of the component is set, or, with an
inline configuration, config.server.httpsConfigFile. With
config.existingConfigMap the chart cannot read server.httpsConfigFile of
the ConfigMap and ignores config.server.httpsConfigFile (Spec 10.9.4,
ADR-038), as plumbline.httpDisabled does. Call:
include "plumbline.httpsOn" (list $ "api")
*/}}
{{- define "plumbline.httpsOn" -}}
{{- $root := index . 0 -}}
{{- $vals := index $root.Values (index . 1) -}}
{{- $file := "" -}}
{{- if not ($root.Values.config).existingConfigMap -}}
{{- $file = ((($root.Values.config).server) | default dict).httpsConfigFile -}}
{{- end -}}
{{- if or $file (($vals.env).PLUMBLINE_SERVER_HTTPS_CONFIG) (($vals.env).PLUMBLINE_SERVER_HTTPS_CONFIG_PATH) }}true{{ end -}}
{{- end -}}

{{/*
A listen port of config.server (Spec 9.2): httpPort (default 8080),
metricsPort (default 9090) or jobApiPort (default 8444). The container
ports and the network policy ports use it; the Service ports stay the
numbers of Spec 10.1.4 and map to the container port by name.
Design choice: the job Pods reach the job API on 8444, the port that the
network policy of the chart plumbline-job-namespace names (Spec 10.9.6), so
the chart refuses another jobApiPort. Call:
include "plumbline.port" (list $ "httpPort")
*/}}
{{- define "plumbline.port" -}}
{{- $root := index . 0 -}}
{{- $key := index . 1 -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- $default := get (dict "httpPort" 8080 "metricsPort" 9090 "jobApiPort" 8444) $key -}}
{{- $port := index $server $key | default $default | int -}}
{{- if and (eq $key "jobApiPort") (ne $port 8444) }}
{{- fail (printf "config.server.jobApiPort %d is not supported by the chart: the network policy of the chart plumbline-job-namespace lets the job Pods reach port 8444 only (Spec 10.9.6)" $port) }}
{{- end }}
{{- $port -}}
{{- end -}}

{{/*
"true" when the public listener of plumbline-webhook or plumbline-api serves
no plain HTTP (EE-207): config.server.httpDisabled of the inline
configuration, or with config.existingConfigMap the value of
<component>.env.PLUMBLINE_HTTP_SERVER_DISABLED (Spec 10.9.4, ADR-038).
Call: include "plumbline.httpDisabled" (list $ "api")
*/}}
{{- define "plumbline.httpDisabled" -}}
{{- $root := index . 0 -}}
{{- $vals := index $root.Values (index . 1) -}}
{{- if ($root.Values.config).existingConfigMap -}}
{{- if eq (toString (index (($vals.env) | default dict) "PLUMBLINE_HTTP_SERVER_DISABLED")) "true" }}true{{ end -}}
{{- else if (($root.Values.config).server).httpDisabled }}true{{ end -}}
{{- end -}}

{{/*
The public ports of plumbline-webhook and plumbline-api (Spec 10.9.1, Spec
11.8.1): http (config.server.httpPort, default 8080) unless config.server.httpDisabled, and https
(config.server.httpsPort, default 8443) with an HTTPS configuration. CHK-14
makes sure that httpDisabled has an HTTPS configuration; the chart refuses
the render without one.
Design choice: with httpDisabled the probes use the https port with the
scheme HTTPS, because port 8080 is not served (EE-207); the kubelet does not
verify the certificate. It connects by the Pod IP with no SNI name and no
client certificate (Spec 10.1.4): CHK-14 (Spec 9.8) stops the role when the HTTPS configuration has
no baseConfig or its baseConfig requires a client certificate. Call: include "plumbline.publicPorts" (list $ "api")
*/}}
{{- define "plumbline.publicPorts" -}}
{{- $root := index . 0 -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- if not (include "plumbline.httpDisabled" .) }}
- {name: http, containerPort: {{ include "plumbline.port" (list $root "httpPort") }}, protocol: TCP}
{{- end }}
{{- if include "plumbline.httpsOn" . }}
- {name: https, containerPort: {{ $server.httpsPort | default 8443 }}, protocol: TCP}
{{- end }}
{{- end -}}

{{- define "plumbline.publicProbes" -}}
{{- if include "plumbline.httpDisabled" . }}
{{- if not (include "plumbline.httpsOn" .) }}
{{- $comp := index . 1 -}}
{{- if ((index . 0).Values.config).existingConfigMap }}
{{- fail (printf "%s.env.PLUMBLINE_HTTP_SERVER_DISABLED=true needs an HTTPS configuration: with config.existingConfigMap set %s.env.PLUMBLINE_SERVER_HTTPS_CONFIG_PATH (the server.httpsConfigFile of the ConfigMap) or %s.env.PLUMBLINE_SERVER_HTTPS_CONFIG (CHK-14, EE-207, Spec 10.9.4)" $comp $comp $comp) }}
{{- end }}
{{- fail (printf "config.server.httpDisabled needs an HTTPS configuration: config.server.httpsConfigFile or %s.env.PLUMBLINE_SERVER_HTTPS_CONFIG (CHK-14, EE-207)" $comp) }}
{{- end }}
{{- include "plumbline.probes" (list "https" "HTTPS") }}
{{- else }}
{{- include "plumbline.probes" "http" }}
{{- end }}
{{- end -}}


{{/* The ingress ports of the public listeners in the network policy:
the ports of plumbline.publicPorts. */}}
{{- define "plumbline.publicPolicyPorts" -}}
{{- $root := index . 0 -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- $ports := list -}}
{{- if not (include "plumbline.httpDisabled" .) }}{{ $ports = append $ports (printf `{port: "%s", protocol: TCP}` (include "plumbline.port" (list $root "httpPort"))) }}{{ end -}}
{{- if include "plumbline.httpsOn" . }}{{ $ports = append $ports (printf `{port: "%v", protocol: TCP}` ($server.httpsPort | default 8443)) }}{{ end -}}
{{- join ", " $ports -}}
{{- end -}}

{{/*
The namespace of depot-http for the expression of PlumblineDepotHttpDown
(Spec 10.5.2, ADR-036): the release namespace when this release renders
depot-http; else, with an inline configuration, the namespace of the host
of config.depot.http.adminUrl (<service>.<namespace>.svc, CHK-23); else the
namespace of the default adminUrl of Spec 9.2, plumbline.
Design choice: no chart value of its own. The h3xinfra controller release
(config.existingConfigMap, namespace plumbline-system) renders the rules for
the depot-http of the apps release in the namespace plumbline (Spec 12.2.8).
*/}}
{{- define "plumbline.depotHttpNamespace" -}}
{{- $url := "" -}}
{{- if not .Values.config.existingConfigMap -}}
{{- $url = ((((.Values.config).depot).http).adminUrl) | default "" -}}
{{- end -}}
{{- if .Values.depotHttp.enabled -}}
{{- .Release.Namespace -}}
{{- else if regexMatch "^https://[a-z0-9-]+\\.[a-z0-9-]+\\.svc(\\.cluster\\.local)?(:[0-9]+)?(/.*)?$" $url -}}
{{- index (regexSplit "\\." (trimPrefix "https://" $url) -1) 1 -}}
{{- else -}}
plumbline
{{- end -}}
{{- end -}}

{{/*
Bytes of a quantity of Spec 9.2 or a Kubernetes quantity (the suffixes n,
u, m, k, M, G, T, P, E and Ki to Ei; no exponent form). A number is a
number of bytes: Helm decodes a number of a values file as a float64, which
toString writes in exponent form, so only a string goes through the pattern
(values.schema.json allows a number >= 0). The render fails for another
form. Call: include "plumbline.quantityBytes" (list "depotHttp.storage.size" "20Gi")
*/}}
{{- define "plumbline.quantityBytes" -}}
{{- $name := index . 0 -}}
{{- $v := index . 1 -}}
{{- if or (kindIs "float64" $v) (kindIs "int64" $v) (kindIs "int" $v) -}}
{{- float64 $v -}}
{{- else -}}
{{- $q := $v | toString -}}
{{- if not (regexMatch "^([0-9]+(\\.[0-9]+)?|\\.[0-9]+)([numkMGTPE]|Ki|Mi|Gi|Ti|Pi|Ei)?$" $q) -}}
{{- fail (printf "%s %q is not a quantity, for example 16Gi (Spec 9.2)" $name $q) -}}
{{- end -}}
{{- $num := regexFind "^([0-9]+(\\.[0-9]+)?|\\.[0-9]+)" $q -}}
{{- $suffix := trimPrefix $num $q -}}
{{- $scale := dict "" 1.0 "n" 0.000000001 "u" 0.000001 "m" 0.001 "k" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 "P" 1000000000000000.0 "E" 1000000000000000000.0 "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "Pi" 1125899906842624.0 "Ei" 1152921504606846976.0 -}}
{{- mulf (float64 $num) (get $scale $suffix) -}}
{{- end -}}
{{- end -}}

{{/*
A quantity of Spec 9.2 for an error message: a number as its plain number
of bytes (not in exponent form), else the string.
*/}}
{{- define "plumbline.quantityText" -}}
{{- if or (kindIs "float64" .) (kindIs "int64" .) (kindIs "int" .) -}}
{{- printf "%.0f" (float64 .) -}}
{{- else -}}
{{- toString . -}}
{{- end -}}
{{- end -}}

{{/*
The host list of the release (Spec 6.6, config.DefaultDepotHosts): each
host and its redirect targets. The chart checks it against
depotHttp.egressHosts when the inline configuration has no
depot.http.hosts. charts/ops_test.go keeps it equal to internal/config.
*/}}
{{- define "plumbline.defaultDepotHosts" -}}
- {host: github.com, redirectTargets: [release-assets.githubusercontent.com, objects.githubusercontent.com]}
- {host: containerbase.github.io}
- {host: nodejs.org}
- {host: osv-vulnerabilities.storage.googleapis.com}
{{- end -}}

{{/*
Render checks of depot-http with an inline configuration (Spec 10.9.4,
Spec 9.2, ADR-036). With config.existingConfigMap the chart cannot read the
file: the operator keeps these rules (IN-17).
- config.depot.http.replicaService other than depot-http-headless fails:
  the chart names the headless Service so (ADR-027).
- depotHttp.storage.size must be larger than depot.http.cacheMaxBytes
  (default 16Gi).
- config.depot.http.mirrorPort other than 8443 or adminPort other than 8445
  fails: the Services and the network policies of Spec 10.1.4 and Spec
  12.4.5, and the policy of the chart plumbline-job-namespace (Spec 10.9.6),
  use these ports. Design choice: as for config.server.jobApiPort, the chart
  refuses another value instead of deriving all the ports.
Call: include "plumbline.depotHttpChecks" .
*/}}
{{- define "plumbline.depotHttpChecks" -}}
{{- if not .Values.config.existingConfigMap -}}
{{- $http := (((.Values.config).depot).http) | default dict -}}
{{- if and (hasKey $http "replicaService") (ne (toString $http.replicaService) "depot-http-headless") -}}
{{- fail (printf "config.depot.http.replicaService %q: the chart names the headless Service of depot-http depot-http-headless; leave the key out (Spec 9.2, ADR-027)" (toString $http.replicaService)) -}}
{{- end -}}
{{- if .Values.depotHttp.enabled -}}
{{- range $key, $port := dict "mirrorPort" 8443 "adminPort" 8445 -}}
{{- if and (hasKey $http $key) (ne (int (get $http $key)) $port) -}}
{{- fail (printf "config.depot.http.%s %v is not supported by the chart: the Services and the network policies of depot-http, and the policy of the chart plumbline-job-namespace, use port %d; leave the key out (Spec 10.1.4, Spec 12.4.5)" $key (get $http $key) $port) -}}
{{- end -}}
{{- end -}}
{{- $maxValue := $http.cacheMaxBytes | default "16Gi" -}}
{{- $max := include "plumbline.quantityBytes" (list "config.depot.http.cacheMaxBytes" $maxValue) | float64 -}}
{{- $size := include "plumbline.quantityBytes" (list "depotHttp.storage.size" .Values.depotHttp.storage.size) | float64 -}}
{{- if le $size $max -}}
{{- fail (printf "depotHttp.storage.size %s must be larger than config.depot.http.cacheMaxBytes %s (Spec 10.9.4)" (include "plumbline.quantityText" .Values.depotHttp.storage.size) (include "plumbline.quantityText" $maxValue)) -}}
{{- end -}}
{{- /* Spec 10.9.4 (ADR-039): Merge Confidence on with the default
depot.mergeConfidence.keyFile needs depotHttp.secretMounts.mergeConfidenceKey
or a depotHttp.extraSecretMounts entry at /etc/plumbline/mc, whatever
networkPolicies.enabled says. */ -}}
{{- $mc := (((.Values.config).depot).mergeConfidence) | default dict -}}
{{- $keyDefault := "/etc/plumbline/mc/key" -}}
{{- if and $mc.enabled (eq (toString ($mc.keyFile | default $keyDefault)) $keyDefault) (not .Values.depotHttp.secretMounts.mergeConfidenceKey) -}}
{{- $extraDirs := list -}}
{{- range .Values.depotHttp.extraSecretMounts }}{{ $extraDirs = append $extraDirs (trimSuffix "/" (toString .mountPath)) }}{{ end -}}
{{- if not (has "/etc/plumbline/mc" $extraDirs) -}}
{{- fail "config.depot.mergeConfidence.enabled true with the default config.depot.mergeConfidence.keyFile needs depotHttp.secretMounts.mergeConfidenceKey (the Secret with the key key) or a depotHttp.extraSecretMounts entry at /etc/plumbline/mc (Spec 10.9.4)" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Render check of depot-kv (Spec 6.2, Spec 10.9.4, ADR-040): the memory limit
of the container is at least 2 times depotKv.maxmemory, and at least 512 MiB
above it. The part above maxmemory is for the connections of the jobs and for
the gaps that deleted keys leave in the memory: without it, one job can make
the kernel stop Valkey. maxmemory 0 is no limit for Valkey. A container
without a memory limit has no check.
The units of Valkey: k, m and g are powers of 1000, kb, mb and gb of 1024.
Call: include "plumbline.depotKvChecks" .
*/}}
{{- define "plumbline.depotKvChecks" -}}
{{- $value := .Values.depotKv.maxmemory | toString -}}
{{- $num := regexFind "^[0-9]+" $value -}}
{{- $scale := dict "" 1.0 "b" 1.0 "k" 1000.0 "kb" 1024.0 "m" 1000000.0 "mb" 1048576.0 "g" 1000000000.0 "gb" 1073741824.0 -}}
{{- $max := mulf (float64 $num) (get $scale (trimPrefix $num $value | lower)) -}}
{{- if le $max 0.0 -}}
{{- fail (printf "depotKv.maxmemory %q is no limit for Valkey; set a size, for example 1gb (Spec 6.2)" $value) -}}
{{- end -}}
{{- $limit := (((.Values.depotKv.resources).limits).memory) -}}
{{- if $limit -}}
{{- $need := maxf (mulf $max 2.0) (addf $max 536870912.0) -}}
{{- if lt (include "plumbline.quantityBytes" (list "depotKv.resources.limits.memory" $limit) | float64) $need -}}
{{- fail (printf "depotKv.resources.limits.memory %s is too small for depotKv.maxmemory %s: it must be at least 2 times maxmemory and at least 512 MiB above it, here %.0fMi (Spec 6.2, ADR-040)" (include "plumbline.quantityText" $limit) $value (ceil (divf $need 1048576.0))) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
The mount path of the cache volume of depot-http: depot.http.cacheDir of an
inline configuration, else its default /var/cache/depot-http (Spec 9.2).
*/}}
{{- define "plumbline.depotHttpCacheDir" -}}
{{- $dir := "" -}}
{{- if not .Values.config.existingConfigMap -}}
{{- $dir = ((((.Values.config).depot).http).cacheDir) | default "" -}}
{{- end -}}
{{- $dir | default "/var/cache/depot-http" -}}
{{- end -}}

{{/*
The S3 address of the log store s3 of the inline configuration (Spec
3.5.2, Spec 10.9.4) as JSON {"host", "port"}: the host that plumbline-api
dials, as the store builds it (internal/logstore NewS3), and the port of
the endpoint. host is the endpoint host, else s3.<region>.amazonaws.com;
with the virtual host style (no forcePathStyle and a bucket name without a
dot) the bucket comes in front. port is the endpoint port, else 443 (80 for
an http:// endpoint of the development mode). host is "" when the inline
configuration does not give it. The endpoint is read through
plumbline.urlAddress, so no user information reaches a message, and its
host is lowercase (a DNS name compares without case; the egressHosts
entries are lowercase). TestS3AddressMatchesStore
(charts/logstore_s3_test.go) keeps the rule equal to the store.
Call: include "plumbline.s3Address" . | fromJson
*/}}
{{- define "plumbline.s3Address" -}}
{{- $s3 := ((((.Values.config).logStore).s3) | default dict) -}}
{{- $bucket := (trimPrefix "s3://" (toString ($s3.url | default ""))) | splitList "/" | first -}}
{{- $host := "" -}}
{{- $port := "443" -}}
{{- if $s3.endpoint -}}
{{- $a := include "plumbline.urlAddress" (dict "url" $s3.endpoint "key" "config.logStore.s3.endpoint") | fromJson -}}
{{- $host = $a.host -}}
{{- $port = $a.port -}}
{{- else if $s3.region -}}
{{- $host = printf "s3.%s.amazonaws.com" (toString $s3.region) -}}
{{- end -}}
{{- if and $host $bucket (not $s3.forcePathStyle) (not (contains "." $bucket)) -}}
{{- $host = printf "%s.%s" $bucket $host -}}
{{- end -}}
{{- dict "host" $host "port" $port | toJson -}}
{{- end -}}

{{/*
The origin <scheme>://<authority> of a URL value (Spec 10.9.4 render rules,
ADR-039): the value without its user information, path, query and
fragment. The authority is read as the URL parser of Go reads it: after
"://", up to the first "/", "?" or "#", after the last "@" of that part.
Spec 9.3 allows no secret in a configuration value, and the role refuses a
URL with user information at start without printing it; the chart reads
hosts and ports only from this origin, so its messages never show a
credential. When the authority without user information is not a host
name or an IP address with an optional port (for example a "/" in a
password ends it early), the render fails, and the message names only the
key, never the value (Spec 10.9.4).
Design choice: a host name has only
letters, digits, ".", "-" and "_". An IP literal in brackets is an IPv6
address as netip.ParseAddr of Go reads it: groups of 1 to 4 hex digits, one
"::" for at least one group of zeros, the last 32 bits also as a dotted
IPv4 address; no IPv4 address alone in brackets and no zone (no egress rule
of the chart covers a link-local address). Every authority that passes
also passes the URL parser of Go (TestURLOriginMatchesGo), and no template
calls urlParse on the value, whose error message prints the whole value.
Design choice: a ":" without digits after it is
the default port of the scheme, as Go reads it; the origin drops it.
Call: include "plumbline.urlOrigin" (dict "url" "https://u:p@h:9000/x" "key" "config.logStore.s3.endpoint")
gives https://h:9000
*/}}
{{- define "plumbline.urlOrigin" -}}
{{- $s := toString .url -}}
{{- $scheme := regexFind "^[a-zA-Z][a-zA-Z0-9+.-]*://" $s -}}
{{- $hostPort := regexReplaceAll "(?s)^.*@" (regexFind "^[^/?#]*" (trimPrefix $scheme $s)) "" -}}
{{- $v4 := "((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])" -}}
{{- /* H is one group, V the last 32 bits as IPv4; one alternative for each number of groups before "::". */ -}}
{{- $v6 := "(H:){6}(H:H|V)|::((H:){0,6}H|(H:){0,5}V)?|H::((H:){0,5}H|(H:){0,4}V)?|(H:){1}H::((H:){0,4}H|(H:){0,3}V)?|(H:){2}H::((H:){0,3}H|(H:){0,2}V)?|(H:){3}H::((H:){0,2}H|(H:){0,1}V)?|(H:){4}H::((H:){0,1}H|V)?|(H:){5}H::H?|(H:){6}H::" | replace "H" "[0-9a-fA-F]{1,4}" | replace "V" $v4 -}}
{{- if not (and $scheme (regexMatch (printf "^([A-Za-z0-9._-]+|\\[(%s)\\])(:[0-9]*)?$" $v6) $hostPort)) -}}
{{- fail (printf "%s has no host name or IP address with an optional port after the scheme, so the chart cannot check the network policy for it; the message does not show the value, which may hold credentials (Spec 9.3, Spec 10.9.4)" .key) -}}
{{- end -}}
{{- printf "%s%s" $scheme (trimSuffix ":" $hostPort) -}}
{{- end -}}

{{/*
The host and the port of a URL value (Spec 10.9.4 render rules for the
event sinks, the Merge Confidence upstream and the S3 endpoint, ADR-039)
as JSON {"host", "port"}: the port of the URL, else 443 (80 for an http://
URL of the development mode). host is lowercase and has no brackets. The
URL is read through plumbline.urlOrigin; key is the configuration key of
the value for its failure message. The scheme, host and port come from the
origin with regular expressions, so no parse error can print the value.
Call: include "plumbline.urlAddress" (dict "url" "https://h:8443/x" "key" "config.events.http.url") | fromJson
*/}}
{{- define "plumbline.urlAddress" -}}
{{- $origin := include "plumbline.urlOrigin" . -}}
{{- $host := regexReplaceAll "^[a-zA-Z][a-zA-Z0-9+.-]*://" $origin "" -}}
{{- $port := ternary "80" "443" (eq (lower (regexFind "^[a-zA-Z][a-zA-Z0-9+.-]*" $origin)) "http") -}}
{{- $p := regexFind ":[0-9]+$" $host -}}
{{- if $p -}}
{{- $port = trimPrefix ":" $p -}}
{{- $host = trimSuffix $p $host -}}
{{- end -}}
{{- dict "host" (lower (trimAll "[]" $host)) "port" $port | toJson -}}
{{- end -}}

{{/*
Whether a host is an IPv4 address (Spec 10.9.4 "Host names", Spec 12.4.5):
Cilium toFQDNs allows only the addresses of DNS answers, and a connection
to an IP literal makes no DNS lookup, so an egressHosts entry at an IP
address covers nothing. The egressHosts schema patterns admit no IPv6
address. Output "yes" or "".
Call: include "plumbline.ipv4" "10.1.2.3"
*/}}
{{- define "plumbline.ipv4" -}}
{{- if regexMatch "^[0-9]+(\\.[0-9]+){3}$" (toString .) -}}
yes
{{- end -}}
{{- end -}}

{{/*
Whether a role covers the egress to host:port (Spec 10.9.4, ADR-039): an
egressHosts entry of the role with the same host and port (pairs holds the
entries as "host:port" with the default port of the role resolved), or,
for a host <service>.<namespace>.svc[.cluster.local], an egressEndpoints
entry with that namespace and the port in ports. The chart cannot match
labels to a Service; DT-04 and DT-06 test that part. Output "yes" or "".
Call: include "plumbline.egressCovered" (dict "host" h "port" "443" "pairs" (list) "endpoints" (list))
*/}}
{{- define "plumbline.egressCovered" -}}
{{- $ctx := . -}}
{{- if has (printf "%s:%s" $ctx.host $ctx.port) $ctx.pairs -}}
yes
{{- else if regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\\.svc(\\.cluster\\.local)?$" $ctx.host -}}
{{- $ns := index (splitList "." $ctx.host) 1 -}}
{{- $hit := "" -}}
{{- range $ctx.endpoints -}}
{{- $ports := list -}}
{{- range .ports }}{{ $ports = append $ports (toString (int .)) }}{{ end -}}
{{- if and (eq (toString .namespace) $ns) (has $ctx.port $ports) }}{{ $hit = "yes" }}{{ end -}}
{{- end -}}
{{- $hit -}}
{{- end -}}
{{- end -}}

{{/*
The plain Kafka brokers of the inline configuration (Spec 10.9.4, ADR-039)
as a JSON list of {"host", "port"}: each entry of metadata.broker.list or
bootstrap.servers in config.events.kafka.producerGlobalConfig. A broker
without a port has the port 9092 (the librdkafka default). A file:// or
base64:// broker list is not checked, so it gives no entry.
Call: include "plumbline.kafkaBrokers" . | fromJsonArray
*/}}
{{- define "plumbline.kafkaBrokers" -}}
{{- $global := (((((.Values.config).events).kafka).producerGlobalConfig) | default dict) -}}
{{- $out := list -}}
{{- range $key := list "metadata.broker.list" "bootstrap.servers" -}}
{{- $v := toString (get $global $key | default "") -}}
{{- if and $v (not (hasPrefix "file://" $v)) (not (hasPrefix "base64://" $v)) -}}
{{- range splitList "," $v -}}
{{- $b := trim . -}}
{{- if $b -}}
{{- $port := "9092" -}}
{{- $p := regexFind ":[0-9]+$" $b -}}
{{- if $p }}{{ $port = trimPrefix ":" $p }}{{ $b = trimSuffix $p $b }}{{ end -}}
{{- $out = append $out (dict "host" (lower (trimAll "[]" $b)) "port" $port) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $out | toJson -}}
{{- end -}}

{{/*
The files that the Kafka sink of the inline configuration reads (Spec
10.9.4, ADR-039) as a JSON list of {"key", "path"}: each file:// value and
each plain ssl.*.location path of producerGlobalConfig and topicConfig. A
base64:// value needs no mount. key is the configuration path of the value.
Call: include "plumbline.kafkaFiles" . | fromJsonArray
*/}}
{{- define "plumbline.kafkaFiles" -}}
{{- $kafka := ((((.Values.config).events).kafka) | default dict) -}}
{{- $out := list -}}
{{- range $map := list "producerGlobalConfig" "topicConfig" -}}
{{- range $k, $v := (get $kafka $map | default dict) -}}
{{- $s := toString $v -}}
{{- if hasPrefix "file://" $s -}}
{{- $out = append $out (dict "key" (printf "config.events.kafka.%s.%s" $map $k) "path" (trimPrefix "file://" $s)) -}}
{{- else if and (hasPrefix "ssl." $k) (hasSuffix ".location" $k) (not (hasPrefix "base64://" $s)) $s -}}
{{- $out = append $out (dict "key" (printf "config.events.kafka.%s.%s" $map $k) "path" $s) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $out | toJson -}}
{{- end -}}

{{/*
The toEndpoints rules of <component>.egressEndpoints (Spec 10.9.4,
ADR-039): one rule for each entry, with the label
k8s:io.kubernetes.pod.namespace set to namespace (it wins over the same key
in matchLabels), the given labels and the ports on TCP.
Call: include "plumbline.egressEndpointRules" (list "api" .Values.api.egressEndpoints)
*/}}
{{- define "plumbline.egressEndpointRules" -}}
{{- $comp := index . 0 -}}
{{- range (index . 1) }}
# {{ $comp }}.egressEndpoints: a peer in the cluster (Spec 10.9.4, ADR-039).
- toEndpoints:
    - matchLabels: {{ merge (dict "k8s:io.kubernetes.pod.namespace" (toString .namespace)) (deepCopy .matchLabels) | toJson }}
  toPorts:
    - ports: [{{ range $i, $p := .ports }}{{ if $i }}, {{ end }}{port: "{{ int $p }}", protocol: TCP}{{ end }}]
{{- end }}
{{- end -}}
