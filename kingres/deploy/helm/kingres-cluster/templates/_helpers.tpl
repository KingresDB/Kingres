{{- /*
SPDX-License-Identifier: AGPL-3.0-only
Copyright (c) 2026, RooyeKhat Media Co

Helpers of the kingres-cluster chart. Every rule that refuses to render lives
here or in validate.yaml so that a refusal has one message and one place.
*/ -}}

{{- /* The cluster name N: the release name. It is the StatefulSet name and the prefix of every object. */ -}}
{{- define "kingres.name" -}}
{{- .Release.Name -}}
{{- end -}}

{{- /* The fixed name of the headless Service (design section 6): one cluster per namespace. */ -}}
{{- define "kingres.hl" -}}
kingres-hl
{{- end -}}

{{- define "kingres.major" -}}
{{- required "postgresMajor is required: set it to 18 or 19 (there is no default, the major of the image is never chosen silently)" .Values.postgresMajor | toString -}}
{{- end -}}

{{- define "kingres.selectorLabels" -}}
app.kubernetes.io/name: kingres
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/component: server
{{- end -}}

{{- define "kingres.labels" -}}
{{ include "kingres.selectorLabels" . }}
app.kubernetes.io/part-of: kingresdb
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | quote }}
{{- end -}}

{{- /* Labels of an object that is not a server pod (a Job, a ConfigMap of the formation). */ -}}
{{- define "kingres.formationLabels" -}}
app.kubernetes.io/name: kingres
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/component: formation
app.kubernetes.io/part-of: kingresdb
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
{{- end -}}

{{- /* The prefix of the Secrets of the cluster (13.3): auth.existingSecret, or the release name. */ -}}
{{- define "kingres.secretPrefix" -}}
{{- default .Release.Name .Values.auth.existingSecret -}}
{{- end -}}

{{- /* The Secret that holds the REST certificate. */ -}}
{{- define "kingres.tlsSecret" -}}
{{- if .Values.tls.existingSecret -}}
{{- .Values.tls.existingSecret -}}
{{- else -}}
{{- printf "%s-rest-tls" .Release.Name -}}
{{- end -}}
{{- end -}}

{{- /*
A memory quantity in MiB. Only the binary suffixes Mi, Gi and Ti are accepted,
so that the quota and the shared-memory size are exact; anything else fails.
*/ -}}
{{- define "kingres.memMiB" -}}
{{- $q := toString . -}}
{{- if not (regexMatch "^[1-9][0-9]*(Mi|Gi|Ti)$" $q) -}}
{{- fail (printf "resources.memory must be a whole number with the suffix Mi, Gi or Ti (for example 8Gi), got %q" $q) -}}
{{- end -}}
{{- $n := int64 (regexFind "^[0-9]+" $q) -}}
{{- if hasSuffix "Ti" $q -}}{{- mul $n 1048576 -}}
{{- else if hasSuffix "Gi" $q -}}{{- mul $n 1024 -}}
{{- else -}}{{- $n -}}
{{- end -}}
{{- end -}}

{{- /* The quota given to initCluster and joinCluster (design section 12): floor(L x 0.5 / (1 + standbys)), at least 512. */ -}}
{{- define "kingres.quotaMiB" -}}
{{- $l := int64 (include "kingres.memMiB" .Values.resources.memory) -}}
{{- $per := add 1 (int .Values.replication.standbysPerGroup) -}}
{{- $q := div (div $l 2) $per -}}
{{- if lt $q 512 -}}512{{- else -}}{{- $q -}}{{- end -}}
{{- end -}}

{{- /* The shared-memory limit in MiB: values.shm.sizeLimit, or the smaller of 1 GiB and one eighth of the memory limit. */ -}}
{{- define "kingres.shmMiB" -}}
{{- if .Values.shm.sizeLimit -}}
{{- include "kingres.memMiB" .Values.shm.sizeLimit -}}
{{- else -}}
{{- $l := int64 (include "kingres.memMiB" .Values.resources.memory) -}}
{{- $e := div $l 8 -}}
{{- if gt $e 1024 -}}1024{{- else -}}{{- $e -}}{{- end -}}
{{- end -}}
{{- end -}}

{{- /* The image tag: <appVersion>-pg<major>[-full], or the given tag, which must name the major. */ -}}
{{- define "kingres.imageTag" -}}
{{- $major := include "kingres.major" . -}}
{{- if .Values.image.tag -}}
{{- .Values.image.tag -}}
{{- else -}}
{{- $suffix := ternary "-full" "" (eq (toString .Values.image.variant) "full") -}}
{{- printf "%s-pg%s%s" .Chart.AppVersion $major $suffix -}}
{{- end -}}
{{- end -}}

{{- /* The image reference. A digest, when given, is appended to the tag (the kubelet uses the digest; the tag keeps the major visible). */ -}}
{{- define "kingres.image" -}}
{{- $ref := printf "%s:%s" .Values.image.repository (include "kingres.imageTag" .) -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" $ref .Values.image.digest -}}
{{- else -}}
{{- $ref -}}
{{- end -}}
{{- end -}}

{{- define "kingres.operatorImage" -}}
{{- $tag := default .Chart.AppVersion .Values.formation.image.tag -}}
{{- if .Values.formation.image.digest -}}
{{- printf "%s:%s@%s" .Values.formation.image.repository $tag .Values.formation.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.formation.image.repository $tag -}}
{{- end -}}
{{- end -}}

{{- /* The security context of every container of the chart (design 8.4). */ -}}
{{- define "kingres.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
privileged: false
runAsNonRoot: true
runAsUser: 10001
runAsGroup: 10001
capabilities:
  drop:
    - ALL
seccompProfile:
  type: {{ .Values.podSecurity.seccompProfile | default "RuntimeDefault" }}
{{- end -}}

{{- /* The id of server <i>: <pod>.kingres-hl.<ns>.svc */ -}}
{{- define "kingres.serverId" -}}
{{- printf "%s-%d.%s.%s.svc" .name (int .i) (include "kingres.hl" .) .ns -}}
{{- end -}}

{{- /* A generated Secret value (base64): the existing one when the Secret exists, a new random one otherwise. */ -}}
{{- define "kingres.genOrKeep" -}}
{{- $v := "" -}}
{{- if and .old .old.data -}}{{- $v = (get .old.data .key) | default "" -}}{{- end -}}
{{- if $v -}}{{- $v -}}{{- else -}}{{- randAlphaNum (int .len) | b64enc -}}{{- end -}}
{{- end -}}
