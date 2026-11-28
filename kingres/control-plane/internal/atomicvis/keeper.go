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
	rs, err := s.gather(ctx, db)
	if err != nil {
		return "", err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	v := commonVersion(rs)
	if v == "" {
		return "", coded(CodeSettingsDiffer, "The nodes do not report one version of kingres_shard, so the expected settings cannot be named.")
	}
	return expectedHash(v, mode, set, action), nil
}

func (s *Service) markGap(db string) {
	s.mu.Lock()
	s.gapStart[db] = s.now()
	s.mu.Unlock()
}

// gapAge is how long this server has known of the gap; ok is false when it has not seen it (a restart of kingresd, or another server held the task).
func (s *Service) gapAge(db string) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.gapStart[db]
	if !ok {
		return 0, false
	}
	return s.now() - t, true
}

func (s *Service) clearGap(db string) {
	s.mu.Lock()
	delete(s.gapStart, db)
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
	if err := firstErr("pushing the cluster state", nodes, errs); err != nil {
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

// enterGap is the first half of every gap: store "not ready" for the database with the expected hash of the settings that hold until the gap action, push it,
// wait for every primary to acknowledge. The caller performs the gap action after it returns without an error, never before.
func (s *Service) enterGap(ctx context.Context, db, why, actor string, mode Mode, action Action) error {
	hash, err := s.expectedFor(ctx, db, mode, action)
	if err != nil {
		return err
	}
	st, err := s.bump(ctx, db, func(d *DBState) { d.ClusterReady, d.GapReason, d.ExpectedHash = false, why, hash })
	if err != nil {
		return err
	}
	s.markGap(db)
	s.audit(ctx, actor, AuditNotReady, db, "success", map[string]any{"reason": why, "catalogVersion": st.CatalogVersion})
	return s.push(ctx, db, st)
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

// tryRestore is the second half of a gap: it restores the readiness when the conditions of design 4.1 hold and reports done=true; otherwise it says what it waits
// for. The conditions: recording is on at every group with the settings the cluster expects, Wt has passed since the gap began, and no kingres prepared transaction
// older than the gap exists on any primary (one prepared before the gap has no row). The groups are marked ready first, then the cluster state.
func (s *Service) tryRestore(ctx context.Context, db, actor string) (done bool, waitingFor string, err error) {
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return false, "", err
	}
	if st.ClusterReady {
		return true, "", nil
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
	age, known := s.gapAge(db)
	if !known {
		// This server did not see the gap begin (it restarted, or another server held it): count from now, which is stricter.
		s.markGap(db)
		return false, "the gap was just noticed; waiting for Wt", nil
	}
	if age < set.Wt() {
		return false, fmt.Sprintf("Wt (%s) has not passed since the gap began (%s)", set.Wt(), age.Round(time.Millisecond)), nil
	}
	if bad := s.settingsReasons(set, st, primaries(rs), actionFor(st.Mode)); len(bad) > 0 {
		return false, bad[0].Message, nil
	}
	for _, r := range primaries(rs) {
		old, err := s.cfg.Ext.Prepared(ctx, r.Node, db, age)
		if err != nil {
			return false, "", fmt.Errorf("reading the prepared transactions of %s: %w", r.Node, err)
		}
		if len(old) > 0 {
			return false, fmt.Sprintf("%d kingres prepared transaction(s) on %s are older than the gap", len(old), r.Node), nil
		}
	}
	prim, _ := s.nodes(ctx, true)
	errs := s.eachNode(ctx, prim, func(cx context.Context, n Node) error { return s.cfg.Ext.SetGroupReady(cx, n, db, true, "") })
	if err := firstErr("marking the group ready", prim, errs); err != nil {
		return false, "", err
	}
	nst, err := s.bump(ctx, db, func(d *DBState) { d.ClusterReady, d.GapReason = true, "" })
	if err != nil {
		return false, "", err
	}
	s.clearGap(db)
	s.audit(ctx, actor, AuditReady, db, "success", map[string]any{"catalogVersion": nst.CatalogVersion})
	if err := s.push(ctx, db, nst); err != nil {
		// The stored state is ready and the nodes will take it: the keeper pushes again. Until they have, statements fail at the nodes (the safe side).
		return true, "", err
	}
	return true, "", nil
}

// waitRestore is tryRestore in a loop, for the task steps; it fails with av_prepared_too_old when ReadyTimeout passes.
func (s *Service) waitRestore(ctx context.Context, db, actor string) error {
	deadline := s.now() + s.cfg.ReadyTimeout
	for {
		done, why, err := s.tryRestore(ctx, db, actor)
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

// converge makes the nodes agree with the stored state where the keeper is allowed to: a primary that holds an older cluster state gets it again, and a node whose
// dtx_window_action is not the action of the stored mode is set (a standby that was away while a task changed it).
func (s *Service) converge(ctx context.Context, db string, st DBState, kill KillState, rs []reading) {
	if st.ExpectedHash == "" {
		return
	}
	c := ClusterState{Ready: st.ClusterReady, SettingsHash: st.ExpectedHash, CatalogVersion: st.CatalogVersion, Note: st.GapReason}
	for _, r := range rs {
		if !r.ok() {
			continue
		}
		if r.Node.Primary && (r.St.CatalogVersion < st.CatalogVersion || r.St.ClusterReady != st.ClusterReady) {
			if err := s.cfg.Ext.PushCluster(ctx, r.Node, db, c); err != nil {
				s.log.Warn("atomic visibility: the cluster state could not be pushed", "database", db, "node", r.Node.ID, "error", err)
			}
		}
		if r.St.Kill != kill.Active {
			if err := s.cfg.Ext.SetKill(ctx, r.Node, kill.Active); err != nil {
				s.log.Warn("atomic visibility: the kill switch could not be applied", "database", db, "node", r.Node.ID, "error", err)
			}
		}
		if want := actionFor(st.Mode); r.St.Action != want && st.Mode.Recording() {
			if err := s.cfg.Ext.SetWindowAction(ctx, r.Node, want); err != nil {
				s.log.Warn("atomic visibility: dtx_window_action could not be set", "database", db, "node", r.Node.ID, "error", err)
			}
		}
	}
}

// Tick is one pass of the keeper: it makes the nodes agree with the kill switch, and for every database that records it pushes the stored cluster state to
// the primaries that miss it, restores the readiness when the conditions hold, and reads the metrics. A database with an unfinished mode task is left to the task.
// It returns the alert conditions of the pass (the caller reconciles them with the alert table) and the kinds it evaluated.
func (s *Service) Tick(ctx context.Context) ([]monitor.Condition, map[string]bool, error) {
	kill, err := s.cfg.Store.Kill(ctx)
	if err != nil {
		return nil, nil, err
	}
	states, err := s.cfg.Store.List(ctx)
	if err != nil {
		return nil, nil, err
	}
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
		if s.cfg.TaskOf != nil {
			if _, running, err := s.cfg.TaskOf(ctx, st.Database); err == nil && running {
				skipped = true
				continue
			}
		}
		rs, err := s.gather(ctx, st.Database)
		if err != nil {
			s.log.Warn("atomic visibility: the nodes could not be read", "database", st.Database, "error", err)
			skipped = true
			continue
		}
		s.converge(ctx, st.Database, st, kill, rs)
		if !st.ClusterReady {
			if _, why, err := s.tryRestore(ctx, st.Database, ""); err != nil {
				s.log.Warn("atomic visibility: the readiness could not be restored", "database", st.Database, "error", err)
			} else if why != "" {
				s.log.Info("atomic visibility: the cluster is not ready", "database", st.Database, "waiting_for", why)
			}
			// Read again: the pass may have changed what the nodes say.
			if again, err := s.gather(ctx, st.Database); err == nil {
				rs = again
			}
			if cur, err := s.cfg.Store.Get(ctx, st.Database); err == nil {
				st = cur
			}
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

// GroupPromoted is the failover hook (design 4.1, N5): a promoted group is not ready unless synchronous replication proved that its new primary was complete.
// For every database that records it marks the group not ready on the new primary and enters a gap for the cluster (stored, pushed, acknowledged); the keeper
// restores the readiness after Wt, when no older prepared transaction exists. The hook never fails the failover: it returns the error for the caller to log, and the
// stored state is already at the safe side when it does.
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
		if p.ProvedComplete {
			s.audit(ctx, "", AuditPromotion, db, "success", map[string]any{"group": p.GroupID, "node": p.NewPrimary.ID, "provedComplete": true})
			continue
		}
		why := fmt.Sprintf("group %d was promoted (node %d) and the failover did not prove that the new primary had every committed transaction", p.GroupID, p.NewPrimary.ID)
		s.audit(ctx, "", AuditPromotion, db, "success", map[string]any{"group": p.GroupID, "node": p.NewPrimary.ID, "provedComplete": false})
		// The store comes first: whatever fails after, the stored state says not ready and the keeper finishes the push.
		hash := st.ExpectedHash
		nst, err := s.bump(ctx, db, func(d *DBState) { d.ClusterReady, d.GapReason, d.ExpectedHash = false, why, hash })
		if err != nil {
			first = errors.Join(first, err)
			continue
		}
		s.markGap(db)
		s.audit(ctx, "", AuditNotReady, db, "success", map[string]any{"reason": why, "catalogVersion": nst.CatalogVersion})
		if err := s.cfg.Ext.SetGroupReady(ctx, p.NewPrimary, db, false, "promoted without proof of completeness"); err != nil {
			first = errors.Join(first, fmt.Errorf("marking group %d not ready on %s: %w", p.GroupID, p.NewPrimary, err))
		}
		if err := s.push(ctx, db, nst); err != nil {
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
