{{- define "kubezilla.name" -}}
kubezilla
{{- end -}}

{{- define "kubezilla.labels" -}}
app.kubernetes.io/name: kubezilla
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
helm.sh/chart: kubezilla-{{ .Chart.Version }}
{{- end -}}

{{- define "kubezilla.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{ default "kubezilla" .Values.serviceAccount.name }}
{{- else -}}
{{ default "default" .Values.serviceAccount.name }}
{{- end -}}
{{- end -}}
