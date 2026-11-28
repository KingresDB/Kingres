// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"testing"
	"time"
)

func ageOf(d time.Duration) *time.Duration { return &d }

func allNodesDB(r *rig, f func(n *FakeNode, d *FakeDB)) {
	r.fake.All(func(n *FakeNode) { f(n, n.db(testDB)) })
}

// off -> record: the gap is entered first (not ready stored, pushed and acknowledged by every primary), only then recording is switched on; the groups and the
// cluster are marked ready last, after Wt and with no older prepared transaction (design 4.1).
func TestOffToRecordEntersTheGapFirstAndRestoresLast(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
	calls := r.fake.Calls()

	notReady := firstCall(calls, func(c Call) bool { return c.Method == "PushCluster" && contains(c.Arg, "ready=false") })
	firstSet := firstCall(calls, method("SetMode"))
	firstReady := firstCall(calls, func(c Call) bool { return c.Method == "SetGroupReady" && c.Arg == "ready=true" })
	lastReadyPush := -1
	for i, c := range calls {
		if c.Method == "PushCluster" && contains(c.Arg, "ready=true") {
			lastReadyPush = i
		}
	}
	if notReady < 0 || firstSet < 0 || notReady > firstSet {
		t.Fatalf("the not-ready state must be pushed before recording is switched on: %v", calls)
	}
	if firstReady < firstSet || lastReadyPush < firstReady {
		t.Fatalf("the groups are marked ready after recording is on, the cluster after the groups: %v", calls)
	}
	// Every primary acknowledged the not-ready state (a Status read after the pushes and before the first SetMode).
	if firstCall(calls[notReady:firstSet], method("Status")) < 0 {
		t.Fatalf("no acknowledgement was read between the push and the switch: %v", calls[notReady:firstSet])
	}
	st := r.state(testDB)
	if st.Mode != ModeRecord || !st.ClusterReady || st.GapReason != "" {
		t.Fatalf("stored: %+v", st)
	}
	want := SettingsHash(MinVersion, true, time.Second, 500_000_000, 60_000_000_000, ActionCount)
	if st.ExpectedHash != want {
		t.Fatalf("expected hash %s, want %s", st.ExpectedHash, want)
	}
	r.fake.All(func(n *FakeNode) {
		d := n.db(testDB)
		if d.Mode != ModeRecord || !d.GroupReady || !d.ClusterReady || d.ExpectedHash != want || d.CatalogVersion != st.CatalogVersion && n.Node.Primary {
			t.Errorf("node %d: %+v (store version %d)", n.Node.ID, *d, st.CatalogVersion)
		}
	})
	acts := r.auditActions()
	if !hasAction(acts, AuditNotReady) || !hasAction(acts, AuditReady) || !hasAction(acts, AuditModeChanged) {
		t.Fatalf("audit: %v", acts)
	}
}

func hasAction(acts []string, a string) bool {
	for _, x := range acts {
		if x == a {
			return true
		}
	}
	return false
}

// A node that does not take the pushed state never acknowledges it: the task fails with av_ack_timeout and recording is never switched on (the gap action
// comes only after the acknowledgements).
func TestGapWaitsForTheAcknowledgements(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.With(5, func(n *FakeNode) { n.IgnorePush = true })
	r.failed("av_ack_timeout")(r.change(testDB, ModeRecord, ""))
	if r.fake.Count("SetMode") != 0 {
		t.Fatalf("recording was switched on without the acknowledgement of node 5: %v", r.fake.Calls())
	}
	if st := r.state(testDB); st.Mode != ModeOff || st.ClusterReady {
		t.Fatalf("the stored state must stay not ready at the safe side: %+v", st)
	}
}

// The readiness is restored only when Wt has passed since the gap: the groups are not marked earlier.
func TestRestoreWaitsForWt(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	var readyAt time.Duration = -1
	r.fake.Err = func(m string, n Node) error {
		if m == "SetGroupReady" && readyAt < 0 {
			readyAt = r.slept
		}
		return nil
	}
	start := r.clk.Mono()
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
	if readyAt < Defaults().Wt() {
		t.Fatalf("the groups were marked ready after %s of waiting, Wt is %s", readyAt, Defaults().Wt())
	}
	_ = start
}

// A kingres prepared transaction older than the gap blocks the restore (it was prepared before recording and has no row); the task fails with
// av_prepared_too_old and no group is marked ready. When it ends the restore goes through.
func TestRestoreWaitsForOldPreparedTransactions(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.With(3, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "kingres_h0_1_1_1_p0.1_n3_aa", Age: time.Hour}} })
	r.failed("av_prepared_too_old")(r.change(testDB, ModeRecord, ""))
	if r.fake.Count("SetGroupReady") != 0 {
		t.Fatalf("a group was marked ready while an older prepared transaction existed: %v", r.fake.Calls())
	}
	if st := r.state(testDB); st.ClusterReady {
		t.Fatalf("the cluster is ready: %+v", st)
	}

	// The same cluster, the transaction ends after 20 s.
	r2 := newRig(t)
	r2.steady(testDB, ModeOff, 0)
	r2.fake.With(3, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: time.Hour}} })
	r2.onSleep = func(total time.Duration) {
		if total >= 20*time.Second {
			r2.fake.With(3, func(n *FakeNode) { n.Prepared = nil })
		}
	}
	r2.mustSucceed(r2.change(testDB, ModeRecord, ""))
	if !r2.state(testDB).ClusterReady {
		t.Fatal("not ready after the transaction ended")
	}
}

// A transaction prepared after the gap began is not older than the gap: it does not block (its row is written).
func TestRestoreIgnoresTransactionsPreparedAfterTheGap(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.onSleep = func(total time.Duration) {
		if total == r.svc.cfg.Poll { // prepared one poll after the gap began: its age stays below the age of the gap
			r.fake.With(3, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "new", Age: 0}} })
		}
	}
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
}

// record -> observe is one step and leaves the cluster ready; no gap, no push, no change of the action.
func TestRecordToObserve(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.mustSucceed(r.change(testDB, ModeObserve, ""))
	if r.state(testDB).Mode != ModeObserve || !r.state(testDB).ClusterReady {
		t.Fatalf("%+v", r.state(testDB))
	}
	if n := r.fake.Count("PushCluster") + r.fake.Count("SetWindowAction") + r.fake.Count("SetGroupReady"); n != 0 {
		t.Fatalf("a stage without a gap or a settings change pushed or set something: %v", r.fake.Calls())
	}
	allNodesDB(r, func(n *FakeNode, d *FakeDB) {
		if n.Node.Primary && d.Mode != ModeObserve {
			t.Errorf("node %d runs %s", n.Node.ID, d.Mode)
		}
	})
}

// observe -> enforce: dtx_window_action = rollback on EVERY node (the standbys too) while the mode is still observe, the expected settings pushed, a quiet window,
// then enforce (design 4.1, 9.2 2b).
func TestObserveToEnforce(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.mustSucceed(r.change(testDB, ModeEnforce, ""))
	calls := r.fake.Calls()

	lastAction, enforceAt := -1, firstCall(calls, methodArg("SetMode", "enforce,autocommit"))
	actionNodes := map[int32]bool{}
	for i, c := range calls {
		if c.Method == "SetWindowAction" && c.Arg == "rollback" {
			lastAction = i
			actionNodes[c.Node] = true
		}
	}
	if len(actionNodes) != 6 {
		t.Fatalf("the action rollback must be set on every node, standbys included: %v", actionNodes)
	}
	if enforceAt < 0 || lastAction > enforceAt {
		t.Fatalf("the action must be in effect before the mode is set: %v", calls)
	}
	push := firstCall(calls[lastAction:], method("PushCluster"))
	if push < 0 || lastAction+push > enforceAt {
		t.Fatalf("the expected settings must be pushed before enforce: %v", calls)
	}
	st := r.state(testDB)
	if st.Mode != ModeEnforce || st.Scope != ScopeAutocommit || !st.ClusterReady {
		t.Fatalf("stored: %+v", st)
	}
	if want := SettingsHash(MinVersion, true, time.Second, 500_000_000, 60_000_000_000, ActionRollback); st.ExpectedHash != want {
		t.Fatalf("expected %s, want %s", st.ExpectedHash, want)
	}
	allNodesDB(r, func(n *FakeNode, d *FakeDB) {
		if n.Action != ActionRollback {
			t.Errorf("node %d action %s", n.Node.ID, n.Action)
		}
		if n.Node.Primary && d.Mode != ModeEnforce {
			t.Errorf("node %d mode %s", n.Node.ID, d.Mode)
		}
	})
}

// An overrun counted in the last Wt + dtx_window blocks enforce: the task waits for the window to pass and goes on.
func TestEnforceWaitsForAQuietWindow(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(time.Second) })
	var enforceAtSlept time.Duration = -1
	r.fake.Err = func(m string, n Node) error {
		if m == "SetMode" && enforceAtSlept < 0 {
			enforceAtSlept = r.slept
		}
		return nil
	}
	r.mustSucceed(r.change(testDB, ModeEnforce, ""))
	window := Defaults().Wt() + Defaults().DtxWindow
	if enforceAtSlept < window-time.Second { // the overrun was 1 s old when the wait began
		t.Fatalf("enforce was set after %s of waiting, the overrun was 1 s old and the window is %s", enforceAtSlept, window)
	}
}

// An overrun that keeps coming never lets enforce start: the task fails with av_overrun_recent after QuietTimeout, the mode stays observe, and dtx_window_action
// goes back to count on every node (observe changes nothing for writers, design 9.2).
func TestEnforceRefusedWhileOverrunsContinueAndTheActionGoesBack(t *testing.T) {
	r := newRig(t)
	r.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(500 * time.Millisecond) })
	r.steady(testDB, ModeObserve, time.Hour)
	r.onSleep = func(time.Duration) {
		r.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(500 * time.Millisecond) })
	}
	r.failed("av_overrun_recent")(r.change(testDB, ModeEnforce, ""))
	if r.fake.Count("SetMode") != 0 || r.state(testDB).Mode != ModeObserve {
		t.Fatalf("the mode was set: %v", r.fake.Calls())
	}
	allNodesDB(r, func(n *FakeNode, d *FakeDB) {
		if n.Action != ActionCount {
			t.Errorf("node %d keeps the action %s after the failed switch", n.Node.ID, n.Action)
		}
	})
	if want := SettingsHash(MinVersion, true, time.Second, 500_000_000, 60_000_000_000, ActionCount); r.state(testDB).ExpectedHash != want {
		t.Fatalf("the expected settings were not put back: %+v", r.state(testDB))
	}
}

// A prepared transaction older than dtx_window blocks enforce; it ends, enforce goes on.
func TestEnforceWaitsForOldPreparedTransactions(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(5, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: 5 * time.Second}} })
	r.onSleep = func(total time.Duration) {
		if total >= 8*time.Second {
			r.fake.With(5, func(n *FakeNode) { n.Prepared = nil })
		}
	}
	r.mustSucceed(r.change(testDB, ModeEnforce, ""))

	r2 := newRig(t)
	r2.steady(testDB, ModeObserve, time.Hour)
	r2.fake.With(5, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: 5 * time.Second}} })
	r2.failed("av_prepared_too_old")(r2.change(testDB, ModeEnforce, ""))
}

// A standby that cannot be reached cannot get the action rollback: enforce is refused (a promoted standby must roll back too), nothing is enforced.
func TestEnforceNeedsTheActionOnEveryNode(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.Err = func(m string, n Node) error {
		if m == "SetWindowAction" && n.ID == 4 {
			return context.DeadlineExceeded
		}
		return nil
	}
	r.failed("av_node_unreachable")(r.change(testDB, ModeEnforce, ""))
	if r.fake.Count("SetMode") != 0 {
		t.Fatal("the mode was set")
	}
}

// The last gate: if a node loses the action rollback while the task waits (a setting edited by hand), enforce is not set.
func TestEnforceGateChecksAgain(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(time.Second) }) // make the task wait
	r.onSleep = func(total time.Duration) {
		if total >= 2*time.Second {
			r.fake.With(6, func(n *FakeNode) { n.Action = ActionCount })
		}
	}
	r.failed("av_window_action")(r.change(testDB, ModeEnforce, ""))
	if r.fake.Count("SetMode") != 0 || r.state(testDB).Mode != ModeObserve {
		t.Fatalf("enforce was set with node 6 on count: %v", r.fake.Calls())
	}
}

// Going down from enforce: the mode first, then the action back to count and the expected settings. A standby that is away is left to the keeper.
func TestEnforceToObserveLowersTheModeFirst(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(4, func(n *FakeNode) { n.Reachable = false })
	r.mustSucceed(r.change(testDB, ModeObserve, ""))
	calls := r.fake.Calls()
	setMode, act := firstCall(calls, methodArg("SetMode", "observe,autocommit")), firstCall(calls, methodArg("SetWindowAction", "count"))
	if setMode < 0 || act < 0 || setMode > act {
		t.Fatalf("the mode must come before the settings: %v", calls)
	}
	if r.fake.Count("PushCluster") == 0 || r.state(testDB).Mode != ModeObserve || !r.state(testDB).ClusterReady {
		t.Fatalf("%+v", r.state(testDB))
	}
	// no gap on the way down
	if firstCall(calls, func(c Call) bool { return c.Method == "PushCluster" && contains(c.Arg, "ready=false") }) >= 0 {
		t.Fatalf("lowering a mode is not a gap: %v", calls)
	}
}

// Going down needs the primaries only: a standby that is away does not stop the operator from lowering the stage.
func TestLoweringIsNotStoppedByAStandby(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(6, func(n *FakeNode) { n.Reachable = false })
	if _, err := r.change(testDB, ModeRecord, ""); err != nil {
		t.Fatalf("refused: %v", err)
	}
	// A primary that is away does stop it.
	r2 := newRig(t)
	r2.steady(testDB, ModeEnforce, time.Hour)
	r2.fake.With(5, func(n *FakeNode) { n.Reachable = false })
	if _, err := r2.change(testDB, ModeRecord, ""); refusalCode(err) != "av_node_unreachable" {
		t.Fatalf("%v", err)
	}
}

// -> off: the gap is entered first (recording stops), then the mode; the cluster stays not ready until the stages are climbed again.
func TestToOffEntersTheGapFirst(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.mustSucceed(r.change(testDB, ModeOff, ""))
	calls := r.fake.Calls()
	notReady := firstCall(calls, func(c Call) bool { return c.Method == "PushCluster" && contains(c.Arg, "ready=false") })
	setOff := firstCall(calls, methodArg("SetMode", "off,autocommit"))
	if notReady < 0 || setOff < 0 || notReady > setOff {
		t.Fatalf("the not-ready state must be pushed and acknowledged before recording stops: %v", calls)
	}
	st := r.state(testDB)
	if st.Mode != ModeOff || st.ClusterReady || st.GapReason == "" {
		t.Fatalf("stored: %+v", st)
	}
	allNodesDB(r, func(n *FakeNode, d *FakeDB) {
		if n.Action != ActionCount {
			t.Errorf("node %d action %s", n.Node.ID, n.Action)
		}
	})
	// The cluster is not ready, so a later record stage starts with a gap again and works.
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
	if !r.state(testDB).ClusterReady {
		t.Fatal("not ready after record again")
	}
}

// The scope of enforce can be changed without leaving the mode; the scope statements is for enforce only.
func TestScopeChangeInEnforce(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.mustSucceed(r.change(testDB, ModeEnforce, "statements"))
	if st := r.state(testDB); st.Scope != ScopeStatements || st.Mode != ModeEnforce {
		t.Fatalf("%+v", st)
	}
	// A request without a scope keeps it.
	r.mustSucceed(r.change(testDB, ModeEnforce, "autocommit"))
	if r.state(testDB).Scope != ScopeAutocommit {
		t.Fatal("scope not changed back")
	}
}

// The path from nothing to enforce, one stage at a time, with every precondition met by the earlier stages (the whole rollout of design 9.2).
func TestTheWholeRollout(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
	// record must run for dtx_member_retention + Wt with the groups ready before observe.
	if _, err := r.change(testDB, ModeObserve, ""); refusalCode(err) != "av_cluster_not_ready" {
		t.Fatalf("observe right after record: %v", err)
	}
	r.fake.Advance(Defaults().MemberRetention + Defaults().Wt())
	r.mustSucceed(r.change(testDB, ModeObserve, ""))
	r.mustSucceed(r.change(testDB, ModeEnforce, "statements"))
	st := r.state(testDB)
	if st.Mode != ModeEnforce || st.Scope != ScopeStatements || !st.ClusterReady {
		t.Fatalf("%+v", st)
	}
	acts := r.auditActions()
	n := 0
	for _, a := range acts {
		if a == AuditModeChanged {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("three stage changes were audited, got %d: %v", n, acts)
	}
}

// The last gate runs by itself, whatever the steps before it saw: a node that is not on rollback, an overrun in the window, an old prepared transaction, a cluster
// that is not ready, each refuses the switch even when the wait before it ended (the state can change between two steps).
func TestEnforceGateRefusesOnItsOwn(t *testing.T) {
	prepare := func() *rig {
		r := newRig(t)
		r.steady(testDB, ModeObserve, time.Hour)
		hash := SettingsHash(MinVersion, true, time.Second, 500_000_000, 60_000_000_000, ActionRollback)
		st := r.state(testDB)
		st.ExpectedHash = hash
		_ = r.store.Put(context.Background(), st)
		r.fake.All(func(n *FakeNode) { n.Action = ActionRollback; n.db(testDB).ExpectedHash = hash })
		return r
	}
	env := func() *task.Env {
		in, _ := json.Marshal(setInput{Database: testDB, From: ModeObserve, To: ModeEnforce, Scope: ScopeAutocommit, Actor: "alice"})
		return &task.Env{Task: task.Task{Input: in}}
	}
	if r := prepare(); r.svc.stepEnable(context.Background(), env()) != nil || r.state(testDB).Mode != ModeEnforce {
		t.Fatal("the gate refused a ready cluster on rollback")
	}
	for name, tc := range map[string]struct {
		mut  func(r *rig)
		code string
	}{
		"a standby is on count":    {func(r *rig) { r.fake.With(6, func(n *FakeNode) { n.Action = ActionCount }) }, "av_window_action"},
		"an overrun in the window": {func(r *rig) { r.fake.With(1, func(n *FakeNode) { n.LastOverrun = ageOf(time.Second) }) }, "av_overrun_recent"},
		"an old prepared": {func(r *rig) {
			r.fake.With(3, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: 5 * time.Second}} })
		}, "av_prepared_too_old"},
		"a group not ready":      {func(r *rig) { r.fake.With(5, func(n *FakeNode) { n.db(testDB).GroupReady = false }) }, "av_cluster_not_ready"},
		"a node does not answer": {func(r *rig) { r.fake.With(2, func(n *FakeNode) { n.Reachable = false }) }, "av_node_unreachable"},
	} {
		r := prepare()
		tc.mut(r)
		err := r.svc.stepEnable(context.Background(), env())
		var ce *codedError
		if !errors.As(err, &ce) || ce.code != tc.code {
			t.Errorf("%s: %v", name, err)
		}
		if r.fake.Count("SetMode") != 0 || r.state(testDB).Mode != ModeObserve {
			t.Errorf("%s: the mode was set", name)
		}
	}
}
