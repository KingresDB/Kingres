// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

func withIngress(preset string) func(*v1.KingresCluster) {
	return func(kc *v1.KingresCluster) {
		kc.Spec.Services.Console.Ingress = v1.IngressSpec{
			Enabled: true, ClassName: "nginx", Host: "h.example.com", TLSSecretName: "ingress-tls", Preset: preset,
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
	if c := cond(l.get(), v1.ConditionBlocked); c == nil || c.Reason != v1.ReasonObjectNotManaged {
		t.Errorf("blocked: %+v", c)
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
