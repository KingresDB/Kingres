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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// The tests of the operator's part of the upgrade (design kubernetes-upgrade-image-run.md, section 6): the approval, the start, the release of the template, the one delete of the pod that
// the run awaits, the pause, the end, and the guards. The run is a fake: kingresd's own steps are tested in the control plane.

var (
	digest1 = "sha256:" + strings.Repeat("1", 64)
	waitAt  = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
)

func awaiting(i int, at time.Time) *upgrade.Awaiting {
	return &upgrade.Awaiting{Server: id(i), Since: at}
}

// upl is a formed cluster of three servers that runs 0.3.0, whose pods carry a UID and the revision rev-1, and a fake run that offers the upgrade.
type upl struct {
	*live
	d *upgrade.Fake
}

func newUpl(t *testing.T) *upl {
	t.Helper()
	l := formedCluster(t, 3, nil)
	d := &upgrade.Fake{CapabilityAnswer: upgrade.Capability{Offered: true}, ReleaseAnswer: upgrade.ReleaseState{Stored: true, Verified: true}, PreflightAnswer: upgrade.Preflight{Startable: true}}
	l.r.Upgrade = d
	l.r.Approver = func(*v1.KingresCluster) string { return "kubectl-edit (the field manager that wrote update.approve)" }
	u := &upl{l, d}
	for i := 0; i < 3; i++ {
		u.setPod(i, "uid-"+string(rune('a'+i)), "rev-1", true)
	}
	u.setRevision("rev-1")
	return u
}

func (u *upl) setPod(i int, uid, rev string, ready bool) {
	u.t.Helper()
	var p corev1.Pod
	name := "kdb-" + string(rune('0'+i))
	u.mustGet(name, &p)
	p.UID = types.UID(uid)
	p.Labels["controller-revision-hash"] = rev
	if err := u.c.Update(context.Background(), &p); err != nil {
		u.t.Fatal(err)
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: condStatus(ready)}}
	if err := u.c.Status().Update(context.Background(), &p); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upl) setRevision(rev string) {
	u.t.Helper()
	var s appsv1.StatefulSet
	u.mustGet("kdb", &s)
	s.Status.UpdateRevision = rev
	if err := u.c.Status().Update(context.Background(), &s); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upl) edit(mut func(*v1.KingresCluster)) {
	u.t.Helper()
	kc := u.get()
	mut(kc)
	if err := u.c.Update(context.Background(), kc); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upl) image() string {
	var s appsv1.StatefulSet
	u.mustGet("kdb", &s)
	return s.Spec.Template.Spec.Containers[0].Image
}

func (u *upl) hasPod(i int) bool {
	var p corev1.Pod
	return !apierrors.IsNotFound(u.c.Get(context.Background(), u.key2("kdb-"+string(rune('0'+i))), &p))
}

func approvalBy(manager string) []metav1.ManagedFieldsEntry {
	now := metav1.NewTime(waitAt)
	return []metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, APIVersion: "db.kingresdb.com/v1alpha1", Time: &now,
		FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:update":{"f:approve":{".":{},"f:revision":{}}}}}`)}}}
}

// stage asks for 0.3.1 with its digest and lets the operator stage it.
func (u *upl) stage() {
	u.t.Helper()
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Version, kc.Spec.Image.Digest = "0.3.1", digest1 })
	u.reconcile()
	u.reconcile()
	if got := u.get().Status.Update; got.Phase != UpdateStaged || got.Target != "0.3.1" || got.Revision != 1 {
		u.t.Fatalf("not staged: %+v", got)
	}
}

func (u *upl) approve() {
	u.t.Helper()
	u.edit(func(kc *v1.KingresCluster) {
		kc.ManagedFields = approvalBy("kubectl-edit")
		kc.Spec.Update.Approve = v1.ApproveSpec{Revision: 1, ImageDigest: digest1, BackupConfirmed: true, TypedVersion: "0.3.1"}
	})
}

// start stages, approves and lets the operator start the run.
func (u *upl) start() {
	u.t.Helper()
	u.stage()
	u.approve()
	u.reconcile()
	if got := u.get().Status.Update; got.Phase != UpdateStarting || got.RunID != 7 {
		u.t.Fatalf("not started: %+v %+v", got, cond(u.get(), v1.ConditionUpdateBlocked))
	}
}

// rolling goes on until the template is released and its revision is recorded; the run awaits server 1.
func (u *upl) rolling() {
	u.t.Helper()
	u.start()
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed", Awaiting: awaiting(1, waitAt)}
	u.d.Unlock()
	u.reconcile() // the phase becomes Rolling; the template still has the old image in this pass
	if got := u.get().Status.Update.Phase; got != UpdateRolling {
		u.t.Fatalf("phase %s", got)
	}
	u.setRevision("") // the StatefulSet controller has not seen the new template yet
	u.reconcile()     // the template takes the new image
	if !strings.Contains(u.image(), digest1) {
		u.t.Fatalf("the template was not released: %s", u.image())
	}
	if rr := u.get().Status.Update.ReleasedRevision; rr != "" {
		u.t.Fatalf("a revision was recorded before the StatefulSet controller saw the template: %q", rr)
	}
	// the pass that records the revision must not also delete the pod: another pod is not Ready for one pass
	u.setPod(0, "uid-a", "rev-1", false)
	u.setRevision("rev-2")
	u.reconcile()
	if rr := u.get().Status.Update.ReleasedRevision; rr != "rev-2" {
		u.t.Fatalf("released revision %q", rr)
	}
	if !u.hasPod(1) {
		u.t.Fatal("the pod was deleted while another pod was not Ready")
	}
	u.setPod(0, "uid-a", "rev-1", true)
}

// T35: nothing is started while an approval lacks something, and the condition says what.
func TestAnApprovalThatLacksSomethingStartsNothing(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*v1.ApproveSpec)
		want string
	}{
		{"no backup confirmation", func(a *v1.ApproveSpec) { a.BackupConfirmed = false }, "backup"},
		{"no typed version", func(a *v1.ApproveSpec) { a.TypedVersion = "" }, "typed"},
		{"another typed version", func(a *v1.ApproveSpec) { a.TypedVersion = "0.3.2" }, "typed"},
	}
	for _, c := range cases {
		u := newUpl(t)
		u.stage()
		u.approve()
		u.edit(func(kc *v1.KingresCluster) { c.mut(&kc.Spec.Update.Approve) })
		u.reconcile()
		u.reconcile()
		got := u.get()
		if len(u.d.Started) != 0 || got.Status.Update.Phase != UpdateStaged {
			t.Errorf("%s: started %d, phase %s", c.name, len(u.d.Started), got.Status.Update.Phase)
		}
		if bl := cond(got, v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, c.want) {
			t.Errorf("%s: %+v", c.name, bl)
		}
		if !strings.Contains(u.image(), "0.3.0") || strings.Contains(u.image(), digest1) {
			t.Errorf("%s: the template changed: %s", c.name, u.image())
		}
	}
}

// An approval of another revision is no approval: a person approves each staged revision.
func TestAnApprovalOfAnotherRevisionDoesNotStart(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.Approve.Revision = 5 })
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started")
	}
	if c := cond(u.get(), v1.ConditionUpdatePending); c == nil || !strings.Contains(c.Message, "approves it") {
		t.Errorf("%+v", c)
	}
}

// Nobody who approved, nothing started: the name comes from the field manager that wrote the approval, never the operator's own writes.
func TestTheApproverIsTheFieldManagerThatWroteTheApproval(t *testing.T) {
	kc := cluster("kdb", nil)
	if got := approver(kc, FieldManager); got != "" {
		t.Errorf("nobody wrote it: %q", got)
	}
	kc.ManagedFields = approvalBy(FieldManager)
	if got := approver(kc, FieldManager); got != "" {
		t.Errorf("the operator's own write counts: %q", got)
	}
	kc.ManagedFields = append(approvalBy("helm"), approvalBy("kubectl-edit")...)
	kc.ManagedFields[1].Time = &metav1.Time{Time: waitAt.Add(time.Hour)}
	if got := approver(kc, FieldManager); !strings.Contains(got, "kubectl-edit") || !strings.Contains(got, "2026-12-05T11:00:00Z") {
		t.Errorf("the latest writer: %q", got)
	}
	kc.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "x", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:servers":{}}}`)}}}
	if got := approver(kc, FieldManager); got != "" {
		t.Errorf("a manager that did not write the approval: %q", got)
	}
	kc.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "x", Subresource: "status", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:update":{"f:approve":{}}}}`)}}}
	if got := approver(kc, FieldManager); got != "" {
		t.Errorf("a write of the status: %q", got)
	}
}

func TestWithoutAnApproverNothingStarts(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.r.Approver = func(*v1.KingresCluster) string { return "" }
	u.reconcile()
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started without an approver")
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "user") {
		t.Errorf("%+v", bl)
	}
}

func TestTheDigestOfTheApprovalMustBeTheDigestOfTheImage(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.Approve.ImageDigest = "sha256:" + strings.Repeat("2", 64) })
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started")
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "DigestDiffers" {
		t.Errorf("%+v", bl)
	}
}

func TestTheStartCarriesTheConfirmationsAndTheApproverAndTouchesNoPod(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.edit(func(kc *v1.KingresCluster) {
		kc.ManagedFields = approvalBy("kubectl-edit")
		kc.Spec.Update.Approve = v1.ApproveSpec{Revision: 1, ImageDigest: digest1, BackupConfirmed: true, TypedVersion: "0.3.1", AcceptedOutages: []string{"2"}, AcceptVisibilityGap: true}
	})
	u.d.Lock()
	u.d.PreflightAnswer = upgrade.Preflight{Startable: true, GroupsWithoutStandby: []int64{2}, VisibilityDatabases: []string{"sales"}}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Started) != 1 {
		t.Fatalf("started %d: %+v", len(u.d.Started), cond(u.get(), v1.ConditionUpdateBlocked))
	}
	r := u.d.Started[0]
	if r.TargetVersion != "0.3.1" || r.ImageDigest != digest1 || !r.Confirmations.BackupConfirmed || !r.Confirmations.AcceptVisibilityGap || r.Confirmations.TypedVersion != "0.3.1" ||
		len(r.Confirmations.AcceptedOutages) != 1 || r.Confirmations.AcceptedOutages[0] != "2" || !strings.HasPrefix(r.ApprovedBy, "kubectl-edit") {
		t.Errorf("%+v", r)
	}
	got := u.get()
	if got.Status.Update.Phase != UpdateStarting || got.Status.Update.RunID != 7 || got.Status.Update.ImageDigest != digest1 {
		t.Errorf("%+v", got.Status.Update)
	}
	// nothing restarted and the template keeps the old image until the run awaits a server
	if strings.Contains(u.image(), digest1) || !strings.Contains(u.image(), "0.3.0") {
		t.Errorf("the template changed before the run awaited a server: %s", u.image())
	}
	for i := 0; i < 3; i++ {
		if !u.hasPod(i) {
			t.Errorf("pod %d was deleted", i)
		}
	}
	// the budget holds from the start
	if got := u.pdb(); got != 0 {
		t.Errorf("the budget is %d", got)
	}
	// a second pass does not start a second run
	u.reconcile()
	if len(u.d.Started) != 1 {
		t.Errorf("a second start: %d", len(u.d.Started))
	}
}

// What kingresd's preflight refuses, or the approval does not cover, is told and nothing starts.
func TestThePreflightOfKingresdDecidesWhetherTheRunStarts(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.d.Lock()
	u.d.PreflightAnswer = upgrade.Preflight{Checks: []upgrade.Check{{ID: "P4", Status: "blocked", Reason: "the lowest version is 0.1.0, the release upgrades from 0.2.0 at the earliest"}}}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started")
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "P4") || !strings.Contains(bl.Message, "0.2.0 at the earliest") {
		t.Errorf("%+v", bl)
	}
	// a group without a synchronous standby that the person did not accept
	u.d.Lock()
	u.d.PreflightAnswer = upgrade.Preflight{Startable: true, GroupsWithoutStandby: []int64{2}}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started with an outage that nobody accepted")
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "group(s) 2") {
		t.Errorf("%+v", bl)
	}
}

func TestEveryPodMustBeReadyBeforeTheRunStarts(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.setPod(2, "uid-c", "rev-1", false)
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started with a pod that is not Ready")
	}
	if c := cond(u.get(), v1.ConditionUpdatePending); c == nil || !strings.Contains(c.Message, "kdb-2") {
		t.Errorf("%+v", c)
	}
	u.setPod(2, "uid-c", "rev-1", true)
	u.reconcile()
	if len(u.d.Started) != 1 {
		t.Errorf("not started when every pod is Ready: %d", len(u.d.Started))
	}
}

func TestTheReleaseMustBeInTheStoreAndTheOperatorNeverAllowsAFetch(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.d.Lock()
	u.d.ReleaseAnswer = upgrade.ReleaseState{}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Started) != 0 || len(u.d.Fetched) != 0 {
		t.Fatalf("started %d fetched %v with a fetch that is not allowed", len(u.d.Started), u.d.Fetched)
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "ReleaseNotInStore" {
		t.Errorf("%+v", bl)
	}
	// the administrator allowed a fetch: the operator asks for it, and starts nothing before the release is there
	u.d.Lock()
	u.d.ReleaseAnswer = upgrade.ReleaseState{FetchEnabled: true}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Fetched) != 1 || u.d.Fetched[0] != "0.3.1" || len(u.d.Started) != 0 {
		t.Errorf("fetched %v started %d", u.d.Fetched, len(u.d.Started))
	}
	u.d.Lock()
	u.d.ReleaseAnswer = upgrade.ReleaseState{Stored: true, Verified: true, FetchEnabled: true}
	u.d.Unlock()
	u.reconcile()
	if len(u.d.Started) != 1 {
		t.Errorf("started %d", len(u.d.Started))
	}
}

func TestADriverThatDoesNotOfferTheUpgradeSaysWhy(t *testing.T) {
	for _, reason := range []string{upgrade.ReasonNoImageRun, upgrade.ReasonNotAllImage} {
		u := newUpl(t)
		u.d.Lock()
		u.d.CapabilityAnswer = upgrade.Capability{Reason: reason, Message: "the reason in words (docs/guide/kubernetes.md)"}
		u.d.Unlock()
		u.stage()
		u.approve()
		u.reconcile()
		if len(u.d.Started) != 0 {
			t.Fatal("started")
		}
		if c := cond(u.get(), v1.ConditionUpgradeUnsupported); c == nil || c.Reason != reason || !strings.Contains(c.Message, "in words") {
			t.Errorf("%s: %+v", reason, c)
		}
	}
}

func TestARefusalOfTheStartGoesBackToStagedAndTellsWhy(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.d.Lock()
	u.d.StartError = &kingres.APIError{Op: "startUpgrade", Status: 409, Code: "upgrade_blocked", Detail: "The preflight blocks the upgrade: P6: a critical alert is open"}
	u.d.Unlock()
	u.reconcile()
	got := u.get()
	if got.Status.Update.Phase != UpdateStaged || got.Status.Update.RunID != 0 {
		t.Errorf("%+v", got.Status.Update)
	}
	if bl := cond(got, v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "StartRefused" || !strings.Contains(bl.Message, "P6") {
		t.Errorf("%+v", bl)
	}
	// nothing is held while it is only staged
	if got.Status.Phase == v1.PhaseUpdating {
		t.Error("the cluster is Updating")
	}
}

// A start whose answer was lost: the next pass finds the run that kingresd has and follows it, and starts no other.
func TestALostStartIsFoundAgainAndNotRepeated(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.d.Lock()
	u.d.StartError = context.DeadlineExceeded
	u.d.CurrentRunning, u.d.CurrentTarget = 11, "0.3.1"
	u.d.Unlock()
	u.reconcile()
	if got := u.get().Status.Update; got.Phase != UpdateStarting || got.RunID != 0 {
		t.Fatalf("%+v", got)
	}
	u.d.Lock()
	u.d.StartError = nil
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "none"}
	u.d.Unlock()
	u.reconcile()
	if got := u.get().Status.Update; got.RunID != 11 {
		t.Errorf("the run was not found: %+v", got)
	}
	if len(u.d.Started) != 0 {
		t.Errorf("a second run was started: %+v", u.d.Started)
	}
	// a run of another target is not adopted
	u2 := newUpl(t)
	u2.stage()
	u2.approve()
	u2.d.Lock()
	u2.d.StartError = context.DeadlineExceeded
	u2.d.CurrentRunning, u2.d.CurrentTarget = 12, "0.9.9"
	u2.d.Unlock()
	u2.reconcile()
	u2.reconcile()
	if got := u2.get(); got.Status.Update.RunID != 0 || cond(got, v1.ConditionUpdateBlocked) == nil {
		t.Errorf("%+v %+v", got.Status.Update, cond(got, v1.ConditionUpdateBlocked))
	}
	// no run at all: the start begins again from the approval
	u3 := newUpl(t)
	u3.stage()
	u3.approve()
	u3.d.Lock()
	u3.d.StartError = context.DeadlineExceeded
	u3.d.Unlock()
	u3.reconcile()
	u3.d.Lock()
	u3.d.StartError = nil
	u3.d.Unlock()
	u3.reconcile()
	u3.reconcile()
	if got := u3.get().Status.Update; got.RunID != 7 || len(u3.d.Started) != 1 {
		t.Errorf("%+v started %d", got, len(u3.d.Started))
	}
}

// The template takes the new image only when the run has awaited a server, and a revision is recorded only after the StatefulSet controller saw it.
func TestTheTemplateIsReleasedOnlyWhenTheRunAwaitsAServer(t *testing.T) {
	u := newUpl(t)
	u.start()
	// the run goes on but awaits nothing yet (the steps before the first await): the template keeps the old image
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "none"}
	u.d.Unlock()
	for i := 0; i < 3; i++ {
		u.reconcile()
	}
	if strings.Contains(u.image(), digest1) || u.get().Status.Update.Phase != UpdateStarting {
		t.Fatalf("released early: %s %s", u.image(), u.get().Status.Update.Phase)
	}
	for i := 0; i < 3; i++ {
		if !u.hasPod(i) {
			t.Fatalf("pod %d was deleted before the run awaited a server", i)
		}
	}
	// now the run awaits a server: the template takes the new image
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed", Awaiting: awaiting(0, waitAt)}
	u.d.Unlock()
	for i := 0; i < 3; i++ {
		u.reconcile()
	}
	if !strings.Contains(u.image(), "0.3.1") || !strings.Contains(u.image(), digest1) {
		t.Errorf("the template: %s", u.image())
	}
}

// The delete: exactly the pod that the run awaits, once.
func TestTheOperatorDeletesOnlyThePodThatTheRunAwaitsAndOnlyOnce(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	u.reconcile()
	if u.hasPod(1) {
		t.Fatal("the pod that the run awaits was not deleted")
	}
	if !u.hasPod(0) || !u.hasPod(2) {
		t.Fatal("another pod was deleted")
	}
	// the pass again, with the run still awaiting the same server: the pod does not exist, nothing else is deleted
	u.reconcile()
	u.reconcile()
	if !u.hasPod(0) || !u.hasPod(2) {
		t.Fatal("another pod was deleted after the first")
	}
	// the StatefulSet controller makes the new pod: new UID, the released revision. The run still awaits it (kingresd has not seen the new version yet): it is not deleted again.
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kdb-1", Namespace: "db", UID: "uid-new", Labels: map[string]string{"controller-revision-hash": "rev-2"}}}
	for k, v := range builder.SelectorLabels("kdb") {
		p.Labels[k] = v
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	if err := u.c.Create(context.Background(), &p); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		u.reconcile()
	}
	if !u.hasPod(1) {
		t.Fatal("a pod that already runs the new revision was deleted again")
	}
	if c := cond(u.get(), v1.ConditionProgressing); c == nil || !strings.Contains(c.Message, "runs the new image") {
		t.Errorf("%+v", c)
	}
	// the run moves to the next server (kdb-2) after the first came back
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed", Awaiting: awaiting(2, waitAt.Add(time.Minute))}
	u.d.Unlock()
	u.setPod(1, "uid-new", "rev-2", true)
	u.reconcile()
	if u.hasPod(2) {
		t.Error("the next awaited pod was not deleted")
	}
	if !u.hasPod(0) || !u.hasPod(1) {
		t.Error("another pod was deleted")
	}
	if got := u.get().Status.Update.AwaitingServer; got != id(2) {
		t.Errorf("awaitingServer %q", got)
	}
}

// Every guard on its own keeps the pod.
func TestNoPodIsDeletedWhenAGuardRefuses(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*upl)
	}{
		{"the run is paused", func(u *upl) {
			u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhasePaused, State: "mixed", Awaiting: awaiting(1, waitAt)}
		}},
		{"the run is cancelled", func(u *upl) {
			u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseCancelled, State: "mixed", Awaiting: awaiting(1, waitAt)}
		}},
		{"the run is failed", func(u *upl) {
			u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseFailed, State: "mixed", Awaiting: awaiting(1, waitAt)}
		}},
		{"the run awaits nothing", func(u *upl) { u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed"} }},
		{"another pod is not Ready", func(u *upl) { u.setPod(2, "uid-c", "rev-1", false) }},
		{"the template changed after the release", func(u *upl) { u.setRevision("rev-3") }},
		{"the pod already runs the new revision", func(u *upl) { u.setPod(1, "uid-b", "rev-2", true) }},
		{"the awaited server is not a pod of the cluster", func(u *upl) {
			u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed", Awaiting: &upgrade.Awaiting{Server: "nodots", Since: waitAt}}
		}},
	}
	for _, c := range cases {
		u := newUpl(t)
		u.rolling()
		u.d.Lock()
		c.mut(u)
		u.d.Unlock()
		u.reconcile()
		for i := 0; i < 3; i++ {
			if !u.hasPod(i) {
				t.Errorf("%s: pod %d was deleted", c.name, i)
			}
		}
	}
}

// A pod that is already terminating is never deleted again, and a delete is never forced (the pod is deleted with its own grace period).
func TestATerminatingPodIsLeftAlone(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	var p corev1.Pod
	u.mustGet("kdb-1", &p)
	now := metav1.Now()
	p.DeletionTimestamp = &now
	p.Finalizers = []string{"test/keep"}
	if err := u.c.Update(context.Background(), &p); err != nil {
		t.Skip("the fake client does not take a deletion timestamp on update: " + err.Error())
	}
	u.reconcile()
	var q corev1.Pod
	if err := u.c.Get(context.Background(), u.key2("kdb-1"), &q); err != nil {
		t.Fatalf("the terminating pod is gone: %v", err)
	}
}

// A pause of the run holds the update: the template keeps the new image (it goes back for nobody), nothing is deleted, nothing is resumed, and the operator says what it waits for.
func TestAPausedRunHoldsTheUpdateAndTheTemplateStaysReleased(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	u.reconcile() // the pod of server 1 is deleted
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhasePaused, State: "mixed", Detail: "server kdb-1 did not run the new image within 30m0s"}
	u.d.Unlock()
	u.reconcile()
	got := u.get()
	if got.Status.Update.Phase != UpdatePaused || got.Status.Update.AwaitingServer != "" {
		t.Errorf("%+v", got.Status.Update)
	}
	if bl := cond(got, v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "RunPaused" || !strings.Contains(bl.Message, "30m0s") || !strings.Contains(bl.Message, "never does") {
		t.Errorf("%+v", bl)
	}
	if !strings.Contains(u.image(), digest1) {
		t.Errorf("the template went back: %s", u.image())
	}
	if got.Status.Phase != v1.PhaseUpdating {
		t.Errorf("the phase is %s: the update still holds the cluster", got.Status.Phase)
	}
	// the pause holds every other change that touches pods: the scale is not done
	u.reconcile()
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Servers = 4 })
	u.reconcile()
	if u.replicas() != 3 {
		t.Errorf("the replicas were changed to %d during an update", u.replicas())
	}
	if !strings.Contains(u.image(), digest1) {
		t.Errorf("the template went back to the old image while the run was paused: %s", u.image())
	}
	// the person resumed the run in the console: the operator goes on, and a pod that was replaced is not touched again
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseRunning, State: "mixed", Awaiting: awaiting(1, waitAt.Add(time.Hour))}
	u.d.Unlock()
	u.reconcile()
	if got := u.get().Status.Update; got.Phase != UpdateRolling || got.AwaitingServer != id(1) {
		t.Errorf("%+v", got)
	}
	if cond(u.get(), v1.ConditionUpdateBlocked) != nil {
		t.Error("the condition stays after the resume")
	}
}

func TestAnEndedRunIsClearedAndTheRevisionIsKept(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	// every server runs the target and the run is done
	for i := 0; i < 3; i++ {
		u.f.Versions[id(i)] = "0.3.1"
	}
	u.d.Lock()
	u.d.RunAnswer = upgrade.Run{Phase: upgrade.PhaseDone, State: "none"}
	u.d.Unlock()
	u.reconcile()
	u.reconcile()
	got := u.get()
	if got.Status.Update.Target != "" || got.Status.Update.Phase != "" || got.Status.Update.RunID != 0 || got.Status.Update.ReleasedRevision != "" {
		t.Errorf("not cleared: %+v", got.Status.Update)
	}
	if got.Status.Update.Revision != 1 {
		t.Errorf("the revision was not kept: %d", got.Status.Update.Revision)
	}
	for _, c := range []string{v1.ConditionUpdatePending, v1.ConditionUpdateBlocked, v1.ConditionUpgradeUnsupported} {
		if cond(got, c) != nil {
			t.Errorf("%s stays", c)
		}
	}
	// the next version is a new revision, so the old approval (revision 1) does not match it
	u.edit(func(kc *v1.KingresCluster) {
		kc.Spec.Version, kc.Spec.Image.Digest = "0.3.2", "sha256:"+strings.Repeat("3", 64)
	})
	u.reconcile()
	u.reconcile()
	got = u.get()
	if got.Status.Update.Revision != 2 || got.Status.Update.Phase != UpdateStaged {
		t.Fatalf("%+v", got.Status.Update)
	}
	started := len(u.d.Started)
	u.reconcile()
	if len(u.d.Started) != started {
		t.Error("the old approval started the next version")
	}
}

// While a run goes on, a change of the version in the resource does not change what is rolled out.
func TestAChangeOfTheVersionDuringTheRunIsHeld(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	u.edit(func(kc *v1.KingresCluster) {
		kc.Spec.Version, kc.Spec.Image.Digest = "0.3.5", "sha256:"+strings.Repeat("5", 64)
	})
	for i := 0; i < 3; i++ {
		u.reconcile()
	}
	if !strings.Contains(u.image(), "0.3.1") || !strings.Contains(u.image(), digest1) || strings.Contains(u.image(), "0.3.5") {
		t.Errorf("the template follows the resource: %s", u.image())
	}
	got := u.get()
	if got.Status.Update.Target != "0.3.1" || got.Status.Update.Revision != 1 {
		t.Errorf("%+v", got.Status.Update)
	}
	if c := cond(got, v1.ConditionUpdatePending); c == nil || !strings.Contains(c.Message, "0.3.5") {
		t.Errorf("%+v", c)
	}
}

// A restart of the operator at any point: the state is in the resource, the StatefulSet and the pods, so a new reconciler goes on and cannot delete a pod twice.
func TestARestartOfTheOperatorCannotDeleteAPodTwice(t *testing.T) {
	u := newUpl(t)
	u.rolling()
	restart := func() {
		u.h2().Upgrade = u.d
	}
	_ = restart
	for i := 0; i < 4; i++ {
		u.restartOperator()
		u.reconcile()
	}
	if u.hasPod(1) {
		t.Fatal("the awaited pod was not deleted")
	}
	if !u.hasPod(0) || !u.hasPod(2) {
		t.Fatal("another pod was deleted after a restart")
	}
	// the new pod came and the old reading of the run is stale: the guard still keeps it
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kdb-1", Namespace: "db", UID: "uid-new", Labels: map[string]string{"controller-revision-hash": "rev-2"}}}
	for k, v := range builder.SelectorLabels("kdb") {
		p.Labels[k] = v
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := u.c.Create(context.Background(), &p); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		u.restartOperator()
		u.reconcile()
	}
	if !u.hasPod(1) {
		t.Fatal("the replaced pod was deleted after a restart")
	}
}

// h2 is the reconciler of the harness; restartOperator replaces it by a new one over the same objects, as a restart of the process does.
func (u *upl) h2() *Reconciler { return u.r }

func (u *upl) restartOperator() {
	u.t.Helper()
	old := u.r
	u.r = &Reconciler{Client: old.Client, Scheme: old.Scheme, Upgrade: old.Upgrade, Now: old.Now, Connect: old.Connect, Approver: old.Approver}
}

// An approval without a digest is refused by the validation of the resource itself (a tag alone is refused, A3): the whole resource is Blocked and nothing is started.
func TestAnApprovalWithoutADigestBlocksTheResource(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.Approve.ImageDigest = "" })
	u.reconcile()
	got := u.get()
	if c := cond(got, v1.ConditionBlocked); c == nil || c.Status != "True" || !strings.Contains(c.Message, "imageDigest") {
		t.Errorf("%+v", c)
	}
	if len(u.d.Started) != 0 {
		t.Error("started")
	}
}

// With cdc.enabled the approval of a pending staged revision must name the runner image (review M5): that is a blocked update, not an invalid resource.
func TestAnApprovalWithoutTheRunnerDigestBlocksOnlyThatUpdate(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	u.edit(func(kc *v1.KingresCluster) {
		kc.Spec.Cdc.Enabled = true
		kc.Spec.Cdc.Runner.Digest = "sha256:" + strings.Repeat("5", 64)
		kc.Spec.Update.Approve.RunnerImageDigest = ""
	})
	u.reconcile()
	if len(u.d.Started) != 0 {
		t.Fatal("started without the runner digest")
	}
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "RunnerDigestMissing" {
		t.Errorf("%+v", bl)
	}
}

// A refused disable keeps the old runner; an update would pair it with the new server, so the update is blocked (review R2-3).
func TestAnUpdateIsBlockedWhileADisableIsRefused(t *testing.T) {
	u := newUpl(t)
	u.stage()
	u.approve()
	kc := u.get()
	kc.Status.Conditions = append(kc.Status.Conditions, metav1.Condition{Type: v1.ConditionCdcDisableRefused, Status: metav1.ConditionTrue, Reason: "MirrorsActive"})
	kc.Status.Cdc.Mirrors.Active = 2
	if _, err := u.r.updateStaged(context.Background(), kc, u.d, &observation{}); err != nil {
		t.Fatal(err)
	}
	if len(u.d.Started) != 0 {
		t.Fatal("started with a refused disable")
	}
	if bl := cond(kc, v1.ConditionUpdateBlocked); bl == nil || bl.Reason != "CdcDisableRefused" {
		t.Errorf("%+v", bl)
	}
}
