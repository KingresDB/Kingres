// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

func (h *harness) key2(name string) client.ObjectKey {
	return client.ObjectKey{Namespace: h.key.Namespace, Name: name}
}

func (h *harness) mustGet(name string, o client.Object) {
	h.t.Helper()
	if err := h.c.Get(context.Background(), h.key2(name), o); err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}
}

func (h *harness) absent(name string, o client.Object) bool {
	h.t.Helper()
	return apierrors.IsNotFound(h.c.Get(context.Background(), h.key2(name), o))
}

func controllerHasFinalizer(kc *v1.KingresCluster) bool {
	for _, f := range kc.Finalizers {
		if f == Finalizer {
			return true
		}
	}
	return false
}

func TestObjectsAreMadeAsTheBuildersMakeThem(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.NetworkPolicy.Enabled = true }))
	h.reconcile()
	var sts appsv1.StatefulSet
	h.mustGet("kdb", &sts)
	want, _ := builder.StatefulSet(h.get())
	if *sts.Spec.Replicas != 3 || sts.Spec.Template.Spec.Containers[0].Image != want.Spec.Template.Spec.Containers[0].Image {
		t.Errorf("the StatefulSet: %d replicas, image %s", *sts.Spec.Replicas, sts.Spec.Template.Spec.Containers[0].Image)
	}
	if sts.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType {
		t.Errorf("not OnDelete")
	}
	for _, name := range []string{"kingres-hl", "kdb-client", "kdb-console"} {
		var s corev1.Service
		h.mustGet(name, &s)
		if !managed(&s) {
			t.Errorf("%s is not labelled as the operator's", name)
		}
	}
	var pdb policyv1.PodDisruptionBudget
	h.mustGet("kdb", &pdb)
	var np networkingv1.NetworkPolicy
	h.mustGet("kdb", &np)
	var sa corev1.ServiceAccount
	h.mustGet("kdb", &sa)
	if sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken {
		t.Errorf("the pods mount an API token (K7)")
	}
	if !controllerHasFinalizer(h.get()) {
		t.Errorf("no finalizer")
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := h.c.List(context.Background(), &pvcs); err != nil || len(pvcs.Items) != 0 {
		t.Errorf("claims: %v %v", pvcs.Items, err)
	}
}

func TestNetworkPolicyOffRemovesTheOperatorsOwn(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.NetworkPolicy.Enabled = true }))
	h.reconcile()
	kc := h.get()
	kc.Spec.NetworkPolicy.Enabled = false
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if !h.absent("kdb", &networkingv1.NetworkPolicy{}) {
		t.Errorf("the policy stays")
	}
}

// K13: an object that is not the operator's is never taken over.
func TestForeignObjectsAreNeverTakenOver(t *testing.T) {
	cases := map[string]client.Object{
		"a Service of the chart": &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "kingres-hl", Namespace: "db", Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"}},
			Spec:       corev1.ServiceSpec{ClusterIP: "None", Ports: []corev1.ServicePort{{Name: "x", Port: 1}}},
		},
		"a StatefulSet of the chart": &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "kdb", Namespace: "db", Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"}},
		},
		"an account without labels": &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "kdb", Namespace: "db"}},
	}
	for name, obj := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
			if err := h.c.Create(context.Background(), obj.DeepCopyObject().(client.Object)); err != nil {
				t.Fatal(err)
			}
			h.reconcile()
			got := h.get()
			c := cond(got, v1.ConditionBlocked)
			if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonObjectNotManaged {
				t.Fatalf("Blocked: %+v", c)
			}
			if got.Status.Phase != v1.PhaseBlocked {
				t.Errorf("phase %q", got.Status.Phase)
			}
			cur := obj.DeepCopyObject().(client.Object)
			h.mustGet(obj.GetName(), cur)
			if cur.GetLabels()["app.kubernetes.io/managed-by"] == builder.ManagedBy {
				t.Errorf("the operator took the object over")
			}
		})
	}
}

func TestPDBValueIsKept(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	var pdb policyv1.PodDisruptionBudget
	h.mustGet("kdb", &pdb)
	zero := intstr.FromInt32(0)
	pdb.Spec.MaxUnavailable = &zero
	if err := h.c.Update(context.Background(), &pdb); err != nil {
		t.Fatal(err)
	}
	// A change of the resource that rewrites the budget keeps the value.
	kc := h.get()
	kc.Spec.Scheduling.PriorityClassName = "x"
	kc.Spec.Servers = 4
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	var after policyv1.PodDisruptionBudget
	h.mustGet("kdb", &after)
	if after.Spec.MaxUnavailable.IntValue() != 0 {
		t.Errorf("the budget was reset to %d", after.Spec.MaxUnavailable.IntValue())
	}
}

// R4: replicas lowered by hand are set back; replicas above the resource's are
// left (a scale-down needs a drain) and the status says so.
func TestReplicasAreRaisedNeverLowered(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	var sts appsv1.StatefulSet
	h.mustGet("kdb", &sts)
	one := int32(1)
	sts.Spec.Replicas = &one
	if err := h.c.Update(context.Background(), &sts); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.mustGet("kdb", &sts)
	if *sts.Spec.Replicas != 3 {
		t.Errorf("replicas %d after a scale by hand to 1, want 3", *sts.Spec.Replicas)
	}
	five := int32(5)
	sts.Spec.Replicas = &five
	if err := h.c.Update(context.Background(), &sts); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.mustGet("kdb", &sts)
	if *sts.Spec.Replicas != 5 {
		t.Errorf("the operator lowered the replicas to %d without a drain", *sts.Spec.Replicas)
	}
	if c := cond(h.get(), v1.ConditionProgressing); c == nil || c.Reason != "ScaleDownNeedsDrain" {
		t.Errorf("Progressing: %+v", c)
	}
}

// K8: a new version is staged; the template keeps the image the servers run.
func TestAVersionChangeDoesNotChangeTheTemplate(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete"; s.Version = "0.3.0" })
	kc := h.get()
	kc.Spec.Version = "0.3.1"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	var sts appsv1.StatefulSet
	h.mustGet("kdb", &sts)
	if img := sts.Spec.Template.Spec.Containers[0].Image; !strings.Contains(img, ":0.3.0-pg18") {
		t.Errorf("the template has the image %s: a staged version reached the pods", img)
	}
	// A change of the memory limit is a staged change of the template: it is
	// written, and OnDelete restarts nothing.
	kc = h.get()
	kc.Spec.Resources.Memory = "16Gi"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.mustGet("kdb", &sts)
	if sts.Spec.Template.Spec.Containers[0].Resources.Limits.Memory().String() != "16Gi" {
		t.Errorf("the memory limit is not staged in the template")
	}
	if sts.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType {
		t.Errorf("a template change would restart pods")
	}
}

func TestTLSInOperatorMode(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	var ca, leaf corev1.Secret
	var cm corev1.ConfigMap
	h.mustGet("kdb-rest-ca", &ca)
	h.mustGet("kdb-rest-tls", &leaf)
	h.mustGet("kdb-ca", &cm)
	if len(ca.Data["ca.key"]) == 0 || len(ca.Data["ca.crt"]) == 0 {
		t.Errorf("the CA Secret is incomplete")
	}
	if _, has := leaf.Data["ca.key"]; has {
		t.Errorf("the CA key is in the Secret that the pods mount")
	}
	if len(leaf.Data["tls.crt"]) == 0 || len(leaf.Data["tls.key"]) == 0 || string(leaf.Data["ca.crt"]) != string(ca.Data["ca.crt"]) || leaf.Type != corev1.SecretTypeTLS {
		t.Errorf("the TLS Secret is incomplete: %v", leaf.Type)
	}
	if cm.Data["ca.crt"] != string(ca.Data["ca.crt"]) || strings.Contains(cm.Data["ca.crt"], "PRIVATE") {
		t.Errorf("the public CA ConfigMap")
	}
	st := h.get().Status
	if st.CertificateExpiresAt == nil || st.CertificateExpiresAt.Time.Before(fixedNow.Add(700*24*time.Hour)) {
		t.Errorf("certificateExpiresAt %v", st.CertificateExpiresAt)
	}
	var sts appsv1.StatefulSet
	h.mustGet("kdb", &sts)
	for _, v := range sts.Spec.Template.Spec.Volumes {
		if v.Name == "rest-tls" && v.Secret.SecretName != "kdb-rest-tls" {
			t.Errorf("the pod mounts %s", v.Secret.SecretName)
		}
	}
	// A second pass writes nothing.
	rv := leaf.ResourceVersion
	h.reconcile()
	h.mustGet("kdb-rest-tls", &leaf)
	if leaf.ResourceVersion != rv {
		t.Errorf("the certificate was rewritten by a pass that had nothing to do")
	}
	// The leaf is renewed with a third of its life left, the CA is kept.
	caBefore := string(ca.Data["ca.crt"])
	h.r.Now = func() time.Time { return fixedNow.Add(500 * 24 * time.Hour) }
	h.reconcile()
	var leaf2, ca2 corev1.Secret
	h.mustGet("kdb-rest-tls", &leaf2)
	h.mustGet("kdb-rest-ca", &ca2)
	if string(leaf2.Data["tls.crt"]) == string(leaf.Data["tls.crt"]) {
		t.Errorf("the leaf was not renewed")
	}
	if string(ca2.Data["ca.crt"]) != caBefore {
		t.Errorf("the CA changed")
	}
	if c := cond(h.get(), v1.ConditionCertExpiring); c != nil {
		t.Errorf("CertificateExpiring right after a renewal: %+v", c)
	}
}

func TestTLSSecretMode(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) {
		kc.Spec.TLS = v1.TLSSpec{Mode: "secret", SecretName: "mine"}
	}))
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "mine") {
		t.Fatalf("a missing Secret: %+v", c)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mine", Namespace: "db"}, Data: map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")}}
	if err := h.c.Create(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "ca.crt") {
		t.Fatalf("a Secret without ca.crt: %+v", c)
	}
	sec.Data["ca.crt"] = []byte("a")
	if err := h.c.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("a valid Secret: %+v", c)
	}
	var sts appsv1.StatefulSet
	h.mustGet("kdb", &sts)
	for _, v := range sts.Spec.Template.Spec.Volumes {
		if v.Name == "rest-tls" && v.Secret.SecretName != "mine" {
			t.Errorf("the pod mounts %s", v.Secret.SecretName)
		}
	}
	if !h.absent("kdb-rest-ca", &corev1.Secret{}) {
		t.Errorf("a CA was made in mode secret")
	}
}

func TestCertManagerModeIsNotBuilt(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) {
		kc.Spec.TLS = v1.TLSSpec{Mode: "certManager", IssuerRef: &v1.IssuerRef{Name: "x"}}
	}))
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "not built") {
		t.Errorf("%+v", c)
	}
}

// The finalizer removes what the operator owns and nothing that holds data.
func TestDeletionKeepsTheDataAndTheSecrets(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.NetworkPolicy.Enabled = true }))
	h.reconcile()
	ctx := context.Background()
	for _, o := range []client.Object{
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-kdb-0", Namespace: "db"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kdb-formation-record", Namespace: "db"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kdb-admin-bootstrap", Namespace: "db"}},
	} {
		if err := h.c.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.c.Delete(ctx, h.get()); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	for name, o := range map[string]client.Object{"kdb": &appsv1.StatefulSet{}, "kingres-hl": &corev1.Service{}, "kdb-client": &corev1.Service{}, "kdb-console": &corev1.Service{}} {
		if !h.absent(name, o) {
			t.Errorf("%s was not deleted", name)
		}
	}
	if !h.absent("kdb", &networkingv1.NetworkPolicy{}) || !h.absent("kdb", &policyv1.PodDisruptionBudget{}) || !h.absent("kdb", &corev1.ServiceAccount{}) {
		t.Errorf("the budget, the policy or the account stays")
	}
	for name, o := range map[string]client.Object{
		"data-kdb-0": &corev1.PersistentVolumeClaim{}, "kdb-formation-record": &corev1.ConfigMap{}, "kdb-admin-bootstrap": &corev1.Secret{},
		"kdb-ca": &corev1.ConfigMap{}, "kdb-rest-ca": &corev1.Secret{}, "kdb-rest-tls": &corev1.Secret{},
	} {
		if h.absent(name, o) {
			t.Errorf("%s was deleted (K4: data, Secrets, the record and the CA stay)", name)
		}
	}
	var kc v1.KingresCluster
	if err := h.c.Get(ctx, h.key, &kc); !apierrors.IsNotFound(err) {
		t.Errorf("the resource stays after its cleanup: %v", err)
	}
}

// An object that is not the operator's is not deleted by the cleanup.
func TestCleanupLeavesForeignObjects(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	var svc corev1.Service
	h.mustGet("kdb-client", &svc)
	svc.Labels["app.kubernetes.io/managed-by"] = "Helm"
	if err := h.c.Update(context.Background(), &svc); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Delete(context.Background(), h.get()); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if h.absent("kdb-client", &corev1.Service{}) {
		t.Errorf("an object that is not the operator's was deleted")
	}
}
