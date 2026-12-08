// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package controller is the reconcile loop of the operator (design 16.3).
//
// A pass reads the resource, validates it (16.2), makes the objects it owns and the TLS
// material (steps 2 and 3), forms or adopts the cluster, observes kingresd, scales and sets the
// budget (steps 4 to 8), stages an update (the run itself waits for phase 19) and writes
// the status. The step numbers of the comments are those of design 16.3.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// AcceptedSpecAnnotation holds the last spec that passed validation (JSON), so
// that the next pass can refuse a change of what is immutable.
const AcceptedSpecAnnotation = "db.kingresdb.com/accepted-spec"

// PollInterval is how often the operator polls kingresd, whose own state changes
// without Kubernetes noticing (16.3).
const PollInterval = 30 * time.Second

// Reconciler reconciles KingresCluster resources.
type Reconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Upgrade is the driver of the image run of kingresd. Nil in production: each pass then uses the REST driver of the leader's server (driverFor). A test sets upgrade.Fake, and a
	// build that does not upgrade can set upgrade.Unsupported{}.
	Upgrade upgrade.Driver
	// FieldManagerName is the name under which the operator writes to the resource (default FieldManager); the approval is the write of another manager.
	FieldManagerName string
	// Approver says who approved the staged revision; nil is the field manager that wrote spec.update.approve (approver). A test sets it, because a fake client keeps no managed fields.
	Approver func(*v1.KingresCluster) string
	// Now is the clock; time.Now in production.
	Now func() time.Time
	// Connect gives access to kingresd and to the Kubernetes objects of the formation
	// (design 16.3 steps 4 to 8). nil switches those steps off (a test of the validation alone does not need them).
	Connect func(ctx context.Context, kc *v1.KingresCluster) (Cluster, error)
	// Reader reads without the cache: the StatefulSet and the resource itself before a
	// step that must not be taken twice (a scale-down), and Secrets. nil: Client.
	Reader client.Reader
	// Recorder gets the events that say what the operator did or decided (nil: none).
	Recorder record.EventRecorder
	// OperatorNamespace is the namespace of the operator's own pods; the network policy
	// of a cluster admits them from there (empty: the namespace of the cluster).
	OperatorNamespace string

	tokenMu        sync.Mutex
	tokens         map[string]keptToken
	loginNotBefore map[string]time.Time
}

// SetupWithManager registers the controller.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	// More than one pass at a time (never two for one resource): a cluster that does not
	// answer must not hold the others.
	return ctrl.NewControllerManagedBy(mgr).For(&v1.KingresCluster{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 4}).Complete(r)
}

// Reconcile makes one pass. It is level-based: it reads the world and makes it
// equal to the resource, and keeps nothing in memory that is not in a Kubernetes
// object (K5, K7).
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	lg := log.FromContext(ctx).WithValues("kingrescluster", req.NamespacedName)
	// A pass is bounded: one cluster that does not answer cannot take minutes.
	ctx, cancel := context.WithTimeout(ctx, PassTimeout)
	defer cancel()
	ctx = withPass(ctx)
	var kc v1.KingresCluster
	if err := r.Get(ctx, req.NamespacedName, &kc); err != nil {
		// A deleted resource: the finalizer (cleanup) removes the objects
		// the operator owns; the claims, Secrets and the record stay (K4).
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !kc.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&kc, Finalizer) {
			return ctrl.Result{}, nil
		}
		if err := r.cleanup(ctx, &kc); err != nil {
			if apierrors.IsForbidden(err) {
				// The Role of the operator lacks a verb it needs (an old chart) or is gone with the
				// namespace. The finalizer stays, never finishing by leaving a running cluster behind, and the
				// event says what to do (when even the event is refused, the Role is gone: README).
				r.event(&kc, corev1.EventTypeWarning, "CleanupForbidden", "the operator may not delete what it made: "+err.Error()+"; upgrade the operator chart, or, if the namespace is being deleted, remove the finalizer db.kingresdb.com/cleanup by hand (the claims and the Secrets are never touched)")
			}
			return ctrl.Result{}, err
		}
		patch := client.MergeFrom(kc.DeepCopy())
		controllerutil.RemoveFinalizer(&kc, Finalizer)
		return ctrl.Result{}, client.IgnoreNotFound(r.Patch(ctx, &kc, patch))
	}
	// The finalizer first: a patch of the metadata reads the object back, so it is
	// done before the status of this pass is computed.
	if !controllerutil.ContainsFinalizer(&kc, Finalizer) {
		patch := client.MergeFrom(kc.DeepCopy())
		controllerutil.AddFinalizer(&kc, Finalizer)
		if err := r.Patch(ctx, &kc, patch); err != nil {
			return ctrl.Result{}, err
		}
	}

	before := kc.Status.DeepCopy()
	st := &kc.Status
	st.ObservedGeneration = kc.Generation

	// 1. Validate (design 16.3 step 1). A failure stops with Blocked and changes
	// nothing else.
	old := r.acceptedSpec(&kc)
	if problems := kc.Validate(old); len(problems) > 0 {
		reason := v1.ReasonInvalidSpec
		if strings.Contains(strings.Join(problems, " "), "server id") {
			reason = v1.ReasonNameTooLong
		}
		r.setBlocked(&kc, reason, v1.Summary(problems))
		st.Phase = v1.PhaseBlocked
		lg.Info("the resource is not valid", "reason", reason)
		return ctrl.Result{}, r.writeStatus(ctx, &kc, before)
	}
	r.clearBlocked(&kc)

	// One cluster per namespace, for real: the headless Service has a fixed name, so the
	// younger resource is refused and touches nothing (design section 7).
	if owner, err := r.namespaceOwner(ctx, &kc); err != nil {
		return ctrl.Result{}, err
	} else if owner != "" && owner != kc.Name {
		r.setBlocked(&kc, v1.ReasonNamespaceInUse, fmt.Sprintf("the namespace already holds the cluster %s, and a namespace holds one cluster: the headless Service and so every server id are named by the namespace; nothing is made for this resource", owner))
		st.Phase = v1.PhaseBlocked
		return ctrl.Result{RequeueAfter: RequeueBlocked}, r.writeStatus(ctx, &kc, before)
	}

	// 2. Own the objects (the builders of K12) and 3. TLS (design 8.3).
	if blocked, err := r.ownAndSecure(ctx, &kc); err != nil {
		return ctrl.Result{}, err
	} else if blocked {
		st.Phase = v1.PhaseBlocked
		// What the block depends on (an object, a Secret) is not watched: look again.
		return ctrl.Result{RequeueAfter: RequeueBlocked}, r.writeStatus(ctx, &kc, before)
	}

	// Conditions that follow from the spec alone.
	r.specConditions(&kc)

	// 4 to 8. Form or adopt, observe, scale, the budget.
	delay, stop, err := r.converse(ctx, &kc)
	if err != nil {
		return ctrl.Result{}, err
	}
	if stop {
		if err := r.writeStatus(ctx, &kc, before); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: delay}, nil
	}

	// 7. Update (design section 15): staged here; carried out by phase 19's run.
	if res, err := r.stageUpdate(ctx, &kc); err != nil {
		return res, err
	}

	// The phase. Ready is set only by the observation of kingresd (setPhase): a
	// formed cluster is Degraded until the servers have been read, and the status
	// does not claim what it did not see.
	switch {
	case meta.IsStatusConditionTrue(st.Conditions, v1.ConditionBlocked):
		st.Phase = v1.PhaseBlocked
	case !kc.FormationComplete():
		st.Phase = v1.PhaseForming
	case st.Phase == "" || st.Phase == v1.PhaseBlocked || st.Phase == v1.PhaseForming:
		st.Phase = v1.PhaseDegraded
	}

	// The status first: a patch of the metadata reads the object back and would
	// replace the status that was computed here.
	if err := r.writeStatus(ctx, &kc, before); err != nil {
		return ctrl.Result{}, err
	}
	// Remember the spec that passed validation, but only a spec that is not
	// blocked (a blocked update keeps the last accepted spec).
	if !meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked) {
		if err := r.rememberSpec(ctx, &kc); err != nil {
			return ctrl.Result{}, err
		}
	}
	if delay > 0 {
		return ctrl.Result{RequeueAfter: delay}, nil
	}
	return ctrl.Result{RequeueAfter: PollInterval}, nil
}

func (r *Reconciler) now() metav1.Time {
	if r.Now != nil {
		return metav1.NewTime(r.Now())
	}
	return metav1.Now()
}

func (r *Reconciler) acceptedSpec(kc *v1.KingresCluster) *v1.KingresClusterSpec {
	raw, ok := kc.Annotations[AcceptedSpecAnnotation]
	if !ok {
		return nil
	}
	var s v1.KingresClusterSpec
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil
	}
	return &s
}

func (r *Reconciler) rememberSpec(ctx context.Context, kc *v1.KingresCluster) error {
	raw, err := json.Marshal(kc.Spec)
	if err != nil {
		return err
	}
	if kc.Annotations[AcceptedSpecAnnotation] == string(raw) {
		return nil
	}
	patch := client.MergeFrom(kc.DeepCopy())
	if kc.Annotations == nil {
		kc.Annotations = map[string]string{}
	}
	kc.Annotations[AcceptedSpecAnnotation] = string(raw)
	return r.Patch(ctx, kc, patch)
}

// writeStatus writes the status only when it changed.
func (r *Reconciler) writeStatus(ctx context.Context, kc *v1.KingresCluster, before *v1.KingresClusterStatus) error {
	settleProgress(ctx, kc)
	if equality.Semantic.DeepEqual(before, &kc.Status) {
		return nil
	}
	if err := r.Status().Update(ctx, kc); err != nil {
		if apierrors.IsConflict(err) {
			return err // the next pass reads the new version
		}
		return fmt.Errorf("writing the status: %w", err)
	}
	return nil
}

func (r *Reconciler) setCondition(kc *v1.KingresCluster, t string, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&kc.Status.Conditions, metav1.Condition{
		Type: t, Status: status, Reason: reason, Message: msg,
		ObservedGeneration: kc.Generation,
		LastTransitionTime: r.now(),
	})
}

func (r *Reconciler) setBlocked(kc *v1.KingresCluster, reason, msg string) {
	r.setCondition(kc, v1.ConditionBlocked, metav1.ConditionTrue, reason, msg)
}

func (r *Reconciler) clearBlocked(kc *v1.KingresCluster) {
	r.setCondition(kc, v1.ConditionBlocked, metav1.ConditionFalse, "Valid", "the resource is valid")
}

// specConditions are the conditions that follow from the spec: nothing here
// reads kingresd.
func (r *Reconciler) specConditions(kc *v1.KingresCluster) {
	s := &kc.Spec
	if s.Initial.CAKeyEscrow {
		// Whether the escrow is complete is read from kingresd (getCaEscrow) by the
		// observation, which sets CaKeyNotEscrowed with reason CaKeyEscrowPending until then.
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCaKeyNotEscrowed)
	} else {
		r.setCondition(kc, v1.ConditionCaKeyNotEscrowed, metav1.ConditionTrue, "EscrowOff",
			"the CA key escrow is off: copy pki/ca.key and pki/revoked.json off the cluster")
	}
	if s.Initial.AutoFailover {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionAutoFailoverOff)
	} else {
		r.setCondition(kc, v1.ConditionAutoFailoverOff, metav1.ConditionTrue, "Default",
			"automatic failover is off, as in the product (K-i); switch it on in the console")
	}
	if m := kc.MaskedRanges(); len(m) > 0 && s.Services.Console.Ingress.Enabled {
		r.setCondition(kc, v1.ConditionRangesMasked, metav1.ConditionTrue, "HostBitsMasked",
			"a range of the console Ingress has host bits set and its network was used ("+strings.Join(m, "; ")+"): write the network in the resource")
	} else {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionRangesMasked)
	}
	kc.Status.AutoFailover.Enabled = s.Initial.AutoFailover
}

// stageUpdate records a change of spec.version as a staged update and nothing
// else (K8): no pod restarts, and the run is not started here. A target lower
// than the running version is refused (no downgrade, K10, F26).
func (r *Reconciler) stageUpdate(ctx context.Context, kc *v1.KingresCluster) (ctrl.Result, error) {
	st := &kc.Status
	target := kc.Spec.Version
	if st.Version == "" {
		// Not formed yet, or the version is not read yet: nothing to stage.
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdatePending)
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpgradeUnsupported)
		return ctrl.Result{}, nil
	}
	if st.Version == target {
		if !updateRunning(kc) {
			// the number of the revision is kept: an approval of an old revision must never match a new one
			if st.Update.ImageCheck != nil {
				if err := r.deleteCheckPods(ctx, kc); err != nil {
					return ctrl.Result{}, err
				}
			}
			st.Update = v1.UpdateStatus{Revision: st.Update.Revision}
		}
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpdatePending)
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpgradeUnsupported)
		return ctrl.Result{}, nil
	}
	if updateRunning(kc) && target != st.Update.Target {
		// the update that runs goes on with the version and the digest that were approved; the new target waits until it ends
		r.setCondition(kc, v1.ConditionUpdatePending, metav1.ConditionTrue, "UpdateRunning",
			fmt.Sprintf("an update to %s is running; the change of spec.version to %s is held until it ends", st.Update.Target, target))
		return ctrl.Result{}, nil
	}
	if cmp, err := compareVersions(target, st.Version); err == nil && cmp < 0 {
		r.setBlocked(kc, v1.ReasonUnsupportedVersion,
			fmt.Sprintf("the target version %s is lower than the running version %s: there is no downgrade", target, st.Version))
		return ctrl.Result{}, nil
	}
	if st.Update.Target != target {
		st.Update.Target = target
		st.Update.Revision++
		st.Update.Phase = "Staged"
		st.Update.AwaitingServer = ""
	}
	// the first word on a staged update; update() says more (what the approval lacks, what the preflight refuses) in the same condition and is not overwritten
	if meta.FindStatusCondition(st.Conditions, v1.ConditionUpdatePending) == nil {
		r.setCondition(kc, v1.ConditionUpdatePending, metav1.ConditionTrue, "Staged",
			fmt.Sprintf("version %s is staged as revision %d; nothing restarts until it is approved", target, st.Update.Revision))
	}

	if r.Upgrade == nil {
		// the approval, the preflight and the start are the work of update() when the pass is connected to the cluster
		return ctrl.Result{}, nil
	}
	// a driver that was given to the reconciler (a test, or a build that does not upgrade): the condition follows what it offers
	cp, err := r.Upgrade.Capability(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !cp.Offered {
		msg := cp.Message
		if msg == "" {
			msg = "the operator does not upgrade this cluster: use the manual procedure of the guide (docs/guide/upgrade.md)"
		}
		r.setCondition(kc, v1.ConditionUpgradeUnsupported, metav1.ConditionTrue, cp.Reason, msg)
		return ctrl.Result{}, nil
	}
	meta.RemoveStatusCondition(&st.Conditions, v1.ConditionUpgradeUnsupported)
	return ctrl.Result{}, nil
}

// compareVersions compares X.Y.Z[-suffix] versions: negative when a < b. The
// suffix is ignored; a release has none.
func compareVersions(a, b string) (int, error) {
	pa, err := parseVersion(a)
	if err != nil {
		return 0, err
	}
	pb, err := parseVersion(b)
	if err != nil {
		return 0, err
	}
	for i := range pa {
		switch {
		case pa[i] < pb[i]:
			return -1, nil
		case pa[i] > pb[i]:
			return 1, nil
		}
	}
	return 0, nil
}

func parseVersion(v string) ([3]int, error) {
	var out [3]int
	core, _, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("%q is not X.Y.Z", v)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, fmt.Errorf("%q is not X.Y.Z", v)
		}
		out[i] = n
	}
	return out, nil
}
