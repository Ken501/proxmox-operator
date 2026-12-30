{{- define "proxmox-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "proxmox-operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else if contains (include "proxmox-operator.name" .) .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name (include "proxmox-operator.name" .) | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{- define "proxmox-operator.selectorLabels" -}}
app.kubernetes.io/name: {{ include "proxmox-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "proxmox-operator.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "proxmox-operator.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "proxmox-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "proxmox-operator.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* The Secrets of the webhooks, as a JSON list. HostConfigs can't use them. */}}
{{- define "proxmox-operator.webhookSecrets" -}}
{{- $secrets := list }}
{{- with .Values.notifications }}
{{- if .enabled }}
{{- $secrets = append $secrets .existingSecret }}
{{- range .webhooks }}
{{- $secrets = append $secrets .existingSecret }}
{{- end }}
{{- end }}
{{- end }}
{{- $secrets | compact | uniq | toJson }}
{{- end }}
