// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package builder makes the Kubernetes objects of a KingresCluster. It builds
// the same pod as the Helm chart (design K12): a golden test renders nothing but
// compares this output with the chart's own golden files, after the labels that
// name the manager are removed. A change to one that is not made to the other
// fails that test.
package builder

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// DefaultGrace is the stop time of a pod: the stop of kingresd and of its
// instances takes about 135 s at worst (design K9).
const DefaultGrace int64 = 180

const HeadlessName = v1.HeadlessServiceName

// seedScript is the script of the init container that seeds the setup token
// (design 13.2). It is the same text as in the chart's StatefulSet; the golden
// test compares the two.
const seedScript = `set -eu
umask 077
dir=/var/lib/kingres
state="$dir/node-state.json"
if [ -f "$state" ] && ! grep -Eq '"state"[[:space:]]*:[[:space:]]*"uninitialized"' "$state"; then
  exit 0
fi
key="$(cat /run/formation/key)"
[ "${#key}" -ge 43 ] || { echo "formation key is too short" >&2; exit 1; }
token="$(printf 'kingres-setup-token/1\0%s\0%s' "$key" "$KINGRES_SERVER_HOST" | sha256sum | cut -d' ' -f1)"
printf '%s\n' "$token" > "$dir/setup-token.new"
mv -f "$dir/setup-token.new" "$dir/setup-token"
`

// SelectorLabels are the labels that select the pods of the cluster.
func SelectorLabels(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "kingres",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "server",
	}
}

// Labels are the labels of every object of the cluster.
func Labels(name string) map[string]string {
	l := SelectorLabels(name)
	l["app.kubernetes.io/part-of"] = "kingresdb"
	l["app.kubernetes.io/managed-by"] = "kingres-operator"
	return l
}

// SecretPrefix is the prefix of the Secrets of the cluster (design 13.3).
func SecretPrefix(kc *v1.KingresCluster) string {
	if kc.Spec.Auth.SecretPrefix != "" {
		return kc.Spec.Auth.SecretPrefix
	}
	return kc.Name
}

// TLSSecret is the Secret with the REST certificate.
func TLSSecret(kc *v1.KingresCluster) string {
	if kc.Spec.TLS.Mode == "secret" && kc.Spec.TLS.SecretName != "" {
		return kc.Spec.TLS.SecretName
	}
	return kc.Name + "-rest-tls"
}

// ImageTag is <version>-pg<major>[-full].
func ImageTag(kc *v1.KingresCluster) string {
	t := fmt.Sprintf("%s-pg%d", kc.Spec.Version, kc.Spec.PostgresMajor)
	if kc.Spec.Image.Variant == "full" {
		t += "-full"
	}
	return t
}

// Image is the image reference; a digest is appended to the tag.
func Image(kc *v1.KingresCluster) string {
	repo := kc.Spec.Image.Repository
	if repo == "" {
		repo = "kingres/kingres"
	}
	ref := repo + ":" + ImageTag(kc)
	if kc.Spec.Image.Digest != "" {
		ref += "@" + kc.Spec.Image.Digest
	}
	return ref
}

func shmMiB(limitMiB int64) int64 {
	if e := limitMiB / 8; e < 1024 {
		return e
	}
	return 1024
}

func boolp(b bool) *bool    { return &b }
func int64p(i int64) *int64 { return &i }
func int32p(i int32) *int32 { return &i }

func containerSecurity() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: boolp(false),
		ReadOnlyRootFilesystem:   boolp(true),
		Privileged:               boolp(false),
		RunAsNonRoot:             boolp(true),
		RunAsUser:                int64p(10001),
		RunAsGroup:               int64p(10001),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func serverHostEnv() []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
		{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}},
		{Name: "KINGRES_SERVER_HOST", Value: "$(POD_NAME)." + HeadlessName + ".$(POD_NAMESPACE).svc"},
	}
}

func httpsGet(path string) corev1.ProbeHandler {
	return corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromString("rest"), Scheme: corev1.URISchemeHTTPS}}
}

// StatefulSet builds the StatefulSet of a cluster: one pod is one server (K-c),
// Parallel, OnDelete and Retain (R1 to R3) and not choices.
func StatefulSet(kc *v1.KingresCluster) (*appsv1.StatefulSet, error) {
	s := &kc.Spec
	memMiB, err := v1.MemoryMiB(s.Resources.Memory)
	if err != nil {
		return nil, err
	}
	prefix := SecretPrefix(kc)
	image := Image(kc)
	pull := corev1.PullPolicy(s.Image.PullPolicy)
	if pull == "" {
		pull = corev1.PullIfNotPresent
	}
	cpu := s.Resources.CPU
	if cpu == "" {
		cpu = "1"
	}

	labels := Labels(kc.Name)
	podLabels := Labels(kc.Name)
	podLabels["kingres.db/postgres-major"] = fmt.Sprint(s.PostgresMajor)
	variant := s.Image.Variant
	if variant == "" {
		variant = "plain"
	}
	podLabels["kingres.db/image-variant"] = variant

	env := append(serverHostEnv(),
		corev1.EnvVar{Name: "KINGRES_LISTEN", Value: "0.0.0.0:8091"},
		corev1.EnvVar{Name: "KINGRES_INTERNAL_LISTEN", Value: "0.0.0.0:8092"},
		corev1.EnvVar{Name: "KINGRES_ORCHESTRATOR", Value: "kubernetes"},
		// the PostgreSQL certificate also names the client Service, so that sslmode=verify-full works through it (from 0.4.0)
		corev1.EnvVar{Name: "KINGRES_CERTIFICATE_DNS_NAMES", Value: ClientServiceDNSNames(kc)},
		corev1.EnvVar{Name: "KINGRES_ALLOW_REMOTE_SETUP", Value: "true"},
		corev1.EnvVar{Name: "KINGRES_STANDBY_PORT_BASE", Value: "6432"},
		corev1.EnvVar{Name: "KINGRES_STANDBY_PORT_END", Value: "6531"},
		corev1.EnvVar{Name: "KINGRES_TLS_CERT_FILE", Value: "/etc/kingres/rest-tls/tls.crt"},
		corev1.EnvVar{Name: "KINGRES_TLS_KEY_FILE", Value: "/etc/kingres/rest-tls/tls.key"},
	)
	if ing := s.Services.Console.Ingress; ing.Enabled {
		env = append(env, corev1.EnvVar{Name: "KINGRES_TRUSTED_PROXIES", Value: strings.Join(v1.MaskedRangeList(ing.TrustedProxyRanges), ",")})
	}
	env = append(env, cdcKingresdEnv(kc)...)

	limits := corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(s.Resources.Memory)}
	if s.Resources.CPULimit != "" {
		limits[corev1.ResourceCPU] = resource.MustParse(s.Resources.CPULimit)
	}

	selector := SelectorLabels(kc.Name)
	var anti corev1.PodAntiAffinity
	term := corev1.PodAffinityTerm{TopologyKey: "kubernetes.io/hostname", LabelSelector: &metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)}}
	if s.Scheduling.AntiAffinity == "required" {
		anti.RequiredDuringSchedulingIgnoredDuringExecution = []corev1.PodAffinityTerm{term}
	} else {
		anti.PreferredDuringSchedulingIgnoredDuringExecution = []corev1.WeightedPodAffinityTerm{{Weight: 100, PodAffinityTerm: term}}
	}
	var spread []corev1.TopologySpreadConstraint
	if s.Scheduling.TopologySpread {
		spread = []corev1.TopologySpreadConstraint{{
			MaxSkew: 1, TopologyKey: "topology.kubernetes.io/zone", WhenUnsatisfiable: corev1.ScheduleAnyway,
			LabelSelector: &metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)},
		}}
	}
	nodeSel := map[string]string{"kubernetes.io/arch": "amd64"}
	for k, v := range s.Scheduling.NodeSelector {
		nodeSel[k] = v
	}
	var pullSecrets []corev1.LocalObjectReference
	for _, n := range s.Image.PullSecrets {
		pullSecrets = append(pullSecrets, corev1.LocalObjectReference{Name: n})
	}

	accessModes := []corev1.PersistentVolumeAccessMode{}
	for _, m := range s.Storage.AccessModes {
		accessModes = append(accessModes, corev1.PersistentVolumeAccessMode(m))
	}
	if len(accessModes) == 0 {
		accessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	}
	pvc := corev1.PersistentVolumeClaim{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		ObjectMeta: metav1.ObjectMeta{Name: "data", Labels: SelectorLabels(kc.Name)},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: accessModes,
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(s.Storage.Size)}},
		},
	}
	if s.Storage.ClassName != "" {
		c := s.Storage.ClassName
		pvc.Spec.StorageClassName = &c
	}

	shm := resource.MustParse(fmt.Sprintf("%dMi", shmMiB(memMiB)))
	tmp := resource.MustParse("1Gi")

	sts := &appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: metav1.ObjectMeta{Name: kc.Name, Namespace: kc.Namespace, Labels: labels},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             int32p(s.Servers),
			ServiceName:          HeadlessName,
			PodManagementPolicy:  appsv1.ParallelPodManagement,
			UpdateStrategy:       appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType},
			RevisionHistoryLimit: int32p(3),
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
				WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
			},
			Selector: &metav1.LabelSelector{MatchLabels: selector},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
					Annotations: map[string]string{
						"cluster-autoscaler.kubernetes.io/safe-to-evict": "false",
						"sidecar.istio.io/inject":                        "false",
						"linkerd.io/inject":                              "disabled",
					},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:            kc.Name,
					AutomountServiceAccountToken:  boolp(false),
					EnableServiceLinks:            boolp(false),
					HostNetwork:                   false,
					HostPID:                       false,
					HostIPC:                       false,
					TerminationGracePeriodSeconds: int64p(DefaultGrace),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:        boolp(true),
						RunAsUser:           int64p(10001),
						RunAsGroup:          int64p(10001),
						FSGroup:             int64p(10001),
						FSGroupChangePolicy: ptr(corev1.FSGroupChangeOnRootMismatch),
						SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					PriorityClassName:         s.Scheduling.PriorityClassName,
					ImagePullSecrets:          pullSecrets,
					NodeSelector:              nodeSel,
					Affinity:                  &corev1.Affinity{PodAntiAffinity: &anti},
					TopologySpreadConstraints: spread,
					InitContainers: []corev1.Container{{
						Name:            "seed-setup-token",
						Image:           image,
						ImagePullPolicy: pull,
						Command:         []string{"/bin/sh", "-c"},
						Args:            []string{seedScript},
						Env:             serverHostEnv(),
						SecurityContext: containerSecurity(),
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
							Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "data", MountPath: "/var/lib/kingres"},
							{Name: "formation", MountPath: "/run/formation", ReadOnly: true},
						},
					}},
					Containers: []corev1.Container{{
						Name:            "kingresd",
						Image:           image,
						ImagePullPolicy: pull,
						Ports: []corev1.ContainerPort{
							{Name: "rest", ContainerPort: 8091, Protocol: corev1.ProtocolTCP},
							{Name: "internal", ContainerPort: 8092, Protocol: corev1.ProtocolTCP},
							{Name: "pg", ContainerPort: 5432, Protocol: corev1.ProtocolTCP},
						},
						Env:             env,
						SecurityContext: containerSecurity(),
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(s.Resources.Memory)},
							Limits:   limits,
						},
						StartupProbe:   &corev1.Probe{ProbeHandler: httpsGet("/api/v1/healthz"), PeriodSeconds: 5, TimeoutSeconds: 5, FailureThreshold: 60},
						LivenessProbe:  &corev1.Probe{ProbeHandler: httpsGet("/api/v1/healthz"), PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 6, TerminationGracePeriodSeconds: int64p(DefaultGrace)},
						ReadinessProbe: &corev1.Probe{ProbeHandler: httpsGet("/api/v1/readyz"), PeriodSeconds: 5, TimeoutSeconds: 5, FailureThreshold: 3},
						Lifecycle:      &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"/bin/sleep", "5"}}}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "data", MountPath: "/var/lib/kingres"},
							{Name: "tmp", MountPath: "/tmp"},
							{Name: "dshm", MountPath: "/dev/shm"},
							{Name: "rest-tls", MountPath: "/etc/kingres/rest-tls", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &tmp}}},
						{Name: "dshm", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &shm}}},
						{Name: "rest-tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: TLSSecret(kc), DefaultMode: int32p(288)}}},
						{Name: "formation", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: prefix + "-formation", DefaultMode: int32p(288),
							Items: []corev1.KeyToPath{{Key: "key", Path: "key"}},
						}}},
					},
				},
			},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{pvc},
		},
	}
	ps := &sts.Spec.Template.Spec
	ps.InitContainers = append(ps.InitContainers, cdcInitContainers(kc, pull)...)
	ps.Containers[0].VolumeMounts = append(ps.Containers[0].VolumeMounts, cdcKingresdMounts(kc)...)
	ps.Containers = append(ps.Containers, cdcSidecar(kc, pull)...)
	ps.Volumes = append(ps.Volumes, cdcVolumes(kc)...)
	return sts, nil
}

func ptr[T any](v T) *T { return &v }

// ClientServiceDNSNames are the DNS names of the client Service (<name>-client) in the forms an application uses: the short name, with the namespace, with .svc, and with the cluster domain
// of the default installation. The PostgreSQL server certificate carries them (the setting certificate-dns-names of kingresd).
func ClientServiceDNSNames(kc *v1.KingresCluster) string {
	s := kc.Name + "-client"
	return strings.Join([]string{s, s + "." + kc.Namespace, s + "." + kc.Namespace + ".svc", s + "." + kc.Namespace + ".svc.cluster.local"}, ",")
}
