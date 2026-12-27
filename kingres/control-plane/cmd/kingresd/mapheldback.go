// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The old leader of a planned switchover of the map group is held back from starting from the clean stop on: its primary is the system database, so while it is
// held back no task can be read or written, and nothing that runs from the task engine can end the hold when the switchover is given up. These calls and the
// loop below end it (F6-01): the candidate asks the old leader to resolve its hold when it gives its bootstrap up, an operator can ask every server to do so, and
// the old leader asks the servers that host a standby, by itself, from the time its kingresd starts.
const (
	callMapBootstrap = "GET /failover/map/bootstrap"
	callMapResume    = "POST /failover/map/resume"
	callMapHeld      = "GET /failover/map/held"
)

// mapBootstrapStatus is what a server answers about the bootstrap of the map group that names the asking server as the old leader.
type mapBootstrapStatus struct {
	// Active says that a bootstrap of this server names the old server and has neither finished nor been given up.
	Active bool `json:"active"`
	// Standby is the state of the standby of the map group that this server hosts: "in_recovery" (it is a standby, shown by the instance or by its control data),
	// "primary" (it was promoted), "unknown" (it cannot be read) or "none" (this server hosts none).
	Standby string `json:"standby"`
}

// mapResumeAnswer is the answer of a server that was asked to resolve the hold of its primary of the map group.
type mapResumeAnswer struct {
	Resumed bool   `json:"resumed"`
	Detail  string `json:"detail,omitempty"`
}

// recoveryFromControlData reads the state of a standby that does not run from the "Database cluster state" of pg_controldata: a standby that was stopped
// says "in archive recovery" (or "shut down in recovery" after a clean stop); a primary that was stopped says "shut down" and a running one "in production".
// Any other state (a crash, a shutdown in progress) is not an answer.
func recoveryFromControlData(state string) (bool, error) {
	switch state {
	case "in archive recovery", "shut down in recovery":
		return true, nil
	case "in production", "shut down":
		return false, nil
	}
	return false, fmt.Errorf("the control data of the instance say %q, which does not tell a standby from a primary", state)
}

// instanceInRecovery asks the instance whether it is in recovery; when it cannot be reached (it is down) its control data answer (F6-01): an unreachable standby
// is not a promoted one, and reading it as "may have promoted" would leave the old leader held back for ever.
func (m *mapFailover) instanceInRecovery(ctx context.Context, id int) (bool, error) {
	rec, qerr := m.probeInRecovery(ctx, id)
	if qerr == nil {
		return rec, nil
	}
	cd, err := m.controlData(ctx, id)
	if err != nil {
		return false, qerr
	}
	rec, err = recoveryFromControlData(cd["Database cluster state"])
	if err != nil {
		return false, fmt.Errorf("%v; %w", qerr, err)
	}
	return rec, nil
}

// handleMapBootstrap answers the old leader's question: does a bootstrap that names it as the old leader run here, and what is the standby of the map group that
// this server hosts?
func handleMapBootstrap(ctx context.Context, d *haDeps, caller string, body []byte) (any, error) {
	mf := d.MapFailover
	if mf == nil {
		return nil, notStarted
	}
	q, err := url.ParseQuery(string(body))
	if err != nil || q.Get("old") == "" || len(q.Get("old")) > 255 {
		return nil, badBody("a query that names the old server")
	}
	if old := q.Get("old"); old != caller {
		return nil, &internalapi.CallError{Status: http.StatusForbidden, Code: "forbidden", Message: "A server asks about the bootstrap that names itself."}
	}
	out := mapBootstrapStatus{Standby: mf.localStandbyState(ctx)}
	if cur, ok := mf.journal.Current(); ok && mf.journal.Active() && cur.OldServer == caller {
		out.Active = true
	}
	return out, nil
}

// localStandbyState is the state of the instances of the map group that are not the primary this server holds. "none" is said only by a
// server that knows all of its instances: a server that is starting, or cannot read one, says "unknown" (issue 120).
func (m *mapFailover) localStandbyState(ctx context.Context) string {
	all := m.localInstances
	if all == nil {
		d := m.fd.get()
		if d == nil || d.Svc == nil {
			return "unknown"
		}
		all = d.Svc.AllLocalInstances
	}
	instances, err := all()
	if err != nil {
		m.logUnknownInstances(err)
		return "unknown"
	}
	state := "none"
	for _, li := range instances {
		if li.Role.Group != 0 {
			continue
		}
		rec, err := m.instanceInRecovery(ctx, li.ID)
		switch {
		case err != nil:
			if state == "none" {
				state = "unknown"
			}
		case rec && li.Role.Writable():
			// The role file is written before pg_promote: the request may still be pending in an instance that is in recovery now.
			if state != "primary" {
				state = "unknown"
			}
		case rec:
			if state == "none" {
				state = "in_recovery"
			}
		default:
			state = "primary"
		}
	}
	return state
}

// mapResumeBody is the request of POST /failover/map/resume: Strict asks for the evidence of an operator's call (every server of the cluster must answer).
type mapResumeBody struct {
	Strict bool `json:"strict,omitempty"`
	// Lost is the server that the operator declared lost (P2); the hold is ended without its word. The receiver is the old leader of the map group that is
	// held back, and only that server is sent the declaration. It is accepted only with the proof of the operator's session (Username, Roles, RequestID, Proof),
	// made for the receiving server over exactly these bytes with the operator's SCRAM client key, and checked against the keys of the administrators that the old
	// leader cached on disk while its system database ran, because its instance is stopped and no verifier can be read (phase 5 review L2, H1 and M1). A member
	// that does not hold the session of an administrator cannot make it.
	Lost      string          `json:"lost,omitempty"`
	Username  string          `json:"username,omitempty"`
	Roles     []string        `json:"clusterRoles,omitempty"`
	RequestID string          `json:"requestId,omitempty"`
	Proof     *fwdproof.Proof `json:"proof,omitempty"`
}

// lostMessage is what the proof of a declaration covers: the kind, the two servers, the user and roles, the operation and the declared server.
func lostMessage(from, to string, b mapResumeBody) fwdproof.Message {
	raw, _ := json.Marshal(struct {
		Lost string `json:"lost"`
	}{b.Lost})
	return internalapi.ForwardRequest{Identity: internalapi.ForwardIdentity{Username: b.Username, ClusterRoles: b.Roles}, OperationID: "abandonMapGroupBootstrap",
		ContentType: "application/json", Body: raw, RequestID: b.RequestID}.ProofMessage(fwdproof.KindMapLost, from, to)
}

// signLost adds the proof of the operator's session for the old leader to. The session must hold kingres_admin.
func (m *mapFailover) signLost(id internalapi.ForwardIdentity, b *mapResumeBody, to string) error {
	if !auth.Allows(auth.Normalize(id.ClusterRoles), auth.RoleAdmin) {
		return errors.New("declaring a server lost needs the role kingres_admin")
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	b.Username, b.Roles, b.RequestID = id.Username, id.ClusterRoles, hex.EncodeToString(nonce[:])
	p, err := fwdproof.Sign(id.ProofKey, lostMessage(m.self, to, *b), time.Now())
	if err != nil {
		return err
	}
	b.Proof = &p
	return nil
}

// openLost checks the proof of a declaration that a server is lost: the operator's session must prove itself over exactly these bytes against the cached key of an
// administrator (d.LostIdentityCheck reads nothing from the stopped instance) and hold kingres_admin. A member's certificate alone is not enough: the proof needs the
// operator's client key, which only the server that holds the session has (phase 5 review M1).
func openLost(ctx context.Context, d *haDeps, caller string, b mapResumeBody) error {
	if b.Proof == nil || b.Username == "" {
		return &internalapi.CallError{Status: http.StatusUnauthorized, Code: "identity_unproven", Message: "The declaration that a server is lost comes with the proof of the operator's session."}
	}
	if d.LostIdentityCheck == nil {
		return &internalapi.CallError{Status: http.StatusUnauthorized, Code: "identity_unproven", Message: "This server cannot check the proof of a session."}
	}
	fr := internalapi.ForwardRequest{Identity: internalapi.ForwardIdentity{Username: b.Username, ClusterRoles: b.Roles}, OperationID: "abandonMapGroupBootstrap",
		ContentType: "application/json", RequestID: b.RequestID, Proof: b.Proof}
	fr.Body, _ = json.Marshal(struct {
		Lost string `json:"lost"`
	}{b.Lost})
	if err := d.LostIdentityCheck(ctx, fwdproof.KindMapLost, caller, fr); err != nil {
		if errors.Is(err, fwdproof.ErrUnavailable) {
			// The cache is missing, too old, of another cluster or has a time ahead of the clock: nothing that a retry changes (the cache is refreshed only while the system
			// database runs), so it is a conflict and not a request to try again.
			return &internalapi.CallError{Status: http.StatusConflict, Code: "cache_unavailable", Message: "The keys of the administrators are not usable on this server (never cached, older than admin-keys-max-age, of another cluster, or with a time ahead of the clock): " + err.Error() + ". Use the local command on this server (kingresd -release-map-hold)."}
		}
		return &internalapi.CallError{Status: http.StatusUnauthorized, Code: "identity_unproven", Message: "The identity of the declaration is not proven."}
	}
	if !auth.Allows(auth.Normalize(b.Roles), auth.RoleAdmin) {
		return &internalapi.CallError{Status: http.StatusForbidden, Code: "forbidden", Message: "Declaring a server lost needs the role kingres_admin."}
	}
	return nil
}

// handleMapResume asks this server to resolve the hold of its primary of the map group. The caller is any member: the callee proves what it needs itself.
func handleMapResume(ctx context.Context, d *haDeps, caller string, body []byte) (any, error) {
	mf := d.MapFailover
	if mf == nil {
		return nil, notStarted
	}
	var b mapResumeBody
	if len(body) > 0 {
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, badBody("a resume request")
		}
	}
	if b.Lost != "" {
		if err := openLost(ctx, d, caller, b); err != nil {
			return nil, err
		}
	}
	resumed, detail := mf.resolveHeldBack(ctx, b.Strict, b.Lost)
	return mapResumeAnswer{Resumed: resumed, Detail: detail}, nil
}

// candidateOfTheHold is the server that the hand-over of the map group was made to, as the old leader recorded it before it stopped ("" for a hold without a record).
func (m *mapFailover) candidateOfTheHold() string {
	if m.candidateRecord != nil {
		return m.candidateRecord()
	}
	if d := m.fd.get(); d != nil && d.LeaseMgr != nil {
		return d.LeaseMgr.Candidate(0)
	}
	return ""
}

// resolveHeldBack ends the hold of this server's primary of the map group when nothing owns it any more. The hold is the guard against reviving a stale primary after a
// hand-over, so its end needs the word of the server that the group was handed to (F7-01):
//
//   - the primary is held back for a hand-over (the marker of a planned switchover);
//   - no server reports an active bootstrap that names this server as the old leader, and none reports a standby of the map group that was promoted;
//   - the candidate that was recorded when the primary was stopped answers, and shows its standby in recovery: an unreachable candidate, or one whose standby cannot be
//     read, blocks (it may be the promoted primary that took writes, and the standby that answers may follow it);
//   - without a record, and for the operator's call (strict), every server of the cluster answers, none of them says "unknown", and at least one shows a standby in
//     recovery: a server that does not answer blocks.
//
// The lease stays the final authority for who may run: the primary starts again only when this server wins it.
func (m *mapFailover) resolveHeldBack(ctx context.Context, strict bool, lost string) (bool, string) {
	marked := m.isHeldBack()
	if !marked {
		if !m.isEpochHeld() {
			return false, "the primary of the map group is not held back for a hand-over on this server"
		}
		// The hand-over marker is gone and a newer epoch keeps the primary back (the claim that followed the end of the hold was voided, or never made). The group is asked
		// for again on the same proof, always with the word of every server.
		if m.journal.Active() {
			return false, "a bootstrap of the map group is active on this server"
		}
		strict = true
	}
	if lost != "" {
		// P2: the operator declared the server lost. It has to be the one the hold was made for (or the hold has no record), and this server must not hear it.
		if rec := m.candidateOfTheHold(); rec != "" && rec != lost {
			return false, "the hold was made for " + rec + ", not for " + lost
		}
		// Positive evidence of silence (phase 5 review M2): "dead" is a silence of the failure timeout since the later of this server's start and the last contact; "live",
		// "suspect" and "unknown" are not lost.
		if st := m.liveState(ctx, lost); st != "dead" {
			return false, "the server " + lost + " is not seen dead by this server (it is " + st + "); it must have been silent for the failure timeout"
		}
	}
	members, err := m.members(ctx)
	if err != nil {
		return false, "the servers of the cluster cannot be read: " + err.Error()
	}
	cand := m.candidateOfTheHold()
	if lost != "" {
		cand = "" // its word is not asked for; every other server has to answer (below)
	}
	all := strict || cand == ""
	// Read before the first question: the answers say nothing about an epoch that is taken afterwards, so only this one is taken back.
	provenEpoch, provenOwner, err := m.readTopEpoch(ctx)
	if err != nil {
		return false, "the epoch of the map group cannot be read from a majority: " + err.Error()
	}
	proven, candidateProven := 0, false
	var standbys, without []string
	if lost != "" {
		without = append(without, lost) // the operator accepts that whatever it promoted is lost
	}
	for _, s := range members {
		if s == m.self {
			continue
		}
		var st mapBootstrapStatus
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := m.call(cctx, s, http.MethodGet, "/failover/map/bootstrap?"+url.Values{"old": {m.self}}.Encode(), nil, &st)
		cancel()
		if lost != "" && s == lost {
			// The declared server is asked as well (phase 5 review M2). No answer is what a lost server gives; an answer that says that it runs a bootstrap that names
			// this server, or that its standby was promoted, refuses the release, and so does any other answer: it is heard.
			if err == nil {
				switch {
				case st.Active:
					return false, "a bootstrap that names this server as the old leader is active on " + s + ", the server declared lost"
				case st.Standby == "primary":
					return false, "the standby of the map group on " + s + ", the server declared lost, was promoted"
				}
				return false, "the server " + s + ", declared lost, answers"
			}
			continue
		}
		if err != nil {
			if s == cand {
				return false, "the server " + s + ", to which the map group was handed, does not answer"
			}
			if all {
				return false, "the server " + s + " does not answer"
			}
			continue
		}
		switch {
		case st.Active:
			return false, "a bootstrap that names this server as the old leader is active on " + s
		case st.Standby == "primary":
			return false, "the standby of the map group on " + s + " was promoted"
		case st.Standby == "unknown" && (s == cand || all):
			return false, "the standby of the map group on " + s + " cannot be read"
		case st.Standby == "in_recovery":
			proven++
			standbys = append(standbys, s)
			if s == cand {
				candidateProven = true
			}
		case s == cand:
			return false, "the server " + s + ", to which the map group was handed, hosts no standby of it"
		case st.Standby == "none":
			without = append(without, s) // it keeps no instance of the group, so it promoted none that it still has
		}
	}
	if cand != "" && !candidateProven {
		return false, "the server " + cand + ", to which the map group was handed, did not show its standby in recovery"
	}
	if proven == 0 {
		return false, "no standby of the map group could be shown to be in recovery"
	}
	if lost != "" {
		// Looked at again right before the hold ends: the declared server may have been heard while the others were asked (phase 5 review M2).
		if st := m.liveState(ctx, lost); st != "dead" {
			return false, "the server " + lost + " is not seen dead by this server any more (it is " + st + ")"
		}
	}
	if err := m.endTheHold(ctx, lease.EpochRecord{Epoch: provenEpoch, Owner: provenOwner}, standbys, without); err != nil {
		return false, err.Error()
	}
	if marked {
		m.log.Warn("the primary of the map group was held back for a switchover that nothing owns any more; it is started again")
	} else {
		m.log.Warn("no server promoted the map group with the newer epoch that keeps its primary back here; the group is asked for again")
	}
	return true, ""
}

// heldBackEvery is how often the old leader asks whether the hold of its primary of the map group has an owner.
var heldBackEvery = 10 * time.Second

// WatchHeldBack runs until ctx ends: while the primary of the map group is held back for a hand-over on this server, it resolves the hold when nothing owns it (a
// restarted kingresd finds the marker and no task, and the candidate may be gone or may have given up while this server was away).
func (m *mapFailover) WatchHeldBack(ctx context.Context) {
	t := time.NewTicker(heldBackEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.watchOnce(ctx, time.Now())
	}
}

// heldBackWarnEvery is how often a hold that cannot be resolved is named in the log (F7-03).
const heldBackWarnEvery = time.Minute

// watchOnce is one look at the hold: a hold that is resolved or gone is forgotten, one that cannot be resolved is remembered for the failover status and named in the
// log at warning level once a minute, with the reason and the call that an operator can make.
func (m *mapFailover) watchOnce(ctx context.Context, now time.Time) {
	if !m.isHeldBack() {
		m.setHeldWhy("", now)
		m.retakeEpochHeld(ctx, now)
		return
	}
	m.retakeAt, m.retakeWait = time.Time{}, 0
	if ok, why := m.resolveHeldBack(ctx, false, ""); ok {
		m.setHeldWhy("", now)
	} else {
		m.setHeldWhy(why, now)
	}
}

// retakeMostWait is the longest wait between two times the loop asks for a map group that a newer epoch keeps from this server.
const retakeMostWait = 2 * time.Minute

// retakeEpochHeld asks again, with growing waits, for a map group whose primary here waits for a newer epoch and has no hand-over marker (issue 120): nothing else
// does. The repair of the leader leaves the map group alone, and without its primary there may be no leader. A refusal is named by the lease manager.
func (m *mapFailover) retakeEpochHeld(ctx context.Context, now time.Time) {
	if !m.isEpochHeld() {
		m.retakeAt, m.retakeWait = time.Time{}, 0
		return
	}
	if now.Before(m.retakeAt) {
		return
	}
	if ok, why := m.resolveHeldBack(ctx, true, ""); !ok {
		m.log.Debug("the map group is not asked for again yet", "why", why)
	}
	m.retakeWait = min(max(2*m.retakeWait, heldBackEvery), retakeMostWait)
	m.retakeAt = now.Add(m.retakeWait)
}

// readTopEpoch is the highest epoch of the map group and its owner before the servers are asked about it.
func (m *mapFailover) readTopEpoch(ctx context.Context) (int64, string, error) {
	if m.topEpoch != nil {
		return m.topEpoch(ctx)
	}
	return m.peers.TopEpoch(ctx, 0)
}

// epochsAlone says that the epochs, and no hand-over marker, keep the primary of the map group back.
func epochsAlone(l interface {
	HandOverMarked(int32) bool
	Held() []lease.HeldPrimary
}) bool {
	return !l.HandOverMarked(0) && slices.ContainsFunc(l.Held(), func(h lease.HeldPrimary) bool { return h.Group == 0 })
}

// isEpochHeld says that the primary of the map group on this server waits because of the epochs, and no hand-over marker is left.
func (m *mapFailover) isEpochHeld() bool {
	if m.epochHeld != nil {
		return m.epochHeld()
	}
	if m.fd == nil {
		return false
	}
	d := m.fd.get()
	return d != nil && d.LeaseMgr != nil && epochsAlone(d.LeaseMgr)
}

func (m *mapFailover) setHeldWhy(why string, now time.Time) {
	m.mu.Lock()
	m.heldWhy = why
	warn := why != "" && now.Sub(m.heldWarned) >= heldBackWarnEvery
	if warn {
		m.heldWarned = now
	}
	m.mu.Unlock()
	if warn {
		m.log.Warn("the primary of the map group is held back for a switchover that nothing owns, and it cannot be started again yet; abandonMapGroupBootstrap asks every server to try again", "why", why)
	}
}

// heldStatus is the failover status of a hold that nothing owns and that cannot be resolved (F7-03): the system database is the held-back primary, so no alert can be
// recorded, and the status is what an operator can read.
func (m *mapFailover) heldStatus() (failover.Status, bool) {
	m.mu.Lock()
	why := m.heldWhy
	m.mu.Unlock()
	if why == "" || !m.isHeldBack() {
		return failover.Status{}, false
	}
	reason := "The primary of the map group is held back for a switchover that nothing owns, and it cannot be started again yet: " + why + ". abandonMapGroupBootstrap asks every server to try again."
	phase := "bootstrap"
	return failover.Status{State: "paused", Phase: &phase, PausedReason: &reason, NeedsDecision: []failover.Blocker{}, Groups: []failover.GroupProgress{}}, true
}

// resumeOldLeaderOf asks the old leader's server to resolve its hold (a planned bootstrap that was given up): best effort; the loop of that server does it as well.
func (m *mapFailover) resumeOldLeaderOf(ctx context.Context, oldServer string) (bool, error) {
	var out mapResumeAnswer
	if err := m.call(ctx, oldServer, http.MethodPost, "/failover/map/resume", mapResumeBody{}, &out); err != nil {
		return false, err
	}
	if !out.Resumed && out.Detail != "" {
		return false, errors.New(out.Detail)
	}
	return out.Resumed, nil
}

// queryInRecovery asks the running instance, by a connection to it.
func (m *mapFailover) queryInRecovery(ctx context.Context, id int) (bool, error) {
	c, err := m.svc.InstanceConn(ctx, id, sysdb.Database)
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var rec bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec); err != nil {
		return false, err
	}
	return rec, nil
}

// call is a call to another server (a test stands in for the network).
func (m *mapFailover) call(ctx context.Context, server, method, path string, in, out any) error {
	if m.callPeer != nil {
		return m.callPeer(ctx, server, method, path, in, out)
	}
	return m.peers.do(ctx, server, method, path, in, out)
}

// members lists the servers of the cluster (a test stands in for the catalog and the peer directory).
func (m *mapFailover) members(ctx context.Context) ([]string, error) {
	if m.memberList != nil {
		return m.memberList(ctx)
	}
	return (&mapPorts{m: m}).Members(ctx)
}

// isHeldBack says that the primary of the map group is held back on this server for a hand-over.
func (m *mapFailover) isHeldBack() bool {
	if m.heldBack != nil {
		return m.heldBack()
	}
	d := m.fd.get()
	return d != nil && d.LeaseMgr != nil && d.LeaseMgr.HandOverMarked(0)
}

// endTheHold ends the hold of the primary: the same two calls as the rollback of a switchover. The hand-over marker ends and the primary starts when the lease is
// won; the hold rules of the writes end.
func (m *mapFailover) endTheHold(ctx context.Context, proven lease.EpochRecord, unpromoted, without []string) error {
	if m.endHold != nil {
		return m.endHold(ctx, proven, unpromoted, without)
	}
	if err := m.peers.Resume(ctx, m.self, failover.ResumeRequest{Group: 0, ExpectedTerm: -1, Unpromoted: unpromoted, NoInstance: without, ProvenEpoch: proven.Epoch, ProvenOwner: proven.Owner}); err != nil {
		return fmt.Errorf("the hold of the primary could not be ended: %w", err)
	}
	if err := m.peers.Unquiesce(ctx, m.self, failover.QuiesceRequest{Group: 0, ExpectedTerm: -1}); err != nil {
		m.log.Warn("the writes of the map group could not be let in again after its hold was ended", "error", err)
	}
	return nil
}

// testInstanceUnreachable is set by the fault "promote:unreachable": the question whether the standby is in recovery then fails as if its instance were down.
var testInstanceUnreachable atomic.Bool

func (m *mapFailover) probeInRecovery(ctx context.Context, id int) (bool, error) {
	if testInstanceUnreachable.Load() {
		return false, errors.New("the instance cannot be reached (injected)")
	}
	if m.queryInRec != nil {
		return m.queryInRec(ctx, id)
	}
	return m.queryInRecovery(ctx, id)
}

func (m *mapFailover) controlData(ctx context.Context, id int) (map[string]string, error) {
	if m.controlDataOf != nil {
		return m.controlDataOf(ctx, id)
	}
	return m.svc.Manager().ControlData(ctx, id)
}

// mapHeldAnswer says whether this server holds back its primary of the map group for a hand-over.
type mapHeldAnswer struct {
	Held bool `json:"held"`
}

// handleMapHeld answers whether the primary of the map group is held back on this server. The operator's declaration that a server is lost is sent to the
// server that says so and to no other (phase 5 review M-D). It reveals one bit that the failover status of that server shows anyway.
func handleMapHeld(_ context.Context, d *haDeps, _ string, _ []byte) (any, error) {
	mf := d.MapFailover
	if mf == nil {
		return nil, notStarted
	}
	return mapHeldAnswer{Held: mf.isHeldBack()}, nil
}

// logUnknownInstances says which instance keeps this server from answering what it keeps of the map group.
func (m *mapFailover) logUnknownInstances(err error) {
	if m.log != nil {
		m.log.Warn("the instances of this server are not all known", "error", err)
	}
}
