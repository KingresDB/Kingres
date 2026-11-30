// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// Cluster is what the controller needs to reach a cluster: kingresd, through the
// closed table, and the Kubernetes objects the formation reads.
type Cluster interface {
	formation.Remote
	formation.K8s
}

// Intervals of the passes.
const (
	RequeueWaiting = 10 * time.Second
	RequeueBlocked = time.Minute
	// HoldBound is how long the budget stays at 0 for a state that only a person
	// can resolve (design R6): after it the status says PdbOverrideNeeded and the
	// budget goes back to 1, because a budget at 0 also blocks the node drains of a
	// managed Kubernetes upgrade and the autoscaler.
	HoldBound = 15 * time.Minute
)

// Scale phases in the status.
const (
	ScaleDraining = "Draining"
	ScaleDrained  = "Drained"
	ScaleFailed   = "Failed"
)

// UpdateStaged is the phase of an update that is staged and not running; any
// other non-empty phase is a run in progress (phase 19's), during which the
// operator holds every other change that touches pods (design 15.2).
const UpdateStaged = "Staged"

func updateRunning(kc *v1.KingresCluster) bool {
	p := kc.Status.Update.Phase
	return p != "" && p != UpdateStaged
}

// formationConfig is the config that the chart writes for the Job, made from the
// resource: the operator's formation and the Job's give the same result.
func formationConfig(kc *v1.KingresCluster) formation.Config {
	var c formation.Config
	s := &kc.Spec
	c.Namespace, c.StatefulSet, c.HeadlessService = kc.Namespace, kc.Name, builder.HeadlessName
	c.Servers, c.PostgresMajor, c.RestPort = int(s.Servers), int(s.PostgresMajor), 8091
	c.ClusterName = s.Initial.ClusterName
	if c.ClusterName == "" {
		c.ClusterName = kc.Name
	}
	c.StandbysPerGroup = int(s.Replication.StandbysPerGroup)
	if mem, err := v1.MemoryMiB(s.Resources.Memory); err == nil {
		c.MemoryQuotaMiB = int(v1.QuotaMiB(mem, s.Replication.StandbysPerGroup))
	}
	c.Initial.Durability, c.Initial.Sharding, c.Initial.Ledger = s.Initial.Durability, s.Initial.Sharding, s.Initial.Ledger
	c.Initial.AutoFailover, c.Initial.CAKeyEscrow = s.Initial.AutoFailover, s.Initial.CAKeyEscrow
	for _, n := range s.Initial.NetworkRules {
		raw := []byte(fmt.Sprintf("%q", n.Source))
		c.Initial.NetworkRules = append(c.Initial.NetworkRules, raw)
	}
	c.AdminUsername = DefaultAdminUser
	prefix := builder.SecretPrefix(kc)
	c.Secrets.AdminBootstrap, c.Secrets.Operator = prefix+"-admin-bootstrap", prefix+"-operator"
	c.Secrets.FormationKey, c.Secrets.RestTLS = prefix+"-formation", builder.TLSSecret(kc)
	c.FormationRecord = RecordName(kc.Name)
	return c
}

func (r *Reconciler) former(kc *v1.KingresCluster, cl Cluster) *formation.Former {
	return &formation.Former{
		Cfg: formationConfig(kc), K8s: cl, REST: cl,
		// One look at each thing per pass: what is not there yet is waited for by the
		// next pass, not by a sleep inside this one.
		PollAttempts: 1, Sleep: func(time.Duration) {}, SetupRetries: 1,
	}
}

// blockedReason maps what stops the formation for a person to a Blocked reason.
func blockedReason(err error) (string, bool) {
	switch {
	case errors.Is(err, formation.ErrRecordedButEmpty):
		return v1.ReasonFormationRecordedEmpty, true
	case errors.Is(err, formation.ErrIdentityConflict):
		return v1.ReasonClusterIdentityConflict, true
	case errors.Is(err, formation.ErrPinMismatch):
		return v1.ReasonPinMismatch, true
	case errors.Is(err, formation.ErrFormationFailed):
		return v1.ReasonFormationFailed, true
	case errors.Is(err, formation.ErrNotOwned):
		return v1.ReasonClusterIdentityConflict, true
	case errors.Is(err, formation.ErrUnsupported):
		return v1.ReasonInvalidSpec, true
	case errors.Is(err, formation.ErrConflict) && strings.Contains(err.Error(), "ServerLost"):
		return v1.ReasonServerLost, true
	}
	return "", false
}

// converse is steps 4 to 8 of a pass: form or adopt, observe, scale, and the
// budget. It returns the delay of the next pass and whether the pass stops here.
func (r *Reconciler) converse(ctx context.Context, kc *v1.KingresCluster) (time.Duration, bool, error) {
	if r.Connect == nil {
		return 0, false, nil
	}
	st := &kc.Status
	cl, err := r.Connect(ctx, kc)
	if err != nil {
		r.degrade(kc, "CannotConnect", err.Error())
		return RequeueWaiting, true, nil
	}

	if !kc.FormationComplete() {
		err := r.former(kc, cl).Run(ctx)
		r.mirrorRecord(ctx, kc, cl)
		switch {
		case err == nil:
			st.Formation.Phase = formation.PhaseComplete
			r.setCondition(kc, v1.ConditionFormed, metav1.ConditionTrue, "Formed", "the cluster is formed")
			if err := r.dropBootstrapSecret(ctx, kc); err != nil {
				return 0, true, err
			}
		case errors.Is(err, formation.ErrNotReady):
			r.setCondition(kc, v1.ConditionFormed, metav1.ConditionFalse, "Waiting", err.Error())
			st.Phase = v1.PhaseForming
			return RequeueWaiting, true, nil
		default:
			if reason, ok := blockedReason(err); ok {
				r.setBlocked(kc, reason, err.Error())
				st.Phase = v1.PhaseBlocked
				return RequeueBlocked, true, nil
			}
			r.setCondition(kc, v1.ConditionFormed, metav1.ConditionFalse, "Retrying", err.Error())
			st.Phase = v1.PhaseForming
			return RequeueWaiting, true, nil
		}
	}

	obs, err := r.observe(ctx, kc, cl)
	if err != nil {
		r.degrade(kc, "CannotObserve", err.Error())
		return RequeueWaiting, true, nil
	}
	delay, err := r.scale(ctx, kc, cl, obs)
	if err != nil {
		return 0, true, err
	}
	if err := r.togglePDB(ctx, kc, obs); err != nil {
		return 0, true, err
	}
	r.setPhase(kc, obs)
	return delay, false, nil
}

func (r *Reconciler) mirrorRecord(ctx context.Context, kc *v1.KingresCluster, cl Cluster) {
	if rec, err := cl.Record(ctx); err == nil && rec != nil {
		kc.Status.Formation.Phase = rec.Phase
		if rec.ClusterID != "" {
			kc.Status.ClusterID = rec.ClusterID
		}
	}
}

// degrade says that kingresd could not be reached or read: the conditions that
// need it become Unknown and the phase is never Ready.
func (r *Reconciler) degrade(kc *v1.KingresCluster, reason, msg string) {
	for _, t := range []string{v1.ConditionAvailable, v1.ConditionHealthy} {
		r.setCondition(kc, t, metav1.ConditionUnknown, reason, msg)
	}
	if kc.Status.Phase != v1.PhaseBlocked && kc.Status.Phase != v1.PhaseForming {
		kc.Status.Phase = v1.PhaseDegraded
	}
}

// observation is what one pass reads of the cluster.
type observation struct {
	bearer, leader string
	servers        []formation.ServerInfo
	activity       formation.Activity
	critical, warn int
	escrow         formation.EscrowInfo
	healthy        bool
	pods           map[string]bool // pod name -> Ready
	replicas       int             // live replicas of the StatefulSet
}

func (r *Reconciler) liveReplicas(ctx context.Context, kc *v1.KingresCluster) (int, error) {
	var s appsv1.StatefulSet
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &s); err != nil {
		return 0, err
	}
	if s.Spec.Replicas == nil {
		return 1, nil
	}
	return int(*s.Spec.Replicas), nil
}

func (r *Reconciler) podStates(ctx context.Context, kc *v1.KingresCluster) (map[string]bool, error) {
	var l corev1.PodList
	if err := r.List(ctx, &l, client.InNamespace(kc.Namespace), client.MatchingLabels(builder.SelectorLabels(kc.Name))); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range l.Items {
		ready := false
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		out[p.Name] = ready && p.DeletionTimestamp.IsZero()
	}
	return out, nil
}

// observe signs in as the operator on the first server that answers and reads
// the state of the cluster (design 16.3 step 5). A server that does not answer
// is reported, not acted upon.
func (r *Reconciler) observe(ctx context.Context, kc *v1.KingresCluster, cl Cluster) (*observation, error) {
	o := &observation{}
	var err error
	if o.replicas, err = r.liveReplicas(ctx, kc); err != nil {
		return nil, err
	}
	if o.pods, err = r.podStates(ctx, kc); err != nil {
		return nil, err
	}
	sec, err := cl.Secret(ctx, builder.SecretPrefix(kc)+"-operator")
	if err != nil {
		return nil, fmt.Errorf("reading the operator's Secret: %w", err)
	}
	pw := strings.TrimRight(string(sec["password"]), "\n")
	var last error
	for i := 0; i < o.replicas; i++ {
		id := v1.ServerID(kc.Name, int32(i), kc.Namespace)
		tok, err := cl.Login(ctx, id, formation.OperatorUser, pw)
		if err != nil {
			last = err
			continue
		}
		o.bearer, o.leader = tok, id
		break
	}
	if o.bearer == "" {
		return nil, fmt.Errorf("no server answers a sign-in of the operator's account: %v", last)
	}
	if o.servers, err = cl.Servers(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	if o.critical, o.warn, err = cl.OpenAlerts(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	if o.activity, err = cl.Activity(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	af, err := cl.AutoFailover(ctx, o.leader, o.bearer)
	if err != nil {
		return nil, err
	}
	if o.escrow, err = cl.CaEscrow(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	r.fillStatus(kc, o, af)
	return o, nil
}

// fillStatus writes what was read into the status and computes the conditions.
// The status holds ids, versions, counts and conditions, never a secret (Th16).
func (r *Reconciler) fillStatus(kc *v1.KingresCluster, o *observation, autoFailover bool) {
	st := &kc.Status
	byID := map[string]formation.ServerInfo{}
	for _, s := range o.servers {
		byID[s.ID] = s
	}
	st.Servers = nil
	versions := map[string]bool{}
	live := 0
	for i := 0; i < o.replicas; i++ {
		name := fmt.Sprintf("%s-%d", kc.Name, i)
		id := v1.ServerID(kc.Name, int32(i), kc.Namespace)
		podState := "Missing"
		if ready, ok := o.pods[name]; ok {
			podState = "NotReady"
			if ready {
				podState = "Ready"
			}
		}
		ss := v1.ServerStatus{Name: name, ServerID: id, Pod: podState}
		if s, ok := byID[id]; ok {
			ss.State, ss.Version, ss.ManagerLeader = s.Status, s.Version, s.ManagerLeader
			if s.Status == "live" {
				live++
			}
			if s.Version != "" {
				versions[s.Version] = true
			}
		}
		st.Servers = append(st.Servers, ss)
	}
	// The running version is the one that every server reports; while they differ (an
	// update is running) the last one is kept.
	uniform := len(versions) == 1
	if uniform {
		for v := range versions {
			st.Version = v
		}
	}
	st.AutoFailover.Enabled = autoFailover
	st.Alerts = v1.AlertsStatus{Critical: int32(o.critical), Warning: int32(o.warn)} //nolint:gosec // small counts

	available := live*2 > len(o.servers) && live > 0
	o.healthy = live == len(st.Servers) && len(st.Servers) > 0 && o.critical == 0 && uniform && o.activity.Failover != "running"
	cond := func(ok bool) metav1.ConditionStatus {
		if ok {
			return metav1.ConditionTrue
		}
		return metav1.ConditionFalse
	}
	r.setCondition(kc, v1.ConditionAvailable, cond(available), "Servers", fmt.Sprintf("%d of %d servers are live", live, len(st.Servers)))
	msg := "every server is live, no critical alert, one version"
	if !o.healthy {
		var why []string
		if live != len(st.Servers) {
			why = append(why, fmt.Sprintf("%d of %d servers are live", live, len(st.Servers)))
		}
		if o.critical > 0 {
			why = append(why, fmt.Sprintf("%d critical alerts", o.critical))
		}
		if !uniform {
			why = append(why, "the servers run different versions")
		}
		if o.activity.Failover == "running" {
			why = append(why, "a failover is running")
		}
		msg = strings.Join(why, "; ")
	}
	r.setCondition(kc, v1.ConditionHealthy, cond(o.healthy), "Observed", msg)

	busy := o.activity.Failover == "running" || o.activity.Rebalance == "running" || st.Scale.Phase != "" || updateRunning(kc)
	if busy {
		r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "Busy", busyMessage(kc, o))
	} else if c := meta.FindStatusCondition(st.Conditions, v1.ConditionProgressing); c != nil && c.Reason == "Busy" {
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionProgressing)
	}

	// The escrow (13.1 step 6): the formation does not wait for it. It is pending until a
	// standby of the map group is ready; with one server or no standby it is not a
	// protection and the status says so.
	switch {
	case !kc.Spec.Initial.CAKeyEscrow:
		// CaKeyNotEscrowed was set from the spec.
	case kc.Spec.Servers < 2 || kc.Spec.Replication.StandbysPerGroup == 0:
		r.setCondition(kc, v1.ConditionCaKeyNotEscrowed, metav1.ConditionTrue, "NoStandby",
			"with one server or no standby there is no recipient: the escrow is not a protection")
	case !o.escrow.Complete:
		r.setCondition(kc, v1.ConditionCaKeyNotEscrowed, metav1.ConditionTrue, "CaKeyEscrowPending",
			"no ready standby of the map group holds a sealed copy of the CA key yet")
	default:
		meta.RemoveStatusCondition(&st.Conditions, v1.ConditionCaKeyNotEscrowed)
	}
}

func busyMessage(kc *v1.KingresCluster, o *observation) string {
	var m []string
	if o.activity.Failover == "running" {
		m = append(m, "a failover is running")
	}
	if o.activity.Rebalance == "running" {
		m = append(m, "a rebalance is running")
	}
	if kc.Status.Scale.Phase != "" {
		m = append(m, "scale-down of "+kc.Status.Scale.Server+": "+kc.Status.Scale.Phase)
	}
	if updateRunning(kc) {
		m = append(m, "an update is running")
	}
	return strings.Join(m, "; ")
}

// setPhase: Ready only when kingresd says every server is live, nothing is wrong
// and every pod is ready (the status does not claim what it did not see).
func (r *Reconciler) setPhase(kc *v1.KingresCluster, o *observation) {
	st := &kc.Status
	switch {
	case meta.IsStatusConditionTrue(st.Conditions, v1.ConditionBlocked):
		st.Phase = v1.PhaseBlocked
	case updateRunning(kc):
		st.Phase = v1.PhaseUpdating
	case st.Scale.Phase != "" || len(o.servers) != int(kc.Spec.Servers) || o.replicas != int(kc.Spec.Servers):
		st.Phase = v1.PhaseScaling
	case !o.healthy || !allReady(st.Servers):
		st.Phase = v1.PhaseDegraded
	default:
		st.Phase = v1.PhaseReady
	}
}

func allReady(s []v1.ServerStatus) bool {
	for _, x := range s {
		if x.Pod != "Ready" {
			return false
		}
	}
	return len(s) > 0
}

// ---------------------------------------------------------------------------
// Scale (design 16.4).

func (r *Reconciler) scale(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation) (time.Duration, error) {
	st := &kc.Status
	desired := int(kc.Spec.Servers)
	inCatalog := map[string]bool{}
	for _, s := range o.servers {
		inCatalog[s.ID] = true
	}
	busy := o.activity.Failover == "running" || o.activity.Rebalance == "running" || updateRunning(kc)

	// Scale up, and a server that left the cluster and is empty: the formation joins
	// every pod below spec.servers that is not a member (13.1 step 5). It is held
	// while an update runs (server.add is refused then, P19D) and while a failover
	// runs.
	if st.Scale.Phase == "" {
		missing := false
		for i := 0; i < desired && i < o.replicas; i++ {
			if !inCatalog[v1.ServerID(kc.Name, int32(i), kc.Namespace)] {
				missing = true
			}
		}
		if missing {
			if busy {
				r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "ScaleHeld", "a server is to be added and is held while an update, a failover or a rebalance runs: "+busyMessage(kc, o))
				return RequeueWaiting, nil
			}
			err := r.former(kc, cl).Run(ctx)
			switch {
			case err == nil:
			case errors.Is(err, formation.ErrNotReady):
				r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "Joining", err.Error())
			default:
				if reason, ok := blockedReason(err); ok {
					r.setBlocked(kc, reason, err.Error())
				} else {
					r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "JoinRetrying", err.Error())
				}
			}
			return RequeueWaiting, nil
		}
	}

	// Scale down, one server at a time, never before the drain has finished.
	if o.replicas > desired || st.Scale.Phase != "" {
		return r.scaleDown(ctx, kc, cl, o, inCatalog, busy)
	}
	st.OrphanedVolumes = r.orphans(ctx, kc, o.replicas)
	return PollInterval, nil
}

func (r *Reconciler) scaleDown(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation, inCatalog map[string]bool, busy bool) (time.Duration, error) {
	st := &kc.Status
	server := v1.ServerID(kc.Name, int32(o.replicas-1), kc.Namespace)
	if st.Scale.Phase != "" && st.Scale.Server != "" {
		server = st.Scale.Server
	}
	switch st.Scale.Phase {
	case "":
		if busy {
			r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "ScaleHeld",
				"a scale-down is held while an update, a failover or a rebalance runs: "+busyMessage(kc, o))
			return RequeueWaiting, nil
		}
		if !inCatalog[server] {
			// The pod never joined (or left): there is nothing to drain.
			st.Scale = v1.ScaleStatus{Phase: ScaleDrained, Server: server}
			return 0, r.finishScale(ctx, kc)
		}
		pv, err := cl.PreviewDrain(ctx, o.leader, o.bearer, server)
		if err != nil {
			r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "ScalePreviewFailed", err.Error())
			return RequeueWaiting, nil
		}
		if !pv.CanDrain || len(pv.Blockers) > 0 || pv.LocalData {
			why := append([]string(nil), pv.Blockers...)
			if pv.LocalData {
				why = append(why, "ordinary tables would leave with the server and need an acknowledgement, which the operator never gives: change the tables or drain it in the console")
			}
			if len(why) == 0 {
				why = append(why, "kingresd says the drain cannot be done")
			}
			r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the scale-down of %s is blocked: %s", server, strings.Join(why, "; ")))
			return RequeueBlocked, nil
		}
		tid, err := cl.Drain(ctx, o.leader, o.bearer, server)
		if err != nil {
			r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, "DrainNotStarted", err.Error())
			return RequeueWaiting, nil
		}
		st.Scale = v1.ScaleStatus{Phase: ScaleDraining, Server: server, TaskID: tid}
		return RequeueWaiting, nil
	case ScaleDraining:
		state, msg, err := cl.Task(ctx, o.leader, o.bearer, st.Scale.TaskID)
		if err != nil {
			return RequeueWaiting, nil
		}
		switch state {
		case "done":
			if inCatalog[server] {
				// The task ended but the server is still listed: wait for the next read.
				return RequeueWaiting, nil
			}
			st.Scale.Phase = ScaleDrained
			return 0, r.finishScale(ctx, kc)
		case "failed":
			st.Scale.Phase = ScaleFailed
			r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the drain of %s failed: %s; the server stays draining and a person decides (cancel it or acknowledge in the console)", server, msg))
			return RequeueBlocked, nil
		}
		return RequeueWaiting, nil
	case ScaleDrained:
		return 0, r.finishScale(ctx, kc)
	case ScaleFailed:
		r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the drain of %s failed and the operator does not retry by itself; a person decides", server))
		return RequeueBlocked, nil
	}
	return RequeueWaiting, nil
}

// finishScale lowers the replicas by one, after the drain has finished and the
// server is out of the catalog; the claim stays (K4).
func (r *Reconciler) finishScale(ctx context.Context, kc *v1.KingresCluster) error {
	var sts appsv1.StatefulSet
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &sts); err != nil {
		return err
	}
	if sts.Spec.Replicas != nil && *sts.Spec.Replicas > 1 {
		n := *sts.Spec.Replicas - 1
		sts.Spec.Replicas = &n
		if err := r.Update(ctx, &sts); err != nil {
			return err
		}
		kc.Status.OrphanedVolumes = r.orphans(ctx, kc, int(n))
	}
	kc.Status.Scale = v1.ScaleStatus{}
	return nil
}

// orphans lists the claims of servers above the live replicas: a person deletes
// them (K4).
func (r *Reconciler) orphans(ctx context.Context, kc *v1.KingresCluster, replicas int) []string {
	var l corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &l, client.InNamespace(kc.Namespace)); err != nil {
		return kc.Status.OrphanedVolumes
	}
	var out []string
	for i := replicas; i < replicas+len(l.Items)+1; i++ {
		name := fmt.Sprintf("data-%s-%d", kc.Name, i)
		for _, p := range l.Items {
			if p.Name == name {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// The budget (design R6).

// togglePDB sets maxUnavailable to 0 while the cluster is not healthy or a scale
// or an update runs, and to 1 otherwise, for a bounded time: a state that only a
// person can resolve holds the budget at 0 for HoldBound, then the status says
// PdbOverrideNeeded and it goes back to 1.
func (r *Reconciler) togglePDB(ctx context.Context, kc *v1.KingresCluster, o *observation) error {
	busy := o.activity.Failover == "running" || o.activity.Rebalance == "running" || kc.Status.Scale.Phase != "" || updateRunning(kc)
	want := builder.PDBMaxUnavailable(o.healthy, busy)
	override := false
	if want == 0 {
		if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionHealthy); c != nil && c.Status == metav1.ConditionFalse &&
			r.now().Sub(c.LastTransitionTime.Time) > HoldBound && !busy {
			r.setCondition(kc, v1.ConditionPdbOverride, metav1.ConditionTrue, "HoldExpired",
				"the cluster has not been healthy for a while and only a person can resolve it: the budget is back at 1 so that node drains are not blocked for ever; delete the budget to override it by hand")
			want = 1
			override = true
		}
	}
	if !override {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionPdbOverride)
	}
	var pdb policyv1.PodDisruptionBudget
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &pdb); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !managed(&pdb) {
		return nil
	}
	if pdb.Spec.MaxUnavailable != nil && pdb.Spec.MaxUnavailable.IntValue() == want {
		return nil
	}
	m := intstr.FromInt32(int32(want)) //nolint:gosec // 0 or 1
	pdb.Spec.MaxUnavailable = &m
	return r.Update(ctx, &pdb)
}
