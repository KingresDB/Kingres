// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

func id(i int) string { return fmt.Sprintf("kdb-%d.kingres-hl.db.svc", i) }

// live harness: the controller against the same fake kingresd that the tests of
// the Job use.
type live struct {
	*harness
	f *formation.Fake
}

func newLive(t *testing.T, servers, pods int, mut func(*v1.KingresCluster)) *live {
	t.Helper()
	f := formation.NewFake(pods)
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) {
		kc.Spec.Servers = int32(servers)
		if mut != nil {
			mut(kc)
		}
	}))
	h.r.Connect = func(context.Context, *v1.KingresCluster) (Cluster, error) { return f, nil }
	return &live{h, f}
}

// pods makes the pod objects of the first n pods, ready or not.
func (l *live) pods(n int, ready bool) {
	l.t.Helper()
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("kdb-%d", i)
		var p corev1.Pod
		if err := l.c.Get(context.Background(), l.key2(name), &p); err == nil {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: condStatus(ready)}}
			if err := l.c.Status().Update(context.Background(), &p); err != nil {
				l.t.Fatal(err)
			}
			continue
		}
		p = corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db", Labels: builder.SelectorLabels("kdb")},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: condStatus(ready)}}},
		}
		if err := l.c.Create(context.Background(), &p); err != nil {
			l.t.Fatal(err)
		}
	}
}

func condStatus(b bool) corev1.ConditionStatus {
	if b {
		return corev1.ConditionTrue
	}
	return corev1.ConditionFalse
}

// until runs passes until the condition holds, at most n.
func (l *live) until(n int, ok func(*v1.KingresCluster) bool) *v1.KingresCluster {
	l.t.Helper()
	for i := 0; i < n; i++ {
		l.reconcile()
		if kc := l.get(); ok(kc) {
			return kc
		}
	}
	l.t.Fatalf("not reached in %d passes; status %+v", n, l.get().Status)
	return nil
}

func formed(kc *v1.KingresCluster) bool { return kc.Status.Formation.Phase == formation.PhaseComplete }

func (l *live) replicas() int {
	var s appsv1.StatefulSet
	l.mustGet("kdb", &s)
	return int(*s.Spec.Replicas)
}

func (l *live) pdb() int {
	var p policyv1.PodDisruptionBudget
	l.mustGet("kdb", &p)
	return p.Spec.MaxUnavailable.IntValue()
}

// A formed, observed cluster of n servers with ready pods.
func formedCluster(t *testing.T, servers int, mut func(*v1.KingresCluster)) *live {
	l := newLive(t, servers, servers+2, mut)
	l.pods(servers, true)
	l.until(12, formed)
	l.until(3, func(kc *v1.KingresCluster) bool {
		return len(kc.Status.Servers) == servers && kc.Status.Servers[0].State != ""
	})
	return l
}

// ---------------------------------------------------------------------------

func TestTheOperatorFormsTheCluster(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	kc := l.until(12, formed)
	if kc.Status.ClusterID != "cluster-1" {
		t.Errorf("cluster id %q", kc.Status.ClusterID)
	}
	if c := cond(kc, v1.ConditionFormed); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Formed: %+v", c)
	}
	if l.f.Inits != 1 {
		t.Errorf("initCluster took effect %d times", l.f.Inits)
	}
	// The Secret of the first administrator that the operator made is kept (0.3.1: the password is lost if unread) and the condition says where it is.
	var boot corev1.Secret
	l.mustGet("kdb-admin-bootstrap", &boot)
	if len(boot.Data["admin-password"]) == 0 || boot.Annotations[MadeByAnnotation] != "true" {
		t.Errorf("the bootstrap Secret that the operator made is not kept intact after the formation: %v", boot.Annotations)
	}
	if c := cond(kc, v1.ConditionFormed); c == nil || !strings.Contains(c.Message, "kdb-admin-bootstrap") {
		t.Errorf("the Formed message does not say where the password is: %+v", c)
	}
	var op corev1.Secret
	l.mustGet("kdb-operator", &op)
}

// A Secret of the user's is not made again and not deleted at the end.
func TestTheUsersBootstrapSecretStays(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	user := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kdb-admin-bootstrap", Namespace: "db"},
		Data: map[string][]byte{"admin-username": []byte("root_admin"), "admin-password": []byte("a-good-password-1")}}
	if err := l.c.Create(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	l.until(12, formed)
	var s corev1.Secret
	l.mustGet("kdb-admin-bootstrap", &s)
	if string(s.Data["admin-password"]) != "a-good-password-1" {
		t.Errorf("the user's Secret was changed")
	}
}

// The Job of the chart and the operator give the same result against the same fake.
func TestJobAndOperatorGiveTheSameResult(t *testing.T) {
	job := formation.NewFake(3)
	if err := job.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	l.until(12, formed)

	if !reflect.DeepEqual(job.State, l.f.State) || !reflect.DeepEqual(job.ClusterID, l.f.ClusterID) {
		t.Errorf("states differ:\njob %v %v\nop  %v %v", job.State, job.ClusterID, l.f.State, l.f.ClusterID)
	}
	keys := func(m map[string]string) []string {
		var k []string
		for x := range m {
			k = append(k, x)
		}
		sort.Strings(k)
		return k
	}
	if !reflect.DeepEqual(keys(job.Catalog), keys(l.f.Catalog)) || !reflect.DeepEqual(job.Roles, l.f.Roles) {
		t.Errorf("catalogs or roles differ")
	}
	if job.Escrow != l.f.Escrow || job.AutoFail != l.f.AutoFail || job.Inits != l.f.Inits {
		t.Errorf("settings differ: %v %v %d / %v %v %d", job.Escrow, job.AutoFail, job.Inits, l.f.Escrow, l.f.AutoFail, l.f.Inits)
	}
	if job.Rec.Phase != l.f.Rec.Phase || job.Rec.ClusterID != l.f.Rec.ClusterID || !reflect.DeepEqual(job.Rec.Applied, l.f.Rec.Applied) {
		t.Errorf("records differ: %+v %+v", job.Rec, l.f.Rec)
	}
	// With automatic failover asked for, both switch it on.
	job2 := formation.NewFake(3)
	fm := job2.NewFormer(3)
	fm.Cfg.Initial.AutoFailover = true
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	l2 := newLive(t, 3, 3, func(kc *v1.KingresCluster) { kc.Spec.Initial.AutoFailover = true })
	l2.pods(3, true)
	l2.until(12, formed)
	if !job2.AutoFail || !l2.f.AutoFail {
		t.Errorf("automatic failover: job %v, operator %v", job2.AutoFail, l2.f.AutoFail)
	}
}

func TestFormationStopsForAPersonAndSaysWhy(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	l.f.Rec = &formation.Record{Phase: formation.PhaseComplete, Initiator: id(0), ClusterID: "cluster-1"}
	l.reconcile()
	kc := l.get()
	c := cond(kc, v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonFormationRecordedEmpty || kc.Status.Phase != v1.PhaseBlocked {
		t.Fatalf("%+v phase %s", c, kc.Status.Phase)
	}
	if l.f.Calls["initCluster"] != 0 {
		t.Errorf("a second initCluster (K5)")
	}

	l = newLive(t, 3, 3, nil)
	l.pods(3, true)
	l.f.Logs["kdb-1"] = `{"msg":"starting"}` + "\n"
	for i := 0; i < 8; i++ {
		l.reconcile()
	}
	c = cond(l.get(), v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonPinMismatch {
		t.Fatalf("pin: %+v", c)
	}
	if l.f.Calls["addServer"] != 0 {
		t.Errorf("addServer with no pin")
	}
}

func TestPodsThatDoNotAnswerAreWaitedFor(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	l.f.Missing["kdb-2"] = true
	res := l.reconcile()
	kc := l.get()
	if kc.Status.Phase != v1.PhaseForming || res.RequeueAfter != RequeueWaiting {
		t.Errorf("phase %s requeue %v", kc.Status.Phase, res.RequeueAfter)
	}
	if c := cond(kc, v1.ConditionFormed); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "Waiting" {
		t.Errorf("Formed: %+v", c)
	}
	if l.f.Calls["initCluster"] != 0 {
		t.Errorf("initCluster before every pod is there")
	}
}

func TestObservationAndRealPhase(t *testing.T) {
	l := formedCluster(t, 3, nil)
	kc := l.get()
	if kc.Status.Phase != v1.PhaseReady {
		t.Fatalf("phase %s: %+v", kc.Status.Phase, kc.Status.Conditions)
	}
	if kc.Status.Version != "0.3.0" || len(kc.Status.Servers) != 3 {
		t.Errorf("version %q servers %v", kc.Status.Version, kc.Status.Servers)
	}
	s0 := kc.Status.Servers[0]
	if s0.Name != "kdb-0" || s0.ServerID != id(0) || s0.Pod != "Ready" || s0.State != "live" || !s0.ManagerLeader {
		t.Errorf("%+v", s0)
	}
	for _, ty := range []string{v1.ConditionAvailable, v1.ConditionHealthy, v1.ConditionFormed} {
		if c := cond(kc, ty); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("%s: %+v", ty, c)
		}
	}
	// The escrow is pending until a standby of the map group is ready (13.1 step 6).
	if c := cond(kc, v1.ConditionCaKeyNotEscrowed); c == nil || c.Reason != "CaKeyEscrowPending" {
		t.Errorf("escrow: %+v", c)
	}
	l.f.EscrowComplete = true
	l.reconcile()
	if c := cond(l.get(), v1.ConditionCaKeyNotEscrowed); c != nil {
		t.Errorf("the escrow is complete and the condition stays: %+v", c)
	}
	// A critical alert is not healthy and not Ready.
	l.f.AlertsCritical = 2
	l.reconcile()
	kc = l.get()
	if kc.Status.Phase != v1.PhaseDegraded || cond(kc, v1.ConditionHealthy).Status != metav1.ConditionFalse || kc.Status.Alerts.Critical != 2 {
		t.Errorf("phase %s alerts %+v", kc.Status.Phase, kc.Status.Alerts)
	}
	if cond(kc, v1.ConditionAvailable).Status != metav1.ConditionTrue {
		t.Errorf("a critical alert makes the cluster unavailable")
	}
}

func TestOneServerSuspectAndMajorityLost(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.f.Catalog[id(2)] = "suspect"
	l.reconcile()
	kc := l.get()
	if kc.Status.Phase != v1.PhaseDegraded || cond(kc, v1.ConditionAvailable).Status != metav1.ConditionTrue {
		t.Errorf("one server suspect: phase %s", kc.Status.Phase)
	}
	l.f.Catalog[id(1)] = "dead"
	l.reconcile()
	kc = l.get()
	if cond(kc, v1.ConditionAvailable).Status != metav1.ConditionFalse {
		t.Errorf("a majority is lost and the cluster is available")
	}
	if kc.Status.Servers[1].State != "dead" {
		t.Errorf("the state of a server is kingresd's: %+v", kc.Status.Servers[1])
	}
}

func TestANotReadyPodIsNotADeadServer(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.pods(3, true)
	l.pods(1, false) // pod 0 not ready
	l.reconcile()
	kc := l.get()
	if kc.Status.Servers[0].Pod != "NotReady" || kc.Status.Servers[0].State != "live" {
		t.Errorf("%+v", kc.Status.Servers[0])
	}
	if kc.Status.Phase == v1.PhaseReady {
		t.Errorf("Ready with a pod that is not ready")
	}
	if cond(kc, v1.ConditionHealthy).Status != metav1.ConditionTrue {
		t.Errorf("a NotReady pod is read as an unhealthy server")
	}
}

func TestMixedVersionsKeepTheRunningVersion(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.f.Versions[id(2)] = "0.3.1"
	l.reconcile()
	kc := l.get()
	if kc.Status.Version != "0.3.0" {
		t.Errorf("version %q: it changes only when every server agrees", kc.Status.Version)
	}
	if cond(kc, v1.ConditionHealthy).Status != metav1.ConditionFalse || kc.Status.Phase == v1.PhaseReady {
		t.Errorf("mixed versions are healthy")
	}
}

func TestKingresdbUnreachableIsNeverReady(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.f.Roles[formation.OperatorUser] = false // the operator's account cannot sign in
	l.reconcile()
	kc := l.get()
	if kc.Status.Phase != v1.PhaseDegraded {
		t.Errorf("phase %s", kc.Status.Phase)
	}
	if c := cond(kc, v1.ConditionAvailable); c == nil || c.Status != metav1.ConditionUnknown || c.Reason != "CannotObserve" {
		t.Errorf("%+v", c)
	}
	l.r.Connect = func(context.Context, *v1.KingresCluster) (Cluster, error) { return nil, fmt.Errorf("no CA yet") }
	l.reconcile()
	if c := cond(l.get(), v1.ConditionAvailable); c == nil || c.Reason != "CannotConnect" {
		t.Errorf("%+v", c)
	}
}

func TestScaleUpJoinsTheNewServer(t *testing.T) {
	l := formedCluster(t, 3, nil)
	kc := l.get()
	kc.Spec.Servers = 4
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.pods(4, true)
	l.until(8, func(kc *v1.KingresCluster) bool { return len(l.f.Catalog) == 4 })
	if l.replicas() != 4 {
		t.Errorf("replicas %d", l.replicas())
	}
	if l.f.State[id(3)] != "clustered" || l.f.Inits != 1 {
		t.Errorf("state %s, initCluster %d", l.f.State[id(3)], l.f.Inits)
	}
	l.until(4, func(kc *v1.KingresCluster) bool { return kc.Status.Phase == v1.PhaseReady })
}

func TestScaleUpIsHeldWhileAnUpdateOrAFailoverRuns(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.setStatus(func(s *v1.KingresClusterStatus) { s.Update.Phase = "Running" })
	kc := l.get()
	kc.Spec.Servers = 4
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.pods(4, true)
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if len(l.f.Catalog) != 3 || l.replicas() != 3 {
		t.Errorf("a server was added during an update: %d servers, %d replicas", len(l.f.Catalog), l.replicas())
	}
	if c := cond(l.get(), v1.ConditionProgressing); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("%+v", c)
	}
	// The update ends; a failover runs: still held.
	l.setStatus(func(s *v1.KingresClusterStatus) { s.Update = v1.UpdateStatus{} })
	l.f.FailoverState = "running"
	n := l.f.Calls["addServer"]
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if l.f.Calls["addServer"] != n {
		t.Errorf("a server was added during a failover")
	}
	l.f.FailoverState = "idle"
	l.until(8, func(*v1.KingresCluster) bool { return len(l.f.Catalog) == 4 })
}

func fourServerCluster(t *testing.T, mut func(*v1.KingresCluster)) *live {
	l := formedCluster(t, 4, mut)
	l.f.DrainTicks = 2
	kc := l.get()
	kc.Spec.Servers = 3
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestScaleDownDrainsFirstAndLowersReplicasAfter(t *testing.T) {
	l := fourServerCluster(t, nil)
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-kdb-3", Namespace: "db"}}
	if err := l.c.Create(context.Background(), pvc); err != nil {
		t.Fatal(err)
	}
	l.reconcile() // preview and drain
	if len(l.f.Drains) != 1 || l.f.Drains[0] != id(3) {
		t.Fatalf("drains %v", l.f.Drains)
	}
	kc := l.get()
	if kc.Status.Scale.Phase != ScaleDraining || kc.Status.Scale.Server != id(3) || kc.Status.Phase != v1.PhaseScaling {
		t.Errorf("scale %+v phase %s", kc.Status.Scale, kc.Status.Phase)
	}
	// Never lowered before the drain has finished.
	for i := 0; i < 2; i++ {
		l.reconcile()
		if l.replicas() != 4 {
			t.Fatalf("replicas lowered to %d while the server was draining", l.replicas())
		}
	}
	l.until(6, func(kc *v1.KingresCluster) bool { return kc.Status.Scale.Phase == "" && l.replicas() == 3 })
	if l.f.Calls["drain"] != 1 {
		t.Errorf("drain was asked %d times", l.f.Calls["drain"])
	}
	kc = l.get()
	if len(kc.Status.OrphanedVolumes) != 1 || kc.Status.OrphanedVolumes[0] != "data-kdb-3" {
		t.Errorf("orphaned volumes %v", kc.Status.OrphanedVolumes)
	}
	// The claim is still there (K4).
	var p corev1.PersistentVolumeClaim
	l.mustGet("data-kdb-3", &p)
	if _, ok := l.f.Catalog[id(3)]; ok {
		t.Errorf("the server is still in the catalog")
	}
}

func TestScaleDownBlockedIsNeverAcknowledged(t *testing.T) {
	cases := map[string]formation.DrainPreview{
		"a blocker":  {CanDrain: false, Blockers: []string{"replicas_cannot_be_kept: fewer servers than the replica count would remain"}},
		"local data": {CanDrain: true, LocalData: true},
		"cannot":     {CanDrain: false},
	}
	for name, pv := range cases {
		t.Run(name, func(t *testing.T) {
			l := fourServerCluster(t, nil)
			l.f.Previews[id(3)] = pv
			l.reconcile()
			kc := l.get()
			c := cond(kc, v1.ConditionBlocked)
			if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonScaleBlocked || kc.Status.Phase != v1.PhaseBlocked {
				t.Fatalf("%+v phase %s", c, kc.Status.Phase)
			}
			if len(l.f.Drains) != 0 || l.replicas() != 4 {
				t.Errorf("a blocked drain was started or replicas lowered: %v %d", l.f.Drains, l.replicas())
			}
			if name == "local data" && !strings.Contains(c.Message, "never gives") {
				t.Errorf("%s", c.Message)
			}
		})
	}
}

func TestScaleDownIsHeldWhileBusy(t *testing.T) {
	for name, set := range map[string]func(*live){
		"a failover":  func(l *live) { l.f.FailoverState = "running" },
		"a rebalance": func(l *live) { l.f.RebalanceState = "running" },
		"an update":   func(l *live) { l.setStatus(func(s *v1.KingresClusterStatus) { s.Update.Phase = "Running" }) },
	} {
		t.Run(name, func(t *testing.T) {
			l := fourServerCluster(t, nil)
			set(l)
			for i := 0; i < 3; i++ {
				l.reconcile()
			}
			if len(l.f.Drains) != 0 || l.replicas() != 4 {
				t.Errorf("drains %v replicas %d", l.f.Drains, l.replicas())
			}
			if c := cond(l.get(), v1.ConditionProgressing); c == nil || c.Reason != "ScaleHeld" {
				t.Errorf("%+v", c)
			}
		})
	}
}

func TestADrainThatFailsStopsForAPerson(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.reconcile()
	l.f.TaskState[l.get().Status.Scale.TaskID] = "failed"
	// The fake reports a drain task as running until it is done; make this one fail.
	l.r.Connect = func(context.Context, *v1.KingresCluster) (Cluster, error) { return &failingTask{l.f}, nil }
	l.reconcile()
	kc := l.get()
	if kc.Status.Scale.Phase != ScaleFailed {
		t.Fatalf("scale %+v", kc.Status.Scale)
	}
	if c := cond(kc, v1.ConditionBlocked); c == nil || c.Reason != v1.ReasonScaleBlocked || !strings.Contains(c.Message, "disk") {
		t.Errorf("%+v", c)
	}
	n := l.f.Calls["drain"]
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if l.f.Calls["drain"] != n || l.replicas() != 4 {
		t.Errorf("the operator retried or lowered replicas")
	}
}

type failingTask struct{ *formation.Fake }

func (f *failingTask) Task(context.Context, string, string, int64) (string, string, error) {
	return "failed", "disk", nil
}

func TestAServerThatNeverJoinedLeavesWithoutADrain(t *testing.T) {
	l := formedCluster(t, 3, nil)
	// Replicas were raised by hand to 4 but pod 3 never joined (it is empty).
	var sts appsv1.StatefulSet
	l.mustGet("kdb", &sts)
	four := int32(4)
	sts.Spec.Replicas = &four
	if err := l.c.Update(context.Background(), &sts); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if l.replicas() != 3 {
		t.Errorf("replicas %d: an empty pod above the resource's count is removed without a drain", l.replicas())
	}
	if len(l.f.Drains) != 0 {
		t.Errorf("a drain of a server that is not in the catalog")
	}
}

// ---------------------------------------------------------------------------
// The budget (design R6).

func TestBudgetFollowsTheHealthAndIsBounded(t *testing.T) {
	l := formedCluster(t, 3, nil)
	if l.pdb() != 1 {
		t.Fatalf("a healthy cluster: budget %d", l.pdb())
	}
	l.f.AlertsCritical = 1
	l.reconcile()
	if l.pdb() != 0 {
		t.Errorf("an unhealthy cluster: budget %d", l.pdb())
	}
	// Held at 0 for a bounded time, then PdbOverrideNeeded and 1.
	now := fixedNow
	l.r.Now = func() time.Time { return now.Add(HoldBound - time.Minute) }
	l.reconcile()
	if l.pdb() != 0 || cond(l.get(), v1.ConditionPdbOverride) != nil {
		t.Errorf("released too early: %d", l.pdb())
	}
	l.r.Now = func() time.Time { return now.Add(HoldBound + time.Hour) }
	l.reconcile()
	if l.pdb() != 1 {
		t.Errorf("the hold never ends: budget %d", l.pdb())
	}
	if c := cond(l.get(), v1.ConditionPdbOverride); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("%+v", c)
	}
	// Healthy again: the condition goes and the budget stays at 1.
	l.f.AlertsCritical = 0
	l.reconcile()
	if l.pdb() != 1 || cond(l.get(), v1.ConditionPdbOverride) != nil {
		t.Errorf("budget %d, override %+v", l.pdb(), cond(l.get(), v1.ConditionPdbOverride))
	}
}

func TestBudgetIsZeroWhileBusy(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.f.RebalanceState = "running"
	l.reconcile()
	if l.pdb() != 0 {
		t.Errorf("budget %d during a rebalance", l.pdb())
	}
	// A busy cluster does not run out the hold: busy is not "only a person can resolve".
	l.r.Now = func() time.Time { return fixedNow.Add(10 * HoldBound) }
	l.reconcile()
	if l.pdb() != 0 {
		t.Errorf("the hold expired during a rebalance")
	}
	l.f.RebalanceState = "idle"
	l.reconcile()
	if l.pdb() != 1 {
		t.Errorf("budget %d after the rebalance", l.pdb())
	}
}

func TestBudgetIsNotTouchedWhenKingresdbIsUnreachable(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.f.AlertsCritical = 1
	l.reconcile()
	l.f.Roles[formation.OperatorUser] = false
	l.reconcile()
	if l.pdb() != 0 {
		t.Errorf("the budget moved without an observation: %d", l.pdb())
	}
}

func TestBudgetOfAForeignObjectIsLeftAlone(t *testing.T) {
	l := formedCluster(t, 3, nil)
	var p policyv1.PodDisruptionBudget
	l.mustGet("kdb", &p)
	p.Labels["app.kubernetes.io/managed-by"] = "Helm"
	if err := l.c.Update(context.Background(), &p); err != nil {
		t.Fatal(err)
	}
	l.f.AlertsCritical = 1
	l.reconcile()
	l.mustGet("kdb", &p)
	if p.Spec.MaxUnavailable.IntValue() != 1 {
		t.Errorf("the operator changed a budget that is not its own")
	}
}

var _ = client.ObjectKey{}
var _ = meta.FindStatusCondition

// A cluster without distributed tables: kingresd answers drainServer with 409 nothing_to_rebalance
// (found on kind). The operator asks for the removal directly, and the scale-down finishes.
func TestScaleDownOfAClusterWithNothingToDrainRemovesTheServer(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.NothingToRebalance = true
	for i := 0; i < 10 && l.replicas() != 3; i++ {
		l.reconcile()
	}
	if l.replicas() != 3 {
		t.Fatalf("replicas %d, scale %+v", l.replicas(), l.get().Status.Scale)
	}
	if len(l.f.Removed) != 1 || l.f.Removed[0] != id(3) || len(l.f.Drains) != 0 {
		t.Errorf("removed %v drains %v", l.f.Removed, l.f.Drains)
	}
}

// If the removal is refused (the server hosts the map group, or owns a bucket) the resource says
// so and nothing is lowered.
func TestScaleDownRefusedByTheRemovalIsBlockedAndNothingIsLowered(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.NothingToRebalance = true
	l.f.RemoveErr = &kingres.APIError{Op: "removeServer", Status: 409, Code: "server_hosts_map_group", Detail: "the server hosts the map group"}
	for i := 0; i < 4; i++ {
		l.reconcile()
	}
	if l.replicas() != 4 {
		t.Errorf("replicas %d: lowered although the removal was refused", l.replicas())
	}
	if c := cond(l.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonScaleBlocked {
		t.Errorf("blocked %+v", c)
	}
}

// A shard group with a standby that is still being built (group_degraded) is waited for, not Blocked:
// found on kind, where it showed as Blocked for a minute after every join.
func TestScaleDownWaitsForAStandbyThatIsBeingBuilt(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.DrainTicks = 0
	l.f.Previews[id(3)] = formation.DrainPreview{CanDrain: false, Blockers: []string{"group_degraded: Shard group [3] has fewer healthy standbys than the replica count"}}
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	kc := l.get()
	if meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) || kc.Status.Phase == v1.PhaseBlocked {
		t.Fatalf("blocked for a transient reason: phase %s", kc.Status.Phase)
	}
	if c := cond(kc, v1.ConditionProgressing); c == nil || c.Reason != "ScaleWaiting" {
		t.Errorf("progressing %+v", c)
	}
	if len(l.f.Drains) != 0 || l.replicas() != 4 {
		t.Errorf("a drain started on a degraded group: %v %d", l.f.Drains, l.replicas())
	}
	// The standby is built: the preview is clean and the scale-down goes on.
	delete(l.f.Previews, id(3))
	for i := 0; i < 10 && l.replicas() != 3; i++ {
		l.reconcile()
	}
	if l.replicas() != 3 {
		t.Errorf("the scale-down did not go on: replicas %d", l.replicas())
	}
}

// A Formed condition left over from the time when the pods did not exist (a resource made again over
// the claims and the record of a deleted one) is made true once the record says the formation is
// complete (found on kind: it stayed False/Waiting for ever).
func TestFormedConditionFollowsACompleteFormationRecord(t *testing.T) {
	l := formedCluster(t, 3, nil)
	l.setStatus(func(s *v1.KingresClusterStatus) {
		meta.SetStatusCondition(&s.Conditions, metav1.Condition{Type: v1.ConditionFormed, Status: metav1.ConditionFalse, Reason: "Waiting", Message: "not ready yet: pod kdb-0 does not exist"})
	})
	l.reconcile()
	if c := cond(l.get(), v1.ConditionFormed); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("formed condition %+v", c)
	}
}

// A server of the catalog that has no pod (the resource was made again with fewer servers over the
// claims and the record of a deleted one; found on kind) is said so: the phase is Degraded and not
// Scaling, the condition names the server and what a person does, and nothing is drained.
func TestACatalogServerWithoutAPodIsReported(t *testing.T) {
	l := formedCluster(t, 4, nil)
	kc := l.get()
	kc.Spec.Servers = 3
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	// The StatefulSet is already at 3 (an earlier scale-down lowered it), but the dead server stays listed.
	l.setReplicas(3)
	l.f.Catalog[id(3)] = "dead"
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	kc = l.get()
	if kc.Status.Phase != v1.PhaseDegraded {
		t.Errorf("phase %s", kc.Status.Phase)
	}
	if c := cond(kc, v1.ConditionProgressing); c == nil || c.Reason != "ServerWithoutPod" || !strings.Contains(c.Message, "kdb-3") {
		t.Errorf("progressing %+v", c)
	}
	if len(l.f.Drains) != 0 || len(l.f.Removed) != 0 {
		t.Errorf("the operator drained or removed it: %v %v", l.f.Drains, l.f.Removed)
	}
}

func (l *live) setReplicas(n int32) {
	l.t.Helper()
	var s appsv1.StatefulSet
	l.mustGet("kdb", &s)
	s.Spec.Replicas = &n
	if err := l.c.Update(context.Background(), &s); err != nil {
		l.t.Fatal(err)
	}
}

// A change that needs a restart is staged and the status says so: the pods that run an older
// template than the StatefulSet make RestartRequired (found on kind: the condition was never set).
func TestRestartRequiredWhenPodsRunAnOlderTemplate(t *testing.T) {
	l := formedCluster(t, 3, nil)
	var s appsv1.StatefulSet
	l.mustGet("kdb", &s)
	s.Status.UpdateRevision = "kdb-rev2"
	if err := l.c.Status().Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"kdb-0", "kdb-1", "kdb-2"} {
		var p corev1.Pod
		l.mustGet(n, &p)
		p.Labels["controller-revision-hash"] = "kdb-rev1"
		if err := l.c.Update(context.Background(), &p); err != nil {
			t.Fatal(err)
		}
	}
	l.reconcile()
	if c := cond(l.get(), v1.ConditionRestartRequired); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "3 of 3") {
		t.Fatalf("restart required %+v", c)
	}
	// A person restarts them: the new pods carry the new revision, and the condition goes.
	for _, n := range []string{"kdb-0", "kdb-1", "kdb-2"} {
		var p corev1.Pod
		l.mustGet(n, &p)
		p.Labels["controller-revision-hash"] = "kdb-rev2"
		if err := l.c.Update(context.Background(), &p); err != nil {
			t.Fatal(err)
		}
	}
	l.reconcile()
	if c := cond(l.get(), v1.ConditionRestartRequired); c != nil {
		t.Errorf("the condition stays: %+v", c)
	}
	// And the operator restarted nothing.
	var pods corev1.PodList
	if err := l.c.List(context.Background(), &pods); err != nil || len(pods.Items) != 3 {
		t.Errorf("pods %d %v", len(pods.Items), err)
	}
}
