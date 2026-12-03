{{- /*
SPDX-License-Identifier: AGPL-3.0-only
Copyright (c) 2026, RooyeKhat Media Co
*/ -}}
{{- define "kingres-operator.selectorLabels" -}}
app.kubernetes.io/name: kingres-operator
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{- define "kingres-operator.labels" -}}
{{ include "kingres-operator.selectorLabels" . }}
app.kubernetes.io/part-of: kingresdb
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | quote }}
{{- end -}}

{{- define "kingres-operator.image" -}}
{{- $tag := default .Chart.AppVersion .Values.image.tag -}}
{{- if .Values.image.digest -}}
{{- printf "%s:%s@%s" .Values.image.repository $tag .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end -}}
{{- end -}}
