// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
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
	// StallBound is how long a drain may wait on kingresd (a task that does not end,
	// a task that cannot be read) before the status says DrainStalled.
	StallBound = 10 * time.Minute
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
		Cfg: formationConfig(kc), K8s: cl, REST: sessionRest{Cluster: cl, r: r, kc: kc},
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
	case apierrors.IsForbidden(err):
		return v1.ReasonSecretNotReadable, true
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
		if apierrors.IsForbidden(err) {
			r.setBlocked(kc, v1.ReasonSecretNotReadable, "the operator may not read the Secret of the REST certificate: add its name to managedClusters[].tlsSecretName of the operator chart ("+err.Error()+")")
			st.Phase = v1.PhaseBlocked
			return RequeueBlocked, true, nil
		}
		r.degrade(kc, "CannotConnect", err.Error())
		return RequeueWaiting, true, nil
	}

	if !kc.FormationComplete() {
		err := r.former(kc, cl).Run(ctx)
		r.afterRun(kc, err)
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

	// A formation that the record says is complete (adopted after a delete and a new resource, or a
	// restart) is formed: a Formed condition left over from the time the pods did not exist must not stay
	// (found on kind).
	if kc.FormationComplete() && !meta.IsStatusConditionTrue(st.Conditions, v1.ConditionFormed) {
		r.setCondition(kc, v1.ConditionFormed, metav1.ConditionTrue, "Formed", "the cluster is formed")
	}
	obs, err := r.observe(ctx, kc, cl)
	if err != nil {
		if reason, ok := blockedReason(err); ok && reason == v1.ReasonSecretNotReadable {
			r.setBlocked(kc, reason, err.Error())
			st.Phase = v1.PhaseBlocked
			return RequeueBlocked, true, nil
		}
		r.degrade(kc, "CannotObserve", err.Error())
		return RequeueWaiting, true, nil
	}
	if err := r.rotatePassword(ctx, kc, cl, obs); err != nil {
		return 0, true, err
	}
	if err := r.dropPreviousPassword(ctx, kc, cl, obs); err != nil {
		return 0, true, err
	}
	delay, err := r.scale(ctx, kc, cl, obs)
	if err != nil {
		return 0, true, err
	}
	// An update that was approved (design kubernetes-upgrade-image-run.md, section 6).
	udelay, err := r.update(ctx, kc, cl, obs)
	if err != nil {
		return 0, true, err
	}
	if udelay > 0 && (delay == 0 || udelay < delay) {
		delay = udelay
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
	busy           bool // the failover or the rebalance is not idle
	busyWhy        string
	critical, warn int
	escrow         formation.EscrowInfo
	healthy        bool
	pods           map[string]bool // pod name -> Ready
	replicas       int             // live replicas of the StatefulSet, read without the cache
}

func (r *Reconciler) liveReplicas(ctx context.Context, kc *v1.KingresCluster) (int, error) {
	var s appsv1.StatefulSet
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &s); err != nil {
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

// afterRun forgets the kept sessions of the cluster when a call of the run was answered 401
// (the server restarted or the token expired), so that the next pass signs in again.
func (r *Reconciler) afterRun(kc *v1.KingresCluster, err error) {
	if err != nil && unauthorized(err) {
		r.forgetTokens(kc)
	}
}

func unauthorized(err error) bool {
	var ae *kingres.APIError
	if errors.As(err, &ae) {
		return ae.Status == 401
	}
	return err != nil && strings.Contains(err.Error(), "401")
}

// signIn gives a bearer token of the operator's account for a server: the one that
// is kept from an earlier pass, or a new one. A token is kept until the server
// says 401, so a pass does not make a new session on the server every 30 s.
//
// One session is kept for each server until it is near its expiry (when the server said it)
// or the server says 401. A server that answered 429 is not asked again before the wait that
// it named (Retry-After; ten seconds when it named none, never more than five minutes), so a
// pass that cannot sign in costs no request at all.
func (r *Reconciler) signIn(ctx context.Context, kc *v1.KingresCluster, cl Cluster, id, pw string, fresh bool) (string, error) {
	if !fresh {
		if t := r.token(kc, id); t != "" {
			return t, nil
		}
	}
	if wait := r.loginWait(kc, id); wait > 0 {
		return "", &backoffError{id: id, wait: wait}
	}
	tok, err := cl.Login(ctx, id, formation.OperatorUser, pw)
	if err != nil {
		r.noteLoginError(kc, id, err)
		return "", err
	}
	exp := time.Time{}
	if te, ok := cl.(interface {
		TokenExpiry(string) (time.Time, bool)
	}); ok {
		if t, ok := te.TokenExpiry(tok); ok {
			exp = t
		}
	}
	r.setTokenUntil(kc, id, tok, exp)
	return tok, nil
}

// sessionRest is the REST side of a formation run: the sign-in of the operator's account
// goes through the same kept sessions and the same back-off as the passes of the controller,
// so the formation and the scale-up do not sign in again on every pass.
type sessionRest struct {
	Cluster
	r  *Reconciler
	kc *v1.KingresCluster
}

func (s sessionRest) Login(ctx context.Context, id, user, password string) (string, error) {
	if user != formation.OperatorUser {
		return s.Cluster.Login(ctx, id, user, password)
	}
	return s.r.signIn(ctx, s.kc, s.Cluster, id, password, false)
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
	// A rotation that was killed between the change of the password in the cluster and the
	// change of the Secret leaves the new password in the key next: it is tried when the
	// current one is not accepted.
	nextPw := strings.TrimRight(string(sec["next"]), "\n")
	var last error
	for i := 0; i < o.replicas; i++ {
		id := v1.ServerID(kc.Name, int32(i), kc.Namespace)
		tok, err := r.signIn(ctx, kc, cl, id, pw, false)
		if err != nil && nextPw != "" {
			tok, err = r.signIn(ctx, kc, cl, id, nextPw, false)
		}
		if err != nil {
			last = err
			continue
		}
		servers, err := cl.Servers(ctx, id, tok)
		if err != nil && unauthorized(err) {
			// The server forgot the session (it restarted): sign in again, once.
			if tok, err = r.signIn(ctx, kc, cl, id, pw, true); err == nil {
				servers, err = cl.Servers(ctx, id, tok)
			}
		}
		if err != nil {
			r.setToken(kc, id, "")
			last = err
			continue
		}
		o.bearer, o.leader, o.servers = tok, id, servers
		break
	}
	if o.bearer == "" {
		return nil, fmt.Errorf("no server answers a sign-in of the operator's account: %v", last)
	}
	if o.critical, o.warn, err = cl.OpenAlerts(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	if o.activity, err = cl.Activity(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	o.busy, o.busyWhy = o.activity.Busy()
	af, err := cl.AutoFailover(ctx, o.leader, o.bearer)
	if err != nil {
		return nil, err
	}
	if o.escrow, err = cl.CaEscrow(ctx, o.leader, o.bearer); err != nil {
		return nil, err
	}
	r.fillStatus(ctx, kc, o, af)
	return o, nil
}

// fillStatus writes what was read into the status and computes the conditions.
// The status holds ids, versions, counts and conditions, never a secret (Th16).
func (r *Reconciler) fillStatus(ctx context.Context, kc *v1.KingresCluster, o *observation, autoFailover bool) {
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
	failoverIdle := o.activity.Failover == "idle"
	o.healthy = live == len(st.Servers) && len(st.Servers) > 0 && o.critical == 0 && uniform && failoverIdle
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
		if !failoverIdle {
			why = append(why, "the failover is "+o.activity.Failover)
		}
		msg = strings.Join(why, "; ")
	}
	r.setCondition(kc, v1.ConditionHealthy, cond(o.healthy), "Observed", msg)
	r.restartRequired(ctx, kc)

	if o.busy || st.Scale.Phase != "" || updateRunning(kc) {
		r.progress(ctx, kc, "Busy", busyMessage(kc, o))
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
	if o.busy {
		m = append(m, o.busyWhy)
	}
	if kc.Status.Scale.Phase != "" {
		m = append(m, "scale-down of "+kc.Status.Scale.Server+": "+kc.Status.Scale.Phase)
	}
	if updateRunning(kc) {
		m = append(m, "an update is running")
	}
	return strings.Join(m, "; ")
}

// setPhase: Ready only when kingresd says every server is live, nothing is wrong,
// the failover and the rebalance are idle and every pod is ready (the status does
// not claim what it did not see).
func (r *Reconciler) setPhase(kc *v1.KingresCluster, o *observation) {
	st := &kc.Status
	switch {
	case meta.IsStatusConditionTrue(st.Conditions, v1.ConditionBlocked):
		st.Phase = v1.PhaseBlocked
	case updateRunning(kc):
		st.Phase = v1.PhaseUpdating
	case st.Scale.Phase != "" || len(o.servers) < int(kc.Spec.Servers) || o.replicas != int(kc.Spec.Servers):
		st.Phase = v1.PhaseScaling
	case len(o.servers) > int(kc.Spec.Servers):
		// A server of the catalog that has no pod (see scale): nothing is being scaled, the cluster
		// is not whole and a person has to act.
		st.Phase = v1.PhaseDegraded
	case o.activity.Failover != "idle":
		st.Phase = v1.PhaseDegraded // a failover that runs, waits for a person or failed
	case o.activity.Rebalance != "idle":
		st.Phase = v1.PhaseScaling // data moves: the cluster is not settled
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
	busy := o.busy || updateRunning(kc)

	// A server in the catalog that has no pod slot (a pod above the replicas of the StatefulSet): it
	// is dead or removed there and nothing in this operator may remove it (a dead server cannot be
	// drained; failing it over is a person's decision, K1). Say so, and go on with the rest.
	if st.Scale.Phase == "" {
		for _, s := range o.servers {
			if n := ordinalOf(kc.Name, s.ID); n >= o.replicas && n >= desired {
				r.progress(ctx, kc, "ServerWithoutPod", fmt.Sprintf("the catalog lists %s (%s), which has no pod: kingresd does not remove it by itself; fail it over and remove it with the console or kingres-cli, or raise spec.servers", s.ID, s.Status))
				break
			}
		}
	}

	// Scale up, and a server that left the cluster and is empty: the formation joins
	// every pod below spec.servers that is not a member (13.1 step 5). It is held
	// while an update runs (server.add is refused then, P19D) and while a failover
	// or a rebalance is not idle.
	if st.Scale.Phase == "" {
		missing := false
		for i := 0; i < desired && i < o.replicas; i++ {
			if !inCatalog[v1.ServerID(kc.Name, int32(i), kc.Namespace)] {
				missing = true
			}
		}
		if missing {
			if busy {
				r.progress(ctx, kc, "ScaleHeld", "a server is to be added and is held while "+busyMessage(kc, o))
				return RequeueWaiting, nil
			}
			err := r.former(kc, cl).Run(ctx)
			r.afterRun(kc, err)
			switch {
			case err == nil:
			case errors.Is(err, formation.ErrNoSession):
				// No session could be had (the server limits logins, or does not know the account):
				// said plainly, tried again by the next pass; the administrator's Secret is not used.
				r.progress(ctx, kc, "NoSession", err.Error())
			case errors.Is(err, formation.ErrNotReady):
				r.progress(ctx, kc, "Joining", err.Error())
			default:
				if reason, ok := blockedReason(err); ok {
					r.setBlocked(kc, reason, err.Error())
				} else {
					r.progress(ctx, kc, "JoinRetrying", err.Error())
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

// drainWaiting says that the drain waits on kingresd and, after StallBound, that
// it is stalled and a person must look.
func (r *Reconciler) drainWaiting(ctx context.Context, kc *v1.KingresCluster, msg string) time.Duration {
	// The condition DrainWaiting has its own time: it is set while the drain waits for an answer
	// that does not come (a task that cannot be read, a removal that is refused) and removed by
	// the first pass that does not. A drain that runs for hours is not a wait.
	old := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionDrainWaiting)
	stalled := old != nil && r.now().Sub(old.LastTransitionTime.Time) > StallBound
	if p := passOf(ctx); p != nil {
		p.waiting = true
	}
	r.setCondition(kc, v1.ConditionDrainWaiting, metav1.ConditionTrue, "NoAnswer", msg)
	r.progress(ctx, kc, "DrainWaiting", msg)
	if stalled {
		r.setBlocked(kc, v1.ReasonDrainStalled, fmt.Sprintf("the drain of %s has waited for more than %s: %s", kc.Status.Scale.Server, StallBound, msg))
		return RequeueBlocked
	}
	return RequeueWaiting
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
			r.progress(ctx, kc, "ScaleHeld", "a scale-down is held while "+busyMessage(kc, o))
			return RequeueWaiting, nil
		}
		if !inCatalog[server] {
			// The pod never joined (or left): there is nothing to drain.
			st.Scale = v1.ScaleStatus{Phase: ScaleDrained, Server: server}
			return 0, r.finishScale(ctx, kc, server)
		}
		pv, err := cl.PreviewDrain(ctx, o.leader, o.bearer, server)
		if err != nil {
			r.progress(ctx, kc, "ScalePreviewFailed", err.Error())
			return RequeueWaiting, nil
		}
		if !pv.LocalData && len(pv.Blockers) > 0 && allTransient(pv.Blockers) {
			// A standby that is still being built (found on kind, right after a join) is not a reason
			// for a person to act: say so and look again.
			r.progress(ctx, kc, "ScaleWaiting", fmt.Sprintf("the scale-down of %s waits: %s", server, strings.Join(pv.Blockers, "; ")))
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
		if errors.Is(err, formation.ErrNothingToDrain) {
			// The server owns no bucket (a cluster without distributed tables, found on kind): there
			// is nothing to move, so the removal is asked for directly. removeServer checks again that
			// the server owns no bucket and hosts no map group, and refuses if it does.
			rid, rerr := cl.RemoveServer(ctx, o.leader, o.bearer, server)
			if rerr != nil {
				if apiRefusal(rerr) {
					r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the scale-down of %s is blocked: there is nothing to drain and the removal is refused: %s", server, rerr.Error()))
					return RequeueBlocked, nil
				}
				r.progress(ctx, kc, "DrainNotStarted", rerr.Error())
				return RequeueWaiting, nil
			}
			st.Scale = v1.ScaleStatus{Phase: ScaleDraining, Server: server, TaskID: rid}
			r.event(kc, corev1.EventTypeNormal, "RemovalStarted", "nothing to drain on "+server+"; removing it before its pod is removed")
			return RequeueWaiting, nil
		}
		if err != nil {
			r.progress(ctx, kc, "DrainNotStarted", err.Error())
			return RequeueWaiting, nil
		}
		st.Scale = v1.ScaleStatus{Phase: ScaleDraining, Server: server, TaskID: tid}
		r.event(kc, corev1.EventTypeNormal, "DrainStarted", "draining "+server+" before its pod is removed")
		return RequeueWaiting, nil
	case ScaleDraining:
		state, msg, err := cl.Task(ctx, o.leader, o.bearer, st.Scale.TaskID)
		if err != nil {
			return r.drainWaiting(ctx, kc, "the task of the drain cannot be read: "+err.Error()), nil
		}
		switch state {
		case "done":
			if !inCatalog[server] {
				st.Scale.Phase = ScaleDrained
				return 0, r.finishScale(ctx, kc, server)
			}
			// The task ended and the server is still listed: the manager restarted between the end
			// of the drain and the removal (openapi: removeWhenDone). The server holds no data now;
			// removing it moves none (removeServer is on the closed table).
			if catalogStatus(o.servers, server) == "draining" {
				if _, err := cl.RemoveServer(ctx, o.leader, o.bearer, server); err != nil {
					return r.drainWaiting(ctx, kc, "the drain ended and the removal of "+server+" is refused: "+err.Error()), nil
				}
				r.progress(ctx, kc, "DrainRemoving", "the drain of "+server+" ended; the server is being removed")
				return RequeueWaiting, nil
			}
			return r.drainWaiting(ctx, kc, "the drain of "+server+" ended and the server is listed as "+catalogStatus(o.servers, server)), nil
		case "failed":
			st.Scale.Phase = ScaleFailed
			r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the drain of %s failed: %s; the server stays draining and a person decides (cancel it or acknowledge in the console)", server, msg))
			return RequeueBlocked, nil
		}
		return r.drainWaiting(ctx, kc, "the task of the drain is "+state), nil
	case ScaleDrained:
		return 0, r.finishScale(ctx, kc, server)
	case ScaleFailed:
		r.setBlocked(kc, v1.ReasonScaleBlocked, fmt.Sprintf("the drain of %s failed and the operator does not retry by itself; a person decides", server))
		return RequeueBlocked, nil
	}
	return RequeueWaiting, nil
}

func catalogStatus(s []formation.ServerInfo, id string) string {
	for _, x := range s {
		if x.ID == id {
			return x.Status
		}
	}
	return ""
}

// ordinalOf is n of the server id <name>-<n>.<headless>.<ns>.svc, or -1.
func ordinalOf(name, server string) int {
	rest, ok := strings.CutPrefix(server, name+"-")
	if !ok {
		return -1
	}
	n, _, _ := strings.Cut(rest, ".")
	i, err := strconv.Atoi(n)
	if err != nil || i < 0 {
		return -1
	}
	return i
}

// finishScale lowers the replicas by one after the drain of server has finished and
// the server is out of the catalog; the claim stays (K4). It is safe to repeat and
// to run against a stale cache (review H1):
//
//  1. the step is written to the status first, and read back without the cache: the
//     replicas are lowered only when the persisted status says that this server was
//     drained;
//  2. the StatefulSet is read without the cache, and lowered only when its replicas
//     are exactly the ordinal of this server plus one, so the server is the top one.
//     When they are not (an earlier pass lowered them and its status write failed),
//     the step is done and only the status is cleared;
//  3. the update carries the resourceVersion of the read, so a change in between is a
//     conflict and not a second lowering.
func (r *Reconciler) finishScale(ctx context.Context, kc *v1.KingresCluster, server string) error {
	ord := ordinalOf(kc.Name, server)
	key := client.ObjectKeyFromObject(kc)

	// 1. Persist the step.
	var cur v1.KingresCluster
	if err := r.reader().Get(ctx, key, &cur); err != nil {
		return err
	}
	if cur.Status.Scale.Phase != ScaleDrained || cur.Status.Scale.Server != server {
		kc.Status.Scale.Phase, kc.Status.Scale.Server = ScaleDrained, server
		if err := r.Status().Update(ctx, kc); err != nil {
			return fmt.Errorf("writing the scale step before lowering the replicas: %w", err)
		}
		if err := r.reader().Get(ctx, key, &cur); err != nil {
			return err
		}
		if cur.Status.Scale.Phase != ScaleDrained || cur.Status.Scale.Server != server {
			return errors.New("the scale step is not in the stored status yet: the replicas are not lowered")
		}
	}

	// 2 and 3. The StatefulSet.
	var sts appsv1.StatefulSet
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &sts); err != nil {
		return err
	}
	if ord >= 1 && sts.Spec.Replicas != nil && int(*sts.Spec.Replicas) == ord+1 {
		n := int32(ord) //nolint:gosec // an ordinal of a pod
		sts.Spec.Replicas = &n
		if err := r.Update(ctx, &sts); err != nil {
			return err
		}
		r.event(kc, corev1.EventTypeNormal, "ScaledDown", fmt.Sprintf("%s was drained and removed; the replicas are now %d; its volume claim stays", server, n))
	}
	live := 0
	if sts.Spec.Replicas != nil {
		live = int(*sts.Spec.Replicas)
	}
	kc.Status.OrphanedVolumes = r.orphans(ctx, kc, live)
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

// togglePDB sets maxUnavailable to 0 while the cluster is not healthy or a scale,
// an update, a failover or a rebalance is not idle, and to 1 otherwise, for a
// bounded time: a state that only a person can resolve holds the budget at 0 for
// HoldBound, then the status says PdbOverrideNeeded, an event says so, and the
// budget goes back to 1. That return is decided (R6): a budget that stays at 0
// also blocks the node drains of a managed Kubernetes upgrade and the autoscaler.
// It means that a voluntary eviction of another pod can now be allowed while a
// server is still down.
func (r *Reconciler) togglePDB(ctx context.Context, kc *v1.KingresCluster, o *observation) error {
	busy := o.busy || kc.Status.Scale.Phase != "" || updateRunning(kc)
	want := builder.PDBMaxUnavailable(o.healthy, busy)
	override := false
	if want == 0 && !busy {
		if c := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionHealthy); c != nil && c.Status == metav1.ConditionFalse &&
			r.now().Sub(c.LastTransitionTime.Time) > HoldBound {
			override, want = true, 1
		}
	}
	if override {
		prev := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionPdbOverride)
		msg := "the cluster has not been healthy for " + HoldBound.String() + " and nothing the operator knows can resolve it: the disruption budget is back at 1, so a node drain or an eviction of another pod is now allowed although a server is still down and can take the cluster below a majority. Fix the cause, or delete the budget to take the decision by hand (design R6)"
		r.setCondition(kc, v1.ConditionPdbOverride, metav1.ConditionTrue, "HoldExpired", msg)
		if prev == nil || prev.Status != metav1.ConditionTrue {
			r.event(kc, corev1.EventTypeWarning, "PdbOverrideNeeded", msg)
		}
	} else {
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

// apiRefusal is true for an answer of kingresd that says no for a reason a person has to remove
// (a 409 or a 422), as against a failure that the next pass may not meet again.
func apiRefusal(err error) bool {
	var ae *kingres.APIError
	return errors.As(err, &ae) && (ae.Status == http.StatusConflict || ae.Status == http.StatusUnprocessableEntity)
}

// allTransient is true when every blocker of a drain preview is one that goes away by itself: a
// shard group that has fewer healthy standbys than the replica count, which the reconcile of the
// standbys repairs (after a join, a failover or a rebuild). The others (the last server, the map
// group, replicas that cannot be kept, a pinned schema) need a person.
func allTransient(blockers []string) bool {
	for _, b := range blockers {
		if !strings.HasPrefix(b, "group_degraded") {
			return false
		}
	}
	return true
}

// restartRequired says which pods run an older template than the StatefulSet has: a change of the
// memory limit, the image or the extra environment is staged (K8) and the pods keep running until a
// person restarts them. The operator never restarts one, so the condition is the only sign (found on
// kind: it was never set).
func (r *Reconciler) restartRequired(ctx context.Context, kc *v1.KingresCluster) {
	var s appsv1.StatefulSet
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &s); err != nil || s.Status.UpdateRevision == "" {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionRestartRequired)
		return
	}
	var l corev1.PodList
	if err := r.List(ctx, &l, client.InNamespace(kc.Namespace), client.MatchingLabels(builder.SelectorLabels(kc.Name))); err != nil {
		return
	}
	stale := 0
	for _, p := range l.Items {
		if h := p.Labels["controller-revision-hash"]; h != "" && h != s.Status.UpdateRevision {
			stale++
		}
	}
	if stale == 0 {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionRestartRequired)
		return
	}
	r.setCondition(kc, v1.ConditionRestartRequired, metav1.ConditionTrue, "OlderTemplate",
		fmt.Sprintf("%d of %d pods run an older template than the StatefulSet (a staged change of the memory limit, the image or the environment): restart them one at a time by the manual procedure of the guide, the operator never restarts a pod (K8)", stale, len(l.Items)))
}
