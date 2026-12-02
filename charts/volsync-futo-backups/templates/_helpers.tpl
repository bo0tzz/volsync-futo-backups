{{- define "volsync-futo-backups.selectorLabels" -}}
app.kubernetes.io/name: volsync-futo-backups
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "volsync-futo-backups.labels" -}}
{{ include "volsync-futo-backups.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end }}
