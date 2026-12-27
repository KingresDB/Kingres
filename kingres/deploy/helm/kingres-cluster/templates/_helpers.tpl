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

{{- /*
kingres.cidrHostBits: the argument is a network in CIDR form that has already passed the shape check. It prints the network that
the person meant (the host bits cleared, for example 10.1.0.0/16 for 10.1.2.3/16) when the address has host bits set, and nothing
when it has none. IPv4 and IPv6 are done by arithmetic on the octets and the groups (Helm has no network functions). An IPv6 address
with an IPv4 tail (::ffff:1.2.3.4) is not judged (the value is passed on as written; kingresd still masks it). Every CIDR value of the chart goes through this one helper (validate.yaml).
*/ -}}
{{- define "kingres.cidrHostBits" -}}
{{- $parts := splitList "/" . -}}
{{- $addr := index $parts 0 -}}
{{- $n := int (atoi (index $parts 1)) -}}
{{- $pow2 := list 1 2 4 8 16 32 64 128 256 512 1024 2048 4096 8192 16384 32768 65536 -}}
{{- $v6 := contains ":" $addr -}}
{{- $groups := list -}}
{{- if and $v6 (not (contains "." $addr)) -}}
{{- if contains "::" $addr -}}
{{- $lr := splitList "::" $addr -}}
{{- if eq (len $lr) 2 -}}
{{- $l := list -}}{{- if index $lr 0 -}}{{- $l = splitList ":" (index $lr 0) -}}{{- end -}}
{{- $r := list -}}{{- if index $lr 1 -}}{{- $r = splitList ":" (index $lr 1) -}}{{- end -}}
{{- if lt (add (len $l) (len $r)) 8 -}}
{{- $groups = $l -}}
{{- range until (int (sub 8 (add (len $l) (len $r)))) -}}{{- $groups = append $groups "0" -}}{{- end -}}
{{- range $r -}}{{- $groups = append $groups . -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- $groups = splitList ":" $addr -}}
{{- end -}}
{{- else if not $v6 -}}
{{- $groups = splitList "." $addr -}}
{{- end -}}
{{- $width := 8 -}}{{- $count := 4 -}}
{{- if $v6 -}}{{- $width = 16 -}}{{- $count = 8 -}}{{- end -}}
{{- if eq (len $groups) $count -}}
{{- $masked := list -}}
{{- $changed := false -}}
{{- range $i, $g := $groups -}}
{{- $val := 0 -}}
{{- if $v6 -}}{{- $val = int (printf "0x%s" $g) -}}{{- else -}}{{- $val = int (atoi $g) -}}{{- end -}}
{{- $keep := int (max 0 (min $width (sub $n (mul $width $i)))) -}}
{{- $block := int (index $pow2 (int (sub $width $keep))) -}}
{{- $m := int (mul (div $val $block) $block) -}}
{{- if ne $m $val -}}{{- $changed = true -}}{{- end -}}
{{- $masked = append $masked $m -}}
{{- end -}}
{{- if $changed -}}
{{- if $v6 -}}
{{- $bestStart := 0 -}}{{- $bestLen := 0 -}}{{- $curStart := 0 -}}{{- $curLen := 0 -}}
{{- range $i, $m := $masked -}}
{{- if eq (int $m) 0 -}}
{{- if eq $curLen 0 -}}{{- $curStart = $i -}}{{- end -}}
{{- $curLen = add $curLen 1 -}}
{{- if gt $curLen $bestLen -}}{{- $bestStart = $curStart -}}{{- $bestLen = $curLen -}}{{- end -}}
{{- else -}}{{- $curLen = 0 -}}{{- end -}}
{{- end -}}
{{- $hex := list -}}
{{- range $masked -}}{{- $hex = append $hex (printf "%x" (int .)) -}}{{- end -}}
{{- if ge (int $bestLen) 2 -}}
{{- printf "%s::%s/%d" (join ":" (slice $hex 0 (int $bestStart))) (join ":" (slice $hex (int (add $bestStart $bestLen)) 8)) $n -}}
{{- else -}}
{{- printf "%s/%d" (join ":" $hex) $n -}}
{{- end -}}
{{- else -}}
{{- $dec := list -}}
{{- range $masked -}}{{- $dec = append $dec (toString .) -}}{{- end -}}
{{- printf "%s/%d" (join "." $dec) $n -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /*
kingres.cidrNet: the network to use for one range value. A CIDR with host bits set (10.42.7.9/16) gives the network (10.42.0.0/16);
anything else (a network without host bits, a bare address) is returned as it is. kingresd masks KINGRES_TRUSTED_PROXIES and nginx
masks its source ranges, so a value with host bits has always worked: the chart does not refuse it (the refusal is for
initial.networkRules, which kingresd refuses) but renders the network and says so in NOTES.txt.
*/ -}}
{{- define "kingres.cidrNet" -}}
{{- $v := toString . -}}
{{- $fix := "" -}}
{{- if regexMatch "^[0-9a-fA-F:.]+/[0-9]+$" $v -}}{{- $fix = include "kingres.cidrHostBits" $v -}}{{- end -}}
{{- if $fix -}}{{- $fix -}}{{- else -}}{{- $v -}}{{- end -}}
{{- end -}}

{{- /* kingres.netsJoined: the networks of a list of range values, comma separated (see kingres.cidrNet). */ -}}
{{- define "kingres.netsJoined" -}}
{{- $o := list -}}
{{- range . -}}{{- $o = append $o (include "kingres.cidrNet" .) -}}{{- end -}}
{{- join "," $o -}}
{{- end -}}

{{- /*
Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, ADR 0086). The runner is a sidecar container of every server pod. The operator's builder
(kingres/operator/internal/builder/cdc.go) renders the same pod, and the golden test of K12 compares the two.
*/ -}}

{{- /* The tag of the runner image: cdc.runner.tag, or the appVersion (one version for the server and the sidecar). */ -}}
{{- define "kingres.cdcRunnerTag" -}}
{{- default .Chart.AppVersion .Values.cdc.runner.tag -}}
{{- end -}}

{{- /* The runner image reference. */ -}}
{{- define "kingres.cdcRunnerImage" -}}
{{- $ref := printf "%s:%s" (default "kingres/cdc-runner" .Values.cdc.runner.image) (include "kingres.cdcRunnerTag" .) -}}
{{- if .Values.cdc.runner.digest -}}
{{- printf "%s@%s" $ref .Values.cdc.runner.digest -}}
{{- else -}}
{{- $ref -}}
{{- end -}}
{{- end -}}

{{- /* A quantity of the sidecar in MiB; only Mi and Gi. */ -}}
{{- define "kingres.cdcMiB" -}}
{{- $q := toString . -}}
{{- if not (regexMatch "^[1-9][0-9]*(Mi|Gi)$" $q) -}}
{{- fail (printf "%q must be a whole number with the suffix Mi or Gi" $q) -}}
{{- end -}}
{{- $n := int64 (regexFind "^[0-9]+" $q) -}}
{{- if hasSuffix "Gi" $q -}}{{- mul $n 1024 -}}{{- else -}}{{- $n -}}{{- end -}}
{{- end -}}

{{- /* The floor of the sidecar's memory: maxRunners x (heapMB + 512) + 128 MiB. */ -}}
{{- define "kingres.cdcMemFloorMiB" -}}
{{- add (mul (int .Values.cdc.runner.maxRunners) (add (int .Values.cdc.runner.heapMB) 512)) 128 -}}
{{- end -}}

{{- /* The memory limit and request of the sidecar: the given one, or the floor. */ -}}
{{- define "kingres.cdcMemory" -}}
{{- if .Values.cdc.runner.resources.memory -}}
{{- .Values.cdc.runner.resources.memory -}}
{{- else -}}
{{- printf "%dMi" (int (include "kingres.cdcMemFloorMiB" .)) -}}
{{- end -}}
{{- end -}}

{{- /* The file name of a driver: the last element of the path of its URL. */ -}}
{{- define "kingres.cdcDriverFile" -}}
{{- last (splitList "/" (first (splitList "?" (first (splitList "#" .))))) -}}
{{- end -}}

{{- /* The list of drivers as the init container reads it (the variable KINGRES_CDC_DRIVERS); the keys are written in sorted order by toJson. */ -}}
{{- define "kingres.cdcDriversJSON" -}}
{{- $l := list -}}
{{- range .Values.cdc.drivers -}}
{{- $m := dict "kind" .kind "url" .url "sha256" .sha256 -}}
{{- if .authSecret -}}{{- $_ := set $m "authDir" (printf "/run/cdc-driver-auth/%s" .kind) -}}{{- end -}}
{{- $l = append $l $m -}}
{{- end -}}
{{- toJson $l -}}
{{- end -}}

{{- /* The security context of the sidecar and of its init container: the context of every container, with the user 10002. */ -}}
{{- define "kingres.cdcSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
privileged: false
runAsNonRoot: true
runAsUser: 10002
runAsGroup: 10002
capabilities:
  drop:
    - ALL
seccompProfile:
  type: {{ .Values.podSecurity.seccompProfile | default "RuntimeDefault" }}
{{- end -}}

{{- /* The drivers that have a login, one per kind (the login is mounted per kind): "kind|secret" lines. */ -}}
{{- define "kingres.cdcAuthKinds" -}}
{{- $seen := dict -}}
{{- range .Values.cdc.drivers -}}
{{- if and .authSecret (not (hasKey $seen .kind)) -}}
{{- $_ := set $seen .kind .authSecret -}}
{{- end -}}
{{- end -}}
{{- range $k := (keys $seen | sortAlpha) -}}
{{- printf "%s|%s\n" $k (get $seen $k) -}}
{{- end -}}
{{- end -}}
