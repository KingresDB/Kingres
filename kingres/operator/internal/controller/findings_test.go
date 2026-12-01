// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// Tests of the findings of the independent review of the first rounds (review-p21).

// wrap puts an interceptor between the controller and the client; the plain client
// stays the reader that is not the cache.
func (l *live) wrap(f interceptor.Funcs) client.Client {
	base := l.r.Client
	l.r.Reader = base
	l.r.Client = interceptor.NewClient(base.(client.WithWatch), f)
	return base
}

// ---- H1: a replayed scale-down step never lowers the replicas twice -----------------

func TestScaleDownSurvivesAFailedStatusWrite(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.DrainTicks = 0
	fail := false
	l.wrap(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
		if kc, ok := obj.(*v1.KingresCluster); ok && fail && kc.Status.Scale.Phase == "" {
			fail = false
			return apierrors.NewConflict(schema.GroupResource{Resource: "kingresclusters"}, kc.Name, errors.New("the resource changed"))
		}
		return c.SubResource(sub).Update(ctx, obj, opts...)
	}})
	// Pass 1 starts the drain, pass 2 reads the task (the server leaves the catalog).
	l.reconcile()
	l.reconcile()
	// Pass 3 lowers the replicas and its status write (the step is cleared) fails once.
	fail = true
	if _, err := l.r.Reconcile(context.Background(), reqOf(l)); err == nil {
		t.Fatalf("the status write did not fail")
	}
	if l.replicas() != 3 {
		t.Fatalf("replicas %d after the step: want 3", l.replicas())
	}
	if kc := l.get(); kc.Status.Scale.Phase != ScaleDrained || kc.Status.Scale.Server != id(3) {
		t.Fatalf("the persisted step is %+v, want Drained for %s", kc.Status.Scale, id(3))
	}
	// The next passes must not lower the replicas again: server 2 was never drained.
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if l.replicas() != 3 {
		t.Errorf("replicas %d: a replayed step lowered them for a server that was never drained", l.replicas())
	}
	if kc := l.get(); kc.Status.Scale.Phase != "" {
		t.Errorf("the step stays: %+v", kc.Status.Scale)
	}
	if len(l.f.Drains) != 1 || l.f.Drains[0] != id(3) {
		t.Errorf("drains %v", l.f.Drains)
	}
	if _, ok := l.f.Catalog[id(2)]; !ok {
		t.Errorf("server 2 left the catalog")
	}
}

func TestFinishScaleReadsTheStatefulSetWithoutTheCache(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.DrainTicks = 0
	for i := 0; i < 8 && l.replicas() != 3; i++ {
		l.reconcile()
	}
	if l.replicas() != 3 {
		t.Fatalf("setup: replicas %d", l.replicas())
	}
	// A stale cache still says 4 replicas; the API server says 3.
	l.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if err := c.Get(ctx, key, obj, opts...); err != nil {
			return err
		}
		if s, ok := obj.(*appsv1.StatefulSet); ok {
			four := int32(4)
			s.Spec.Replicas = &four
		}
		return nil
	}})
	kc := l.get()
	kc.Status.Scale = v1.ScaleStatus{Phase: ScaleDrained, Server: id(3)}
	if err := l.r.finishScale(context.Background(), kc, id(3)); err != nil {
		t.Fatal(err)
	}
	if got := l.replicas(); got != 3 {
		t.Errorf("replicas %d: the stale cache made the step lower them again", got)
	}
	// Only the top server is ever removed: a step for another server lowers nothing.
	kc = l.get()
	kc.Status.Scale = v1.ScaleStatus{Phase: ScaleDrained, Server: id(1)}
	if err := l.r.finishScale(context.Background(), kc, id(1)); err != nil {
		t.Fatal(err)
	}
	if got := l.replicas(); got != 3 {
		t.Errorf("replicas %d after a step for server 1", got)
	}
}

func reqOf(l *live) ctrl.Request { return ctrl.Request{NamespacedName: l.key} }

// ---- H2: one cluster per namespace ----------------------------------------------------

func TestSecondClusterInANamespaceIsRefusedAndTouchesNothing(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.pods(3, true)
	older := l.get()
	older.CreationTimestamp = metav1.NewTime(fixedNow.Add(-time.Hour))
	if err := l.c.Update(context.Background(), older); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	var hl corev1.Service
	l.mustGet("kingres-hl", &hl)
	if hl.Annotations[ClusterAnnotation] != "kdb" {
		t.Fatalf("the headless Service does not name its cluster: %v", hl.Annotations)
	}
	sel := hl.Spec.Selector["app.kubernetes.io/instance"]

	// A second resource, younger.
	other := cluster("other", func(kc *v1.KingresCluster) { kc.CreationTimestamp = metav1.NewTime(fixedNow) })
	if err := l.c.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	oh := &harness{t: t, c: l.c, r: l.r, key: client.ObjectKey{Namespace: "db", Name: "other"}}
	oh.reconcile()
	got := oh.get()
	c := cond(got, v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonNamespaceInUse || got.Status.Phase != v1.PhaseBlocked {
		t.Fatalf("Blocked: %+v phase %s", c, got.Status.Phase)
	}
	// It made nothing and changed nothing of the first cluster's.
	for name, o := range map[string]client.Object{"other": &appsv1.StatefulSet{}, "other-client": &corev1.Service{}, "other-console": &corev1.Service{}} {
		if !l.absent(name, o) {
			t.Errorf("the refused resource made %s", name)
		}
	}
	l.mustGet("kingres-hl", &hl)
	if hl.Spec.Selector["app.kubernetes.io/instance"] != sel || hl.Annotations[ClusterAnnotation] != "kdb" {
		t.Errorf("the headless Service of the first cluster was changed: %v %v", hl.Spec.Selector, hl.Annotations)
	}

	// Deleting the refused resource must not delete the Service it does not own.
	if err := l.c.Delete(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	oh.reconcile()
	if l.absent("kingres-hl", &corev1.Service{}) {
		t.Errorf("deleting the refused resource deleted the shared headless Service")
	}
	// The first cluster goes on.
	l.reconcile()
	if c := cond(l.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("the first cluster is blocked: %+v", c)
	}
}

// A Service of the fixed name that names another cluster is never adopted, whatever
// order the passes run in.
func TestHeadlessServiceOfAnotherClusterIsNotAdopted(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kingres-hl", Namespace: "db",
		Labels:      builder.Labels("zzz"),
		Annotations: map[string]string{ClusterAnnotation: "zzz"}},
		Spec: corev1.ServiceSpec{ClusterIP: "None", Ports: []corev1.ServicePort{{Name: "x", Port: 1}}}}
	if err := l.c.Create(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	c := cond(l.get(), v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonNamespaceInUse {
		t.Fatalf("%+v", c)
	}
	var hl corev1.Service
	l.mustGet("kingres-hl", &hl)
	if hl.Annotations[ClusterAnnotation] != "zzz" {
		t.Errorf("adopted")
	}
}

// ---- H3: busy is everything that is not idle ---------------------------------------

func enumOf(t *testing.T, schema string) []string {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Components.Schemas[schema].Properties["state"].Enum
}

// Every state in the contract is classified here, so that a new value fails the
// test until someone decides what it is.
func TestEveryActivityStateOfTheContractIsClassified(t *testing.T) {
	known := map[string]map[string]bool{ // schema -> state -> busy
		"FailoverStatus":  {"idle": false, "running": true, "paused": true, "failed": true},
		"RebalanceStatus": {"idle": false, "running": true, "stopping": true, "stopped": true, "failed": true},
	}
	for schemaName, states := range known {
		enum := enumOf(t, schemaName)
		if len(enum) == 0 {
			t.Fatalf("no states for %s in the contract", schemaName)
		}
		for _, s := range enum {
			busy, ok := states[s]
			if !ok {
				t.Errorf("%s has the state %q, which this controller does not classify: decide whether it is busy", schemaName, s)
				continue
			}
			a := formation.Activity{Failover: "idle", Rebalance: "idle"}
			if schemaName == "FailoverStatus" {
				a.Failover = s
			} else {
				a.Rebalance = s
			}
			if got, _ := a.Busy(); got != busy {
				t.Errorf("%s %q: Busy() = %v, want %v", schemaName, s, got, busy)
			}
		}
		for s := range states {
			found := false
			for _, e := range enum {
				found = found || e == s
			}
			if !found {
				t.Errorf("%s no longer has the state %q", schemaName, s)
			}
		}
	}
	if b, _ := (formation.Activity{}).Busy(); !b {
		t.Errorf("states that are not reported are idle")
	}
}

func TestBusyStatesHoldJoinAndScaleDownAndTheBudgetAndReady(t *testing.T) {
	type set func(*live)
	cases := map[string]set{}
	for _, s := range []string{"running", "paused", "failed"} {
		s := s
		cases["failover "+s] = func(l *live) { l.f.FailoverState = s }
	}
	for _, s := range []string{"running", "stopping", "stopped", "failed"} {
		s := s
		cases["rebalance "+s] = func(l *live) { l.f.RebalanceState = s }
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			l := fourServerCluster(t, nil) // a scale-down is wanted
			set(l)
			for i := 0; i < 3; i++ {
				l.reconcile()
			}
			if len(l.f.Drains) != 0 || l.replicas() != 4 {
				t.Errorf("drains %v replicas %d", l.f.Drains, l.replicas())
			}
			kc := l.get()
			if kc.Status.Phase == v1.PhaseReady {
				t.Errorf("Ready while %s", name)
			}
			if l.pdb() != 0 {
				t.Errorf("budget %d while %s", l.pdb(), name)
			}
			if c := cond(kc, v1.ConditionProgressing); c == nil || c.Status != metav1.ConditionTrue {
				t.Errorf("Progressing: %+v", c)
			}
			// The hold does not run out while it lasts (M7: not while a failover waits for a person).
			l.r.Now = func() time.Time { return fixedNow.Add(10 * HoldBound) }
			l.reconcile()
			if l.pdb() != 0 || cond(l.get(), v1.ConditionPdbOverride) != nil {
				t.Errorf("the hold ran out during %s", name)
			}
		})
	}
	// Scale-up is held too.
	l := formedCluster(t, 3, nil)
	kc := l.get()
	kc.Spec.Servers = 4
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.pods(4, true)
	l.f.FailoverState = "paused"
	n := l.f.Calls["addServer"]
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if l.f.Calls["addServer"] != n {
		t.Errorf("a server was added during a paused failover")
	}
}

// ---- M1: a drain that ended and left the server listed ----------------------------------

func TestADrainThatEndedWithTheServerStillListedIsRemoved(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.DrainTicks = 0
	l.f.StuckDrain = true
	l.until(8, func(kc *v1.KingresCluster) bool { return len(l.f.Removed) == 1 })
	if l.f.Removed[0] != id(3) {
		t.Errorf("removed %v", l.f.Removed)
	}
	l.until(6, func(kc *v1.KingresCluster) bool { return kc.Status.Scale.Phase == "" && l.replicas() == 3 })
}

func TestAStalledDrainSaysSo(t *testing.T) {
	l := fourServerCluster(t, nil)
	l.f.DrainTicks = 0
	l.f.StuckDrain = true
	l.f.RemoveErr = errors.New("409 operation_in_progress")
	now := fixedNow
	l.r.Now = func() time.Time { return now }
	for i := 0; i < 4; i++ {
		l.reconcile()
	}
	if c := cond(l.get(), v1.ConditionProgressing); c == nil || c.Reason != "DrainWaiting" || !strings.Contains(c.Message, "operation_in_progress") {
		t.Fatalf("Progressing: %+v", c)
	}
	if c := cond(l.get(), v1.ConditionBlocked); c != nil && c.Status == metav1.ConditionTrue {
		t.Fatalf("blocked at once: %+v", c)
	}
	now = fixedNow.Add(StallBound + time.Minute)
	l.reconcile()
	if c := cond(l.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonDrainStalled {
		t.Fatalf("%+v", c)
	}
	if l.replicas() != 4 {
		t.Errorf("replicas lowered")
	}
}

// ---- M2: Progressing never outlives the state it described -----------------------------

func TestProgressingReasonsAreCleared(t *testing.T) {
	l := formedCluster(t, 3, nil)
	kc := l.get()
	kc.Spec.Servers = 4
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.pods(4, true)
	l.f.RebalanceState = "running"
	l.reconcile()
	if c := cond(l.get(), v1.ConditionProgressing); c == nil || c.Reason != "ScaleHeld" && c.Reason != "Busy" {
		t.Fatalf("held: %+v", c)
	}
	l.f.RebalanceState = "idle"
	l.until(8, func(*v1.KingresCluster) bool { return len(l.f.Catalog) == 4 })
	l.until(6, func(kc *v1.KingresCluster) bool { return kc.Status.Phase == v1.PhaseReady })
	if c := cond(l.get(), v1.ConditionProgressing); c != nil {
		t.Errorf("Progressing=%s/%s stays after the cluster is Ready", c.Status, c.Reason)
	}
}

// ---- M3: the operator's own password is never made again after the formation --------

func TestOperatorSecretIsNotRegeneratedAfterTheFormation(t *testing.T) {
	l := formedCluster(t, 3, nil)
	var s corev1.Secret
	l.mustGet("kdb-operator", &s)
	if err := l.c.Delete(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if !l.absent("kdb-operator", &corev1.Secret{}) {
		t.Errorf("a new password was made for an account that exists in the cluster")
	}
	c := cond(l.get(), v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonSecretMissing || !strings.Contains(c.Message, "kdb-operator") {
		t.Errorf("%+v", c)
	}
	// The formation key too.
	l2 := formedCluster(t, 3, nil)
	var k corev1.Secret
	l2.mustGet("kdb-formation", &k)
	if err := l2.c.Delete(context.Background(), &k); err != nil {
		t.Fatal(err)
	}
	l2.reconcile()
	if !l2.absent("kdb-formation", &corev1.Secret{}) {
		t.Errorf("a new formation key was made")
	}
}

// ---- M4: a block whose cause is outside the resource is looked at again -------------------

func TestBlockedPassesRequeue(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kdb-client", Namespace: "db"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "x", Port: 1}}}}
	if err := l.c.Create(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	if res := l.reconcile(); res.RequeueAfter != RequeueBlocked {
		t.Errorf("an object that is not the operator's: requeue %v", res.RequeueAfter)
	}
	// The person removes it: the next pass heals without an edit of the resource.
	if err := l.c.Delete(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	if c := cond(l.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("%+v", c)
	}
	// A missing Secret of tls.mode secret.
	l2 := newLive(t, 3, 3, func(kc *v1.KingresCluster) { kc.Spec.TLS = v1.TLSSpec{Mode: "secret", SecretName: "mine"} })
	if res := l2.reconcile(); res.RequeueAfter != RequeueBlocked {
		t.Errorf("a missing TLS Secret: requeue %v", res.RequeueAfter)
	}
}

// ---- M5: a Secret the operator may not read is a Blocked reason, not a loop ------------

func TestForbiddenSecretIsBlockedAndNamesTheValue(t *testing.T) {
	l := newLive(t, 3, 3, func(kc *v1.KingresCluster) { kc.Spec.TLS = v1.TLSSpec{Mode: "secret", SecretName: "mine"} })
	l.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.Secret); ok && key.Name == "mine" {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "mine", errors.New("RBAC"))
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	res := l.reconcile()
	c := cond(l.get(), v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonSecretNotReadable || !strings.Contains(c.Message, "tlsSecretName") {
		t.Fatalf("%+v", c)
	}
	if res.RequeueAfter != RequeueBlocked {
		t.Errorf("requeue %v", res.RequeueAfter)
	}
}

// ---- M8: the template keeps the version the operator wrote ------------------------------

func TestStagedVersionKeepsTheVersionTheOperatorWrote(t *testing.T) {
	l := formedCluster(t, 3, nil)
	var sts appsv1.StatefulSet
	l.mustGet("kdb", &sts)
	if sts.Annotations[VersionAnnotation] != "0.3.0" {
		t.Fatalf("annotation %v", sts.Annotations)
	}
	// kingresd reports a string that is not an image tag; the spec asks for a new version.
	for id := range l.f.Catalog {
		l.f.Versions[id] = "v0.3.0+build5"
	}
	l.reconcile()
	kc := l.get()
	kc.Spec.Version = "0.3.1"
	if err := l.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	l.mustGet("kdb", &sts)
	if img := sts.Spec.Template.Spec.Containers[0].Image; !strings.Contains(img, ":0.3.0-pg18") {
		t.Errorf("the template uses %s: it is built from what kingresd reported, not from what the operator wrote", img)
	}
}

// ---- M7: the override says what it means, in the condition and in an event -----------------

func TestPdbOverrideSaysItClearly(t *testing.T) {
	l := formedCluster(t, 3, nil)
	rec := record.NewFakeRecorder(10)
	l.r.Recorder = rec
	l.f.AlertsCritical = 1
	l.reconcile()
	l.r.Now = func() time.Time { return fixedNow.Add(HoldBound + time.Hour) }
	l.reconcile()
	c := cond(l.get(), v1.ConditionPdbOverride)
	if c == nil || !strings.Contains(c.Message, "back at 1") || !strings.Contains(c.Message, "node drain") || !strings.Contains(c.Message, "below a majority") {
		t.Fatalf("%+v", c)
	}
	var seen string
	select {
	case seen = <-rec.Events:
	default:
	}
	if !strings.Contains(seen, "Warning PdbOverrideNeeded") {
		t.Errorf("event %q", seen)
	}
	// One event, not one per pass.
	l.reconcile()
	select {
	case e := <-rec.Events:
		t.Errorf("a second event: %s", e)
	default:
	}
}

// ---- L2: the session of the operator's account is kept, and renewed after a 401 ---------

func TestTokenIsKeptUntilTheServerSays401(t *testing.T) {
	l := formedCluster(t, 3, nil)
	logins := func() int { return l.f.Calls["login"] }
	n := logins()
	for i := 0; i < 5; i++ {
		l.reconcile()
	}
	if logins() != n {
		t.Errorf("%d logins in 5 passes: a session was made every pass", logins()-n)
	}
	// The server restarts and forgets the session.
	l.f.Roles[formation.OperatorUser] = false
	l.f.Roles[formation.OperatorUser] = true
	l.f.ForgetSessions = true
	l.reconcile()
	if logins() != n+1 {
		t.Errorf("logins %d, want one new after a 401", logins()-n)
	}
	if l.get().Status.Phase != v1.PhaseReady {
		t.Errorf("phase %s", l.get().Status.Phase)
	}
}

// A headless Service made before the annotation existed is given it on the next pass.
func TestHeadlessServiceWithoutTheAnnotationIsAnnotated(t *testing.T) {
	l := newLive(t, 3, 3, nil)
	l.reconcile()
	var hl corev1.Service
	l.mustGet(builder.HeadlessName, &hl)
	delete(hl.Annotations, ClusterAnnotation)
	hl.Annotations[HashAnnotation] = hashOf(hl.Spec) // what an operator without the annotation wrote
	if err := l.c.Update(context.Background(), &hl); err != nil {
		t.Fatal(err)
	}
	l.reconcile()
	l.mustGet(builder.HeadlessName, &hl)
	if hl.Annotations[ClusterAnnotation] != "kdb" {
		t.Errorf("annotations %v", hl.Annotations)
	}
}

// A resource whose ServiceAccount name is taken by an object that is not the operator's (a Helm release of
// the same name) makes no Secret in that namespace (review 3, L2).
func TestAForeignServiceAccountMeansNoSecretIsMade(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	if err := h.c.Create(context.Background(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "kdb", Namespace: "db"}}); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	c := cond(h.get(), v1.ConditionBlocked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonObjectNotManaged {
		t.Fatalf("blocked %+v", c)
	}
	var l corev1.SecretList
	if err := h.c.List(context.Background(), &l, client.InNamespace("db")); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 0 {
		t.Errorf("Secrets were made: %d", len(l.Items))
	}
}
