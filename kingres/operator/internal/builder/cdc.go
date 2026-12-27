// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, ADR 0086): the pieces that the pod gets when cdc.enabled is on. The chart renders the same pieces
// (deploy/helm/kingres-cluster/templates/statefulset.yaml); the golden test of K12 compares them.

const (
	// CdcRunnerContainer is the name of the sidecar container.
	CdcRunnerContainer = "cdc-runner"
	// CdcDriversInit is the init container that downloads the drivers.
	CdcDriversInit = "fetch-cdc-drivers"
	// CdcRunnerUser is the user and group of the sidecar: not 10001, so the runner is not the user of kingresd.
	CdcRunnerUser int64 = 10002
	// CdcSocketDir is where the socket and the report of the sidecar are, in a volume that kingresd and the sidecar share.
	CdcSocketDir = "/run/kingres-cdc"
	// CdcSocket is the socket that kingresd connects to.
	CdcSocket = CdcSocketDir + "/runner.sock"
	// CdcStateDir is the cache volume of the runner.
	CdcStateDir = "/var/lib/kingres-cdc/state"
	// CdcDriversDir is the drivers volume (the sidecar mounts it read-only).
	CdcDriversDir = "/opt/kingres-cdc/drivers"
	// CdcAuthDir holds the login of a private mirror, one directory per kind, in the init container only.
	CdcAuthDir = "/run/cdc-driver-auth"
	// SecretsKeyDir is where the Secret of the credential store's key is mounted into kingresd.
	SecretsKeyDir = "/etc/kingres/secrets-key"
	// SecretsKeyFile is the setting secrets-key-file.
	SecretsKeyFile = SecretsKeyDir + "/key"
)

// CdcRunnerImage is the runner image: the repository, the version of the cluster as the tag (one version for the server and the sidecar) and the digest.
func CdcRunnerImage(kc *v1.KingresCluster) string {
	ref := kc.Spec.Cdc.RunnerImageRepository() + ":" + kc.Spec.Version
	if d := kc.Spec.Cdc.Runner.Digest; d != "" {
		ref += "@" + d
	}
	return ref
}

func cdcSecurity() *corev1.SecurityContext {
	s := containerSecurity()
	s.RunAsUser, s.RunAsGroup = int64p(CdcRunnerUser), int64p(CdcRunnerUser)
	return s
}

// cdcDriversJSON is the list of drivers as the init container reads it (the variable KINGRES_CDC_DRIVERS). Keys are in the order of a sorted map, as the chart's toJson writes them.
func cdcDriversJSON(c *v1.CdcSpec) string {
	var list []map[string]string
	for _, d := range c.Drivers {
		m := map[string]string{"kind": d.Kind, "url": d.URL, "sha256": d.SHA256}
		if d.AuthSecret != "" {
			m["authDir"] = CdcAuthDir + "/" + d.Kind
		}
		list = append(list, m)
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func cdcAuthVolumeName(kind string) string { return "cdc-auth-" + kind }

// cdcAuthDrivers lists the drivers that have a login, one per kind (the login is mounted per kind).
func cdcAuthDrivers(c *v1.CdcSpec) []v1.CdcDriverSpec {
	var out []v1.CdcDriverSpec
	seen := map[string]bool{}
	for _, d := range c.Drivers {
		if d.AuthSecret != "" && !seen[d.Kind] {
			seen[d.Kind] = true
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind }) // the chart lists them sorted by kind
	return out
}

// cdcKingresdEnv is what kingresd gets: the socket of the sidecar, the heap of its runners and the file of the credential store's key.
func cdcKingresdEnv(kc *v1.KingresCluster) []corev1.EnvVar {
	var env []corev1.EnvVar
	if kc.Spec.Cdc.Enabled {
		env = append(env, corev1.EnvVar{Name: "KINGRES_CDC_SOCKET", Value: CdcSocket},
			corev1.EnvVar{Name: "KINGRES_CDC_HEAP_MB", Value: fmt.Sprint(kc.Spec.Cdc.HeapMB())}) // the same value as the sidecar's: kingresd reads it for its memory check
	}
	if kc.Spec.Secrets.KeySecret != "" {
		env = append(env, corev1.EnvVar{Name: "KINGRES_SECRETS_KEY_FILE", Value: SecretsKeyFile})
	}
	return env
}

// cdcKingresdMounts are the volume mounts that kingresd gets in addition.
func cdcKingresdMounts(kc *v1.KingresCluster) []corev1.VolumeMount {
	var m []corev1.VolumeMount
	if kc.Spec.Cdc.Enabled {
		m = append(m, corev1.VolumeMount{Name: "cdc-run", MountPath: CdcSocketDir})
	}
	if kc.Spec.Secrets.KeySecret != "" {
		m = append(m, corev1.VolumeMount{Name: "secrets-key", MountPath: SecretsKeyDir, ReadOnly: true})
	}
	return m
}

// cdcInitContainers is the init container that downloads the drivers; nothing without cdc.drivers.
func cdcInitContainers(kc *v1.KingresCluster, pull corev1.PullPolicy) []corev1.Container {
	c := &kc.Spec.Cdc
	if !c.Enabled || len(c.Drivers) == 0 {
		return nil
	}
	mounts := []corev1.VolumeMount{{Name: "cdc-drivers", MountPath: CdcDriversDir}}
	for _, d := range cdcAuthDrivers(c) {
		mounts = append(mounts, corev1.VolumeMount{Name: cdcAuthVolumeName(d.Kind), MountPath: CdcAuthDir + "/" + d.Kind, ReadOnly: true})
	}
	return []corev1.Container{{
		Name:            CdcDriversInit,
		Image:           CdcRunnerImage(kc),
		ImagePullPolicy: pull,
		Command:         []string{"/opt/kingres-cdc/bin/kingres-cdc-fetch-drivers"},
		Env: []corev1.EnvVar{
			{Name: "KINGRES_CDC_DRIVERS", Value: cdcDriversJSON(c)},
			{Name: "KINGRES_CDC_MANIFEST", Value: CdcDriversDir + "/.manifest"},
		},
		SecurityContext: cdcSecurity(),
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
		},
		VolumeMounts: mounts,
	}}
}

// cdcSidecar is the runner container.
func cdcSidecar(kc *v1.KingresCluster, pull corev1.PullPolicy) []corev1.Container {
	c := &kc.Spec.Cdc
	if !c.Enabled {
		return nil
	}
	mem := resource.MustParse(c.RunnerMemory())
	mounts := []corev1.VolumeMount{
		{Name: "cdc-run", MountPath: CdcSocketDir},
		{Name: "cdc-state", MountPath: CdcStateDir},
	}
	if len(c.Drivers) > 0 {
		mounts = append(mounts, corev1.VolumeMount{Name: "cdc-drivers", MountPath: CdcDriversDir, ReadOnly: true})
	}
	return []corev1.Container{{
		Name:            CdcRunnerContainer,
		Image:           CdcRunnerImage(kc),
		ImagePullPolicy: pull,
		Args:            []string{"-max-runners", fmt.Sprint(c.MaxRunners())},
		Env:             []corev1.EnvVar{{Name: "KINGRES_CDC_HEAP_MB", Value: fmt.Sprint(c.HeapMB())}},
		SecurityContext: cdcSecurity(),
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(c.RunnerCPU()), corev1.ResourceMemory: mem},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: mem},
		},
		VolumeMounts: mounts,
	}}
}

// cdcVolumes are the volumes that the sidecar, the init container and the key Secret need.
func cdcVolumes(kc *v1.KingresCluster) []corev1.Volume {
	c := &kc.Spec.Cdc
	var vols []corev1.Volume
	if c.Enabled {
		run := resource.MustParse("1Mi")
		state := resource.MustParse(c.StateSize())
		vols = append(vols,
			corev1.Volume{Name: "cdc-run", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &run}}},
			corev1.Volume{Name: "cdc-state", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &state}}},
		)
		if len(c.Drivers) > 0 {
			drivers := resource.MustParse("256Mi")
			vols = append(vols, corev1.Volume{Name: "cdc-drivers", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &drivers}}})
			for _, d := range cdcAuthDrivers(c) {
				vols = append(vols, corev1.Volume{Name: cdcAuthVolumeName(d.Kind), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName: d.AuthSecret, DefaultMode: int32p(288),
					Items: []corev1.KeyToPath{{Key: "username", Path: "username"}, {Key: "password", Path: "password"}},
				}}})
			}
		}
	}
	if kc.Spec.Secrets.KeySecret != "" {
		vols = append(vols, corev1.Volume{Name: "secrets-key", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: kc.Spec.Secrets.KeySecret, DefaultMode: int32p(256),
			Items: []corev1.KeyToPath{{Key: "key", Path: "key"}},
		}}})
	}
	return vols
}

// cdcEgress is the egress section of the pod policy with cdc.egress.restrict (design 9): the servers among themselves, the cluster's DNS and the listed destinations.
func cdcEgress(kc *v1.KingresCluster) []networkingv1.NetworkPolicyEgressRule {
	if !kc.Spec.Cdc.Egress.Restrict {
		return nil
	}
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(pr *corev1.Protocol, n int32) networkingv1.NetworkPolicyPort {
		x := intstr.FromInt32(n)
		return networkingv1.NetworkPolicyPort{Protocol: pr, Port: &x}
	}
	end := int32(6531)
	base := intstr.FromInt32(6432)
	rules := []networkingv1.NetworkPolicyEgressRule{
		{
			To:    []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)}}},
			Ports: []networkingv1.NetworkPolicyPort{port(&tcp, 8091), port(&tcp, 8092), port(&tcp, 5432), {Protocol: &tcp, Port: &base, EndPort: &end}},
		},
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
			}},
			Ports: []networkingv1.NetworkPolicyPort{port(&udp, 53), port(&tcp, 53)},
		},
	}
	for _, a := range kc.Spec.Cdc.Egress.Allow {
		r := networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: a.CIDR}}}}
		for _, p := range a.Ports {
			r.Ports = append(r.Ports, port(&tcp, p))
		}
		rules = append(rules, r)
	}
	return rules
}

// GraftCdc puts the sidecar of the live template into a template that was built without one: the runner container, the init container that fetches the drivers, the cdc
// volumes, and what kingresd has for it (the socket, the heap and the mount). It is how a refused disable keeps every setting of the sidecar as it runs (image, digest, drivers,
// sizing, the secrets of private mirrors) whatever the resource says in its cdc block meanwhile. Everything is copied from the live template and nothing is recomputed.
func GraftCdc(sts, live *appsv1.StatefulSet) {
	lp, np := &live.Spec.Template.Spec, &sts.Spec.Template.Spec
	isCdcVolume := func(n string) bool { return strings.HasPrefix(n, "cdc-") }
	for _, c := range lp.Containers {
		switch c.Name {
		case CdcRunnerContainer:
			np.Containers = append(np.Containers, c)
		case "kingresd":
			for i := range np.Containers {
				if np.Containers[i].Name != "kingresd" {
					continue
				}
				for _, e := range c.Env {
					if strings.HasPrefix(e.Name, "KINGRES_CDC_") {
						np.Containers[i].Env = insertEnvBeforeKey(np.Containers[i].Env, e)
					}
				}
				for _, m := range c.VolumeMounts {
					if isCdcVolume(m.Name) {
						np.Containers[i].VolumeMounts = insertMountBeforeKey(np.Containers[i].VolumeMounts, m)
					}
				}
			}
		}
	}
	for _, c := range lp.InitContainers {
		if c.Name == CdcDriversInit {
			np.InitContainers = append(np.InitContainers, c)
		}
	}
	for _, v := range lp.Volumes {
		if isCdcVolume(v.Name) {
			np.Volumes = insertVolumeBeforeKey(np.Volumes, v)
		}
	}
}

// The built template puts the cdc entries before the ones of the credential store key (cdcKingresdEnv, cdcKingresdMounts, cdcVolumes), so GraftCdc inserts them there too: the template
// of a refused disable is then the same as the live one and does not make a new revision (review R2-4).
func insertEnvBeforeKey(l []corev1.EnvVar, e corev1.EnvVar) []corev1.EnvVar {
	for i, x := range l {
		if x.Name == "KINGRES_SECRETS_KEY_FILE" {
			return append(l[:i], append([]corev1.EnvVar{e}, l[i:]...)...)
		}
	}
	return append(l, e)
}

func insertMountBeforeKey(l []corev1.VolumeMount, m corev1.VolumeMount) []corev1.VolumeMount {
	for i, x := range l {
		if x.Name == "secrets-key" {
			return append(l[:i], append([]corev1.VolumeMount{m}, l[i:]...)...)
		}
	}
	return append(l, m)
}

func insertVolumeBeforeKey(l []corev1.Volume, v corev1.Volume) []corev1.Volume {
	for i, x := range l {
		if x.Name == "secrets-key" {
			return append(l[:i], append([]corev1.Volume{v}, l[i:]...)...)
		}
	}
	return append(l, v)
}
