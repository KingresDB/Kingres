// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

func certManagerMode(kc *v1.KingresCluster) {
	kc.Spec.TLS = v1.TLSSpec{Mode: "certManager", IssuerRef: &v1.IssuerRef{Name: "ca-issuer", Kind: "ClusterIssuer"}}
}

func (l *live) certificate() *unstructured.Unstructured {
	l.t.Helper()
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"})
	if l.absent("kdb-rest", u) {
		return nil
	}
	return u
}

func TestCertManagerModeMakesTheCertificateAndWaitsForTheSecret(t *testing.T) {
	l := newLive(t, 3, 5, certManagerMode)
	l.reconcile()
	c := l.certificate()
	if c == nil {
		t.Fatalf("no Certificate")
	}
	spec := c.Object["spec"].(map[string]any)
	if spec["secretName"] != "kdb-rest-tls" {
		t.Errorf("secretName %v", spec["secretName"])
	}
	if ref := spec["issuerRef"].(map[string]any); ref["name"] != "ca-issuer" || ref["kind"] != "ClusterIssuer" || ref["group"] != "cert-manager.io" {
		t.Errorf("issuerRef %v", ref)
	}
	// No key of the operator is made in this mode.
	var s corev1.Secret
	if !l.absent("kdb-rest-ca", &s) {
		t.Errorf("the operator made a CA although cert-manager does")
	}
	// The Secret is not there yet: waiting, not blocked.
	kc := l.get()
	if cond(kc, v1.ConditionBlocked) != nil && meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("blocked while the Secret is awaited: %+v", cond(kc, v1.ConditionBlocked))
	}
	if p := cond(kc, v1.ConditionProgressing); p == nil || p.Reason != "CertificateNotReady" {
		t.Errorf("progressing %+v", p)
	}
	// cert-manager makes the Secret: the next pass is clean.
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kdb-rest-tls", Namespace: "db"},
		Data:       map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k"), "ca.crt": []byte("a")},
	}
	if err := l.c.Create(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if p := cond(l.get(), v1.ConditionProgressing); p != nil && p.Reason == "CertificateNotReady" {
		t.Errorf("still waiting: %+v", p)
	}
}

func TestCertManagerModeNeedsACaCrt(t *testing.T) {
	l := newLive(t, 3, 5, certManagerMode)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kdb-rest-tls", Namespace: "db"},
		Data:       map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")},
	}
	if err := l.c.Create(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if p := cond(l.get(), v1.ConditionProgressing); p == nil || p.Reason != "CertificateNotReady" {
		t.Errorf("progressing %+v", p)
	}
}

func TestCertManagerModeBlocksWithoutCertManagerAndWithoutRights(t *testing.T) {
	for name, err := range map[string]error{
		"no cert-manager": &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "cert-manager.io", Kind: "Certificate"}},
		"forbidden":       apierrors.NewForbidden(schema.GroupResource{Group: "cert-manager.io", Resource: "certificates"}, "kdb-rest", nil),
	} {
		t.Run(name, func(t *testing.T) {
			l := newLive(t, 3, 5, certManagerMode)
			fail := err
			l.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "Certificate" {
					return fail
				}
				return c.Get(ctx, key, obj, opts...)
			}})
			l.reconcile()
			c := cond(l.get(), v1.ConditionBlocked)
			if c == nil || c.Reason != v1.ReasonInvalidSpec {
				t.Fatalf("blocked %+v", c)
			}
		})
	}
}

// A Certificate that is not the operator's is never taken over (K13).
func TestCertManagerModeDoesNotAdoptAForeignCertificate(t *testing.T) {
	l := newLive(t, 3, 5, certManagerMode)
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": "kdb-rest", "namespace": "db"},
		"spec":     map[string]any{"secretName": "other"},
	}}
	if err := l.c.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if c := cond(l.get(), v1.ConditionCertificateBlocked); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("certificate condition %+v", c)
	}
	if meta.IsStatusConditionTrue(l.get().Status.Conditions, v1.ConditionBlocked) {
		t.Errorf("the whole resource is blocked by a foreign Certificate")
	}
}
