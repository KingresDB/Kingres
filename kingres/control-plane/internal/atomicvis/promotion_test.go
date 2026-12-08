// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"strings"
	"testing"
	"time"
)

// readyHook calls f before the first SetGroupReady(true) of the service, with no lock of the fake held.
type readyHook struct {
	*Fake
	f func()
}

func (h *readyHook) SetGroupReady(ctx context.Context, n Node, db string, ready bool, note string) error {
	if ready && h.f != nil {
		f := h.f
		h.f = nil
		f()
	}
	return h.Fake.SetGroupReady(ctx, n, db, ready, note)
}

// Before a promotion that cannot be proved complete: not ready is stored (a new gap number), pushed to the primaries that answer (the old primary of the group is
// dead), and acknowledged, in that order, and only then does the failover promote.
func TestBeforePromotionStoresAndPushesNotReadyAndSurvivesADeadPrimary(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.steady("other", ModeOff, 0)
	r.fake.With(3, func(n *FakeNode) { n.Reachable = false }) // the primary of group 1 is the one that failed
	r.fake.ResetCalls()
	err := r.svc.BeforePromotion(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}})
	if err != nil {
		t.Fatal(err)
	}
	st := r.state(testDB)
	if st.ClusterReady || st.GapGen != 1 || !strings.Contains(st.GapReason, "about to be promoted") || st.CatalogVersion != 2 {
		t.Fatalf("stored: %+v", st)
	}
	if o := r.state("other"); o.GapGen != 0 || o.ClusterReady {
		t.Fatalf("a database that does not record was touched: %+v", o)
	}
	r.fake.All(func(n *FakeNode) {
		d := n.db(testDB)
		if n.Node.Primary && n.Reachable && (d.ClusterReady || d.CatalogVersion != 2) {
			t.Errorf("node %d did not take and acknowledge the not-ready state: %+v", n.Node.ID, *d)
		}
	})
	calls := r.fake.Calls()
	push, ack := firstCall(calls, func(c Call) bool { return c.Method == "PushCluster" && contains(c.Arg, "ready=false") }), -1
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Method == "Status" {
			ack = i
			break
		}
	}
	if push < 0 || ack < push {
		t.Fatalf("the acknowledgements must be read after the push: %v", calls)
	}
	for _, c := range calls {
		if c.Node == 3 && c.Method == "PushCluster" {
			t.Fatalf("a push went to the node that does not answer")
		}
	}
	// the group is promoted afterwards: a second gap, the first one did not hide it
	r.fake.With(3, func(n *FakeNode) { n.Reachable = true })
	r.fake.Promote(4)
	if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}}); err != nil {
		t.Fatal(err)
	}
	if st := r.state(testDB); st.GapGen != 2 || st.ClusterReady || st.Primaries[1] != 4 {
		t.Fatalf("after the promotion: %+v", st)
	}
}

// A push that is not acknowledged does not stop the failover: the state is stored anyway and the error is returned for the log.
func TestBeforePromotionStoresEvenWhenThePushIsNotAcknowledged(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(5, func(n *FakeNode) { n.IgnorePush = true })
	err := r.svc.BeforePromotion(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Primary: true}})
	if err == nil || !strings.Contains(err.Error(), "node 5") {
		t.Fatalf("the unacknowledged push was not reported: %v", err)
	}
	if st := r.state(testDB); st.ClusterReady || st.GapGen != 1 {
		t.Fatalf("not stored: %+v", st)
	}
	// and when the store fails too, the error is returned and nothing else is hidden
	r2 := newRig(t)
	r2.steady(testDB, ModeEnforce, time.Hour)
	r2.store.FailPut = func(DBState) error { return context.DeadlineExceeded }
	if err := r2.svc.BeforePromotion(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Primary: true}}); err == nil {
		t.Fatal("a store that fails was not reported")
	}
}

// Rule 7 of the seams document: the extension marks the group of a promoted node not ready by itself; kingresd does not need the hook for that, notices the changed
// primary, and its restore marks the groups ready again when its conditions hold; a promotion that was proved complete is cleared at once.
func TestPromotedGroupIsNotReadyUntilKingresdClearsIt(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.tick() // remembers the primaries
	r.fake.Promote(4)
	r.fake.With(4, func(n *FakeNode) {
		if n.db(testDB).GroupReady {
			t.Fatal("the extension did not mark the promoted group not ready")
		}
	})
	r.tick() // the changed primary is noticed
	if st := r.state(testDB); st.ClusterReady || st.GapGen != 1 {
		t.Fatalf("%+v", st)
	}
	r.pass(2 * time.Second)
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored before Wt")
	}
	r.pass(3 * time.Second)
	r.tick()
	if !r.state(testDB).ClusterReady {
		t.Fatalf("not restored: %+v", r.state(testDB))
	}
	r.fake.All(func(n *FakeNode) {
		if n.Node.Primary && !n.db(testDB).GroupReady {
			t.Errorf("node %d is not ready after the restore", n.Node.ID)
		}
	})
}

// A promotion is noticed also while a mode task runs: the task must not hide it.
func TestAPromotionIsNoticedWhileATaskRuns(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.tick()
	r.mu.Lock()
	r.running[testDB] = 7
	r.mu.Unlock()
	r.fake.Promote(6)
	r.tick()
	if st := r.state(testDB); st.ClusterReady || st.GapGen != 1 || !strings.Contains(st.GapReason, "group 2") {
		t.Fatalf("the promotion was hidden by the running task: %+v", st)
	}
}

// The gap of a task stores the primaries, so that a promotion during the task is found.
func TestEnterGapRemembersThePrimaries(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.mustSucceed(r.change(testDB, ModeRecord, ""))
	if p := r.state(testDB).Primaries; len(p) != 3 || p[0] != 1 || p[1] != 3 || p[2] != 5 {
		t.Fatalf("primaries: %v", p)
	}
}

// L6: the restore does not hold the lock of the database across the calls to the nodes: a gap that is entered in the middle of them (here from inside the call, which
// would deadlock if the lock were held) is found by the second reading, and the groups that were marked ready are marked not ready again.
func TestRestoreDoesNotHoldTheLockAcrossNodeCalls(t *testing.T) {
	r := newRig(t)
	r.openGap(testDB, ModeObserve)
	cfg := r.svc.cfg
	h := &readyHook{Fake: r.fake}
	cfg.Ext = h
	svc := New(cfg)
	svc.markGap(testDB, 1)
	r.pass(10 * time.Second)
	h.f = func() {
		if _, err := svc.bump(context.Background(), testDB, func(d *DBState) { d.ClusterReady, d.GapReason, d.GapGen = false, "another gap", d.GapGen+1 }); err != nil {
			t.Error(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if ok, _, err := svc.tryRestore(context.Background(), testDB, "", -1); ok || err != nil {
			t.Errorf("restored over a gap entered in the middle: %t %v", ok, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the restore holds the lock across the calls to the nodes")
	}
	if st := r.state(testDB); st.ClusterReady || st.GapGen != 2 {
		t.Fatalf("%+v", st)
	}
	r.fake.All(func(n *FakeNode) {
		if n.Node.Primary && n.db(testDB).GroupReady {
			t.Errorf("node %d stayed ready", n.Node.ID)
		}
	})
}

// L7: the kill switch is converged when no database has a state row at all.
func TestKillSwitchIsConvergedWithoutAStateRow(t *testing.T) {
	r := newRig(t)
	_ = r.store.PutKill(context.Background(), KillState{Active: true, Since: r.clk.Wall(), By: "alice"})
	r.tick()
	r.fake.All(func(n *FakeNode) {
		if !n.Kill {
			t.Errorf("node %d did not get the kill switch", n.Node.ID)
		}
	})
}
