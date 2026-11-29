{{/* Helpers of the chart plumbline-job-namespace (Spec 10.9.6). */}}

{{- define "jobns.labels" -}}
app.kubernetes.io/part-of: plumbline
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* The CEL list literal of fullImagePools, for example ['default-full']. */}}
{{- define "jobns.fullImagePools" -}}
{{- $items := list -}}
{{- range .Values.fullImagePools -}}
{{- $items = append $items (printf "'%s'" .) -}}
{{- end -}}
[{{ join ", " $items }}]
{{- end -}}
