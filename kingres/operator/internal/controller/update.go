// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// The operator's part of the upgrade of a cluster (design kubernetes-upgrade-image-run.md, section 6). kingresd owns the run: the order of the servers, the preflight, the pause and the
// resume, the migration, the extensions and the final check. This file is the hands: it starts the run after a person approved the staged revision, lets the StatefulSet template take the new image
// once the run has set the cluster mixed, and deletes the one pod that the run says it waits for, under the guard of upgrade.MayDeletePod. It never chooses an order, never pauses, resumes or
// cancels the run, and never supplies a confirmation.

// The phases of an update after Staged (the status of the resource; UpdateStaged is in observe.go).
const (
	// UpdateStarting: the start was sent (or is being sent); the run has not yet awaited a server.
	UpdateStarting = "Starting"
	// UpdateRolling: the template carries the new image and the loop of the delete runs.
	UpdateRolling = "Rolling"
	// UpdatePaused: the run is paused, failed or cancelled; the operator waits for a person.
	UpdatePaused = "Paused"
)

// FieldManager is the name under which the operator writes to the resource; the approval is the write of another manager.
const FieldManager = "kingres-operator"

// updateReleased says that the StatefulSet template takes the new image: the loop runs, or has run. It is sticky once a revision was recorded, so a pause never makes the template go back.
func updateReleased(kc *v1.KingresCluster) bool {
	u := kc.Status.Update
	return u.Phase == UpdateRolling || u.ReleasedRevision != ""
}

// updateTemplateSource is the resource that the StatefulSet template is made from while an update runs: the version and the digest that the person approved, whatever the resource says
// meanwhile.
func updateTemplateSource(kc *v1.KingresCluster) *v1.KingresCluster {
	src := kc.DeepCopy()
	u := kc.Status.Update
	if u.Target != "" {
		src.Spec.Version = u.Target
	}
	if u.ImageDigest != "" {
		src.Spec.Image.Digest = u.ImageDigest
	}
	if u.RunnerImageDigest != "" {
		src.Spec.Cdc.Runner.Digest = u.RunnerImageDigest
	}
	return src
}

// driverFor is the driver of this pass: the one the reconciler was given (a test, or a build that does not upgrade), or the REST driver of the leader's server.
func (r *Reconciler) driverFor(cl Cluster, o *observation) upgrade.Driver {
	if r.Upgrade != nil {
		return r.Upgrade
	}
	if u, ok := cl.(interface{ UpgradeAPI() upgrade.API }); ok {
		if api := u.UpgradeAPI(); api != nil && o != nil && o.bearer != "" {
			return upgrade.REST{API: api, ID: o.leader, Bearer: o.bearer}
		}
	}
	return upgrade.Unsupported{}
}

// update is the part of a pass that carries an update beyond Staged (design 6.2). It returns the delay after which the next pass should come, 0 for the usual.
func (r *Reconciler) update(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation) (time.Duration, error) {
	u := &kc.Status.Update
	if u.Target == "" || u.Phase == "" {
		return 0, nil
	}
	d := r.driverFor(cl, o)
	if u.Phase == UpdateStaged {
		return r.updateStaged(ctx, kc, d, o)
	}
	return r.updateRun(ctx, kc, d, o)
}

// updateWait records why the update does not go on, as the condition UpdatePending, and asks for a pass soon.
func (r *Reconciler) updateWait(kc *v1.KingresCluster, msg string) time.Duration {
	r.setCondition(kc, v1.ConditionUpdatePending, metav1.ConditionTrue, "Waiting", msg)
	return RequeueWaiting
}

// updateBlocked records what refuses the update: the reasons of kingresd's preflight or of the approval. They are for a person; the operator asks again at every pass.
func (r *Reconciler) updateBlocked(kc *v1.KingresCluster, reason, msg string) time.Duration {
	if len(msg) > 900 {
		msg = strings.ToValidUTF8(msg[:900], "") + " ..."
	}
	r.setCondition(kc, v1.ConditionUpdateBlocked, metav1.ConditionTrue, reason, msg)
	return RequeueWaiting
}

func (r *Reconciler) updateStaged(ctx context.Context, kc *v1.KingresCluster, d upgrade.Driver, o *observation) (time.Duration, error) {
	st, u := &kc.Status, &kc.Status.Update
	capab, err := d.Capability(ctx)
	if err != nil {
		return r.updateWait(kc, "kingresd cannot be asked whether it offers the upgrade of a container cluster: "+err.Error()), nil
	}
	if !capab.Offered {
		// the decided fallback (R-P21-4, design 15.3): say plainly that the operator does not upgrade this cluster
		msg := capab.Message
		if msg == "" {
			msg = "the operator does not upgrade this cluster: use the manual procedure of the guide (docs/guide/kubernetes.md)"
		}
		r.setCondition(kc, v1.ConditionUpgradeUnsupported, metav1.ConditionTrue, capab.Reason, msg)
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdateBlocked)
		return 0, nil
	}
	meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpgradeUnsupported)

	a := kc.Spec.Update.Approve
	if a.Revision != u.Revision {
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdateBlocked)
		r.setCondition(kc, v1.ConditionUpdatePending, metav1.ConditionTrue, "Staged",
			fmt.Sprintf("version %s is staged as revision %d; nothing restarts until a person approves it: set spec.update.approve.revision to %d with the confirmations and the digest of the image", u.Target, u.Revision, u.Revision))
		return 0, nil
	}
	if a.ImageDigest != "" && kc.Spec.Image.Digest != a.ImageDigest {
		return r.updateBlocked(kc, "DigestDiffers", "spec.image.digest and spec.update.approve.imageDigest are not the same: the pods get the image of spec.image.digest, so the approval must name that one"), nil
	}
	// While a disable is refused (mirrors are active and the resource says cdc off) the sidecar stays as it is, and an update would put the new server beside the old runner (review R2-3).
	if meta.IsStatusConditionTrue(st.Conditions, v1.ConditionCdcDisableRefused) {
		return r.updateBlocked(kc, "CdcDisableRefused", fmt.Sprintf("the update is not started: cdc.enabled is false in the resource but %d mirrors are active, so the runner sidecar stays in the template and would not follow the new server version; stop or finish the mirrors, or set cdc.enabled back to true with the runner image digest of the target version", st.Cdc.Mirrors.Active)), nil
	}
	// Only the approval of a pending staged revision needs it (review M5): an old, finished approval stays in the resource without blocking anything else.
	if kc.Spec.Cdc.Enabled && a.RunnerImageDigest == "" {
		return r.updateBlocked(kc, "RunnerDigestMissing", "update.approve.runnerImageDigest is required with cdc.enabled: the pod gets the server image and the runner image of the target version at the same moment, and a tag alone is refused"), nil
	}
	if kc.Spec.Cdc.Enabled && kc.Spec.Cdc.Runner.Digest != "" && a.RunnerImageDigest != kc.Spec.Cdc.Runner.Digest {
		return r.updateBlocked(kc, "RunnerDigestDiffers", "spec.cdc.runner.digest and spec.update.approve.runnerImageDigest are not the same: the pods get the runner image of spec.cdc.runner.digest, so the approval must name that one (and it must name the runner of the target version)"), nil
	}
	req := upgrade.Request{TargetVersion: u.Target, ImageDigest: a.ImageDigest, Revision: u.Revision, ApprovedBy: r.approverOf(kc),
		Confirmations: upgrade.Confirmations{BackupConfirmed: a.BackupConfirmed, AcceptedOutages: a.AcceptedOutages, AcceptVisibilityGap: a.AcceptVisibilityGap, TypedVersion: a.TypedVersion}}
	if miss := upgrade.MissingConfirmations(req); len(miss) > 0 {
		return r.updateBlocked(kc, "ApprovalIncomplete", "the approval lacks: "+strings.Join(miss, "; ")+". The operator never supplies a confirmation and starts nothing until every one is there"), nil
	}
	if _, err := req.Confirmations.OutageGroups(); err != nil {
		return r.updateBlocked(kc, "ApprovalInvalid", err.Error()), nil
	}

	rel, err := d.Release(ctx, u.Target)
	if err != nil {
		return r.updateWait(kc, "kingresd cannot be asked for the release: "+err.Error()), nil
	}
	if !rel.Stored || !rel.Verified {
		if !rel.FetchEnabled {
			return r.updateBlocked(kc, "ReleaseNotInStore", fmt.Sprintf("the release %s is not in the store of the cluster and the cluster may not fetch it: fetch it in the console, or upload its signed files (the operator never changes that setting)", u.Target)), nil
		}
		if err := d.Fetch(ctx, u.Target); err != nil && !apiRefusal(err) {
			return r.updateWait(kc, "the fetch of the release failed: "+err.Error()), nil
		}
		return r.updateWait(kc, fmt.Sprintf("the release %s is being fetched into the store of the cluster", u.Target)), nil
	}

	pf, err := d.Preflight(ctx, u.Target)
	if err != nil {
		if apiRefusal(err) {
			return r.updateBlocked(kc, "PreflightRefused", apiDetail(err)), nil
		}
		return r.updateWait(kc, "the preflight cannot be read: "+err.Error()), nil
	}
	if bl := append(pf.Blocked(), pf.Needs(req.Confirmations)...); len(bl) > 0 {
		return r.updateBlocked(kc, "PreflightBlocked", "kingresd's preflight refuses the upgrade: "+strings.Join(bl, "; ")), nil
	}
	if bad := notReady(o); len(bad) > 0 {
		return r.updateWait(kc, "every pod must be Ready before the run starts; not Ready: "+strings.Join(bad, ", ")), nil
	}

	// update.imageCheck: Pod: every node that hosts a server must be able to run the image, before anything is started (design section 14)
	if ok, delay, err := r.imageCheck(ctx, kc); err != nil || !ok {
		return delay, err
	}

	// start: the phase and the digest first (the budget and the hold of every other change follow from the phase), then the start; a run whose id is lost is found again by CurrentRun
	u.Phase, u.ImageDigest, u.RunID, u.ReleasedRevision, u.AwaitingServer = UpdateStarting, a.ImageDigest, 0, "", ""
	u.RunnerImageDigest = ""
	if kc.Spec.Cdc.Enabled {
		u.RunnerImageDigest = a.RunnerImageDigest
	}
	id, err := d.Start(ctx, req)
	switch {
	case err == nil:
		u.RunID = id
		r.event(kc, corev1.EventTypeNormal, "UpgradeStarted", fmt.Sprintf("the run %d to %s was started; approved by %s", id, u.Target, req.ApprovedBy))
	case apiRefusal(err):
		u.Phase, u.ImageDigest, u.RunnerImageDigest = UpdateStaged, "", ""
		return r.updateBlocked(kc, "StartRefused", "kingresd refused the start: "+apiDetail(err)), nil
	default:
		// the start may have reached kingresd: the next pass finds the run (CurrentRun) and does not start another
		return r.updateWait(kc, "the start could not be confirmed: "+err.Error()), nil
	}
	meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdateBlocked)
	r.setCondition(kc, v1.ConditionUpdatePending, metav1.ConditionTrue, "Started", fmt.Sprintf("the run %d to %s was started; the operator replaces the pod that the run awaits", u.RunID, u.Target))
	return 2 * time.Second, nil
}

func (r *Reconciler) updateRun(ctx context.Context, kc *v1.KingresCluster, d upgrade.Driver, o *observation) (time.Duration, error) {
	st, u := &kc.Status, &kc.Status.Update
	if u.RunID == 0 {
		id, target, err := d.CurrentRun(ctx)
		if err != nil {
			return r.updateWait(kc, "the run cannot be found: "+err.Error()), nil
		}
		switch {
		case id == 0:
			// the start never reached kingresd: begin again from the approval
			u.Phase, u.ImageDigest, u.RunnerImageDigest = UpdateStaged, "", ""
			return RequeueWaiting, nil
		case target != u.Target:
			return r.updateBlocked(kc, "OtherRun", fmt.Sprintf("an upgrade run to %s is unfinished on the cluster, not the run to %s that was approved: finish or cancel it in the console", target, u.Target)), nil
		}
		u.RunID = id
	}
	run, err := d.Run(ctx, u.RunID)
	if err != nil {
		return r.updateWait(kc, "the run cannot be read: "+err.Error()), nil
	}
	switch run.Phase {
	case upgrade.PhaseDone:
		if run.State == "none" && st.Version == u.Target {
			r.event(kc, corev1.EventTypeNormal, "UpgradeDone", fmt.Sprintf("the cluster runs %s on every server", u.Target))
			st.Update = v1.UpdateStatus{Revision: u.Revision}
			for _, t := range []string{v1.ConditionUpdatePending, v1.ConditionUpdateBlocked, v1.ConditionUpgradeUnsupported} {
				meta.RemoveStatusCondition(&st.Conditions, t)
			}
			return 0, nil
		}
		return r.updateWait(kc, fmt.Sprintf("the run %d is done; waiting until every server reports %s", u.RunID, u.Target)), nil
	case upgrade.PhasePaused, upgrade.PhaseFailed, upgrade.PhaseCancelled:
		u.Phase, u.AwaitingServer = UpdatePaused, ""
		msg := fmt.Sprintf("the run %d is %s and the cluster stays mixed: look at the Upgrade page of the console; only a person resumes, cancels or finishes it (the operator never does)", u.RunID, run.Phase)
		if run.Detail != "" {
			msg += ". " + run.Detail
		}
		reason := "RunPaused"
		if run.Phase != upgrade.PhasePaused {
			reason = "RunStopped"
		}
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdatePending)
		r.updateBlocked(kc, reason, msg)
		r.progress(ctx, kc, "UpdateHeld", "the update is held: "+reason)
		return RequeueBlocked, nil
	}
	// the run goes on
	meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdateBlocked)
	if u.Phase == UpdatePaused {
		u.Phase = UpdateRolling
		if u.ReleasedRevision == "" {
			u.Phase = UpdateStarting
		}
	}
	if run.Awaiting == nil {
		u.AwaitingServer = ""
		r.progress(ctx, kc, "UpdateRunning", fmt.Sprintf("the run %d to %s goes on; it awaits no server now", u.RunID, u.Target))
		return 5 * time.Second, nil
	}
	u.AwaitingServer = run.Awaiting.Server
	if u.Phase != UpdateRolling {
		// the run has set the state mixed and switched the routing settings off: the template may take the new image now (the next pass applies it)
		u.Phase = UpdateRolling
		r.event(kc, corev1.EventTypeNormal, "TemplateReleased", fmt.Sprintf("the run %d awaits %s: the template takes the image of %s", u.RunID, run.Awaiting.Server, u.Target))
		return 2 * time.Second, nil
	}
	return r.updateLoop(ctx, kc, d, o, run)
}

// updateLoop is the loop of the design 6.3: read the template back, then delete the one pod that the run awaits, if every guard holds.
func (r *Reconciler) updateLoop(ctx context.Context, kc *v1.KingresCluster, d upgrade.Driver, o *observation, run upgrade.Run) (time.Duration, error) {
	u := &kc.Status.Update
	var sts appsv1.StatefulSet
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &sts); err != nil {
		return 0, err
	}
	src := updateTemplateSource(kc)
	images := []string{builder.Image(src)}
	if src.Spec.Cdc.Enabled {
		images = append(images, builder.CdcRunnerImage(src))
	}
	if !templateHasImages(&sts, images...) || sts.Status.ObservedGeneration < sts.Generation || sts.Status.UpdateRevision == "" {
		r.progress(ctx, kc, "UpdateRolling", "the template of the StatefulSet is being changed to the new image")
		return 2 * time.Second, nil
	}
	switch {
	case u.ReleasedRevision == "":
		u.ReleasedRevision = sts.Status.UpdateRevision
	case u.ReleasedRevision != sts.Status.UpdateRevision:
		return r.updateBlocked(kc, "TemplateChanged", fmt.Sprintf("the template of the StatefulSet changed after the operator released it (revision %s, not %s): nothing is deleted until it is the released one again", sts.Status.UpdateRevision, u.ReleasedRevision)), nil
	}
	name, ok := upgrade.PodOfServer(run.Awaiting.Server)
	if !ok {
		return r.updateBlocked(kc, "ServerUnknown", "the run awaits "+run.Awaiting.Server+", which is not the id of a pod of this cluster"), nil
	}
	var pod corev1.Pod
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &pod); err != nil {
		if apierrors.IsNotFound(err) {
			r.progress(ctx, kc, "UpdateRolling", fmt.Sprintf("the run awaits %s, whose pod does not exist yet: the StatefulSet creates it", run.Awaiting.Server))
			return 5 * time.Second, nil
		}
		return 0, err
	}
	if pod.Labels["controller-revision-hash"] == u.ReleasedRevision {
		r.progress(ctx, kc, "UpdateRolling", fmt.Sprintf("pod %s runs the new image: waiting for it to be Ready and for the run to go on", name))
		return 5 * time.Second, nil
	}
	seen := upgrade.Seen{Server: run.Awaiting.Server, Since: run.Awaiting.Since, PodUID: string(pod.UID)}

	// Read everything again, as late as possible: the run, the pod, the StatefulSet. A stale read or a lag of the cache cannot pass the guard.
	run2, err := d.Run(ctx, u.RunID)
	if err != nil {
		return r.updateWait(kc, "the run cannot be read again before the delete: "+err.Error()), nil
	}
	var pod2 corev1.Pod
	var sts2 appsv1.StatefulSet
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &pod2); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &sts2); err != nil {
		return 0, err
	}
	dec := upgrade.Decision{Run: run2, Seen: seen, Released: u.ReleasedRevision, UpdateRevision: sts2.Status.UpdateRevision, OthersReady: othersReady(o, name),
		Pod: upgrade.PodRef{Name: pod2.Name, UID: string(pod2.UID), RevisionHash: pod2.Labels["controller-revision-hash"], Terminating: !pod2.DeletionTimestamp.IsZero()}}
	if ok, why := upgrade.MayDeletePod(dec); !ok {
		r.progress(ctx, kc, "UpdateRolling", fmt.Sprintf("waiting before pod %s is replaced: %s", name, why))
		return 5 * time.Second, nil
	}
	uid := pod2.UID
	// a normal delete with the grace period of the pod itself, and only the pod that was read (the precondition): never forced
	if err := r.Delete(ctx, &pod2, client.Preconditions{UID: &uid}); err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return 2 * time.Second, nil
		}
		return 0, err
	}
	r.event(kc, corev1.EventTypeNormal, "PodReplaced", fmt.Sprintf("pod %s was deleted so that it starts on the new image; the run %d awaits it", name, u.RunID))
	r.progress(ctx, kc, "UpdateRolling", fmt.Sprintf("pod %s was deleted: waiting for it to come back on the new image", name))
	return 5 * time.Second, nil
}

// templateHasImages says that the template runs every one of the images: the server image and, with change data capture, the runner image of the sidecar (a pod never has a sidecar of
// another version than its server, so the release of the template waits for both).
func templateHasImages(sts *appsv1.StatefulSet, images ...string) bool {
	for _, image := range images {
		found := false
		for _, c := range sts.Spec.Template.Spec.Containers {
			if c.Image == image {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// notReady lists the pods that are not Ready, from the observation.
func notReady(o *observation) []string {
	var bad []string
	if o == nil {
		return bad
	}
	for name, ready := range o.pods {
		if !ready {
			bad = append(bad, name)
		}
	}
	return sortedStrings(bad)
}

// othersReady says that every pod other than name is Ready.
func othersReady(o *observation, name string) bool {
	if o == nil {
		return false
	}
	for n, ready := range o.pods {
		if n != name && !ready {
			return false
		}
	}
	return true
}

func sortedStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

func (r *Reconciler) approverOf(kc *v1.KingresCluster) string {
	if r.Approver != nil {
		return r.Approver(kc)
	}
	return approver(kc, r.fieldManager())
}

func (r *Reconciler) fieldManager() string {
	if r.FieldManagerName != "" {
		return r.FieldManagerName
	}
	return FieldManager
}

// approver says who approved: the field manager that last wrote spec.update.approve, and when. A Kubernetes object does not record the user of a write (the audit log of the API server does), so
// this is the name of the manager (kubectl-edit, helm, a GitOps controller) and the time, which the guide says plainly. The operator's own writes do not count. Empty when no other manager wrote it.
func approver(kc *v1.KingresCluster, own string) string {
	var best *metav1.ManagedFieldsEntry
	for i := range kc.ManagedFields {
		e := &kc.ManagedFields[i]
		if e.Manager == own || e.FieldsV1 == nil || e.Subresource == "status" {
			continue
		}
		var f map[string]any
		if json.Unmarshal(e.FieldsV1.Raw, &f) != nil || !hasPath(f, "f:spec", "f:update", "f:approve") {
			continue
		}
		if best == nil || (e.Time != nil && (best.Time == nil || e.Time.After(best.Time.Time))) {
			best = e
		}
	}
	if best == nil {
		return ""
	}
	out := best.Manager + " (the field manager that wrote update.approve"
	if best.Time != nil {
		out += " at " + best.Time.UTC().Format(time.RFC3339)
	}
	return out + ")"
}

func hasPath(m map[string]any, path ...string) bool {
	for _, p := range path {
		next, ok := m[p].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	return true
}

// apiRefusal is true for an answer of kingresd that says no for a reason a person has to remove (a 409 or a 422): defined in observe.go. apiDetail is its text.
func apiDetail(err error) string {
	var ae *kingres.APIError
	if errors.As(err, &ae) && ae.Detail != "" {
		return ae.Detail
	}
	return err.Error()
}
