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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
)

type fakeCdc struct {
	servers []kingres.CdcServer
	mirrors kingres.CdcMirrors
	err     error
}

func (f *fakeCdc) CdcServers(context.Context, string, string) ([]kingres.CdcServer, error) {
	return f.servers, f.err
}
func (f *fakeCdc) CdcMirrorCounts(context.Context, string, string) (kingres.CdcMirrors, error) {
	return f.mirrors, nil
}

// cdcCluster is a Cluster whose remote has the reader of change data capture.
type cdcCluster struct {
	Cluster
	api CdcAPI
}

func (c cdcCluster) CdcAPI() CdcAPI { return c.api }

func cdcReconciler() *Reconciler { return &Reconciler{Now: func() time.Time { return fixedNow }} }

func cdcKC(on bool) *v1.KingresCluster {
	kc := cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.Cdc.Enabled = on })
	kc.Status.Servers = []v1.ServerStatus{
		{Name: "kdb-0", ServerID: "s0", Version: "0.6.0"},
		{Name: "kdb-1", ServerID: "s1", Version: "0.6.0"},
		{Name: "kdb-2", ServerID: "s2", Version: "0.6.0"},
	}
	return kc
}

func srv(id, ver, digest string) kingres.CdcServer {
	return kingres.CdcServer{ServerID: id, PackageVersion: ver, HasRuntime: true, HasSocket: true, Reported: true,
		Drivers: []kingres.CdcDriver{{Kind: "mysql", File: "m.jar", Digest: digest}}}
}

func TestObserveCdcStates(t *testing.T) {
	kc := cdcKC(true)
	f := &fakeCdc{
		servers: []kingres.CdcServer{
			srv("s0", "0.6.0", "aa"),
			{ServerID: "s1", PackageVersion: "", Reported: true}, // no socket: Absent
			{ServerID: "s2"},                                     // nothing reported: Unreachable
		},
		mirrors: kingres.CdcMirrors{Active: 2, Paused: 1},
	}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	got := map[string]string{}
	for _, s := range kc.Status.Cdc.Servers {
		got[s.Name] = s.Runner
	}
	if got["kdb-0"] != v1.CdcRunnerReady || got["kdb-1"] != v1.CdcRunnerAbsent || got["kdb-2"] != v1.CdcRunnerUnreachable {
		t.Errorf("states %v", got)
	}
	if kc.Status.Cdc.Mirrors.Active != 2 || kc.Status.Cdc.Mirrors.Paused != 1 {
		t.Errorf("mirrors %+v", kc.Status.Cdc.Mirrors)
	}
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcRunnerReady); c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "kdb-1 absent") {
		t.Errorf("CdcRunnerReady %+v", c)
	}
}

func TestObserveCdcIncompatibleAndDriversDiffer(t *testing.T) {
	kc := cdcKC(true)
	f := &fakeCdc{servers: []kingres.CdcServer{srv("s0", "0.6.0", "aa"), srv("s1", "0.5.6", "bb"), srv("s2", "0.6.0", "aa")}}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if kc.Status.Cdc.Servers[1].Runner != v1.CdcRunnerIncompatible {
		t.Errorf("server 1: %+v", kc.Status.Cdc.Servers[1])
	}
	if meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcImageMismatch) == nil {
		t.Error("no CdcImageMismatch")
	}
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcDriversDiffer); c == nil || !strings.Contains(c.Message, "mysql") {
		t.Errorf("CdcDriversDiffer %+v", c)
	}
	// every server alike: both conditions go
	f.servers = []kingres.CdcServer{srv("s0", "0.6.0", "aa"), srv("s1", "0.6.0", "aa"), srv("s2", "0.6.0", "aa")}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	for _, ty := range []string{v1.ConditionCdcImageMismatch, v1.ConditionCdcDriversDiffer} {
		if meta.FindStatusCondition(kc.Status.Conditions, ty) != nil {
			t.Errorf("%s stays", ty)
		}
	}
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcRunnerReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("CdcRunnerReady %+v", c)
	}
}

func TestObserveCdcOffWithMirrorsSaysSidecarMissing(t *testing.T) {
	kc := cdcKC(false)
	f := &fakeCdc{mirrors: kingres.CdcMirrors{Active: 1}}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcSidecarMissing) == nil {
		t.Error("no CdcSidecarMissing with an active mirror and no sidecar")
	}
	f.mirrors = kingres.CdcMirrors{}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcSidecarMissing) != nil {
		t.Error("CdcSidecarMissing stays")
	}
}

func TestObserveCdcProductSwitchOff(t *testing.T) {
	kc := cdcKC(true)
	f := &fakeCdc{err: kingres.ErrCdcDisabled}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcRunnerReady); c == nil || c.Reason != "ProductSwitchOff" {
		t.Errorf("CdcRunnerReady %+v", c)
	}
}

func stsWithSidecar(image string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "kingresd"}, {Name: builder.CdcRunnerContainer, Image: image}},
	}}}}
}

func TestDisableIsRefusedWhileMirrorsAreActive(t *testing.T) {
	const dig = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	live := stsWithSidecar("kingres/cdc-runner:0.6.0@" + dig)
	kc := cdcKC(false)
	kc.Status.Cdc.Mirrors.Active = 2
	r := cdcReconciler()
	if !r.keepCdcSidecar(kc, live, true) {
		t.Error("the disable was not refused")
	}
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcDisableRefused); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("CdcDisableRefused %+v", c)
	}
	// the resource itself is not changed
	if kc.Spec.Cdc.Enabled {
		t.Error("the resource was changed")
	}
	// no active mirror: the disable goes through and the condition goes
	kc.Status.Cdc.Mirrors.Active = 0
	if r.keepCdcSidecar(kc, live, true) || meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcDisableRefused) != nil {
		t.Error("the disable was held with no mirror")
	}
	// no sidecar in the live template: nothing to keep
	kc.Status.Cdc.Mirrors.Active = 3
	if r.keepCdcSidecar(kc, &appsv1.StatefulSet{}, true) {
		t.Error("a sidecar was invented")
	}
}

func TestObserveCdcRefusedDisableIsNotSidecarMissing(t *testing.T) {
	kc := cdcKC(false)
	meta.SetStatusCondition(&kc.Status.Conditions, metav1.Condition{Type: v1.ConditionCdcDisableRefused, Status: metav1.ConditionTrue, Reason: "MirrorsActive"})
	f := &fakeCdc{mirrors: kingres.CdcMirrors{Active: 1}}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcSidecarMissing) != nil {
		t.Error("CdcSidecarMissing set while the disable is refused and the sidecar stays")
	}
}

// A sidecar that is up while its runners keep failing is not ready (review M1).
func TestObserveCdcRunnersFailingMakesRunnerReadyFalse(t *testing.T) {
	kc := cdcKC(true)
	bad := srv("s1", "0.6.0", "aa")
	bad.RunnerFailing, bad.LastRunnerExit = true, "exit status 1"
	f := &fakeCdc{servers: []kingres.CdcServer{srv("s0", "0.6.0", "aa"), bad, srv("s2", "0.6.0", "aa")}}
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcRunnerReady)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "RunnersFailing" || !strings.Contains(c.Message, "kdb-1 runners keep failing (last: exit status 1)") {
		t.Fatalf("CdcRunnerReady %+v", c)
	}
	bad.RunnerFailing = false
	f.servers[1] = bad
	cdcReconciler().observeCdc(context.Background(), kc, cdcCluster{api: f}, &observation{bearer: "b", leader: "s0"})
	if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcRunnerReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("CdcRunnerReady after recovery %+v", c)
	}
}
