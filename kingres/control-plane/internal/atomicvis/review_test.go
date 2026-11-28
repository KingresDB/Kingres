// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The findings of the review of the control plane (H1 to H3, M1 to M5, L1 to L5): each has a test on the fake.

// hookExt calls f before the Prepared call of the service, to put an event into the middle of a decision.
type hookExt struct {
	*Fake
	onPrepared func()
}

func (h *hookExt) Prepared(ctx context.Context, n Node, db string, minAge time.Duration) ([]PreparedTx, error) {
	if h.onPrepared != nil {
		f := h.onPrepared
		h.onPrepared = nil
		f()
	}
	return h.Fake.Prepared(ctx, n, db, minAge)
}

// openGap puts the database in a stored gap that this server saw end 10 s ago (the gap number 1), as after a promotion whose hook ran.
func (r *rig) openGap(db string, mode Mode) {
	r.t.Helper()
	r.steady(db, mode, time.Hour)
	st := r.state(db)
	st.ClusterReady, st.GapReason, st.GapGen, st.CatalogVersion = false, "group 1 was promoted", 1, 2
	st.Primaries = map[int32]int32{0: 1, 1: 3, 2: 5}
	_ = r.store.Put(context.Background(), st)
	r.fake.All(func(n *FakeNode) {
		d := n.db(db)
		d.ClusterReady, d.CatalogVersion = false, 2
	})
	r.svc.markGap(db, 1)
	r.pass(10 * time.Second)
}

// H1: the gap ends when recording is on and acknowledged at every primary, not when "not ready" was stored: a transaction that prepared in between has no row and
// is older than the end of the gap, so it blocks the restore.
func TestGapClockStartsWhenRecordingIsOn(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	// 10 s pass between the stored gap and the moment recording is on; a transaction prepares in that time.
	r.fake.BeforeSetMode = func(n Node) {
		if n.ID == 1 {
			r.pass(10 * time.Second)
			r.fake.With(3, func(x *FakeNode) {
				x.Prepared = []PreparedTx{{GID: "prepared-before-recording-was-on", Age: 2 * time.Second}}
			})
		}
	}
	r.failed("av_prepared_too_old")(r.change(testDB, ModeRecord, ""))
	if r.fake.Count("SetGroupReady") != 0 || r.state(testDB).ClusterReady {
		t.Fatalf("the readiness was restored although a transaction prepared before recording was on: %v", r.fake.Calls())
	}
}

// H2: a restore that is under way does not erase a gap that a promotion entered meanwhile.
func TestRestoreDoesNotEraseAPromotionGap(t *testing.T) {
	r := newRig(t)
	r.openGap(testDB, ModeEnforce)
	cfg := r.svc.cfg
	h := &hookExt{Fake: r.fake}
	cfg.Ext = h
	svc := New(cfg)
	svc.markGap(testDB, 1)
	r.pass(10 * time.Second)
	h.onPrepared = func() {
		if err := svc.GroupPromoted(context.Background(), Promotion{GroupID: 2, NewPrimary: Node{ID: 6, GroupID: 2, Host: "h1", Port: 5434, Primary: true}}); err != nil {
			t.Error(err)
		}
	}
	r.fake.ResetCalls()
	done, _, err := svc.tryRestore(context.Background(), testDB, "", -1)
	if err != nil || done {
		t.Fatalf("the restore went through over a gap entered meanwhile: %t %v", done, err)
	}
	st := r.state(testDB)
	if st.ClusterReady || st.GapGen != 2 || !strings.Contains(st.GapReason, "group 2") {
		t.Fatalf("the promotion gap was erased: %+v", st)
	}
	// The groups may have been marked ready before the gap number was compared; they are marked not ready again: nothing stays ready.
	r.fake.All(func(n *FakeNode) {
		if n.Node.Primary && n.db(testDB).GroupReady {
			t.Errorf("node %d stayed ready after the gap changed", n.Node.ID)
		}
	})
}

// H3: a failover hook that fails (the store) still marks the group not ready on its node, and the keeper enters the gap at its next pass; a hook that never ran
// (kingresd stopped between the promotion and the hook) is noticed by the keeper from the changed primary.
func TestLostOrFailedHookDoesNotLeaveTheGroupReady(t *testing.T) {
	// a hook that never ran
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.tick() // remembers the primaries
	if len(r.state(testDB).Primaries) != 3 {
		t.Fatalf("primaries: %v", r.state(testDB).Primaries)
	}
	r.fake.Promote(4)
	r.tick()
	st := r.state(testDB)
	if st.ClusterReady || !strings.Contains(st.GapReason, "group 1") || !strings.Contains(st.GapReason, "did not say") || st.GapGen != 1 || st.Primaries[1] != 4 {
		t.Fatalf("the keeper did not notice the promotion: %+v", st)
	}
	r.fake.With(4, func(n *FakeNode) {
		if n.db(testDB).GroupReady {
			t.Error("the group of the promoted node is still ready")
		}
	})
	// it is noticed once, not at every pass
	r.tick()
	if r.state(testDB).GapGen != 1 {
		t.Fatalf("the same promotion entered another gap: %+v", r.state(testDB))
	}

	// a hook whose store write fails: the node is marked not ready anyway, the error is returned, the keeper finishes
	r2 := newRig(t)
	r2.steady(testDB, ModeEnforce, time.Hour)
	r2.tick()
	r2.store.FailPut = func(DBState) error { return errors.New("the system database is stopped") }
	r2.fake.Promote(4)
	err := r2.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}})
	if err == nil {
		t.Fatal("the hook reported nothing although the store failed")
	}
	r2.fake.With(4, func(n *FakeNode) {
		if n.db(testDB).GroupReady {
			t.Error("the group of the promoted node stayed ready after the hook failed")
		}
	})
	r2.store.FailPut = nil
	r2.tick()
	if st := r2.state(testDB); st.ClusterReady || st.Primaries[1] != 4 {
		t.Fatalf("the keeper did not finish what the hook could not: %+v", st)
	}

	// a promotion that was proved is remembered and is not a gap
	r3 := newRig(t)
	r3.steady(testDB, ModeEnforce, time.Hour)
	r3.tick()
	r3.fake.Promote(4)
	if err := r3.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}, ProvedComplete: true}); err != nil {
		t.Fatal(err)
	}
	r3.tick()
	if st := r3.state(testDB); !st.ClusterReady || st.Primaries[1] != 4 || st.GapGen != 0 {
		t.Fatalf("a proved promotion was taken for a gap: %+v", st)
	}
}

// M1: the keeper brings a primary back to the stored mode, and a failed switch does not leave a node in enforce with the action count.
func TestKeeperConvergesTheModeAndAFailedSwitchDoesNotLeaveEnforceOnCount(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.db(testDB).Mode = ModeEnforce })
	r.tick()
	r.fake.With(3, func(n *FakeNode) {
		if n.db(testDB).Mode != ModeObserve {
			t.Errorf("the keeper left node 3 in %s", n.db(testDB).Mode)
		}
	})

	// the stored mode is enforce and a node lags: the action comes first, then the mode
	r2 := newRig(t)
	r2.steady(testDB, ModeEnforce, time.Hour)
	r2.fake.With(5, func(n *FakeNode) { n.db(testDB).Mode = ModeObserve; n.Action = ActionCount })
	r2.tick()
	calls := r2.fake.Calls()
	act, mode := firstCall(calls, func(c Call) bool { return c.Method == "SetWindowAction" && c.Node == 5 && c.Arg == "rollback" }), firstCall(calls, func(c Call) bool { return c.Method == "SetMode" && c.Node == 5 })
	if act < 0 || mode < 0 || act > mode {
		t.Fatalf("raising: the action must come before the mode: %v", calls)
	}

	// onFail of observe -> enforce: node 3 runs enforce because the switch reached it; the actions are rollback
	input, _ := json.Marshal(setInput{Database: testDB, From: ModeObserve, To: ModeEnforce, Scope: ScopeAutocommit, Actor: "alice"})
	prepare := func() *rig {
		x := newRig(t)
		x.steady(testDB, ModeObserve, time.Hour)
		x.fake.All(func(n *FakeNode) { n.Action = ActionRollback })
		x.fake.With(3, func(n *FakeNode) { n.db(testDB).Mode = ModeEnforce })
		return x
	}
	x := prepare()
	x.svc.onFail(context.Background(), task.Task{Input: input})
	x.fake.All(func(n *FakeNode) {
		if n.Action != ActionCount || n.db(testDB).Mode != ModeObserve && n.Node.Primary {
			t.Errorf("node %d: mode %s action %s", n.Node.ID, n.db(testDB).Mode, n.Action)
		}
	})
	// the node cannot be put back: the action stays rollback (never enforce with count) and the keeper repeats it
	y := prepare()
	y.fake.Err = func(m string, n Node) error {
		if m == "SetMode" && n.ID == 3 {
			return errors.New("connection reset")
		}
		return nil
	}
	y.svc.onFail(context.Background(), task.Task{Input: input})
	y.fake.All(func(n *FakeNode) {
		if n.Action != ActionRollback {
			t.Errorf("node %d was lowered to %s while node 3 runs enforce", n.Node.ID, n.Action)
		}
	})
}

// M2: in enforce the restore also needs the conditions of the switch: no recent overrun, no old prepared transaction, rollback on every node, standbys too.
func TestRestoreInEnforceNeedsTheConditionsOfTheSwitch(t *testing.T) {
	for name, mut := range map[string]func(r *rig){
		"a recent overrun": func(r *rig) { r.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(time.Second) }) },
		"a prepared transaction older than the window": func(r *rig) {
			r.fake.With(5, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: 5 * time.Second}} })
		},
		"a standby on count": func(r *rig) { r.fake.With(4, func(n *FakeNode) { n.Action = ActionCount }) },
	} {
		r := newRig(t)
		r.openGap(testDB, ModeEnforce)
		mut(r)
		done, why, err := r.svc.tryRestore(context.Background(), testDB, "", -1)
		if err != nil || done || why == "" {
			t.Errorf("%s: restored (%t %q %v)", name, done, why, err)
		}
		if r.fake.Count("SetGroupReady") != 0 {
			t.Errorf("%s: a group was marked ready", name)
		}
	}
	r := newRig(t)
	r.openGap(testDB, ModeEnforce)
	if done, why, err := r.svc.tryRestore(context.Background(), testDB, "", -1); err != nil || !done {
		t.Fatalf("a quiet cluster in enforce was not restored: %t %q %v", done, why, err)
	}
}

// M3: slop and retention are reported by the nodes and are part of the hash; a node with other values refuses every stage above record; the waits use the largest value.
func TestNodesReportSlopAndRetention(t *testing.T) {
	base := SettingsHash("0.11", true, time.Second, 500*time.Millisecond, time.Minute, ActionCount)
	if SettingsHash("0.11", true, time.Second, time.Second, time.Minute, ActionCount) == base || SettingsHash("0.11", true, time.Second, 500*time.Millisecond, 2*time.Minute, ActionCount) == base {
		t.Fatal("the hash does not cover slop and retention")
	}
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.Slop = 2 * time.Second })
	_, err := r.change(testDB, ModeObserve, "")
	if refusalCode(err) != "av_settings_differ" || !strings.Contains(err.Error(), "av_slop") {
		t.Fatalf("a node with another av_slop: %v", err)
	}
	r.fake.With(3, func(n *FakeNode) { n.Slop = Defaults().Slop; n.Retention = time.Hour })
	if _, err = r.change(testDB, ModeObserve, ""); refusalCode(err) != "av_settings_differ" || !strings.Contains(err.Error(), "dtx_member_retention") {
		t.Fatalf("a node with another retention: %v", err)
	}
	eff := effective(Defaults(), []reading{{St: NodeStatus{DtxWindow: 2 * time.Second, Slop: time.Second, Retention: 90 * time.Second}}, {Err: errors.New("x"), St: NodeStatus{Slop: time.Hour}}, {St: NodeStatus{Slop: 100 * time.Millisecond}}})
	if eff.DtxWindow != 2*time.Second || eff.Slop != time.Second || eff.MemberRetention != 90*time.Second || eff.Wt() != 6*time.Second {
		t.Fatalf("effective: %+v", eff)
	}
}

// M4: the start of a gap belongs to its number: another gap number, or a server that did not see the gap end, counts from first sight.
func TestGapStartBelongsToTheGapNumber(t *testing.T) {
	r := newRig(t)
	r.openGap(testDB, ModeObserve) // gap 1 seen, 10 s old
	st := r.state(testDB)
	st.GapGen = 2 // another gap, entered while another server led
	_ = r.store.Put(context.Background(), st)
	r.pass(time.Hour)
	done, why, err := r.svc.tryRestore(context.Background(), testDB, "", -1)
	if err != nil || done || !strings.Contains(why, "just noticed") {
		t.Fatalf("the old start of gap 1 was used for gap 2: %t %q %v", done, why, err)
	}
	r.pass(4 * time.Second)
	if done, _, err = r.svc.tryRestore(context.Background(), testDB, "", -1); err != nil || !done {
		t.Fatalf("not restored Wt after the first sight: %t %v", done, err)
	}
	r.svc.mu.Lock()
	n := len(r.svc.gapStart)
	r.svc.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d starts kept after the gap ended", n)
	}
}

// M5: a task that works on a gap compares its number: a gap that a promotion entered while the task waited stops the task and is not erased or overtaken.
func TestTaskStopsWhenAnotherGapIsEntered(t *testing.T) {
	promote := func(r *rig) {
		if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 2, NewPrimary: Node{ID: 6, GroupID: 2, Host: "h1", Port: 5434, Primary: true}}); err != nil {
			t.Error(err)
		}
	}
	// off -> record, while it waits for Wt
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.onSleep = func(total time.Duration) {
		if total == r.svc.cfg.Poll {
			promote(r)
		}
	}
	tk, err := r.change(testDB, ModeRecord, "")
	if err != nil || tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "Another gap was entered") {
		t.Fatalf("off to record: %v %+v", err, tk.Error)
	}
	if st := r.state(testDB); st.ClusterReady || !strings.Contains(st.GapReason, "group 2") {
		t.Fatalf("the promotion gap was erased: %+v", st)
	}
	// observe -> enforce, while it waits for the quiet window
	r2 := newRig(t)
	r2.steady(testDB, ModeObserve, time.Hour)
	r2.fake.With(3, func(n *FakeNode) { n.LastOverrun = ageOf(time.Second) })
	r2.onSleep = func(total time.Duration) {
		if total == 2*r2.svc.cfg.Poll {
			promote(r2)
		}
	}
	tk, err = r2.change(testDB, ModeEnforce, "")
	if err != nil || tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "while the task ran") {
		t.Fatalf("observe to enforce: %v %+v", err, tk.Error)
	}
	if r2.state(testDB).Mode != ModeObserve {
		t.Fatal("enforce was set over a promotion gap")
	}
}

// L1: the hook does not write a hash that it read before a task pushed a newer one.
func TestHookKeepsTheExpectedHashOfTheStore(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	before := r.state(testDB).ExpectedHash
	if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}}); err != nil {
		t.Fatal(err)
	}
	if got := r.state(testDB).ExpectedHash; got != before || got == "" {
		t.Fatalf("hash %q, was %q", got, before)
	}
}

// L2: the text of a driver error (a socket path, a role) reaches neither the status nor the reasons nor the messages of the task.
func TestDriverErrorsAreNotShown(t *testing.T) {
	const secret = "dial unix /var/run/kingres/private.s.PGSQL.5433: role svc_kingres database shop"
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.Err = func(m string, n Node) error {
		if n.ID == 5 {
			return errors.New(secret)
		}
		return nil
	}
	m := r.status(testDB)
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "private.s.PGSQL") || strings.Contains(string(b), "svc_kingres") {
		t.Fatalf("the status shows the driver error: %s", b)
	}
	_, err := r.change(testDB, ModeRecord, "")
	if err == nil || strings.Contains(err.Error(), "PGSQL") || strings.Contains(err.Error(), "svc_kingres") {
		t.Fatalf("the refusal shows the driver error: %v", err)
	}
	// and a step that fails
	r2 := newRig(t)
	r2.steady(testDB, ModeRecord, time.Hour)
	r2.fake.Err = func(m string, n Node) error {
		if m == "SetMode" {
			return errors.New(secret)
		}
		return nil
	}
	tk, err := r2.change(testDB, ModeObserve, "")
	if err != nil || tk.Error == nil || strings.Contains(tk.Error.Message, "PGSQL") || strings.Contains(tk.Error.Message, "svc_kingres") || tk.Error.Code != "av_node_unreachable" {
		t.Fatalf("the task error shows the driver error: %v %+v", err, tk.Error)
	}
}

// L3: the kill switch is converged for every database, also when none records.
func TestKillSwitchIsConvergedWhenNoDatabaseRecords(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	_ = r.store.PutKill(context.Background(), KillState{Active: true, Since: r.clk.Wall(), By: "alice"})
	r.tick()
	r.fake.All(func(n *FakeNode) {
		if !n.Kill {
			t.Errorf("node %d did not get the kill switch", n.Node.ID)
		}
	})
}

// L5: the restore waits for a young node and for a clock anomaly; an Agent without a name refuses every call.
func TestRestoreWaitsForYoungAndClockAnomalyAndAnAgentNeedsAName(t *testing.T) {
	for name, mut := range map[string]func(n *FakeNode){"young": func(n *FakeNode) { n.Young = true }, "clock anomaly": func(n *FakeNode) { n.ClockAnomaly = true }} {
		r := newRig(t)
		r.openGap(testDB, ModeObserve)
		r.fake.With(3, mut)
		if done, why, err := r.svc.tryRestore(context.Background(), testDB, "", -1); err != nil || done || !strings.Contains(why, "node 3") {
			t.Errorf("%s: %t %q %v", name, done, why, err)
		}
	}
	a := &Agent{Ext: NewFake(ThreeGroups()...)}
	if _, err := a.Handle(context.Background(), []byte(`{"op":"setKill","node":{"ID":1,"Host":"h1"},"on":true}`)); !errors.Is(err, ErrBadCall) {
		t.Fatalf("an agent without a name answered: %v", err)
	}
}
