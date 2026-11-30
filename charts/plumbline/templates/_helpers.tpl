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
The render fails if a rendered Plumbline role has none (Spec 10.9.4).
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
{{- if has $k (list "PLUMBLINE_SERVER_PORT" "PLUMBLINE_SERVER_HTTPS_PORT" "PLUMBLINE_SERVER_METRICS_PORT" "PLUMBLINE_SERVER_JOB_API_PORT" "PLUMBLINE_HTTP_SERVER_DISABLED") }}
{{- fail (printf "%s.env must not set %s: the chart takes the ports, the probes and the network policy from config.server; set the key there (Spec 9.2, Spec 10.1.4)" $comp $k) }}
{{- end }}
{{- /* An environment value wins over the YAML file (Spec 9.1); the chart
derives the log-store volume and the replica rule (Spec 3.5, Spec 9.2
logStore.sharedVolume), the depot-http replicas (ADR-027) and the Pod grace
(server.shutdownGrace) from these keys, so it refuses them in env. */}}
{{- if has $k (list "PLUMBLINE_LOG_STORE" "PLUMBLINE_LOG_HISTORY_DIR" "PLUMBLINE_LOG_STORE_SHARED_VOLUME") }}
{{- fail (printf "%s.env must not set %s: the chart takes the log-store volume and the replica rule from config.logStore; set the key there (Spec 3.5, Spec 9.2)" $comp $k) }}
{{- end }}
{{- if eq $k "PLUMBLINE_DEPOT_HTTP_REPLICAS" }}
{{- fail (printf "%s.env must not set %s: the chart sets depot.http.replicas from depotHttp.replicas; set depotHttp.replicas (Spec 10.9.4, ADR-027)" $comp $k) }}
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
webhook:
  pgpass: {vol: pgpass, dir: /etc/plumbline/secrets/pg, keys: [pgpass]}
  webhookSecret: {vol: webhook-secret, dir: /etc/plumbline/secrets/webhook, keys: [secret]}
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
Spec 11.8.2): "true" when config.server.httpsConfigFile or the env value
PLUMBLINE_SERVER_HTTPS_CONFIG of the component is set. Call:
include "plumbline.httpsOn" (list $ "api")
*/}}
{{- define "plumbline.httpsOn" -}}
{{- $root := index . 0 -}}
{{- $vals := index $root.Values (index . 1) -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- if or $server.httpsConfigFile (($vals.env).PLUMBLINE_SERVER_HTTPS_CONFIG) (($vals.env).PLUMBLINE_SERVER_HTTPS_CONFIG_PATH) }}true{{ end -}}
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
The public ports of plumbline-webhook and plumbline-api (Spec 10.9.1, Spec
11.8.1): http (config.server.httpPort, default 8080) unless config.server.httpDisabled, and https
(config.server.httpsPort, default 8443) with an HTTPS configuration. CHK-14
makes sure that httpDisabled has an HTTPS configuration; the chart refuses
the render without one.
Design choice: with httpDisabled the probes use the https port with the
scheme HTTPS, because port 8080 is not served (EE-207); the kubelet does not
verify the certificate. Call: include "plumbline.publicPorts" (list $ "api")
*/}}
{{- define "plumbline.publicPorts" -}}
{{- $root := index . 0 -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- if not $server.httpDisabled }}
- {name: http, containerPort: {{ include "plumbline.port" (list $root "httpPort") }}, protocol: TCP}
{{- end }}
{{- if include "plumbline.httpsOn" . }}
- {name: https, containerPort: {{ $server.httpsPort | default 8443 }}, protocol: TCP}
{{- end }}
{{- end -}}

{{- define "plumbline.publicProbes" -}}
{{- $root := index . 0 -}}
{{- $server := (($root.Values.config).server) | default dict -}}
{{- if $server.httpDisabled }}
{{- if not (include "plumbline.httpsOn" .) }}
{{- fail (printf "config.server.httpDisabled needs an HTTPS configuration: config.server.httpsConfigFile or %s.env.PLUMBLINE_SERVER_HTTPS_CONFIG (CHK-14, EE-207)" (index . 1)) }}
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
{{- if not $server.httpDisabled }}{{ $ports = append $ports (printf `{port: "%s", protocol: TCP}` (include "plumbline.port" (list $root "httpPort"))) }}{{ end -}}
{{- if include "plumbline.httpsOn" . }}{{ $ports = append $ports (printf `{port: "%v", protocol: TCP}` ($server.httpsPort | default 8443)) }}{{ end -}}
{{- join ", " $ports -}}
{{- end -}}
