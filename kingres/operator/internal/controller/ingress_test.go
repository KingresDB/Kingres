// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

func withIngress(preset string) func(*v1.KingresCluster) {
	return func(kc *v1.KingresCluster) {
		kc.Spec.Services.Console.Ingress = v1.IngressSpec{
			Enabled: true, ClassName: "nginx", Host: "h.example.com", TLSSecretName: "ingress-tls", Preset: preset, SourceRangesEnforcedExternally: true,
			VerifyBackend: true, AllowedSourceRanges: []string{"192.0.2.0/24"}, TrustedProxyRanges: []string{"10.42.0.0/16"},
		}
	}
}

func (l *live) hasIngress() bool {
	l.t.Helper()
	var i networkingv1.Ingress
	return !l.absent("kdb-console", &i)
}

// The Ingress is made only after the formation is complete.
func TestIngressOnlyAfterTheFormation(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("nginx"))
	l.pods(3, true)
	l.f.Missing["kdb-2"] = true
	l.reconcile()
	l.reconcile()
	if l.get().FormationComplete() || l.hasIngress() {
		t.Fatalf("the Ingress exists before the formation is complete")
	}
	delete(l.f.Missing, "kdb-2")
	l.until(12, formed)
	l.reconcile()
	if !l.hasIngress() {
		t.Fatalf("no Ingress after the formation")
	}
	var i networkingv1.Ingress
	l.mustGet("kdb-console", &i)
	if i.Annotations["nginx.ingress.kubernetes.io/proxy-ssl-secret"] != "db/kdb-ca-bundle" {
		t.Errorf("annotations %v", i.Annotations)
	}
	var s corev1.Secret
	l.mustGet("kdb-ca-bundle", &s)
	if len(s.Data) != 1 || len(s.Data["ca.crt"]) == 0 {
		t.Errorf("the CA bundle holds %v", s.Data)
	}
}

func TestIngressIsDroppedWhenOffAndNeverAForeignOne(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("generic"))
	l.pods(3, true)
	l.until(12, formed)
	l.reconcile()
	if !l.hasIngress() {
		t.Fatalf("no Ingress")
	}
	kc := l.get()
	kc.Spec.Services.Console.Ingress.Enabled = false
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if l.hasIngress() {
		t.Errorf("the Ingress stays after it is switched off")
	}
	// An Ingress of the same name that is not the operator's is never taken over.
	foreign := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "kdb-console", Namespace: "db"}}
	if err := l.c.Create(context.Background(), foreign); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if !l.hasIngress() {
		t.Fatalf("a foreign Ingress was deleted")
	}
	kc = l.get()
	kc.Spec.Services.Console.Ingress.Enabled = true
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if c := cond(l.get(), v1.ConditionConsoleBlocked); c == nil || c.Status != metav1.ConditionTrue || c.Reason != "ObjectNotManaged" {
		t.Errorf("console condition: %+v", c)
	}
	if meta.IsStatusConditionTrue(l.get().Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("the whole resource is blocked by a foreign Ingress")
	}
}

func TestIngressFollowsTheSpec(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("generic"))
	l.pods(3, true)
	l.until(12, formed)
	l.reconcile()
	kc := l.get()
	kc.Spec.Services.Console.Ingress.Host = "other.example.com"
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	var i networkingv1.Ingress
	l.mustGet("kdb-console", &i)
	if i.Spec.Rules[0].Host != "other.example.com" {
		t.Errorf("host %s", i.Spec.Rules[0].Host)
	}
}

// With the chart's default (no verb on Ingresses) the read answers Forbidden: the pass goes on,
// the cluster forms and the finalizer finishes.
func TestNoRightOnIngressesDoesNotStopThePassOrTheDeletion(t *testing.T) {
	l := newLive(t, 3, 5, nil)
	l.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*networkingv1.Ingress); ok {
			return apierrors.NewForbidden(schema.GroupResource{Group: "networking.k8s.io", Resource: "ingresses"}, key.Name, nil)
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	l.pods(3, true)
	l.until(12, formed)
	if err := l.c.Delete(context.Background(), l.get()); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	var kc v1.KingresCluster
	if err := l.c.Get(context.Background(), l.key2("kdb"), &kc); err == nil && len(kc.Finalizers) != 0 {
		t.Errorf("the finalizer stays: %v", kc.Finalizers)
	}
}

// A foreign Ingress (or CA bundle) under the console's name is reported and the pass goes on: a
// running drain still finishes and the replicas are lowered.
func TestAForeignIngressDoesNotStopTheScaleDown(t *testing.T) {
	l := fourServerCluster(t, withIngress("nginx"))
	l.f.DrainTicks = 0
	ctx := context.Background()
	var mine networkingv1.Ingress
	if !l.absent("kdb-console", &mine) {
		if err := l.c.Delete(ctx, &mine); err != nil {
			t.Fatal(err)
		}
	}
	foreign := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "kdb-console", Namespace: "db"}}
	if err := l.c.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	var mineSec corev1.Secret
	if !l.absent("kdb-ca-bundle", &mineSec) {
		if err := l.c.Delete(ctx, &mineSec); err != nil {
			t.Fatal(err)
		}
	}
	foreignSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kdb-ca-bundle", Namespace: "db"}, Data: map[string][]byte{"x": []byte("y")}}
	if err := l.c.Create(ctx, foreignSecret); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10 && l.replicas() != 3; i++ {
		l.reconcile()
	}
	if l.replicas() != 3 {
		t.Fatalf("the scale-down did not finish: replicas %d, status %+v", l.replicas(), l.get().Status.Scale)
	}
	kc := l.get()
	if c := cond(kc, v1.ConditionConsoleBlocked); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("console condition %+v", c)
	}
	if meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("blocked")
	}
	var got corev1.Secret
	l.mustGet("kdb-ca-bundle", &got)
	if string(got.Data["x"]) != "y" {
		t.Errorf("the foreign Secret was changed")
	}
}

// The chart without ingress.enabled gives no verb on Ingresses. A resource that asks for an Ingress
// then has its own condition and goes on (found on kind: the whole resource was Blocked with a
// message about Secrets), and a running scale-down still finishes.
func TestIngressAskedWithoutTheRightIsAConditionOfItsOwn(t *testing.T) {
	l := fourServerCluster(t, withIngress("nginx"))
	l.f.DrainTicks = 0
	l.wrap(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*networkingv1.Ingress); ok {
				return apierrors.NewForbidden(schema.GroupResource{Group: "networking.k8s.io", Resource: "ingresses"}, key.Name, nil)
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	for i := 0; i < 10 && l.replicas() != 3; i++ {
		l.reconcile()
	}
	kc := l.get()
	if c := cond(kc, v1.ConditionConsoleBlocked); c == nil || c.Status != metav1.ConditionTrue || c.Reason != "NotAllowed" || !strings.Contains(c.Message, "ingress.enabled=true") {
		t.Errorf("console condition %+v", c)
	}
	if meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("the whole resource is blocked")
	}
	if l.replicas() != 3 {
		t.Errorf("the scale-down did not finish: replicas %d", l.replicas())
	}
}

// When the operator may not delete what it made (a chart without the verb, or the Role gone with a
// namespace) the finalizer stays, the event says what to do, and no claim or Secret is touched.
func TestCleanupForbiddenKeepsTheFinalizerAndSaysWhatToDo(t *testing.T) {
	l := newLive(t, 3, 5, nil)
	l.pods(3, true)
	l.until(12, formed)
	rec := record.NewFakeRecorder(10)
	l.r.Recorder = rec
	l.wrap(interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if _, ok := obj.(*appsv1.StatefulSet); ok {
			return apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "statefulsets"}, obj.GetName(), nil)
		}
		return c.Delete(ctx, obj, opts...)
	}})
	if err := l.c.Delete(context.Background(), l.get()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.r.Reconcile(context.Background(), reqOf(l)); err == nil {
		t.Fatalf("the forbidden delete was not reported")
	}
	var ev string
	select {
	case ev = <-rec.Events:
	default:
	}
	if !strings.Contains(ev, "CleanupForbidden") || !strings.Contains(ev, "db.kingresdb.com/cleanup") {
		t.Errorf("event %q", ev)
	}
	if kc := l.get(); !controllerutilHasFinalizer(kc) {
		t.Errorf("the finalizer is gone")
	}
	var sec corev1.Secret
	l.mustGet("kdb-operator", &sec)
}

func controllerutilHasFinalizer(kc *v1.KingresCluster) bool {
	for _, f := range kc.Finalizers {
		if f == Finalizer {
			return true
		}
	}
	return false
}

// The Traefik preset puts its annotations on the console Service, and a Service that exists is
// updated with them (the annotations are part of what the operator hashes).
func TestTraefikPresetAnnotatesTheExistingConsoleService(t *testing.T) {
	l := newLive(t, 3, 5, nil)
	l.pods(3, true)
	l.until(12, formed)
	var s corev1.Service
	l.mustGet("kdb-console", &s)
	if len(s.Annotations) != 0 && s.Annotations["traefik.ingress.kubernetes.io/service.serversscheme"] != "" {
		t.Fatalf("setup: %v", s.Annotations)
	}
	kc := l.get()
	withIngress("traefik")(kc)
	kc.Spec.Services.Console.Ingress.Annotations = map[string]string{"traefik.ingress.kubernetes.io/service.serverstransport": "db-st@kubernetescrd"}
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	l.mustGet("kdb-console", &s)
	if s.Annotations["traefik.ingress.kubernetes.io/service.serversscheme"] != "https" || s.Annotations["traefik.ingress.kubernetes.io/service.serverstransport"] != "db-st@kubernetescrd" {
		t.Errorf("service annotations %v", s.Annotations)
	}
	var i networkingv1.Ingress
	l.mustGet("kdb-console", &i)
	for k := range i.Annotations {
		if strings.HasPrefix(k, "traefik.ingress.kubernetes.io/service.") {
			t.Errorf("the Ingress carries %s", k)
		}
	}
}

func (l *live) middleware() *unstructured.Unstructured {
	l.t.Helper()
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "traefik.io", Version: "v1alpha1", Kind: "Middleware"})
	if l.absent("kdb-console-allow", u) {
		return nil
	}
	return u
}

// The preset traefik restricts the source by a Middleware that the operator makes from
// allowedSourceRanges and attaches by name; it goes with the Ingress (review 3, M2).
func TestTraefikPresetMakesTheMiddlewareAndRemovesItWithTheIngress(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("traefik"))
	l.pods(3, true)
	l.until(12, formed)
	l.reconcile()
	m := l.middleware()
	if m == nil {
		t.Fatalf("no Middleware")
	}
	if got := m.Object["spec"].(map[string]any)["ipAllowList"].(map[string]any)["sourceRange"].([]any); len(got) != 1 || got[0] != "192.0.2.0/24" {
		t.Errorf("sourceRange %v", got)
	}
	var i networkingv1.Ingress
	l.mustGet("kdb-console", &i)
	if i.Annotations["traefik.ingress.kubernetes.io/router.middlewares"] != "db-kdb-console-allow@kubernetescrd" {
		t.Errorf("annotations %v", i.Annotations)
	}
	kc := l.get()
	kc.Spec.Services.Console.Ingress.Enabled = false
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if l.hasIngress() || l.middleware() != nil {
		t.Errorf("the Ingress or the Middleware stays after it is switched off")
	}
}

// Without the Traefik API the Ingress is not made (it would be open to every source) and the resource
// says so; the rest of the pass goes on.
func TestTraefikPresetWithoutItsAPIMakesNoIngress(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("traefik"))
	l.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "Middleware" {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "traefik.io", Kind: "Middleware"}}
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	l.pods(3, true)
	l.until(12, formed)
	l.reconcile()
	if l.hasIngress() {
		t.Fatalf("an Ingress without its Middleware")
	}
	kc := l.get()
	if c := cond(kc, v1.ConditionConsoleBlocked); c == nil || c.Reason != "TraefikAPIMissing" {
		t.Errorf("console condition %+v", c)
	}
	if meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("the whole resource is blocked")
	}
}

// After a switch from the preset traefik to another one the Middleware that the operator made is removed; one
// that is not the operator's is never touched (review 4, N-L5).
func TestMiddlewareIsRemovedAfterASwitchAwayFromTraefik(t *testing.T) {
	l := newLive(t, 3, 5, withIngress("traefik"))
	l.pods(3, true)
	l.until(12, formed)
	l.reconcile()
	if l.middleware() == nil {
		t.Fatalf("no Middleware to begin with")
	}
	kc := l.get()
	kc.Spec.Services.Console.Ingress.Preset = "nginx"
	kc.Spec.Services.Console.Ingress.VerifyBackend = false
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if l.middleware() != nil {
		t.Errorf("the Middleware stays after the switch to nginx")
	}
	if !l.hasIngress() {
		t.Errorf("the Ingress went with it")
	}
	// A Middleware of that name that somebody else made is left alone.
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "Middleware",
		"metadata": map[string]any{"name": "kdb-console-allow", "namespace": "db"},
		"spec":     map[string]any{},
	}}
	if err := l.c.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if l.middleware() == nil {
		t.Errorf("a foreign Middleware was deleted")
	}
}
