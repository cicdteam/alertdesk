{{- define "alertdesk.selectorLabels" -}}
app.kubernetes.io/name: alertdesk
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "alertdesk.labels" -}}
{{ include "alertdesk.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end }}
