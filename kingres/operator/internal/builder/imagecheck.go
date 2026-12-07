// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"crypto/sha256"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// The image check of an update (update.imageCheck: Pod; design kubernetes-upgrade-image-run.md, section 14): one short-lived pod per node that hosts a server, pinned to the node, that
// runs `kingresd -version` of the image the template will get. A node that cannot pull or run the image is found before the first server is restarted.
// ImageCheckPolicyName is the name of the ValidatingAdmissionPolicy and of its binding that the operator chart renders with imageCheck.enabled; the operator reads the binding before it makes a pod.
const ImageCheckPolicyName = "kingres-operator-image-check"

// ImageCheckCommand is the command of the check pod; the admission policy requires exactly it.
var ImageCheckCommand = []string{"/opt/kingres/bin/kingresd", "-version"}

const (
	// ImageCheckComponent is the value of the component label of a check pod; the admission policy of the operator chart names it.
	ImageCheckComponent = "image-check"
	// LabelUpdateRevision carries the staged revision that a check pod belongs to.
	LabelUpdateRevision = "db.kingresdb.com/update-revision"
	// ImageCheckDeadlineSeconds is how long a check pod may run at most (the kubelet ends it); the operator's own timeout is the same.
	ImageCheckDeadlineSeconds = 600
)

// ImageCheckSelector selects the check pods of a cluster.
func ImageCheckSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "kingres",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": ImageCheckComponent,
	}
}

// ImageCheckPodName is the name of the check pod of a node for a revision: deterministic, so that a pass that is repeated finds the pod it made.
func ImageCheckPodName(cluster string, revision int64, node string) string {
	h := sha256.Sum256([]byte(node))
	return fmt.Sprintf("%s-imgchk-%d-%x", cluster, revision, h[:4])
}

// ImageCheckPod is the check pod of a node. pullSecrets are set explicitly (the cluster's own, or else those of the default service account that the operator read): the ServiceAccount
// admission plugin copies the secrets of the default service account into a pod that has none, which would then differ from what the policy was shown. image is the full reference of the image of the target version with the approved digest (Image of the resource as the template will have it).
// The pod has no volume, no service account token, no service links, no host namespace and no port; the same user and container security context as the servers; it is owned by the
// resource (the caller sets the owner reference), so deleting the resource deletes it.
func ImageCheckPod(kc *v1.KingresCluster, revision int64, node, image string, pullSecrets []string) *corev1.Pod {
	pull := corev1.PullPolicy(kc.Spec.Image.PullPolicy)
	if pull == "" {
		pull = corev1.PullIfNotPresent
	}
	var refs []corev1.LocalObjectReference
	for _, n := range pullSecrets {
		refs = append(refs, corev1.LocalObjectReference{Name: n})
	}
	labels := ImageCheckSelector(kc.Name)
	labels["app.kubernetes.io/part-of"] = "kingresdb"
	labels["app.kubernetes.io/managed-by"] = ManagedBy
	labels[LabelUpdateRevision] = fmt.Sprint(revision)
	return &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: ImageCheckPodName(kc.Name, revision, node), Namespace: kc.Namespace, Labels: labels, Annotations: map[string]string{"db.kingresdb.com/image-check-node": node, "sidecar.istio.io/inject": "false", "linkerd.io/inject": "disabled"}},
		Spec: corev1.PodSpec{
			NodeName:                      node,
			RestartPolicy:                 corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:         int64p(ImageCheckDeadlineSeconds),
			AutomountServiceAccountToken:  boolp(false),
			EnableServiceLinks:            boolp(false),
			TerminationGracePeriodSeconds: int64p(0),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   boolp(true),
				RunAsUser:      int64p(10001),
				RunAsGroup:     int64p(10001),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			ImagePullSecrets: refs,
			Containers: []corev1.Container{{
				Name:            "check",
				Image:           image,
				ImagePullPolicy: pull,
				Command:         append([]string(nil), ImageCheckCommand...),
				SecurityContext: containerSecurity(),
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
				},
			}},
		},
	}
}
