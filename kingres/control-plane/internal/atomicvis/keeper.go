// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// The cluster readiness keeper (design 4.1, N1).
//
// The state of the cluster for a database (ready or not, the expected settings hash, the catalog version) is kept in the system database and pushed to every
// primary; a node acknowledges a push by reporting its version. The rule that makes the guarantee hold: **a gap is entered only after the state "not ready" was
// stored, pushed and acknowledged by every primary**, and only then is the action that makes the gap performed. The state is stored before it is pushed, so
// a push that fails leaves the stored state at the safe side and the keeper repeats it. Leaving a gap is the other way round: the groups are marked ready
// first, then the cluster.
//
// Every gap has a number (DBState.GapGen). What is decided about a gap (when it ended, whether it may be restored) belongs to that number: a decision that
// was made for one gap is dropped when another was entered meanwhile, and the in-memory start of a gap is keyed by the number, so a server that leads again
// never inherits the start of an older gap.

// bump changes the stored state of a database under its lock and raises the catalog version; it returns the new state.
func (s *Service) bump(ctx context.Context, db string, f func(d *DBState)) (DBState, error) {
	l := s.dbLock(db)
	l.Lock()
	defer l.Unlock()
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return st, err
	}
	f(&st)
	st.CatalogVersion++
	st.UpdatedAt = s.cfg.Clock.Wall().UTC()
	if err := s.cfg.Store.Put(ctx, st); err != nil {
		return st, fmt.Errorf("storing the atomic visibility state of %q: %w", db, err)
	}
	return st, nil
}

// expectedFor computes the settings hash that the nodes must report once the database is in mode with the action.
func (s *Service) expectedFor(ctx context.Context, db string, mode Mode, action Action) (string, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	return expectedHash(mode, set, action), nil
}

type gapKey struct {
	db  string
	gen int64
}

// markGap says that the gap number gen of the database ended now on this server: the actions that made it (recording on at every node, a promotion) are
// done. Wt and "prepared before the gap" are counted from here (design 4.1; the model's GapEnd).
func (s *Service) markGap(db string, gen int64) {
	s.mu.Lock()
	s.gapStart[gapKey{db, gen}] = s.now()
	s.mu.Unlock()
}

// gapAge is how long this server has known the gap end; ok is false when it has not seen it (a restart of kingresd, another leader, another gap number).
func (s *Service) gapAge(db string, gen int64) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.gapStart[gapKey{db, gen}]
	if !ok {
		return 0, false
	}
	return s.now() - t, true
}

// clearGap forgets every start of the database: its gap is over.
func (s *Service) clearGap(db string) {
	s.mu.Lock()
	for k := range s.gapStart {
		if k.db == db {
			delete(s.gapStart, k)
		}
	}
	s.mu.Unlock()
}

// push writes the stored state to every primary and waits until every primary reports its version and its readiness; it fails with av_ack_timeout when one
// does not within AckTimeout, with av_node_unreachable when a call fails.
func (s *Service) push(ctx context.Context, db string, st DBState) error {
	nodes, err := s.nodes(ctx, true)
	if err != nil {
		return err
	}
	c := ClusterState{Ready: st.ClusterReady, SettingsHash: st.ExpectedHash, CatalogVersion: st.CatalogVersion, Note: st.GapReason}
	errs := s.eachNode(ctx, nodes, func(cx context.Context, n Node) error { return s.cfg.Ext.PushCluster(cx, n, db, c) })
	if err := s.firstErr("pushing the cluster state", nodes, errs); err != nil {
		return err
	}
	deadline := s.now() + s.cfg.AckTimeout
	for {
		rs, err := s.gather(ctx, db)
		if err != nil {
			return err
		}
		var waiting []string
		for _, r := range primaries(rs) {
			if !r.ok() || r.St.CatalogVersion < st.CatalogVersion || r.St.ClusterReady != st.ClusterReady {
				waiting = append(waiting, fmt.Sprintf("node %d", r.Node.ID))
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		if s.now() >= deadline {
			return coded(CodeAckTimeout, "%s did not acknowledge version %d of the cluster state within %s.", strings.Join(waiting, ", "), st.CatalogVersion, s.cfg.AckTimeout)
		}
		if err := s.cfg.Sleep(ctx, s.cfg.Poll); err != nil {
			return err
		}
	}
}

// enterGap is the first half of every gap: store "not ready" for the database with a new gap number and the expected hash of the settings that hold until the
// gap action, push it, wait for every primary to acknowledge. The caller performs the gap action after it returns without an error, never before, and calls
// markGap when the action is done and acknowledged. It returns the gap number (also when the push failed: the stored state is already not ready).
func (s *Service) enterGap(ctx context.Context, db, why, actor string, mode Mode, action Action) (int64, error) {
	hash, err := s.expectedFor(ctx, db, mode, action)
	if err != nil {
		return 0, err
	}
	prim, _ := s.nodes(ctx, true)
	st, err := s.bump(ctx, db, func(d *DBState) {
		d.ClusterReady, d.GapReason, d.ExpectedHash, d.GapGen = false, why, hash, d.GapGen+1
		// The primaries are remembered from the first gap on, so that a promotion during the task is noticed (a primary that is already remembered is left: a
		// change of it is for notePrimaries to find).
		if d.Primaries == nil {
			d.Primaries = map[int32]int32{}
		}
		for _, n := range prim {
			if _, ok := d.Primaries[n.GroupID]; !ok {
				d.Primaries[n.GroupID] = n.ID
			}
		}
	})
	if err != nil {
		return 0, err
	}
	s.audit(ctx, actor, AuditNotReady, db, "success", map[string]any{"reason": why, "catalogVersion": st.CatalogVersion, "gap": st.GapGen})
	return st.GapGen, s.push(ctx, db, st)
}

// pushExpected stores the expected hash of the settings the nodes now run (the readiness flag stays as it is) and pushes it.
func (s *Service) pushExpected(ctx context.Context, db string, mode Mode, action Action, scope Scope, actor string) error {
	hash, err := s.expectedFor(ctx, db, mode, action)
	if err != nil {
		return err
	}
	st, err := s.bump(ctx, db, func(d *DBState) {
		d.ExpectedHash, d.Mode, d.Scope = hash, mode, scope
		d.UpdatedBy = actor
	})
	if err != nil {
		return err
	}
	return s.push(ctx, db, st)
}

// effective raises the settings to what the nodes report: the window of the report is 2 * (dtx_window + av_slop) of the node with the largest values, and the
// retention is the largest too. A node with other values is also refused by the comparison with the cluster settings; this is the second guard, for the paths
// that only wait (the review M3).
func effective(set Settings, rs []reading) Settings {
	for _, r := range rs {
		if !r.ok() {
			continue
		}
		if r.St.DtxWindow > set.DtxWindow {
			set.DtxWindow = r.St.DtxWindow
		}
		if r.St.Slop > set.Slop {
			set.Slop = r.St.Slop
		}
		if r.St.Retention > set.MemberRetention {
			set.MemberRetention = r.St.Retention
		}
	}
	return set
}

// tryRestore is the second half of a gap: it restores the readiness when the conditions of design 4.1 hold and reports done=true; otherwise it says what it waits
// for. The conditions: recording is on at every group with the settings the cluster expects, no node is young or reports a clock anomaly, Wt has passed since the
// gap ended, no kingres prepared transaction older than the gap exists on any primary (one prepared before the gap has no row), and, in enforce, the conditions
// of the switch (no recent overrun, no old prepared transaction, rollback on every node, standbys too: the model's N2). The groups are marked ready first, then
// the cluster state, and **both under the lock of the database, after the gap number was compared**: a gap that a promotion entered meanwhile is never
// erased (the review H2). expectGen >= 0 is the gap number a mode task works on; another number fails the task.
func (s *Service) tryRestore(ctx context.Context, db, actor string, expectGen int64) (done bool, waitingFor string, err error) {
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return false, "", err
	}
	if st.ClusterReady {
		return true, "", nil
	}
	if expectGen >= 0 && st.GapGen != expectGen {
		return false, "", coded(CodeClusterNotReady, "Another gap was entered while the task ran (%s), so the readiness is not restored by this task; the keeper restores it.", st.GapReason)
	}
	if !st.Mode.Recording() {
		return false, "recording is off", nil
	}
	set, err := s.settings(ctx)
	if err != nil {
		return false, "", err
	}
	rs, err := s.gather(ctx, db)
	if err != nil {
		return false, "", err
	}
	if bad := s.baseReasons(set, rs, true); len(bad) > 0 {
		return false, bad[0].Message, nil
	}
	if bad := s.settingsReasons(set, st, rs, actionFor(st.Mode)); len(bad) > 0 {
		return false, bad[0].Message, nil
	}
	for _, r := range primaries(rs) {
		switch {
		case !r.ok():
			return false, fmt.Sprintf("%s did not answer", r.Node), nil
		case r.St.Young:
			return false, fmt.Sprintf("%s is young", r.Node), nil
		case r.St.ClockAnomaly:
			return false, fmt.Sprintf("%s reports a clock anomaly", r.Node), nil
		}
	}
	eff := effective(set, rs)
	if st.Mode == ModeEnforce {
		if bad := s.quietReasons(eff, rs); len(bad) > 0 {
			return false, bad[0].Message, nil
		}
	}
	age, known := s.gapAge(db, st.GapGen)
	if !known {
		// This server did not see the gap end (it restarted, or another server held it): count from now, which is stricter.
		s.markGap(db, st.GapGen)
		return false, "the end of the gap was just noticed; waiting for Wt", nil
	}
	if age < eff.Wt() {
		return false, fmt.Sprintf("Wt (%s) has not passed since the gap ended (%s)", eff.Wt(), age.Round(time.Millisecond)), nil
	}
	for _, r := range primaries(rs) {
		old, err := s.cfg.Ext.Prepared(ctx, r.Node, db, age)
		if err != nil {
			s.log.Warn("atomic visibility: the prepared transactions of a node could not be read", "node", r.Node.ID, "error", err)
			return false, "", fmt.Errorf("reading the prepared transactions of %s failed", r.Node)
		}
		if len(old) > 0 {
			return false, fmt.Sprintf("%d kingres prepared transaction(s) on %s are older than the gap", len(old), r.Node), nil
		}
	}
	prim, _ := s.nodes(ctx, true)

	// The groups are marked ready WITHOUT the lock (a call to a node can take NodeTimeout), then the state is read again under the lock and the gap number
	// compared: if a gap was entered meanwhile, the groups are marked not ready again (fail closed) and nothing is stored (the review H2, L6).
	errs := s.eachNode(ctx, prim, func(cx context.Context, n Node) error { return s.cfg.Ext.SetGroupReady(cx, n, db, true, "") })
	ferr := s.firstErr("marking the group ready", prim, errs)
	l := s.dbLock(db)
	l.Lock()
	cur, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		l.Unlock()
		return false, "", err
	}
	if ferr != nil || cur.GapGen != st.GapGen {
		l.Unlock()
		s.eachNode(ctx, prim, func(cx context.Context, n Node) error {
			return s.cfg.Ext.SetGroupReady(cx, n, db, false, "a gap was entered while the readiness was restored")
		})
		if ferr != nil {
			return false, "", ferr
		}
		return false, "a gap was entered meanwhile; deciding again", nil
	}
	if cur.ClusterReady {
		l.Unlock()
		return false, "the readiness was restored meanwhile", nil
	}
	cur.ClusterReady, cur.GapReason = true, ""
	cur.CatalogVersion++
	cur.UpdatedAt = s.cfg.Clock.Wall().UTC()
	if err := s.cfg.Store.Put(ctx, cur); err != nil {
		l.Unlock()
		return false, "", fmt.Errorf("storing the atomic visibility state of %q: %w", db, err)
	}
	l.Unlock()
	s.clearGap(db)
	s.audit(ctx, actor, AuditReady, db, "success", map[string]any{"catalogVersion": cur.CatalogVersion, "gap": cur.GapGen})
	if err := s.push(ctx, db, cur); err != nil {
		// The stored state is ready and the nodes will take it: the keeper pushes again. Until they have, statements fail at the nodes (the safe side).
		return true, "", err
	}
	return true, "", nil
}

// waitRestore is tryRestore in a loop, for the task steps; it fails with av_prepared_too_old when ReadyTimeout passes.
func (s *Service) waitRestore(ctx context.Context, db, actor string, expectGen int64) error {
	deadline := s.now() + s.cfg.ReadyTimeout
	for {
		done, why, err := s.tryRestore(ctx, db, actor, expectGen)
		if err != nil && !done {
			return err
		}
		if done {
			// The nodes must hold the ready state before the step ends: push again (it is idempotent) and wait for the acknowledgements.
			st, gerr := s.cfg.Store.Get(ctx, db)
			if gerr != nil {
				return gerr
			}
			return s.push(ctx, db, st)
		}
		if s.now() >= deadline {
			return coded(CodePreparedTooOld, "The readiness was not restored within %s: %s.", s.cfg.ReadyTimeout, why)
		}
		if err := s.cfg.Sleep(ctx, s.cfg.Poll); err != nil {
			return err
		}
	}
}

func rank(m Mode) int { return m.Rank() }

// converge makes the nodes agree with the stored state where the keeper is allowed to: a primary that holds an older cluster state gets it again; a primary that
// runs another mode than the stored one is set to it (a switch that reached some nodes and failed on the way: the review M1); and a node whose dtx_window_action
// is not the action of the stored mode is set (a standby that was away while a task changed it). Lowering the mode comes before lowering the action, raising
// the action before raising the mode, so that no node runs enforce with the action count.
func (s *Service) converge(ctx context.Context, db string, st DBState, rs []reading) {
	if st.ExpectedHash == "" {
		return
	}
	c := ClusterState{Ready: st.ClusterReady, SettingsHash: st.ExpectedHash, CatalogVersion: st.CatalogVersion, Note: st.GapReason}
	want := actionFor(st.Mode)
	for _, r := range rs {
		if !r.ok() {
			continue
		}
		if r.Node.Primary && r.St.Mode != st.Mode && st.Mode.Valid() {
			lower := rank(r.St.Mode) > rank(st.Mode)
			if !lower && want == ActionRollback && r.St.Action != want {
				_ = s.cfg.Ext.SetWindowAction(ctx, r.Node, want)
			}
			if err := s.cfg.Ext.SetMode(ctx, r.Node, db, st.Mode, st.Scope); err != nil {
				s.log.Warn("atomic visibility: the mode could not be set", "database", db, "node", r.Node.ID, "error", err)
				continue
			}
		}
		if r.Node.Primary && (r.St.CatalogVersion < st.CatalogVersion || r.St.ClusterReady != st.ClusterReady) {
			if err := s.cfg.Ext.PushCluster(ctx, r.Node, db, c); err != nil {
				s.log.Warn("atomic visibility: the cluster state could not be pushed", "database", db, "node", r.Node.ID, "error", err)
			}
		}
		if r.St.Action != want && st.Mode.Recording() {
			if err := s.cfg.Ext.SetWindowAction(ctx, r.Node, want); err != nil {
				s.log.Warn("atomic visibility: dtx_window_action could not be set", "database", db, "node", r.Node.ID, "error", err)
			}
		}
	}
}

// convergeKill makes every node agree with the kill switch; it reads the nodes through the status of one database (any: the switch is not per database).
func (s *Service) convergeKill(ctx context.Context, db string, kill KillState) {
	rs, err := s.gather(ctx, db)
	if err != nil {
		return
	}
	for _, r := range rs {
		if r.ok() && r.St.Kill != kill.Active {
			if err := s.cfg.Ext.SetKill(ctx, r.Node, kill.Active); err != nil {
				s.log.Warn("atomic visibility: the kill switch could not be applied", "node", r.Node.ID, "error", err)
			}
		}
	}
}

// notePrimaries compares the primaries of the catalog with those the state remembers. A group whose primary changed without the failover hook having said so
// (the hook failed, or kingresd stopped between the promotion and the hook: the review H3) enters a gap as for a promotion that was not proved. The first look
// only remembers. A group that is new is remembered and starts ready (no earlier transaction could involve it). It returns the state as it is stored afterwards.
func (s *Service) notePrimaries(ctx context.Context, st DBState, rs []reading) DBState {
	cur := map[int32]Node{}
	for _, r := range rs {
		if r.Node.Primary {
			cur[r.Node.GroupID] = r.Node
		}
	}
	remember := len(st.Primaries) == 0
	var moved []Node
	for g, n := range cur {
		old, ok := st.Primaries[g]
		switch {
		case !ok:
			remember = true
		case old != n.ID:
			moved = append(moved, n)
		}
	}
	for _, n := range moved {
		why := fmt.Sprintf("the primary of group %d changed to node %d and the failover did not say so (its hook did not run or failed)", n.GroupID, n.ID)
		if err := s.markPromoted(ctx, st.Database, n, false, why); err != nil {
			s.log.Warn("atomic visibility: a promotion that was noticed could not be recorded", "database", st.Database, "group", n.GroupID, "error", err)
		}
	}
	if remember && len(moved) == 0 {
		if err := s.update(ctx, st.Database, func(d *DBState) {
			if d.Primaries == nil {
				d.Primaries = map[int32]int32{}
			}
			for g, n := range cur {
				if _, ok := d.Primaries[g]; !ok {
					d.Primaries[g] = n.ID
				}
			}
		}); err != nil {
			s.log.Warn("atomic visibility: the primaries could not be remembered", "database", st.Database, "error", err)
		}
	}
	if len(moved) > 0 || remember {
		if again, err := s.cfg.Store.Get(ctx, st.Database); err == nil {
			return again
		}
	}
	return st
}

// nodeKey names one primary for one database.
type nodeKey struct {
	db   string
	node int32
}

// noteNodeGaps finds the gaps that a node entered by itself. The extension marks the group of its instance not ready on an update or a downgrade of the
// extension, a restore, a reset and a node that was added (the seams document, section 4, rule 9); it cannot tell the cluster, and only kingresd restores a
// group. While the stored cluster state says ready, such a group would stay not ready for ever (statements fail at the node, which is the safe side, and the
// alert says so), because the restore of tryRestore runs only for a cluster that is not ready. So a group that is not ready at a primary while the cluster is
// ready is a gap of the cluster: it is entered as for a promotion that was not proved (stored not ready, pushed, acknowledged), counted from now (the node
// marked the group before this pass, so Wt counted from here is stricter), and the keeper restores it with the same conditions as any other gap.
//
// A group is judged only when it was found not ready by two passes in a row, because the promotion of a group that was proved complete (markPromoted) clears the
// mark of the extension a moment after the promotion; the statements fail at the node meanwhile, so the wait costs no safety. It returns the state as it is
// stored afterwards.
func (s *Service) noteNodeGaps(ctx context.Context, st DBState, rs []reading) DBState {
	var notReady []reading
	s.mu.Lock()
	for _, r := range primaries(rs) {
		k := nodeKey{st.Database, r.Node.ID}
		switch {
		case !r.ok():
			// Nothing is known of a node that does not answer; what was seen stays.
		case r.St.GroupReady:
			delete(s.notReadySeen, k)
		case s.notReadySeen[k]:
			notReady = append(notReady, r)
		default:
			s.notReadySeen[k] = true
		}
	}
	s.mu.Unlock()
	if !st.ClusterReady || len(notReady) == 0 {
		return st
	}
	parts := make([]string, 0, len(notReady))
	for _, r := range notReady {
		p := fmt.Sprintf("group %d at node %d", r.Node.GroupID, r.Node.ID)
		if r.St.GroupNote != "" {
			p += " (" + r.St.GroupNote + ")"
		}
		parts = append(parts, p)
	}
	why := "the node marked its group not ready by itself and the cluster did not know: " + strings.Join(parts, ", ")
	gen, err := s.enterGap(ctx, st.Database, why, "", st.Mode, actionFor(st.Mode))
	if gen > 0 {
		// The action of this gap (the mark at the node) is already done: the gap ends now. A push that failed is repeated by the keeper.
		s.markGap(st.Database, gen)
	}
	if err != nil {
		s.log.Warn("atomic visibility: a gap that a node entered could not be pushed to every node", "database", st.Database, "error", err)
	}
	if again, gerr := s.cfg.Store.Get(ctx, st.Database); gerr == nil {
		return again
	}
	return st
}

// Tick is one pass of the keeper: it makes the nodes agree with the kill switch, and for every database that records it notices a promotion that the hook did
// not report, pushes the stored cluster state to the primaries that miss it, restores the readiness when the conditions hold, and reads the metrics. A database
// with an unfinished mode task is left to the task. It returns the alert conditions of the pass (the caller reconciles them with the alert table) and the kinds it
// evaluated.
func (s *Service) Tick(ctx context.Context) ([]monitor.Condition, map[string]bool, error) {
	kill, err := s.cfg.Store.Kill(ctx)
	if err != nil {
		return nil, nil, err
	}
	states, err := s.cfg.Store.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	killDB := s.cfg.InstanceDB
	if len(states) > 0 {
		killDB = states[0].Database
	}
	s.convergeKill(ctx, killDB, kill)
	set, err := s.settings(ctx)
	if err != nil {
		return nil, nil, err
	}
	var conds []monitor.Condition
	skipped := false
	for _, st := range states {
		if !st.Mode.Recording() {
			s.dropSample(st.Database)
			continue
		}
		rs, err := s.gather(ctx, st.Database)
		if err != nil {
			s.log.Warn("atomic visibility: the nodes could not be read", "database", st.Database, "error", err)
			skipped = true
			continue
		}
		// A promotion is noticed also while a mode task runs: the task must not hide it (the task compares the gap number and stops).
		st = s.notePrimaries(ctx, st, rs)
		if s.cfg.TaskOf != nil {
			if _, running, err := s.cfg.TaskOf(ctx, st.Database); err == nil && running {
				skipped = true
				continue
			}
		}
		st = s.noteNodeGaps(ctx, st, rs)
		s.converge(ctx, st.Database, st, rs)
		if !st.ClusterReady {
			if _, why, err := s.tryRestore(ctx, st.Database, "", -1); err != nil {
				s.log.Warn("atomic visibility: the readiness could not be restored", "database", st.Database, "error", err)
			} else if why != "" {
				s.log.Info("atomic visibility: the cluster is not ready", "database", st.Database, "waiting_for", why)
			}
		}
		// Read again: the pass may have changed what the nodes say and what is stored.
		if again, err := s.gather(ctx, st.Database); err == nil {
			rs = again
		}
		if cur, err := s.cfg.Store.Get(ctx, st.Database); err == nil {
			st = cur
		}
		smp := s.observe(ctx, st, set, rs)
		conds = append(conds, conditionsFor(st, smp, set)...)
	}
	// A database that was left out (a task runs, or its nodes could not be read) keeps its alerts: nothing is cleared in a pass that did not look at everything.
	if skipped {
		return conds, map[string]bool{}, nil
	}
	return conds, alertKinds(), nil
}

// Run runs Tick every interval until ctx ends, handing each result to out (the alert table); a pass that fails is logged.
func (s *Service) Run(ctx context.Context, interval time.Duration, out func(ctx context.Context, conds []monitor.Condition, evaluated map[string]bool)) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		conds, ev, err := s.Tick(ctx)
		if err != nil {
			s.log.Warn("atomic visibility: the keeper pass failed", "error", err)
		} else if out != nil {
			out(ctx, conds, ev)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Promotion describes a group whose standby became its primary.
type Promotion struct {
	GroupID    int32
	NewPrimary Node
	// ProvedComplete is true when the failover proved that the new primary had everything the old one had committed (a synchronous standby); the
	// failover task knows. False for an asynchronous standby, and when it cannot tell.
	ProvedComplete bool
}

// markPromoted records one promotion for one database. Proved: only the remembered primary changes. Not proved: a new gap number, "not ready" stored first
// (under the lock, with the new primary remembered), then the group of the new primary marked not ready, then the state pushed and acknowledged. The store
// is tried first, but the group is marked not ready on the node **whatever the store did**: a store that fails leaves the node at the safe side, and the keeper
// notices the changed primary at its next pass (notePrimaries) and enters the gap itself.
func (s *Service) markPromoted(ctx context.Context, db string, n Node, proved bool, why string) error {
	if proved {
		// The extension marks the group of a promoted node not ready by itself (the seams document, section 4); only kingresd clears it, and here the failover proved
		// the new primary complete, so it is cleared at once.
		if err := s.update(ctx, db, func(d *DBState) {
			if d.Primaries == nil {
				d.Primaries = map[int32]int32{}
			}
			d.Primaries[n.GroupID] = n.ID
		}); err != nil {
			return err
		}
		if err := s.cfg.Ext.SetGroupReady(ctx, n, db, true, ""); err != nil {
			s.log.Warn("atomic visibility: a group that was proved complete could not be marked ready", "node", n.ID, "error", err)
			return fmt.Errorf("marking group %d ready on node %d failed", n.GroupID, n.ID)
		}
		return nil
	}
	var nst DBState
	storeErr := func() error {
		l := s.dbLock(db)
		l.Lock()
		defer l.Unlock()
		cur, err := s.cfg.Store.Get(ctx, db)
		if err != nil {
			return err
		}
		if cur.Primaries == nil {
			cur.Primaries = map[int32]int32{}
		}
		cur.Primaries[n.GroupID] = n.ID
		cur.ClusterReady, cur.GapReason = false, why
		cur.GapGen++
		cur.CatalogVersion++
		cur.UpdatedAt = s.cfg.Clock.Wall().UTC()
		if err := s.cfg.Store.Put(ctx, cur); err != nil {
			return fmt.Errorf("storing the atomic visibility state of %q: %w", db, err)
		}
		nst = cur
		return nil
	}()
	var first error
	if storeErr != nil {
		first = storeErr
	} else {
		s.markGap(db, nst.GapGen)
		s.audit(ctx, "", AuditNotReady, db, "success", map[string]any{"reason": why, "catalogVersion": nst.CatalogVersion, "gap": nst.GapGen})
	}
	if err := s.cfg.Ext.SetGroupReady(ctx, n, db, false, "promoted without proof of completeness"); err != nil {
		s.log.Warn("atomic visibility: a promoted group could not be marked not ready on its node", "node", n.ID, "error", err)
		first = errors.Join(first, fmt.Errorf("marking group %d not ready on node %d failed", n.GroupID, n.ID))
	}
	if storeErr == nil {
		if err := s.push(ctx, db, nst); err != nil {
			first = errors.Join(first, err)
		}
	}
	return first
}

// GroupPromoted is the failover hook (design 4.1, N5): a promoted group is not ready unless synchronous replication proved that its new primary was complete.
// For every database that records it marks the group not ready on the new primary and enters a gap for the cluster (stored, pushed, acknowledged); the keeper
// restores the readiness after Wt, when no older prepared transaction exists. The hook never fails the failover: it returns the error for the caller to log, and
// whatever fails here, the keeper notices the changed primary itself (notePrimaries), so a lost hook does not leave the group ready.
func (s *Service) GroupPromoted(ctx context.Context, p Promotion) error {
	states, err := s.cfg.Store.List(ctx)
	if err != nil {
		return err
	}
	var first error
	for _, st := range states {
		if !st.Mode.Recording() {
			continue
		}
		db := st.Database
		s.audit(ctx, "", AuditPromotion, db, "success", map[string]any{"group": p.GroupID, "node": p.NewPrimary.ID, "provedComplete": p.ProvedComplete})
		why := fmt.Sprintf("group %d was promoted (node %d) and the failover did not prove that the new primary had every committed transaction", p.GroupID, p.NewPrimary.ID)
		if err := s.markPromoted(ctx, db, p.NewPrimary, p.ProvedComplete, why); err != nil {
			first = errors.Join(first, err)
		}
	}
	return first
}

// Job is the job of the manager leader's scheduler that runs the keeper; reconcile, when set, receives the alert conditions of each pass (the caller writes them to
// the alert table).
func (s *Service) Job(every time.Duration, reconcile func(ctx context.Context, conds []monitor.Condition, evaluated map[string]bool) error) scheduler.Job {
	return scheduler.Job{Name: "atomicvis.keeper", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		conds, ev, err := s.Tick(ctx)
		if err != nil {
			return err
		}
		if reconcile != nil {
			return reconcile(ctx, conds, ev)
		}
		return nil
	}}
}

// pushReachable is push for the moment before a promotion: it pushes to the primaries that answer, ignores the ones that do not (the old primary of the group
// may be dead), and waits at most PrePromoteTimeout for the acknowledgements of those that answered.
func (s *Service) pushReachable(ctx context.Context, db string, st DBState) error {
	rs, err := s.gather(ctx, db)
	if err != nil {
		return err
	}
	var targets []Node
	for _, r := range primaries(rs) {
		if r.ok() {
			targets = append(targets, r.Node)
		}
	}
	if len(targets) == 0 {
		return coded(CodeNodeUnreachable, "No primary answered.")
	}
	c := ClusterState{Ready: st.ClusterReady, SettingsHash: st.ExpectedHash, CatalogVersion: st.CatalogVersion, Note: st.GapReason}
	errs := s.eachNode(ctx, targets, func(cx context.Context, n Node) error { return s.cfg.Ext.PushCluster(cx, n, db, c) })
	for i, e := range errs {
		if e != nil {
			s.log.Warn("atomic visibility: the not-ready state could not be pushed to a primary before a promotion", "node", targets[i].ID, "error", e)
		}
	}
	deadline := s.now() + s.cfg.PrePromoteTimeout
	for {
		now, err := s.gather(ctx, db)
		if err != nil {
			return err
		}
		var waiting []string
		for _, r := range primaries(now) {
			asked := false
			for _, t := range targets {
				asked = asked || t.ID == r.Node.ID
			}
			if asked && r.ok() && (r.St.CatalogVersion < st.CatalogVersion || r.St.ClusterReady != st.ClusterReady) {
				waiting = append(waiting, fmt.Sprintf("node %d", r.Node.ID))
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		if s.now() >= deadline {
			return coded(CodeAckTimeout, "%s did not acknowledge the not-ready state before the promotion.", strings.Join(waiting, ", "))
		}
		if err := s.cfg.Sleep(ctx, s.cfg.Poll); err != nil {
			return err
		}
	}
}

// BeforePromotion is the step before a promotion that the failover cannot prove complete (design 4.1, the review H3): for every database that records, "not ready" is
// stored (a new gap number) and pushed to the primaries that answer, and the acknowledgements are awaited for PrePromoteTimeout, **then** the failover promotes. If the
// push fails the state is stored anyway and the promotion goes on: availability first; the extension marks the promoted group not ready itself and the keeper notices
// the changed primary. The error is for the caller to log.
func (s *Service) BeforePromotion(ctx context.Context, p Promotion) error {
	states, err := s.cfg.Store.List(ctx)
	if err != nil {
		return err
	}
	var first error
	for _, st := range states {
		if !st.Mode.Recording() {
			continue
		}
		db := st.Database
		why := fmt.Sprintf("group %d is about to be promoted (node %d) and the failover cannot prove that the new primary has every committed transaction", p.GroupID, p.NewPrimary.ID)
		nst, err := s.bump(ctx, db, func(d *DBState) {
			d.ClusterReady, d.GapReason = false, why
			d.GapGen++
		})
		if err != nil {
			first = errors.Join(first, err)
			continue
		}
		s.audit(ctx, "", AuditNotReady, db, "success", map[string]any{"reason": why, "catalogVersion": nst.CatalogVersion, "gap": nst.GapGen})
		if err := s.pushReachable(ctx, db, nst); err != nil {
			first = errors.Join(first, err)
		}
	}
	return first
}
