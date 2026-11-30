// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/tlsca"
	"time"
)

func newAdapter(t *testing.T, objs ...client.Object) *KubeAdapter {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(objs...).Build()
	return &KubeAdapter{Client: c, Reader: c, Namespace: "db", SetName: "kdb", RecordName: RecordName("kdb"),
		Logs: func(_ context.Context, ns, pod string) (string, error) { return "log of " + ns + "/" + pod, nil }}
}

func TestAdapterReadsWhatTheFormationNeeds(t *testing.T) {
	yes := true
	a := newAdapter(t,
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "kdb", Namespace: "db", UID: types.UID("sts-1")}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kdb-0", Namespace: "db", UID: "p0", OwnerReferences: []metav1.OwnerReference{
			{Kind: "Job", UID: "j", Controller: &yes}, {Kind: "StatefulSet", UID: "sts-1", Controller: &yes}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "stray", Namespace: "db", UID: "p9"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "db"}, Data: map[string][]byte{"k": []byte("v")}},
	)
	ctx := context.Background()
	sts, err := a.StatefulSet(ctx)
	if err != nil || sts.UID != "sts-1" {
		t.Fatalf("%+v %v", sts, err)
	}
	p, err := a.Pod(ctx, "kdb-0")
	if err != nil || p.OwnerUID != "sts-1" {
		t.Fatalf("%+v %v", p, err)
	}
	if p, _ := a.Pod(ctx, "stray"); p.OwnerUID != "" {
		t.Errorf("a pod without a StatefulSet owner has the owner %q", p.OwnerUID)
	}
	if _, err := a.Pod(ctx, "gone"); !errors.Is(err, formation.ErrNotFound) {
		t.Errorf("%v", err)
	}
	if s, err := a.Secret(ctx, "s"); err != nil || string(s["k"]) != "v" {
		t.Fatalf("%v %v", s, err)
	}
	if _, err := a.Secret(ctx, "nope"); !errors.Is(err, formation.ErrNotFound) {
		t.Errorf("%v", err)
	}
	if l, err := a.PodLog(ctx, "kdb-0"); err != nil || l != "log of db/kdb-0" {
		t.Errorf("%q %v", l, err)
	}
	if _, err := (&KubeAdapter{}).PodLog(ctx, "x"); err == nil {
		t.Errorf("no way to read a log, and no error")
	}
}

func TestAdapterRecord(t *testing.T) {
	a := newAdapter(t)
	ctx := context.Background()
	if r, err := a.Record(ctx); r != nil || err != nil {
		t.Fatalf("%v %v", r, err)
	}
	rec := formation.Record{Phase: formation.PhaseInitiating, Initiator: "kdb-0.kingres-hl.db.svc"}
	if err := a.CreateRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := a.CreateRecord(ctx, rec); !errors.Is(err, formation.ErrExists) {
		t.Fatalf("a second create: %v", err)
	}
	rec.Phase, rec.ClusterID, rec.Applied = formation.PhaseComplete, "c1", []string{"caKeyEscrow"}
	if err := a.UpdateRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := a.Record(ctx)
	if err != nil || got.Phase != formation.PhaseComplete || got.ClusterID != "c1" || len(got.Applied) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	var cm corev1.ConfigMap
	if err := a.Client.Get(ctx, client.ObjectKey{Namespace: "db", Name: "kdb-formation-record"}, &cm); err != nil {
		t.Fatal(err)
	}
	if len(cm.OwnerReferences) != 0 {
		t.Errorf("the record has an owner: it would go with the resource (13.4)")
	}
}

func TestConnector(t *testing.T) {
	kc := cluster("kdb", nil)
	ca, err := tlsca.Ensure("kdb", tlsca.Names("kdb", "db", "kingres-hl", nil), tlsca.State{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: builder.TLSSecret(kc), Namespace: "db"}, Data: map[string][]byte{"ca.crt": ca.State.CACertPEM}}
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(sec).Build()
	connect := NewConnector(c, c, nil)
	cl, err := connect(context.Background(), kc)
	if err != nil || cl == nil {
		t.Fatalf("%v %v", cl, err)
	}
	// No Secret, or a Secret without a CA: an error that names the Secret.
	empty := fake.NewClientBuilder().WithScheme(newScheme(t)).Build()
	if _, err := NewConnector(empty, empty, nil)(context.Background(), kc); err == nil {
		t.Errorf("no Secret and no error")
	}
	bad := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: builder.TLSSecret(kc), Namespace: "db"}, Data: map[string][]byte{"ca.crt": []byte("x")}}
	c2 := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(bad).Build()
	if _, err := NewConnector(c2, c2, nil)(context.Background(), kc); err == nil {
		t.Errorf("an invalid CA and no error")
	}
	_ = v1.GroupVersion
}
