// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"testing"
	"time"
)

func (r *rig) tick() {
	r.t.Helper()
	if _, _, err := r.svc.Tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// sleepPass advances the clock and the fake nodes as a waiting loop does.
func (r *rig) pass(d time.Duration) {
	r.clk.Advance(d)
	r.fake.Advance(d)
}

// --- the failover hook ---------------------------------------------------------------------------------------------------------------------------

// A group that was promoted without proof of completeness is not ready: the stored state says so first, the new primary marks its group not ready, the not-ready
// state is pushed and acknowledged by every primary.
func TestPromotionWithoutProofMarksTheClusterNotReady(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.Promote(4) // node 4 becomes the primary of group 1
	err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Host: "h3", Port: 5433, Primary: true}, ProvedComplete: false})
	if err != nil {
		t.Fatal(err)
	}
	st := r.state(testDB)
	if st.ClusterReady || st.GapReason == "" || !contains(st.GapReason, "group 1") || !contains(st.GapReason, "did not prove") {
		t.Fatalf("stored: %+v", st)
	}
	r.fake.All(func(n *FakeNode) {
		d := n.db(testDB)
		if n.Node.GroupID == 1 && d.GroupReady {
			t.Errorf("node %d: the group of the promoted node is still ready", n.Node.ID)
		}
		if n.Node.Primary && (d.ClusterReady || d.CatalogVersion != st.CatalogVersion) {
			t.Errorf("node %d did not take the not-ready state: %+v", n.Node.ID, *d)
		}
	})
	if !hasAction(r.auditActions(), AuditNotReady) || !hasAction(r.auditActions(), AuditPromotion) {
		t.Fatalf("audit: %v", r.auditActions())
	}
}

// A promotion that synchronous replication proved complete changes nothing (it is only audited); a database that does not record is not touched either.
func TestPromotionWithProofChangesNothing(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.steady("other", ModeOff, 0)
	r.fake.ResetCalls()
	if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Primary: true}, ProvedComplete: true}); err != nil {
		t.Fatal(err)
	}
	// Nothing is made not ready and nothing is pushed; the group that the extension marked not ready is cleared at once, because the failover proved it complete.
	if !r.state(testDB).ClusterReady || r.fake.Count("PushCluster") != 0 || firstCall(r.fake.Calls(), methodArg("SetGroupReady", "ready=false")) >= 0 || firstCall(r.fake.Calls(), methodArg("SetGroupReady", "ready=true")) < 0 {
		t.Fatalf("a proved promotion changed the readiness: %v", r.fake.Calls())
	}
	if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 4, GroupID: 1, Primary: true}}); err != nil {
		t.Fatal(err)
	}
	if st := r.state("other"); st.ClusterReady || st.GapReason != "" {
		t.Fatalf("a database that does not record was touched: %+v", st)
	}
}

// Whatever fails after the store is written, the stored state is at the safe side and the keeper finishes: here the new primary cannot be reached and a node does not
// take the push; the hook reports the error and the state says not ready.
func TestPromotionHookLeavesTheSafeStateWhenTheCallsFail(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(5, func(n *FakeNode) { n.IgnorePush = true })
	r.fake.Err = func(m string, n Node) error {
		if m == "SetGroupReady" {
			return errors.New("connection reset")
		}
		return nil
	}
	err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 1, NewPrimary: Node{ID: 3, GroupID: 1, Host: "h2", Port: 5433, Primary: true}})
	if err == nil {
		t.Fatal("the hook reported nothing although two calls failed")
	}
	if st := r.state(testDB); st.ClusterReady || st.GapReason == "" {
		t.Fatalf("stored: %+v", st)
	}
}

// The keeper then restores the readiness once Wt has passed and no older prepared transaction exists, and not before.
func TestKeeperRestoresAfterAPromotion(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	if err := r.svc.GroupPromoted(context.Background(), Promotion{GroupID: 2, NewPrimary: Node{ID: 5, GroupID: 2, Host: "h3", Port: 5434, Primary: true}}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored at once, before Wt")
	}
	r.pass(2 * time.Second)
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored after 2 s, Wt is 3 s")
	}
	// an old prepared transaction (older than the gap)
	r.fake.With(3, func(n *FakeNode) { n.Prepared = []PreparedTx{{GID: "g", Age: time.Hour}} })
	r.pass(2 * time.Second)
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored although a prepared transaction older than the gap exists")
	}
	r.fake.With(3, func(n *FakeNode) { n.Prepared = nil })
	r.tick()
	st := r.state(testDB)
	if !st.ClusterReady || st.GapReason != "" {
		t.Fatalf("not restored: %+v", st)
	}
	r.fake.All(func(n *FakeNode) {
		d := n.db(testDB)
		if !d.GroupReady || (n.Node.Primary && (!d.ClusterReady || d.CatalogVersion != st.CatalogVersion)) {
			t.Errorf("node %d: %+v", n.Node.ID, *d)
		}
	})
	// The groups were marked ready before the cluster state was pushed ready.
	calls := r.fake.Calls()
	lastGroup, firstPush := -1, -1
	for i, c := range calls {
		if c.Method == "SetGroupReady" && c.Arg == "ready=true" {
			lastGroup = i
		}
		if c.Method == "PushCluster" && contains(c.Arg, "ready=true") && firstPush < 0 {
			firstPush = i
		}
	}
	if lastGroup < 0 || firstPush < lastGroup {
		t.Fatalf("the cluster state went ready before every group was marked: %v", calls)
	}
}

// A keeper that did not see the gap begin (kingresd restarted) counts Wt from the moment it first sees it.
func TestKeeperAfterARestartCountsWtFromWhenItSawTheGap(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	st := r.state(testDB)
	st.ClusterReady, st.GapReason = false, "recording of distributed transactions starts"
	st.CatalogVersion++
	_ = r.store.Put(context.Background(), st)
	r.fake.All(func(n *FakeNode) { n.db(testDB).ClusterReady, n.db(testDB).CatalogVersion = false, st.CatalogVersion })
	r.pass(time.Hour) // the gap is old, but this process does not know it
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored by a process that had not seen the gap begin")
	}
	r.pass(3 * time.Second)
	r.tick()
	if !r.state(testDB).ClusterReady {
		t.Fatalf("not restored Wt after the first sight: %+v", r.state(testDB))
	}
}

// The keeper pushes the stored state to a primary that missed it, sets the action on a standby that was away, and leaves a database with a running task to the task.
func TestKeeperConverges(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	st := r.state(testDB)
	st.CatalogVersion = 7
	_ = r.store.Put(context.Background(), st)
	r.fake.With(6, func(n *FakeNode) { n.Action = ActionCount })
	r.tick()
	r.fake.All(func(n *FakeNode) {
		if n.Node.Primary && n.db(testDB).CatalogVersion != 7 {
			t.Errorf("primary %d holds version %d", n.Node.ID, n.db(testDB).CatalogVersion)
		}
		if n.Action != ActionRollback {
			t.Errorf("node %d action %s", n.Node.ID, n.Action)
		}
	})

	// A database with a running task is left alone, and the pass clears no alert (it did not look at everything).
	r.mu.Lock()
	r.running[testDB] = 1
	r.mu.Unlock()
	r.fake.ResetCalls()
	r.fake.With(6, func(n *FakeNode) { n.Action = ActionCount })
	_, ev, err := r.svc.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.fake.Count("SetWindowAction") != 0 || len(ev) != 0 {
		t.Fatalf("the pass touched a database with a running task (calls %v, evaluated %v)", r.fake.Calls(), ev)
	}
}

// A database that is off is not looked at.
func TestKeeperIgnoresDatabasesThatDoNotRecord(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.ResetCalls()
	conds, ev, err := r.svc.Tick(context.Background())
	if err != nil || len(conds) != 0 || len(ev) == 0 {
		t.Fatal(conds, ev, err)
	}
	// Only the status is read (the kill switch is converged for every database); nothing is written.
	for _, c := range r.fake.Calls() {
		if c.Method != "Status" {
			t.Fatalf("a database that does not record was changed: %v", r.fake.Calls())
		}
	}
}

// --- the kill switch -----------------------------------------------------------------------------------------------------------------------------

// The kill switch is set on every node, standbys included, stored first, and changes nothing about recording or readiness.
func TestKillSwitch(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.ResetCalls()
	k, err := r.svc.SetKill(context.Background(), "alice", true)
	if err != nil {
		t.Fatal(err)
	}
	if !k.Active || k.By == nil || *k.By != "alice" || k.Since == nil || len(k.PendingServerIds) != 0 {
		t.Fatalf("%+v", k)
	}
	r.fake.All(func(n *FakeNode) {
		if !n.Kill {
			t.Errorf("node %d did not get the kill switch", n.Node.ID)
		}
	})
	if n := r.fake.Count("SetGroupReady") + r.fake.Count("PushCluster") + r.fake.Count("SetMode") + r.fake.Count("SetWindowAction"); n != 0 {
		t.Fatalf("the kill switch changed recording or readiness: %v", r.fake.Calls())
	}
	if st := r.state(testDB); !st.ClusterReady || st.Mode != ModeEnforce {
		t.Fatalf("%+v", st)
	}
	// idempotent: again keeps who and when
	since := *k.Since
	r.pass(time.Minute)
	k2, _ := r.svc.SetKill(context.Background(), "bob", true)
	if *k2.By != "alice" || !k2.Since.Equal(since) {
		t.Fatalf("a second kill replaced who and when: %+v", k2)
	}
	u, err := r.svc.SetKill(context.Background(), "bob", false)
	if err != nil || u.Active || *u.By != "bob" {
		t.Fatalf("%+v %v", u, err)
	}
	r.fake.All(func(n *FakeNode) {
		if n.Kill {
			t.Errorf("node %d still killed", n.Node.ID)
		}
	})
	if !hasAction(r.auditActions(), AuditKillApplied) {
		t.Fatalf("audit %v", r.auditActions())
	}
}

// A node that is away gets the state later: the answer names its server, the keeper tells it when it is back.
func TestKillSwitchReachesANodeThatWasAway(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(4, func(n *FakeNode) { n.Reachable = false })
	k, err := r.svc.SetKill(context.Background(), "alice", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.PendingServerIds) != 1 || k.PendingServerIds[0] != "h3" || !k.Active {
		t.Fatalf("%+v", k)
	}
	st, err := r.svc.Status(context.Background(), testDB)
	if err != nil || !st.Kill.Active || len(st.Kill.PendingServerIds) != 1 {
		t.Fatalf("status %+v %v", st.Kill, err)
	}
	r.fake.With(4, func(n *FakeNode) { n.Reachable = true })
	r.tick()
	r.fake.With(4, func(n *FakeNode) {
		if !n.Kill {
			t.Error("the keeper did not apply the kill switch to the node that came back")
		}
	})
	// and the opposite: unkill while a node is away, then it comes back with the kill still on
	r.fake.With(2, func(n *FakeNode) { n.Reachable = false })
	_, _ = r.svc.SetKill(context.Background(), "alice", false)
	r.fake.With(2, func(n *FakeNode) { n.Reachable = true })
	r.tick()
	r.fake.All(func(n *FakeNode) {
		if n.Kill {
			t.Errorf("node %d is still killed after the unkill reached it late", n.Node.ID)
		}
	})
}
